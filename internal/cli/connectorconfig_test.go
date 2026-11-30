package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConnectorConfigBuckets(t *testing.T) {
	// Without overrides, 0.72 is not a default score boundary: a warning.
	_, out, _ := run(t, "", "validate", "testdata/minscore-072.yaml")
	if !strings.Contains(out, "0.72 is not a bucket boundary") {
		t.Errorf("expected a bucket warning without overrides:\n%s", out)
	}
	// With the connector's overrides it is a boundary: clean.
	code, out, errOut := run(t, "", "validate", "--connector-config", "testdata/collector-buckets.yaml", "testdata/minscore-072.yaml")
	if code != ExitOK || strings.Contains(out, "warning") {
		t.Errorf("with overrides: exit %d\n%s%s", code, out, errOut)
	}
	// generate uses the overridden bucket below minScore (0.65, not the default 0.7).
	dir := t.TempDir()
	if code, _, errOut := run(t, "", "generate", "-o", dir, "--connector-config", "testdata/collector-buckets.yaml", "testdata/minscore-072.yaml"); code != ExitOK {
		t.Fatalf("generate: %s", errOut)
	}
	rules, _ := os.ReadFile(filepath.Join(dir, "prometheus", "overrides.rules.yaml"))
	if !strings.Contains(string(rules), `le="0.65"`) {
		t.Errorf("rules do not use the overridden boundary 0.65")
	}
}

func TestConnectorConfigErrors(t *testing.T) {
	tests := []struct{ name, cfg, want string }{
		{"no connector", "receivers: {}\n", "no sloe connector"},
		{"unknown key", "connectors:\n  sloe:\n    buckets: {latency: [1]}\n", "unknown key"},
		{"unsorted", "connectors:\n  sloe:\n    buckets: {evaluation_score: [1, 0.5]}\n", "sorted"},
		{"disagree", "connectors:\n  sloe/a:\n    buckets: {evaluation_score: [0.5]}\n  sloe/b:\n    buckets: {evaluation_score: [0.6]}\n", "different buckets"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "c.yaml")
			if err := os.WriteFile(p, []byte(tt.cfg), 0o644); err != nil {
				t.Fatal(err)
			}
			code, _, errOut := run(t, "", "validate", "--connector-config", p, "testdata/minscore-072.yaml")
			if code != ExitUsage || !strings.Contains(errOut, tt.want) {
				t.Errorf("exit %d, stderr %q, want %q", code, errOut, tt.want)
			}
		})
	}
	// The connector's own example config is accepted.
	if code, _, errOut := run(t, "", "validate", "--connector-config", "../../connector/examples/collector.yaml", "testdata/minscore-072.yaml"); code == ExitUsage {
		t.Errorf("example collector config rejected: %s", errOut)
	}
}
