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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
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
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	records := record.NewStore()
	const issue = "LEGION-209"
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutIssue(ctx, tx, runningRoot(issue, phase.Testing))
	}); err != nil {
		t.Fatal(err)
	}
	life, err := st.OpenTreeLifecycle(ctx, "legion", issue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.store, sup.deps.Store = st, st
	sup.keepRetiredMachines = keep
	token := mustClaimToken(t, issue, claim.RoleTester)
	c := supervise.Claim{Token: token, Project: "legion", Tree: issue, Issue: issue, Role: claim.RoleTester,
		TreeEpoch: life.Epoch, Generation: 1, State: supervise.StateRetired, Session: "ses-fixed", SessionFile: "/sessions/fixed.jsonl",
		Failure: "fixed failure", FailureCause: supervise.CauseDied}
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	_, release, found, err := sup.MachineOf(ctx, token)
	if err != nil || !found || release == nil {
		t.Fatalf("load retired claim: found=%t err=%v", found, err)
	}
	release()
	want := 0
	if keep {
		want = 1
	}
	if got := sup.count(); got != want {
		t.Fatalf("keep=%t: %d machines, want %d", keep, got, want)
	}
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
		machine.Wait()
	}
	return result
}

func TestControllerAgentActionsMatchBeforeAndAfterEviction(t *testing.T) {
	t.Parallel()
	for _, route := range []string{
		"/legion/v1/agents/stop", "/legion/v1/agents/suspend", "/legion/v1/agents/resume", "/legion/v1/agents/retry",
		"/legion/v1/claims/compact", "/legion/v1/claims/fresh-session",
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
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	records := record.NewStore()
	const issue = "LEGION-209"
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutIssue(ctx, tx, runningRoot(issue, phase.Testing))
	}); err != nil {
		t.Fatal(err)
	}
	life, err := st.OpenTreeLifecycle(ctx, "legion", issue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.store, sup.deps.Store = st, st
	sup.keepRetiredMachines = keep
	token := mustClaimToken(t, issue, claim.RoleTester)
	c := supervise.Claim{Token: token, Project: "legion", Tree: issue, Issue: issue, Role: claim.RoleTester,
		TreeEpoch: life.Epoch, Generation: 1, State: supervise.StateRetired, Session: "ses-fixed", SessionFile: "/sessions/fixed.jsonl",
		Failure: "fixed failure", FailureCause: supervise.CauseDied}
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := st.PutDelivery(ctx, token, supervise.Delivery{ID: "delivery-fixed", Task: "kept task", Phase: phase.Testing, QueuedAt: time.Unix(100, 0).UTC()}); err != nil {
		t.Fatal(err)
	}
	_, release, found, err := sup.MachineOf(ctx, token)
	if err != nil || !found || release == nil {
		t.Fatalf("load retired claim: found=%t err=%v", found, err)
	}
	release()
	want := 0
	if keep {
		want = 1
	}
	if got := sup.count(); got != want {
		t.Fatalf("keep=%t: %d machines, want %d", keep, got, want)
	}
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
		answer.Claims[0].State != string(supervise.StateRetired) || answer.Claims[0].Failure == nil || answer.Claims[0].Pending == nil {
		t.Fatalf("keep=%t: list %q = %+v, want the retired claim with its session, failure and pending task", keep, query, answer)
	}
	return agentEvictionResult{status: response.Code, body: response.Body.String(), log: logs.String()}
}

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

