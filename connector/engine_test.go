package sloeconnector

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func chat(trace, id, parent byte, attrs map[string]any) spanDef {
	a := map[string]any{"gen_ai.provider.name": "openai", "gen_ai.request.model": "gpt-4o", "gen_ai.response.model": "gpt-4o"}
	for k, v := range attrs {
		a[k] = v
	}
	return spanDef{trace: trace, id: id, parent: parent, op: "chat", attrs: a}
}

func tokens(in, out int64) map[string]any {
	return map[string]any{"gen_ai.usage.input_tokens": in, "gen_ai.usage.output_tokens": out}
}

const reqLabels = "gen_ai.operation.name=chat,gen_ai.provider.name=openai,gen_ai.request.model=gpt-4o,gen_ai.response.model=gpt-4o"

func TestRequestCost(t *testing.T) {
	tests := []struct {
		name  string
		spans []spanDef
		want  map[string]string
		stats func(*Stats) int64
		count int64
	}{
		{
			name:  "priced request",
			spans: []spanDef{chat(1, 1, 0, tokens(1000, 500))},
			want:  map[string]string{"sloe.gen_ai.request.cost.usd{" + reqLabels + "}": "count=1 sum=0.006"}, // 2026 price: 1000*2 + 500*8 per 1M
		},
		{
			name:  "unknown model is counted, not guessed",
			spans: []spanDef{chat(1, 1, 0, map[string]any{"gen_ai.response.model": "gpt-9", "gen_ai.request.model": "gpt-9", "gen_ai.usage.input_tokens": 10})},
			want:  map[string]string{},
			stats: func(s *Stats) int64 { return s.UnknownModel.Load() }, count: 1,
		},
		{
			name:  "missing tokens",
			spans: []spanDef{chat(1, 1, 0, nil)},
			want:  map[string]string{},
			stats: func(s *Stats) int64 { return s.MissingTokens.Load() }, count: 1,
		},
		{
			name:  "non-inference operations are ignored",
			spans: []spanDef{{trace: 1, id: 1, op: "execute_tool", attrs: tokens(10, 10)}},
			want:  map[string]string{},
		},
		{
			name: "prompts and free text never become labels; long values become _invalid",
			spans: []spanDef{chat(1, 1, 0, map[string]any{
				"gen_ai.usage.input_tokens": 1000, "gen_ai.usage.output_tokens": 0,
				"gen_ai.input.messages": "secret prompt", "user.id": "u1", "gen_ai.agent.name": "has a space",
			})},
			want:  map[string]string{"sloe.gen_ai.request.cost.usd{gen_ai.agent.name=_invalid," + reqLabels + "}": "count=1 sum=0.002"},
			stats: func(s *Stats) int64 { return s.InvalidLabelValues.Load() }, count: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, st := newTestEngine(nil)
			e.ConsumeTraces(traces(res, tt.spans...), t0)
			got := flat(e.Flush(t0))
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("metrics = %v\nwant %v", got, tt.want)
			}
			if tt.stats != nil && tt.stats(st) != tt.count {
				t.Errorf("stat = %d, want %d", tt.stats(st), tt.count)
			}
		})
	}
}

func eval(name string, value any, label string, extra ...string) map[string]any {
	m := map[string]any{"gen_ai.evaluation.name": name, "gen_ai.evaluation.explanation": "free text that must never be a label"}
	if value != nil {
		m["gen_ai.evaluation.score.value"] = value
	}
	if label != "" {
		m["gen_ai.evaluation.score.label"] = label
	}
	for i := 0; i+1 < len(extra); i += 2 {
		m[extra[i]] = extra[i+1]
	}
	return m
}

