package sloeconnector

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/otlptranslator"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.yaml.in/yaml/v3"

	"github.com/k8capsule/sloeval/internal/backend/prometheus"
	"github.com/k8capsule/sloeval/internal/ir"
	"github.com/k8capsule/sloeval/internal/validate"
)

// Planted per-minute traffic and the error ratio each SLI must report.
const (
	minutes = 20
	evalAt  = 18 * time.Minute
)

var wantRatios = map[string]float64{
	"request-cost": 0.2, // 2 of 10 requests above $0.01
	"task-cost":    0.2, // 1 of 5 tasks above $0.05
	"helpfulness":  0.3, // 3 of 10 scores below 0.7
	"groundedness": 0.2, // 2 of 10 labels not "grounded"
	"ttft":         0.1, // 1 of 10 first chunks slower than 0.64s
	"tools":        0.1, // 1 of 10 tool calls failed
}

// minuteOfTraffic builds one minute of spans and evaluation events.
func minuteOfTraffic(m int) ([]spanDef, []logDef) {
	var spans []spanDef
	base := byte(m*10%250 + 1)
	// 5 tasks per minute, each an agent with two chat calls (10 requests).
	// Task 0 is expensive: both its requests cost $0.08 (10k output tokens).
	for task := 0; task < 5; task++ {
		tr := base + byte(task)
		spans = append(spans, agent(tr, 1, 0, "support", nil))
		for r := byte(0); r < 2; r++ {
			tok := tokens(1000, 0) // $0.002
			if task == 0 {
				tok = tokens(0, 10000) // $0.08
			}
			tok["gen_ai.response.time_to_first_chunk"] = 0.32
			if task == 1 && r == 0 {
				tok["gen_ai.response.time_to_first_chunk"] = 1.28
			}
			spans = append(spans, chat(tr, 2+r, 1, tok))
		}
		// two tool calls per task, one failure per minute
		for c := byte(0); c < 2; c++ {
			spans = append(spans, spanDef{trace: tr, id: 4 + c, parent: 1, op: "execute_tool",
				attrs: map[string]any{"gen_ai.tool.name": "search"}, errStatus: task == 2 && c == 0})
		}
	}
	var recs []logDef
	for i := 0; i < 10; i++ {
		score := 0.9
		if i < 3 {
			score = 0.3
		}
		label := "grounded"
		if i < 2 {
			label = "ungrounded"
		}
		recs = append(recs,
			logDef{attrs: eval("helpfulness", score, "", "gen_ai.response.id", fmt.Sprintf("m%d-r%d", m, i))},
			logDef{attrs: eval("groundedness", nil, label, "gen_ai.response.id", fmt.Sprintf("m%d-r%d", m, i))})
	}
	return spans, recs
}

// sample is one Prometheus series value at a minute index.
type promSeries struct {
	name   string
	labels map[string]string
	values map[int]float64
}

