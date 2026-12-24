package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

type handleDispatch struct {
	*outboxDispatch
	work  engineevent.EngineRuntimeHandle
	reads []string
}

func (d *handleDispatch) RuntimeHandle(_ context.Context, handle string) (engineevent.EngineRuntimeHandle, error) {
	d.reads = append(d.reads, handle)
	return d.work, nil
}

func TestASessionRequestsStartReadsItsHandleStoresItsRequestBeforeLaunchAndQueuesItsWorkAsTheFirstTurn(t *testing.T) {
	t.Parallel()
	const requestID, handle = "0b9c6a1e-7c8f-4b2a-9d3e-1f2a3b4c5d6e", "rh_0b9c6a1e-7c8f-4b2a-9d3e-1f2a3b4c5d6e"
	for _, tc := range []struct {
		name    string
		handle  engineevent.EngineRuntimeHandle
		started bool
	}{
		{"the handle names the request's work", engineevent.EngineRuntimeHandle{RuntimeHandle: handle, IssueKey: "LEGION-208",
			RequestID: requestID, RunEpoch: 1, ModeEpoch: 2, TaskID: "t1", Role: "implementer", Brief: "Change the widget.",
			Checkout: engineevent.EngineCheckout{Repo: "acme/widgets", Ref: "legion-208-t1"}}, true},
		{"control: the handle names another request", engineevent.EngineRuntimeHandle{RuntimeHandle: handle, IssueKey: "LEGION-208",
			RequestID: "11111111-7c8f-4b2a-9d3e-1f2a3b4c5d6e", RunEpoch: 1, ModeEpoch: 2, TaskID: "t1", Role: "implementer",
			Brief: "Change the widget."}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
				Tree: "LEGION-208", Title: "Widgets", Phase: phase.Planning, Generation: 1, Status: "in_progress",
				Engine: dispatch.EngineState{RunEpoch: 1, Mode: dispatch.ModeA2, ModeEpoch: 2}}
			putOutboxIssue(t, pool, records, issue)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			st := outboxTreeStore(t, pool, issue.Tree)
			sup.store = st
			sup.deps.Store = keptClaimStore{Store: st}
			client := &handleDispatch{outboxDispatch: &outboxDispatch{issue: dispatch.Issue{Key: issue.Key, Status: "in_progress"}}, work: tc.handle}
			runner := &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, dispatch: client,
				notices: &outboxPublisher{}, trees: st, tokens: outboxTokens{}, project: "legion",
				stateDir: t.TempDir(), acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
					return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
				}}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			token, err := workflow.RequestClaim("legion", issue.Key, requestID)
			if err != nil {
				t.Fatal(err)
			}
			row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Claim: token,
				Generation: 1, Request: &record.SessionStart{ID: requestID, RuntimeHandle: handle, RunEpoch: 1, ModeEpoch: 2}}, time.Now())
			row.ID = 91
			if err := runner.execute(ctx, row); err != nil {
				t.Fatalf("the start of the session request = %v, want it run", err)
			}
			if len(client.reads) != 1 || client.reads[0] != handle {
				t.Fatalf("read runtime handles %v, want %s once", client.reads, handle)
			}
			machine, found := sup.Machine(token)
			if found != tc.started {
				t.Fatalf("the request's claim %s exists %t, want %t", token, found, tc.started)
			}
			if !tc.started {
				return
			}
			testwait.Returns(t, "the request claim's decisions in flight to end", machine.Wait)
			got := machine.Claim()
			if got.Request != (supervise.SessionRequest{ID: requestID, RunEpoch: 1, ModeEpoch: 2}) || got.State == supervise.StateQueued {
				t.Fatalf("the claim is %s with request %+v, want it launched carrying the request", got.State, got.Request)
			}
			var storedRequest string
			var launches int
			var task string
			if err := pool.QueryRow(ctx, `select coalesce(c.request_id::text, ''),
					(select count(*) from claim_launches l where l.claim = c.token),
					coalesce((select d.task from pending_task_deliveries d where d.claim_token = c.token), '')
				from claims c where c.token = $1`, string(token)).Scan(&storedRequest, &launches, &task); err != nil {
				t.Fatal(err)
			}
			if storedRequest != requestID || launches != 1 {
				t.Fatalf("the stored claim names request %q with %d launches, want %s with one", storedRequest, launches, requestID)
			}
			if !strings.Contains(task, "session request "+requestID) || !strings.Contains(task, "Change the widget.") {
				t.Fatalf("the first turn queued is %q, want the handle's work", task)
			}
		})
	}
}
