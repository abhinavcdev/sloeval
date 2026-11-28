package prometheus

import (
	"github.com/abhinavcdev/sloeval/internal/ir"
	"github.com/abhinavcdev/sloeval/internal/semconv"
)

// SeriesSelector renders an IR series selector (name{matchers}) in naming
// mode n. Other backends (Grafana) use it so their queries match the rules.
func SeriesSelector(s ir.Series, n semconv.Naming) string { return seriesSelector(s, n) }

// IDSelector renders a recording-rule selector scoped to one SLO.
func IDSelector(record string, slo *ir.SLO) string { return idSelector(record, slo) }

// LabelName renders a spec label key as a PromQL label name in mode n
// (quoted when it is not a legacy name).
func LabelName(label string, n semconv.Naming) string {
	return labelName(semconv.SpecLabel(label, n))
}

// Selector renders name{matchers} for already-rendered matchers.
func Selector(name string, matchers []string) string { return selector(name, matchers) }

// Matchers renders IR matchers in mode n.
func Matchers(ms []ir.Matcher, n semconv.Naming) []string { return matchers(ms, n) }
