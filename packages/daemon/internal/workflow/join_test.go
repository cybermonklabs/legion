package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// joinRoot is LEGION-208 on explicitly stored planner implementer tester+reviewer
// acceptance:owner steps, its pull request #42 open at headOne and its reviewer's claim recording
// the session ses-reviewer, moved through its planner into implementing, on engine, where the
// next fact is the implementer's report.
func joinRoot(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue) {
	t.Helper()
	return joinRootInOrder(t, false)
}

// joinRootInOrder is joinRoot with either stored order of the tester and reviewer.
func joinRootInOrder(t *testing.T, reviewerFirst bool) (*pgxpool.Pool, *Engine, record.Issue) {
	t.Helper()
	pool := migratedPool(t)
	engine := returnEngine()
	root := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	seedIssue(t, pool, root)
	seedTreeLifecycle(t, pool, root.Key)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
		Branch: claim.IssueBranch(root.Key), HeadSHA: headOne, Failing: []string{}})
	seedDefaultReviewJoin(t, pool, root.Key, root.Generation, reviewerFirst)
	seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerPlannerCompleted, record.TaskPlace{}, record.PhaseRow{})
	if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Implementing {
		t.Fatalf("%s stands in %s after its planner, want implementing", root.Key, got.Phase)
	}
	return pool, engine, root
}

// seedJoinedDefaultPlan writes a stored join without passing through public plan registration.
// The real default fixture stays tied to the serial project default.
func seedJoinedDefaultPlan(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	seedDefaultReviewJoin(t, pool, key, generation, false)
}

// seedDefaultReviewJoin stores either join order without using the public plan loader.
func seedDefaultReviewJoin(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, reviewerFirst bool) {
	t.Helper()
	version := record.PlanVersion{Issue: key, Generation: generation, Source: record.PlanSourceDefault, GivenAt: stepClock}
	task := record.PlanTask{Issue: key, Generation: generation, Task: plan.DefaultTask, BlockText: "The project's default steps.",
		StepsByDefault: true, State: record.TaskWaiting}
	steps := []record.PlanStep{
		{Role: "planner", Type: plan.TypePlanning, Agent: "planner"},
		{Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer"},
		{Role: "tester", Type: plan.TypeTesting, Agent: "tester"},
		{Role: "reviewer", Type: plan.TypeReview, Agent: "reviewer"},
		{Role: "acceptance", Type: plan.TypeReview, AgentKey: "owner"},
	}
	if reviewerFirst {
		steps[2], steps[3] = steps[3], steps[2]
	}
	steps[3].Together = true
	for i := range steps {
		steps[i].Issue, steps[i].Generation, steps[i].Task, steps[i].Position = key, generation, plan.DefaultTask, i+1
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutPlan(t.Context(), tx, version, []record.PlanTask{task}, steps)
	})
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

// leaseJoinedReviewStart leaves the reviewer's first start in its lane's hands. A restart then
// queues a second entry rather than replacing an unleased start the reviewer never received.
func leaseJoinedReviewStart(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `update outbox set lease_token = 'review-start-lane',
		lease_until = now() + interval '1 hour' where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'reviewer'`, key)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("lease the reviewer's first start: %d rows, %v; want one", tag.RowsAffected(), err)
	}
}

