package sloeconnector

import (
	"slices"
	"sort"
	"strings"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"

	"github.com/k8capsule/sloeval/pkg/semconv"
)

// ScopeName is the instrumentation scope of emitted metrics.
const ScopeName = "github.com/k8capsule/sloeval/connector"

type attr struct{ k, v string }

type series struct {
	attrs  []attr
	start  pcommon.Timestamp
	count  uint64
	sum    float64
	counts []uint64 // histogram buckets (len(bounds)+1)
}

type metricState struct {
	metric semconv.Metric
	bounds []float64
	series map[string]*series // by attribute key
}

type resourceState struct {
	attrs   pcommon.Map
	metrics map[string]*metricState // by metric name
}

// aggregator keeps cumulative sums and histograms per resource, metric and
// attribute set.
type aggregator struct {
	cfg       *Config
	stats     *Stats
	resources map[string]*resourceState
	perMetric map[string]int // series count per metric name (across resources)
}

func newAggregator(cfg *Config, stats *Stats) *aggregator {
	return &aggregator{cfg: cfg, stats: stats, resources: map[string]*resourceState{}, perMetric: map[string]int{}}
}

func attrKey(as []attr) string {
	var sb strings.Builder
	for _, a := range as {
		sb.WriteString(a.k)
		sb.WriteByte(0)
		sb.WriteString(a.v)
		sb.WriteByte(0)
	}
	return sb.String()
}

func resourceKey(m pcommon.Map) string {
	var as []attr
	m.Range(func(k string, v pcommon.Value) bool {
		as = append(as, attr{k, v.AsString()})
		return true
	})
	sort.Slice(as, func(i, j int) bool { return as[i].k < as[j].k })
	return attrKey(as)
}

func (a *aggregator) get(res pcommon.Map, m semconv.Metric, attrs []attr, now pcommon.Timestamp) *series {
	rk := resourceKey(res)
	rs, ok := a.resources[rk]
	if !ok {
		rs = &resourceState{attrs: pcommon.NewMap(), metrics: map[string]*metricState{}}
		res.CopyTo(rs.attrs)
		a.resources[rk] = rs
	}
	ms, ok := rs.metrics[m.Name]
	if !ok {
		ms = &metricState{metric: m, series: map[string]*series{}}
		if m.Kind == semconv.Histogram {
			ms.bounds = a.cfg.buckets(m)
		}
		rs.metrics[m.Name] = ms
	}
	sort.Slice(attrs, func(i, j int) bool { return attrs[i].k < attrs[j].k })
	ak := attrKey(attrs)
	s, ok := ms.series[ak]
	if !ok {
		if a.perMetric[m.Name] >= a.cfg.MaxSeriesPerMetric {
			a.stats.add(&a.stats.SeriesLimitDropped, 1)
			return nil
		}
		a.perMetric[m.Name]++
		s = &series{attrs: slices.Clone(attrs), start: now}
		if m.Kind == semconv.Histogram {
			s.counts = make([]uint64, len(ms.bounds)+1)
		}
		ms.series[ak] = s
	}
	return s
}

// observe records v into histogram m.
func (a *aggregator) observe(res pcommon.Map, m semconv.Metric, attrs []attr, v float64, now pcommon.Timestamp) {
	s := a.get(res, m, attrs, now)
	if s == nil {
		return
	}
	bounds := a.resources[resourceKey(res)].metrics[m.Name].bounds
	// Prometheus/OTel explicit buckets are upper-inclusive: v <= bound.
	i := sort.SearchFloat64s(bounds, v)
	s.counts[i]++
	s.count++
	s.sum += v
}

// add increments counter m.
func (a *aggregator) add(res pcommon.Map, m semconv.Metric, attrs []attr, now pcommon.Timestamp) {
	if s := a.get(res, m, attrs, now); s != nil {
		s.count++
	}
}

// emit renders all cumulative state, sorted for deterministic output.
func (a *aggregator) emit(now pcommon.Timestamp) pmetric.Metrics {
	out := pmetric.NewMetrics()
	rkeys := make([]string, 0, len(a.resources))
	for k := range a.resources {
		rkeys = append(rkeys, k)
	}
	sort.Strings(rkeys)
	for _, rk := range rkeys {
		rs := a.resources[rk]
		rm := out.ResourceMetrics().AppendEmpty()
		copySorted(rs.attrs, rm.Resource().Attributes())
		sm := rm.ScopeMetrics().AppendEmpty()
		sm.Scope().SetName(ScopeName)
		names := make([]string, 0, len(rs.metrics))
		for n := range rs.metrics {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			ms := rs.metrics[n]
			m := sm.Metrics().AppendEmpty()
			m.SetName(ms.metric.Name)
			m.SetUnit(string(ms.metric.Unit))
			skeys := make([]string, 0, len(ms.series))
			for k := range ms.series {
				skeys = append(skeys, k)
			}
			sort.Strings(skeys)
			switch ms.metric.Kind {
			case semconv.Histogram:
				h := m.SetEmptyHistogram()
				h.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				for _, k := range skeys {
					s := ms.series[k]
					dp := h.DataPoints().AppendEmpty()
					setAttrs(dp.Attributes(), s.attrs)
					dp.SetStartTimestamp(s.start)
					dp.SetTimestamp(now)
					dp.SetCount(s.count)
					dp.SetSum(s.sum)
					dp.ExplicitBounds().FromRaw(ms.bounds)
					dp.BucketCounts().FromRaw(s.counts)
				}
			default:
				sum := m.SetEmptySum()
				sum.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				sum.SetIsMonotonic(true)
				for _, k := range skeys {
					s := ms.series[k]
					dp := sum.DataPoints().AppendEmpty()
					setAttrs(dp.Attributes(), s.attrs)
					dp.SetStartTimestamp(s.start)
					dp.SetTimestamp(now)
					dp.SetIntValue(int64(s.count))
				}
			}
		}
	}
	return out
}

// copySorted copies src into dst with keys in sorted order, so output is
// deterministic regardless of the input's attribute order.
func copySorted(src, dst pcommon.Map) {
	keys := make([]string, 0, src.Len())
	src.Range(func(k string, _ pcommon.Value) bool {
		keys = append(keys, k)
		return true
	})
	sort.Strings(keys)
	for _, k := range keys {
		v, _ := src.Get(k)
		v.CopyTo(dst.PutEmpty(k))
	}
}

func setAttrs(m pcommon.Map, as []attr) {
	for _, a := range as {
		m.PutStr(a.k, a.v)
	}
}
