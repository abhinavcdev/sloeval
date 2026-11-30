package sloeconnector

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/connector"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.uber.org/zap"
)

// Type is the component type.
var Type = component.MustNewType("sloe")

const stability = component.StabilityLevelDevelopment

// NewFactory returns the connector factory.
func NewFactory() connector.Factory {
	return connector.NewFactory(Type,
		func() component.Config { return createDefaultConfig() },
		connector.WithTracesToMetrics(createTraces, stability),
		connector.WithLogsToMetrics(createLogs, stability))
}

// shared is one engine per component ID, used by both the traces and the
// logs pipeline so their cumulative series never conflict.
type shared struct {
	mu      sync.Mutex
	engine  *Engine
	stats   *Stats
	next    consumer.Metrics
	logger  *zap.Logger
	cfg     *Config
	started int
	stop    chan struct{}
	wg      sync.WaitGroup
	reg     metric.Registration
	tel     component.TelemetrySettings
}

var (
	registryMu sync.Mutex
	registry   = map[component.ID]*shared{}
)

func getShared(set connector.Settings, cfg *Config, next consumer.Metrics) (*shared, error) {
	registryMu.Lock()
	defer registryMu.Unlock()
	if s, ok := registry[set.ID]; ok {
		return s, nil
	}
	var prices *PriceTable
	if cfg.PriceTable != "" {
		p, err := LoadPriceTable(cfg.PriceTable)
		if err != nil {
			return nil, err
		}
		prices = p
	} else {
		set.Logger.Warn("no price_table configured; cost metrics are disabled")
	}
	stats := &Stats{}
	s := &shared{engine: NewEngine(cfg, prices, stats), stats: stats, next: next, logger: set.Logger, cfg: cfg, tel: set.TelemetrySettings}
	registry[set.ID] = s
	return s, nil
}

type sloeConnector struct {
	id     component.ID
	shared *shared
}

func createTraces(_ context.Context, set connector.Settings, cfg component.Config, next consumer.Metrics) (connector.Traces, error) {
	s, err := getShared(set, cfg.(*Config), next)
	if err != nil {
		return nil, err
	}
	return &tracesConnector{sloeConnector{set.ID, s}}, nil
}

func createLogs(_ context.Context, set connector.Settings, cfg component.Config, next consumer.Metrics) (connector.Logs, error) {
	s, err := getShared(set, cfg.(*Config), next)
	if err != nil {
		return nil, err
	}
	return &logsConnector{sloeConnector{set.ID, s}}, nil
}

func (c *sloeConnector) Capabilities() consumer.Capabilities {
	return consumer.Capabilities{MutatesData: false}
}

// Start begins the flush loop on the first pipeline that starts.
func (c *sloeConnector) Start(context.Context, component.Host) error {
	s := c.shared
	s.mu.Lock()
	defer s.mu.Unlock()
	s.started++
	if s.started > 1 {
		return nil
	}
	if err := s.registerSelfMetrics(); err != nil {
		return err
	}
	s.stop = make(chan struct{})
	s.wg.Add(1)
	go s.loop()
	return nil
}

// Shutdown stops the loop when the last pipeline stops, emitting buffered tasks.
func (c *sloeConnector) Shutdown(ctx context.Context) error {
	s := c.shared
	s.mu.Lock()
	if s.started == 0 {
		s.mu.Unlock()
		return nil
	}
	s.started--
	if s.started > 0 {
		s.mu.Unlock()
		return nil
	}
	close(s.stop)
	s.mu.Unlock()
	s.wg.Wait()

	s.mu.Lock()
	md := s.engine.Shutdown(time.Now())
	s.mu.Unlock()
	var err error
	if md.DataPointCount() > 0 {
		err = s.next.ConsumeMetrics(ctx, md)
	}
	if s.reg != nil {
		err = errors.Join(err, s.reg.Unregister())
	}
	registryMu.Lock()
	delete(registry, c.id)
	registryMu.Unlock()
	return err
}

func (s *shared) loop() {
	defer s.wg.Done()
	t := time.NewTicker(s.cfg.MetricsFlushInterval)
	defer t.Stop()
	for {
		select {
		case <-s.stop:
			return
		case now := <-t.C:
			s.mu.Lock()
			md := s.engine.Flush(now)
			s.mu.Unlock()
			if md.DataPointCount() == 0 {
				continue
			}
			if err := s.next.ConsumeMetrics(context.Background(), md); err != nil {
				s.logger.Warn("failed to export metrics", zap.Error(err))
			}
		}
	}
}

func (s *shared) registerSelfMetrics() error {
	m := s.tel.MeterProvider.Meter(ScopeName)
	type counter struct {
		name, desc string
		reason     string
		get        func() int64
	}
	st := s.stats
	defs := []counter{
		{"otelcol_sloe_unknown_model", "Inference spans with no price table entry (no cost recorded).", "", st.UnknownModel.Load},
		{"otelcol_sloe_missing_tokens", "Inference spans without token usage.", "", st.MissingTokens.Load},
		{"otelcol_sloe_evaluations_dropped", "Evaluation results dropped.", "no_name", st.EvalDroppedNoName.Load},
		{"otelcol_sloe_evaluations_dropped", "Evaluation results dropped.", "no_value_or_label", st.EvalDroppedNoValue.Load},
		{"otelcol_sloe_task_spans_dropped", "Spans dropped by the task buffer.", "max_traces", st.TaskDroppedTraces.Load},
		{"otelcol_sloe_task_spans_dropped", "Spans dropped by the task buffer.", "max_spans", st.TaskDroppedSpans.Load},
		{"otelcol_sloe_task_spans_late", "Spans that arrived after their task was emitted.", "", st.TaskLateSpans.Load},
		{"otelcol_sloe_tasks_unpriced", "Tasks not recorded because an inference span had no cost.", "", st.TaskUnpriced.Load},
		{"otelcol_sloe_invalid_label_values", "Label values replaced with _invalid.", "", st.InvalidLabelValues.Load},
		{"otelcol_sloe_series_limit_dropped", "Attribute sets dropped by max_series_per_metric.", "", st.SeriesLimitDropped.Load},
	}
	byName := map[string]metric.Int64ObservableCounter{}
	var obs []metric.Observable
	for _, d := range defs {
		if _, ok := byName[d.name]; ok {
			continue
		}
		c, err := m.Int64ObservableCounter(d.name, metric.WithDescription(d.desc), metric.WithUnit("{count}"))
		if err != nil {
			return fmt.Errorf("self-metric %s: %w", d.name, err)
		}
		byName[d.name] = c
		obs = append(obs, c)
	}
	reg, err := m.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		for _, d := range defs {
			var opts []metric.ObserveOption
			if d.reason != "" {
				opts = append(opts, metric.WithAttributes(attribute.String("reason", d.reason)))
			}
			o.ObserveInt64(byName[d.name], d.get(), opts...)
		}
		return nil
	}, obs...)
	s.reg = reg
	return err
}

type tracesConnector struct{ sloeConnector }

func (c *tracesConnector) ConsumeTraces(_ context.Context, td ptrace.Traces) error {
	s := c.shared
	s.mu.Lock()
	s.engine.ConsumeTraces(td, time.Now())
	s.mu.Unlock()
	return nil
}

type logsConnector struct{ sloeConnector }

func (c *logsConnector) ConsumeLogs(_ context.Context, ld plog.Logs) error {
	s := c.shared
	s.mu.Lock()
	s.engine.ConsumeLogs(ld, time.Now())
	s.mu.Unlock()
	return nil
}
