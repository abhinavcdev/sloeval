package grafana

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/abhinavcdev/sloeval/internal/backend/prometheus"
	"github.com/abhinavcdev/sloeval/internal/ir"
	"github.com/abhinavcdev/sloeval/internal/semconv"
)

type sized struct {
	panel Panel
	w     int
}

const rateWindow = "$__rate_interval"

var (
	errorTypeLabel  = semconv.PromLabel(semconv.AttrErrorType)
	toolNameLabel   = semconv.PromLabel(semconv.AttrToolName)
	scoreLabelLabel = semconv.PromLabel(semconv.AttrEvaluationScoreLabel)
)

// q renders sum by (by...) (fn(series[window])) for a series with extra matchers.
type q struct {
	n     semconv.Naming
	model bool
}

func (q q) sel(s ir.Series, extra ...ir.Matcher) string {
	ms := slices.Clone(s.Matchers)
	ms = append(ms, extra...)
	if q.model && s.Metric.Carries(modelLabel) {
		ms = append(ms, ir.Matcher{Label: modelLabel, Op: ir.Re, Value: "$model"})
	}
	slices.SortStableFunc(ms, func(a, b ir.Matcher) int { return strings.Compare(a.Label, b.Label) })
	s.Matchers = ms
	return prometheus.SeriesSelector(s, q.n)
}

func (q q) sum(fn string, s ir.Series, by []string, window string, extra ...ir.Matcher) string {
	agg := "sum"
	if len(by) > 0 {
		names := make([]string, len(by))
		for i, b := range by {
			names[i] = prometheus.LabelName(b, q.n)
		}
		agg += " by (" + strings.Join(names, ", ") + ")"
	}
	return fmt.Sprintf("%s (%s(%s[%s]))", agg, fn, q.sel(s, extra...), window)
}

func with(s ir.Series, suffix ir.Suffix) ir.Series {
	s.Suffix = suffix
	return s
}

func thresholdLine(v float64) *Thresholds {
	return &Thresholds{Mode: "absolute", Steps: []Step{{"green", nil}, {"red", f(v)}}}
}

func ts(title, desc, unit string, targets []Target, thr *Thresholds, stacked bool) Panel {
	custom := map[string]any{"fillOpacity": 0, "lineWidth": 1}
	if thr != nil {
		custom["thresholdsStyle"] = map[string]any{"mode": "dashed"}
	}
	if stacked {
		custom["stacking"] = map[string]any{"mode": "normal"}
		custom["fillOpacity"] = 30
	}
	for i := range targets {
		targets[i].Range = true
	}
	return Panel{
		Type: "timeseries", Title: title, Description: desc, Targets: targets,
		FieldConfig: &FieldConfig{Defaults: FieldDefaults{Unit: unit, Min: f(0), Thresholds: thr, Custom: custom}, Overrides: []any{}},
		Options:     tsOptions(),
	}
}

func quantiles(q q, bucket ir.Series, legendUnit string) []Target {
	var out []Target
	for _, p := range []string{"0.5", "0.9", "0.99"} {
		out = append(out, Target{
			Expr:         fmt.Sprintf("histogram_quantile(%s, %s)", p, q.sum("rate", bucket, []string{"le"}, rateWindow)),
			LegendFormat: "p" + strings.TrimPrefix(p, "0.") + legendUnit,
		})
	}
	out[0].LegendFormat = "p50" + legendUnit
	out[1].LegendFormat = "p90" + legendUnit
	out[2].LegendFormat = "p99" + legendUnit
	return out
}