func retiredWorkerGrantOutcome(t *testing.T, keep bool) (int, string) {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.store, sup.deps.Store = st, st
	sup.keepRetiredMachines = keep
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
	c.State, c.CapabilityHash, c.Locator = supervise.StateRetired, nil, nil
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	_, release, found, err := sup.MachineOf(ctx, token)
	if err != nil || !found || release == nil {
		t.Fatalf("load retired claim: found=%t err=%v", found, err)
	}
	release()
	want := 0
	if keep {
		want = 1
	}
	if got := sup.count(); got != want {
		t.Fatalf("keep=%t: %d machines, want %d", keep, got, want)
	}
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

func TestRetiredWorkerGrantIsRevokedWhetherMachineIsEvicted(t *testing.T) {
	t.Parallel()
	retainedStatus, retainedBody := retiredWorkerGrantOutcome(t, true)
	evictedStatus, evictedBody := retiredWorkerGrantOutcome(t, false)
	if retainedStatus != evictedStatus || retainedBody != evictedBody {
		t.Fatalf("retained: %d %s; evicted: %d %s", retainedStatus, retainedBody, evictedStatus, evictedBody)
	}
	if evictedStatus != http.StatusForbidden || !strings.Contains(evictedBody, "GRANT_REVOKED") {
		t.Fatalf("retired worker grant = %d %s, want GRANT_REVOKED", evictedStatus, evictedBody)
	}
}

func retiredRegistrationOutcome(t *testing.T, keep bool, session string) (int, string) {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	trace := &claimsTrace{}
	st, err := store.OpenTraced(ctx, pool.Config().ConnString(), trace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.store, sup.deps.Store = st, st
	sup.keepRetiredMachines = keep
	token := mustClaimToken(t, "LEGION-209", claim.RoleTester)
	const bootToken = "old-boot-token"
	c := supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-209", Issue: "LEGION-209", Role: claim.RoleTester,
		State: supervise.StateRetired, Session: "ses-fixed", Generation: 1, BootTokenHash: supervise.HashBootToken(bootToken)}
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	_, release, found, err := sup.MachineOf(ctx, token)
	if err != nil || !found || release == nil {
		t.Fatalf("load retired claim: found=%t err=%v", found, err)
	}
	release()
	want := 0
	if keep {
		want = 1
	}
	if got := sup.count(); got != want {
		t.Fatalf("keep=%t: %d machines, want %d", keep, got, want)
	}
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
	if err != nil || !found || stored.State != supervise.StateRetired || stored.Session != c.Session {
		t.Fatalf("after stale registration: found=%t claim=%+v err=%v", found, stored, err)
	}
	return response.Code, response.Body.String()
}

func TestRetiredRegistrationMatchesBeforeAndAfterEviction(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, session, message string
	}{
		{"different session", "ses-stale", claim.SameAgentRefusal.Message},
		{"same session", "ses-fixed", "register refused: the claim is retired (the claim is retired)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			retainedStatus, retainedBody := retiredRegistrationOutcome(t, true, tc.session)
			evictedStatus, evictedBody := retiredRegistrationOutcome(t, false, tc.session)
			if retainedStatus != evictedStatus || retainedBody != evictedBody {
				t.Fatalf("retained: %d %s; evicted: %d %s", retainedStatus, retainedBody, evictedStatus, evictedBody)
			}
			if evictedStatus != http.StatusConflict || !strings.Contains(evictedBody, tc.message) {
				t.Fatalf("retired registration = %d %s, want 409 naming %q", evictedStatus, evictedBody, tc.message)
			}
		})
	}
}

func retiredTurnOutcome(t *testing.T, keep bool, generation uint64) (int, string) {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	trace := &claimsTrace{}
	st, err := store.OpenTraced(ctx, pool.Config().ConnString(), trace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.store, sup.deps.Store = st, st
	sup.keepRetiredMachines = keep
	token := mustClaimToken(t, "LEGION-209", claim.RoleTester)
	const bootToken = "old-turn-boot-token"
	c := supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-209", Issue: "LEGION-209", Role: claim.RoleTester,
		State: supervise.StateRetired, Session: "ses-fixed", Generation: 1, BootTokenHash: supervise.HashBootToken(bootToken)}
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	_, release, found, err := sup.MachineOf(ctx, token)
	if err != nil || !found || release == nil {
		t.Fatalf("load retired claim: found=%t err=%v", found, err)
	}
	release()
	want := 0
	if keep {
		want = 1
	}
	if got := sup.count(); got != want {
		t.Fatalf("keep=%t: %d machines, want %d", keep, got, want)
	}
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
	if err != nil || !found || stored.State != supervise.StateRetired || stored.Session != c.Session || stored.Generation != c.Generation {
		t.Fatalf("after retired turn outcome: found=%t claim=%+v err=%v", found, stored, err)
	}
	return response.Code, response.Body.String()
}

func TestRetiredTurnOutcomeMatchesBeforeAndAfterEviction(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		generation uint64
		message    string
	}{
		{"current generation", 1, "turn outcome refused: the claim is retired (the claim is retired)"},
		{"stale generation", 2, claim.StaleGeneration.Message},
	} {
		t.Run(tc.name, func(t *testing.T) {
			retainedStatus, retainedBody := retiredTurnOutcome(t, true, tc.generation)
			evictedStatus, evictedBody := retiredTurnOutcome(t, false, tc.generation)
			if retainedStatus != evictedStatus || retainedBody != evictedBody {
				t.Fatalf("retained: %d %s; evicted: %d %s", retainedStatus, retainedBody, evictedStatus, evictedBody)
			}
			if evictedStatus != http.StatusConflict || !strings.Contains(evictedBody, tc.message) {
				t.Fatalf("retired turn outcome = %d %s, want 409 naming %q", evictedStatus, evictedBody, tc.message)
			}
		})
	}
}
