package workflow

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// joinRoot is LEGION-208 on the default steps of a project that names none (planner, implementer,
// tester+reviewer, acceptance:owner; seedDefaultPlan), its pull request #42 open at headOne and its
// reviewer's claim recording the session ses-reviewer, moved through its planner into
// implementing, on engine, where the next fact is the implementer's report.
func joinRoot(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue) {
	t.Helper()
	pool := migratedPool(t)
	engine := returnEngine()
	root := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	seedIssue(t, pool, root)
	seedTreeLifecycle(t, pool, root.Key)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
		Branch: claim.IssueBranch(root.Key), HeadSHA: headOne, Failing: []string{}})
	seedDefaultPlan(t, pool, root.Key, root.Generation)
	seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerPlannerCompleted, record.TaskPlace{}, record.PhaseRow{})
	if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Implementing {
		t.Fatalf("%s stands in %s after its planner, want implementing", root.Key, got.Phase)
	}
	return pool, engine, root
}

// implementerPasses is the implementer's completion of key's implementing at head, with its
// handoff record.
func implementerPasses(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, head, record string) {
	t.Helper()
	applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleImplementer,
		Claim: claim.Token(treeRoleToken(t, key, claim.RoleImplementer)), Commit: head, Summary: "ready", HandoffRecord: record, HandoffVersion: 1})
}

// testerReports is the tester's completion of key's testing at head with verdict, its handoff
// record handoff and returnTo, the step a fail names (0 for none).
func testerReports(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, verdict, head, handoff string, returnTo int) {
	t.Helper()
	applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleTester,
		Claim: claim.Token(treeRoleToken(t, key, claim.RoleTester)), Commit: head, Verdict: verdict, Summary: "tested " + verdict,
		HandoffRecord: handoff, HandoffVersion: 1, ReturnTo: returnTo})
}

// reviewerDecides is the reviewer's own review of pull request #42 at head in state
// ("approved" or "changes_requested"), saying said, as the review App submits it.
func reviewerDecides(t *testing.T, pool *pgxpool.Pool, engine *Engine, state, head, said string) {
	t.Helper()
	applyRefusingNothing(t, pool, engine, intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: state, CommitID: head,
		HeadSHA: head, Author: testReviewApp, Body: reviewBody(said, head)})
}

// runningRoles is the role of each running step of key at p, in the order the record reads them.
func runningRoles(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, p phase.Phase) []claim.Role {
	t.Helper()
	var roles []claim.Role
	for _, step := range issueOf(t, pool, engine, key).RunningAt(p) {
		roles = append(roles, step.Role)
	}
	return roles
}

// When the implementer's step passes at a head, on the default steps of this release, the tester
// and the reviewer both start on that head, in the move of the implementer's pass: each start names
// the join's phase, testing, and each task names the head as the implementer's handoff commit,
// and the reviewer's task names the commit its last run read. While the tester runs, the reviewer
// runs beside it, and neither waits for the other: the reviewer's start needs no tester pass, and
// the tester's pass alone moves nothing, leaving the reviewer the one running step.
func TestTesterAndReviewerStartOnTheSameHead(t *testing.T) {
	t.Parallel()
	pool, engine, root := joinRoot(t)
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, ReviewedHead: headEarlier})

	implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")

	if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Testing || got.Hold != nil {
		t.Fatalf("%s after the implementer's pass stands in %s (hold %+v), want testing, the phase of the join's first step", root.Key, got.Phase, got.Hold)
	}
	if got := runningRoles(t, pool, engine, root.Key, phase.Testing); !slices.Equal(got, []claim.Role{claim.RoleTester, claim.RoleReviewer}) {
		t.Fatalf("the running steps of %s at testing = %v, want the tester and the reviewer together", root.Key, got)
	}
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
		starts := roleStartsOf(t, pool, root.Key, role)
		if len(starts) != 1 {
			t.Fatalf("the %s's starts = %+v, want one, made by the implementer's pass", role, starts)
		}
		if start := starts[0]; start.Phase != phase.Testing || !strings.Contains(start.Task, "Handoff commit: "+headOne+".") {
			t.Fatalf("the %s's start = phase %s, task %q; want a start of testing whose task names head %s", role, start.Phase, start.Task, headOne)
		}
	}
	reviewer := roleStartsOf(t, pool, root.Key, claim.RoleReviewer)[0]
	if !strings.Contains(reviewer.Task, " "+reviewround.CommitLabel+": "+headEarlier+".") || !strings.Contains(reviewer.Task, "Step 4 of 5: reviewer.") {
		t.Fatalf("the reviewer's task = %q, want it to name the commit its last run read, %s, as step 4", reviewer.Task, headEarlier)
	}
	if tester := roleRowOf(t, pool, engine, root.Key, claim.RoleTester); tester.Completed() {
		t.Fatalf("the tester's row = %+v, want no report: the reviewer started before any tester pass", tester)
	}

	testerReports(t, pool, engine, root.Key, "pass", headOne, "test-1", 0)

	if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Testing {
		t.Fatalf("%s after the tester's pass alone stands in %s, want testing: the join waits for the review", root.Key, got.Phase)
	}
	if got := runningRoles(t, pool, engine, root.Key, phase.Testing); !slices.Equal(got, []claim.Role{claim.RoleReviewer}) {
		t.Fatalf("the running steps of %s after the tester's pass = %v, want the reviewer alone", root.Key, got)
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer); len(starts) != 1 {
		t.Fatalf("the reviewer's starts after the tester's pass = %d, want the one start of the implementer's pass", len(starts))
	}
}

