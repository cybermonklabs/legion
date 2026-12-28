package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func holdsNotice(notices []record.Notice, kind record.NoticeKind, role claim.Role) bool {
	return slices.ContainsFunc(notices, func(notice record.Notice) bool { return notice.Kind == kind && notice.Role == role })
}

// storedPlanningRun seeds the child's planning run as an in-place upgrade keeps it: the child plans in progress, and its
// architect and planner run under their original attempts (R20, spec.md:171-173). It returns the architect's machine.
func (r *childArchitectRig) storedPlanningRun() *supervise.Machine {
	r.t.Helper()
	r.put(r.member(doorChild, doorRoot, phase.Planning, "in_progress", "V"))
	holdSlot(r.t, r.pool, doorChild)
	architect := r.running(doorChild, claim.RoleArchitect, "ses-child-architect")
	r.running(doorChild, claim.RolePlanner, "ses-child-planner")
	return architect
}

func (r *childArchitectRig) running(issue string, role claim.Role, session string) *supervise.Machine {
	r.t.Helper()
	token := mustClaimToken(r.t, issue, role)
	machine, _, err := createPinnedForTest(r.t, r.sup, r.ctx, supervise.Claim{Token: token, Project: "legion", Tree: doorRoot, Issue: issue,
		Role: role, Generation: 1, ServingGeneration: 1, State: supervise.StateQueued})
	if err != nil {
		r.t.Fatalf("seed the %s claim of %s: %v", role, issue, err)
	}
	r.sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	if err := machine.Handle(r.ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		r.t.Fatalf("launch the %s of %s: %v", role, issue, err)
	}
	return r.boot(issue, role, session)
}

// ownerTaskClient confirms each task launch, as Dispatch confirms the launch of an attempt it granted.
type ownerTaskClient struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
}

func (ownerTaskClient) ConfirmTaskLaunch(_ context.Context, issue, _ string, _ uint64, binding report.Binding) (report.Confirmation, error) {
	return report.Confirmation{Placement: &report.Placement{Workspace: "issue", PlaceKey: issue, Repository: binding.Repository,
		PullRequest: binding.PullRequest, Revision: binding.Revision}}, nil
}

// ownerTaskLaunch runs the task workflow's launch of the child's owner task on an attempt Dispatch granted
// (workflowRuntime.launchSelectedTask, task_launch.go:28), the task path's start of the child's architect (R69),
// and returns what the launch returned once the claims' decisions in flight end.
func (r *childArchitectRig) ownerTaskLaunch(attempt string) error {
	r.t.Helper()
	st := r.sup.store
	r.sup.deps.TaskClaim = st.HasTaskClaim
	take, err := st.ReserveTaskTake(r.ctx, doorChild, "plan", 5)
	if err != nil {
		r.t.Fatalf("reserve the take of the owner task of %s: %v", doorChild, err)
	}
	if err := st.RecordTaskTake(r.ctx, take, attempt); err != nil {
		r.t.Fatalf("record the take of the owner task of %s: %v", doorChild, err)
	}
	w := &workflowRuntime{pool: r.pool, bootStore: st, dispatch: ownerTaskClient{}, dispatchProject: "LEGION", projectID: "legion", outbox: r.runner}
	snapshot := dispatch.WorkflowSnapshot{Issue: doorChild, Project: "LEGION", Repository: new("acme/widgets"), Open: true,
		Attempts: []dispatch.WorkflowAttempt{{ID: attempt, TaskKey: "plan", TeamRun: take.TeamRun, Current: true,
			Definition: dispatch.WorkflowTask{ID: "plan", Role: string(claim.RoleArchitect), Agent: "owner", Repository: "acme/widgets"}}}}
	launched := w.launchSelectedTask(r.ctx, snapshot, dispatch.WorkflowTaskSlot{Key: "plan", TeamRun: take.TeamRun, Attempt: attempt,
		LaunchReady: true, ReadinessRevision: 6})
	for _, m := range r.sup.supervised() {
		testwait.Returns(r.t, "the decisions in flight of "+string(m.Published().Token)+"'s machine to end", m.Wait)
	}
	return launched
}

