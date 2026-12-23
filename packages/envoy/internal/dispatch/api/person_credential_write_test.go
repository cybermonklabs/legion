package api

import (
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Routes reject broker tokens before they reach the mint. Call its shared
// handler directly to exercise the local transaction's deadline independently
// of route admission, without changing the routes' allowed credentials.
func TestBrokerCredentialMintGuardTimesOutBeforeStoring(t *testing.T) {
	t.Parallel()
	requireHoldDatabase(t)
	rig := newApproveOnlyRig(t, testServerOptions{standing: standingAnswers{}})
	s := &server{deps: rig.deps}
	ctx := testwait.Context(t)
	pool := rig.database.Pool
	if _, err := pool.Exec(ctx, `insert into people (email) values ($1) on conflict do nothing`, brokerTestPerson); err != nil {
		t.Fatal(err)
	}
	lock, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(ctx)
	if _, err := lock.Exec(ctx, `select 1 from people where email = $1 for update`, brokerTestPerson); err != nil {
		t.Fatal(err)
	}
	request := s.withResolvedCaller(rig.caller.presenting(t, http.MethodPost, "/api/v1/me/agent-tokens", rig.person, nil).WithContext(ctx))
	authResult := httptest.NewRecorder()
	actor, ok := s.actingPerson(authResult, request)
	if !ok || actor.ID != brokerTestPerson {
		t.Fatalf("authenticate the test broker token as %s: actor=%+v; answer %d %s", brokerTestPerson, actor, authResult.Code, authResult.Body)
	}
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		scopes := []string{model.ScopePerson}
		s.createAgentTokenFrom(w, request, actor, createAgentTokenInput{Name: "deadline control", Scopes: &scopes})
		answers <- w
	}()
	blocker := int32(lock.Conn().PgConn().PID())
	early := testwait.Until(t, "mint to wait behind the people row", func() (*httptest.ResponseRecorder, bool) {
		select {
		case w := <-answers:
			return w, true
		default:
		}
		var waiting bool
		if err := pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
			where datname = current_database() and $1 = any(pg_blocking_pids(pid)))`, blocker).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return nil, waiting
	})
	if early != nil {
		t.Fatalf("direct mint returned before waiting on the people row: %d %s", early.Code, early.Body)
	}
	count := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `select count(*) from agent_tokens where owner = $1`, brokerTestPerson).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	select {
	case got := <-answers:
		if got.Code != http.StatusInternalServerError || gateRefusalOf(got).Code != "INTERNAL" {
			t.Fatalf("direct mint after the deadline: %d %s, want 500 INTERNAL", got.Code, got.Body)
		}
	case <-time.After(6 * time.Second):
		if err := lock.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		got := testwait.Receive(t, "direct mint after unlocking", answers)
		t.Fatalf("broker-authenticated mint outlived its budget and returned %d after unlock, local tokens=%d", got.Code, count())
	}
	if count() != 0 {
		t.Fatal("the expired direct mint stored a token")
	}
}

func TestAPausedPersonalTokenMintRechecksExpiry(t *testing.T) {
	checkPausedPersonalTokenMintExpiry(t, false)
}

func TestAPausedPersonalTokenMintAnswersExpiryBeforeAHold(t *testing.T) {
	checkPausedPersonalTokenMintExpiry(t, true)
}

func checkPausedPersonalTokenMintExpiry(t *testing.T, holdPerson bool) {
	t.Helper()
	requireHoldDatabase(t)
	handler, database, _ := newTestServer(t, testServerOptions{standing: standingAnswers{}})
	const person = "alice"
	token := personalTokenOwnedBy(t, database, person, model.ScopePerson, model.ScopeApprove)
	if _, err := database.Pool.Exec(t.Context(), `insert into people (email) values ($1) on conflict do nothing`, person); err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	lock, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(ctx)
	if _, err := lock.Exec(ctx, `select email from people where email = $1 for update`, person); err != nil {
		t.Fatal(err)
	}
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answers <- agentRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "paused mint"}, token)
	}()
	blocker := int32(lock.Conn().PgConn().PID())
	early := testwait.Until(t, "personal mint to wait behind its person's lock", func() (*httptest.ResponseRecorder, bool) {
		select {
		case w := <-answers:
			return w, true
		default:
		}
		var waiting bool
		if err := database.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
			where datname = current_database() and $1 = any(pg_blocking_pids(pid)))`, blocker).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return nil, waiting
	})
	if early != nil {
		t.Fatalf("mint returned before waiting on the person row: %d %s", early.Code, early.Body)
	}
	if holdPerson {
		if _, err := lock.Exec(ctx, `update people
			set held_since = clock_timestamp(), signed_in_at = clock_timestamp() - interval '1 hour'
			where email = $1`, person); err != nil {
			t.Fatal(err)
		}
	}
	hash := sha256.Sum256([]byte(token))
	var expiry time.Time
	if err := lock.QueryRow(ctx, `update agent_tokens set expires_at = clock_timestamp() + interval '1 second'
		where token_hash = $1 returning expires_at`, hash[:]).Scan(&expiry); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "database clock to pass the credential's expiry", func() (time.Time, bool) {
		var now time.Time
		if err := lock.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
			t.Fatal(err)
		}
		return now, !now.Before(expiry)
	})
	if err := lock.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "mint after expiry", answers); got.Code != 401 || gateRefusalOf(got).Code != "TOKEN_EXPIRED" {
		t.Fatalf("mint admitted before expiry (hold set while waiting: %t): %d %s, want 401 TOKEN_EXPIRED", holdPerson, got.Code, got.Body)
	}
	var stored int
	if err := database.Pool.QueryRow(ctx, `select count(*) from agent_tokens where owner = $1 and name = 'paused mint'`, person).Scan(&stored); err != nil || stored != 0 {
		t.Fatalf("paused mint stored %d tokens (%v), want none", stored, err)
	}
}