// A failure of one step of the join and the report of the other at one head return the work once,
// after both reported, to the step before the join of the type implementation, whichever of them
// reports first: the first report moves nothing, and the implementer's task holds both reports,
// the tester's Handoff line and verdict and the review's verdict and reason. The return counts one
// review round where the review requested changes, and none where only the tester failed. A
// tester's returnTo names the earliest step, and the one return goes there. The architect is told
// the end of each step of the join at that return, the tester's with its verdict.
func TestOneReturnCarriesBothReports(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		tester      string
		review      string
		testerFirst bool
		returnTo    int
		rounds      int
		back        phase.Phase
	}{
		{name: "a tester's fail and a request for changes", tester: "fail", review: "changes_requested", testerFirst: true, rounds: 1, back: phase.Implementing},
		{name: "a request for changes and then a tester's fail", tester: "fail", review: "changes_requested", rounds: 1, back: phase.Implementing},
		{name: "a tester's fail and an approval", tester: "fail", review: "approved", testerFirst: true, rounds: 0, back: phase.Implementing},
		{name: "a tester's pass and a request for changes", tester: "pass", review: "changes_requested", testerFirst: true, rounds: 1, back: phase.Implementing},
		{name: "a request for changes and then a tester's fail naming the planner", tester: "fail", review: "changes_requested", returnTo: 1, rounds: 1,
			back: phase.Planning},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, engine, root := joinRoot(t)
			implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
			const said = "Name the rollback path."
			first, second := func() { testerReports(t, pool, engine, root.Key, tc.tester, headOne, "test-1", tc.returnTo) },
				func() { reviewerDecides(t, pool, engine, tc.review, headOne, said) }
			if !tc.testerFirst {
				first, second = second, first
			}

			first()

			if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Testing {
				t.Fatalf("%s after the first report stands in %s, want testing: no return before each step of the join reported", root.Key, got.Phase)
			}
			if starts := roleStartsOf(t, pool, root.Key, phase.RoleFor(tc.back)); len(starts) != 0 {
				t.Fatalf("the %s's starts after the first report = %+v, want none", phase.RoleFor(tc.back), starts)
			}

			second()

			if got := issueOf(t, pool, engine, root.Key); got.Phase != tc.back {
				t.Fatalf("%s after both reports stands in %s, want %s", root.Key, got.Phase, tc.back)
			}
			starts := roleStartsOf(t, pool, root.Key, phase.RoleFor(tc.back))
			if len(starts) != 1 {
				t.Fatalf("the %s's starts after both reports = %+v, want one return", phase.RoleFor(tc.back), starts)
			}
			task := starts[0].Task
			for _, want := range []string{
				"Handoff: test version 1 (dispatch handoff-read --issue " + root.Key + " --phase test --version 1)",
				testerVerdictLabel + ": " + tc.tester + ".",
				reviewerVerdictLabel + ": " + tc.review + " at head " + headOne + ".",
			} {
				if !strings.Contains(task, want) {
					t.Fatalf("the returned task = %q, want it to hold %q", task, want)
				}
			}
			if wantReason := reasonLabel + ": " + said; strings.Contains(task, wantReason) != (tc.review == "changes_requested") {
				t.Fatalf("the returned task = %q, want the review's reason %q there exactly where the review requested changes", task, wantReason)
			}
			if got := taskOf(t, pool, engine, root.Key).Counts; got.Rounds != tc.rounds || got.Pass != 1 {
				t.Fatalf("the counts after the return = %+v, want %d review round(s) and one pass", got, tc.rounds)
			}
			if got, want := joinEndsTold(t, pool, root.Key), []string{"tester testing " + tc.tester, "reviewer reviewing "}; !slices.Equal(got, want) {
				t.Fatalf("the architect was told the ends %q of the join's steps, want %q", got, want)
			}
		})
	}
}

