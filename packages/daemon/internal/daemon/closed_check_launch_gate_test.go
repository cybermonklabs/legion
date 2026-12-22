package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAClosedIssuesProductionCheckLookStartsItsUnstartedClaim(t *testing.T) {
	t.Parallel()
	r := newClosedCheckLaunchRig(t, checkRoot(), false)
	check := r.seedCheck(t, true)
	start := record.SuperviseRequest{Op: "start", Tree: r.issue.Tree, Role: check.Role,
		Generation: r.issue.Generation, CheckLook: 1, CheckOpenedAt: check.OpenedAt, LookID: checkLookID,
		Task: "Inspect this deployment.\n" + intake.LookIDLine(checkLookID)}

	wrong := start
	wrong.LookID = "Z7Y6X5W4V3U2TSRQPONMLKJIHG"
	wrong.Task = "Inspect this deployment.\n" + intake.LookIDLine(wrong.LookID)
	r.run(t, wrong)
	r.wantUnstarted(t, "start naming the wrong look ID")

	got := r.wantSpawned(t, r.run(t, start))
	p := got.Pending
	if p == nil || p.Phase != "" || p.CheckLook.Look != 1 || !p.CheckLook.OpenedAt.Equal(check.OpenedAt) || p.LookID != checkLookID {
		t.Fatalf("spawned claim has pending delivery %+v, want this check's look 1 with no phase", p)
	}
}

func TestAClosedIssuesCheckerWakeStartsItsUnstartedClaim(t *testing.T) {
	t.Parallel()
	r := newClosedCheckLaunchRig(t, checkRoot(), false)
	check := r.seedCheck(t, false)
	wake := r.messageWake()

	wrong := wake
	wrong.CheckOpenedAt = check.OpenedAt.Add(-time.Minute)
	r.run(t, wrong)
	r.wantUnstarted(t, "wake naming the wrong check opening")

	wake.CheckOpenedAt = check.OpenedAt
	got := r.wantSpawned(t, r.run(t, wake))
	if got.Pending != nil {
		t.Fatalf("wake between looks queued a task: %+v", got.Pending)
	}
	if got := readCheckOpenedAt(t, r.runner.pool, r.runner.records, check); !got.Open() || got.LookOpen || got.Looks != 1 {
		t.Fatalf("checker wake left the check open=%t, look %d open=%t, want it still between looks 1 and 2", got.Open(), got.Looks, got.LookOpen)
	}
}

// A wake that names no check cannot borrow the open check's authority. Close the issue after the
// outbox has accepted the ordinary wake, so only the last read before Spawn sees done.
func TestAnUnrelatedWakeDoesNotStartAfterItsIssueCloses(t *testing.T) {
	t.Parallel()
	issue := checkRoot()
	issue.Phase, issue.Status, issue.LingerUntil = phase.Verifying, "in_progress", nil
	r := newClosedCheckLaunchRig(t, issue, true)
	r.seedCheck(t, false)

	id := r.run(t, r.messageWake())
	r.wantDone(t)
	got := r.claim(t)
	if n := r.launchCalls(); n != 0 || got.LastStartRow != id || got.State != supervise.StateQueued || got.Locator != nil || got.Pending != nil {
		t.Fatalf("ordinary wake row %d left last start %d, state %s, locator %v, pending %t and %d runtime launch calls; want the row accepted but no launch or task",
			id, got.LastStartRow, got.State, got.Locator, got.Pending != nil, n)
	}
}

type closedCheckLaunchRig struct {
	issue   record.Issue
	claimID claim.Token
	store   *store.Store
	runner  *outbox
	rt      *fake.Runtime
}

// Keep the process and spec fakes, but use the same claim store and status predicate as the daemon.
// The ordinary outbox harness's claim store cannot read issues.status at the launch boundary.
func newClosedCheckLaunchRig(t *testing.T, issue record.Issue, closeDuringSpec bool) closedCheckLaunchRig {
	t.Helper()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	// The board has not echoed the daemon's close yet. The gate must read the issue's own status.
	issue.DispatchStatus = "in_progress"
	putOutboxIssue(t, pool, records, issue)
	st := outboxTreeStore(t, pool, issue.Tree)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.store, sup.deps.Store = st, st
	sup.deps.LeftWorkflow = record.OutOfWorkflow
	answers := &workflowRuntime{pool: pool, records: records, log: quietLogger()}
	sup.deps.LookHolds = answers.lookHolds
	sup.deps.SpecialStartHolds = answers.specialStartHolds
	if closeDuringSpec {
		sup.deps.Specs = closeIssueDuringCheckLaunch{pool: pool, records: records, issue: issue}
	}
	id := mustClaimToken(t, issue.Key, claim.RoleImplementer)
	if _, created, err := createPinnedForTest(t, sup, t.Context(), supervise.Claim{
		Token: id, Project: "legion", Issue: issue.Key, Tree: issue.Tree, Role: claim.RoleImplementer, State: supervise.StateQueued,
	}, ""); err != nil || !created {
		t.Fatalf("store the unstarted claim: created=%t, err=%v", created, err)
	}
	r := closedCheckLaunchRig{issue: issue, claimID: id, store: st, rt: rt, runner: &outbox{
		pool: pool, records: records, supervisor: sup, trees: st, tokens: outboxTokens{},
		project: "legion", dispatchProject: issue.Project, stateDir: t.TempDir(), log: quietLogger(), now: time.Now,
	}}
	r.wantUnstarted(t, "new claim")
	return r
}

