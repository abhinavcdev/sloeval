package sloeconnector

import (
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/k8capsule/sloeval/pkg/labels"
	"github.com/k8capsule/sloeval/pkg/semconv"
)

// spanRec is what the task buffer keeps per span: enough to walk ancestry.
type spanRec struct {
	parent    pcommon.SpanID
	agent     bool
	agentName string
	agentRes  pcommon.Map // resource of agent spans (task roots)
	inference bool
	cost      float64
	hasCost   bool
	taskID    string
}

type traceBuf struct {
	id       pcommon.TraceID
	spans    map[pcommon.SpanID]*spanRec
	lastSeen time.Time
	res      pcommon.Map // resource of the first span, fallback for sloe.task.id tasks
}

// taskByID accumulates a task identified by the sloe.task.id attribute,
// possibly across traces.
type taskByID struct {
	cost       float64
	inferences int
	unpriced   int
	lastSeen   time.Time
	agentName  string
	res        pcommon.Map
}

func (e *Engine) buffer(res pcommon.Map, sp ptrace.Span, op string, cost float64, hasCost bool, now time.Time) {
	if e.prices == nil {
		return // no cost, no tasks
	}
	tid := sp.TraceID()
	if e.done.has(tid.String(), now) {
		e.stats.add(&e.stats.TaskLateSpans, 1)
		return
	}
	tb, ok := e.traces[tid]
	if !ok {
		if len(e.traces) >= e.cfg.Tasks.MaxTraces {
			oldest := e.order.Front()
			ob := oldest.Value.(*traceBuf)
			e.stats.add(&e.stats.TaskDroppedTraces, int64(len(ob.spans)))
			delete(e.traces, ob.id)
			e.order.Remove(oldest)
		}
		tb = &traceBuf{id: tid, spans: map[pcommon.SpanID]*spanRec{}, res: pcommon.NewMap()}
		res.CopyTo(tb.res)
		e.traces[tid] = tb
		e.order.PushBack(tb)
	}
	if len(tb.spans) >= e.cfg.Tasks.MaxSpansPerTrace {
		e.stats.add(&e.stats.TaskDroppedSpans, 1)
		return
	}
	attrs := sp.Attributes()
	rec := &spanRec{
		parent:    sp.ParentSpanID(),
		agent:     op == semconv.OpInvokeAgent,
		inference: e.inference[op],
		cost:      cost,
		hasCost:   hasCost,
		taskID:    str(attrs, semconv.AttrSloeTaskID),
	}
	if rec.agent {
		rec.agentName = str(attrs, semconv.AttrAgentName)
		rec.agentRes = pcommon.NewMap()
		res.CopyTo(rec.agentRes)
	}
	tb.spans[sp.SpanID()] = rec
	tb.lastSeen = now
	// Keep e.order sorted by lastSeen: move this trace to the back.
	for el := e.order.Back(); el != nil; el = el.Prev() {
		if el.Value.(*traceBuf) == tb {
			e.order.MoveToBack(el)
			break
		}
	}
}

type rootTask struct {
	cost       float64
	inferences int
	unpriced   int
}

// flushTasks assembles tasks of settled traces (all traces if all is set).
func (e *Engine) flushTasks(now time.Time, all bool) {
	settle := e.cfg.Tasks.SettleTime
	ts := pcommon.NewTimestampFromTime(now)
	for el := e.order.Front(); el != nil; {
		next := el.Next()
		tb := el.Value.(*traceBuf)
		if !all && now.Sub(tb.lastSeen) < settle {
			break // e.order is sorted by lastSeen
		}
		e.assemble(tb, ts)
		e.done.add(tb.id.String(), now)
		delete(e.traces, tb.id)
		e.order.Remove(el)
		el = next
	}
	for id, t := range e.tasks {
		if all || now.Sub(t.lastSeen) >= settle {
			e.emitTask(t.res, t.agentName, rootTask{t.cost, t.inferences, t.unpriced}, ts)
			delete(e.tasks, id)
		}
	}
}

// assemble assigns each inference span to its task: the nearest
// ancestor-or-self with sloe.task.id, else the outermost invoke_agent ancestor.
func (e *Engine) assemble(tb *traceBuf, ts pcommon.Timestamp) {
	roots := map[pcommon.SpanID]*rootTask{}
	for id, s := range tb.spans {
		if s.taskID != "" {
			t := e.task(s.taskID, tb)
			if s.agent && t.agentName == "" {
				t.agentName, t.res = s.agentName, s.agentRes
			}
		}
		if !s.inference {
			continue
		}
		var outerAgent pcommon.SpanID
		taskID := ""
		seen := 0
		for cur, rec := id, s; rec != nil && seen <= len(tb.spans); seen++ {
			if taskID == "" && rec.taskID != "" {
				taskID = rec.taskID
			}
			if rec.agent {
				outerAgent = cur
			}
			cur = rec.parent
			rec = tb.spans[cur]
		}
		var rt *rootTask
		switch {
		case taskID != "":
			t := e.task(taskID, tb)
			t.inferences++
			if s.hasCost {
				t.cost += s.cost
			} else {
				t.unpriced++
			}
			continue
		case !outerAgent.IsEmpty():
			rt = roots[outerAgent]
			if rt == nil {
				rt = &rootTask{}
				roots[outerAgent] = rt
			}
		default:
			continue // not part of an agent task
		}
		rt.inferences++
		if s.hasCost {
			rt.cost += s.cost
		} else {
			rt.unpriced++
		}
	}
	for id, rt := range roots {
		root := tb.spans[id]
		e.emitTask(root.agentRes, root.agentName, *rt, ts)
	}
}

// task returns the sloe.task.id task, which settles relative to the last
// span seen in any of its traces.
func (e *Engine) task(id string, tb *traceBuf) *taskByID {
	t, ok := e.tasks[id]
	if !ok {
		t = &taskByID{res: tb.res}
		e.tasks[id] = t
	}
	if tb.lastSeen.After(t.lastSeen) {
		t.lastSeen = tb.lastSeen
	}
	return t
}

func (e *Engine) emitTask(res pcommon.Map, agentName string, rt rootTask, ts pcommon.Timestamp) {
	if rt.inferences == 0 {
		return
	}
	if rt.unpriced > 0 {
		// A partial sum would understate the cost; count it instead.
		e.stats.add(&e.stats.TaskUnpriced, 1)
		return
	}
	var as []attr
	if agentName != "" && labels.IsAllowed(semconv.PromLabel(semconv.AttrAgentName)) {
		as = append(as, attr{semconv.AttrAgentName, e.sanitize(agentName)})
	}
	if res == (pcommon.Map{}) {
		res = pcommon.NewMap()
	}
	e.agg.observe(res, semconv.CostPerTask, as, rt.cost, ts)
}
