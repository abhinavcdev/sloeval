# sloe connector

An OpenTelemetry Collector connector (type `sloe`) that turns GenAI traces
and `gen_ai.evaluation.result` events into the metrics that rules from
`sloe generate` read. It runs inside your Collector; there is no sloe
service. The design is in [docs/design/0004-connector.md](../docs/design/0004-connector.md).

## What it emits

| Metric (Prometheus name) | From | Attributes |
|---|---|---|
| `sloe_gen_ai_request_cost_usd` (histogram) | inference spans: tokens × price table | operation, provider, request/response model, agent name |
| `sloe_gen_ai_task_cost_usd` (histogram) | sum over the outermost `invoke_agent` span, or `sloe.task.id` | agent name |
| `sloe_gen_ai_evaluation_score` (histogram) | `gen_ai.evaluation.score.value` | evaluation name + operation attributes |
| `sloe_gen_ai_evaluation_results_total` | every evaluation result | evaluation name, score label + operation attributes |
| `sloe_gen_ai_evaluation_evaluated_operations_total` | operations with at least one result, per evaluator | evaluation name + operation attributes |
| `gen_ai_client_inference_time_to_first_chunk_seconds` (opt-in) | `gen_ai.response.time_to_first_chunk` span attribute | semconv attributes |
| `gen_ai_execute_tool_duration_seconds` (opt-in) | `execute_tool` span durations | tool name/type, agent name, `error.type` |

Only allowlisted, bounded attributes become labels ([docs/labels.md](../docs/labels.md)).
Prompts, completions, evaluation explanations, user and session IDs are
never read. A label value longer than 128 bytes, or one containing
whitespace, becomes `_invalid`.

## Build

The connector is a Go module (Go 1.26). Build a Collector distribution
with the OpenTelemetry Collector Builder:

```sh
cd connector
go run go.opentelemetry.io/collector/cmd/builder@v0.166.0 --config builder-config.yaml
./_build/otelcol-sloe --config examples/collector.yaml
```

To add the connector to your own distribution, add this to your ocb manifest:

```yaml
connectors:
  - gomod: github.com/k8capsule/sloeval/connector v0.1.0
    import: github.com/k8capsule/sloeval/connector
    name: sloeconnector
```

## Configure

See [examples/collector.yaml](examples/collector.yaml). The defaults are:

```yaml
connectors:
  sloe:
    price_table: /etc/sloe/prices.yaml      # without it, no cost metrics
    metrics_flush_interval: 15s
    inference_operations: [chat, text_completion, generate_content, embeddings]
    tasks: {settle_time: 30s, max_traces: 10000, max_spans_per_trace: 2000}
    evaluations: {dedupe_window: 1h, max_tracked_operations: 100000}
    derive: {time_to_first_chunk: false, execute_tool_duration: false}
    buckets: {}
    max_series_per_metric: 10000
```

Send both traces and logs to the connector, and receive metrics from it:

```yaml
service:
  pipelines:
    traces:  {receivers: [otlp], exporters: [sloe]}
    logs:    {receivers: [otlp], exporters: [sloe]}
    metrics: {receivers: [sloe], exporters: [prometheus]}
```

### Price table

There are no built-in prices. You supply a YAML file of USD per 1M tokens.
[examples/prices.example.yaml](examples/prices.example.yaml) shows the
format, and its prices are illustrative only.

`gen_ai.usage.input_tokens` includes cached tokens (semconv v0.1.0), so:

```
cost = (input - cache_read - cache_write) x input
     + cache_read x cache_read_input
     + cache_write x cache_write_input
     + output x output
```

Both cache prices default to the input price.

- **Lookup:** an exact model match first, then the longest `prefix` match.
  Among those, the latest `effective_from` that isn't after the span's end wins.
- **Unknown models** get no cost. They're counted in `otelcol_sloe_unknown_model`.

### Cost per task needs every span of a trace on one Collector

The connector assembles a task from all the spans of its trace, like the
tail-sampling processor does. If you run more than one Collector, put the
`loadbalancing` exporter, routing by trace ID, in front of the
Collectors that run the connector. A task is emitted once its trace has
seen no new spans for `tasks.settle_time`.
- **Late spans** for that trace are counted and ignored.
- **Unpriced inference:** a task with an inference span that had no cost is
  not recorded at all (`otelcol_sloe_tasks_unpriced`), because a partial sum
  would understate the cost.

### Evaluation events

Results can arrive as log records (`EventName` or the `event.name`
attribute set to `gen_ai.evaluation.result`) or as span events.
- **Span events** inherit the span's operation attributes (model, provider, agent).
- **Log records** carry only their own attributes. If your coverage SLOs
  filter on, say, `gen_ai_request_model`, the evaluator has to set it on the
  event. The sloe Python SDK does this.
- **Dedupe:** each operation is counted once per evaluator in
  `evaluated_operations`. The key is `gen_ai.response.id`, or the trace and span ID.

### Buckets

The defaults are the semconv advisory boundaries and sloe's defaults in
`pkg/semconv`. If you override them with `buckets.<key>`, pass the same
Collector config to the compiler, so threshold checks and rules use your
boundaries:

```sh
sloe validate --connector-config otelcol.yaml specs/
sloe generate --connector-config otelcol.yaml -o out specs/
```

The keys are `request_cost_usd`, `task_cost_usd`, `evaluation_score`,
`time_to_first_chunk` and `execute_tool_duration`.

## Self-metrics

Exposed through the Collector's own telemetry:

| Metric | Counts |
|---|---|
| `otelcol_sloe_unknown_model` | inference spans with no price entry |
| `otelcol_sloe_missing_tokens` | inference spans without token usage |
| `otelcol_sloe_evaluations_dropped{reason}` | results without `gen_ai.evaluation.name` (`no_name`), or without a value or label (`no_value_or_label`) |
| `otelcol_sloe_task_spans_dropped{reason}` | task buffer limits (`max_traces`, `max_spans`) |
| `otelcol_sloe_task_spans_late` | spans that arrived after their task was emitted |
| `otelcol_sloe_tasks_unpriced` | tasks not recorded because of an unpriced inference span |
| `otelcol_sloe_invalid_label_values` | label values replaced with `_invalid` |
| `otelcol_sloe_series_limit_dropped` | attribute sets beyond `max_series_per_metric` |

## Tests

```sh
make promtool                 # from the repo root, for the e2e test
cd connector && go test -race ./...
```

`TestE2EConnectorToRules` sends 20 minutes of planted traffic through the
connector. It translates the output the way Prometheus' OTLP ingestion does
(using Prometheus' own `otlptranslator`), then runs `promtool` on the rules
from `sloe generate` to check that each SLI records the planted error ratio.
