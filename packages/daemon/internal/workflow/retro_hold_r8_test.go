package workflow

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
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

// reviewingWithoutAcceptance puts the custom line `implementer reviewer` at its review on the
// line where the retro runs before the merge. Its caller chooses the plan source and child setup.
func reviewingWithoutAcceptance(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	seedStepsPlan(t, pool, key, 1, "implementer", "reviewer")
	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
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
			evidence, err := engine.store.Attestations(ctx, tx, key, issue.Generation)
			if err != nil {
				return err
			}
			inputs, ready := s.plan.ReadInputs(task.Task, evidence)
			if !ready {
				t.Fatal("the task's inputs are not ready for the read the test writes")
			}
			// A read of the PR head that found every input the task carries, and the inputs it compared.
			task.JoinedInputs[record.HeadReadKey(task.Task)] = pr.HeadSHA
			task.JoinedInputs[record.ReadInputsKey(task.Task)] = record.ReadInputsDigest(inputs)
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

// A parent can enter retro after its own review passes even when another tree is waiting on its
// approval request. The acceptance still ends that pending basis and tells the waiting root.
func TestReviewStartsRetroWithoutWaitingForAPendingBasis(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := gatedStepEngine(config.DesignGateRootIssues, nil)
	seedIssue(t, pool, record.Issue{Key: basisAncestor, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: basisAncestor, Project: "LEGION", Title: "ancestor", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "T", LastDispatchSeq: 1})
	seedTreeLifecycle(t, pool, basisAncestor)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: basisAncestor, Repo: "sjawhar/legion", Number: 41,
		Branch: "legion/" + basisAncestor, HeadSHA: "head", Failing: []string{}})
	reviewingWithoutAcceptance(t, pool, engine, basisAncestor)
	// R, a view on P, admitted in its own tree as seedGatedTree records it, its spec step waiting
	// on P's approval request.
	seedIssue(t, pool, record.Issue{Key: gatedRoot, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: gatedRoot, Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U",
		HandedOver: true, LastDispatchSeq: 1, ViewOf: basisAncestor})
	seedSlot(t, pool, record.Slot{Issue: gatedRoot, Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
	seedTreeLifecycle(t, pool, gatedRoot)
	seedArchitectClaim(t, pool, gatedRoot)
	waiting := pendingBasis()
	waiting.RegisteredAt = basisEngineNow
	seedGate(t, pool, record.PendOnBasis(record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 4}, *waiting, "ask-100"))

	approvesReviewOf(t, pool, engine, basisAncestor)

	assertWalksAt(t, pool, engine, basisAncestor, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
	if starts := startsIn(t, pool, basisAncestor, claim.RoleImplementer, phase.Retro); len(starts) != 1 {
		t.Fatalf("the review wrote %d starts of P's retro, want one", len(starts))
	}
	if gate := gatesOf(t, pool, gatedRoot)[record.DesignStepSpec]; record.GateOpen(gate) || gate.Basis != nil {
		t.Fatalf("R's spec step after P's acceptance = %#v, want its wait ended without opening the gate", gate)
	}
	if ended := noticesOfKind(t, pool, gatedRoot, "basis-ended"); len(ended) != 1 {
		t.Fatalf("R got %+v, want one basis-ended notice", ended)
	}
	if got := noticesOf(t, pool, basisAncestor, "retro-held"); len(got) != 0 {
		t.Fatalf("P got obsolete retro-held notices: %+v", got)
	}
}

// An open Dispatch child with no daemon issue row still defers the default task's retro.
// Retrying work cannot start it; admission releases the saved start after the child closes.
func TestAChildNeverReleasedHoldsAParentBeforeItsRetro(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := loggedEngine()
	stepRoot(t, pool, phase.Admitted)
	reviewingWithoutAcceptance(t, pool, engine, "LEGION-208")
	useDefaultPlanSource(t, pool, "LEGION-208", 1)
	seedMirrorChild(t, pool, heldParentNeverReleased, "backlog", "LEGION-208")

	approveReview(t, pool, engine)

	key := "LEGION-208"
	place := record.TaskPlace{Kind: record.PlaceRetro}
	wait := assertTerminalChildrenWait(t, pool, engine, key, phase.Retro, place, heldParentNeverReleased)
	if !strings.Contains(wait.Reason, "LEGION-211 (backlog)") {
		t.Fatalf("the saved reason %q does not name the unreleased child and its Dispatch status", wait.Reason)
	}
	assertTerminalWaitNotice(t, pool, key, phase.Reviewing, "holding the start of retro", "LEGION-211 (backlog)")
	if result := applyFacts(t, pool, engine)("retry", intake.RestartPhase{Issue: key, Role: claim.RoleImplementer}); result.Refusal == nil ||
		result.Refusal.Code != "PHASE_NOT_RESTARTED" {
		t.Fatalf("retry of a saved start = %+v, want PHASE_NOT_RESTARTED: the saved retro has no run to restart", result.Refusal)
	}
	if after := assertTerminalChildrenWait(t, pool, engine, key, phase.Retro, place, heldParentNeverReleased); !sameChildrenWait(after, wait) {
		t.Fatalf("retry changed the saved retro from %+v to %+v", wait, after)
	}
	if reconcileTerminalChildrenWait(t, pool, engine, key) {
		t.Fatal("the retro started while the unreleased child was still open")
	}
	if starts := startsIn(t, pool, key, claim.RoleImplementer, phase.Retro); len(starts) != 0 {
		t.Fatalf("the open child allowed %+v, want no retro start", starts)
	}

	closeIssue(t, pool, engine, heldParentNeverReleased, key, "done", 2)
	if !reconcileTerminalChildrenWait(t, pool, engine, key) || reconcileTerminalChildrenWait(t, pool, engine, key) {
		t.Fatal("closing the unreleased child must release the saved retro on the first reconciliation alone")
	}
	assertWalksAt(t, pool, engine, key, phase.Retro, place)
	if starts := startsIn(t, pool, key, claim.RoleImplementer, phase.Retro); len(starts) != 1 {
		t.Fatalf("reconciliation queued %+v, want one retro start", starts)
	}
}
