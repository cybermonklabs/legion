package workflow

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The owner-step of a step the owner does holds the task a worker of that step is given, line for
// line: the task task() builds from where the work stands (standingPart), with the handoff of the
// step before it, and the round's sentences a review step's entry adds. At step 1 of
// `implementer:owner reviewer`, which the gate's opening starts with no handoff, the notice is
// task()'s text; at step 2 of `implementer reviewer:owner`, which the implementer's completion
// starts, it holds task()'s text for the implementer's handoff, its `reported` and `Handoff commit`
// lines among it, with the review round's sentences after it. Both carry the step's `Task:`,
// `Step`, `Steps:`, `Working copy:` and `Task text:` lines.
//
// The control: the owner's start that tells a task of its own (the resume task of the place, or no
// text) holds none of the handoff's lines and fails the comparison.
func TestTheOwnerStepHoldsTheTaskTheStepsAgentWouldGet(t *testing.T) {
	t.Parallel()
	built := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, handoff record.PhaseRow) string {
		t.Helper()
		var want string
		factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			issue, err := engine.store.Issue(ctx, tx, key)
			if err != nil {
				return err
			}
			s, err := firstScope(ctx, tx, engine, *issue)
			if err != nil {
				return err
			}
			at, err := engine.standingPart(ctx, tx, s, nil)
			if err != nil {
				return err
			}
			pr, err := engine.scopePullRequestRow(ctx, tx, s)
			if err != nil {
				return err
			}
			want = task(*issue, at, handoff, pr, "the step test's move")
			return nil
		})
		return want
	}
	for _, review := range []bool{false, true} {
		t.Run(map[bool]string{false: "owner implementation", true: "owner review after an implementation handoff"}[review], func(t *testing.T) {
			t.Parallel()
			pool, engine := migratedPool(t), returnEngine()
			var root record.Issue
			var handoff record.PhaseRow
			if review {
				root = stepRoot(t, pool, phase.Implementing)
				seedStepsAt(t, pool, root.Key, root.Generation, 1, nil, "implementer", "reviewer:owner")
				handoff = record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: claim.Token(treeRoleToken(t, root.Key, claim.RoleImplementer)), HandoffCommit: stepHead, Summary: "implemented the change", StepTask: "a", StepPlace: 1}
				seedPhase(t, pool, handoff)
				move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, handoff)
			} else {
				root = stepRoot(t, pool, phase.Admitted)
				seedStepsPlan(t, pool, root.Key, root.Generation, "implementer:owner", "reviewer")
				move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			}
			told := ownerSteps(t, pool, root.Key)
			if len(told) != 1 {
				t.Fatalf("owner task count = %+v", told)
			}
			want := built(t, pool, engine, root.Key, handoff)
			if !review && told[0].Reason != want || review && !strings.HasPrefix(told[0].Reason, want) {
				t.Fatalf("owner task %q differs from worker task %q", told[0].Reason, want)
			}
			for _, line := range []string{" Task: a.", " Step ", "Steps:", "Working copy:", "Task text:"} {
				if !strings.Contains(told[0].Reason, line) {
					t.Fatalf("owner task lacks %q: %s", line, told[0].Reason)
				}
			}
			if review && (told[0].Role != claim.RoleReviewer || !strings.Contains(told[0].Reason, stepHead) || !strings.Contains(told[0].Reason, "Handoff commit:")) {
				t.Fatalf("owner review lost its preceding report: %+v", told)
			}
		})
	}
}

