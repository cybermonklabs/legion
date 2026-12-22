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
// removed cross-root hold skipped the first entry and refused the second. On the line where the
// retro runs beside the merge, the approval enters the merge at its place and owes the merger's
// start and the retro beside it. The removal moves no other boundary: a review that requests
// changes returns the work to the implementer and enters no retro, on either line; a retro that
// completed stays completed, with no second run and no new start, when the task enters its merge
// and when the other root later leaves the workflow; and a real open Dispatch child of the issue
// still holds what it held, the retro's start, the sign-off and the close, naming that child and
// never the other root. TestReviewAndAttestationBoundariesWithNoOtherRoot is each case's control.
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
	runBoundaryCases(t, true)
}

// The control of the review case: the same review approval with no root on the issue's approval.
func TestReviewEntersRetroWithNoOtherRootOnItsApproval(t *testing.T) {
	t.Parallel()
	reviewEntersRetro(t, false)
}

// The control of each boundary case of TestReviewAndAttestationDoNotHoldRetroOrMerge: the same
// steps and the same assertions with no root on the issue's approval.
func TestReviewAndAttestationBoundariesWithNoOtherRoot(t *testing.T) {
	t.Parallel()
	runBoundaryCases(t, false)
}

// runBoundaryCases runs each boundary case as a subtest of t, with the other root resting on the
// ancestor's approval where otherRoot asks for it.
func runBoundaryCases(t *testing.T, otherRoot bool) {
	t.Helper()
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, otherRoot bool)
	}{
		{"review_enters_merge_beside_the_retro", reviewEntersMerge},
		{"request_for_changes_returns_on_the_retro_line", func(t *testing.T, otherRoot bool) { requestForChangesReturns(t, otherRoot, true) }},
		{"request_for_changes_returns_on_the_merge_line", func(t *testing.T, otherRoot bool) { requestForChangesReturns(t, otherRoot, false) }},
		{"completed_retro_stays_completed", completedRetroStaysCompleted},
		{"open_child_holds_the_retro_start", openChildHoldsTheRetroStart},
		{"open_child_holds_the_sign_off", openChildHoldsTheSignOff},
		{"open_child_holds_the_close", openChildHoldsTheClose},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t, otherRoot)
		})
	}
}

