package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

type agentEvictionResult struct {
	status  int
	body    string
	log     string
	state   supervise.ClaimState
	session string
	failure string
}

func agentEvictionOutcome(t *testing.T, keep bool, route string) agentEvictionResult {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	records := record.NewStore()
	const issue = "LEGION-209"
	putOutboxIssue(t, pool, records, runningRoot(issue, phase.Testing))
	life, err := st.OpenTreeLifecycle(ctx, "legion", issue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(sup, st, keep)
	token := mustClaimToken(t, issue, claim.RoleTester)
	putOverClaim(t, st, pool, supervise.Claim{Token: token, Project: "legion", Tree: issue, Issue: issue, Role: claim.RoleTester,
		TreeEpoch: life.Epoch, Generation: 1, Session: "ses-fixed", SessionFile: "/sessions/fixed.jsonl",
		Failure: "fixed failure", FailureCause: supervise.CauseDied})
	loadOverMachine(t, sup, token)
	requireOverMachines(t, sup, keep)
	gate := make(chan struct{})
	var gateOnce sync.Once
	rt.HoldResume(func() { <-gate })
	defer gateOnce.Do(func() { close(gate) })
	grants := credential.New(nil)
	grant, err := grants.MintOperatorController(0)
	if err != nil {
		t.Fatal(err)
	}
	var logs testlog.Buffer
	log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}}))
	server := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: sup, Project: "legion", DispatchProject: "LEGION",
		Grants: grants, Pool: pool, Record: records, Trees: st, Releaser: rt, Log: log})
	body, err := json.Marshal(api.ClaimRequest{GrantID: grant.ID, Issue: issue, Role: string(claim.RoleTester)})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, route, strings.NewReader(string(body)))
	response := httptest.NewRecorder()
	server.Handler.ServeHTTP(response, request)
	if response.Code == http.StatusNotFound || response.Code >= http.StatusInternalServerError {
		t.Fatalf("keep=%t: %s did not reach the claim: %d %s", keep, route, response.Code, response.Body.String())
	}
	stored, found, err := st.ClaimOfProject(ctx, "legion", token)
	if err != nil || !found {
		t.Fatalf("read claim after %s: found=%t err=%v", route, found, err)
	}
	result := agentEvictionResult{response.Code, response.Body.String(), logs.String(), stored.State, stored.Session, stored.Failure}
	gateOnce.Do(func() { close(gate) })
	if machine, ok := sup.Machine(token); ok {
		testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	}
	return result
}

// Each of the controller's agent actions on an over claim (queued, its issue done) answers the
// same, logs the same and leaves the same stored claim whether the daemon still holds the claim's
// machine or has evicted it. The controller's suspend and resume are not asked: this daemon
// answers them 410 ROUTE_REMOVED without reading the body or the claim (removedSuspensionRoute).
func TestControllerAgentActionsMatchBeforeAndAfterEviction(t *testing.T) {
	t.Parallel()
	for _, route := range []string{
		"/legion/v1/agents/stop", "/legion/v1/agents/retry", "/legion/v1/claims/compact", "/legion/v1/claims/fresh-session",
	} {
		t.Run(route, func(t *testing.T) {
			retained := agentEvictionOutcome(t, true, route)
			evicted := agentEvictionOutcome(t, false, route)
			if !reflect.DeepEqual(retained, evicted) {
				t.Fatalf("retained: %+v\nevicted: %+v", retained, evicted)
			}
		})
	}
}

