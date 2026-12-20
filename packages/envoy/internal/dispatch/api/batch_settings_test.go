package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/pooltest"
)

// TestASettingQueuedForABatchHoldsForItsStatementsAndIsGoneAfterWithNoWarning: queueLocalSetting
// queues a setting at the head of a batch sent on the pool, outside any explicit transaction. The
// batch's statements after it read the value; the connection's next statement, on the same
// connection (a pool of one), reads the default again; and the server sends no notice. Two
// controls show each check can fail: `set local`, the statement it replaced, holds for the batch
// too but sends "SET LOCAL can only be used in transaction blocks", and a session setting
// (set_config's is_local false) holds past the batch.
func TestASettingQueuedForABatchHoldsForItsStatementsAndIsGoneAfterWithNoWarning(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var mu sync.Mutex
	var notices []string
	one := pooltest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) {
			mu.Lock()
			defer mu.Unlock()
			notices = append(notices, notice.Message)
		}
	})
	setting := func() string {
		t.Helper()
		var value string
		if err := one.Pool.QueryRow(ctx, `select current_setting('work_mem')`).Scan(&value); err != nil {
			t.Fatalf("read work_mem: %v", err)
		}
		return value
	}
	takeNotices := func() []string {
		mu.Lock()
		defer mu.Unlock()
		taken := notices
		notices = nil
		return taken
	}
	initial := setting()
	if initial == "8MB" {
		t.Fatal("the connection's work_mem is already 8MB, so the test could not tell the batch's setting from the default")
	}
	for _, tc := range []struct {
		name       string
		queue      func(batch *pgx.Batch)
		warns      bool
		afterIsSet bool
	}{
		{"queueLocalSetting", func(batch *pgx.Batch) { queueLocalSetting(batch, "work_mem", "8MB") }, false, false},
		{"control: set local", func(batch *pgx.Batch) { batch.Queue(`set local work_mem = '8MB'`) }, true, false},
		{"control: a session setting", func(batch *pgx.Batch) { batch.Queue(`select set_config('work_mem', '8MB', false)`) }, false, true},
	} {
		takeNotices()
		batch := &pgx.Batch{}
		tc.queue(batch)
		var during string
		batch.Queue(`select current_setting('work_mem')`).QueryRow(func(row pgx.Row) error { return row.Scan(&during) })
		if err := one.Pool.SendBatch(ctx, batch).Close(); err != nil {
			t.Fatalf("%s: send the batch: %v", tc.name, err)
		}
		after := setting()
		warned := slices.ContainsFunc(takeNotices(), func(message string) bool { return strings.Contains(message, "SET LOCAL") })
		switch {
		case during != "8MB":
			t.Errorf("%s: the batch's statement read work_mem %s, want 8MB", tc.name, during)
		case (after == "8MB") != tc.afterIsSet:
			t.Errorf("%s: the next statement read work_mem %s, want 8MB still set=%v (default %s)", tc.name, after, tc.afterIsSet, initial)
		case warned != tc.warns:
			t.Errorf("%s: the server warned of SET LOCAL=%v, want %v", tc.name, warned, tc.warns)
		}
		if _, err := one.Pool.Exec(ctx, `reset work_mem`); err != nil {
			t.Fatalf("%s: reset work_mem: %v", tc.name, err)
		}
	}
}

// TestTheAskReadQueuesItsPlanSettingThroughTheHelper: the single-ask read (GET /api/v1/asks/{id},
// attachAskReadFields) sends its counts and parts in one batch on the pool, outside any explicit
// transaction, and tunes that batch's plan with one setting. It queues that setting through
// queueLocalSetting (localSettingSQL) and sends no SET, so Postgres logs no "SET LOCAL can only be
// used in transaction blocks" for it. The control is the read as main had it, `set local
// plan_cache_mode = force_generic_plan` queued in the batch, which this test reads as 0 of the
// helper's settings and 1 SET.
func TestTheAskReadQueuesItsPlanSettingThroughTheHelper(t *testing.T) {
	t.Parallel()
	counter := &roundTrips{}
	options, _ := tracedIssueReadOptions(t, counter)
	handler, _, _ := newTestServer(t, options)
	issue := createInteractionIssue(t, handler, "TEST", "An ask read's settings", "A spec")
	ask := createPartAsk(t, handler, issue.Key, "Which day do we ship?",
		map[string]string{"label": "Monday"}, map[string]string{"label": "Tuesday"})
	counter.takeSettings()
	if response := countedGet(t, handler, "/api/v1/asks/"+ask.ID); response.Code != http.StatusOK {
		t.Fatalf("read the ask: status %d: %s", response.Code, response.Body.String())
	}
	local, set := counter.takeSettings()
	if local != 1 || set != 0 {
		t.Errorf("the ask read ran %d queued local settings and %d SETs; want 1 and 0", local, set)
	}
}
