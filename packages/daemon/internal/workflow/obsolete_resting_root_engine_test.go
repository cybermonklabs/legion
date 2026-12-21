package workflow

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestRestingRootDoesNotHoldAnApprovedTask(t *testing.T) {
	t.Parallel()
	pool, engine := seedBasisSignOff(t, phase.Accepting, approvedBasis())

	assertBasisSignOffStartsRetro(t, pool, engine)
	if got := phaseOf(t, pool, gatedRoot); got != phase.Implementing {
		t.Fatalf("the other root %s moved to %s; want it still implementing", gatedRoot, got)
	}
}

func TestRootSignOffStartsRetroWithoutCrossRootBasis(t *testing.T) {
	t.Parallel()
	pool, engine := seedBasisSignOff(t, phase.Accepting, nil)

	assertBasisSignOffStartsRetro(t, pool, engine)
}

func TestRootSignOffStillRefusesAnOpenChild(t *testing.T) {
	t.Parallel()
	pool, engine := seedBasisSignOff(t, phase.Accepting, nil)
	seedMirrorChild(t, pool, gatedRoot, "in_progress", basisAncestor)

	assertBasisSignOffRefused(t, pool, engine, "SIGNOFF_CHILD_OPEN", gatedRoot, phase.Accepting)
}

func TestRootSignOffStillRefusesAPendingReview(t *testing.T) {
	t.Parallel()
	pool, engine := seedBasisSignOff(t, phase.Reviewing, nil)

	assertBasisSignOffRefused(t, pool, engine, "SIGNOFF_OUTSIDE_ACCEPTING", "reviewing", phase.Reviewing)
}

// A root of another tree whose design-gate step rests on this issue's approval, registered through
// the register_gate event and still in the workflow, is no input of this issue's own work. The
// reviewer's approval of a task whose last step is the review enters its retro, and the attestation
// settle the owner's sign-off runs enters the retro of a task whose last step is the acceptance:
// each owes the retro exactly one start, and the other root stays at work on its own tree. The
// removed cross-root hold skipped the first entry and refused the second.
func TestReviewAndAttestationDoNotHoldRetroOrMerge(t *testing.T) {
	t.Parallel()
	t.Run("review_enters_retro", func(t *testing.T) {
		t.Parallel()
		reviewEntersRetro(t, true)
	})
	t.Run("attestation_settle_enters_retro", func(t *testing.T) {
		t.Parallel()
		pool, engine := seedBasisSignOff(t, phase.Accepting, approvedBasis())
		assertOtherRootRestsOnTheAncestor(t, pool)
		assertBasisSignOffStartsRetro(t, pool, engine)
	})
}

// The control of the review case: the same review approval with no root on the issue's approval.
func TestReviewEntersRetroWithNoOtherRootOnItsApproval(t *testing.T) {
	t.Parallel()
	reviewEntersRetro(t, false)
}

// reviewEntersRetro walks the ancestor's line `implementer reviewer`, which has no acceptance step,
// to its review, registers the other root on the ancestor's approval where otherRoot asks for it,
// approves the review and requires one start of the ancestor's retro.
func reviewEntersRetro(t *testing.T, otherRoot bool) {
	t.Helper()
	pool := migratedPool(t)
	engine := gatedStepEngine(config.DesignGateRootIssues, nil)
	seedIssue(t, pool, record.Issue{Key: basisAncestor, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: basisAncestor, Project: "LEGION", Title: "ancestor", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "T", LastDispatchSeq: 1})
	seedTreeLifecycle(t, pool, basisAncestor)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: basisAncestor, Repo: "sjawhar/legion", Number: 41,
		Branch: "legion/" + basisAncestor, HeadSHA: "head", Failing: []string{}})
	if otherRoot {
		registerResting(t, pool, applyFacts(t, pool, engine))
	}
	reviewingWithoutAcceptance(t, pool, engine, basisAncestor)
	if otherRoot {
		assertOtherRootRestsOnTheAncestor(t, pool)
	}

	approvesReviewOf(t, pool, engine, basisAncestor)

	assertWalksAt(t, pool, engine, basisAncestor, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
	if starts := startsIn(t, pool, basisAncestor, claim.RoleImplementer, phase.Retro); len(starts) != 1 {
		t.Fatalf("the review approval queued %d starts of %s's retro, want one: %+v", len(starts), basisAncestor, starts)
	}
	if otherRoot {
		if got := phaseOf(t, pool, gatedRoot); got != phase.Implementing {
			t.Fatalf("the other root %s moved to %s; want it still implementing", gatedRoot, got)
		}
	}
}

