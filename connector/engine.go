package sloeconnector

import (
	"container/list"
	"strings"
	"time"
	"unicode"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/k8capsule/sloeval/pkg/labels"
	"github.com/k8capsule/sloeval/pkg/semconv"
)

// Attribute names read from telemetry. Names come from pkg/semconv except
// the token usage attributes, which only the connector reads.
const (
	attrInputTokens      = "gen_ai.usage.input_tokens"
	attrOutputTokens     = "gen_ai.usage.output_tokens"
	attrCacheReadTokens  = "gen_ai.usage.cache_read.input_tokens"
	attrCacheWriteTokens = "gen_ai.usage.cache_write.input_tokens"
	attrTimeToFirstChunk = "gen_ai.response.time_to_first_chunk"
	attrEventName        = "event.name"
	invalidValue         = "_invalid"
	maxLabelValueLen     = 128
)

// Engine holds all connector state. It is not safe for concurrent use; the
// connector serializes calls. Time is passed in, so tests are deterministic.
type Engine struct {
	cfg       *Config
	prices    *PriceTable
	stats     *Stats
	agg       *aggregator
	inference map[string]bool

	traces    map[pcommon.TraceID]*traceBuf
	order     *list.List // trace IDs, oldest first
	done      *lru       // emitted traces, for late-span detection
	tasks     map[string]*taskByID
	evaluated *lru
}

// NewEngine creates an engine. prices may be nil (no cost metrics).
func NewEngine(cfg *Config, prices *PriceTable, stats *Stats) *Engine {
	inf := map[string]bool{}
	for _, op := range cfg.InferenceOperations {
		inf[op] = true
	}
	return &Engine{
		cfg: cfg, prices: prices, stats: stats, agg: newAggregator(cfg, stats), inference: inf,
		traces: map[pcommon.TraceID]*traceBuf{}, order: list.New(),
		done:      newLRU(cfg.Tasks.MaxTraces, cfg.Tasks.SettleTime*10),
		tasks:     map[string]*taskByID{},
		evaluated: newLRU(cfg.Evaluations.MaxTrackedOperations, cfg.Evaluations.DedupeWindow),
	}
}

// labelAttrs copies the attributes of m that are on the allowlist from src,
// sanitizing values. Free text (prompts, messages, explanations) is never
// copied because it is never on the allowlist.
func (e *Engine) labelAttrs(m semconv.Metric, srcs ...pcommon.Map) []attr {
	var out []attr
	for _, a := range m.Attrs {
		if !labels.IsAllowed(semconv.PromLabel(a)) {
			continue
		}
		for _, src := range srcs {
			if v, ok := src.Get(a); ok {
				out = append(out, attr{a, e.sanitize(v.AsString())})
				break
			}
		}
	}
	return out
}

func (e *Engine) sanitize(v string) string {
	if len(v) > maxLabelValueLen || strings.IndexFunc(v, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		e.stats.add(&e.stats.InvalidLabelValues, 1)
		return invalidValue
	}
	return v
}

func str(m pcommon.Map, k string) string {
	if v, ok := m.Get(k); ok {
		return v.AsString()
	}
	return ""
}

func intAttr(m pcommon.Map, k string) (int64, bool) {
	v, ok := m.Get(k)
	if !ok {
		return 0, false
	}
	switch v.Type() {
	case pcommon.ValueTypeInt:
		return v.Int(), true
	case pcommon.ValueTypeDouble:
		return int64(v.Double()), true
	}
	return 0, false
}

func floatAttr(m pcommon.Map, k string) (float64, bool) {
	v, ok := m.Get(k)
	if !ok {
		return 0, false
	}
	switch v.Type() {
	case pcommon.ValueTypeDouble:
		return v.Double(), true
	case pcommon.ValueTypeInt:
		return float64(v.Int()), true
	}
	return 0, false
}

