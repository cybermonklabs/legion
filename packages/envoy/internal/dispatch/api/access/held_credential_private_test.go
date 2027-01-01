//go:build testhooks

package access_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	os.Exit(storetest.Main(m))
}

func TestBrokerHoldCacheAndLockedWrite(t *testing.T) {
	hold := testserver.NewGoogleHold(t)
	const person = "ada@" + testserver.HoldTestDomain
	const token = "adas-broker-token-with-a-cached-hold"
	hold.SignIn(person, "g-ada")
	fake := clocktest.New(time.Now())
	broker := ciphertokentest.NewStubBroker(t)
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.LiveNamedTokenAt(caller.Jkt, fake.Now())
	answer.Person = person
	broker.Says(token, answer)
	build := func(cache *identity.Cache) *access.Server {
		return &access.Server{Server: &core.Server{Deps: core.Deps{
			Store: hold.Database, IdentityCache: cache, Clock: fake,
			IdentityDeps: core.IdentityDeps{Standing: hold.Membership, People: hold.People,
				BrokerTokens: apitest.StubBrokerTokens(t, broker, func(options *ciphertoken.Options) { options.Now = fake.Now })(hold.Database)},
		}}}
	}
	hold.Membership.Cache = identity.NewCache(fake)
	writer, reader := build(hold.Membership.Cache), build(identity.NewCache(fake))
	check := func(server *access.Server) error {
		request := caller.Presenting(t, http.MethodGet, "/ws/live", token, nil).WithContext(t.Context())
		return server.BrokerTokenStillLive(request)
	}
	requireHeld := func(what string, err error) {
		t.Helper()
		var refused *apicode.Refused
		if !errors.As(err, &refused) || refused.Code != apicode.MembershipHeld {
			t.Fatalf("%s: %v, want MEMBERSHIP_HELD", what, err)
		}
	}
	for _, process := range []*access.Server{writer, reader} {
		if err := check(process); err != nil {
			t.Fatalf("warm both broker hold entries: %v", err)
		}
	}
	relay := caller.Presenting(t, http.MethodPost, "/api/v1/credential-requests/rec1/approve", token, nil).WithContext(t.Context())
	actor, human, err := reader.OptionalActor(relay)
	if err != nil {
		t.Fatalf("resolve %s %s before the caller gate: %v", relay.Method, relay.URL.Path, err)
	}
	relay = core.AdmitCaller(relay, core.ResolvedCaller{Actor: actor, Human: human})
	hold.Google.RefuseRefreshOf(person)
	hold.ConfirmedAgo(person, 2*identity.MembershipMaxAge)
	if _, err := hold.Membership.Confirm(t.Context(), person); !errors.Is(err, identity.ErrEndedHeld) || !hold.RecordsAHold(person) {
		t.Fatalf("refresh did not commit the hold: %v", err)
	}
	requireHeld("writing process's first broker socket check after the hold", check(writer))
	if err := check(reader); err != nil {
		t.Fatalf("second process with an unexpired broker hold entry: %v, want still live", err)
	}
	closeWrite, err := reader.BeginPersonCredentialWriteForTest(relay, model.BrowserActor(person), nil, "", true)
	if err == nil {
		closeWrite()
	}
	requireHeld("second process's transaction-locked relay with a warm broker entry", err)
	fake.Advance(identity.IdentityCacheTTL - time.Nanosecond)
	if err := check(reader); err != nil {
		t.Fatalf("second process's broker socket check just before the cache deadline: %v, want still live", err)
	}
	fake.Advance(time.Nanosecond)
	requireHeld("second process's broker socket check at the cache deadline", check(reader))
}

func TestBrokerCredentialMintGuardTimesOutBeforeStoring(t *testing.T) {
	t.Parallel()
	testserver.RequireHoldDatabase(t)
	rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{Standing: testserver.HoldStandingAnswers{}})
	s := &access.Server{Server: rig.Served.Server}
	ctx := testwait.Context(t)
	pool := rig.Database.Pool
	if _, err := pool.Exec(ctx, `insert into people (email) values ($1) on conflict do nothing`, apitest.BrokerTestPerson); err != nil {
		t.Fatal(err)
	}
	lock, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(ctx)
	if _, err := lock.Exec(ctx, `select 1 from people where email = $1 for update`, apitest.BrokerTestPerson); err != nil {
		t.Fatal(err)
	}
	request := rig.Caller.Presenting(t, http.MethodPost, "/api/v1/me/agent-tokens", rig.Person, nil).WithContext(ctx)
	caller, human, err := s.OptionalActor(request)
	if err != nil {
		t.Fatalf("resolve the test broker token as %s while its people row is locked: %v", apitest.BrokerTestPerson, err)
	}
	request = core.AdmitCaller(request, core.ResolvedCaller{Actor: caller, Human: human})
	authResult := httptest.NewRecorder()
	actor, ok := s.ActingPerson(authResult, request)
	if !ok || actor.ID != apitest.BrokerTestPerson {
		t.Fatalf("authenticate the test broker token as %s: actor=%+v; answer %d %s", apitest.BrokerTestPerson, actor, authResult.Code, authResult.Body)
	}
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		scopes := []string{model.ScopePerson}
		s.CreateAgentTokenFromForTest(w, request, actor, "deadline control", &scopes)
		answers <- w
	}()
	blocker := int32(store.BackendPID(lock))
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
		if err := pool.QueryRow(ctx, `select count(*) from agent_tokens where owner = $1`, apitest.BrokerTestPerson).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	select {
	case got := <-answers:
		if got.Code != http.StatusInternalServerError || apitest.GateRefusalOf(got).Code != "INTERNAL" {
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
