package sqlite

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/burningalchemist/sql_exporter"
	"github.com/burningalchemist/sql_exporter/config"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/model"
	"gopkg.in/yaml.v2"
	_ "modernc.org/sqlite" // Registers the pure-Go "sqlite" database/sql driver.

	"github.com/grafana/alloy/internal/component"
	"github.com/grafana/alloy/internal/component/prometheus/exporter"
	"github.com/grafana/alloy/internal/featuregate"
	"github.com/grafana/alloy/internal/static/integrations"
)

func init() {
	component.Register(component.Registration{
		Name:      "prometheus.exporter.sqlite",
		Stability: featuregate.StabilityExperimental,
		Args:      Arguments{},
		Exports:   exporter.Exports{},

		Build: exporter.New(createExporter, "sqlite"),
	})
}

func createExporter(opts component.Options, args component.Arguments) (integrations.Integration, string, error) {
	a := args.(Arguments)
	cfg, err := a.toConfig()
	if err != nil {
		return nil, "", err
	}
	return integrations.NewIntegrationWithInstanceKey(opts.Logger, cfg, opts.ID)
}

// DefaultArguments holds the default settings for the sqlite exporter.
var DefaultArguments = Arguments{
	Timeout: 10 * time.Second,
}

// Arguments controls the sqlite exporter.
type Arguments struct {
	Path        string        `alloy:"path,attr"`
	QueryConfig string        `alloy:"query_config,attr"`
	Timeout     time.Duration `alloy:"timeout,attr,optional"`
}

// SetToDefault implements syntax.Defaulter.
func (a *Arguments) SetToDefault() {
	*a = DefaultArguments
}

// Validate implements syntax.Validator.
func (a *Arguments) Validate() error {
	if a.Path == "" {
		return errors.New("path must not be empty")
	}
	if a.Timeout <= 0 {
		return errors.New("timeout must be positive")
	}
	_, err := parseQueryConfig(a.QueryConfig)
	return err
}

func parseQueryConfig(s string) (*config.CollectorConfig, error) {
	var cc config.CollectorConfig
	if err := yaml.UnmarshalStrict([]byte(s), &cc); err != nil {
		return nil, fmt.Errorf("invalid query_config: %w", err)
	}
	if len(cc.Metrics) == 0 {
		return nil, errors.New("invalid query_config: no metrics defined")
	}
	return &cc, nil
}

func (a *Arguments) toConfig() (*sqliteConfig, error) {
	cc, err := parseQueryConfig(a.QueryConfig)
	if err != nil {
		return nil, err
	}
	path, err := filepath.Abs(a.Path)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve path: %w", err)
	}
	return &sqliteConfig{path: path, collector: cc, timeout: a.Timeout}, nil
}

// dataSourceName returns the sql_exporter data source name that opens the
// database at path read-only. mode=ro only takes effect in a "file:" URI: it
// rejects writes and fails instead of creating a missing file.
func dataSourceName(path string, timeout time.Duration) string {
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		// Windows drive letter, e.g. file:///C:/data/app.db.
		p = "/" + p
	}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Set("_pragma", fmt.Sprintf("busy_timeout(%d)", timeout.Milliseconds()))
	u := url.URL{Scheme: "file", Path: p, RawQuery: q.Encode()}
	// sql_exporter expands $VAR in the data source name: escape '$' so the path is used literally.
	return "sqlite:" + strings.ReplaceAll(u.String(), "$", "%24")
}

// sqliteConfig implements integrations.Config.
type sqliteConfig struct {
	path      string
	collector *config.CollectorConfig
	timeout   time.Duration
}

// Name returns the name of the integration.
func (c *sqliteConfig) Name() string {
	return "sqlite"
}

// InstanceKey returns the absolute path of the database file.
func (c *sqliteConfig) InstanceKey(_ string) (string, error) {
	return c.path, nil
}

// NewIntegration creates a new sqlite integration.
func (c *sqliteConfig) NewIntegration(l *slog.Logger) (integrations.Integration, error) {
	enablePing := false
	t, err := sql_exporter.NewTarget(
		"sqlite",
		"",
		"",
		dataSourceName(c.path, c.timeout),
		[]*config.CollectorConfig{c.collector},
		prometheus.Labels{},
		&config.GlobalConfig{
			ScrapeTimeout: model.Duration(c.timeout),
			MaxConns:      1,
			// Keep no idle connection, so every scrape opens the current file: an idle
			// connection would keep reading a database file that was replaced or deleted.
			MaxIdleConns: 0,
		},
		&enablePing,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create sqlite target: %w", err)
	}

	col := &targetCollector{target: t, timeout: c.timeout, logger: l}
	return integrations.NewCollectorIntegration(
		c.Name(),
		integrations.WithLogger(l),
		integrations.WithCollectors(col),
		integrations.WithRunner(func(ctx context.Context) error {
			<-ctx.Done()
			if err := col.close(); err != nil {
				l.Warn("failed to close sqlite target", "err", err)
			}
			return ctx.Err()
		}),
	), nil
}

// targetCollector adapts sql_exporter.Target to prometheus.Collector.
type targetCollector struct {
	target  sql_exporter.Target
	timeout time.Duration
	logger  *slog.Logger

	// mut makes close wait for running scrapes. The target reopens its connection
	// when it is used after being closed, so collecting after close must not happen.
	mut    sync.RWMutex
	closed bool
}

// close waits for running scrapes, then closes the target. Later scrapes return no metrics.
func (c *targetCollector) close() error {
	c.mut.Lock()
	defer c.mut.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	return c.target.Close()
}

// Describe sends no descriptors, which marks the collector as unchecked.
func (c *targetCollector) Describe(chan<- *prometheus.Desc) {}

// Collect runs the configured queries and sends the results as metrics.
func (c *targetCollector) Collect(ch chan<- prometheus.Metric) {
	c.mut.RLock()
	defer c.mut.RUnlock()
	if c.closed {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	defer cancel()

	metrics := make(chan sql_exporter.Metric)
	go func() {
		c.target.Collect(ctx, metrics)
		close(metrics)
	}()
	for m := range metrics {
		ch <- metric{Metric: m, logger: c.logger}
	}
}

// metric adapts sql_exporter.Metric to prometheus.Metric.
type metric struct {
	sql_exporter.Metric
	logger *slog.Logger
}

func (m metric) Write(pb *dto.Metric) error {
	return m.Metric.Write(pb)
}

// Desc converts the sql_exporter.Metric description to a prometheus.Desc.
func (m metric) Desc() *prometheus.Desc {
	d := m.Metric.Desc()
	if d == nil {
		// A nil description means the metric carries an error, returned by Write.
		err := m.Metric.Write(nil)
		m.logger.Error("failed to collect sqlite metrics", "err", err)
		return prometheus.NewInvalidDesc(err)
	}
	constLabels := make(prometheus.Labels, len(d.ConstLabels()))
	for _, l := range d.ConstLabels() {
		constLabels[l.GetName()] = l.GetValue()
	}
	return prometheus.NewDesc(d.Name(), d.Help(), d.Labels(), constLabels)
}