// The owner's acceptance starts only when the tester passed and the reviewer approved one head,
// the pull request's, and the acceptance's task names that head with both reports. A tester's
// pass of another head than the approved one moves nothing: the tester starts again on the
// approved head, and the join moves on once its pass of that head comes. A pass whose handoff
// record names no head is of the head its task named, the implementer's handoff commit: it joins
// an approval of that head, and once the pull request's head has moved it is a pass of the head
// the pull request left, so the tester starts again on the head the reviewer approved.
func TestAcceptanceStartsOnTheJointPass(t *testing.T) {
	t.Parallel()
	t.Run("a pass and an approval of one head", func(t *testing.T) {
		pool, engine, root := joinRoot(t)
		implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
		reviewerDecides(t, pool, engine, "approved", headOne, "ship it")
		if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Testing {
			t.Fatalf("%s after the approval alone stands in %s, want testing", root.Key, got.Phase)
		}
		testerReports(t, pool, engine, root.Key, "pass", headOne, "test-1", 0)
		assertAcceptingOn(t, pool, engine, root.Key, headOne)
	})

	t.Run("a pass of one head and an approval of another", func(t *testing.T) {
		pool, engine, root := joinRoot(t)
		implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
		testerReports(t, pool, engine, root.Key, "pass", headTwo, "test-1", 0)
		reviewerDecides(t, pool, engine, "approved", headOne, "ship it")

		if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Testing {
			t.Fatalf("%s after a pass of %s and an approval of %s stands in %s, want testing: no joint pass of two heads", root.Key, headTwo, headOne, got.Phase)
		}
		if notices := noticesOf(t, pool, root.Key, record.OwnerStepNotice); len(notices) != 0 {
			t.Fatalf("the owner-step notices = %+v, want none: the acceptance has not started", notices)
		}
		starts := roleStartsOf(t, pool, root.Key, claim.RoleTester)
		if len(starts) == 0 || !strings.Contains(starts[len(starts)-1].Task, "runs again on "+headOne) {
			t.Fatalf("the tester's starts = %+v, want the last to start it again on %s", starts, headOne)
		}
		if got := runningRoles(t, pool, engine, root.Key, phase.Testing); !slices.Equal(got, []claim.Role{claim.RoleTester}) {
			t.Fatalf("the running steps of %s = %v, want the tester alone, on the approved head", root.Key, got)
		}

		testerReports(t, pool, engine, root.Key, "pass", headOne, "test-2", 0)
		assertAcceptingOn(t, pool, engine, root.Key, headOne)
	})

	t.Run("a pass that names no head, and an approval of the head its task named", func(t *testing.T) {
		pool, engine, root := joinRoot(t)
		implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
		testerReports(t, pool, engine, root.Key, "pass", "", "test-1", 0)
		reviewerDecides(t, pool, engine, "approved", headOne, "ship it")
		assertAcceptingOn(t, pool, engine, root.Key, headOne)
	})

	t.Run("a pass that names no head, once the pull request's head has moved", func(t *testing.T) {
		pool, engine, root := joinRoot(t)
		implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
			Branch: claim.IssueBranch(root.Key), HeadSHA: headTwo, Failing: []string{}})
		testerReports(t, pool, engine, root.Key, "pass", "", "test-1", 0)
		reviewerDecides(t, pool, engine, "approved", headTwo, "ship it")

		if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Testing {
			t.Fatalf("%s after a pass of the head its task named, %s, and an approval of %s stands in %s, want testing", root.Key, headOne, headTwo, got.Phase)
		}
		starts := roleStartsOf(t, pool, root.Key, claim.RoleTester)
		if len(starts) == 0 || !strings.Contains(starts[len(starts)-1].Task, "runs again on "+headTwo) {
			t.Fatalf("the tester's starts = %+v, want the last to start it again on %s", starts, headTwo)
		}

		testerReports(t, pool, engine, root.Key, "pass", headTwo, "test-2", 0)
		assertAcceptingOn(t, pool, engine, root.Key, headTwo)
	})
}