// refusedAsFailed reports whether a task launch reached a failed claim and was refused for it (supervise/machine.go:1104).
func refusedAsFailed(err error) bool {
	return err != nil && strings.Contains(err.Error(), "the task claim is failed")
}

func TestAFailedSubArchitectIsRetriedWithFreshBudgetsAtTheChildsNextPhaseStart(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	// Production builds the engine for the task workflow (workflow_configuration.go:26); the stored run keeps going (R20).
	rig.engine.UseTaskSynchronize()
	token := mustClaimToken(t, doorChild, claim.RoleArchitect)
	machine := rig.storedPlanningRun()
	rig.drain()
	booted := machine.Claim()
	if booted.State != supervise.StateReady || booted.Session != "ses-child-architect" || booted.Locator == nil {
		t.Fatalf("the child's architect after its boot = %+v, want it ready on the session it registered", booted)
	}

	rig.rt.ScriptResume(fake.SpawnResult{Err: errors.New("the pod did not start")})
	if err := machine.Handle(rig.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *booted.Locator, Kind: runtime.Gone, At: time.Now()}}); err == nil {
		t.Fatal("the death whose relaunch the runtime refused answered nil, want the refusal")
	}
	failed := machine.Claim()
	if failed.State != supervise.StateFailed || failed.Budgets.LaunchFailures == 0 || failed.Session != booted.Session || failed.SessionFile != booted.SessionFile {
		t.Fatalf("the child's architect after its relaunches ran out = %+v, want it failed with launch failures counted and its session kept", failed)
	}
	rig.drain()
	if root := rig.noticesTo(doorRoot); !holdsNotice(root, "worker-died", claim.RoleArchitect) {
		t.Fatalf("the root's architect was published %+v, want the worker-died of the child's architect", root)
	}
	if child := rig.noticesTo(doorChild); holdsNotice(child, "worker-died", claim.RoleArchitect) {
		t.Fatalf("the child's own failed architect was published %+v, want its worker-died to go to the architect above it", child)
	}

	rig.apply("planner-session-lost", intake.SessionLost{Issue: doorChild, Role: claim.RolePlanner, Detail: "the session file is gone"})
	if starts := rig.architectStarts(doorChild); starts != 0 {
		t.Fatalf("the child holds %d architect starts before its next phase start, want none: no notice of the child revives its architect; the workflow does at the child's next phase start, and an operator's retry can", starts)
	}
	rig.drain()
	if root := rig.noticesTo(doorRoot); !holdsNotice(root, "session-lost", claim.RolePlanner) {
		t.Fatalf("the root's architect was published %+v, want the child's later notice while its architect is down", root)
	}
	if child := rig.noticesTo(doorChild); holdsNotice(child, "session-lost", claim.RolePlanner) {
		t.Fatalf("the child's own failed architect was published %+v, want the child's later notice to go above it", child)
	}
	if again := machine.Claim(); again.State != supervise.StateFailed {
		t.Fatalf("the child's architect before its child's next phase start = %s, want still failed", again.State)
	}

	rig.sup.deps.Clock.(*hourClock).pass(time.Hour)
	called := len(rig.rt.Calls())
	child := readIssue(t, rig.pool, doorChild)
	rig.complete("planned", intake.HandoffComplete{Issue: doorChild, Role: claim.RolePlanner, Claim: mustClaimToken(t, doorChild, claim.RolePlanner),
		Generation: child.Generation, Summary: "the plan", HandoffRecord: "plan-1", HandoffVersion: 1})
	if got := readIssue(t, rig.pool, doorChild); got.Phase != phase.Implementing {
		t.Fatalf("the child = %s after its planner's completion, want implementing", got.Phase)
	}
	if starts := rig.architectStarts(doorChild); starts != 1 {
		t.Fatalf("the child's move into implementing queued %d architect starts, want one", starts)
	}
	rig.drain()
	if again := rig.machine(doorChild, claim.RoleArchitect); again != machine {
		t.Fatal("the child's next phase start made its architect a new claim, want the claim that failed")
	}
	launches := launchesSince(rig.rt, token, called)
	if len(launches) != 1 || launches[0].Method != "Resume" || launches[0].Spec.ResumeSessionFile != booted.SessionFile {
		t.Fatalf("the child's next phase start launched its architect %+v, want one resume of the session file %s", launches, booted.SessionFile)
	}
	retried := machine.Claim()
	if retried.State == supervise.StateFailed || retried.Budgets != (supervise.Budgets{}) || retried.Session != booted.Session ||
		retried.SessionFile != booted.SessionFile || retried.Failure != "" {
		t.Fatalf("the child's architect after its child's next phase start = %+v, want it relaunched on its session %s with fresh budgets and no failure",
			retried, booted.Session)
	}

	rig.boot(doorChild, claim.RoleArchitect, booted.Session)
	rig.drain()
	if ready := machine.Claim(); ready.State != supervise.StateReady || ready.Budgets != (supervise.Budgets{}) {
		t.Fatalf("the child's architect after its relaunch's boot = %s with budgets %+v, want ready with fresh budgets", ready.State, ready.Budgets)
	}
}