func TestEvaluations(t *testing.T) {
	e, st := newTestEngine(nil)
	// Span events inherit the span's operation attributes.
	e.ConsumeTraces(traces(res, spanDef{trace: 1, id: 1, op: "chat",
		attrs:  map[string]any{"gen_ai.request.model": "gpt-4o"},
		events: []map[string]any{eval("helpfulness", 0.8, "pass"), eval("helpfulness", 0.4, "fail")},
	}), t0)
	// Log records: EventName or the event.name attribute; dedupe by response id.
	e.ConsumeLogs(logs(res,
		logDef{eventName: "gen_ai.evaluation.result", attrs: eval("helpfulness", int64(1), "", "gen_ai.response.id", "r1")},
		logDef{attrs: eval("helpfulness", 0.9, "", "gen_ai.response.id", "r1")},
		logDef{attrs: eval("groundedness", nil, "grounded", "gen_ai.response.id", "r1")},
		logDef{attrs: eval("helpfulness", 0.7, "", "gen_ai.request.model", "gpt-4o"), trace: 2, span: 9},
		logDef{attrs: map[string]any{"gen_ai.evaluation.score.value": 1.0}},      // no name
		logDef{attrs: eval("helpfulness", nil, "")},                              // no value or label
		logDef{eventName: "something.else", attrs: eval("helpfulness", 1.0, "")}, // not an evaluation
	), t0)
	got := flat(e.Flush(t0))
	want := map[string]string{
		"sloe.gen_ai.evaluation.score{gen_ai.evaluation.name=helpfulness,gen_ai.operation.name=chat,gen_ai.request.model=gpt-4o}":                                      "count=2 sum=1.2",
		"sloe.gen_ai.evaluation.score{gen_ai.evaluation.name=helpfulness}":                                                                                             "count=2 sum=1.9",
		"sloe.gen_ai.evaluation.score{gen_ai.evaluation.name=helpfulness,gen_ai.request.model=gpt-4o}":                                                                 "count=1 sum=0.7",
		"sloe.gen_ai.evaluation.results{gen_ai.evaluation.name=helpfulness,gen_ai.evaluation.score.label=pass,gen_ai.operation.name=chat,gen_ai.request.model=gpt-4o}": "1",
		"sloe.gen_ai.evaluation.results{gen_ai.evaluation.name=helpfulness,gen_ai.evaluation.score.label=fail,gen_ai.operation.name=chat,gen_ai.request.model=gpt-4o}": "1",
		"sloe.gen_ai.evaluation.results{gen_ai.evaluation.name=helpfulness}":                                                                                           "2",
		"sloe.gen_ai.evaluation.results{gen_ai.evaluation.name=groundedness,gen_ai.evaluation.score.label=grounded}":                                                   "1",
		"sloe.gen_ai.evaluation.results{gen_ai.evaluation.name=helpfulness,gen_ai.request.model=gpt-4o}":                                                               "1",
		// One operation per (operation key, evaluator): span 1/1 once for helpfulness; r1 once per evaluator.
		"sloe.gen_ai.evaluation.evaluated_operations{gen_ai.evaluation.name=helpfulness,gen_ai.operation.name=chat,gen_ai.request.model=gpt-4o}": "1",
		"sloe.gen_ai.evaluation.evaluated_operations{gen_ai.evaluation.name=helpfulness}":                                                        "1",
		"sloe.gen_ai.evaluation.evaluated_operations{gen_ai.evaluation.name=groundedness}":                                                       "1",
		"sloe.gen_ai.evaluation.evaluated_operations{gen_ai.evaluation.name=helpfulness,gen_ai.request.model=gpt-4o}":                            "1",
	}
	if !reflect.DeepEqual(got, want) {
		for k, v := range got {
			if want[k] != v {
				t.Errorf("got  %s = %s (want %q)", k, v, want[k])
			}
		}
		for k := range want {
			if _, ok := got[k]; !ok {
				t.Errorf("missing %s", k)
			}
		}
	}
	for k := range got {
		if strings.Contains(k, "explanation") {
			t.Errorf("explanation leaked into labels: %s", k)
		}
	}
	if st.EvalDroppedNoName.Load() != 1 || st.EvalDroppedNoValue.Load() != 1 {
		t.Errorf("drop stats = %d, %d", st.EvalDroppedNoName.Load(), st.EvalDroppedNoValue.Load())
	}
	// Dedupe window: the same response is counted again after it expires.
	e.ConsumeLogs(logs(res, logDef{attrs: eval("groundedness", nil, "grounded", "gen_ai.response.id", "r1")}), t0.Add(2*time.Hour))
	if got := flat(e.Flush(t0.Add(2 * time.Hour)))["sloe.gen_ai.evaluation.evaluated_operations{gen_ai.evaluation.name=groundedness}"]; got != "2" {
		t.Errorf("after dedupe window: %s", got)
	}
}

func agent(trace, id, parent byte, name string, extra map[string]any) spanDef {
	a := map[string]any{"gen_ai.agent.name": name}
	for k, v := range extra {
		a[k] = v
	}
	return spanDef{trace: trace, id: id, parent: parent, op: "invoke_agent", attrs: a}
}

