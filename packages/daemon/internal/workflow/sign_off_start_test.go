package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The merger's start that the move into merging owes after the owner's sign-off is the one start
// the workflow marks so (record.SuperviseRequest.AfterSignOff), and the outbox puts the launch it
// raises in the wake pacing's first queue (dispatch://INFRA-8036 R1); every other start writes no
// mark, so it waits in the queue it waited in before (R2). Each row moves the issue through the
// engine as the daemon applies its facts, the retro's end by the implementer's own completion, so
// the move reads the retro's phases row as it stands, and reads the merger's starts from the
// outbox: today's line, where the sign-off moves the issue to its retro and the retro's completion
// moves it into merging, writes the merger's start marked; a plan with no owner's acceptance
// (`implementer reviewer`) reaching merging writes it unmarked; and so do the retro's next
// completion after a move back out of merging, the retry of a merge held for its failed merger, and
// the wake a CI settlement raises for a merger an idle release stopped. The line after
// dispatch://INFRA-6539, whose sign-off moves into merging itself with no retro between, is not
// one a stored walk holds yet, so the rule (followsSignOff) is held to it directly, beside the
// moves the walks above make.
func TestTheMoveIntoMergingMarksOnlyTheMergerStartAfterTheOwnersSignOff(t *testing.T) {
	t.Parallel()
	// retroDone is the implementer's completion of LEGION-208's retro, as its claim reports it.
	retroDone := intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer,
		Claim: "implement-claim", Summary: "retro done", Commit: "head"}
	// mergerStart is the one start of the merger the outbox holds of key.
	mergerStart := func(t *testing.T, pool *pgxpool.Pool, key, what string) record.SuperviseRequest {
		t.Helper()
		starts := roleStartsOf(t, pool, key, claim.RoleMerger)
		if len(starts) != 1 {
			t.Fatalf("%s: the outbox holds the merger's starts %+v, want one", what, starts)
		}
		if start := starts[0]; start.Phase != phase.Merging || start.Task == "" {
			t.Fatalf("%s: the merger's start = %+v, want a start of merging with its task", what, start)
		}
		return starts[0]
	}
	// signedOffIntoMerging walks LEGION-208, standing at the owner's acceptance on today's line,
	// into merging: the sign-off moves it to its retro, whose start runs, and the implementer's
	// completion of the retro moves it into merging.
	signedOffIntoMerging := func(t *testing.T) (*pgxpool.Pool, *Engine) {
		t.Helper()
		pool := migratedPool(t)
		root := stepRoot(t, pool, phase.Accepting)
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: "implement-claim"})
		engine := stepEngine(nil)
		move(t, pool, engine, root.Key, TriggerSignOff, record.TaskPlace{}, record.PhaseRow{})
		assertPhase(t, pool, phase.Retro)
		outboxRan(t, pool)
		applyRefusingNothing(t, pool, engine, retroDone)
		assertPhase(t, pool, phase.Merging)
		return pool, engine
	}

	t.Run("today's line: the retro's end after the owner's sign-off marks the merger's start", func(t *testing.T) {
		t.Parallel()
		pool, _ := signedOffIntoMerging(t)
		if start := mergerStart(t, pool, "LEGION-208", "after the sign-off and the retro"); !start.AfterSignOff {
			t.Fatalf("the merger's start after the owner's sign-off = %+v, want it marked afterSignOff", start)
		}
	})

	t.Run("a plan with no owner's acceptance marks nothing", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
		assertPhase(t, pool, phase.Retro)
		outboxRan(t, pool)
		done := retroDone
		done.PlanRating = &record.PlanRating{Rating: 3, Reason: "The plan held no tester."}
		applyRefusingNothing(t, pool, engine, done)
		assertPhase(t, pool, phase.Merging)
		if start := mergerStart(t, pool, root.Key, "a plan of implementer and reviewer"); start.AfterSignOff {
			t.Fatalf("the merger's start of a plan with no owner's acceptance = %+v, want no afterSignOff", start)
		}
	})

	t.Run("the retro's next end after a move back out of merging marks nothing", func(t *testing.T) {
		t.Parallel()
		pool, engine := signedOffIntoMerging(t)
		outboxRan(t, pool)
		applyRefusingNothing(t, pool, engine, intake.BackwardMove{Issue: "LEGION-208", Requester: claim.RoleMerger, To: phase.Retro,
			Reason: "the retro missed a finding"})
		assertPhase(t, pool, phase.Retro)
		outboxRan(t, pool)
		again := retroDone
		again.Summary = "retro done again"
		applyRefusingNothing(t, pool, engine, again)
		assertPhase(t, pool, phase.Merging)
		if start := mergerStart(t, pool, "LEGION-208", "after the move back and the retro again"); start.AfterSignOff {
			t.Fatalf("the merger's start after a retro a move back out of merging raised = %+v, want no afterSignOff", start)
		}
	})

	t.Run("the retry of a merge held for its failed merger marks nothing", func(t *testing.T) {
		t.Parallel()
		pool, engine := signedOffIntoMerging(t)
		outboxRan(t, pool)
		holdFrom(t, pool, "LEGION-208", phase.Merging)
		applyRefusingNothing(t, pool, engine, intake.RetryOrEscalate{Issue: "LEGION-208", Decision: intake.RetryDecision,
			Reason: "the merger failed"})
		assertPhase(t, pool, phase.Merging)
		start := mergerStart(t, pool, "LEGION-208", "after the held merge's retry")
		if !start.ResendEntry || start.AfterSignOff {
			t.Fatalf("the merger's start the held merge's retry wrote = %+v, want the entry sent again and no afterSignOff", start)
		}
	})

	t.Run("a CI settlement's wake of the released merger marks nothing", func(t *testing.T) {
		t.Parallel()
		rig := newWakeRig(t)
		setWakeIssuePhase(t, rig.pool, phase.Merging)
		seedReleasedClaim(t, rig.pool, claim.RoleMerger, "session-merger")
		rig.apply("settled", settlement("head1", "build"))
		if start := oneWakeOf(t, rig.pool, "LEGION-208", claim.RoleMerger, pods.WakeChecks, "head1"); start.AfterSignOff {
			t.Fatalf("the merger's wake on a CI settlement = %+v, want no afterSignOff", start)
		}
	})

	t.Run("the rule of a move into merging", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name    string
			trigger TriggerKind
			to      phase.Phase
			from    phase.Phase
			want    bool
		}{
			{name: "the sign-off that moves into merging itself (dispatch://INFRA-6539)", trigger: TriggerSignOff, to: phase.Merging, want: true},
			{name: "the end of the retro the sign-off raised", trigger: TriggerRetroCompleted, to: phase.Merging, from: phase.Accepting, want: true},
			{name: "the sign-off that moves into the retro", trigger: TriggerSignOff, to: phase.Retro},
			{name: "the end of a retro a plan's last step raised", trigger: TriggerRetroCompleted, to: phase.Merging, from: phase.Reviewing},
			{name: "the end of a retro held for children and released", trigger: TriggerRetroCompleted, to: phase.Merging, from: phase.Held},
			{name: "the end of a retro a move back out of merging raised", trigger: TriggerRetroCompleted, to: phase.Merging, from: phase.Merging},
			{name: "the end of a retro the promotion handed", trigger: TriggerRetroCompleted, to: phase.Merging},
			{name: "a move back into the retro", trigger: TriggerBackward, to: phase.Retro, from: phase.Accepting},
		} {
			if got := followsSignOff(row.trigger, row.to, record.PhaseRow{EntryFrom: row.from}); got != row.want {
				t.Errorf("%s: followsSignOff = %t, want %t", row.name, got, row.want)
			}
		}
	})
}
