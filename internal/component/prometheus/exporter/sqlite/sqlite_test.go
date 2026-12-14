package sqlite

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/grafana/alloy/syntax"
)

const testQueryConfig = `
collector_name: app
metrics:
  - metric_name: app_jobs
    type: gauge
    help: Jobs by status.
    key_labels: [status]
    values: [value]
    query: SELECT status, count(*) AS value FROM jobs GROUP BY status
`

func TestAlloyUnmarshal(t *testing.T) {
	tests := []struct {
		name    string
		config  string
		want    Arguments
		wantErr string
	}{
		{
			name:   "defaults",
			config: `path = "/var/lib/app/app.db"` + "\n" + `query_config = ` + quote(testQueryConfig),
			want:   Arguments{Path: "/var/lib/app/app.db", QueryConfig: testQueryConfig, Timeout: 10 * time.Second},
		},
		{
			name:   "custom timeout",
			config: `path = "app.db"` + "\n" + `timeout = "2s"` + "\n" + `query_config = ` + quote(testQueryConfig),
			want:   Arguments{Path: "app.db", QueryConfig: testQueryConfig, Timeout: 2 * time.Second},
		},
		{
			name:    "missing path",
			config:  `query_config = ` + quote(testQueryConfig),
			wantErr: `missing required attribute "path"`,
		},
		{
			name:    "empty path",
			config:  `path = ""` + "\n" + `query_config = ` + quote(testQueryConfig),
			wantErr: "path must not be empty",
		},
		{
			name:    "missing query_config",
			config:  `path = "app.db"`,
			wantErr: `missing required attribute "query_config"`,
		},
		{
			name:    "non-positive timeout",
			config:  `path = "app.db"` + "\n" + `timeout = "0s"` + "\n" + `query_config = ` + quote(testQueryConfig),
			wantErr: "timeout must be positive",
		},
		{
			name:    "query_config without metrics",
			config:  `path = "app.db"` + "\n" + `query_config = "collector_name: app"`,
			wantErr: "invalid query_config: no metrics defined",
		},
		{
			name:    "empty query_config",
			config:  `path = "app.db"` + "\n" + `query_config = ""`,
			wantErr: "invalid query_config: no metrics defined",
		},
		{
			name:    "query_config with unknown field",
			config:  `path = "app.db"` + "\n" + `query_config = ` + quote(testQueryConfig+"unknown: 1\n"),
			wantErr: "invalid query_config",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var args Arguments
			err := syntax.Unmarshal([]byte(tt.config), &args)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, args)
		})
	}
}

func TestDataSourceName(t *testing.T) {
	tests := []struct {
		path string
		want string
	}{
		{"/data/app.db", "sqlite:file:///data/app.db?_pragma=busy_timeout%282000%29&mode=ro"},
		{"/data/my app #1?.db", "sqlite:file:///data/my%20app%20%231%3F.db?_pragma=busy_timeout%282000%29&mode=ro"},
		{"/data/$HOME/100%.db", "sqlite:file:///data/%24HOME/100%25.db?_pragma=busy_timeout%282000%29&mode=ro"},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			require.Equal(t, tt.want, dataSourceName(tt.path, 2*time.Second))
		})
	}
}

func TestScrape(t *testing.T) {
	const jobs = "app_jobs{status=\"done\"} 2\napp_jobs{status=\"failed\"} 1\n"

	tests := []struct {
		name        string
		file        string // database file name inside the test directory
		path        string // path given to the component, relative to the test directory
		queryConfig string
		create      bool
		want        string // expected app_* samples, empty for none
	}{
		{name: "absolute path", file: "app.db", create: true, want: jobs},
		{name: "relative path", file: "app.db", path: "app.db", create: true, want: jobs},
		{name: "special characters in path", file: "my app #1$HOME%.db", create: true, want: jobs},
		{name: "missing file is not created", file: "missing.db", want: ""},
		{
			name:   "writes are rejected",
			file:   "app.db",
			create: true,
			queryConfig: `
collector_name: app
metrics:
  - metric_name: app_inserted
    type: gauge
    help: Should never be exported.
    values: [value]
    query: INSERT INTO jobs (status) VALUES ('new') RETURNING 1 AS value
`,
			want: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			file := filepath.Join(dir, tt.file)
			if tt.create {
				createTestDB(t, file)
			}
			path := tt.path
			if path == "" {
				path = file
			}
			queryConfig := tt.queryConfig
			if queryConfig == "" {
				queryConfig = testQueryConfig
			}

			args := Arguments{Path: path, QueryConfig: queryConfig, Timeout: 5 * time.Second}
			require.NoError(t, args.Validate())
			require.Equal(t, tt.want, scrape(t, args))

			if !tt.create {
				require.NoFileExists(t, file)
				return
			}
			require.Equal(t, 3, countRows(t, file), "database must not be modified")
		})
	}
}

