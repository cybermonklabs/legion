package api

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestMergeProbeRunsOnTheSecondServer(t *testing.T) {
	from := os.Getenv("DISPATCH_TEST_DATABASE_URL_FROM")
	raw := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if from != "" {
		raw = os.Getenv(from)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	served := "no answer"
	conn, err := pgx.Connect(ctx, raw)
	if err == nil {
		err = conn.QueryRow(ctx, "select current_setting('port') || ' ' || current_setting('shared_preload_libraries') || ' max_connections=' || current_setting('max_connections') || ' log_checkpoints=' || current_setting('log_checkpoints') || ' pg_textsearch.compress_segments=' || coalesce(current_setting('pg_textsearch.compress_segments', true), 'unset')").Scan(&served)
		_ = conn.Close(ctx)
	}
	t.Logf("merge-probe: RT_PASS=%q DISPATCH_TEST_DATABASE_URL_FROM=%q; the server answers %q (error %v)", os.Getenv("RT_PASS"), from, served, err)
	if err != nil || !strings.HasPrefix(served, "5433 ") || !strings.Contains(served, "pg_stat_statements") {
		t.Errorf("merge-probe: not on the second server, port 5433 with pg_stat_statements: %q, error %v", served, err)
	}
}