// assertOtherRootRestsOnTheAncestor fails unless every gate resting on the ancestor's approval is
// the other root's, and that root is in the workflow on a tree of its own with no parent: it is
// neither a member nor a child of the ancestor.
func assertOtherRootRestsOnTheAncestor(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	var gates []record.DesignGate
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		gates, err = record.NewStore().GatesRestingOn(t.Context(), tx, basisAncestor)
		return err
	})
	if len(gates) == 0 {
		t.Fatalf("no gate rests on the approval of %s: the fixture registered none", basisAncestor)
	}
	for _, gate := range gates {
		if gate.Issue != gatedRoot {
			t.Fatalf("the gates resting on %s = %+v; want %s's alone", basisAncestor, gates, gatedRoot)
		}
	}
	other := issueRecord(t, pool, gatedRoot)
	if other == nil || !record.InWorkflow(*other) || other.Tree != gatedRoot || other.Parent != nil {
		t.Fatalf("the other root = %+v; want it in the workflow on a tree of its own, with no parent", other)
	}
}

func seedBasisSignOff(t *testing.T, at phase.Phase, basis *record.GateBasis) (*pgxpool.Pool, *Engine) {
	t.Helper()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	seedAt(t, pool, record.Issue{Key: basisAncestor, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: basisAncestor, Project: "LEGION", Title: "ancestor", Phase: at, Generation: 1, Status: "needs_review", Rank: "T",
		HandedOver: true, LastDispatchSeq: 1}, at)
	seedTreeLifecycle(t, pool, basisAncestor)
	seedArchitectClaim(t, pool, basisAncestor)
	approval := approvedBasis()
	seedGate(t, pool, record.DesignGate{Issue: basisAncestor, ArtifactID: approval.ArtifactID, LatestVersion: approval.Version,
		ApprovedVersion: new(approval.Version), ApprovedMark: approval.Approval})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: basisAncestor, Repo: "sjawhar/legion", Number: 41,
		Branch: "legion/" + basisAncestor, HeadSHA: "head", CheckedHead: "head", CheckRuns: []record.AttemptRun{{Name: acceptingCheck, ID: 1}}, Failing: []string{}})
	seedPhase(t, pool, record.PhaseRow{Issue: basisAncestor, Role: claim.RoleImplementer, Claim: "implement-claim", HandoffCommit: "implement-1"})
	if at == phase.Accepting {
		seedPhase(t, pool, record.PhaseRow{Issue: basisAncestor, Role: claim.RoleReviewer, Claim: "review-claim", HandoffRecord: "review-1", HandoffVersion: 1,
			Summary: "reviewed", Decision: &record.ReviewDecision{State: "approved", Head: "head"}})
	}

	seedGatedTree(t, pool)
	registration := onBasis(basis, 6)
	if basis == nil {
		registration.Basis, registration.ViewOf, registration.RequestAsk = nil, "", ""
		registration.ApprovedVersion = registration.Version
		registration.ApprovedMark = record.EventMark{Seq: 5, At: basisApprovedAt}
		registration.ReviewedBy = basisPerson
	}
	mustTake(t, "register the other root's spec", applyFactsRaw(t, pool, engine)("register-other-root", registration))
	gate := gatesOf(t, pool, gatedRoot)[record.DesignStepSpec]
	if !record.GateOpen(gate) || gate.OnBasis() != (basis != nil) || (basis != nil && gate.Basis.Issue != basisAncestor) {
		t.Fatalf("the other root's gate = %+v; want open, on the ancestor's basis: %t", gate, basis != nil)
	}
	other := issueRecord(t, pool, gatedRoot)
	if other == nil || other.Tree != gatedRoot || other.Parent != nil {
		t.Fatalf("the other root = %+v; want its own tree, with no parent in the daemon record", other)
	}
	other.Phase, other.Status = phase.Implementing, "in_progress"
	seedAt(t, pool, *other, phase.Implementing)
	return pool, engine
}

