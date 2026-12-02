package oauth_test

import (
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestADeveloperBoxStoreChecksItsAnswersAgeOnlyOnceItHoldsTheLock checks the order that the
// count's 0 rests on: a developer-box store takes the shared lock of each project it lists first,
// and checks its answers' age only then. Here a count holds the project's exclusive lock when the
// store reaches its lock, so the store waits there. While it waits, the project closes and the
// store's answer ages past projectaccess.CacheTTL. Once the count ends, the store finds its answer
// too old, rolls back, reads Dispatch again and is refused invalid_target, and nothing is stored.
// A store that checked the age before it took the lock would pass that check on its young answer,
// wait at the lock, and commit its token after the count that answered 0.
func TestADeveloperBoxStoreChecksItsAnswersAgeOnlyOnceItHoldsTheLock(t *testing.T) {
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
	ctx := testwait.Context(t)
	before := f.tokenRows(t)

	// The count in progress: the exclusive lock store.Store.LiveDeveloperBoxTokens takes.
	count, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer count.Rollback(t.Context())
	if _, err := count.Exec(ctx, `select pg_advisory_xact_lock(`+oauthstore.DeveloperBoxLockKey("$1")+`)`, project); err != nil {
		t.Fatalf("take the count's lock: %v", err)
	}

	endpoint := f.url + "/token"
	form := withProjects(exchangeForm(machine, oauthwire.SubjectTokenTypeAccessToken, "ada-devbox-lock-order"), project)
	proof := dpopProof(t, key, endpoint)
	trade := make(chan tokenAnswer, 1)
	go func() { trade <- postToken(endpoint, form, proof) }()
	waitForBlocked(t, f.pool, count.Conn().PgConn().PID(), "select pg_advisory_xact_lock_shared%")

	// The project closes while the store waits, and the answer it holds ages past CacheTTL.
	closed.Store(true)
	if err := count.Rollback(ctx); err != nil {
		t.Fatalf("end the count: %v", err)
	}

	answer := testwait.Receive(t, "the waiting store to check its answer's age under the lock", trade)
	if answer.err != nil {
		t.Fatalf("post the trade: %v", answer.err)
	}
	refusedSaying(t, answer.status, answer.body, http.StatusBadRequest, "invalid_target", "The token names the project "+project+",")
	if after := f.tokenRows(t); after != before {
		t.Fatalf("token rows after the refused trade = %d, want %d", after, before)
	}
	if got, err := (&store.Store{Pool: f.pool}).LiveDeveloperBoxTokens(ctx, project); err != nil || got.Live != 0 {
		t.Fatalf("count after the refused trade = %d, %v; want 0 with no error", got.Live, err)
	}
}
