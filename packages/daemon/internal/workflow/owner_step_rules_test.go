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
			w, err := engine.walk(ctx, tx, *issue)
			if err != nil {
				return err
			}
			at, err := engine.standingPart(ctx, tx, *issue, w)
			if err != nil {
				return err
			}
			pr, err := engine.store.PullRequest(ctx, tx, key)
			if err != nil {
				return err
			}
			want = task(*issue, at, handoff, pr, "the step test's move")
			return nil
		})
		return want
	}
	lines := []string{" Task: a.", " Step ", "Steps:", "Task text:"}

	t.Run("implementer:owner reviewer at step 1", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer:owner", "reviewer")
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		told := ownerSteps(t, pool, root.Key)
		if len(told) != 1 {
			t.Fatalf("the gate's opening told %+v, want one owner-step", told)
		}
		if want := built(t, pool, engine, root.Key, record.PhaseRow{}); told[0].Reason != want {
			t.Fatalf("the owner-step of step 1 holds\n%q\nwant the task a worker of the step is given, line for line:\n%q", told[0].Reason, want)
		}
		for _, line := range lines {
			if !strings.Contains(told[0].Reason, line) {
				t.Fatalf("the owner-step of step 1 holds %q, want its %q line", told[0].Reason, line)
			}
		}
	})

	t.Run("implementer reviewer:owner at step 2", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedStepsAt(t, pool, root.Key, root.Generation, 1, nil, "implementer", "reviewer:owner")
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
			Branch: "legion/" + root.Key, Base: "main", HeadSHA: stepHead, Failing: []string{}})
		handoff := record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: claim.Token(treeRoleToken(t, root.Key, claim.RoleImplementer)),
			HandoffCommit: stepHead, Summary: "implemented the change", StepTask: "a", StepPlace: 1, Entry: 1}
		seedPhase(t, pool, handoff)
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, handoff)
		told := ownerSteps(t, pool, root.Key)
		if len(told) != 1 || told[0].Role != claim.RoleReviewer {
			t.Fatalf("the implementer's completion told %+v, want one owner-step of the reviewer's step", told)
		}
		if want := built(t, pool, engine, root.Key, handoff); !strings.HasPrefix(told[0].Reason, want) {
			t.Fatalf("the owner-step of step 2 holds\n%q\nwant it to begin with the task a worker of the step is given, line for line:\n%q", told[0].Reason, want)
		}
		for _, line := range append(lines, stepHead) {
			if !strings.Contains(told[0].Reason, line) {
				t.Fatalf("the owner-step of step 2 holds %q, want its %q line", told[0].Reason, line)
			}
		}
	})
}