// completedLinkedJoinReview leaves both pull requests approved and the reviewer's completed
// handoff reported to the join, while its tester still works.
func completedLinkedJoinReview(t *testing.T, reviewerFirst bool) (*pgxpool.Pool, *Engine, record.Issue) {
	t.Helper()
	pool, engine, root := joinRootInOrder(t, reviewerFirst)
	apply := applyFacts(t, pool, engine)
	mustSpend(t, "link the deployment pull request", apply("linked", linkEvent(t, pool, root.Key, "", 2, deployLink)))
	read := linkRead(root.Key, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "fix/deploy")
	read.HeadSHA = reviewLinkedHead
	mustSpend(t, "read the linked pull request", apply("read-linked", read))
	cleanMergeState(t, pool, "sjawhar/legion", 42)
	cleanMergeState(t, pool, deployLink.Repo, deployLink.Number)
	implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
	leaseJoinedReviewStart(t, pool, root.Key)
	applyRefusingNothing(t, pool, engine, reviewerCompletesAt(headOne))
	reviewerDecides(t, pool, engine, "approved", headOne, "own change approved")
	mustSpend(t, "approve the linked pull request", apply("approve-linked",
		reviewerReview(deployLink.Repo, deployLink.Number, reviewLinkedHead, "approved", 2)))
	return pool, engine, root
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

// When the implementer's step passes at a head on the stored joined steps, the tester and the
// reviewer both start on that head, in the move of the implementer's pass: each start names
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
		name          string
		tester        string
		review        string
		testerFirst   bool
		reviewerFirst bool
		returnTo      int
		rounds        int
		back          phase.Phase
	}{
		{name: "a tester's fail and a request for changes", tester: "fail", review: "changes_requested", testerFirst: true, rounds: 1, back: phase.Implementing},
		{name: "a request for changes and then a tester's fail", tester: "fail", review: "changes_requested", rounds: 1, back: phase.Implementing},
		{name: "a tester's fail and an approval", tester: "fail", review: "approved", testerFirst: true, rounds: 0, back: phase.Implementing},
		{name: "a tester's pass and a request for changes", tester: "pass", review: "changes_requested", testerFirst: true, rounds: 1, back: phase.Implementing},
		{name: "a request for changes and then a tester's fail naming the planner", tester: "fail", review: "changes_requested", returnTo: 1, rounds: 1,
			back: phase.Planning},
		{name: "later tester names the planner before the reviewer reports", tester: "fail", review: "changes_requested", testerFirst: true,
			reviewerFirst: true, returnTo: 1, rounds: 1, back: phase.Planning},
		{name: "later tester names the planner after the reviewer reports", tester: "fail", review: "approved",
			reviewerFirst: true, returnTo: 1, back: phase.Planning},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, engine, root := joinRootInOrder(t, tc.reviewerFirst)
			at := phase.Testing
			if tc.reviewerFirst {
				at = phase.Reviewing
			}
			implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
			const said = "Name the rollback path."
			first, second := func() { testerReports(t, pool, engine, root.Key, tc.tester, headOne, "test-1", tc.returnTo) },
				func() { reviewerDecides(t, pool, engine, tc.review, headOne, said) }
			if !tc.testerFirst {
				first, second = second, first
			}

			first()

			if got := issueOf(t, pool, engine, root.Key); got.Phase != at {
				t.Fatalf("%s after the first report stands in %s, want %s: no return before each step of the join reported", root.Key, got.Phase, at)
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
			want := []string{"tester testing " + tc.tester, "reviewer reviewing "}
			if tc.reviewerFirst {
				slices.Reverse(want)
			}
			if got := joinEndsTold(t, pool, root.Key); !slices.Equal(got, want) {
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

// A stored join keeps the task's whole review round: a linked pull request needs its own
// approval, and its request for changes returns the join only after the tester reports.
func TestAStoredJoinReviewsEachLinkedPullRequest(t *testing.T) {
	t.Parallel()
	for _, reviewerFirst := range []bool{false, true} {
		for _, decision := range []string{"approved", "changes_requested"} {
			for _, testerFirst := range []bool{false, true} {
				t.Run(fmt.Sprintf("reviewer-first=%t/%s/tester-first=%t", reviewerFirst, decision, testerFirst), func(t *testing.T) {
					pool, engine, root := joinRootInOrder(t, reviewerFirst)
					apply := applyFacts(t, pool, engine)
					mustSpend(t, "link the deployment pull request", apply("linked", linkEvent(t, pool, root.Key, "", 2, deployLink)))
					read := linkRead(root.Key, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "fix/deploy")
					read.HeadSHA = reviewLinkedHead
					mustSpend(t, "read the linked pull request", apply("read-linked", read))
					cleanMergeState(t, pool, deployLink.Repo, deployLink.Number)
					implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
					reviewerDecides(t, pool, engine, "approved", headOne, "own change approved")
					if testerFirst {
						testerReports(t, pool, engine, root.Key, "pass", headOne, "test-1", 0)
					}
					wantJoin := phase.Testing
					if reviewerFirst {
						wantJoin = phase.Reviewing
					}
					if got := issueOf(t, pool, engine, root.Key); got.Phase != wantJoin {
						t.Fatalf("the own approval without a linked decision moved the join to %s, want %s", got.Phase, wantJoin)
					}
					mustSpend(t, "review the linked pull request", apply("review-linked",
						reviewerReview(deployLink.Repo, deployLink.Number, reviewLinkedHead, decision, 2)))
					if !testerFirst {
						if got := issueOf(t, pool, engine, root.Key); got.Phase != wantJoin {
							t.Fatalf("the review without a tester report moved the join to %s, want %s", got.Phase, wantJoin)
						}
						testerReports(t, pool, engine, root.Key, "pass", headOne, "test-1", 0)
					}
					want := phase.Accepting
					if decision == "changes_requested" {
						want = phase.Implementing
					}
					if got := issueOf(t, pool, engine, root.Key); got.Phase != want {
						t.Fatalf("the linked %s and tester pass left the join in %s, want %s", decision, got.Phase, want)
					}
					if decision == "approved" {
						finished := noticesOf(t, pool, root.Key, "phase-finished")
						if len(finished) == 0 {
							t.Fatal("the join told the architect no step finished")
						}
						reason := finished[len(finished)-1].Reason
						if !namesInOrder(reason, ownPR, headOne, linkedPR, reviewLinkedHead) {
							t.Fatalf("the joined acceptance notice = %q, want both pull requests at their own heads", reason)
						}
					} else if task := lastStart(t, pool, root.Key, claim.RoleImplementer); !strings.Contains(task, "review changes_requested") {
						t.Fatalf("the returned implementer's task = %q, want the linked review's rejection body", task)
					}
				})
			}
		}
	}
}

// GitHub can take back its merge-state answer without changing either reviewed head. The join
// keeps the completed review while it waits, and a later answer settles a tester's pass without
// another run. A tester's fail returns the task at once, with both reports: the approval that waits
// on GitHub is no rejected review, and counts no review round.
func TestAStoredJoinKeepsACompletedReviewWhileGitHubDecidesTheSameHeads(t *testing.T) {
	t.Parallel()
	type sameHeadWait struct {
		name      string
		mergeable record.Mergeability
		state     record.MergeState
		checks    record.HeadChecks
	}
	waits := []sameHeadWait{
		{"merge-state", record.MergeabilityUnknown, record.MergeStateUnknown, record.HeadChecksConcluded},
		{"running-checks", record.MergeabilityMergeable, record.MergeStateBlocked, record.HeadChecksRunning},
		{"told-merge-state", record.MergeabilityMergeable, record.MergeStateBehind, record.HeadChecksConcluded},
	}
	for _, reviewerFirst := range []bool{false, true} {
		for _, linked := range []bool{false, true} {
			for _, wait := range waits {
				for _, verdict := range []string{"pass", "fail"} {
					t.Run(fmt.Sprintf("reviewer-first=%t/linked=%t/%s/tester-%s", reviewerFirst, linked, wait.name, verdict), func(t *testing.T) {
						pool, engine, root := completedLinkedJoinReview(t, reviewerFirst)
						apply := applyFacts(t, pool, engine)
						repo, number, head := "sjawhar/legion", 42, headOne
						if linked {
							repo, number, head = deployLink.Repo, deployLink.Number, reviewLinkedHead
						}
						checks := intake.PullRequestChecks{Repo: repo, Number: number, HeadSHA: head, Generation: 1, Snapshot: "joined-checks",
							CheckRuns: []record.AttemptRun{{Name: "ci", ID: 1, Head: head, Conclusion: record.RunSucceeded}},
							Failing:   []string{}, Cancelled: []string{}}
						mustSpend(t, "record the head's concluded check", apply("checks-before-wait", checks))
						reviewer := roleRowOf(t, pool, engine, root.Key, claim.RoleReviewer)
						if !reviewer.Completed() || reviewer.Decision == nil || reviewer.Decision.State != "approved" {
							t.Fatalf("the reviewer's report before the wait = %+v, want its completed approval", reviewer)
						}
						mustSpend(t, "wait for GitHub at the same head", apply("same-head-wait", intake.PullRequestMergeability{
							Repo: repo, Number: number, HeadSHA: head, Mergeable: wait.mergeable, MergeState: wait.state,
							HeadChecks: wait.checks}))
						testerReports(t, pool, engine, root.Key, verdict, headOne, "test-1", 0)
						sameHeadClean := intake.PullRequestMergeability{Repo: repo, Number: number, HeadSHA: head,
							Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, HeadChecks: record.HeadChecksConcluded}

						if verdict == "fail" {
							assertReturned := func(when string) {
								t.Helper()
								if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Implementing {
									t.Fatalf("%s, the tester's fail beside an approval waiting on GitHub left the join in %s, want implementing at once",
										when, got.Phase)
								}
								starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
								if len(starts) != 1 {
									t.Fatalf("%s, the implementer's starts = %+v, want one return", when, starts)
								}
								for _, want := range []string{"Handoff: test version 1", "Handoff: review version 1",
									testerVerdictLabel + ": fail.", reviewerVerdictLabel + ": approved at head " + headOne + "."} {
									if !strings.Contains(starts[0].Task, want) {
										t.Fatalf("%s, the returned task = %q, want it to hold %q", when, starts[0].Task, want)
									}
								}
								if got := taskOf(t, pool, engine, root.Key).Counts; got.Rounds != 0 || got.Pass != 1 {
									t.Fatalf("%s, the counts after the return = %+v, want one pass and no review round: the waiting approval rejected nothing",
										when, got)
								}
								if starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer); len(starts) != 1 {
									t.Fatalf("%s, the reviewer's starts = %d, want the original one", when, len(starts))
								}
							}
							assertReturned("with no answer from GitHub")
							mustSpend(t, "GitHub decides the same head after the return", apply("same-head-clean", sameHeadClean))
							assertReturned("after GitHub's later answer")
							return
						}

						at := phase.Testing
						if reviewerFirst {
							at = phase.Reviewing
						}
						assertWaiting := func() {
							t.Helper()
							if starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer); len(starts) != 1 {
								t.Fatalf("the same-head wait queued %d reviewer starts, want the original one", len(starts))
							}
							if got := issueOf(t, pool, engine, root.Key); got.Phase != at {
								t.Fatalf("the same-head wait moved the join to %s, want %s", got.Phase, at)
							}
							if got := taskOf(t, pool, engine, root.Key); len(got.JoinReported) != 2 ||
								!slices.Contains(got.JoinReported, 3) || !slices.Contains(got.JoinReported, 4) {
								t.Fatalf("the same-head wait kept joined reports %v, want both reports", got.JoinReported)
							}
							if roles := runningRoles(t, pool, engine, root.Key, at); len(roles) != 0 {
								t.Fatalf("the same-head wait runs %v, want no agent: both steps reported", roles)
							}
							got := roleRowOf(t, pool, engine, root.Key, claim.RoleReviewer)
							if got.Entry != reviewer.Entry || got.HandoffRecord != reviewer.HandoffRecord ||
								got.HandoffVersion != reviewer.HandoffVersion || got.HandoffCommit != reviewer.HandoffCommit ||
								!got.CompletedAt.Equal(reviewer.CompletedAt) || got.Decision == nil ||
								got.Decision.State != reviewer.Decision.State || got.Decision.Head != reviewer.Decision.Head ||
								got.Decision.Body != reviewer.Decision.Body {
								t.Fatalf("the same-head wait changed the completed review from %+v to %+v", reviewer, got)
							}
							other := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number)
							if other == nil || other.ReviewDecision == nil || other.ReviewDecision.State != "approved" ||
								other.ReviewDecision.Head != reviewLinkedHead {
								t.Fatalf("the same-head wait lost the linked approval: %+v", other)
							}
						}
						assertWaiting()
						if starts := roleStartsOf(t, pool, root.Key, claim.RoleTester); len(starts) != 1 {
							t.Fatalf("the same-head wait queued %d tester starts, want the original one", len(starts))
						}
						var reads []PullRequestKey
						engine.cfg.ReadMergeState = func(key PullRequestKey) { reads = append(reads, key) }
						mustSpend(t, "settle checks while both agents have reported", apply("checks-during-wait", checks))
						if !slices.Equal(reads, []PullRequestKey{{Repo: repo, Number: number}}) {
							t.Fatalf("the completed join requested merge-state reads %v, want its waiting pull request", reads)
						}
						assertWaiting()

						mustSpend(t, "GitHub decides the same head", apply("same-head-clean", sameHeadClean))
						if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Accepting {
							t.Fatalf("GitHub's later answer left the join in %s, want accepting", got.Phase)
						}
						notices := noticesOf(t, pool, root.Key, record.OwnerStepNotice)
						if len(notices) != 1 {
							t.Fatalf("the completed join's acceptance notices = %+v, want one acceptance", notices)
						}
						for _, want := range []string{ownPR, linkedPR, "Handoff: review version 1", "Handoff: test version 1",
							testerVerdictLabel + ": pass.", reviewerVerdictLabel + ": approved at head " + headOne + "."} {
							if !strings.Contains(notices[0].Reason, want) {
								t.Fatalf("the completed join's acceptance task = %q, want %q", notices[0].Reason, want)
							}
						}
						// The acceptance's phase-finished notice, not the owner-step task, names each pull
						// request at its head (acceptancePart).
						finished := noticesOf(t, pool, root.Key, "phase-finished")
						if len(finished) == 0 || !namesInOrder(finished[len(finished)-1].Reason, ownPR, headOne, linkedPR, reviewLinkedHead) {
							t.Fatalf("the completed join's phase-finished notices = %+v, want the last to name both pull requests at their approved heads", finished)
						}
						for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
							if starts := roleStartsOf(t, pool, root.Key, role); len(starts) != 1 {
								t.Fatalf("GitHub's later answer queued %d %s starts, want the original one", len(starts), role)
							}
						}
					})
				}
			}
		}
	}
}

