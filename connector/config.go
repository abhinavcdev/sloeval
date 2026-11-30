package sloeconnector

import (
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/k8capsule/sloeval/pkg/semconv"
)

// Config is the connector configuration.
type Config struct {
	// PriceTable is the path of the price table YAML. Without one, no cost
	// metrics are produced.
	PriceTable string `mapstructure:"price_table"`
	// MetricsFlushInterval is how often cumulative metrics are emitted.
	MetricsFlushInterval time.Duration `mapstructure:"metrics_flush_interval"`
	// InferenceOperations are the gen_ai.operation.name values treated as
	// inference calls (cost per request, TTFT).
	InferenceOperations []string          `mapstructure:"inference_operations"`
	Tasks               TasksConfig       `mapstructure:"tasks"`
	Evaluations         EvaluationsConfig `mapstructure:"evaluations"`
	Derive              DeriveConfig      `mapstructure:"derive"`
	// Buckets overrides histogram bucket boundaries by key (see BucketKeys).
	// Pass the same file to `sloe validate --connector-config` so threshold
	// checks use these boundaries.
	Buckets map[string][]float64 `mapstructure:"buckets"`
	// MaxSeriesPerMetric caps distinct attribute sets per metric.
	MaxSeriesPerMetric int `mapstructure:"max_series_per_metric"`
}

// TasksConfig bounds the per-trace buffer used for cost per task.
type TasksConfig struct {
	SettleTime       time.Duration `mapstructure:"settle_time"`
	MaxTraces        int           `mapstructure:"max_traces"`
	MaxSpansPerTrace int           `mapstructure:"max_spans_per_trace"`
}

// EvaluationsConfig bounds the evaluated-operations dedupe cache.
type EvaluationsConfig struct {
	DedupeWindow         time.Duration `mapstructure:"dedupe_window"`
	MaxTrackedOperations int           `mapstructure:"max_tracked_operations"`
}

// DeriveConfig enables semconv metrics derived from spans. They are off by
// default: instrumentations that already emit them would produce duplicates.
type DeriveConfig struct {
	TimeToFirstChunk    bool `mapstructure:"time_to_first_chunk"`
	ExecuteToolDuration bool `mapstructure:"execute_tool_duration"`
}

// BucketKeys maps bucket override keys to the metrics they configure.
var BucketKeys = map[string]semconv.Metric{
	"request_cost_usd":      semconv.CostPerRequest,
	"task_cost_usd":         semconv.CostPerTask,
	"evaluation_score":      semconv.EvaluationScore,
	"time_to_first_chunk":   semconv.ClientTimeToFirstChunk,
	"execute_tool_duration": semconv.ExecuteToolDuration,
}

func createDefaultConfig() *Config {
	return &Config{
		MetricsFlushInterval: 15 * time.Second,
		InferenceOperations:  []string{"chat", "text_completion", "generate_content", "embeddings"},
		Tasks:                TasksConfig{SettleTime: 30 * time.Second, MaxTraces: 10_000, MaxSpansPerTrace: 2_000},
		Evaluations:          EvaluationsConfig{DedupeWindow: time.Hour, MaxTrackedOperations: 100_000},
		MaxSeriesPerMetric:   10_000,
	}
}

// Validate checks the configuration.
func (c *Config) Validate() error {
	var errs []error
	if c.MetricsFlushInterval <= 0 {
		errs = append(errs, errors.New("metrics_flush_interval must be positive"))
	}
	if len(c.InferenceOperations) == 0 {
		errs = append(errs, errors.New("inference_operations must not be empty"))
	}
	if c.Tasks.SettleTime <= 0 || c.Tasks.MaxTraces <= 0 || c.Tasks.MaxSpansPerTrace <= 0 {
		errs = append(errs, errors.New("tasks.settle_time, tasks.max_traces and tasks.max_spans_per_trace must be positive"))
	}
	if c.Evaluations.DedupeWindow <= 0 || c.Evaluations.MaxTrackedOperations <= 0 {
		errs = append(errs, errors.New("evaluations.dedupe_window and evaluations.max_tracked_operations must be positive"))
	}
	if c.MaxSeriesPerMetric <= 0 {
		errs = append(errs, errors.New("max_series_per_metric must be positive"))
	}
	keys := make([]string, 0, len(c.Buckets))
	for k := range c.Buckets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		b := c.Buckets[k]
		if _, ok := BucketKeys[k]; !ok {
			errs = append(errs, fmt.Errorf("buckets.%s: unknown key (known: %s)", k, bucketKeyList()))
			continue
		}
		if len(b) == 0 || !sort.Float64sAreSorted(b) || hasDup(b) {
			errs = append(errs, fmt.Errorf("buckets.%s: boundaries must be non-empty, sorted and unique", k))
		}
	}
	return errors.Join(errs...)
}

func hasDup(b []float64) bool {
	for i := 1; i < len(b); i++ {
		if b[i] == b[i-1] {
			return true
		}
	}
	return false
}

func bucketKeyList() string {
	keys := make([]string, 0, len(BucketKeys))
	for k := range BucketKeys {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return fmt.Sprint(keys)
}

// buckets returns the boundaries for m, honoring overrides.
func (c *Config) buckets(m semconv.Metric) []float64 {
	for k, bm := range BucketKeys {
		if bm.Name == m.Name {
			if b, ok := c.Buckets[k]; ok {
				return b
			}
		}
	}
	return m.Buckets
}