func operatorListEvictionOutcome(t *testing.T, keep bool, query string) agentEvictionResult {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	records := record.NewStore()
	const issue = "LEGION-209"
	putOutboxIssue(t, pool, records, runningRoot(issue, phase.Testing))
	life, err := st.OpenTreeLifecycle(ctx, "legion", issue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(sup, st, keep)
	token := mustClaimToken(t, issue, claim.RoleTester)
	c := putOverClaim(t, st, pool, supervise.Claim{Token: token, Project: "legion", Tree: issue, Issue: issue, Role: claim.RoleTester,
		TreeEpoch: life.Epoch, Generation: 1, Session: "ses-fixed", SessionFile: "/sessions/fixed.jsonl",
		Failure: "fixed failure", FailureCause: supervise.CauseDied})
	if err := st.PutDelivery(ctx, token, supervise.Delivery{ID: "delivery-fixed", Task: "kept task", Phase: phase.Testing, QueuedAt: time.Unix(100, 0).UTC()}); err != nil {
		t.Fatal(err)
	}
	loadOverMachine(t, sup, token)
	requireOverMachines(t, sup, keep)
	var logs testlog.Buffer
	log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}}))
	server := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: sup, Project: "legion", DispatchProject: "LEGION",
		OperatorToken: "operator", Pool: pool, Record: records, Trees: st, Log: log})
	request := httptest.NewRequest(http.MethodGet, "/legion/v1/operator/claims"+query, nil)
	request.Header.Set("Authorization", "Bearer operator")
	response := httptest.NewRecorder()
	server.Handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("keep=%t: list %q = %d %s", keep, query, response.Code, response.Body.String())
	}
	var answer api.OperatorClaims
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if len(answer.Claims) != 1 || answer.Claims[0].Token != token || answer.Claims[0].Session != c.Session ||
		answer.Claims[0].State != string(api.ClaimQueued) || answer.Claims[0].Failure == nil || answer.Claims[0].Pending == nil {
		t.Fatalf("keep=%t: list %q = %+v, want the over claim, queued, with its session, failure and pending task", keep, query, answer)
	}
	return agentEvictionResult{status: response.Code, body: response.Body.String(), log: logs.String()}
}

// The operator's list of claims shows an over claim of a shown tree (its root's status is done and
// its phase is not, storetext.ShownRoots) the same, unfiltered, by page, by issue and by token,
// whether the daemon still holds the claim's machine or has evicted it.
func TestOperatorClaimListsMatchBeforeAndAfterEviction(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, query string }{
		{"unfiltered", ""},
		{"page", "?limit=1"},
		{"issue", "?issue=LEGION-209"},
		{"token", "?token=legion-legion-legion-209-tester"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			retained := operatorListEvictionOutcome(t, true, tc.query)
			evicted := operatorListEvictionOutcome(t, false, tc.query)
			if !reflect.DeepEqual(retained, evicted) {
				t.Fatalf("retained: %+v\nevicted: %+v", retained, evicted)
			}
		})
	}
}

// overWorkerGrantOutcome mints a worker grant for the tester's claim while it is ready, then stores
// the claim over (its session ended, the capability and the locator gone, its issue done), loads
// its machine kept or evicted, and asks the controller's stop with the worker's grant.
func overWorkerGrantOutcome(t *testing.T, keep bool) (int, string) {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	putOutboxIssue(t, pool, record.NewStore(), runningRoot("LEGION-209", phase.Testing))
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(sup, st, keep)
	token := mustClaimToken(t, "LEGION-209", claim.RoleTester)
	hash := sha256.Sum256([]byte("old-capability"))
	c := supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-209", Issue: "LEGION-209", Role: claim.RoleTester,
		State: supervise.StateReady, Session: "ses-fixed", CapabilityHash: hash[:],
		Locator: &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "4242:1", Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}}
	grants := credential.New(nil)
	grant, err := grants.Mint(c)
	if err != nil {
		t.Fatal(err)
	}
	c.CapabilityHash, c.Locator = nil, nil
	putOverClaim(t, st, pool, c)
	loadOverMachine(t, sup, token)
	requireOverMachines(t, sup, keep)
	server := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: sup, Project: "legion", DispatchProject: "LEGION",
		Grants: grants, Pool: pool, Record: record.NewStore(), Trees: st, Log: quietLogger()})
	body, err := json.Marshal(api.ClaimRequest{GrantID: grant.ID, Issue: "LEGION-209", Role: string(claim.RoleTester)})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/legion/v1/agents/stop", strings.NewReader(string(body)))
	response := httptest.NewRecorder()
	server.Handler.ServeHTTP(response, request)
	return response.Code, response.Body.String()
}

