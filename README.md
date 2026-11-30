# sloeval

`sloe` is an SLO compiler for LLM and agent systems. You write one AISLO
spec, and `sloe` generates:
- Prometheus recording rules;
- multi-window multi-burn-rate alerts (the Google SRE Workbook model), with
  `promtool` unit tests for every alert;
- Alertmanager routing;
- Grafana dashboards.

Prometheus or Mimir does the runtime work; there is no sloe server in the
request path.

Besides latency (time to first token, end to end) and error ratio, it has
SLI templates for AI systems:
- cost per request or task;
- evaluation scores from OpenTelemetry `gen_ai.evaluation.result` events;
- evaluation coverage;
- tool success;
- LLM-judge agreement with human labels.

Metric names follow the
[OpenTelemetry GenAI semantic conventions](https://github.com/open-telemetry/semantic-conventions-genai)
(pinned to v0.1.0).

Metrics that instrumentations don't emit come from the
[sloe OpenTelemetry Collector connector](connector/README.md): cost per
request and task (token usage × your price table) and evaluation results.

> Status: early development (`v1alpha1`). The Python SDK and the Kubernetes
> operator are planned.

## Quick start

**1. Install.** Use a release binary, the container image, or Go:

```sh
go install github.com/k8capsule/sloeval/cmd/sloe@latest
# or
docker run --rm -v "$PWD:/work" -w /work ghcr.io/k8capsule/sloe:latest validate specs/
```

**2. Write a spec.** A minimal one:

```yaml
apiVersion: sloeval.com/v1alpha1
kind: AISLO
metadata:
  name: chat
spec:
  service: chat
  labels: {team: ml}
  slos:
    - name: ttft
      objective: 99
      sli:
        latency: {stage: ttft, threshold: 0.64s}
    - name: helpfulness
      objective: 90
      sli:
        evalScore: {evaluator: helpfulness, minScore: 0.7}
```

The same document works as a plain file or as a Kubernetes custom resource.
[`examples/specs/support-agent.yaml`](examples/specs/support-agent.yaml)
uses every SLI kind.

**3. Validate and generate:**

```sh
sloe validate specs/
sloe generate -o out specs/
```

`out/` then contains:
- `prometheus/<id>.rules.yaml`: recording rules and alerts;
- `prometheus/<id>.test.yaml`: promtool tests for every alert;
- `alertmanager/routes.yaml`: a routing snippet with placeholder receivers;
- `grafana/<id>.json`: one dashboard per spec;
- `grafana/overview.json`: one dashboard across all specs.

**4. Test and load the rules:**

```sh
promtool check rules out/prometheus/*.rules.yaml
promtool test rules out/prometheus/*.test.yaml
# Prometheus: add out/prometheus/*.rules.yaml to rule_files and reload.
# Mimir:
mimirtool rules load out/prometheus/*.rules.yaml
```

**5. Route alerts.** Merge `out/alertmanager/routes.yaml` into your
Alertmanager config, then add integrations to the placeholder receivers.

**6. Import the dashboards.** Use Grafana's UI (Dashboards -> New -> Import),
file provisioning, or the HTTP API. Each dashboard asks for a Prometheus
datasource through its `datasource` variable.

## Reference

- [SLI reference](docs/sli-reference.md): the exact PromQL for every SLI kind.
- [Metric labels](docs/labels.md): the allowlist, and why it exists.
- [Design documents](docs/design).

## Requirements on your telemetry

- Classic histograms (`_bucket`/`_count`). Thresholds should sit on bucket
  boundaries; `sloe validate` warns when they don't.
- If your selectors use `service_name` or `deployment_environment_name`,
  promote those resource attributes to labels in your OTLP ingestion config
  (Prometheus `otlp.promote_resource_attributes`).
- Labels are restricted to an allowlist of bounded-cardinality keys. Prompts,
  user IDs and other free text are rejected.

## Development

```sh
make build test lint      # golangci-lint v2
make golden               # regenerate golden files (UPDATE_GOLDEN=1)
make promtool promtool-check
```

See [CONTRIBUTING.md](CONTRIBUTING.md). Licensed under Apache-2.0.
