package grafana

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/abhinavcdev/sloeval/internal/backend/prometheus"
	"github.com/abhinavcdev/sloeval/internal/ir"
	"github.com/abhinavcdev/sloeval/internal/labels"
	"github.com/abhinavcdev/sloeval/internal/semconv"
)

var (
	// metricRe finds series selectors: name{ or {"utf8.name".
	metricRe  = regexp.MustCompile(`([a-zA-Z_:][a-zA-Z0-9_:.]*)\{|\{"([^"]+)"`)
	matcherRe = regexp.MustCompile(`([a-zA-Z_][a-zA-Z0-9_]*|"[^"]+")\s*(=~|!~|!=|=)\s*"`)
	byRe      = regexp.MustCompile(`by \(([^)]*)\)`)
	varRe     = regexp.MustCompile(`\$\{?([a-zA-Z_]+)`)
)

// reporter is the subset of testing.TB the checks use, so a test can run
// them against a recorder.
type reporter interface {
	Helper()
	Errorf(format string, args ...any)
}

type recorder struct{ failed bool }

func (r *recorder) Helper()               {}
func (r *recorder) Errorf(string, ...any) { r.failed = true }

var allowedVars = map[string]bool{"model": true, "__rate_interval": true, "datasource": true}

// recordNames returns the recording rules the Prometheus backend emits for specs.
func recordNames(t *testing.T, specs []*ir.Spec, n semconv.Naming) map[string]bool {
	t.Helper()
	out := map[string]bool{"ALERTS": true}
	for _, s := range specs {
		b, err := prometheus.Rules(s, prometheus.Options{Naming: n})
		if err != nil {
			t.Fatal(err)
		}
		var f struct {
			Groups []struct {
				Rules []struct {
					Record string `yaml:"record"`
				} `yaml:"rules"`
			} `yaml:"groups"`
		}
		if err := yaml.Unmarshal(b, &f); err != nil {
			t.Fatal(err)
		}
		for _, g := range f.Groups {
			for _, r := range g.Rules {
				if r.Record != "" {
					out[r.Record] = true
				}
			}
		}
	}
	for _, m := range semconv.All {
		for _, nm := range []semconv.Naming{semconv.NamingUnderscore, semconv.NamingUTF8} {
			out[m.Base(nm)], out[m.Bucket(nm)], out[m.Count(nm)], out[m.Sum(nm)] = true, true, true, true
		}
	}
	return out
}

func allowedLabel(name string) bool {
	name = semconv.PromLabel(strings.Trim(strings.TrimSpace(name), `"`))
	switch name {
	case "le", "alertstate", semconv.LabelJudge, semconv.LabelReference, semconv.LabelOutcome:
		return true
	}
	return labels.IsAllowed(name) || strings.HasPrefix(name, "sloe_")
}

func exprs(d Dashboard) []string {
	var out []string
	for _, p := range d.Panels {
		for _, t := range p.Targets {
			out = append(out, t.Expr)
		}
	}
	for _, v := range d.Templating.List {
		if m, ok := v.Query.(map[string]any); ok {
			out = append(out, m["query"].(string))
		}
	}
	return out
}

// checkQueries verifies every query references only recording rules the
// Prometheus backend produces, semconv metrics or ALERTS; only allowed
// labels; and only known variables.
func checkQueries(t reporter, name string, d Dashboard, records map[string]bool) {
	t.Helper()
	for _, e := range exprs(d) {
		for _, m := range metricRe.FindAllStringSubmatch(e, -1) {
			metric := m[1] + m[2]
			if !records[metric] {
				t.Errorf("%s: query references unknown metric %q: %s", name, metric, e)
			}
		}
		for _, m := range matcherRe.FindAllStringSubmatch(e, -1) {
			if !allowedLabel(m[1]) {
				t.Errorf("%s: label %s is not allowed: %s", name, m[1], e)
			}
		}
		for _, m := range byRe.FindAllStringSubmatch(e, -1) {
			for _, l := range strings.Split(m[1], ",") {
				if !allowedLabel(l) {
					t.Errorf("%s: grouping label %s is not allowed: %s", name, l, e)
				}
			}
		}
		if strings.HasPrefix(e, "label_values(") {
			continue
		}
		for _, m := range varRe.FindAllStringSubmatch(e, -1) {
			if !allowedVars[m[1]] {
				t.Errorf("%s: unknown variable $%s: %s", name, m[1], e)
			}
		}
	}
}