// A worker grant minted before its claim's session ended is revoked once the claim is over, the
// same whether the daemon still holds the claim's machine or has evicted it.
func TestAnOverClaimsWorkerGrantIsRevokedWhetherItsMachineIsEvicted(t *testing.T) {
	t.Parallel()
	retainedStatus, retainedBody := overWorkerGrantOutcome(t, true)
	evictedStatus, evictedBody := overWorkerGrantOutcome(t, false)
	if retainedStatus != evictedStatus || retainedBody != evictedBody {
		t.Fatalf("retained: %d %s; evicted: %d %s", retainedStatus, retainedBody, evictedStatus, evictedBody)
	}
	if evictedStatus != http.StatusForbidden || !strings.Contains(evictedBody, "GRANT_REVOKED") {
		t.Fatalf("over claim's worker grant = %d %s, want GRANT_REVOKED", evictedStatus, evictedBody)
	}
}

// overRegistrationOutcome stores the tester's claim over (queued, session ses-fixed kept, its last
// launch at generation 1 on a boot token, its issue done), loads its machine kept or evicted, and
// registers on that boot token as session. An evicted run makes one token-scoped read of the claim
// and builds no machine.
func overRegistrationOutcome(t *testing.T, keep bool, session string) (int, string) {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	trace := &claimsTrace{}
	st, err := store.OpenTraced(ctx, pool.Config().ConnString(), trace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	putOutboxIssue(t, pool, record.NewStore(), runningRoot("LEGION-209", phase.Testing))
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(sup, st, keep)
	token := mustClaimToken(t, "LEGION-209", claim.RoleTester)
	const bootToken = "old-boot-token"
	c := putOverClaim(t, st, pool, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-209", Issue: "LEGION-209", Role: claim.RoleTester,
		Session: "ses-fixed", Generation: 1, BootTokenHash: supervise.HashBootToken(bootToken)})
	loadOverMachine(t, sup, token)
	requireOverMachines(t, sup, keep)
	server := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: sup, Project: "legion", DispatchProject: "LEGION",
		BootTokens: api.NewBootTokens(st), Pool: pool, Record: record.NewStore(), Trees: st, Log: quietLogger()})
	body, err := json.Marshal(claim.RegisterRequest{BootToken: bootToken, SessionID: session,
		OmpSessionFile: "/sessions/stale.jsonl", AgentID: "agent", PluginContract: api.DaemonAPIVersion()})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/legion/v1/claims/register", strings.NewReader(string(body)))
	response := httptest.NewRecorder()
	mark := trace.mark()
	server.Handler.ServeHTTP(response, request)
	sent := trace.since(mark)
	if !keep {
		if got := sup.count(); got != 0 {
			t.Fatalf("registration retained %d machines, want none", got)
		}
		reads := claimsReads(t, sent)
		if n := countReads(reads, "internal/store Store.ClaimOfProjectTx 1"); n != 1 {
			t.Errorf("evicted registration made %d token-scoped claim reads, want one: %v", n, reads)
		}
	}
	stored, found, err := st.ClaimOfProject(ctx, "legion", token)
	if err != nil || !found || !supervise.ClaimOver(&stored) || stored.Session != c.Session {
		t.Fatalf("after stale registration: found=%t claim=%+v err=%v; want it queued and over with its session", found, stored, err)
	}
	return response.Code, response.Body.String()
}

// A registration on the boot token of an over claim's last launch is refused the same whether the
// daemon still holds the claim's machine or has evicted it: as another session than the claim
// records, by the same-agent rule, and as that session, by the transition table's refusal of a
// queued claim's registration (supervise.RetiredRegistrationRefusal once evicted).
func TestAnOverClaimsRegistrationMatchesBeforeAndAfterEviction(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, session, message string
	}{
		{"different session", "ses-stale", claim.SameAgentRefusal.Message},
		{"same session", "ses-fixed", "register refused: the claim is queued (no launch has minted a boot token)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			retainedStatus, retainedBody := overRegistrationOutcome(t, true, tc.session)
			evictedStatus, evictedBody := overRegistrationOutcome(t, false, tc.session)
			if retainedStatus != evictedStatus || retainedBody != evictedBody {
				t.Fatalf("retained: %d %s; evicted: %d %s", retainedStatus, retainedBody, evictedStatus, evictedBody)
			}
			if evictedStatus != http.StatusConflict || !strings.Contains(evictedBody, tc.message) {
				t.Fatalf("over claim's registration = %d %s, want 409 naming %q", evictedStatus, evictedBody, tc.message)
			}
		})
	}
}