func assertBasisSignOffStartsRetro(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	fact := rootsSignOff(t, pool, engine, basisAncestor)
	apply := applyFactsRaw(t, pool, engine)
	if got := superviseRowsOf(t, pool, basisAncestor, "start"); len(got) != 0 {
		t.Fatalf("the ancestor already has starts before sign-off: %+v", got)
	}
	mustTake(t, "sign off the ancestor", apply("signoff", fact))
	if got := phaseOf(t, pool, basisAncestor); got != phase.Retro {
		t.Fatalf("the ancestor after sign-off = %s; want retro", got)
	}
	start := onlyBasisSignOffStart(t, pool)
	if retry := apply("signoff", fact); !retry.Duplicate || retry.Refusal != nil {
		t.Fatalf("replay of the accepted sign-off = %+v; want a duplicate", retry)
	}
	if got := onlyBasisSignOffStart(t, pool); got.Entry != start.Entry {
		t.Fatalf("sign-off replay replaced retro entry %d with %d", start.Entry, got.Entry)
	}
}

func onlyBasisSignOffStart(t *testing.T, pool *pgxpool.Pool) record.SuperviseRequest {
	t.Helper()
	starts := superviseRowsOf(t, pool, basisAncestor, "start")
	if len(starts) != 1 {
		t.Fatalf("the ancestor's starts = %+v; want exactly one", starts)
	}
	start := starts[0]
	if start.Tree != basisAncestor || start.PlanTask != "default" || start.Role != claim.RoleImplementer ||
		start.Phase != phase.Retro || start.Generation != 1 || start.Entry <= 0 {
		t.Fatalf("the ancestor's start = %+v; want its generation 1 implementer on a numbered retro entry of the default task", start)
	}
	var runs, matching int
	if err := pool.QueryRow(t.Context(), `select count(*),
		count(*) filter (where run = 'open' and starts = 1 and entry = $2 and task = 'default' and role = 'implementer')
		from step_starts where issue = $1 and generation = 1 and kind = 'retro'`, basisAncestor, start.Entry).Scan(&runs, &matching); err != nil {
		t.Fatalf("read the ancestor's retro runs: %v", err)
	}
	if runs != 1 || matching != 1 {
		t.Fatalf("the ancestor has %d retro runs, %d matching queued entry %d; want one matching run", runs, matching, start.Entry)
	}
	return start
}

func assertBasisSignOffRefused(t *testing.T, pool *pgxpool.Pool, engine *Engine, code, named string, at phase.Phase) {
	t.Helper()
	fact := rootsSignOff(t, pool, engine, basisAncestor)
	got := applyFactsRaw(t, pool, engine)("signoff", fact)
	if got.Refusal == nil || got.Refusal.Status != 409 || got.Refusal.Code != code || !strings.Contains(got.Refusal.Message, named) {
		t.Fatalf("sign-off refusal = %+v; want 409 %s naming %q", got.Refusal, code, named)
	}
	if got := phaseOf(t, pool, basisAncestor); got != at {
		t.Fatalf("the ancestor after refused sign-off = %s; want it still at %s", got, at)
	}
	if starts := superviseRowsOf(t, pool, basisAncestor, "start"); len(starts) != 0 {
		t.Fatalf("refused sign-off queued starts: %+v", starts)
	}
}
