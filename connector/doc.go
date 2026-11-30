// Package sloeconnector is an OpenTelemetry Collector connector (type
// "sloe") that turns GenAI traces and gen_ai.evaluation.result events into
// the metrics read by rules generated with `sloe generate`: cost per request
// and per task, evaluation scores, results and coverage, and optionally
// time to first chunk and tool durations derived from spans.
//
// Names, attributes and buckets come from github.com/k8capsule/sloeval/pkg/semconv
// and labels from pkg/labels, shared with the compiler. See
// docs/design/0004-connector.md.
package sloeconnector
