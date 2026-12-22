package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// An operator's unsent task remains valid after the check closes. It must not authorize a
// different launch, the checker's wake, whose own check closes after the outbox admits it.
func TestAnInvalidatedCheckerWakeCannotBorrowAnotherPendingTask(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	issue := checkRoot()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	putOutboxIssue(t, pool, records, issue)
	st := outboxTreeStore(t, pool, issue.Tree)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.store, sup.deps.Store = st, st
	sup.deps.LeftWorkflow = record.OutOfWorkflow
	answers := &workflowRuntime{pool: pool, records: records}
	sup.deps.LookHolds = answers.lookHolds
	sup.deps.SpecialStartHolds = answers.specialStartHolds
	r := closedCheckLaunchRig{issue: issue, rt: rt, store: st, claimID: mustClaimToken(t, issue.Key, claim.RoleImplementer), runner: &outbox{
		pool: pool, records: records, supervisor: sup, trees: st, tokens: outboxTokens{},
		project: "legion", dispatchProject: issue.Project, stateDir: t.TempDir(), log: quietLogger(), now: time.Now,
	}}
	check := r.seedCheck(t, false)
	const other = "operator-task"
	specs := endCheckerWakeDuringSpec{pool: pool, records: records, check: check, pendingID: other}
	sup.deps.Specs = specs
	machine, created, err := createPinnedForTest(t, sup, ctx, supervise.Claim{
		Token: r.claimID, Project: "legion", Issue: issue.Key, Tree: issue.Tree, Role: claim.RoleImplementer, State: supervise.StateQueued,
	}, "")
	if err != nil || !created {
		t.Fatalf("store the unstarted checking claim: created=%t, err=%v", created, err)
	}
	if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: r.claimID, ID: other, Task: "Read the operator's note."}); err != nil {
		t.Fatalf("queue the independent task: %v", err)
	}

	wake := r.messageWake()
	wake.CheckOpenedAt = check.OpenedAt
	row := r.run(t, wake)
	if ended := readCheckOpenedAt(t, pool, records, check); ended.Open() || ended.Outcome != record.CheckNotRun {
		t.Fatalf("the spec boundary did not close the wake's check: %+v", ended)
	}
	got := r.claim(t)
	if n := r.launchCalls(); n != 0 || got.LastStartRow != row || got.State != supervise.StateQueued || got.Locator != nil {
		t.Fatalf("invalidated wake row %d: last start %d, state %s, locator %v, %d runtime launch calls; want it admitted but no process started",
			row, got.LastStartRow, got.State, got.Locator, n)
	}
}

type endCheckerWakeDuringSpec struct {
	pool      *store.Pool
	records   record.Store
	check     record.ProductionCheck
	pendingID string
}

func (s endCheckerWakeDuringSpec) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	spec, err := (outboxSpecs{}).SpawnSpec(ctx, c)
	if err != nil {
		return runtime.SpawnSpec{}, err
	}
	if c.Pending == nil || c.Pending.ID != s.pendingID || !supervise.HoldsWork(c.Pending) || !c.Pending.ConfirmedAt.IsZero() {
		return runtime.SpawnSpec{}, fmt.Errorf("spec sees pending %+v; want the unconfirmed independent task %s", c.Pending, s.pendingID)
	}
	check := s.check
	closed := time.Now().UTC()
	check.ClosedAt, check.Outcome = &closed, record.CheckNotRun
	return spec, store.Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return s.records.PutProductionCheck(ctx, tx, check)
	})
}
