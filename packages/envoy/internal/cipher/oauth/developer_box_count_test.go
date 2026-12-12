package oauth_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// TestTheCountWaitsForADeveloperBoxTokenWhoseCommitIsLate checks that the broker's count of a
// project's developer-box tokens waits for a store that passed its age check and whose COMMIT is
// held (a deferred trigger blocks it), and then counts its token; and that a store held before it
// takes its lock, whose answer ages past projectaccess.CacheTTL meanwhile, stores nothing after a
// count that ran in between.
func TestTheCountWaitsForADeveloperBoxTokenWhoseCommitIsLate(t *testing.T) {
	t.Parallel()
	f, key, machine, closed := newDeveloperBoxFenceFixture(t)
	machineForm := func(session string) url.Values {
		return withProjects(exchangeForm(machine, oauthwire.SubjectTokenTypeAccessToken, session), project)
	}
	startTrade := func(t *testing.T, session string) <-chan tokenAnswer {
		t.Helper()
		endpoint := f.url + "/token"
		form, proof := machineForm(session), dpopProof(t, key, endpoint)
		answered := make(chan tokenAnswer, 1)
		go func() { answered <- postToken(endpoint, form, proof) }()
		return answered
	}
	broker := &store.Store{Pool: f.pool}
	if !t.Run("late commit", func(t *testing.T) {
		ctx := testwait.Context(t)
		// Use a separate session and PostgreSQL's two-integer lock namespace, so the gate
		// cannot share a key with the broker's one-bigint project lock.
		gate, err := pgx.ConnectConfig(ctx, f.pool.Config().ConnConfig)
		if err != nil {
			t.Fatalf("connect to hold the commit gate: %v", err)
		}
		defer gate.Close(t.Context())
		t.Cleanup(func() {
			if _, err := f.pool.Exec(ctx, `drop trigger if exists hold_devbox_test_commit on oauth_access_tokens;
				drop function if exists hold_devbox_test_commit()`); err != nil {
				t.Errorf("drop the commit gate: %v", err)
			}
		})
		for _, sql := range []string{
			`create function hold_devbox_test_commit() returns trigger language plpgsql as $$
			begin
				perform pg_advisory_lock(6182, 1);
				perform pg_advisory_unlock(6182, 1);
				return new;
			end;
			$$`,
			`create constraint trigger hold_devbox_test_commit after insert on oauth_access_tokens
			deferrable initially deferred for each row execute function hold_devbox_test_commit()`,
			`select pg_advisory_lock(6182, 1)`,
		} {
			if _, err := gate.Exec(ctx, sql); err != nil {
				t.Fatalf("set up the commit gate: %v", err)
			}
		}
		trade := startTrade(t, "ada-devbox-late-commit")
		gatePID := gate.PgConn().PID()
		waitForBlocked(t, f.pool, gatePID, "commit")
		var storePID int32
		if err := f.pool.QueryRow(ctx, `select pid from pg_stat_activity
			where $1 = any(pg_blocking_pids(pid)) and query = 'commit'`, int32(gatePID)).Scan(&storePID); err != nil {
			t.Fatalf("read the backend blocked in COMMIT: %v", err)
		}

		type countAnswer struct {
			live int
			err  error
		}
		count := make(chan countAnswer, 1)
		go func() {
			got, err := broker.LiveDeveloperBoxTokens(ctx, project)
			count <- countAnswer{got.Live, err}
		}()
		testwait.Until(t, "the count to wait on the committing store", func() (bool, bool) {
			select {
			case answer := <-count:
				t.Fatalf("count returned %d (error: %v) before the held store committed; want it to wait", answer.live, answer.err)
			default:
			}
			var waiting bool
			if err := f.pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
				where $1 = any(pg_blocking_pids(pid)) and `+lockwaittest.WaitingOn("advisory")+`)`, storePID).Scan(&waiting); err != nil {
				t.Fatalf("inspect the count's lock wait: %v", err)
			}
			return waiting, waiting
		})
		if _, err := gate.Exec(ctx, `select pg_advisory_unlock(6182, 1)`); err != nil {
			t.Fatalf("release the commit gate: %v", err)
		}
		issued := testwait.Receive(t, "the trade to commit after the gate opens", trade)
		if issued.err != nil {
			t.Fatalf("post the late trade: %v", issued.err)
		}
		accessTokenOf(t, issued.status, issued.body)
		if got := testwait.Receive(t, "the count after the trade commits", count); got.err != nil || got.live != 1 {
			t.Fatalf("count after the late commit = %d, %v; want 1 with no error", got.live, got.err)
		}
	}) {
		return
	}

	t.Run("store after the count", func(t *testing.T) {
		ctx := testwait.Context(t)
		before := f.tokenRows(t)
		baseline, err := broker.LiveDeveloperBoxTokens(ctx, project)
		if err != nil {
			t.Fatalf("count before the trade: %v", err)
		}
		holder, err := f.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(t.Context())
		if _, err := holder.Exec(ctx, `lock table oauth_access_tokens in share mode`); err != nil {
			t.Fatalf("hold oauth_access_tokens: %v", err)
		}
		trade := startTrade(t, "ada-devbox-aged-answer")
		waitForBlocked(t, f.pool, holder.Conn().PgConn().PID(), "insert into oauth_access_tokens%")
		closed.Store(true)

		got, err := broker.LiveDeveloperBoxTokens(ctx, project)
		if err != nil || got.Live != baseline.Live {
			t.Fatalf("count while the trade cannot insert = %d, %v; want %d with no error", got.Live, err, baseline.Live)
		}
		if err := holder.Rollback(ctx); err != nil {
			t.Fatalf("release oauth_access_tokens: %v", err)
		}
		answer := testwait.Receive(t, "the aged trade to read Dispatch again and be refused", trade)
		if answer.err != nil {
			t.Fatalf("post the aged trade: %v", answer.err)
		}
		refusedSaying(t, answer.status, answer.body, http.StatusBadRequest, "invalid_target", "The token names the project "+project+",")
		if after := f.tokenRows(t); after != before {
			t.Fatalf("token rows after the refused trade = %d, want %d", after, before)
		}
		if after, err := broker.LiveDeveloperBoxTokens(ctx, project); err != nil || after.Live != got.Live {
			t.Fatalf("count after the refused trade = %d, %v; want %d with no error", after.Live, err, got.Live)
		}
	})
}