// overTurnOutcome stores the tester's claim over (queued, session ses-fixed kept, its last launch
// at generation 1 on a boot token, its issue done), loads its machine kept or evicted, and reports
// a clean turn on that boot token for generation. An evicted run makes one token-scoped read of
// the claim and builds no machine.
func overTurnOutcome(t *testing.T, keep bool, generation uint64) (int, string) {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	trace := &claimsTrace{}
	st, err := store.OpenTraced(ctx, pool.Config().ConnString(), trace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	putOutboxIssue(t, pool, record.NewStore(), runningRoot("LEGION-209", phase.Testing))
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(sup, st, keep)
	token := mustClaimToken(t, "LEGION-209", claim.RoleTester)
	const bootToken = "old-turn-boot-token"
	c := putOverClaim(t, st, pool, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-209", Issue: "LEGION-209", Role: claim.RoleTester,
		Session: "ses-fixed", Generation: 1, BootTokenHash: supervise.HashBootToken(bootToken)})
	loadOverMachine(t, sup, token)
	requireOverMachines(t, sup, keep)
	server := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: sup, Project: "legion", DispatchProject: "LEGION",
		BootTokens: api.NewBootTokens(st), Pool: pool, Record: record.NewStore(), Trees: st, Log: quietLogger()})
	body, err := json.Marshal(claim.TurnOutcomeRequest{BootCaller: claim.BootCaller{BootToken: bootToken},
		Generation: generation, Sequence: 1, Outcome: claim.TurnClean})
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	mark := trace.mark()
	server.Handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/legion/v1/claims/turn-outcome", strings.NewReader(string(body))))
	sent := trace.since(mark)
	if !keep {
		if got := sup.count(); got != 0 {
			t.Fatalf("turn outcome retained %d machines, want none", got)
		}
		reads := claimsReads(t, sent)
		if n := countReads(reads, "internal/store Store.ClaimOfProjectTx 1"); n != 1 {
			t.Errorf("evicted turn outcome made %d token-scoped claim reads, want one: %v", n, reads)
		}
	}
	stored, found, err := st.ClaimOfProject(ctx, "legion", token)
	if err != nil || !found || !supervise.ClaimOver(&stored) || stored.Session != c.Session || stored.Generation != c.Generation {
		t.Fatalf("after the over claim's turn outcome: found=%t claim=%+v err=%v; want it queued and over with its session and generation", found, stored, err)
	}
	return response.Code, response.Body.String()
}

// A turn outcome reported on the boot token of an over claim's last launch is refused the same
// whether the daemon still holds the claim's machine or has evicted it: for that launch's
// generation 409 CLAIM_RETIRED, its session having ended, and for another generation as stale
// (claimByBootToken).
func TestAnOverClaimsTurnOutcomeMatchesBeforeAndAfterEviction(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		generation uint64
		message    string
	}{
		{"current generation", 1, "the claim's session has ended; the report was not recorded"},
		{"stale generation", 2, claim.StaleGeneration.Message},
	} {
		t.Run(tc.name, func(t *testing.T) {
			retainedStatus, retainedBody := overTurnOutcome(t, true, tc.generation)
			evictedStatus, evictedBody := overTurnOutcome(t, false, tc.generation)
			if retainedStatus != evictedStatus || retainedBody != evictedBody {
				t.Fatalf("retained: %d %s; evicted: %d %s", retainedStatus, retainedBody, evictedStatus, evictedBody)
			}
			if evictedStatus != http.StatusConflict || !strings.Contains(evictedBody, tc.message) {
				t.Fatalf("over claim's turn outcome = %d %s, want 409 naming %q", evictedStatus, evictedBody, tc.message)
			}
		})
	}
}
