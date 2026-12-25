package workflow

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestRootSignOffStartsRetroWithoutCrossRootBasis(t *testing.T) {
	t.Parallel()
	pool, engine := seedRootSignOff(t, phase.Accepting)

	assertRootSignOffStartsRetro(t, pool, engine)
}

func TestRootSignOffStillRefusesAnOpenChild(t *testing.T) {
	t.Parallel()
	pool, engine := seedRootSignOff(t, phase.Accepting)
	seedMirrorChild(t, pool, restingOpenChild, "in_progress", restingParent)

	assertRootSignOffRefused(t, pool, engine, "SIGNOFF_CHILD_OPEN", restingOpenChild, phase.Accepting)
}

func TestRootSignOffStillRefusesAPendingReview(t *testing.T) {
	t.Parallel()
	pool, engine := seedRootSignOff(t, phase.Reviewing)

	assertRootSignOffRefused(t, pool, engine, "SIGNOFF_OUTSIDE_ACCEPTING", "reviewing", phase.Reviewing)
}

func TestReviewEntersRetroWithNoOtherRootOnItsApproval(t *testing.T) {
	t.Parallel()
	reviewEntersRetro(t)
}

func TestReviewAndAttestationBoundariesWithNoOtherRoot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"review_enters_merge_beside_the_retro", reviewEntersMerge},
		{"request_for_changes_returns_on_the_retro_line", func(t *testing.T) { requestForChangesReturns(t, true) }},
		{"request_for_changes_returns_on_the_merge_line", func(t *testing.T) { requestForChangesReturns(t, false) }},
		{"completed_retro_stays_completed", completedRetroStaysCompleted},
		{"open_child_does_not_hold_the_retro_start", openChildDoesNotHoldTheRetroStart},
		{"open_child_holds_the_sign_off", openChildHoldsTheSignOff},
		{"open_child_holds_the_close", openChildHoldsTheClose},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t)
		})
	}
}

func ancestorAtReview(t *testing.T, todaysLine bool) (*pgxpool.Pool, *Engine) {
	t.Helper()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	seedIssue(t, pool, record.Issue{Key: restingParent, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: restingParent, Project: "LEGION", Title: "ancestor", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "T", LastDispatchSeq: 1})
	seedTreeLifecycle(t, pool, restingParent)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: restingParent, Repo: "sjawhar/legion", Number: 41,
		Branch: "legion/" + restingParent, HeadSHA: "head", Failing: []string{}})
	if todaysLine {
		reviewingWithoutAcceptance(t, pool, engine, restingParent)
	} else {
		seedStepsPlan(t, pool, restingParent, 1, "implementer", "reviewer")
		move(t, pool, engine, restingParent, TriggerFirstPhase, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, restingParent, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		assertWalksAt(t, pool, engine, restingParent, phase.Reviewing, stepPlace(2))
	}
	return pool, engine
}

