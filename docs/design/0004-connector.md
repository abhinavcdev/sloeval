# 0004: OpenTelemetry Collector connector

Status: **accepted** (2026-11-30). C1 dependencies approved; C2 `--connector-config` flag; C3 nightly compose e2e deferred until the connector is stable (not in Phase 3); C4 rely on the SDK copying operation attributes onto evaluation log records.

The `sloe` connector turns GenAI traces and evaluation events into the
`sloe_*` metrics that the Phase 1 rules read. It can also derive two
semconv metrics that instrumentations often don't emit. It runs inside the
user's Collector, so sloe still has no server in the request path.

## 1. Component

- **Type `sloe`:** a connector with two pipelines, `traces -> metrics` and
  `logs -> metrics`. Its stability is `development`.
- **Module:** a separate Go module, `github.com/k8capsule/sloeval/connector`
  (`connector/go.mod`). Collector packages require Go 1.26, so this module
  says `go 1.26`. The root module stays on Go 1.24.
- **Pinned Collector:** core `v1.72.0` / `v0.166.0`, the current release. It
  is bumped in its own PR.
- **Distribution:** an OpenTelemetry Collector Builder (ocb) manifest in
  `connector/builder-config.yaml` builds `otelcol-sloe` with these components:
  - the OTLP receiver;
  - batch and memory_limiter processors;
  - the sloe connector;
  - Prometheus, OTLP and debug exporters.

  The contrib components appear only in the manifest. They are never
  dependencies of our module.

### Sharing names with the compiler (no copy-paste)

`internal/semconv` and `internal/labels` move to `pkg/semconv` and
`pkg/labels`. They become public packages of the root module, so the
connector imports exactly the names, attributes, buckets and allowlist the
compiler uses. The connector module requires the root module. During
development it uses `replace github.com/k8capsule/sloeval => ../`, and in a
release it pins the same tag. A test in the connector checks that every
metric it emits is in `semconv.All`, so a rename in one place fails the
other.

### Dependencies (need approval)

Connector module, runtime:

| Module | Why |
|---|---|
| `go.opentelemetry.io/collector/component` v1.72.0 | component API, telemetry settings |
| `go.opentelemetry.io/collector/connector` v0.166.0 | connector factory and interfaces |
| `go.opentelemetry.io/collector/consumer` v1.72.0 | consumer interfaces |
| `go.opentelemetry.io/collector/pdata` v1.72.0 | traces, logs and metrics data model |
| `go.opentelemetry.io/otel/metric` (via component) | self-metrics |
| `go.uber.org/zap` (via component) | logging |
| `go.yaml.in/yaml/v3` (already approved) | price table file |
| `github.com/k8capsule/sloeval` (root module) | `pkg/semconv`, `pkg/labels` |

Connector module, tests only:

| Module | Why |
|---|---|
| `go.opentelemetry.io/collector/connector/connectortest`, `consumer/consumertest`, `component/componenttest` | standard test harness |
| `github.com/prometheus/otlptranslator` | Prometheus' own OTLP name translator. The e2e test uses it to check that the names from `pkg/semconv` match what Prometheus actually produces. That covers the `utf8` caveat left open in design 0002. |

Tools, not module dependencies:
- `go.opentelemetry.io/collector/cmd/builder` v0.166.0 (ocb), run with a pinned `go run`.

I'm not using contrib's `pdatatest`/`pmetrictest`, because it pulls in a large
dependency tree. Goldens use pdata's own JSON marshaler, with timestamps
normalized.

## 2. Inputs

### 2a. Evaluation results

The connector accepts both ways an instrumentation can emit
`gen_ai.evaluation.result`:
- **as a log record:** `EventName() == "gen_ai.evaluation.result"`, or the
  older `event.name` attribute;
- **as a span event:** an event with that name.

| Attribute | Use |
|---|---|
| `gen_ai.evaluation.name` (required) | the `gen_ai_evaluation_name` label. Events without it are dropped and counted. |
| `gen_ai.evaluation.score.value` | observed into the score histogram |
| `gen_ai.evaluation.score.label` | the `gen_ai_evaluation_score_label` label on the results counter |
| `gen_ai.evaluation.explanation` | **never read.** It's free text. |
| `gen_ai.response.id` | the dedupe key for evaluated operations (2d) |

**Operation attributes** (model, provider, agent, operation) come from
different places depending on the input:
- **Span events** inherit them from their span.
- **Log records** use the record's own attributes. A log record can't be
  joined to its span without state, so coverage SLOs that filter on, say,
  `gen_ai_request_model` need the evaluator to copy that attribute onto the
  event. The Phase 4 SDK does this, and the README says so.

