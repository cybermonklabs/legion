//go:build testhooks

package apitest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// IndexStands reads whether the relation name is an index and, where it is, whether it is valid.
func IndexStands(t *testing.T, database *store.Store, name string) (found, valid bool) {
	t.Helper()
	err := database.Pool.QueryRow(context.Background(), `select i.indisvalid from pg_index i
		where i.indexrelid = to_regclass($1)`, name).Scan(&valid)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false
	}
	if err != nil {
		t.Fatalf("read whether %s stands: %v", name, err)
	}
	return true, valid
}

// ConnectOwn opens a session of the test's own on database's database, closed at the test's end.
func ConnectOwn(t *testing.T, database *store.Store) *pgx.Conn {
	t.Helper()
	conn, err := pgx.ConnectConfig(context.Background(), database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { conn.Close(context.Background()) })
	return conn
}

// StartPartialIndexScan starts a build of the partial index on table in a session of its own and
// returns once that build scans the table; end cancels it. The session lifts its role's default
// statement_timeout (store.RoleStatementTimeout), which would end the scan under a slow test.
func StartPartialIndexScan(t *testing.T, database *store.Store, index, table string) (end func()) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `create or replace function api_sleep_row(i integer) returns boolean
		language plpgsql immutable as $$ begin perform pg_sleep(0.005); return true; end $$`); err != nil {
		t.Fatalf("make api_sleep_row: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, "create table if not exists "+table+" as select generate_series(1, 60000) id"); err != nil {
		t.Fatalf("make %s: %v", table, err)
	}
	conn := ConnectOwn(t, database)
	if _, err := conn.Exec(ctx, "set statement_timeout = 0"); err != nil {
		t.Fatalf("lift the role's statement_timeout from the partial build of %s: %v", index, err)
	}
	pid := conn.PgConn().PID()
	done := make(chan error, 1)
	go func() {
		_, err := conn.Exec(ctx, "create index concurrently "+index+" on "+table+" (id) where api_sleep_row(id)")
		done <- err
	}()
	testwait.Until(t, fmt.Sprintf("the partial build of %s to scan %s", index, table), func() (struct{}, bool) {
		var scanning bool
		err := database.Pool.QueryRow(ctx, `select exists (select from pg_stat_progress_create_index
			where pid = $1 and relid = to_regclass($2) and phase = 'building index: scanning table'
			  and datid = (select oid from pg_database where datname = current_database()))`, pid, table).Scan(&scanning)
		return struct{}{}, err == nil && scanning
	})
	ended := false
	end = func() {
		t.Helper()
		if ended {
			return
		}
		ended = true
		if _, err := database.Pool.Exec(ctx, "select pg_cancel_backend($1)", pid); err != nil {
			t.Fatalf("cancel the partial build of %s: %v", index, err)
		}
		if err := testwait.Receive(t, "the cancelled partial build to return", done); !store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
			t.Fatalf("the cancelled partial build of %s returned %v, want SQLSTATE 57014", index, err)
		}
	}
	testcleanup.Add(t, end)
	return end
}

// LinesOf answers the records of level whose message is message.
func LinesOf(records *logtest.Recorder, level slog.Level, message string) []slog.Record {
	var lines []slog.Record
	for _, record := range records.Records() {
		if record.Level == level && record.Message == message {
			lines = append(lines, record)
		}
	}
	return lines
}