func TestTaskCost(t *testing.T) {
	tests := []struct {
		name  string
		spans []spanDef
		want  map[string]string
		check func(*testing.T, *Stats)
	}{
		{
			name: "outermost agent sums nested agents and inference",
			spans: []spanDef{
				agent(1, 1, 0, "planner", nil),
				agent(1, 2, 1, "researcher", nil), // nested: part of planner's task
				chat(1, 3, 2, tokens(1000, 0)),    // 0.002 (2026 price)
				chat(1, 4, 1, tokens(0, 1000)),    // 0.008
				{trace: 1, id: 5, parent: 3, op: "execute_tool"},
			},
			want: map[string]string{"sloe.gen_ai.task.cost.usd{gen_ai.agent.name=planner}": "count=1 sum=0.01"},
		},
		{
			name: "two root agents in one trace are two tasks",
			spans: []spanDef{
				agent(1, 1, 0, "a", nil), chat(1, 2, 1, tokens(1000, 0)),
				agent(1, 3, 0, "a", nil), chat(1, 4, 3, tokens(2000, 0)),
			},
			want: map[string]string{"sloe.gen_ai.task.cost.usd{gen_ai.agent.name=a}": "count=2 sum=0.006"},
		},
		{
			name: "sloe.task.id groups spans across traces",
			spans: []spanDef{
				agent(1, 1, 0, "support", map[string]any{"sloe.task.id": "ticket-42"}), chat(1, 2, 1, tokens(1000, 0)),
				chat(2, 3, 0, map[string]any{"sloe.task.id": "ticket-42", "gen_ai.usage.input_tokens": 1000}),
			},
			want: map[string]string{"sloe.gen_ai.task.cost.usd{gen_ai.agent.name=support}": "count=1 sum=0.004"},
		},
		{
			name: "a task with an unpriced inference is not recorded",
			spans: []spanDef{
				agent(1, 1, 0, "a", nil), chat(1, 2, 1, tokens(1000, 0)),
				chat(1, 3, 1, map[string]any{"gen_ai.response.model": "gpt-9", "gen_ai.usage.input_tokens": 5}),
			},
			want:  map[string]string{},
			check: func(t *testing.T, s *Stats) { assertStat(t, "unpriced", s.TaskUnpriced.Load(), 1) },
		},
		{
			name:  "inference outside an agent is not a task",
			spans: []spanDef{chat(1, 1, 0, tokens(1000, 0))},
			want:  map[string]string{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, st := newTestEngine(nil)
			e.ConsumeTraces(traces(res, tt.spans...), t0)
			if got := tasksOnly(flat(e.Flush(t0))); len(got) != 0 {
				t.Fatalf("emitted before settle_time: %v", got)
			}
			got := tasksOnly(flat(e.Flush(t0.Add(31 * time.Second))))
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("tasks = %v\nwant %v", got, tt.want)
			}
			if tt.check != nil {
				tt.check(t, st)
			}
		})
	}
}

func tasksOnly(m map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		if strings.HasPrefix(k, "sloe.gen_ai.task.cost.usd") {
			out[k] = v
		}
	}
	return out
}

func assertStat(t *testing.T, name string, got, want int64) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %d, want %d", name, got, want)
	}
}

func TestTaskBufferLimits(t *testing.T) {
	t.Run("late spans", func(t *testing.T) {
		e, st := newTestEngine(nil)
		e.ConsumeTraces(traces(res, agent(1, 1, 0, "a", nil), chat(1, 2, 1, tokens(1000, 0))), t0)
		e.Flush(t0.Add(time.Minute))
		e.ConsumeTraces(traces(res, chat(1, 3, 1, tokens(1000, 0))), t0.Add(2*time.Minute))
		assertStat(t, "late", st.TaskLateSpans.Load(), 1)
	})
	t.Run("max traces evicts the oldest", func(t *testing.T) {
		e, st := newTestEngine(func(c *Config) { c.Tasks.MaxTraces = 2 })
		for i := byte(1); i <= 3; i++ {
			e.ConsumeTraces(traces(res, agent(i, 1, 0, "a", nil), chat(i, 2, 1, tokens(1000, 0))), t0)
		}
		assertStat(t, "dropped", st.TaskDroppedTraces.Load(), 2)
		if got := tasksOnly(flat(e.Flush(t0.Add(time.Minute)))); got["sloe.gen_ai.task.cost.usd{gen_ai.agent.name=a}"] != "count=2 sum=0.004" {
			t.Errorf("tasks = %v", got)
		}
	})
	t.Run("max spans per trace", func(t *testing.T) {
		e, st := newTestEngine(func(c *Config) { c.Tasks.MaxSpansPerTrace = 2 })
		e.ConsumeTraces(traces(res, agent(1, 1, 0, "a", nil), chat(1, 2, 1, tokens(1, 0)), chat(1, 3, 1, tokens(1, 0))), t0)
		assertStat(t, "dropped spans", st.TaskDroppedSpans.Load(), 1)
	})
	t.Run("shutdown flushes buffered tasks", func(t *testing.T) {
		e, _ := newTestEngine(nil)
		e.ConsumeTraces(traces(res, agent(1, 1, 0, "a", nil), chat(1, 2, 1, tokens(1000, 0))), t0)
		if got := tasksOnly(flat(e.Shutdown(t0))); len(got) != 1 {
			t.Errorf("tasks on shutdown = %v", got)
		}
	})
	t.Run("settle time restarts with each new span", func(t *testing.T) {
		e, _ := newTestEngine(nil)
		e.ConsumeTraces(traces(res, agent(1, 1, 0, "a", nil)), t0)
		e.ConsumeTraces(traces(res, chat(1, 2, 1, tokens(1000, 0))), t0.Add(20*time.Second))
		if got := tasksOnly(flat(e.Flush(t0.Add(40 * time.Second)))); len(got) != 0 {
			t.Errorf("emitted too early: %v", got)
		}
		if got := tasksOnly(flat(e.Flush(t0.Add(51 * time.Second)))); len(got) != 1 {
			t.Errorf("not emitted after settle: %v", got)
		}
	})
}

