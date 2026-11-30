package sloeconnector

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
)

var t0 = time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)

func tid(b byte) pcommon.TraceID { return pcommon.TraceID{b, 1} }
func sid(b byte) pcommon.SpanID {
	if b == 0 {
		return pcommon.SpanID{}
	}
	return pcommon.SpanID{b, 2}
}

type spanDef struct {
	trace, id, parent byte
	op                string
	attrs             map[string]any
	events            []map[string]any // gen_ai.evaluation.result events
	dur               time.Duration
	errStatus         bool
}

func traces(res map[string]any, spans ...spanDef) ptrace.Traces {
	td := ptrace.NewTraces()
	rs := td.ResourceSpans().AppendEmpty()
	_ = rs.Resource().Attributes().FromRaw(res)
	ss := rs.ScopeSpans().AppendEmpty()
	for _, d := range spans {
		sp := ss.Spans().AppendEmpty()
		sp.SetTraceID(tid(d.trace))
		sp.SetSpanID(sid(d.id))
		sp.SetParentSpanID(sid(d.parent))
		sp.SetName(d.op)
		dur := d.dur
		if dur == 0 {
			dur = time.Second
		}
		sp.SetStartTimestamp(pcommon.NewTimestampFromTime(t0))
		sp.SetEndTimestamp(pcommon.NewTimestampFromTime(t0.Add(dur)))
		attrs := map[string]any{"gen_ai.operation.name": d.op}
		for k, v := range d.attrs {
			attrs[k] = v
		}
		_ = sp.Attributes().FromRaw(attrs)
		if d.errStatus {
			sp.Status().SetCode(ptrace.StatusCodeError)
		}
		for _, ev := range d.events {
			e := sp.Events().AppendEmpty()
			e.SetName("gen_ai.evaluation.result")
			_ = e.Attributes().FromRaw(ev)
		}
	}
	return td
}

type logDef struct {
	eventName   string // record EventName; "" uses the event.name attribute
	attrs       map[string]any
	trace, span byte
}

func logs(res map[string]any, recs ...logDef) plog.Logs {
	ld := plog.NewLogs()
	rl := ld.ResourceLogs().AppendEmpty()
	_ = rl.Resource().Attributes().FromRaw(res)
	sl := rl.ScopeLogs().AppendEmpty()
	for _, d := range recs {
		r := sl.LogRecords().AppendEmpty()
		attrs := map[string]any{}
		for k, v := range d.attrs {
			attrs[k] = v
		}
		if d.eventName != "" {
			r.SetEventName(d.eventName)
		} else {
			attrs["event.name"] = "gen_ai.evaluation.result"
		}
		_ = r.Attributes().FromRaw(attrs)
		if d.span != 0 {
			r.SetTraceID(tid(d.trace))
			r.SetSpanID(sid(d.span))
		}
	}
	return ld
}

// flat renders metrics as "name{k=v,...}" -> "count=N sum=S" (histograms) or
// "N" (sums), ignoring resources, for compact assertions.
func flat(md pmetric.Metrics) map[string]string {
	out := map[string]string{}
	for i := 0; i < md.ResourceMetrics().Len(); i++ {
		sms := md.ResourceMetrics().At(i).ScopeMetrics()
		for j := 0; j < sms.Len(); j++ {
			ms := sms.At(j).Metrics()
			for k := 0; k < ms.Len(); k++ {
				m := ms.At(k)
				switch m.Type() {
				case pmetric.MetricTypeHistogram:
					dps := m.Histogram().DataPoints()
					for d := 0; d < dps.Len(); d++ {
						dp := dps.At(d)
						out[m.Name()+attrString(dp.Attributes())] = fmt.Sprintf("count=%d sum=%.6g", dp.Count(), dp.Sum())
					}
				case pmetric.MetricTypeSum:
					dps := m.Sum().DataPoints()
					for d := 0; d < dps.Len(); d++ {
						dp := dps.At(d)
						out[m.Name()+attrString(dp.Attributes())] = fmt.Sprint(dp.IntValue())
					}
				}
			}
		}
	}
	return out
}

func attrString(m pcommon.Map) string {
	var parts []string
	m.Range(func(k string, v pcommon.Value) bool {
		parts = append(parts, k+"="+v.AsString())
		return true
	})
	sort.Strings(parts)
	return "{" + strings.Join(parts, ",") + "}"
}

func newTestEngine(mutate func(*Config)) (*Engine, *Stats) {
	cfg := createDefaultConfig()
	if mutate != nil {
		mutate(cfg)
	}
	pt, err := ParsePriceTable([]byte(tablePrices))
	if err != nil {
		panic(err)
	}
	st := &Stats{}
	return NewEngine(cfg, pt, st), st
}

var res = map[string]any{"service.name": "support-agent", "deployment.environment.name": "prod"}