// ConsumeTraces processes spans: cost per request, task buffering, span
// evaluation events and the opt-in derived metrics.
func (e *Engine) ConsumeTraces(td ptrace.Traces, now time.Time) {
	ts := pcommon.NewTimestampFromTime(now)
	for i := 0; i < td.ResourceSpans().Len(); i++ {
		rs := td.ResourceSpans().At(i)
		res := rs.Resource().Attributes()
		for j := 0; j < rs.ScopeSpans().Len(); j++ {
			spans := rs.ScopeSpans().At(j).Spans()
			for k := 0; k < spans.Len(); k++ {
				e.span(res, spans.At(k), now, ts)
			}
		}
	}
}

func (e *Engine) span(res pcommon.Map, sp ptrace.Span, now time.Time, ts pcommon.Timestamp) {
	attrs := sp.Attributes()
	op := str(attrs, semconv.AttrOperationName)
	cost, hasCost := 0.0, false

	if e.inference[op] {
		cost, hasCost = e.requestCost(res, attrs, sp.EndTimestamp().AsTime(), ts)
		if e.cfg.Derive.TimeToFirstChunk {
			if v, ok := floatAttr(attrs, attrTimeToFirstChunk); ok {
				e.agg.observe(res, semconv.ClientTimeToFirstChunk, e.labelAttrs(semconv.ClientTimeToFirstChunk, attrs), v, ts)
			}
		}
	}
	if op == semconv.OpExecuteTool && e.cfg.Derive.ExecuteToolDuration {
		la := e.labelAttrs(semconv.ExecuteToolDuration, attrs)
		if str(attrs, semconv.AttrErrorType) == "" && sp.Status().Code() == ptrace.StatusCodeError {
			la = append(la, attr{semconv.AttrErrorType, "_OTHER"})
		}
		d := sp.EndTimestamp().AsTime().Sub(sp.StartTimestamp().AsTime()).Seconds()
		e.agg.observe(res, semconv.ExecuteToolDuration, la, d, ts)
	}

	for i := 0; i < sp.Events().Len(); i++ {
		ev := sp.Events().At(i)
		if ev.Name() == semconv.EventEvaluationResult {
			key := sp.TraceID().String() + "/" + sp.SpanID().String()
			e.evaluation(res, ev.Attributes(), attrs, key, now, ts)
		}
	}

	e.buffer(res, sp, op, cost, hasCost, now)
}

func (e *Engine) requestCost(res, attrs pcommon.Map, end time.Time, ts pcommon.Timestamp) (float64, bool) {
	if e.prices == nil {
		return 0, false
	}
	in, okIn := intAttr(attrs, attrInputTokens)
	out, okOut := intAttr(attrs, attrOutputTokens)
	if !okIn && !okOut {
		e.stats.add(&e.stats.MissingTokens, 1)
		return 0, false
	}
	model := str(attrs, semconv.AttrResponseModel)
	if model == "" {
		model = str(attrs, semconv.AttrRequestModel)
	}
	p, ok := e.prices.Lookup(str(attrs, semconv.AttrProviderName), model, end)
	if !ok {
		e.stats.add(&e.stats.UnknownModel, 1)
		return 0, false
	}
	cr, _ := intAttr(attrs, attrCacheReadTokens)
	cw, _ := intAttr(attrs, attrCacheWriteTokens)
	c := p.Cost(Tokens{Input: in, Output: out, CacheRead: cr, CacheWrite: cw})
	e.agg.observe(res, semconv.CostPerRequest, e.labelAttrs(semconv.CostPerRequest, attrs), c, ts)
	return c, true
}