// toProm converts cumulative OTLP metrics into Prometheus series exactly as
// OTLP ingestion would, using Prometheus' own translator and promoting the
// deployment.environment.name resource attribute.
func toProm(md pmetric.Metrics, minute int, out map[string]*promSeries) error {
	namer := otlptranslator.NewMetricNamer("", otlptranslator.UnderscoreEscapingWithSuffixes)
	ln := otlptranslator.LabelNamer{}
	put := func(name string, labels map[string]string, v float64) {
		keys := make([]string, 0, len(labels))
		for k := range labels {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var parts []string
		for _, k := range keys {
			parts = append(parts, k+"="+strconv.Quote(labels[k]))
		}
		id := name + "{" + strings.Join(parts, ",") + "}"
		s, ok := out[id]
		if !ok {
			s = &promSeries{name: name, labels: labels, values: map[int]float64{}}
			out[id] = s
		}
		s.values[minute] = v
	}
	for i := 0; i < md.ResourceMetrics().Len(); i++ {
		rm := md.ResourceMetrics().At(i)
		promoted := map[string]string{}
		if v, ok := rm.Resource().Attributes().Get("deployment.environment.name"); ok {
			promoted["deployment_environment_name"] = v.AsString()
		}
		ms := rm.ScopeMetrics().At(0).Metrics()
		for j := 0; j < ms.Len(); j++ {
			m := ms.At(j)
			labelsOf := func(a pcommon.Map) (map[string]string, error) {
				l := map[string]string{}
				for k, v := range promoted {
					l[k] = v
				}
				var err error
				a.Range(func(k string, v pcommon.Value) bool {
					var name string
					name, err = ln.Build(k)
					l[name] = v.AsString()
					return err == nil
				})
				return l, err
			}
			switch m.Type() {
			case pmetric.MetricTypeHistogram:
				base, err := namer.Build(otlptranslator.Metric{Name: m.Name(), Unit: m.Unit(), Type: otlptranslator.MetricTypeHistogram})
				if err != nil {
					return err
				}
				for d := 0; d < m.Histogram().DataPoints().Len(); d++ {
					dp := m.Histogram().DataPoints().At(d)
					l, err := labelsOf(dp.Attributes())
					if err != nil {
						return err
					}
					put(base+"_count", l, float64(dp.Count()))
					put(base+"_sum", l, dp.Sum())
					var cum uint64
					bounds, counts := dp.ExplicitBounds().AsRaw(), dp.BucketCounts().AsRaw()
					for b := range counts {
						cum += counts[b]
						le := "+Inf"
						if b < len(bounds) {
							le = strconv.FormatFloat(bounds[b], 'f', -1, 64)
						}
						bl := map[string]string{"le": le}
						for k, v := range l {
							bl[k] = v
						}
						put(base+"_bucket", bl, float64(cum))
					}
				}
			case pmetric.MetricTypeSum:
				name, err := namer.Build(otlptranslator.Metric{Name: m.Name(), Unit: m.Unit(), Type: otlptranslator.MetricTypeMonotonicCounter})
				if err != nil {
					return err
				}
				for d := 0; d < m.Sum().DataPoints().Len(); d++ {
					dp := m.Sum().DataPoints().At(d)
					l, err := labelsOf(dp.Attributes())
					if err != nil {
						return err
					}
					put(name, l, float64(dp.IntValue()))
				}
			}
		}
	}
	return nil
}

func promtool(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("PROMTOOL"); p != "" {
		return p
	}
	for _, p := range []string{"../.tools/promtool"} {
		if _, err := os.Stat(p); err == nil {
			abs, _ := filepath.Abs(p)
			return abs
		}
	}
	if p, err := exec.LookPath("promtool"); err == nil {
		return p
	}
	if os.Getenv("SLOE_REQUIRE_PROMTOOL") != "" {
		t.Fatal("promtool not found (run make promtool, or set PROMTOOL)")
	}
	t.Skip("promtool not found; run `make promtool` to enable the e2e test")
	return ""
}

// TestE2EConnectorToRules runs planted traffic through the connector,
// translates its output the way Prometheus' OTLP ingestion does, and checks
// with promtool that the rules from `sloe generate` record the planted
// error ratio for every SLI.
func TestE2EConnectorToRules(t *testing.T) {
	pt := promtool(t)
	prices, err := LoadPriceTable("testdata/e2e-prices.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg := createDefaultConfig()
	cfg.Derive = DeriveConfig{TimeToFirstChunk: true, ExecuteToolDuration: true}
	e := NewEngine(cfg, prices, &Stats{})
	series := map[string]*promSeries{}
	resource := map[string]any{"service.name": "support-agent", "deployment.environment.name": "prod"}
	for m := 0; m <= minutes; m++ {
		now := t0.Add(time.Duration(m) * time.Minute)
		spans, recs := minuteOfTraffic(m)
		e.ConsumeTraces(traces(resource, spans...), now)
		e.ConsumeLogs(logs(resource, recs...), now)
		if err := toProm(e.Flush(now.Add(59*time.Second)), m, series); err != nil {
			t.Fatal(err)
		}
	}

	// Compile the e2e spec with the real compiler.
	data, err := os.ReadFile("testdata/e2e-spec.yaml")
	if err != nil {
		t.Fatal(err)
	}
	res, err := validate.Run([]validate.Input{{Name: "e2e-spec.yaml", Data: data}})
	if err != nil || !res.OK() {
		t.Fatalf("spec invalid: %v %v", err, res.Diagnostics)
	}
	spec, err := ir.Build(res.Docs[0].AISLO)
	if err != nil {
		t.Fatal(err)
	}
	rules, err := prometheus.Rules(spec, prometheus.Options{})
	if err != nil {
		t.Fatal(err)
	}

	type inputSerie struct {
		Series string `yaml:"series"`
		Values string `yaml:"values"`
	}
	type sample struct {
		Labels string  `yaml:"labels"`
		Value  float64 `yaml:"value"`
	}
	type exprTest struct {
		Expr       string   `yaml:"expr"`
		EvalTime   string   `yaml:"eval_time"`
		ExpSamples []sample `yaml:"exp_samples"`
	}
	var inputs []inputSerie
	ids := make([]string, 0, len(series))
	for id := range series {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		s := series[id]
		var vals []string
		for m := 0; m <= minutes; m++ {
			if v, ok := s.values[m]; ok {
				vals = append(vals, strconv.FormatFloat(v, 'f', -1, 64))
			} else {
				vals = append(vals, "_")
			}
		}
		inputs = append(inputs, inputSerie{Series: id, Values: strings.Join(vals, " ")})
	}
	var tests []exprTest
	for _, slo := range spec.SLOs {
		want, ok := wantRatios[slo.Name]
		if !ok {
			t.Fatalf("no planted ratio for %s", slo.Name)
		}
		var lbl []string
		for k, v := range slo.SeriesLabels() {
			lbl = append(lbl, k+"="+strconv.Quote(v))
		}
		sort.Strings(lbl)
		tests = append(tests, exprTest{
			Expr:       fmt.Sprintf(`abs(sloe:sli_error:ratio_rate5m{sloe_id=%q} - %v) < bool 1e-9`, slo.ID, want),
			EvalTime:   evalAt.String(),
			ExpSamples: []sample{{Labels: "{" + strings.Join(lbl, ", ") + "}", Value: 1}},
		})
	}
	testFile := map[string]any{
		"rule_files":          []string{"rules.yaml"},
		"evaluation_interval": "1m",
		"tests": []map[string]any{{
			"name":             "connector output drives the generated rules",
			"interval":         "1m",
			"input_series":     inputs,
			"promql_expr_test": tests,
		}},
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "rules.yaml"), rules, 0o644); err != nil {
		t.Fatal(err)
	}
	tb, err := yaml.Marshal(testFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "test.yaml"), tb, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(pt, "test", "rules", filepath.Join(dir, "test.yaml")).CombinedOutput()
	if err != nil {
		t.Fatalf("promtool test rules failed:\n%s", out)
	}
}
