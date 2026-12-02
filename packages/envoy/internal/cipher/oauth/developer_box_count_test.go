package oauth_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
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
	var closed atomic.Bool
	now := time.Now()
	client := compatibilityAccess(t, func(w http.ResponseWriter, r *http.Request) {
		who := r.URL.Query().Get("person")
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/access/person":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"person": who, "member_kind": "full", "held": false, "as_of": now.UTC(),
			})
		case "/api/v1/access/projects/" + project:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"project": project, "visibility": "public", "owner": person, "person": who,
				"member_kind": "full", "visible": true, "slack_channels": []string{},
				"closed_to_developer_boxes": closed.Load(),
			})
		default:
			http.NotFound(w, r)
		}
	})
	client.UseClock(func() time.Time {
		if closed.Load() {
			return now.Add(projectaccess.CacheTTL + time.Second)
		}
		return now
	})
	f := newSignInFixtureWith(t, func(c *oauth.Config) { c.Exchange.Projects = client })
	key := newKey(t)
	machine := f.devBoxToken(t, key, person)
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
		returnedEarly := testwait.Until(t, "the count to wait on the committing store or return early", func() (bool, bool) {
			select {
			case answer := <-count:
				t.Errorf("count returned %d (error: %v) before the held store committed; want it to wait", answer.live, answer.err)
				return true, true
			default:
			}
			var waiting bool
			if err := f.pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
				where $1 = any(pg_blocking_pids(pid)) and `+lockwaittest.WaitingOn("advisory")+`)`, storePID).Scan(&waiting); err != nil {
				t.Fatalf("inspect the count's lock wait: %v", err)
			}
			return false, waiting
		})
		if _, err := gate.Exec(ctx, `select pg_advisory_unlock(6182, 1)`); err != nil {
			t.Fatalf("release the commit gate: %v", err)
		}
		issued := testwait.Receive(t, "the trade to commit after the gate opens", trade)
		if issued.err != nil {
			t.Fatalf("post the late trade: %v", issued.err)
		}
		accessTokenOf(t, issued.status, issued.body)
		if returnedEarly {
			t.Log("the held trade then committed and returned a token")
			return
		}
		if got := testwait.Receive(t, "the count after the trade commits", count); got.err != nil || got.live != 1 {
			t.Fatalf("count after the late commit = %d, %v; want 1 with no error", got.live, got.err)
		}
	}) {
		return
	}

	t.Run("store after the count", func(t *testing.T) {
		ctx := testwait.Context(t)
		before := f.tokenRows(t)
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
		if err != nil || got.Live != 1 {
			t.Fatalf("count while the second trade cannot insert = %d, %v; want only the first token", got.Live, err)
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
