package workflow

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// heldParentNeverReleased is a Dispatch child of LEGION-208 its architect filed and never
// released: the daemon keeps no record of it, only its mirror of what Dispatch shows.
const heldParentNeverReleased = "LEGION-211"

// retroHeldStarts is the sentence every retro-held notice, every refusal of a release of the hold
// and every reason beside a todo set back on a held root says what starts the merger and the retro,
// or the retro alone on a run whose row holds retro_beside_merge false, with
// (intake.HeldParentRetroStarts), written out so the words are held here.
const retroHeldStarts = "Legion starts its merger and its retro together, or its retro alone on a run that started before this release, " +
	"by itself once nothing holds it any longer: no issue beneath it is still in the workflow and not in verifying, " +
	"and no Dispatch child of it is open."

// reviewingWithoutAcceptance walks key, a root at admitted with its open pull request, through the
// plan `implementer reviewer` to its reviewing at step 2, on today's line (walksTodaysLine), whose
// last step's pass holds a parent before its retro: the hold these tests read.
func reviewingWithoutAcceptance(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	seedStepsPlan(t, pool, key, 1, "implementer", "reviewer")
	move(t, pool, engine, key, TriggerFirstPhase, record.TaskPlace{}, record.PhaseRow{})
	walksTodaysLine(t, pool, key, 1)
	move(t, pool, engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, key, phase.Reviewing, record.TaskPlace{Kind: record.PlaceStep, Position: 2})
}

// approvesReviewOf settles key's review round as approved, as settleRound moves it: the
// reviewer's phases row as the round left it, with the handoff the retro's task names written to
// the store so a later read of the row finds it, and no reason (review.go's roundApproved).
// The approval and ancestry evidence name the PR head; the report keeps its own handoff commit.
func approvesReviewOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	row := roleRowOf(t, pool, engine, key, claim.RoleReviewer)
	row.HandoffRecord, row.HandoffVersion, row.HandoffCommit, row.Summary = "review-record", 1, "c0ffee", "approved"
	onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		pr, err := engine.store.PullRequestOnBranch(ctx, tx, key, claim.IssueBranch(key))
		if err != nil {
			return err
		}
		row.Decision = &record.ReviewDecision{State: "approved", Head: pr.HeadSHA}
		if err := engine.store.PutPhase(ctx, tx, row); err != nil {
			return err
		}
		s, err := firstScope(ctx, tx, engine, issue)
		if err != nil {
			return err
		}
		ready, err := engine.approveAttestation(ctx, tx, s, row)
		if err != nil {
			return err
		}
		if !ready {
			t.Fatal("the reviewer could not attest the current PR head")
		}
		if s.plan.TaskAttestations {
			task, _ := s.plan.TaskOf(s.walk.Task)
			if task.JoinedInputs == nil {
				task.JoinedInputs = map[string]string{}
			}
			task.JoinedInputs["head:"+task.Task] = pr.HeadSHA
			if err := engine.store.SetJoinedHeads(ctx, tx, key, issue.Generation, task.Task, pr.HeadSHA, task.JoinedInputs); err != nil {
				return err
			}
			// The pass persists the scope's join snapshot, so read the ancestry evidence into it.
			s, err = firstScope(ctx, tx, engine, issue)
			if err != nil {
				return err
			}
		}
		return engine.transition(ctx, tx, s, TriggerReviewApproved, record.TaskPlace{}, row, pr, "")
	})
}

// heldBeforeItsRetro fails unless key stands held before its retro for its children
// (record.HoldForChildren), its task held at its retro place for its children, accepted by nothing
// (record.Accepted), with no retro started; why is the step the test reads it after.
func heldBeforeItsRetro(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, why string) {
	t.Helper()
	held := issueOf(t, pool, engine, key)
	if held.Phase != phase.Held || !reflect.DeepEqual(held.Hold, &record.Hold{From: phase.Retro, Reason: record.HoldForChildren, Since: new(engine.now())}) {
		t.Fatalf("%s %s stands in %s with hold %+v, want held from retro for its children since the engine's %s", key, why, held.Phase, held.Hold, engine.now())
	}
	if record.Accepted(held) {
		t.Fatalf("%s %s reads as accepted, want it accepted by nothing while it is held before its retro", key, why)
	}
	if task := taskOf(t, pool, engine, key); task.State != record.TaskHeld || task.HoldReason != record.HoldForChildren ||
		task.Place != (record.TaskPlace{Kind: record.PlaceRetro}) {
		t.Fatalf("task a of %s %s is %s (hold reason %q) at %+v, want held at its retro for its children", key, why, task.State, task.HoldReason, task.Place)
	}
	if got := startsIn(t, pool, key, claim.RoleImplementer, phase.Retro); len(got) != 0 {
		t.Fatalf("%s %s has the retro's starts %+v, want none", key, why, got)
	}
}

// retryRefusedWith applies the architect's retry of key's hold and fails unless it is refused 409
// HELD_FOR_CHILDREN with message.
func retryRefusedWith(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, message string) {
	t.Helper()
	result := applyFacts(t, pool, engine)("retry-"+key, intake.RetryOrEscalate{Issue: key, Decision: intake.RetryDecision, Reason: "try again"})
	if want := (&intake.Refusal{Status: 409, Code: "HELD_FOR_CHILDREN", Message: message}); !reflect.DeepEqual(result.Refusal, want) {
		t.Fatalf("the retry of %s = %+v, want %+v", key, result.Refusal, want)
	}
}