### 2b. Inference spans → cost per request (and optional TTFT)

An inference span is a span whose `gen_ai.operation.name` is in
`inference_operations` (default: `chat`, `text_completion`,
`generate_content`, `embeddings`).

The cost uses these token counts. Semconv v0.1.0 says input includes
cached tokens and output includes reasoning tokens:

```
uncached_input = input_tokens - cache_read.input_tokens - cache_write.input_tokens
cost = uncached_input   * price.input
     + cache_read       * price.cache_read_input   (defaults to price.input)
     + cache_write      * price.cache_write_input  (defaults to price.input)
     + output_tokens    * price.output
     (all prices per 1M tokens)
```

- The model key is `gen_ai.response.model`, falling back to
  `gen_ai.request.model`, together with `gen_ai.provider.name`.
- **Missing token counts:** a span with no `input_tokens` and no
  `output_tokens` gets no cost observation, and it's counted.
- **Derived TTFT (opt-in):** `derive.time_to_first_chunk: true` observes the
  `gen_ai.response.time_to_first_chunk` span attribute into
  `gen_ai.client.inference.time_to_first_chunk`. It's off by default,
  because instrumentations that already emit the metric would produce
  duplicates.

### 2c. Agent spans → cost per task

- **The task root** is the outermost `invoke_agent` span: one whose
  ancestors in the same trace include no `invoke_agent` span. A span with
  the `sloe.task.id` attribute overrides this. All spans that carry the same
  value form one task, even across traces.
- **A task's cost** is the sum of the request costs of the inference spans
  under the root (or with the same `sloe.task.id`). It is observed into
  `sloe.gen_ai.task.cost.usd` with the root's `gen_ai.agent.name`.

**Buffering.** This is the same constraint the tail-sampling processor has.
All spans of a trace must reach the same Collector instance, so a scaled-out
deployment needs the `loadbalancing` exporter routing by trace ID in front of
it. The README says so. The buffer holds per-trace parent links, inference
costs and agent flags:
- **Flushing:** a task is emitted once its root span has ended and
  `tasks.settle_time` (default 30s) has passed with no new spans for the trace.
- **Limits:** `tasks.max_traces` (default 10,000) and
  `tasks.max_spans_per_trace` (default 2,000). When a limit is hit, the oldest
  trace is evicted, and dropped spans are counted.
- **Late spans:** spans for a trace that has already been emitted are counted
  as late and not added.

### 2d. Tool spans (optional)

`derive.execute_tool_duration: true` observes `execute_tool` span durations
into `gen_ai.execute_tool.duration`, with `error.type` taken from the
attribute or, failing that, from an Error span status. It's off by default
for the same duplication reason as TTFT. When it's on, the Phase 1
`toolSuccess` rules work with traces alone.

## 3. Outputs

Every name, unit and bucket comes from `pkg/semconv`:

| Metric (`underscore` Prometheus name) | Kind | Attributes (from `Metric.Attrs`, filtered by the allowlist) |
|---|---|---|
| `sloe.gen_ai.request.cost.usd` → `sloe_gen_ai_request_cost_usd` | histogram | operation, provider, request model, response model, agent name |
| `sloe.gen_ai.task.cost.usd` → `sloe_gen_ai_task_cost_usd` | histogram | agent name |
| `sloe.gen_ai.evaluation.score` → `sloe_gen_ai_evaluation_score` | histogram | evaluation name + operation attributes |
| `sloe.gen_ai.evaluation.results` → `..._results_total` | counter | evaluation name, score label + operation attributes |
| `sloe.gen_ai.evaluation.evaluated_operations` → `..._evaluated_operations_total` | counter | evaluation name + operation attributes |
| `gen_ai.client.inference.time_to_first_chunk` (opt-in) | histogram | semconv attributes |
| `gen_ai.execute_tool.duration` (opt-in) | histogram | semconv attributes |

- **Per-request and per-task cost are two metrics**, not one metric with a
  `per` label. That matches the accepted Phase 1 design and the generated
  rules. The phase prompt suggested a `per` label instead.
- **Resource attributes** are passed through on the output resource, so the
  backend's `promote_resource_attributes` behaves the same as for any other
  metric. That covers `service.name`, `deployment.environment.name` and the
  rest.
- **Temporality** is cumulative. The connector keeps sums and histograms per
  attribute set and flushes every `metrics_flush_interval` (default 15s), the
  same way spanmetrics does.