// A tester-first join that holds its reported review while GitHub decides the same head stands in
// testing with no step running, and the state serves the wait that holds it as the issue's
// mergeWait (api.MergeWaitView), which the CLI's merge-waits line reads: the engine and the state
// read one meaning of an open round (record.Issue.ReviewRoundOpen), and no worker owes a report.
func TestAStoredTesterFirstJoinServesItsGitHubWaitInTheState(t *testing.T) {
	t.Parallel()
	pool, engine, root := joinRoot(t)
	apply := applyFacts(t, pool, engine)
	implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
	cleanMergeState(t, pool, "sjawhar/legion", 42)
	reviewerDecides(t, pool, engine, "approved", headOne, "own change approved")
	mustSpend(t, "wait for GitHub at the same head", apply("same-head-wait", intake.PullRequestMergeability{
		Repo: "sjawhar/legion", Number: 42, HeadSHA: headOne, Mergeable: record.MergeabilityUnknown,
		MergeState: record.MergeStateUnknown}))
	testerReports(t, pool, engine, root.Key, "pass", headOne, "test-1", 0)

	if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Testing {
		t.Fatalf("the reported join waiting on GitHub stands in %s, want testing", got.Phase)
	}
	if roles := runningRoles(t, pool, engine, root.Key, phase.Testing); len(roles) != 0 {
		t.Fatalf("the reported join runs %v, want no step: both steps reported and no worker owes one", roles)
	}
	wait := projectedIssue(t, pool, root.Key).MergeWait
	if wait == nil || wait.WaitsOn != headOne || wait.MergeState != string(record.MergeStateUnknown) {
		t.Fatalf("the state's mergeWait of the reported join = %+v, want its wait on %s in %s", wait, headOne, record.MergeStateUnknown)
	}
}