func TestScrapeReplacedFile(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "app.db")
	createTestDB(t, file)
	args := Arguments{Path: file, QueryConfig: testQueryConfig, Timeout: 5 * time.Second}

	cfg, err := args.toConfig()
	require.NoError(t, err)
	integration, err := cfg.NewIntegration(slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)
	handler, err := integration.MetricsHandler()
	require.NoError(t, err)
	body := func() string {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
		return rec.Body.String()
	}
	require.Contains(t, body(), `app_jobs{status="done"} 2`)

	// Replace the file, as an app doing an atomic update would.
	next := filepath.Join(dir, "next.db")
	createTestDB(t, next)
	db := openTestDB(t, next, "")
	_, err = db.Exec("INSERT INTO jobs (status) VALUES ('done')")
	require.NoError(t, err)
	require.NoError(t, db.Close())
	require.NoError(t, os.Rename(next, file))

	require.Contains(t, body(), `app_jobs{status="done"} 3`)
}

func TestScrapeLockedDatabase(t *testing.T) {
	file := filepath.Join(t.TempDir(), "app.db")
	createTestDB(t, file)

	// Hold an exclusive lock, which blocks readers of a database in rollback journal mode.
	db := openTestDB(t, file, "_txlock=exclusive")
	t.Cleanup(func() { db.Close() })
	tx, err := db.Begin()
	require.NoError(t, err)
	_, err = tx.Exec("INSERT INTO jobs (status) VALUES ('locked')")
	require.NoError(t, err)

	args := Arguments{Path: file, QueryConfig: testQueryConfig, Timeout: 500 * time.Millisecond}
	start := time.Now()
	require.Empty(t, scrape(t, args))
	require.Less(t, time.Since(start), 5*time.Second, "scrape must give up after the timeout")

	require.NoError(t, tx.Rollback())
	require.Equal(t, "app_jobs{status=\"done\"} 2\napp_jobs{status=\"failed\"} 1\n", scrape(t, args))
}

// scrape runs the integration for args once and returns its app_* samples.
func scrape(t *testing.T, args Arguments) string {
	t.Helper()
	cfg, err := args.toConfig()
	require.NoError(t, err)
	integration, err := cfg.NewIntegration(slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)
	// Run the integration so that cleanup closes the database, which Windows needs to remove the directory.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = integration.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	handler, err := integration.MetricsHandler()
	require.NoError(t, err)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	require.Equal(t, 200, rec.Code)

	var samples strings.Builder
	for line := range strings.Lines(rec.Body.String()) {
		if strings.HasPrefix(line, "app_") {
			samples.WriteString(line)
		}
	}
	return samples.String()
}

// openTestDB opens file read-write through a "file:" URI, so that special characters in its name are kept.
func openTestDB(t *testing.T, file, query string) *sql.DB {
	t.Helper()
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(file), RawQuery: query}
	db, err := sql.Open("sqlite", u.String())
	require.NoError(t, err)
	return db
}

func createTestDB(t *testing.T, file string) {
	t.Helper()
	db := openTestDB(t, file, "")
	defer db.Close()
	_, err := db.Exec(`CREATE TABLE jobs (id INTEGER PRIMARY KEY, status TEXT);
		INSERT INTO jobs (status) VALUES ('done'), ('done'), ('failed')`)
	require.NoError(t, err)
}

func countRows(t *testing.T, file string) int {
	t.Helper()
	db := openTestDB(t, file, "")
	defer db.Close()
	var n int
	require.NoError(t, db.QueryRow("SELECT count(*) FROM jobs").Scan(&n))
	return n
}

func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s) + `"`
}
