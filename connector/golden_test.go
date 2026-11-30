package sloeconnector

import (
	"bytes"
	"encoding/json"
	"testing"

	"go.opentelemetry.io/collector/pdata/pmetric"

	"github.com/k8capsule/sloeval/internal/golden"
)

// TestGoldenOutput pins the exact OTLP metrics (names, units, attributes,
// bucket bounds, temporality) for a fixture covering every metric.
func TestGoldenOutput(t *testing.T) {
	b, err := (&pmetric.JSONMarshaler{}).MarshalMetrics(emitAll(t))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := json.Indent(&out, b, "", "  "); err != nil {
		t.Fatal(err)
	}
	out.WriteByte('\n')
	golden.Check(t, "testdata/metrics.golden.json", out.Bytes())
}
