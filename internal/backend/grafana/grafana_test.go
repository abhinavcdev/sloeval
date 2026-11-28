package grafana

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/abhinavcdev/sloeval/internal/golden"
	"github.com/abhinavcdev/sloeval/internal/ir"
	"github.com/abhinavcdev/sloeval/internal/semconv"
	"github.com/abhinavcdev/sloeval/internal/validate"
)

type specCase struct {
	name   string
	specs  []*ir.Spec
	naming semconv.Naming
}

func load(t *testing.T, path string) []*ir.Spec {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	res, err := validate.Run([]validate.Input{{Name: path, Data: data}})
	if err != nil || !res.OK() {
		t.Fatalf("%s invalid: %v %v", path, err, res.Diagnostics)
	}
	var out []*ir.Spec
	for _, d := range res.Docs {
		s, err := ir.Build(d.AISLO)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// cases reuses the Prometheus backend's spec fixtures, so dashboards are
// tested against exactly the SLIs whose rules are tested there.
func cases(t *testing.T) []specCase {
	var out []specCase
	files, _ := filepath.Glob("../prometheus/testdata/specs/*.yaml")
	for _, p := range files {
		out = append(out, specCase{strings.TrimSuffix(filepath.Base(p), ".yaml"), load(t, p), semconv.NamingUnderscore})
	}
	ex := load(t, "../../../examples/specs/support-agent.yaml")
	out = append(out,
		specCase{"example-support-agent", ex, semconv.NamingUnderscore},
		specCase{"example-support-agent-utf8", ex, semconv.NamingUTF8})
	if len(out) < 10 {
		t.Fatalf("too few cases: %d", len(out))
	}
	return out
}

func TestGolden(t *testing.T) {
	var all []*ir.Spec
	for _, c := range cases(t) {
		t.Run(c.name, func(t *testing.T) {
			for _, s := range c.specs {
				b, err := Marshal(Spec(s, Options{Naming: c.naming}))
				if err != nil {
					t.Fatal(err)
				}
				golden.Check(t, filepath.Join("testdata", "golden", c.name, s.ID+".json"), b)
			}
		})
		if c.naming == semconv.NamingUnderscore {
			all = append(all, c.specs...)
		}
	}
	b, err := Marshal(Overview(all))
	if err != nil {
		t.Fatal(err)
	}
	golden.Check(t, filepath.Join("testdata", "golden", "overview.json"), b)
}