// A wait on the own pull request cannot conceal a linked head or decision that invalidated an
// already reported review. Only the reviewer restarts; the tester's current-head pass stays. A
// push of the own head, in either order of its push and its synchronize, holds every report until
// the new head arrives, and then both steps restart on that head: no task runs a step again on
// the head the push left.
func TestAStoredJoinReopensAnInvalidatedReviewWhileAnotherPullRequestWaits(t *testing.T) {
	t.Parallel()
	for _, reviewerFirst := range []bool{false, true} {
		for _, changed := range []string{"linked-head", "linked-decision", "own-head/synchronize-first", "own-head/push-first"} {
			t.Run(fmt.Sprintf("reviewer-first=%t/%s", reviewerFirst, changed), func(t *testing.T) {
				pool, engine, root := completedLinkedJoinReview(t, reviewerFirst)
				apply := applyFacts(t, pool, engine)
				mustSpend(t, "wait for GitHub on the own head", apply("own-wait", intake.PullRequestMergeability{
					Repo: "sjawhar/legion", Number: 42, HeadSHA: headOne, Mergeable: record.MergeabilityUnknown,
					MergeState: record.MergeStateUnknown}))
				testerReports(t, pool, engine, root.Key, "pass", headOne, "test-1", 0)
				at := phase.Testing
				if reviewerFirst {
					at = phase.Reviewing
				}
				if order, ownHead := strings.CutPrefix(changed, "own-head/"); ownHead {
					branch := claim.IssueBranch(root.Key)
					push := intake.Push{Repo: "sjawhar/legion", Branch: branch, Before: headOne, After: headTwo, Pusher: "legion-implementer[bot]"}
					arrived := intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: branch, HeadSHA: headTwo}
					if order == "push-first" {
						reviewer := roleRowOf(t, pool, engine, root.Key, claim.RoleReviewer)
						mustSpend(t, "push the own head before its synchronize", apply("push-own", push))
						for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
							if starts := roleStartsOf(t, pool, root.Key, role); len(starts) != 1 {
								t.Fatalf("the push on its way queued %d %s starts, want the original one: the join holds until the new head arrives", len(starts), role)
							}
						}
						if got := taskOf(t, pool, engine, root.Key); len(got.JoinReported) != 2 {
							t.Fatalf("the push on its way left joined reports %v, want both: the join holds every report", got.JoinReported)
						}
						if got := roleRowOf(t, pool, engine, root.Key, claim.RoleReviewer); !got.Completed() || got.Decision == nil ||
							got.Decision.State != "approved" || got.Decision.Head != reviewer.Decision.Head || got.Entry != reviewer.Entry {
							t.Fatalf("the push on its way changed the reported review from %+v to %+v", reviewer, got)
						}
						mustSpend(t, "the own head arrives", apply("synchronize-own", arrived))
					} else {
						mustSpend(t, "the own head arrives", apply("synchronize-own", arrived))
						mustSpend(t, "deliver the push after its synchronize", apply("push-own", push))
					}
					if got := runningRoles(t, pool, engine, root.Key, at); len(got) != 2 ||
						!slices.Contains(got, claim.RoleTester) || !slices.Contains(got, claim.RoleReviewer) {
						t.Fatalf("the join's running roles after the new head = %v, want the tester and the reviewer", got)
					}
					for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
						starts := roleStartsOf(t, pool, root.Key, role)
						if len(starts) == 0 || !strings.Contains(starts[len(starts)-1].Task, "runs again on "+headTwo) {
							t.Fatalf("the %s's starts = %+v, want the last to run it again on %s", role, starts, headTwo)
						}
						for _, start := range starts {
							if strings.Contains(start.Task, "runs again on "+headOne) {
								t.Fatalf("the %s's start %q runs it again on %s, the head the push left", role, start.Task, headOne)
							}
						}
					}
					if starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer); len(starts) != 2 {
						t.Fatalf("the reviewer's starts = %d, want its first and one start on %s", len(starts), headTwo)
					}
					return
				}
				linkedHead := reviewLinkedHead
				if changed == "linked-head" {
					linkedHead = reviewLinkedHeadNext
					mustSpend(t, "move the linked head", apply("push-linked", intake.PullRequestSynchronized{
						Repo: deployLink.Repo, Number: deployLink.Number, Branch: "fix/deploy",
						HeadSHA: linkedHead, UpdatedAt: linkedAt.AddDate(0, 0, 1)}))
				} else {
					other := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number)
					other.ReviewDecision = nil
					seedPR(t, pool, *other)
				}
				mustSpend(t, "recheck the completed join after the linked change", apply("own-wait-again", intake.PullRequestMergeability{
					Repo: "sjawhar/legion", Number: 42, HeadSHA: headOne, Mergeable: record.MergeabilityUnknown,
					MergeState: record.MergeStateUnknown}))

				if got := runningRoles(t, pool, engine, root.Key, at); !slices.Equal(got, []claim.Role{claim.RoleReviewer}) {
					t.Fatalf("the invalidated join's running roles = %v, want the reviewer alone", got)
				}
				if starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer); len(starts) != 2 ||
					!strings.Contains(starts[1].Task, "runs again on "+headOne) {
					t.Fatalf("the invalidated review's starts = %+v, want a second start on %s", starts, headOne)
				}
				if row := roleRowOf(t, pool, engine, root.Key, claim.RoleReviewer); row.Completed() || row.Decision != nil {
					t.Fatalf("the restarted reviewer kept its invalidated report: %+v", row)
				}
				mustSpend(t, "GitHub decides the own head", apply("own-clean", intake.PullRequestMergeability{
					Repo: "sjawhar/legion", Number: 42, HeadSHA: headOne, Mergeable: record.MergeabilityMergeable,
					MergeState: record.MergeStateClean}))
				reviewerDecides(t, pool, engine, "approved", headOne, "own change approved again")
				cleanMergeState(t, pool, deployLink.Repo, deployLink.Number)
				mustSpend(t, "approve the current linked head", apply("approve-linked-again",
					reviewerReview(deployLink.Repo, deployLink.Number, linkedHead, "approved", 3)))
				if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Accepting {
					t.Fatalf("the fresh review left the join in %s, want accepting", got.Phase)
				}
			})
		}
	}
}