// A parent whose plan has no acceptance step passes its last step while a Dispatch child of it
// that its architect filed and never released is open (dispatch://INFRA-3320 R8, record.ChildOpen):
// the child has no record, so nothing beneath the parent is in the workflow, and only the mirror of
// Dispatch shows it. A parent is accepted after its children, so the reviewer's pass holds it
// before its retro, accepted by nothing, its architect told once which child holds it, and a retry
// is refused naming it. The admission pass that releases it once Dispatch closes the child is
// admit's TestAParentHeldForAChildNeverReleasedStartsItsRetroWhenDispatchClosesIt. The child is
// filed after the review began: before it, an open child would have held the start of the review
// itself (childrenHolding).
func TestAChildNeverReleasedHoldsAParentBeforeItsRetro(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := loggedEngine()
	stepRoot(t, pool, phase.Admitted)
	reviewingWithoutAcceptance(t, pool, engine, "LEGION-208")
	seedMirrorChild(t, pool, heldParentNeverReleased, "backlog", "LEGION-208")

	approveReview(t, pool, engine)

	heldBeforeItsRetro(t, pool, engine, "LEGION-208", "after the reviewer's pass")
	want := []record.Notice{{Kind: "retro-held", Role: claim.RoleImplementer, Phase: phase.Retro, Reason: "LEGION-208 passed its last step, and Legion holds it before its retro " +
		"while these Dispatch children of it are open: LEGION-211 (backlog). " +
		"A parent is accepted after its children, a child that runs as a tree of its own included: run each one to done, releasing one that was never released. " +
		"A child of another project is not yours to release or end: it runs as the top of a tree of its own, in its own project, " +
		"once it has the legion label, and its own architect or a person moves it. " +
		"A child that runs as a tree of its own is moved by its own architect or a person. " + retroHeldStarts + " " +
		record.StatusNotTakenYet + " " + record.EndChildRule}}
	if got := noticesOf(t, pool, "LEGION-208", "retro-held"); !reflect.DeepEqual(got, want) {
		t.Fatalf("the retro-held notices = %+v, want %+v", got, want)
	}
	retryRefusedWith(t, pool, engine, "LEGION-208", "LEGION-208 waits before its retro while these Dispatch children of it are open: LEGION-211 (backlog). "+
		retroHeldStarts+" This retry changed nothing.")
}

// A hold refuses the sign-off and the close of a root whatever its code (acceptanceHold.refusal):
// each hold acceptanceHeld answers has its texts in the one table (acceptanceHolds), a refusal for
// both acts, the words naming its issues and what its retro-held notice tells the owner, a hold the
// table does not name refuses both with its own code and the issues it names rather than letting
// either through, and no hold refuses nothing.
func TestEveryAcceptanceHoldRefusesBothActs(t *testing.T) {
	t.Parallel()
	acts := []architectAct{actSignOff, actCloseRoot}
	for _, code := range []string{signOffChildInWorkflow, signOffChildOpen} {
		if _, named := acceptanceHolds[code]; !named {
			t.Errorf("the hold %s has no texts in acceptanceHolds", code)
		}
	}
	for code, texts := range acceptanceHolds {
		for _, act := range acts {
			if texts.refusals[act] == "" {
				t.Errorf("the hold %s has no refusal text for %s", code, act)
			}
		}
		if texts.holding == "" || texts.retro == "" {
			t.Errorf("the hold %s has the words %q naming its issues and %q for its retro-held notice, want both", code, texts.holding, texts.retro)
		}
	}
	unnamed := acceptanceHold{code: "SIGNOFF_A_HOLD_NOT_IN_THE_TABLE", names: "LEGION-9"}
	for _, act := range acts {
		result, refuses := unnamed.refusal(act, "LEGION-8", "")
		if !refuses || result.Refusal == nil || result.Refusal.Code != unnamed.code || !strings.Contains(result.Refusal.Message, "LEGION-9") {
			t.Errorf("%s under a hold the table does not name = %t, %+v; want it refused with %s, naming LEGION-9", act, refuses, result.Refusal, unnamed.code)
		}
	}
	if result, refuses := (acceptanceHold{}).refusal(actSignOff, "LEGION-8", ""); refuses || result.Refusal != nil {
		t.Errorf("the sign-off under no hold = %t, %+v; want it not refused", refuses, result.Refusal)
	}
}

// A sign-off's refusal over children says where a held acceptance goes back once no child is open:
// the first step of the issue's walk after the implementer's (heldAcceptanceBack,
// record.ReturnStep). Today's line keeps its words, testing; a walk of an implementer, a reviewer
// and the owner's acceptance goes back to reviewing, and one of an implementer and the owner's
// acceptance alone to accepting, the start it held, with no step named.
func TestASignOffRefusalNamesTheStepAHeldAcceptanceGoesBackTo(t *testing.T) {
	t.Parallel()
	held := acceptanceHold{code: signOffChildOpen, names: "LEGION-209 (todo)"}
	for _, tc := range []struct {
		name string
		w    Walk
		says string
	}{
		{name: "today's line", w: todaysWalk(), says: "goes back by itself to the start it held, a held acceptance as testing; otherwise sign off again."},
		{name: "implementer reviewer acceptance", w: Walk{Line: []phase.Phase{phase.Implementing, phase.Reviewing, phase.Accepting, phase.Retro, phase.Merging}},
			says: "goes back by itself to the start it held, a held acceptance as reviewing; otherwise sign off again."},
		{name: "implementer acceptance", w: Walk{Line: []phase.Phase{phase.Implementing, phase.Accepting, phase.Retro, phase.Merging}},
			says: "goes back by itself to the start it held; otherwise sign off again."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, refuses := held.refusal(actSignOff, "LEGION-208", heldAcceptanceBack(tc.w))
			if !refuses || result.Refusal == nil || !strings.Contains(result.Refusal.Message, tc.says) {
				t.Fatalf("the sign-off's refusal = %t, %+v; want it to say %q", refuses, result.Refusal, tc.says)
			}
		})
	}
}
