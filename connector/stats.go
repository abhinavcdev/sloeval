package sloeconnector

import "sync/atomic"

// Stats are the connector's self-metric counters. The connector exposes them
// as otelcol_sloe_* metrics; tests read them directly.
type Stats struct {
	UnknownModel       atomic.Int64
	MissingTokens      atomic.Int64
	EvalDroppedNoName  atomic.Int64
	EvalDroppedNoValue atomic.Int64
	TaskDroppedTraces  atomic.Int64 // spans dropped by evicting a whole trace (max_traces)
	TaskDroppedSpans   atomic.Int64 // spans dropped beyond max_spans_per_trace
	TaskLateSpans      atomic.Int64
	TaskUnpriced       atomic.Int64 // tasks not emitted: an inference span had no cost
	InvalidLabelValues atomic.Int64
	SeriesLimitDropped atomic.Int64
}

func (s *Stats) add(c *atomic.Int64, n int64) { c.Add(n) }