func (r closedCheckLaunchRig) seedCheck(t *testing.T, lookOpen bool) record.ProductionCheck {
	t.Helper()
	check := openCheck(r.issue, "a1b2c3d4")
	check.Generation, check.OpenedGeneration = r.issue.Generation, r.issue.Generation
	check.LookOpen = lookOpen
	if !lookOpen {
		wakeAt := time.Now().Add(time.Hour)
		check.WakeAt = &wakeAt
	}
	putProductionCheck(t, r.runner.pool, r.runner.records, check)
	return check
}

func (r closedCheckLaunchRig) messageWake() record.SuperviseRequest {
	return record.SuperviseRequest{Op: "start", Tree: r.issue.Tree, Role: claim.RoleImplementer,
		Generation: r.issue.Generation, WakeKind: pods.WakeRoleMessage, WakeDetail: string(r.claimID)}
}

func (r closedCheckLaunchRig) run(t *testing.T, start record.SuperviseRequest) int64 {
	t.Helper()
	box := r.runner
	enqueueOutbox(t, box.pool, box.records, mustOutboxRow(t, r.issue.Key, start, box.now()))
	rows, err := box.listDue(t.Context(), r.issue.Key, []record.OutboxKind{record.OutboxKindSupervise}, box.now())
	if err != nil || len(rows) != 1 {
		t.Fatalf("due supervise start: rows=%d, err=%v, want exactly one row", len(rows), err)
	}
	if err := box.RunOnce(t.Context()); err != nil {
		t.Fatalf("run outbox: %v", err)
	}
	if left := outboxRowsOfKind(t, box.pool, r.issue.Key, record.OutboxKindSupervise); left != 0 {
		t.Fatalf("outbox did not finish supervise row %d: %d supervise rows remain", rows[0].ID, left)
	}
	return rows[0].ID
}

func (r closedCheckLaunchRig) claim(t *testing.T) supervise.Claim {
	t.Helper()
	got, found, err := r.store.ReadClaim(t.Context(), r.claimID)
	if err != nil || !found {
		t.Fatalf("read checking claim: found=%t, err=%v", found, err)
	}
	return got
}

func (r closedCheckLaunchRig) launchCalls() int {
	return len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume"))
}

func (r closedCheckLaunchRig) wantUnstarted(t *testing.T, after string) {
	t.Helper()
	got := r.claim(t)
	if n := r.launchCalls(); n != 0 || !got.Unstarted() || got.Pending != nil {
		t.Fatalf("after %s: state %s, last start %d, pending %t, %d runtime launch calls; want an unstarted claim with no task and no launch",
			after, got.State, got.LastStartRow, got.Pending != nil, n)
	}
}

func (r closedCheckLaunchRig) wantSpawned(t *testing.T, id int64) supervise.Claim {
	t.Helper()
	r.wantDone(t)
	got := r.claim(t)
	spawns, resumes := r.rt.CallsOf("Spawn"), r.rt.CallsOf("Resume")
	if len(spawns) != 1 || len(resumes) != 0 || spawns[0].Spec.Claim != r.claimID || got.Locator == nil || got.LastStartRow != id {
		t.Fatalf("done issue's authorized start row %d: last start %d, state %s, locator %v, %d Spawn and %d Resume calls; want one Spawn of %s and its recorded process",
			id, got.LastStartRow, got.State, got.Locator, len(spawns), len(resumes), r.claimID)
	}
	return got
}

func (r closedCheckLaunchRig) wantDone(t *testing.T) {
	t.Helper()
	if got := readIssue(t, r.runner.pool, r.issue.Key); got == nil || got.Status != "done" || got.Phase != phase.Done {
		t.Fatalf("issue after the outbox start = %+v, want recorded status and phase done", got)
	}
}

type closeIssueDuringCheckLaunch struct {
	pool    *store.Pool
	records record.Store
	issue   record.Issue
}

func (s closeIssueDuringCheckLaunch) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	closed := s.issue
	closed.Status, closed.Phase = "done", phase.Done
	if err := store.Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, s.records, closed, phase.Done)
		return err
	}); err != nil {
		return runtime.SpawnSpec{}, err
	}
	return (outboxSpecs{}).SpawnSpec(ctx, c)
}