// assertAcceptingOn fails unless key stands in accepting and its owner was told one acceptance
// whose task names head as the head the review approved, with the tester's verdict.
func assertAcceptingOn(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, head string) {
	t.Helper()
	if got := issueOf(t, pool, engine, key); got.Phase != phase.Accepting {
		t.Fatalf("%s after the joint pass stands in %s, want accepting", key, got.Phase)
	}
	notices := noticesOf(t, pool, key, record.OwnerStepNotice)
	if len(notices) != 1 {
		t.Fatalf("the owner-step notices = %+v, want one: the acceptance's start", notices)
	}
	for _, want := range []string{testerVerdictLabel + ": pass.", reviewerVerdictLabel + ": approved at head " + head + "."} {
		if !strings.Contains(notices[0].Reason, want) {
			t.Fatalf("the acceptance's task = %q, want it to hold %q", notices[0].Reason, want)
		}
	}
	if got, want := joinEndsTold(t, pool, key), []string{"tester testing pass", "reviewer reviewing "}; !slices.Equal(got, want) {
		t.Fatalf("the architect was told the ends %q of the join's steps, want %q", got, want)
	}
}

// joinEndsTold is each phase-finished notice of key that names the tester or the reviewer, in the
// order the daemon wrote them, as its role, its phase and its verdict.
func joinEndsTold(t *testing.T, pool *pgxpool.Pool, key string) []string {
	t.Helper()
	var told []string
	for _, notice := range noticesOf(t, pool, key, "phase-finished") {
		if notice.Role == claim.RoleTester || notice.Role == claim.RoleReviewer {
			told = append(told, fmt.Sprintf("%s %s %s", notice.Role, notice.Phase, notice.Verdict))
		}
	}
	return told
}

