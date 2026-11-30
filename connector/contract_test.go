package sloeconnector

import (
	"testing"

	"github.com/prometheus/otlptranslator"
	"go.opentelemetry.io/collector/pdata/pmetric"

	"github.com/k8capsule/sloeval/pkg/semconv"
)

// emitAll produces every metric the connector can emit.
func emitAll(t *testing.T) pmetric.Metrics {
	t.Helper()
	e, _ := newTestEngine(func(c *Config) { c.Derive = DeriveConfig{TimeToFirstChunk: true, ExecuteToolDuration: true} })
	e.ConsumeTraces(traces(res,
		agent(1, 1, 0, "a", nil),
		chat(1, 2, 1, map[string]any{"gen_ai.usage.input_tokens": 100, "gen_ai.response.time_to_first_chunk": 0.2}),
		spanDef{trace: 1, id: 3, parent: 1, op: "execute_tool", attrs: map[string]any{"gen_ai.tool.name": "search"}},
	), t0)
	e.ConsumeLogs(logs(res, logDef{attrs: eval("helpfulness", 0.9, "pass")}), t0)
	return e.Shutdown(t0)
}

func promType(m pmetric.Metric) otlptranslator.MetricType {
	if m.Type() == pmetric.MetricTypeHistogram {
		return otlptranslator.MetricTypeHistogram
	}
	return otlptranslator.MetricTypeMonotonicCounter
}

// TestNameContract: every emitted metric is defined in pkg/semconv with the
// same kind and unit, every attribute is one the metric declares, and
// Prometheus' own OTLP translator produces exactly the names the compiler's
// rules query, in both naming modes.
func TestNameContract(t *testing.T) {
	byName := map[string]semconv.Metric{}
	for _, m := range semconv.All {
		byName[m.Name] = m
	}
	md := emitAll(t)
	seen := map[string]bool{}
	under := otlptranslator.NewMetricNamer("", otlptranslator.UnderscoreEscapingWithSuffixes)
	utf8 := otlptranslator.NewMetricNamer("", otlptranslator.NoUTF8EscapingWithSuffixes)
	labelNamer := otlptranslator.LabelNamer{}
	for i := 0; i < md.ResourceMetrics().Len(); i++ {
		ms := md.ResourceMetrics().At(i).ScopeMetrics().At(0).Metrics()
		for j := 0; j < ms.Len(); j++ {
			m := ms.At(j)
			seen[m.Name()] = true
			def, ok := byName[m.Name()]
			if !ok {
				t.Errorf("%s is not defined in pkg/semconv", m.Name())
				continue
			}
			if m.Unit() != string(def.Unit) {
				t.Errorf("%s: unit %q, semconv says %q", m.Name(), m.Unit(), def.Unit)
			}
			if (m.Type() == pmetric.MetricTypeHistogram) != (def.Kind == semconv.Histogram) {
				t.Errorf("%s: kind mismatch", m.Name())
			}
			pm := otlptranslator.Metric{Name: m.Name(), Unit: m.Unit(), Type: promType(m)}
			for _, c := range []struct {
				namer otlptranslator.MetricNamer
				mode  semconv.Naming
			}{{under, semconv.NamingUnderscore}, {utf8, semconv.NamingUTF8}} {
				got, err := c.namer.Build(pm)
				if err != nil {
					t.Fatal(err)
				}
				if want := def.Base(c.mode); got != want {
					t.Errorf("%s (%s): Prometheus names it %q, the compiler queries %q", m.Name(), c.mode, got, want)
				}
			}
			declared := map[string]bool{}
			for _, a := range def.Attrs {
				declared[a] = true
			}
			forEachAttr(m, func(k string) {
				if !declared[k] && k != semconv.AttrErrorType {
					t.Errorf("%s carries undeclared attribute %q", m.Name(), k)
				}
				got, err := labelNamer.Build(k)
				if err != nil {
					t.Fatal(err)
				}
				if got != semconv.PromLabel(k) {
					t.Errorf("label %s: Prometheus %q, compiler %q", k, got, semconv.PromLabel(k))
				}
			})
		}
	}
	for _, m := range []semconv.Metric{semconv.CostPerRequest, semconv.CostPerTask, semconv.EvaluationScore,
		semconv.EvaluationResults, semconv.EvaluatedOperations, semconv.ClientTimeToFirstChunk, semconv.ExecuteToolDuration} {
		if !seen[m.Name] {
			t.Errorf("%s was not emitted by the contract fixture", m.Name)
		}
	}
}

func forEachAttr(m pmetric.Metric, fn func(string)) {
	visit := func(get func(int) map[string]any, n int) {
		for i := 0; i < n; i++ {
			for k := range get(i) {
				fn(k)
			}
		}
	}
	switch m.Type() {
	case pmetric.MetricTypeHistogram:
		dps := m.Histogram().DataPoints()
		visit(func(i int) map[string]any { return dps.At(i).Attributes().AsRaw() }, dps.Len())
	case pmetric.MetricTypeSum:
		dps := m.Sum().DataPoints()
		visit(func(i int) map[string]any { return dps.At(i).Attributes().AsRaw() }, dps.Len())
	}
}

// TestAllSemconvNamesMatchPrometheus checks every metric the compiler queries,
// including those only instrumentations emit.
func TestAllSemconvNamesMatchPrometheus(t *testing.T) {
	for _, mode := range []struct {
		s otlptranslator.TranslationStrategyOption
		n semconv.Naming
	}{{otlptranslator.UnderscoreEscapingWithSuffixes, semconv.NamingUnderscore}, {otlptranslator.NoUTF8EscapingWithSuffixes, semconv.NamingUTF8}} {
		namer := otlptranslator.NewMetricNamer("", mode.s)
		for _, m := range semconv.All {
			typ := otlptranslator.MetricType(otlptranslator.MetricTypeHistogram)
			if m.Kind == semconv.Counter {
				typ = otlptranslator.MetricTypeMonotonicCounter
			}
			got, err := namer.Build(otlptranslator.Metric{Name: m.Name, Unit: string(m.Unit), Type: typ})
			if err != nil {
				t.Fatal(err)
			}
			if want := m.Base(mode.n); got != want {
				t.Errorf("%s (%s): Prometheus %q, compiler %q", m.Name, mode.n, got, want)
			}
		}
	}
}
