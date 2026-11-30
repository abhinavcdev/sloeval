package sloeconnector

import (
	"strings"
	"testing"
)

func TestConfigValidate(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{"default", func(*Config) {}, ""},
		{"flush", func(c *Config) { c.MetricsFlushInterval = 0 }, "metrics_flush_interval"},
		{"ops", func(c *Config) { c.InferenceOperations = nil }, "inference_operations"},
		{"tasks", func(c *Config) { c.Tasks.MaxTraces = 0 }, "tasks."},
		{"evals", func(c *Config) { c.Evaluations.DedupeWindow = 0 }, "evaluations."},
		{"series", func(c *Config) { c.MaxSeriesPerMetric = 0 }, "max_series_per_metric"},
		{"bucket key", func(c *Config) { c.Buckets = map[string][]float64{"latency": {1}} }, "buckets.latency: unknown key"},
		{"bucket order", func(c *Config) { c.Buckets = map[string][]float64{"evaluation_score": {1, 0.5}} }, "sorted"},
		{"bucket dup", func(c *Config) { c.Buckets = map[string][]float64{"evaluation_score": {0.5, 0.5}} }, "unique"},
		{"bucket ok", func(c *Config) { c.Buckets = map[string][]float64{"evaluation_score": {0.5, 0.7, 1}} }, ""},
	}
	for _, tt := range tests {
		c := createDefaultConfig()
		tt.mutate(c)
		err := c.Validate()
		if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
			t.Errorf("%s: err = %v, want %q", tt.name, err, tt.want)
		}
	}
}