func TestAStoredJoinReopensAReviewWhoseLinkedHeadMoved(t *testing.T) {
	t.Parallel()
	for _, reviewerFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("reviewer-first=%t", reviewerFirst), func(t *testing.T) {
			pool, engine, root := joinRootInOrder(t, reviewerFirst)
			apply := applyFacts(t, pool, engine)
			mustSpend(t, "link the deployment pull request", apply("linked", linkEvent(t, pool, root.Key, "", 2, deployLink)))
			read := linkRead(root.Key, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "fix/deploy")
			read.HeadSHA = reviewLinkedHead
			mustSpend(t, "read the linked pull request", apply("read-linked", read))
			cleanMergeState(t, pool, deployLink.Repo, deployLink.Number)
			implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
			leaseJoinedReviewStart(t, pool, root.Key)
			reviewerDecides(t, pool, engine, "approved", headOne, "own change approved")
			mustSpend(t, "approve the linked pull request", apply("approve-linked",
				reviewerReview(deployLink.Repo, deployLink.Number, reviewLinkedHead, "approved", 2)))
			mustSpend(t, "move the linked head", apply("push-linked", intake.PullRequestSynchronized{
				Repo: deployLink.Repo, Number: deployLink.Number, Branch: "fix/deploy",
				HeadSHA: reviewLinkedHeadNext, UpdatedAt: linkedAt.AddDate(0, 0, 1)}))
			testerReports(t, pool, engine, root.Key, "pass", headOne, "test-1", 0)

			at := phase.Testing
			if reviewerFirst {
				at = phase.Reviewing
			}
			if got := issueOf(t, pool, engine, root.Key); got.Phase != at {
				t.Fatalf("the stale linked approval moved the join to %s, want %s", got.Phase, at)
			}
			if got := runningRoles(t, pool, engine, root.Key, at); !slices.Equal(got, []claim.Role{claim.RoleReviewer}) {
				t.Fatalf("the join's running roles = %v, want the reviewer alone: the tester's current-head pass stays", got)
			}
			if starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer); len(starts) != 2 ||
				!strings.Contains(starts[1].Task, "runs again on "+headOne) {
				t.Fatalf("the reviewer's starts = %+v, want a second start on %s", starts, headOne)
			}
			reviewerDecides(t, pool, engine, "approved", headOne, "own change approved again")
			cleanMergeState(t, pool, deployLink.Repo, deployLink.Number)
			mustSpend(t, "approve the new linked head", apply("approve-linked-again",
				reviewerReview(deployLink.Repo, deployLink.Number, reviewLinkedHeadNext, "approved", 3)))
			if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Accepting {
				t.Fatalf("the new linked approval left the join in %s, want accepting", got.Phase)
			}
		})
	}
}