// checkStructure verifies ids, grid layout, datasources and the uid.
func checkStructure(t reporter, name string, d Dashboard) {
	t.Helper()
	if len(d.UID) > 40 || !strings.HasPrefix(d.UID, "sloe-") {
		t.Errorf("%s: bad uid %q", name, d.UID)
	}
	ids := map[int]bool{}
	var rects []GridPos
	for _, p := range d.Panels {
		if ids[p.ID] {
			t.Errorf("%s: duplicate panel id %d", name, p.ID)
		}
		ids[p.ID] = true
		g := p.GridPos
		if g.X < 0 || g.W <= 0 || g.H <= 0 || g.X+g.W > 24 {
			t.Errorf("%s: panel %q outside the grid: %+v", name, p.Title, g)
		}
		for _, r := range rects {
			if g.X < r.X+r.W && r.X < g.X+g.W && g.Y < r.Y+r.H && r.Y < g.Y+g.H {
				t.Errorf("%s: panel %q overlaps another panel at %+v", name, p.Title, g)
			}
		}
		rects = append(rects, g)
		if p.Type == "row" || p.Type == "text" {
			continue
		}
		if p.Datasource == nil || p.Datasource.UID != "${datasource}" {
			t.Errorf("%s: panel %q does not use ${datasource}", name, p.Title)
		}
		if len(p.Targets) == 0 {
			t.Errorf("%s: panel %q has no queries", name, p.Title)
		}
		for _, tg := range p.Targets {
			if tg.Datasource == nil || tg.Datasource.UID != "${datasource}" {
				t.Errorf("%s: panel %q target %s does not use ${datasource}", name, p.Title, tg.RefID)
			}
		}
	}
	if d.SchemaVersion != SchemaVersion {
		t.Errorf("%s: schemaVersion %d", name, d.SchemaVersion)
	}
	// Round-trip: the output is valid JSON.
	b, err := Marshal(d)
	if err != nil || !json.Valid(b) {
		t.Errorf("%s: invalid JSON: %v", name, err)
	}
}

func TestDashboardsReferenceOnlyGeneratedSeries(t *testing.T) {
	var all []*ir.Spec
	for _, c := range cases(t) {
		records := recordNames(t, c.specs, c.naming)
		for _, s := range c.specs {
			d := Spec(s, Options{Naming: c.naming})
			checkQueries(t, c.name+"/"+s.ID, d, records)
			checkStructure(t, c.name+"/"+s.ID, d)
		}
		if c.naming == semconv.NamingUnderscore {
			all = append(all, c.specs...)
		}
	}
	ov := Overview(all)
	checkQueries(t, "overview", ov, recordNames(t, all, semconv.NamingUnderscore))
	checkStructure(t, "overview", ov)
}

func TestChecksCatchProblems(t *testing.T) {
	bad := Dashboard{UID: "sloe-x", SchemaVersion: SchemaVersion, Panels: []Panel{
		{ID: 1, Type: "stat", GridPos: GridPos{H: 4, W: 12}, Targets: []Target{{Expr: `made_up_metric{user_id="1"}`}}},
		{ID: 1, Type: "stat", GridPos: GridPos{H: 4, W: 20, X: 6}},
	}}
	for _, check := range []func(reporter){
		func(r reporter) { checkQueries(r, "bad", bad, map[string]bool{}) },
		func(r reporter) { checkStructure(r, "bad", bad) },
	} {
		rec := &recorder{}
		check(rec)
		if !rec.failed {
			t.Error("checks accepted a broken dashboard")
		}
	}
}