func reviewEntersRetro(t *testing.T) {
	t.Helper()
	pool, engine := ancestorAtReview(t, true)

	approvesReviewOf(t, pool, engine, restingParent)

	assertWalksAt(t, pool, engine, restingParent, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
	if starts := startsIn(t, pool, restingParent, claim.RoleImplementer, phase.Retro); len(starts) != 1 {
		t.Fatalf("the review approval queued %d starts of %s's retro, want one: %+v", len(starts), restingParent, starts)
	}
}

func reviewEntersMerge(t *testing.T) {
	t.Helper()
	pool, engine := ancestorAtReview(t, false)
	mark := lastOutboxID(t, pool)

	approvesReviewOf(t, pool, engine, restingParent)

	assertWalksAt(t, pool, engine, restingParent, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
	assertMergerBesideTheRetro(t, pool, restingParent, 1, mark)
}

func requestForChangesReturns(t *testing.T, todaysLine bool) {
	t.Helper()
	pool, engine := ancestorAtReview(t, todaysLine)
	mark := lastOutboxID(t, pool)

	reviewRequestsChanges(t, pool, engine, restingParent)

	assertWalksAt(t, pool, engine, restingParent, phase.Implementing, stepPlace(1))
	if counts := taskOf(t, pool, engine, restingParent).Counts; counts.Pass != 1 {
		t.Fatalf("the ancestor's task counts %+v after the request for changes, want one return", counts)
	}
	if starts := phaseStartsOf(supervisesSince(t, pool, restingParent, mark), phase.Implementing); len(starts) != 1 || starts[0].Role != claim.RoleImplementer {
		t.Fatalf("the request for changes queued the starts of implementing %+v, want the implementer's one", starts)
	}
	assertNoRetroQueued(t, pool, restingParent, mark)
	if rows, open := retroRunsOf(t, pool, restingParent); rows != 0 || open != 0 {
		t.Fatalf("the ancestor holds %d runs of its retro, %d open, after the request for changes; want none", rows, open)
	}
}

func completedRetroStaysCompleted(t *testing.T) {
	t.Helper()
	pool, engine := ancestorAtReview(t, true)
	approvesReviewOf(t, pool, engine, restingParent)
	assertWalksAt(t, pool, engine, restingParent, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
	if starts := startsIn(t, pool, restingParent, claim.RoleImplementer, phase.Retro); len(starts) != 1 {
		t.Fatalf("the review approval queued %d starts of %s's retro, want one: %+v", len(starts), restingParent, starts)
	}
	merge := record.TaskPlace{Kind: record.PlaceMerge}
	mark := lastOutboxID(t, pool)

	move(t, pool, engine, restingParent, TriggerRetroCompleted, record.TaskPlace{}, record.PhaseRow{})

	assertWalksAt(t, pool, engine, restingParent, phase.Merging, merge)
	if mergers := phaseStartsOf(supervisesSince(t, pool, restingParent, mark), phase.Merging); len(mergers) != 1 || mergers[0].Role != claim.RoleMerger {
		t.Fatalf("the retro's completion queued the starts of the merge %+v, want the merger's one", mergers)
	}
	assertNoRetroQueued(t, pool, restingParent, mark)
	assertRetroRanOnce(t, pool)
}

func openChildDoesNotHoldTheRetroStart(t *testing.T) {
	t.Helper()
	pool, engine := ancestorAtReview(t, true)
	seedMirrorChild(t, pool, restingNeverLet, "backlog", restingParent)

	approvesReviewOf(t, pool, engine, restingParent)

	assertWalksAt(t, pool, engine, restingParent, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
	if starts := startsIn(t, pool, restingParent, claim.RoleImplementer, phase.Retro); len(starts) != 1 {
		t.Fatalf("the approval queued the retro's starts %+v, want one while the child is open", starts)
	}
}

func openChildHoldsTheSignOff(t *testing.T) {
	t.Helper()
	pool, engine := seedRootSignOff(t, phase.Accepting)
	seedMirrorChild(t, pool, restingNeverLet, "in_progress", restingParent)

	held := applyFactsRaw(t, pool, engine)("signoff-held", rootsSignOff(t, pool, engine, restingParent))
	refusedWith(t, held, signOffChildOpen, restingNeverLet)
	if got := phaseOf(t, pool, restingParent); got != phase.Accepting {
		t.Fatalf("the ancestor after the refused sign-off = %s; want it still accepting", got)
	}
	if starts := superviseRowsOf(t, pool, restingParent, "start"); len(starts) != 0 {
		t.Fatalf("the refused sign-off queued starts: %+v", starts)
	}

	mirrorChild(t, pool, restingNeverLet, restingParent, "done", 2)
	assertRootSignOffStartsRetro(t, pool, engine)
}

func openChildHoldsTheClose(t *testing.T) {
	t.Helper()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: restingParent, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: restingParent, Project: "LEGION", Title: "ancestor", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "T",
		HandedOver: true, LastDispatchSeq: 1})
	seedTreeLifecycle(t, pool, restingParent)
	seedMirrorChild(t, pool, restingNeverLet, "backlog", restingParent)

	refusedWith(t, closeRootNow(t, pool, "close-held-by-a-child", restingParent), signOffChildOpen, restingNeverLet+" (backlog)")
	if got := phaseOf(t, pool, restingParent); got != phase.Admitted {
		t.Fatalf("the ancestor after the refused close = %s; want it still admitted", got)
	}

	mirrorChild(t, pool, restingNeverLet, restingParent, "icebox", 2)
	if result := closeRootNow(t, pool, "close-accepted", restingParent); result.Refusal != nil {
		t.Fatalf("the close once the child is in icebox = %+v, want it accepted", result.Refusal)
	}
	if got := phaseOf(t, pool, restingParent); got != phase.Done {
		t.Fatalf("the ancestor after the close = %s, want done", got)
	}
}

func retroRunsOf(t *testing.T, pool *pgxpool.Pool, key string) (rows, open int) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `select count(*), count(*) filter (where run = 'open')
		from step_starts where issue = $1 and generation = 1 and kind = 'retro'`, key).Scan(&rows, &open); err != nil {
		t.Fatalf("read the retro runs of %s: %v", key, err)
	}
	return rows, open
}

func assertRetroRanOnce(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if rows, open := retroRunsOf(t, pool, restingParent); rows != 1 || open != 0 {
		t.Fatalf("the ancestor holds %d runs of its retro, %d open; want its one run, ended", rows, open)
	}
}