// The owner's step is never an architect above's: a child, LEGION-209, stands at its own
// `implementer:owner` step while its own architect's claim holds no role and no start of it waits
// (it failed, it has no claim, or the operator suspended it), and the root's architect runs. The
// step's start record, its stored run and its owner-step name the child's own architect, the owner
// by rule (record.OwnerClaim); the owner-step waits on the child's own key, where the daemon holds
// it for that claim, and no notice, record or row names the root's architect. The root's architect's
// complete_step of the step, as the route would apply it, is refused NOT_THE_OWNER and changes
// nothing. Once the child's architect starts, its ready finds that owner-step still queued and tells
// it nothing more: the queued notice reaches it, and its own complete_step is taken, which ends the
// step and moves the task to step 2. At a child's `reviewer:owner` step, the root's architect's
// request_backward_move is refused BACKWARD_REFUSED, unspent, recording no reviewed commit and no
// handoff commit, and the task stays at the reviewer's step; the child's own architect's move is
// taken and moves the task back. The root's architect keeps its act on the child in accepting: its
// sign_off of the child's `acceptance:owner` is taken, and the daemon starts the merge beside the
// retro.
//
// The controls: naming the nearest running architect above in place of the owner by rule makes the
// record and run name the root's architect; skipping architects in the backward move's claim check
// takes the root's architect's move at `reviewer:owner`.
func TestAnOwnersStepIsNeverDoneByAnArchitectAbove(t *testing.T) {
	t.Parallel()
	tree, own := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleArchitect)), claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleArchitect))
	for _, tc := range []struct {
		name  string
		state supervise.ClaimState
		by    supervise.SuspendSource
	}{
		{"failed", supervise.StateFailed, ""},
		{"no claim", "", ""},
		{"operator suspended", supervise.StateSuspended, supervise.SuspendedByOperator},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := migratedPool(t), stepEngine(nil)
			stepRoot(t, pool, phase.Implementing)
			seedArchitectClaimIn(t, pool, "LEGION-208", "LEGION-208", 1, supervise.StateIdle, "")
			child := stepChildOn(t, pool, "LEGION-209", phase.Implementing, func() {
				seedStepsAt(t, pool, "LEGION-209", 3, 1, nil, "implementer:owner", "reviewer")
			})
			if tc.state != "" {
				seedArchitectClaimIn(t, pool, "LEGION-208", child.Key, 1, tc.state, tc.by)
			}
			seedChildPR(t, pool, record.PullRequestOpen)
			factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				issue, err := engine.store.Issue(ctx, tx, child.Key)
				if err != nil {
					return err
				}
				return engine.StartStepRecord(ctx, tx, *issue)
			})
			if starts := stepStartsAt(t, pool, child.Key, record.PlaceStep, 1); len(starts) != 1 || starts[0].Agent != string(own) {
				t.Fatalf("child start names a substitute: %+v", starts)
			}
			if run := roleEntryOf(t, pool, engine, child.Key, claim.RoleImplementer); run.Claim != own {
				t.Fatalf("child run names %s, want %s", run.Claim, own)
			}
			told := ownerSteps(t, pool, child.Key)
			if len(told) != 1 || told[0].OwnerStep == nil || told[0].OwnerStep.Place != 1 {
				t.Fatalf("child notice = %+v", told)
			}
			if above := ownerSteps(t, pool, "LEGION-208"); len(above) != 0 {
				t.Fatalf("root received child owner step: %+v", above)
			}
			for _, write := range stepWrites(t, pool, child.Key) {
				if write.Agent == string(tree) {
					t.Fatalf("child record names root: %+v", write)
				}
			}
			if row := roleRowOf(t, pool, engine, child.Key, claim.RoleArchitect); row.Claim == tree {
				t.Fatalf("child row names root: %+v", row)
			}
			childsReport := func(by claim.Token) intake.HandoffComplete {
				fact := ownerReportAt(t, pool, engine, child.Key, by, claim.RoleImplementer, 1, "implement-"+child.Key)
				fact.Commit = "head-43"
				return fact
			}
			if result := applyFacts(t, pool, engine)("root-reports", childsReport(tree)); result.Refusal == nil || result.Refusal.Code != "NOT_THE_OWNER" {
				t.Fatalf("ancestor report = %+v", result)
			}
			assertWalksAt(t, pool, engine, child.Key, phase.Implementing, stepPlace(1))
			if row := roleRowOf(t, pool, engine, child.Key, claim.RoleImplementer); row.LastHandoff != "" || row.Claim != own {
				t.Fatalf("ancestor changed child's report: %+v", row)
			}
			if tc.state == "" {
				seedArchitectClaimIn(t, pool, "LEGION-208", child.Key, 2, supervise.StateIdle, "")
			} else {
				execSQL(t, pool, `update claims set state='idle', suspended_by='', generation=2 where token=$1`, string(own))
			}
			claimReady(t, pool, engine, child.Key, claim.RoleArchitect, 2)
			if again := ownerSteps(t, pool, child.Key); len(again) != 1 || again[0].Reason != told[0].Reason {
				t.Fatalf("ready duplicated queued step: %+v", again)
			}
			mustTake(t, "child's own report", applyFacts(t, pool, engine)("own-reports", childsReport(own)))
			assertWalksAt(t, pool, engine, child.Key, phase.Reviewing, stepPlace(2))
		})
	}
	t.Run("ancestor cannot move back the child's owner review", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), stepEngine(nil)
		stepRoot(t, pool, phase.Implementing)
		child := stepChildOn(t, pool, "LEGION-209", phase.Reviewing, func() {
			seedStepsAt(t, pool, "LEGION-209", 3, 2, nil, "implementer", "reviewer:owner")
		})
		seedChildPR(t, pool, record.PullRequestOpen)
		seedPhase(t, pool, record.PhaseRow{Issue: child.Key, Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1, HandoffCommit: stepHead})
		moveBack := func(by claim.Token) intake.BackwardMove {
			fact := rootsMoveBack(t, pool, engine, child.Key, phase.Implementing, "the parser drops a field")
			fact.By, fact.ReturnTo, fact.Commit = by, 1, stepHead
			return fact
		}
		result := applyFacts(t, pool, engine)("root-moves-back", moveBack(tree))
		if result.Refusal == nil || result.Refusal.Code != "BACKWARD_REFUSED" || !result.Unspent {
			t.Fatalf("ancestor move = %+v, want unspent BACKWARD_REFUSED", result)
		}
		if row := roleRowOf(t, pool, engine, child.Key, claim.RoleReviewer); row.ReviewedHead != "" || row.HandoffCommit != "" {
			t.Fatalf("refused move recorded evidence: %+v", row)
		}
		assertWalksAt(t, pool, engine, child.Key, phase.Reviewing, stepPlace(2))
		mustTake(t, "own move", applyFacts(t, pool, engine)("own-moves-back", moveBack(own)))
		assertWalksAt(t, pool, engine, child.Key, phase.Implementing, stepPlace(1))
	})
	t.Run("ancestor keeps sign-off on the child's owner acceptance", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), stepEngine(nil)
		stepRoot(t, pool, phase.Implementing)
		child := stepChildOn(t, pool, "LEGION-209", phase.Accepting, func() {
			seedStepsAt(t, pool, "LEGION-209", 3, 3, nil, "implementer", "reviewer", "acceptance:owner")
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().MarkRunStarted(t.Context(), tx, "LEGION-209", 3, "LEGION-208", stepClock, true)
			})
		})
		seedChildPR(t, pool, record.PullRequestOpen)
		fact := rootsSignOff(t, pool, engine, child.Key)
		fact.Commit = stepHead
		mustTake(t, "ancestor sign-off", applyFacts(t, pool, engine)("sign-off", fact))
		assertWalksAt(t, pool, engine, child.Key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
	})
}