**Evaluated operations dedupe.** Each operation is counted once per
evaluator. The key is the trace and span ID for span events, and
`gen_ai.response.id` (or the trace and span ID) for log records. Keys are kept
in a bounded LRU: `evaluations.max_tracked_operations`, default 100,000, with
`evaluations.dedupe_window` of 1h. An event with no key is counted every time,
and that's documented.

### Label enforcement

- **Allowed keys:** output attributes are `Metric.Attrs` intersected with
  `pkg/labels`. Nothing else from a span, event or log is ever copied, and
  explanations, messages, prompts and IDs are never read.
- **Value checks:** a value longer than 128 bytes, or one containing
  whitespace or control characters, is replaced with `_invalid` and counted.
  This guards against misinstrumentation, such as free text in
  `gen_ai.agent.name`.
- **Series cap:** each metric is capped at `max_series_per_metric` (default
  10,000) attribute sets. New sets beyond the cap are dropped and counted.

### Self-metrics

These go through the Collector's own telemetry, `otelcol_sloe_*`:

| Self-metric | Counts |
|---|---|
| `unknown_model_total{gen_ai_provider_name, gen_ai_request_model}` | inference spans with no price entry. There's no guessing, and no cost observation. |
| `missing_tokens_total` | inference spans with no token counts |
| `evaluations_dropped_total{reason}` | evaluation events dropped. Reasons: `no_name`, `no_value_or_label` |
| `task_spans_dropped_total{reason}` | spans dropped by the task buffer. Reasons: `max_traces`, `max_spans` |
| `task_spans_late_total` | spans that arrived after their task was emitted |
| `invalid_label_values_total{attribute}` | values replaced with `_invalid` |
| `series_limit_dropped_total{metric}` | attribute sets dropped by the series cap |

## 4. Price table

A user-supplied YAML file (`price_table:` path), loaded at start:

```yaml
# Example only; these prices are NOT maintained by sloe. Use your contract prices.
currency: USD
prices:
  - provider: openai
    model: gpt-4o
    match: exact            # exact (default) | prefix (dated model versions)
    effective_from: 2025-01-01
    per_million_tokens:
      input: 2.50
      output: 10.00
      cache_read_input: 1.25
  - provider: anthropic
    model: claude-sonnet-4
    match: prefix
    effective_from: 2025-05-22
    per_million_tokens: {input: 3.00, output: 15.00, cache_read_input: 0.30, cache_write_input: 3.75}
```

- **Lookup:** an exact match first, then the longest prefix. Within those,
  the entry with the latest `effective_from` at or before the span's end time.
- **Validation at start:** duplicate keys, negative prices, a currency other
  than USD, and unknown fields are all startup errors, reported with the
  entry's index.
- sloe ships `connector/examples/prices.example.yaml` only. It's clearly
  marked as illustrative and not maintained.

## 5. Buckets

- **Defaults** come from `pkg/semconv`, which also holds the compiler's
  bucket-boundary checks. Both sides share one source.
- **Overrides:** `buckets.<metric>` in the connector config can change them.
- **Mismatch warning:** `sloe validate` and `sloe generate` gain a
  `--connector-config <file>` flag that reads the bucket overrides. Without
  it, an override the compiler doesn't know about would make the "threshold
  is not a bucket boundary" check silently wrong (open question C2).

## 6. Configuration

```yaml
connectors:
  sloe:
    price_table: /etc/sloe/prices.yaml
    metrics_flush_interval: 15s
    inference_operations: [chat, text_completion, generate_content, embeddings]
    tasks: {settle_time: 30s, max_traces: 10000, max_spans_per_trace: 2000}
    evaluations: {dedupe_window: 1h, max_tracked_operations: 100000}
    derive: {time_to_first_chunk: false, execute_tool_duration: false}
    buckets: {}                 # e.g. evaluation_score: [0.5, 0.7, 0.9, 1]
    max_series_per_metric: 10000
service:
  pipelines:
    traces:  {receivers: [otlp], exporters: [sloe]}
    logs:    {receivers: [otlp], exporters: [sloe]}
    metrics: {receivers: [sloe], processors: [batch], exporters: [prometheus]}
```

## 7. Tests

1. **Unit tests:** table-driven, on pdata inputs, for:
   - the cost formula, with and without cache tokens;
   - price lookup (exact, prefix, effective dates, unknown model);
   - the label allowlist and invalid values;
   - evaluation parsing for both log records and span events;
   - evaluated-operation dedupe;
   - task assembly: nested agents, `sloe.task.id`, settle and eviction, late spans;
   - the series cap and the self-metric counts.
