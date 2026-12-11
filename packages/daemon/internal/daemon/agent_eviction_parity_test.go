package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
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
