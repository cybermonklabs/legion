package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The cutover runs in a transaction of the store's pool, as the startup announcer opens it. It
// bounds its lock waits with a local lock_timeout and, once made, puts back the transaction's own,
// so the announcer's statements after it wait as before. A cutover whose statement fails answers
// that failure, and the rollback after it leaves the pool's sessions at their own lock_timeout.
func TestTheDeliveryRankCutoverPutsBackItsTransactionsLockWait(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	ctx := t.Context()
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "WAITS", "name": "WAITS"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create WAITS: status=%d body=%s", response.Code, response.Body.String())
	}
	cutover := DeliveryRankCutover(deps, "6648664866486648664866486648664866486648")
	lockWait := func(tx pgx.Tx) string {
		t.Helper()
		var setting string
		if err := tx.QueryRow(ctx, `select current_setting('lock_timeout')`).Scan(&setting); err != nil {
			t.Fatalf("read lock_timeout: %v", err)
		}
		return setting
	}
	begin := func() pgx.Tx {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		testcleanup.Add(t, func() { _ = tx.Rollback(ctx) })
		return tx
	}

	made := begin()
	if _, err := made.Exec(ctx, `select set_config('lock_timeout', '7s', true)`); err != nil {
		t.Fatal(err)
	}
	if committed, err := cutover(ctx, made); err != nil || committed == nil {
		t.Fatalf("the cutover answered %v (a commit step: %t), want it made", err, committed != nil)
	}
	if got := lockWait(made); got != "7s" {
		t.Errorf("the made cutover left lock_timeout %q in its transaction, want the transaction's own 7s", got)
	}
	if err := made.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	seedExec(t, database, "refuse the cutover's project.updated", `
		create function refuse_cutover_update() returns trigger language plpgsql as $$
		begin
			if new.type = 'project.updated' then
				raise exception 'refused the cutover''s project.updated';
			end if;
			return new;
		end $$;
		create trigger refuse_cutover_update before insert on events for each row execute function refuse_cutover_update()`)
	own := lockWait(begin())
	failed := begin()
	if _, err := cutover(ctx, failed); err == nil || !strings.Contains(err.Error(), "refused the cutover's project.updated") {
		t.Fatalf("the cutover whose event append fails answered %v, want that refusal", err)
	}
	if err := failed.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if got := lockWait(begin()); got != own {
		t.Errorf("after the failed cutover's rollback lock_timeout is %q, want the sessions' own %q", got, own)
	}
}