func TestTheTasksOwnMergeDoesNotDependOnItsBaseBranch(t *testing.T) {
	t.Parallel()
	const legacyNotice record.NoticeKind = "pr-merged-into-base"
	for _, base := range []string{"main", claim.TaskBranch(doorRoot, "carrier")} {
		t.Run(base, func(t *testing.T) {
			t.Parallel()
			rig := newChildArchitectRig(t)
			rig.put(rig.member(doorChild, doorRoot, phase.Merging, "merging", "V"))
			holdSlot(t, rig.pool, doorChild)
			architectClaim(t, rig.sup, doorChild, supervise.StateWorking)
			pr := record.PullRequest{Issue: doorChild, Repo: "acme/widgets", Number: 43,
				Branch: claim.IssueBranch(doorChild), Base: base, HeadSHA: "head-43", State: record.PullRequestOpen}
			if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				return rig.records.PutPullRequest(ctx, tx, pr)
			}); err != nil {
				t.Fatal(err)
			}
			rig.apply("merged-43", intake.PullRequestMerged{Repo: pr.Repo, Number: pr.Number, Base: base,
				HeadSHA: pr.HeadSHA, MergeSHA: "merge-43"})
			rig.drain()
			issue := readIssue(t, rig.pool, doorChild)
			if issue.Merge.Number != pr.Number || issue.Merge.Head != pr.HeadSHA {
				t.Errorf("task's merge into %s: issue merge = %+v, want pull request #%d at %s", base, issue.Merge, pr.Number, pr.HeadSHA)
			}
			for _, key := range []string{doorChild, doorRoot} {
				if notices := rig.noticesTo(key); holdsNotice(notices, legacyNotice, claim.RoleArchitect) {
					t.Errorf("merge into %s sent a branch notice to %s: %+v", base, key, notices)
				}
			}
		})
	}
}

func TestFailedMergerNotifiesTheTasksOwnArchitect(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	rig.put(rig.member(doorChild, doorRoot, phase.Merging, "merging", "V"))
	holdSlot(t, rig.pool, doorChild)
	architectClaim(t, rig.sup, doorChild, supervise.StateWorking)
	failed := supervise.Claim{Token: mustClaimToken(t, doorChild, claim.RoleMerger), Project: "legion",
		Issue: doorChild, Tree: doorRoot, Role: claim.RoleMerger, Generation: 1, State: supervise.StateFailed,
		FailureCause: supervise.CauseNeverRegistered, Failure: "the merger did not register"}
	workflow := workflowRuntime{pool: rig.pool, handlers: rig.handlers}
	if err := workflow.applyTerminal(rig.ctx, failed, failed.State); err != nil {
		t.Fatal(err)
	}
	rig.drain()
	child, parent := rig.noticesTo(doorChild), rig.noticesTo(doorRoot)
	if !holdsNotice(child, "worker-died", claim.RoleMerger) ||
		holdsNotice(parent, "worker-died", claim.RoleMerger) {
		t.Fatalf("merger failure notices to the child's architect = %+v, parent's = %+v; want the child's own architect alone", child, parent)
	}
}