// The owner's step is never an architect above's: a child, LEGION-209, stands at its own
// `implementer:owner` step while its own architect's claim holds no role and no start of it waits
// (it failed, it has no claim, or the operator suspended it), and the root's architect runs. The
// step's start record, its `phases` row and its owner-step name the child's own architect, the
// owner by rule (record.OwnerClaim); the owner-step waits on the child's own key, where the daemon
// holds it for that claim (noticeArchitect), and no notice, record or row names the root's
// architect. The root's architect's complete_step of the step, as the route would apply it, is
// refused NOT_THE_OWNER and changes nothing. Once the child's architect starts, its ready finds
// that owner-step still queued and tells it nothing more: the queued notice reaches it, and its own
// complete_step of the step is taken, which ends the step and moves the task to step 2. At a
// child's `reviewer:owner` step, the root's architect's request_backward_move is refused
// BACKWARD_REFUSED, unspent, recording no reviewed commit and no handoff commit, and the task
// stays at the reviewer's step; the child's own architect's move is taken and moves the task back.
// The root's architect keeps its act on the child in accepting: its sign_off of the child's
// `acceptance:owner` is taken.
//
// The controls: Engine.stepToken naming the nearest running architect above in place of the owner
// by rule makes the record and the row name the root's architect; the engine's check of the claim
// that asks a backward move skipping architects takes the root's architect's move at
// `reviewer:owner`. The route's own refusal of a report from a launch newer than the
// step's start is the route's (api's TestCompleteStepIsTheOwnersReportOfItsOwnStep, its row of a
// child's own architect that started again).
func TestAnOwnersStepIsNeverDoneByAnArchitectAbove(t *testing.T) {
	t.Parallel()
	tree, own := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleArchitect)), claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleArchitect))
	for _, tc := range []struct {
		name  string
		state supervise.ClaimState
		by    supervise.SuspendSource
	}{
		{name: "the child's own architect failed", state: supervise.StateFailed},
		{name: "the child's own architect has no claim"},
		{name: "the operator suspended the child's own architect", state: supervise.StateSuspended, by: supervise.SuspendedByOperator},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := stepEngine(nil)
			stepRoot(t, pool, phase.Implementing)
			seedArchitectClaimIn(t, pool, "LEGION-208", "LEGION-208", 1, supervise.StateIdle, "")
			child := stepChild(t, pool, "LEGION-209", phase.Implementing, nil)
			if tc.state != "" {
				seedArchitectClaimIn(t, pool, "LEGION-208", child.Key, 1, tc.state, tc.by)
			}
			seedStepsAt(t, pool, child.Key, child.Generation, 1, nil, "implementer:owner", "reviewer")
			seedChildPR(t, pool, record.PullRequestOpen)
			factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				issue, err := engine.store.Issue(ctx, tx, child.Key)
				if err != nil {
					return err
				}
				return engine.StartStepRecord(ctx, tx, *issue)
			})

			if starts := stepStartsAt(t, pool, child.Key, "step", 1); len(starts) != 1 || starts[0].Agent != string(own) {
				t.Fatalf("the start records of the child's step 1 = %+v, want one naming its own architect %s", starts, own)
			}
			if row := roleRowOf(t, pool, engine, child.Key, claim.RoleImplementer); row.Claim != own {
				t.Fatalf("the child's implementer row = %+v, want the claim of its own architect %s", row, own)
			}
			told := ownerSteps(t, pool, child.Key)
			if len(told) != 1 || told[0].OwnerStep == nil || told[0].OwnerStep.Place != 1 {
				t.Fatalf("the child's step start told %+v, want one owner-step of step 1 on the child's key", told)
			}
			if above := ownerSteps(t, pool, "LEGION-208"); len(above) != 0 {
				t.Fatalf("the root's outbox holds the owner-steps %+v, want none", above)
			}
			for _, w := range stepWrites(t, pool, child.Key) {
				if w.Agent == string(tree) {
					t.Fatalf("the child's step record %+v names the root's architect %s", w, tree)
				}
			}
			if row := roleRowOf(t, pool, engine, child.Key, claim.RoleArchitect); row.Claim == tree {
				t.Fatalf("the child's architect row = %+v, names the root's architect", row)
			}
			// The root's architect's complete_step of the child's step, as the route would apply it:
			// refused NOT_THE_OWNER, and the step does not move.
			entry := roleRowOf(t, pool, engine, child.Key, claim.RoleImplementer).Entry
			childsReport := func(by claim.Token) intake.HandoffComplete {
				report := ownersReport(child.Key, by, claim.RoleImplementer, 1, "implement-"+child.Key)
				report.Generation, report.Entry, report.Commit = child.Generation, entry, "head-43"
				return report
			}
			if result := applyFacts(t, pool, engine)("root-reports", childsReport(tree)); result.Refusal == nil || result.Refusal.Code != "NOT_THE_OWNER" {
				t.Fatalf("the root's architect's complete_step of the child's step = %+v, want NOT_THE_OWNER", result.Refusal)
			}
			assertWalksAt(t, pool, engine, child.Key, phase.Implementing, stepPlace(1))
			if row := roleRowOf(t, pool, engine, child.Key, claim.RoleImplementer); row.LastHandoff != "" || row.Claim != own {
				t.Fatalf("the child's implementer row after the root's refused report = %+v, want it as the start left it", row)
			}

			if tc.state == "" {
				seedArchitectClaimIn(t, pool, "LEGION-208", child.Key, 2, supervise.StateIdle, "")
			} else if _, err := pool.Exec(t.Context(), `update claims set state = 'idle', suspended_by = '', generation = 2 where token = $1`, string(own)); err != nil {
				t.Fatalf("start the child's own architect: %v", err)
			}
			claimReady(t, pool, engine, child.Key, claim.RoleArchitect, 2)
			if again := ownerSteps(t, pool, child.Key); len(again) != 1 || again[0].Reason != told[0].Reason {
				t.Fatalf("the child architect's ready left the owner-steps %+v, want the one already queued for it", again)
			}
			// The child's own architect, started again and told, reports its step: taken, the step
			// ends and the task moves to step 2.
			if result := applyFacts(t, pool, engine)("own-reports", childsReport(own)); result.Refusal != nil {
				t.Fatalf("the child's own architect's complete_step of its step was refused: %+v", result.Refusal)
			}
			assertWalksAt(t, pool, engine, child.Key, phase.Reviewing, stepPlace(2))
		})
	}

	t.Run("the root's architect moves back the child's reviewer:owner step", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := stepEngine(nil)
		stepRoot(t, pool, phase.Implementing)
		child := stepChild(t, pool, "LEGION-209", phase.Reviewing, nil)
		seedChildPR(t, pool, record.PullRequestOpen)
		seedStepsAt(t, pool, child.Key, child.Generation, 2, nil, "implementer", "reviewer:owner")
		seedPhase(t, pool, record.PhaseRow{Issue: child.Key, Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1, HandoffCommit: "head-43", Entry: 1})
		moveBack := func(by claim.Token) intake.BackwardMove {
			fact := rootsMoveBack(t, pool, engine, child.Key, phase.Implementing, "the parser drops a field")
			fact.By, fact.ReturnTo = by, 1
			return fact
		}
		result := applyFacts(t, pool, engine)("root-moves-back", moveBack(tree))
		if result.Refusal == nil || result.Refusal.Code != "BACKWARD_REFUSED" || !result.Unspent {
			t.Fatalf("the root's architect's move back of the child's reviewer:owner step = %+v, want BACKWARD_REFUSED, unspent", result)
		}
		if row := roleRowOf(t, pool, engine, child.Key, claim.RoleReviewer); row.ReviewedHead != "" || row.HandoffCommit != "" {
			t.Fatalf("the reviewer's row after the refused move = %+v, want no reviewed commit and no handoff commit", row)
		}
		assertWalksAt(t, pool, engine, child.Key, phase.Reviewing, stepPlace(2))
		if result := applyFacts(t, pool, engine)("own-moves-back", moveBack(own)); result.Refusal != nil {
			t.Fatalf("the child's own architect's move back was refused: %+v", result.Refusal)
		}
		assertWalksAt(t, pool, engine, child.Key, phase.Implementing, stepPlace(1))
	})

	t.Run("the root's architect signs off the child's own acceptance", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := stepEngine(nil)
		stepRoot(t, pool, phase.Implementing)
		child := stepChild(t, pool, "LEGION-209", phase.Accepting, nil)
		seedChildPR(t, pool, record.PullRequestOpen)
		seedStepsAt(t, pool, child.Key, child.Generation, 3, nil, "implementer", "reviewer", "acceptance:owner")
		if result := applyFacts(t, pool, engine)("sign-off", rootsSignOff(t, pool, engine, child.Key)); result.Refusal != nil {
			t.Fatalf("the root architect's sign-off of the child's own acceptance was refused: %+v", result.Refusal)
		}
		if got := issueAt(t, pool, child.Key); got != phase.Retro {
			t.Fatalf("%s stands at %s after the root architect's sign-off, want retro", child.Key, got)
		}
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
	for _, tc := range []struct {
		name   string
		queued bool
	}{
		{name: "the owner-step reached no session of the launch"},
		{name: "an owner-step of the run is still queued", queued: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
				t.Fatalf("the reviewer:owner step's start told %+v, want one owner-step of the reviewer's step", first)
			}
			if !tc.queued {
				dropNotices(t, pool, root.Key)
			}
			seedIdleOwner(t, pool, root.Key, root.Key, time.Time{})
			engine := engineAt(stepClock.Add(time.Hour))
			records := record.NewStore()
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				return records.AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: root.Key, Ref: "dispatch://" + root.Key + "/ask/ask-1",
					Decision: record.DecisionAskAnswered, Actor: "user:alice", At: stepClock})
			})
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				stored, err := records.Issue(ctx, tx, root.Key)
				if err != nil {
					return err
				}
				return QueueCatchUp(ctx, tx, records, engine.cfg.Steps, *stored, 1, "", stepClock)
			})
			var from int64
			if err := pool.QueryRow(t.Context(), `select id from outbox where kind = $1 and issue = $2 and payload->>'kind' = 'catch-up'`,
				string(record.OutboxKindNotice), root.Key).Scan(&from); err != nil {
				t.Fatalf("read the catch-up's row: %v", err)
			}

			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				return engine.HandOverKept(ctx, tx, from, stepClock.Add(time.Hour))
			})

			if caught := noticesOf(t, pool, root.Key, "catch-up"); len(caught) != 1 || caught[0].CatchUp == nil || caught[0].CatchUp.Kept == nil {
				t.Fatalf("the hand-over left the catch-ups %+v, want one that names the kept decision", caught)
			}
			told := ownerSteps(t, pool, root.Key)
			if len(told) != 1 || told[0].OwnerStep == nil || *told[0].OwnerStep != *first[0].OwnerStep {
				t.Fatalf("after the hand-over the outbox holds the owner-steps %+v, want exactly one of run %+v", told, first[0].OwnerStep)
			}
			if told[0].Reason != first[0].Reason {
				t.Fatalf("the hand-over's owner-step holds %q, want the task the step's start told: %q", told[0].Reason, first[0].Reason)
			}
		})
	}
}
