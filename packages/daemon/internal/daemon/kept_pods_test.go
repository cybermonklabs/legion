package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type keptPodOf string

func (k keptPodOf) KeepsPod(issue string) bool { return issue == string(k) }

type keepingRelease struct {
	*releaseRuntime
	keptPodOf
}

func (r keepingRelease) SuspendIssue(ctx context.Context, issue, tree string, authorize func(context.Context) (bool, error),
	settle ...func(context.Context, runtime.ActRead) error) error {
	if r.KeepsPod(issue) {
		return fmt.Errorf("suspend issue %s: %w", issue, runtime.ErrPodKept)
	}
	return r.releaseRuntime.SuspendIssue(ctx, issue, tree, authorize, settle...)
}

func TestAVerifyingIssueWhoseChecksPassStaysOpenWhileItIsKept(t *testing.T) {
	t.Parallel()
	const project, issue = "LEGION", closeRequestIssue
	verifying := func(snapshot dispatch.WorkflowSnapshot) dispatch.WorkflowSnapshot {
		snapshot.Status = "verifying"
		return snapshot
	}
	for name, tc := range map[string]struct {
		kept  keptPodOf
		asked int
	}{
		"kept":              {kept: issue},
		"control: not kept": {kept: "LEGION-999", asked: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rt := keepingRelease{&releaseRuntime{Runtime: fake.NewRuntime()}, tc.kept}
			runner, _, closes := queuedCloseRequest(t, "", closeAnswer{answer: dispatch.CloseRecord{Outcome: closedOutcome, Revision: 5}})
			runner.supervisor = &supervisor{deps: supervise.Deps{Runtime: rt}}
			if err := runner.RunOnce(t.Context()); err != nil {
				t.Fatalf("run the close that an earlier daemon queued: %v", err)
			}
			if got := len(closes.sent); got != tc.asked {
				t.Errorf("the queued close asked Dispatch %d times, want %d", got, tc.asked)
			}
			if left := outboxRows(t, runner.pool); left != 1-tc.asked {
				t.Errorf("the outbox holds %d rows, want %d: the close of a kept issue waits", left, 1-tc.asked)
			}

			pool, records, asked := isolatedOutboxPool(t), record.NewStore(), 0
			putOutboxIssue(t, pool, records, record.Issue{Key: issue, Project: project, Tree: issue, Repo: "acme/widgets", DefaultBranch: "main",
				GitHubRepo: "acme/widgets", Title: issue, Phase: phase.Verifying, Generation: 1, Status: "verifying", DispatchStatus: "verifying"})
			client := dispatch.New("http://dispatch.invalid", api.DaemonAPIVersion(), nil)
			work := &workflowRuntime{pool: pool, bootStore: openOutboxStore(t, pool), records: records, dispatch: client, dispatchProject: project,
				log: quietLogger(), idleRuntime: rt,
				engine: workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories, Clock: time.Now}, quietLogger(), workflowtest.Core),
				requestClose: func(_ context.Context, key string, request dispatch.CloseRequest) (dispatch.CloseRecord, error) {
					asked++
					return dispatch.CloseRecord{Issue: key, RequestID: request.RequestID, Outcome: closedOutcome}, nil
				}}
			if err := work.applyTaskSnapshot(t.Context(), verifying(settledTaskSnapshot(project, issue)), client, nil); err != nil {
				t.Fatalf("read the issue with its tasks settled: %v", err)
			}
			if asked != tc.asked {
				t.Errorf("the settled issue asked Dispatch for its close %d times, want %d", asked, tc.asked)
			}
			if err := work.closeDelivered(t.Context(), verifying(deliveredSnapshot(issue, nil))); err != nil {
				t.Fatalf("read the issue delivered with its checks passed: %v", err)
			}
			if rows := statusRowsOf(t, pool, issue); rows != tc.asked {
				t.Errorf("the delivered issue queued %d closes, want %d", rows, tc.asked)
			}
		})
	}
}

func TestAKeptIssuesPodGetsNoUpdateRound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.driftsBy(driftOf(runtime.DriftFloor))
	kept := struct {
		*fake.Runtime
		keptPodOf
	}{rig.rt, podUpdateIssue}
	rig.s.runtime = kept
	rig.sweepsSettled(2)
	rig.wantNoRound("the operator keeps the pod")
	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())
	if said := route.refused(podUpdateIssue, http.StatusConflict, "POD_UPDATE_LIMITED"); !strings.Contains(said, "kept_pods") {
		t.Errorf("the refused request says %q, want it to name kept_pods", said)
	}
	rig.wantNoRequestedPodUpdate()

	rig.s.runtime = rig.rt
	rig.sweepsSettled(1)
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound {
		t.Fatalf("control: off the list the implementer records round %q, want %q", c.UpdateRound, podUpdateRound)
	}
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.s.runtime = kept
	rig.clock.advance(podUpdateGrace)
	rig.sweepsSettled(2)
	if c, replaced := rig.claimOf(claim.RoleImplementer), rig.replacements(); c.UpdateRound != "" || len(replaced) != 0 {
		t.Errorf("the round an earlier daemon had opened stands as %q with %d replacements, want it over and the pod kept", c.UpdateRound, len(replaced))
	}
}

func TestALeftPodOfAKeptIssueIsNotClosed(t *testing.T) {
	t.Parallel()
	rig := newLeftPodRig(t, true)
	rig.w.idleRuntime = keepingRelease{rig.rt, keptPodOf(rig.issue.Key)}
	if queued := rig.queuedBy(t, func() { idlePasses(rig) }); len(queued) != 0 {
		t.Fatalf("the pass queued %v for a kept pod, want nothing", queued)
	}
	rig.w.idleRuntime = rig.rt
	if queued := rig.queuedBy(t, func() { idlePasses(rig) }); !slices.Equal(queued, []string{"issue_suspend"}) {
		t.Fatalf("control: the pass queued %v once the pod was off the list, want one suspension", queued)
	}
}

func TestTheCloseOfAKeptIssueEndsWithoutItsPodsEnd(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	for name, tc := range map[string]struct {
		kept  keptPodOf
		ended int
	}{
		"kept":              {kept: issue},
		"control: not kept": {kept: "LEGION-999", ended: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			rt, ended := keepingRelease{&releaseRuntime{Runtime: fake.NewRuntime()}, tc.kept}, 0
			runner := &outbox{supervisor: &supervisor{deps: supervise.Deps{Runtime: rt}},
				trees: closeAuthorizingTrees{outboxTrees: outboxTreeStore(t, pool, issue), act: true}, project: "legion", dispatchProject: "LEGION",
				log: quietLogger(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
				podEnded: func(context.Context, []string) { ended++ }}
			if err := runner.suspendIssue(t.Context(), record.OutboxRow{ID: 7, Issue: issue},
				record.IssueSuspend{Tree: issue, Generation: 1, TreeGeneration: 1}); err != nil {
				t.Fatalf("close the issue: %v", err)
			}
			if deleted := rt.authorizedTeardowns(); deleted != tc.ended || ended != tc.ended {
				t.Fatalf("the close ended the pod %d times and told of %d ends, want %d", deleted, ended, tc.ended)
			}
		})
	}
}