// ConsumeLogs processes gen_ai.evaluation.result log records.
func (e *Engine) ConsumeLogs(ld plog.Logs, now time.Time) {
	ts := pcommon.NewTimestampFromTime(now)
	for i := 0; i < ld.ResourceLogs().Len(); i++ {
		rl := ld.ResourceLogs().At(i)
		res := rl.Resource().Attributes()
		for j := 0; j < rl.ScopeLogs().Len(); j++ {
			recs := rl.ScopeLogs().At(j).LogRecords()
			for k := 0; k < recs.Len(); k++ {
				r := recs.At(k)
				if r.EventName() != semconv.EventEvaluationResult && str(r.Attributes(), attrEventName) != semconv.EventEvaluationResult {
					continue
				}
				key := str(r.Attributes(), semconv.AttrResponseID)
				if key == "" && !r.SpanID().IsEmpty() {
					key = r.TraceID().String() + "/" + r.SpanID().String()
				}
				e.evaluation(res, r.Attributes(), r.Attributes(), key, now, ts)
			}
		}
	}
}

// evaluation records one gen_ai.evaluation.result. op holds the evaluated
// operation's attributes (the span for span events, the record itself for logs).
func (e *Engine) evaluation(res, ev, op pcommon.Map, key string, now time.Time, ts pcommon.Timestamp) {
	name := str(ev, semconv.AttrEvaluationName)
	if name == "" {
		e.stats.add(&e.stats.EvalDroppedNoName, 1)
		return
	}
	value, hasValue := floatAttr(ev, semconv.AttrEvaluationScoreValue)
	label := str(ev, semconv.AttrEvaluationScoreLabel)
	if !hasValue && label == "" {
		e.stats.add(&e.stats.EvalDroppedNoValue, 1)
		return
	}
	// Event attributes win over operation attributes (e.g. the evaluation name).
	srcs := []pcommon.Map{ev, op}
	if hasValue {
		e.agg.observe(res, semconv.EvaluationScore, e.labelAttrs(semconv.EvaluationScore, srcs...), value, ts)
	}
	e.agg.add(res, semconv.EvaluationResults, e.labelAttrs(semconv.EvaluationResults, srcs...), ts)
	if key == "" || e.evaluated.add(key+"\x00"+name, now) {
		e.agg.add(res, semconv.EvaluatedOperations, e.labelAttrs(semconv.EvaluatedOperations, srcs...), ts)
	}
}

// Flush emits completed tasks and returns all cumulative metrics.
func (e *Engine) Flush(now time.Time) pmetric.Metrics {
	e.flushTasks(now, false)
	return e.agg.emit(pcommon.NewTimestampFromTime(now))
}

// Shutdown emits every buffered task (used on connector shutdown).
func (e *Engine) Shutdown(now time.Time) pmetric.Metrics {
	e.flushTasks(now, true)
	return e.agg.emit(pcommon.NewTimestampFromTime(now))
}

// lru is a bounded set with expiry.
type lru struct {
	max   int
	ttl   time.Duration
	items map[string]*list.Element
	order *list.List
}

type lruItem struct {
	key string
	at  time.Time
}

func newLRU(maxItems int, ttl time.Duration) *lru {
	return &lru{max: maxItems, ttl: ttl, items: map[string]*list.Element{}, order: list.New()}
}

// add inserts key and reports whether it was new (or expired).
func (l *lru) add(key string, now time.Time) bool {
	l.expire(now)
	if el, ok := l.items[key]; ok {
		el.Value.(*lruItem).at = now
		l.order.MoveToBack(el)
		return false
	}
	l.items[key] = l.order.PushBack(&lruItem{key, now})
	for l.order.Len() > l.max {
		front := l.order.Front()
		delete(l.items, front.Value.(*lruItem).key)
		l.order.Remove(front)
	}
	return true
}

func (l *lru) has(key string, now time.Time) bool {
	l.expire(now)
	_, ok := l.items[key]
	return ok
}

func (l *lru) expire(now time.Time) {
	for front := l.order.Front(); front != nil; front = l.order.Front() {
		it := front.Value.(*lruItem)
		if now.Sub(it.at) < l.ttl {
			return
		}
		delete(l.items, it.key)
		l.order.Remove(front)
	}
}