func TestAJoinWaitsForReportsOnTheCurrentHeadBeforeReturning(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		tester        string
		review        string
		staleReviewer bool
		rerun         string
		want          phase.Phase
		target        int
		rounds        int
	}{
		{"stale tester fail and current approval", "fail", "approved", false, "pass", phase.Accepting, 0, 0},
		{"stale tester fail replaced by a new fail", "fail", "approved", false, "fail", phase.Implementing, 0, 0},
		{"stale tester pass and current changes", "pass", "changes_requested", false, "pass", phase.Implementing, 0, 1},
		{"stale reviewer changes and current pass", "pass", "changes_requested", true, "approved", phase.Accepting, 0, 0},
		{"stale reviewer approval and current fail", "fail", "approved", true, "approved", phase.Planning, 1, 0},
	} {
		for _, testerFirst := range []bool{true, false} {
			if tc.staleReviewer && testerFirst {
				continue // A stale review must have decided before the push, or its footer is refused.
			}
			t.Run(fmt.Sprintf("%s/tester-first=%t", tc.name, testerFirst), func(t *testing.T) {
				pool, engine, root := joinRoot(t)
				implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
				testHead, reviewHead := headOne, headTwo
				if tc.staleReviewer {
					testHead, reviewHead = headTwo, headOne
					reviewerDecides(t, pool, engine, tc.review, reviewHead, "old review")
				}
				seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
					Branch: claim.IssueBranch(root.Key), HeadSHA: headTwo, Failing: []string{}})
				tester := func() {
					returnTo := 0
					if tc.tester == "fail" {
						returnTo = 1
					}
					testerReports(t, pool, engine, root.Key, tc.tester, testHead, "test-1", returnTo)
				}
				reviewer := func() { reviewerDecides(t, pool, engine, tc.review, reviewHead, "current review") }
				switch {
				case tc.staleReviewer:
					tester()
				case testerFirst:
					tester()
					reviewer()
				default:
					reviewer()
					tester()
				}
				if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Testing {
					t.Fatalf("mixed-head reports moved %s to %s, want testing until the stale step reports again", root.Key, got.Phase)
				}
				staleRole := claim.RoleTester
				if tc.staleReviewer {
					staleRole = claim.RoleReviewer
				}
				if roles := runningRoles(t, pool, engine, root.Key, phase.Testing); !slices.Equal(roles, []claim.Role{staleRole}) {
					t.Fatalf("running roles = %v, want only the stale %s", roles, staleRole)
				}
				task := taskOf(t, pool, engine, root.Key)
				if task.JoinReturnTo != tc.target || task.Counts.Pass != 0 || task.Counts.Rounds != 0 {
					t.Fatalf("task after mixed-head reports = %+v, want target %d and no return or round", task, tc.target)
				}
				starts := roleStartsOf(t, pool, root.Key, staleRole)
				if len(starts) == 0 || !strings.Contains(starts[len(starts)-1].Task, "runs again on "+headTwo) {
					t.Fatalf("the stale step's starts = %+v, want a rerun on %s", starts, headTwo)
				}
				if tc.staleReviewer {
					reviewerDecides(t, pool, engine, tc.rerun, headTwo, "new review")
				} else {
					testerReports(t, pool, engine, root.Key, tc.rerun, headTwo, "test-2", 0)
				}
				if got := issueOf(t, pool, engine, root.Key); got.Phase != tc.want {
					t.Fatalf("after the common-head reports, phase = %s, want %s", got.Phase, tc.want)
				}
				counts := taskOf(t, pool, engine, root.Key).Counts
				if counts.Rounds != tc.rounds {
					t.Fatalf("rounds = %d, want %d", counts.Rounds, tc.rounds)
				}
				if tc.want == phase.Accepting {
					assertAcceptingOn(t, pool, engine, root.Key, headTwo)
				} else if counts.Pass != 1 {
					t.Fatalf("return count = %d, want one common-head return", counts.Pass)
				}
			})
		}
	}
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

