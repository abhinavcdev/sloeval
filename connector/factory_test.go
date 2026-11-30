package sloeconnector

import (
	"context"
	"testing"
	"time"

	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/connector/connectortest"
	"go.opentelemetry.io/collector/consumer/consumertest"
)

func TestFactoryLifecycle(t *testing.T) {
	f := NewFactory()
	if f.Type() != Type {
		t.Fatalf("type = %s", f.Type())
	}
	cfg := f.CreateDefaultConfig().(*Config)
	cfg.PriceTable = "examples/prices.example.yaml"
	cfg.MetricsFlushInterval = 10 * time.Millisecond
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	sink := &consumertest.MetricsSink{}
	set := connectortest.NewNopSettings(Type)
	ctx := context.Background()

	tc, err := f.CreateTracesToMetrics(ctx, set, cfg, sink)
	if err != nil {
		t.Fatal(err)
	}
	lc, err := f.CreateLogsToMetrics(ctx, set, cfg, sink)
	if err != nil {
		t.Fatal(err)
	}
	host := componenttest.NewNopHost()
	if err := tc.Start(ctx, host); err != nil {
		t.Fatal(err)
	}
	if err := lc.Start(ctx, host); err != nil {
		t.Fatal(err)
	}
	if err := tc.ConsumeTraces(ctx, traces(res, agent(1, 1, 0, "a", nil), chat(1, 2, 1, tokens(1000, 0)))); err != nil {
		t.Fatal(err)
	}
	if err := lc.ConsumeLogs(ctx, logs(res, logDef{attrs: eval("helpfulness", 0.9, "")})); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for sink.DataPointCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if sink.DataPointCount() == 0 {
		t.Fatal("no metrics flushed")
	}
	if err := tc.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := lc.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	// The last shutdown flushes buffered tasks: the task cost must appear.
	last := sink.AllMetrics()[len(sink.AllMetrics())-1]
	if got := tasksOnly(flat(last)); len(got) != 1 {
		t.Errorf("task cost after shutdown = %v", got)
	}
}

func TestFactoryRejectsBadPriceTable(t *testing.T) {
	f := NewFactory()
	cfg := f.CreateDefaultConfig().(*Config)
	cfg.PriceTable = "does-not-exist.yaml"
	_, err := f.CreateTracesToMetrics(context.Background(), connectortest.NewNopSettings(Type), cfg, &consumertest.MetricsSink{})
	if err == nil {
		t.Fatal("expected an error for a missing price table")
	}
}