func TestDerivedAndLimits(t *testing.T) {
	t.Run("derived metrics are off by default", func(t *testing.T) {
		e, _ := newTestEngine(nil)
		e.ConsumeTraces(traces(res, chat(1, 1, 0, map[string]any{"gen_ai.response.time_to_first_chunk": 0.3}),
			spanDef{trace: 1, id: 2, op: "execute_tool"}), t0)
		for k := range flat(e.Flush(t0)) {
			if strings.HasPrefix(k, "gen_ai.") {
				t.Errorf("derived metric emitted while disabled: %s", k)
			}
		}
	})
	t.Run("derived ttft and tool duration", func(t *testing.T) {
		e, _ := newTestEngine(func(c *Config) { c.Derive = DeriveConfig{TimeToFirstChunk: true, ExecuteToolDuration: true} })
		e.ConsumeTraces(traces(res,
			chat(1, 1, 0, map[string]any{"gen_ai.response.time_to_first_chunk": 0.3}),
			spanDef{trace: 1, id: 2, op: "execute_tool", attrs: map[string]any{"gen_ai.tool.name": "search"}, dur: 2 * time.Second},
			spanDef{trace: 1, id: 3, op: "execute_tool", attrs: map[string]any{"gen_ai.tool.name": "search"}, errStatus: true},
		), t0)
		got := flat(e.Flush(t0))
		want := map[string]string{
			"gen_ai.client.inference.time_to_first_chunk{" + reqLabels + "}":          "count=1 sum=0.3",
			"gen_ai.execute_tool.duration{gen_ai.tool.name=search}":                   "count=1 sum=2",
			"gen_ai.execute_tool.duration{error.type=_OTHER,gen_ai.tool.name=search}": "count=1 sum=1",
		}
		for k, v := range want {
			if got[k] != v {
				t.Errorf("%s = %q, want %q (all: %v)", k, got[k], v, got)
			}
		}
	})
	t.Run("series cap", func(t *testing.T) {
		e, st := newTestEngine(func(c *Config) { c.MaxSeriesPerMetric = 2 })
		for _, m := range []string{"a", "b", "c"} {
			e.ConsumeLogs(logs(res, logDef{attrs: eval("helpfulness", 1.0, "", "gen_ai.request.model", m)}), t0)
		}
		if st.SeriesLimitDropped.Load() == 0 {
			t.Error("series cap not enforced")
		}
	})
	t.Run("no price table: no cost, no task buffering", func(t *testing.T) {
		st := &Stats{}
		e := NewEngine(createDefaultConfig(), nil, st)
		e.ConsumeTraces(traces(res, agent(1, 1, 0, "a", nil), chat(1, 2, 1, tokens(1000, 0))), t0)
		if got := flat(e.Shutdown(t0)); len(got) != 0 {
			t.Errorf("metrics without a price table: %v", got)
		}
	})
}

func TestHistogramBucketsAreUpperInclusive(t *testing.T) {
	e, _ := newTestEngine(func(c *Config) { c.Buckets = map[string][]float64{"evaluation_score": {0.5, 0.7, 1}} })
	e.ConsumeLogs(logs(res,
		logDef{attrs: eval("h", 0.7, "")}, logDef{attrs: eval("h", 0.69, "")}, logDef{attrs: eval("h", 2.0, "")},
	), t0)
	md := e.Flush(t0)
	m := md.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics()
	for i := 0; i < m.Len(); i++ {
		if m.At(i).Name() == "sloe.gen_ai.evaluation.score" {
			dp := m.At(i).Histogram().DataPoints().At(0)
			if got, want := dp.BucketCounts().AsRaw(), []uint64{0, 2, 0, 1}; !reflect.DeepEqual(got, want) {
				t.Errorf("bucket counts = %v, want %v (le 0.7 includes 0.7)", got, want)
			}
			return
		}
	}
	t.Fatal("score histogram not found")
}