func seedRootSignOff(t *testing.T, at phase.Phase) (*pgxpool.Pool, *Engine) {
	t.Helper()
	pool := migratedPool(t)
	engine := testEngine(nil)
	seedAt(t, pool, record.Issue{Key: restingParent, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: restingParent, Project: "LEGION", Title: "ancestor", Phase: at, Generation: 1, Status: "needs_review", Rank: "T",
		HandedOver: true, LastDispatchSeq: 1}, at)
	seedTreeLifecycle(t, pool, restingParent)
	seedArchitectClaim(t, pool, restingParent)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: restingParent, Repo: "sjawhar/legion", Number: 41,
		Branch: "legion/" + restingParent, HeadSHA: "head", CheckedHead: "head", CheckRuns: []record.AttemptRun{{Name: acceptingCheck, ID: 1}}, Failing: []string{}})
	seedPhase(t, pool, record.PhaseRow{Issue: restingParent, Role: claim.RoleImplementer, Claim: "implement-claim", HandoffCommit: "implement-1"})
	if at == phase.Accepting {
		seedPhase(t, pool, record.PhaseRow{Issue: restingParent, Role: claim.RoleReviewer, Claim: "review-claim", HandoffRecord: "review-1", HandoffVersion: 1,
			Summary: "reviewed", Decision: &record.ReviewDecision{State: "approved", Head: "head"}})
	}
	return pool, engine
}

func assertRootSignOffStartsRetro(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	fact := rootsSignOff(t, pool, engine, restingParent)
	apply := applyFactsRaw(t, pool, engine)
	if got := superviseRowsOf(t, pool, restingParent, "start"); len(got) != 0 {
		t.Fatalf("the ancestor already has starts before sign-off: %+v", got)
	}
	mustTake(t, "sign off the ancestor", apply("signoff", fact))
	if got := phaseOf(t, pool, restingParent); got != phase.Retro {
		t.Fatalf("the ancestor after sign-off = %s; want retro", got)
	}
	start := onlyRootSignOffStart(t, pool)
	if retry := apply("signoff", fact); !retry.Duplicate || retry.Refusal != nil {
		t.Fatalf("replay of the accepted sign-off = %+v; want a duplicate", retry)
	}
	if got := onlyRootSignOffStart(t, pool); got.Entry != start.Entry {
		t.Fatalf("sign-off replay replaced retro entry %d with %d", start.Entry, got.Entry)
	}
}

func onlyRootSignOffStart(t *testing.T, pool *pgxpool.Pool) record.SuperviseRequest {
	t.Helper()
	starts := superviseRowsOf(t, pool, restingParent, "start")
	if len(starts) != 1 {
		t.Fatalf("the ancestor's starts = %+v; want exactly one", starts)
	}
	start := starts[0]
	if start.Tree != restingParent || start.PlanTask != "default" || start.Role != claim.RoleImplementer ||
		start.Phase != phase.Retro || start.Generation != 1 || start.Entry <= 0 {
		t.Fatalf("the ancestor's start = %+v; want its generation 1 implementer on a numbered retro entry of the default task", start)
	}
	var runs, matching int
	if err := pool.QueryRow(t.Context(), `select count(*),
		count(*) filter (where run = 'open' and starts = 1 and entry = $2 and task = 'default' and role = 'implementer')
		from step_starts where issue = $1 and generation = 1 and kind = 'retro'`, restingParent, start.Entry).Scan(&runs, &matching); err != nil {
		t.Fatalf("read the ancestor's retro runs: %v", err)
	}
	if runs != 1 || matching != 1 {
		t.Fatalf("the ancestor has %d retro runs, %d matching queued entry %d; want one matching run", runs, matching, start.Entry)
	}
	return start
}

func assertRootSignOffRefused(t *testing.T, pool *pgxpool.Pool, engine *Engine, code, named string, at phase.Phase) {
	t.Helper()
	fact := rootsSignOff(t, pool, engine, restingParent)
	got := applyFactsRaw(t, pool, engine)("signoff", fact)
	if got.Refusal == nil || got.Refusal.Status != 409 || got.Refusal.Code != code || !strings.Contains(got.Refusal.Message, named) {
		t.Fatalf("sign-off refusal = %+v; want 409 %s naming %q", got.Refusal, code, named)
	}
	if got := phaseOf(t, pool, restingParent); got != at {
		t.Fatalf("the ancestor after refused sign-off = %s; want it still at %s", got, at)
	}
	if starts := superviseRowsOf(t, pool, restingParent, "start"); len(starts) != 0 {
		t.Fatalf("refused sign-off queued starts: %+v", starts)
	}
}