// A hand-over's catch-up, which no launch wrote (Engine.HandOverKept), tells the owner its untold
// step of any role, as a launch's ready does: at the owner's `reviewer:owner` step of `implementer
// reviewer:owner`, exactly one catch-up and exactly one owner-step of the step's run are queued,
// with the task the step's start told. Where an owner-step of the run is still queued, the
// hand-over queues the catch-up and no second owner-step.
//
// The control: HandOverKept that queues the catch-up alone, telling the owner no owed step after
// it, queues no owner-step in the first row.
func TestAHandOverCatchUpTellsTheOwnersUntoldStepOfAnyRole(t *testing.T) {
	t.Parallel()
	for _, queued := range []bool{false, true} {
		t.Run(map[bool]string{false: "unheard", true: "still queued"}[queued], func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			root := stepRoot(t, pool, phase.Reviewing)
			seedStepsAt(t, pool, root.Key, root.Generation, 2, nil, "implementer", "reviewer:owner")
			start := stepEngine(nil)
			factTx(t, pool, start, func(ctx context.Context, tx pgx.Tx) error {
				issue, err := start.store.Issue(ctx, tx, root.Key)
				if err != nil {
					return err
				}
				return start.StartStepRecord(ctx, tx, *issue)
			})
			first := ownerSteps(t, pool, root.Key)
			if len(first) != 1 || first[0].Role != claim.RoleReviewer {
				t.Fatalf("initial review notice = %+v", first)
			}
			if !queued {
				dropNotices(t, pool, root.Key)
			}
			seedIdleOwner(t, pool, root.Key, root.Key, time.Time{})
			engine, records := engineAt(stepClock.Add(time.Hour)), record.NewStore()
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				return records.AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: root.Key, Ref: "dispatch://" + root.Key + "/ask/ask-1", Decision: record.DecisionAskAnswered, Actor: "user:alice", At: stepClock})
			})
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				stored, err := records.Issue(ctx, tx, root.Key)
				if err != nil {
					return err
				}
				return QueueCatchUp(ctx, tx, records, engine.cfg.Steps, *stored, 1, "", stepClock)
			})
			var from int64
			if err := pool.QueryRow(t.Context(), `select id from outbox where kind=$1 and issue=$2 and payload->>'kind'='catch-up'`, string(record.OutboxKindNotice), root.Key).Scan(&from); err != nil {
				t.Fatal(err)
			}
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				return engine.HandOverKept(ctx, tx, from, stepClock.Add(time.Hour))
			})
			if caught := noticesOf(t, pool, root.Key, "catch-up"); len(caught) != 1 || caught[0].CatchUp == nil || caught[0].CatchUp.Kept == nil {
				t.Fatalf("handover catch-up = %+v", caught)
			}
			told := ownerSteps(t, pool, root.Key)
			if len(told) != 1 || told[0].OwnerStep == nil || *told[0].OwnerStep != *first[0].OwnerStep || told[0].Reason != first[0].Reason {
				t.Fatalf("handover changed run/task: %+v, want %+v", told, first)
			}
		})
	}
}