2. **Golden metric output:** pmetric JSON with normalized timestamps, for
   fixture traces and logs under `connector/testdata/`.
3. **Name contract:** every emitted metric and attribute is in `pkg/semconv`.
   Their Prometheus names, as computed by `prometheus/otlptranslator` in both
   strategies, match `Metric.Base(underscore|utf8)`.
4. **e2e, in-process, in CI:**
   - Fixture OTLP traces and logs go through the real connector.
   - The resulting cumulative metrics become promtool `input_series`, with
     names translated by `otlptranslator`.
   - The rules from `sloe generate` for an e2e spec are then checked with
     `promtool test rules`: each SLI's recorded error ratio must equal the
     ratio planted in the fixtures. This tests the whole chain, connector to
     rules, without containers.
5. **Collector build:** ocb builds the distribution in CI, and a smoke test
   starts it with `--dry-run` against the example config.
6. **Nightly e2e (optional, ask first):** docker compose with `otelcol-sloe`,
   Prometheus 3.5 and Grafana 12, using telemetrygen or a small replay tool.
   It checks:
   - the rules load;
   - the alerts fire on a planted error burst;
   - the dashboards import, and every panel query runs without errors.

   This also covers the live Grafana check left open in design 0003.

## 8. Commits (after approval)

1. refactor: move `internal/semconv` and `internal/labels` to `pkg/`.
2. connector: module skeleton, config with validation, factory, ocb manifest. CI jobs for the module.
3. connector: the price table and the cost-per-request path.
4. connector: evaluation results, the score histogram, evaluated-operations dedupe.
5. connector: the task buffer and cost per task.
6. connector: opt-in derived TTFT and tool duration, the series cap, self-metrics.
7. connector: goldens, the name-contract test, and the in-process e2e with promtool.
8. compiler: `--connector-config` for bucket overrides.
9. docs: the connector README (deployment, load balancing by trace ID, the price table).

## 9. Open questions

- **C1 Dependencies:** approve the list in section 1 (Collector v1.72.0 /
  v0.166.0, plus `prometheus/otlptranslator` for tests)?
- **C2 Bucket overrides:** do you want the compiler's `--connector-config`
  flag (section 5)? The alternative is to not allow overrides in v1alpha1 at
  all. I recommend the flag.
- **C3 Nightly compose e2e:** I can't run Docker in this environment, so its
  first CI run would be its first real test. Add it now, or after the
  connector is stable?
- **C4 Evaluation operation attributes:** log-record evaluations only carry
  the attributes the evaluator sets on them. Is relying on the Phase 4 SDK
  to copy them acceptable? The alternative is a stateful join of log records
  to spans by trace and span ID, which is bounded like the task buffer but
  adds latency and memory.

## 10. Implementation notes (Phase 3)

These are the changes from the text above, made while implementing:

- **Self-metric labels.** There are no labels other than `reason`.
  `unknown_model_total` is a plain counter, without provider and model
  labels: a self-metric shouldn't take on the cardinality of the input.
- **Unpriced tasks.** A task with any unpriced inference span is not recorded
  (`otelcol_sloe_tasks_unpriced`), because a partial sum would understate
  the cost.
- **Tool span errors.** A tool span with an Error status and no `error.type`
  gets `error.type=_OTHER`, the semconv fallback value.
- **Bucket keys** live in `pkg/semconv` (`BucketKeys`, `Buckets`), shared
  by the connector, `sloe validate` and `sloe generate`. `ir.BuildWith` uses
  them for the evalScore bucket below `minScore`.
- **The ocb manifest** names the import `sloeconnector`. The import path ends
  in `/connector`, which would otherwise collide with the core `connector`
  package in the generated code.
- **The Prometheus exporter** example uses `resource_constant_labels`,
  because `resource_to_telemetry_conversion` is disabled behind a feature gate
  in v0.166.0.
- **Linting.** The connector module needs golangci-lint built with Go 1.26.
  CI uses v2.15.0 for both modules.
- **Name contract result.** Prometheus' `otlptranslator` v1.0.0 agrees with
  `pkg/semconv` for every metric, in both `UnderscoreEscapingWithSuffixes`
  and `NoUTF8EscapingWithSuffixes`. This settles the `utf8` caveat from design
  0002.
- **Not run here.** The environment's permission policy doesn't allow
  starting long-running servers, so the built `otelcol-sloe` was checked with
  `validate`, not by running it. The compose e2e stays deferred (C3).