// ancestorAtReview records the ancestor as the root of a tree of its own on its open pull request
// #41, registers the other root on the ancestor's approval where otherRoot asks for it, and walks
// the ancestor's line `implementer reviewer`, which has no acceptance step, to its review: on the
// line where the retro runs before the merge where todaysLine asks for it (reviewingWithoutAcceptance),
// else on the line where the retro runs beside the merge, which a run's start writes today.
func ancestorAtReview(t *testing.T, otherRoot, todaysLine bool) (*pgxpool.Pool, *Engine) {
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
	if todaysLine {
		reviewingWithoutAcceptance(t, pool, engine, basisAncestor)
	} else {
		seedStepsPlan(t, pool, basisAncestor, 1, "implementer", "reviewer")
		move(t, pool, engine, basisAncestor, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, basisAncestor, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		assertWalksAt(t, pool, engine, basisAncestor, phase.Reviewing, stepPlace(2))
	}
	if otherRoot {
		assertOtherRootRestsOnTheAncestor(t, pool)
	}
	return pool, engine
}

// reviewEntersRetro approves the review of the ancestor at its review on the line where the retro
// runs before the merge (ancestorAtReview), and requires one start of the ancestor's retro.
func reviewEntersRetro(t *testing.T, otherRoot bool) {
	t.Helper()
	pool, engine := ancestorAtReview(t, otherRoot, true)

	approvesReviewOf(t, pool, engine, basisAncestor)

	assertWalksAt(t, pool, engine, basisAncestor, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
	if starts := startsIn(t, pool, basisAncestor, claim.RoleImplementer, phase.Retro); len(starts) != 1 {
		t.Fatalf("the review approval queued %d starts of %s's retro, want one: %+v", len(starts), basisAncestor, starts)
	}
	assertOtherRootStillImplementing(t, pool, otherRoot)
}

// reviewEntersMerge approves the review of the ancestor at its review on the line where the retro
// runs beside the merge: the ancestor enters its merge at its place, and the approval owes the
// merger's one start and the retro beside the merge (assertMergerBesideTheRetro).
func reviewEntersMerge(t *testing.T, otherRoot bool) {
	t.Helper()
	pool, engine := ancestorAtReview(t, otherRoot, false)
	mark := lastOutboxID(t, pool)

	approvesReviewOf(t, pool, engine, basisAncestor)

	assertWalksAt(t, pool, engine, basisAncestor, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
	assertMergerBesideTheRetro(t, pool, basisAncestor, 1, mark)
	assertOtherRootStillImplementing(t, pool, otherRoot)
}

// requestForChangesReturns ends the ancestor's review, on the line todaysLine names
// (ancestorAtReview), with a request for changes: the work returns to the implementer's step, one
// return counted, with the implementer's one start of implementing, and no retro of any kind starts.
func requestForChangesReturns(t *testing.T, otherRoot, todaysLine bool) {
	t.Helper()
	pool, engine := ancestorAtReview(t, otherRoot, todaysLine)
	mark := lastOutboxID(t, pool)

	reviewRequestsChanges(t, pool, engine, basisAncestor)

	assertWalksAt(t, pool, engine, basisAncestor, phase.Implementing, stepPlace(1))
	if counts := taskOf(t, pool, engine, basisAncestor).Counts; counts.Pass != 1 {
		t.Fatalf("the ancestor's task counts %+v after the request for changes, want one return", counts)
	}
	if starts := phaseStartsOf(supervisesSince(t, pool, basisAncestor, mark), phase.Implementing); len(starts) != 1 || starts[0].Role != claim.RoleImplementer {
		t.Fatalf("the request for changes queued the starts of implementing %+v, want the implementer's one", starts)
	}
	assertNoRetroQueued(t, pool, basisAncestor, mark)
	if rows, open := retroRunsOf(t, pool, basisAncestor); rows != 0 || open != 0 {
		t.Fatalf("the ancestor holds %d runs of its retro, %d open, after the request for changes; want none", rows, open)
	}
	assertOtherRootStillImplementing(t, pool, otherRoot)
}

// completedRetroStaysCompleted approves the ancestor's review on the line where the retro runs
// before the merge and completes its retro: the ancestor enters its merge at its place with the
// merger's one start, its one run of the retro ended, and no new start of a retro. Where the other
// root rests on the ancestor's approval, that root then leaves the workflow, done, and the ancestor
// stays in its merge: no start of any kind, and the retro's one run still ended.
func completedRetroStaysCompleted(t *testing.T, otherRoot bool) {
	t.Helper()
	pool, engine := ancestorAtReview(t, otherRoot, true)
	approvesReviewOf(t, pool, engine, basisAncestor)
	assertWalksAt(t, pool, engine, basisAncestor, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
	if starts := startsIn(t, pool, basisAncestor, claim.RoleImplementer, phase.Retro); len(starts) != 1 {
		t.Fatalf("the review approval queued %d starts of %s's retro, want one: %+v", len(starts), basisAncestor, starts)
	}
	merge := record.TaskPlace{Kind: record.PlaceMerge}
	mark := lastOutboxID(t, pool)

	move(t, pool, engine, basisAncestor, TriggerRetroCompleted, record.TaskPlace{}, record.PhaseRow{})

	assertWalksAt(t, pool, engine, basisAncestor, phase.Merging, merge)
	if mergers := phaseStartsOf(supervisesSince(t, pool, basisAncestor, mark), phase.Merging); len(mergers) != 1 || mergers[0].Role != claim.RoleMerger {
		t.Fatalf("the retro's completion queued the starts of the merge %+v, want the merger's one", mergers)
	}
	assertNoRetroQueued(t, pool, basisAncestor, mark)
	assertRetroRanOnce(t, pool)
	if !otherRoot {
		return
	}

	left := lastOutboxID(t, pool)
	closeIssue(t, pool, engine, gatedRoot, "", "done", 20)

	assertWalksAt(t, pool, engine, basisAncestor, phase.Merging, merge)
	if got := supervisesSince(t, pool, basisAncestor, left); len(got) != 0 {
		t.Fatalf("the other root's leave queued %+v for the ancestor, want nothing: it held nothing of the ancestor's", got)
	}
	assertNoRetroQueued(t, pool, basisAncestor, left)
	assertRetroRanOnce(t, pool)
}

// openChildHoldsTheRetroStart approves the ancestor's review, its plan the project's default and a
// Dispatch child of it never released and open in backlog: the approval saves the retro's start
// for that child alone, its reason naming the child and never the other root, and starts nothing.
// A reconcile while the child is open starts nothing; the child's done releases one start of the
// retro.
func openChildHoldsTheRetroStart(t *testing.T, otherRoot bool) {
	t.Helper()
	pool, engine := ancestorAtReview(t, otherRoot, true)
	useDefaultPlanSource(t, pool, basisAncestor, 1)
	seedMirrorChild(t, pool, restingNeverLet, "backlog", basisAncestor)

	approvesReviewOf(t, pool, engine, basisAncestor)

	retro := record.TaskPlace{Kind: record.PlaceRetro}
	wait := assertTerminalChildrenWait(t, pool, engine, basisAncestor, phase.Retro, retro, restingNeverLet)
	if !strings.Contains(wait.Reason, restingNeverLet+" (backlog)") || strings.Contains(wait.Reason, gatedRoot) {
		t.Fatalf("the saved reason %q, want it to name %s (backlog) and never %s", wait.Reason, restingNeverLet, gatedRoot)
	}
	if starts := startsIn(t, pool, basisAncestor, claim.RoleImplementer, phase.Retro); len(starts) != 0 {
		t.Fatalf("the open child allowed the retro's starts %+v, want none", starts)
	}
	if reconcileTerminalChildrenWait(t, pool, engine, basisAncestor) {
		t.Fatal("the retro started while the child was still open")
	}

	closeIssue(t, pool, engine, restingNeverLet, basisAncestor, "done", 2)
	if !reconcileTerminalChildrenWait(t, pool, engine, basisAncestor) {
		t.Fatal("the child's done did not release the saved retro")
	}
	assertWalksAt(t, pool, engine, basisAncestor, phase.Retro, retro)
	if starts := startsIn(t, pool, basisAncestor, claim.RoleImplementer, phase.Retro); len(starts) != 1 {
		t.Fatalf("the release queued the retro's starts %+v, want one", starts)
	}
	assertOtherRootStillImplementing(t, pool, otherRoot)
}

// openChildHoldsTheSignOff signs off the ancestor in accepting while a Dispatch child of it, never
// released, is in progress: the sign-off is refused SIGNOFF_CHILD_OPEN, naming the child and never
// the other root, and moves nothing. Once Dispatch shows the child done the sign-off is accepted
// and starts the retro once (assertBasisSignOffStartsRetro).
func openChildHoldsTheSignOff(t *testing.T, otherRoot bool) {
	t.Helper()
	var basis *record.GateBasis
	if otherRoot {
		basis = approvedBasis()
	}
	pool, engine := seedBasisSignOff(t, phase.Accepting, basis)
	if otherRoot {
		assertOtherRootRestsOnTheAncestor(t, pool)
	}
	seedMirrorChild(t, pool, restingNeverLet, "in_progress", basisAncestor)

	held := applyFactsRaw(t, pool, engine)("signoff-held", rootsSignOff(t, pool, engine, basisAncestor))
	if message := refusedWith(t, held, signOffChildOpen, restingNeverLet); strings.Contains(message, gatedRoot) {
		t.Fatalf("the refusal %q names %s, which is no child of the ancestor", message, gatedRoot)
	}
	if got := phaseOf(t, pool, basisAncestor); got != phase.Accepting {
		t.Fatalf("the ancestor after the refused sign-off = %s; want it still accepting", got)
	}
	if starts := superviseRowsOf(t, pool, basisAncestor, "start"); len(starts) != 0 {
		t.Fatalf("the refused sign-off queued starts: %+v", starts)
	}

	mirrorChild(t, pool, restingNeverLet, basisAncestor, "done", 2)
	assertBasisSignOffStartsRetro(t, pool, engine)
	assertOtherRootStillImplementing(t, pool, otherRoot)
}

// openChildHoldsTheClose closes the ancestor's tree (close_root) while a Dispatch child of it,
// never released, is in backlog: the close is refused SIGNOFF_CHILD_OPEN, naming the child and
// never the other root, and the ancestor stays admitted. Once Dispatch shows the child in icebox
// the close is accepted and the ancestor is done.
func openChildHoldsTheClose(t *testing.T, otherRoot bool) {
	t.Helper()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	seedIssue(t, pool, record.Issue{Key: basisAncestor, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: basisAncestor, Project: "LEGION", Title: "ancestor", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "T",
		HandedOver: true, LastDispatchSeq: 1})
	seedTreeLifecycle(t, pool, basisAncestor)
	if otherRoot {
		registerResting(t, pool, applyFacts(t, pool, engine))
		assertOtherRootRestsOnTheAncestor(t, pool)
	}
	seedMirrorChild(t, pool, restingNeverLet, "backlog", basisAncestor)

	message := refusedWith(t, closeRootNow(t, pool, "close-held-by-a-child", basisAncestor), signOffChildOpen, restingNeverLet+" (backlog)")
	if strings.Contains(message, gatedRoot) {
		t.Fatalf("the refusal %q names %s, which is no child of the ancestor", message, gatedRoot)
	}
	if got := phaseOf(t, pool, basisAncestor); got != phase.Admitted {
		t.Fatalf("the ancestor after the refused close = %s; want it still admitted", got)
	}

	mirrorChild(t, pool, restingNeverLet, basisAncestor, "icebox", 2)
	if result := closeRootNow(t, pool, "close-accepted", basisAncestor); result.Refusal != nil {
		t.Fatalf("the close once the child is in icebox = %+v, want it accepted", result.Refusal)
	}
	if got := phaseOf(t, pool, basisAncestor); got != phase.Done {
		t.Fatalf("the ancestor after the close = %s, want done", got)
	}
}

// assertOtherRootStillImplementing fails, where otherRoot says the other root was registered,
// unless that root still stands in implementing, at work on its own tree.
func assertOtherRootStillImplementing(t *testing.T, pool *pgxpool.Pool, otherRoot bool) {
	t.Helper()
	if !otherRoot {
		return
	}
	if got := phaseOf(t, pool, gatedRoot); got != phase.Implementing {
		t.Fatalf("the other root %s moved to %s; want it still implementing", gatedRoot, got)
	}
}

// retroRunsOf is how many runs of its retro step_starts holds for key's run 1, and how many of
// them are open.
func retroRunsOf(t *testing.T, pool *pgxpool.Pool, key string) (rows, open int) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `select count(*), count(*) filter (where run = 'open')
		from step_starts where issue = $1 and generation = 1 and kind = 'retro'`, key).Scan(&rows, &open); err != nil {
		t.Fatalf("read the retro runs of %s: %v", key, err)
	}
	return rows, open
}

// assertRetroRanOnce fails unless the ancestor's run holds exactly one run of its retro, ended.
func assertRetroRanOnce(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if rows, open := retroRunsOf(t, pool, basisAncestor); rows != 1 || open != 0 {
		t.Fatalf("the ancestor holds %d runs of its retro, %d open; want its one run, ended", rows, open)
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