// A join keeps the return target that a failed tester's report on the pull request's head names
// while a stale step of the join runs again, and discards the target of a stale tester's report.
// The plan `builder implementer tester+reviewer acceptance:owner` has a step of a deployment role
// of the type implementation before the built-in implementer, so a kept target lost to 0 returns
// the work to the builder, before the implementer the tester named, and a stale target kept
// returns it to the implementer, which the tester's report on the current head no longer names.
// Each case takes the two reports in both orders.
//
// The review route takes a review only on the pull request's head (its footer names the head it
// read), so a stale review that comes before the push is taken on its route, and one that the join
// takes after the tester's report on the new head is written on the reviewer's row and reported to
// the join as the route reports it (reportJoined).
func TestAJoinKeepsOnlyTheCurrentHeadTestersExplicitReturnTarget(t *testing.T) {
	t.Parallel()
	for _, staleTester := range []bool{false, true} {
		for _, testerFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("stale-tester=%t/tester-first=%t", staleTester, testerFirst), func(t *testing.T) {
				pool := migratedPool(t)
				engine := returnEngine()
				deployment := deploymentRoles()
				deployment.Roles["builder"] = plan.RoleDef{Name: "builder", Type: plan.TypeImplementation}
				engine.cfg.Deployment = deployment
				root := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
					Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
				seedIssue(t, pool, root)
				seedTreeLifecycle(t, pool, root.Key)
				pr := record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
					Branch: claim.IssueBranch(root.Key), HeadSHA: headOne, Failing: []string{}}
				seedPR(t, pool, pr)
				version := record.PlanVersion{Issue: root.Key, Generation: 1, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
					GivenBy: claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect)), GivenAt: stepClock}
				task := record.PlanTask{Issue: root.Key, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Build the widget.", State: record.TaskWaiting}
				builtin := plan.BuiltinRoles()
				steps := []record.PlanStep{
					{Role: "builder", Type: plan.TypeImplementation},
					{Role: "implementer", Type: builtin["implementer"].Type},
					{Role: "tester", Type: builtin["tester"].Type},
					{Role: "reviewer", Type: builtin["reviewer"].Type, Together: true},
					{Role: "acceptance", AgentKey: "owner", Type: builtin["acceptance"].Type},
				}
				for i := range steps {
					steps[i].Issue, steps[i].Generation, steps[i].Task, steps[i].Position = root.Key, 1, "a", i+1
				}
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return record.NewStore().PutPlan(t.Context(), tx, version, []record.PlanTask{task}, steps)
				})
				seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
				move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
				move(t, pool, engine, root.Key, TriggerStepPassed, record.TaskPlace{}, record.PhaseRow{})
				assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(2))
				implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")

				testHead := headTwo
				if staleTester {
					testHead = headOne
				}
				tester := func() { testerReports(t, pool, engine, root.Key, "fail", testHead, "test-1", 2) }
				pushed := func() {
					pr.HeadSHA = headTwo
					seedPR(t, pool, pr)
				}
				staleReviewTaken := func() {
					onTask(t, pool, engine, root.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
						rows, err := engine.store.Phases(ctx, tx, root.Key)
						if err != nil {
							return err
						}
						row := record.PhaseRowOf(rows, claim.RoleReviewer)
						row.Issue, row.Role = root.Key, claim.RoleReviewer
						row.Decision = &record.ReviewDecision{State: "approved", Head: headOne}
						if err := engine.store.PutPhase(ctx, tx, row); err != nil {
							return err
						}
						current, err := engine.store.PullRequest(ctx, tx, root.Key)
						if err != nil {
							return err
						}
						return engine.reportJoined(ctx, tx, s, s.walk.joinedPlace(claim.RoleReviewer), 0, current)
					})
				}
				switch {
				case staleTester && testerFirst:
					pushed()
					tester()
					reviewerDecides(t, pool, engine, "approved", headTwo, "current approval")
				case staleTester:
					pushed()
					reviewerDecides(t, pool, engine, "approved", headTwo, "current approval")
					tester()
				case testerFirst:
					pushed()
					tester()
					staleReviewTaken()
				default:
					reviewerDecides(t, pool, engine, "approved", headOne, "old approval")
					pushed()
					tester()
				}

				wantTarget, staleRole := 2, claim.RoleReviewer
				if staleTester {
					wantTarget, staleRole = 0, claim.RoleTester
				}
				if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Testing {
					t.Fatalf("mixed-head reports moved %s to %s, want testing until the stale step reports again", root.Key, got.Phase)
				}
				if got := taskOf(t, pool, engine, root.Key); got.JoinReturnTo != wantTarget || got.Counts.Pass != 0 || got.Counts.Rounds != 0 {
					t.Fatalf("task after the stale report = target %d, counts %+v; want target %d and no return: only a stale tester's target is discarded",
						got.JoinReturnTo, got.Counts, wantTarget)
				}
				if got := runningRoles(t, pool, engine, root.Key, phase.Testing); !slices.Equal(got, []claim.Role{staleRole}) {
					t.Fatalf("running roles = %v, want only the stale %s", got, staleRole)
				}
				if starts := roleStartsOf(t, pool, root.Key, staleRole); len(starts) == 0 || !strings.Contains(starts[len(starts)-1].Task, "runs again on "+headTwo) {
					t.Fatalf("the stale %s's starts = %+v, want a rerun on %s", staleRole, starts, headTwo)
				}

				if staleTester {
					testerReports(t, pool, engine, root.Key, "fail", headTwo, "test-2", 0)
					assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(1))
				} else {
					reviewerDecides(t, pool, engine, "approved", headTwo, "new approval")
					assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(2))
				}
				if got := taskOf(t, pool, engine, root.Key).Counts; got.Pass != 1 || got.Rounds != 0 {
					t.Fatalf("counts = %+v, want one return and no review round", got)
				}
			})
		}
	}
}