// detailPanels returns the SLI-kind-specific panels, built from the IR's
// source series so they read exactly what the recording rules read.
func detailPanels(slo *ir.SLO, n semconv.Naming, model bool) []sized {
	q := q{n: n, model: model}
	total := slo.SLI.Total[0].Series
	id := func(rec string) string { return prometheus.IDSelector(rec, slo) }
	notErr := ir.Matcher{Label: errorTypeLabel, Op: ir.Neq, Value: ""}

	switch slo.SLI.Kind {
	case "latency":
		thr := leValue(slo.SLI.Bad[1].Series.Matchers)
		return []sized{{ts("Latency percentiles", fmt.Sprintf("Successful requests; the dashed line is the SLO threshold (%ss).", ir.FormatFloat(thr)),
			"s", quantiles(q, with(total, ir.SuffixBucket), ""), thresholdLine(thr), false), 24}}

	case "errorRatio":
		return []sized{
			{ts("Errors by type", "Failed operations per second, by error.type.", "reqps",
				[]Target{{Expr: q.sum("rate", total, []string{errorTypeLabel}, rateWindow, notErr), LegendFormat: "{{" + errorTypeLabel + "}}"}},
				nil, true), 12},
			{ts("Operations", "All operations counted by the SLI, per second.", "reqps",
				[]Target{{Expr: q.sum("rate", total, nil, rateWindow), LegendFormat: "operations"}}, nil, false), 12},
		}

	case "cost":
		thr := leValue(slo.SLI.Bad[1].Series.Matchers)
		mean := fmt.Sprintf("%s / %s", q.sum("rate", with(total, ir.SuffixSum), nil, rateWindow), q.sum("rate", total, nil, rateWindow))
		targets := []Target{
			{Expr: mean, LegendFormat: "mean"},
			{Expr: fmt.Sprintf("histogram_quantile(0.95, %s)", q.sum("rate", with(total, ir.SuffixBucket), []string{"le"}, rateWindow)), LegendFormat: "p95"},
		}
		return []sized{{ts("Cost (USD)", fmt.Sprintf("Mean and p95 cost; the dashed line is the SLO threshold ($%s).", ir.FormatFloat(thr)),
			"currencyUSD", targets, thresholdLine(thr), false), 24}}

	case "evalScore":
		if total.Suffix == ir.SuffixCount { // minScore: score histogram
			heat := Panel{
				Type: "heatmap", Title: "Score distribution",
				Targets: []Target{{Expr: q.sum("increase", with(total, ir.SuffixBucket), []string{"le"}, rateWindow), LegendFormat: "{{le}}", Format: "heatmap", Range: true}},
				Options: map[string]any{
					"calculate": false, "cellGap": 1, "yAxis": map[string]any{"unit": "none"},
					"color": map[string]any{"mode": "scheme", "scheme": "Oranges"},
				},
			}
			pass := ts("Pass rate", "Share of evaluations passing (1 - SLI error ratio, 1h).", "percentunit",
				[]Target{{Expr: "1 - " + id(prometheus.RecordErrorRatio+"1h"), LegendFormat: "pass rate"}},
				thresholdLineBelow(slo.Objective), false)
			return []sized{{heat, 12}, {pass, 12}}
		}
		return []sized{{ts("Results by label", "Evaluation results per second, by score label.", "ops",
			[]Target{{Expr: q.sum("rate", total, []string{scoreLabelLabel}, rateWindow), LegendFormat: "{{" + scoreLabelLabel + "}}"}},
			nil, true), 24}}

	case "evalCoverage":
		covered := slo.SLI.Bad[1].Series
		return []sized{
			{ts("Coverage", "Share of successful operations with an evaluation (1 - SLI error ratio, 1h).", "percentunit",
				[]Target{{Expr: "1 - " + id(prometheus.RecordErrorRatio+"1h"), LegendFormat: "coverage"}},
				thresholdLineBelow(slo.Objective), false), 12},
			{ts("Evaluated vs total operations", "", "ops", []Target{
				{Expr: q.sum("rate", covered, nil, rateWindow), LegendFormat: "evaluated"},
				{Expr: q.sum("rate", total, nil, rateWindow), LegendFormat: "total"},
			}, nil, false), 12},
		}

	case "toolSuccess":
		by := []string{toolNameLabel}
		ratio := fmt.Sprintf("%s / %s", q.sum("rate", total, by, rateWindow, notErr), q.sum("rate", total, by, rateWindow))
		table := Panel{
			Type: "table", Title: "Calls by tool (1h)",
			Targets:     []Target{{Expr: q.sum("increase", total, by, "1h"), Instant: true, Format: "table"}},
			FieldConfig: &FieldConfig{Defaults: FieldDefaults{Unit: "short", Decimals: i(0)}, Overrides: []any{}},
			Options:     map[string]any{"showHeader": true},
			Transformations: []Transformation{{ID: "organize", Options: map[string]any{
				"excludeByName": map[string]any{"Time": true}, "renameByName": map[string]any{"Value": "calls"},
			}}},
		}
		return []sized{
			{ts("Error ratio by tool", "Failed tool executions divided by all executions, per tool.", "percentunit",
				[]Target{{Expr: ratio, LegendFormat: "{{" + toolNameLabel + "}}"}}, nil, false), 16},
			{table, 8},
		}

	case "judgeAgreement":
		return []sized{
			{ts("Agreement", "Share of items where the judge agrees with the reference (1 - SLI error ratio, 1h).", "percentunit",
				[]Target{{Expr: "1 - " + id(prometheus.RecordErrorRatio+"1h"), LegendFormat: "agreement"}},
				thresholdLineBelow(slo.Objective), false), 12},
			{ts("Comparisons by outcome", "Judge-vs-reference comparisons per hour.", "short",
				[]Target{{Expr: q.sum("increase", total, []string{semconv.LabelOutcome}, "1h"), LegendFormat: "{{outcome}}"}}, nil, true), 12},
		}
	}
	return nil
}

// thresholdLineBelow colors values below the objective red.
func thresholdLineBelow(v float64) *Thresholds {
	return &Thresholds{Mode: "absolute", Steps: []Step{{"red", nil}, {"green", f(v)}}}
}

// leValue extracts the numeric bucket boundary from an IR le matcher.
func leValue(ms []ir.Matcher) float64 {
	for _, m := range ms {
		if m.Label == "le" {
			v, _ := strconv.ParseFloat(strings.SplitN(m.Value, "|", 2)[0], 64)
			return v
		}
	}
	return 0
}