// A parent whose implementer's pass finds a Dispatch child of it open holds the start of the join
// in awaiting_children, and starts neither of its steps. Once no child is open, the return starts
// the join: the issue stands in testing, and the tester and the reviewer both start there, each on
// a task of its own that names its own step, the implementer's handoff and why it starts. The
// reviewer is never told the tester's task as it was written. The join then moves as any other:
// the tester's pass and the reviewer's approval of the head move the issue to accepting.
//
// The fault it catches is a return that hands each step of the join the one task it wrote for the
// first of them, under which the reviewer is told it runs the tester's step.
func TestAReturnFromChildrenStartsEachStepOfAJoin(t *testing.T) {
	t.Parallel()
	pool, engine, root := joinRoot(t)
	mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
	implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
	waiting := issueOf(t, pool, engine, root.Key)
	if waiting.Phase != phase.AwaitingChildren || waiting.ChildrenWait == nil || waiting.ChildrenWait.Start != phase.Testing {
		t.Fatalf("%s after the implementer's pass stands in %s holding %+v, want awaiting_children holding the start of testing", root.Key, waiting.Phase, waiting.ChildrenWait)
	}
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
		if starts := roleStartsOf(t, pool, root.Key, role); len(starts) != 0 {
			t.Fatalf("the %s's starts while the parent waits on its child = %+v, want none", role, starts)
		}
	}

	returnsFromChildren(t, pool, engine, root.Key)

	if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Testing {
		t.Fatalf("%s after the return stands in %s, want testing", root.Key, got.Phase)
	}
	if got := runningRoles(t, pool, engine, root.Key, phase.Testing); !slices.Equal(got, []claim.Role{claim.RoleTester, claim.RoleReviewer}) {
		t.Fatalf("the running steps of %s after the return = %v, want the tester and the reviewer together", root.Key, got)
	}
	why := root.Key + " goes back from awaiting_children now that no Dispatch child of it is open, and starts testing, the start it held"
	for role, step := range map[claim.Role]string{claim.RoleTester: "Step 3 of 5: tester.", claim.RoleReviewer: "Step 4 of 5: reviewer."} {
		starts := roleStartsOf(t, pool, root.Key, role)
		if len(starts) != 1 || starts[0].Phase != phase.Testing {
			t.Fatalf("the %s's starts after the return = %+v, want one start of testing", role, starts)
		}
		for _, want := range []string{step, "Handoff: implement version 1", "Handoff commit: " + headOne + ".", why} {
			if !strings.Contains(starts[0].Task, want) {
				t.Fatalf("the %s's task after the return = %q, want it to hold %q", role, starts[0].Task, want)
			}
		}
	}
	if task := roleStartsOf(t, pool, root.Key, claim.RoleReviewer)[0].Task; strings.Contains(task, "Step 3 of 5: tester.") || !strings.Contains(task, "Phase: reviewing.") {
		t.Fatalf("the reviewer's task after the return = %q, want a task of its own step, in reviewing, never the tester's", task)
	}

	testerReports(t, pool, engine, root.Key, "pass", headOne, "test-1", 0)
	reviewerDecides(t, pool, engine, "approved", headOne, "ship it")
	assertAcceptingOn(t, pool, engine, root.Key, headOne)
}

// The return of a join that finds a Dispatch child of its parent open is held in
// awaiting_children with the task the implementer would have started on, which holds the report
// of each step of the join, and once no child is open the implementer starts on that task.
//
// The fault it catches is a held start built from the one report the move was raised on, under
// which the implementer is told the review and never the tester's fail.
func TestAJoinsReturnHeldForChildrenKeepsEachReport(t *testing.T) {
	t.Parallel()
	pool, engine, root := joinRoot(t)
	implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
	mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
	testerReports(t, pool, engine, root.Key, "fail", headOne, "test-1", 0)
	reviewerDecides(t, pool, engine, "changes_requested", headOne, "Name the rollback path.")

	waiting := issueOf(t, pool, engine, root.Key)
	if waiting.Phase != phase.AwaitingChildren || waiting.ChildrenWait == nil || waiting.ChildrenWait.Start != phase.Implementing {
		t.Fatalf("%s after both reports stands in %s holding %+v, want awaiting_children holding the start of implementing", root.Key, waiting.Phase, waiting.ChildrenWait)
	}
	reports := []string{
		"Handoff: test version 1 (dispatch handoff-read --issue " + root.Key + " --phase test --version 1)",
		testerVerdictLabel + ": fail.",
		reviewerVerdictLabel + ": changes_requested at head " + headOne + ".",
		reasonLabel + ": Name the rollback path.",
	}
	for _, want := range reports {
		if !strings.Contains(waiting.ChildrenWait.Task, want) {
			t.Fatalf("the held task = %q, want it to hold %q", waiting.ChildrenWait.Task, want)
		}
	}

	returnsFromChildren(t, pool, engine, root.Key)

	if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Implementing {
		t.Fatalf("%s after the return stands in %s, want implementing", root.Key, got.Phase)
	}
	starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
	if len(starts) == 0 {
		t.Fatalf("the implementer has no start after the return")
	}
	for _, want := range reports {
		if task := starts[len(starts)-1].Task; !strings.Contains(task, want) {
			t.Fatalf("the implementer's task after the return = %q, want it to hold %q", task, want)
		}
	}
}
