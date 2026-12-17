package workflow

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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
						reviewerEntry := entryOf(t, pool, root.Key, claim.RoleReviewer).Entry.Entry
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
							if entryOf(t, pool, root.Key, claim.RoleReviewer).Entry.Entry != reviewerEntry || got.HandoffRecord != reviewer.HandoffRecord ||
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
	projected := projectedIssue(t, pool, root.Key)
	wait := projected.MergeWait
	if wait == nil || wait.WaitsOn != headOne || wait.MergeState != string(record.MergeStateUnknown) {
		t.Fatalf("the state's mergeWait of the reported join = %+v, want its wait on %s in %s", wait, headOne, record.MergeStateUnknown)
	}
	if len(projected.Tasks) != 1 || projected.Tasks[0].Phase != string(phase.Testing) ||
		projected.Tasks[0].MergeWait == nil || projected.Tasks[0].MergeWait.WaitsOn != headOne {
		t.Fatalf("the reported join's task state = %+v, want testing and the same wait on %s", projected.Tasks, headOne)
	}
}

// A wait on the own pull request cannot conceal a linked head or decision that invalidated an
// already reported review. Only the reviewer restarts; the tester's current-head pass stays. A
// move of the linked head is judged first (oweMoveRead): one that is no forward merge of main sets
// its approval to no. A push of the own head, in either order of its push and its synchronize,
// holds every report until the new head arrives and its move is judged; a plain commit then
// restarts both steps on that head, so no task runs a step again on the head the push left, and a
// forward merge of main restarts neither: the approval and the tester's pass carry to the new head (the owner's
// answers of 2026-12-19, joinedStands).
func TestAStoredJoinReopensAnInvalidatedReviewWhileAnotherPullRequestWaits(t *testing.T) {
	t.Parallel()
	for _, reviewerFirst := range []bool{false, true} {
		for _, changed := range []string{"linked-head", "linked-decision", "own-head/synchronize-first", "own-head/push-first", "own-head/merge-of-the-base"} {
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
						reviewerEntry := entryOf(t, pool, root.Key, claim.RoleReviewer).Entry.Entry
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
							got.Decision.State != "approved" || got.Decision.Head != reviewer.Decision.Head ||
							entryOf(t, pool, root.Key, claim.RoleReviewer).Entry.Entry != reviewerEntry {
							t.Fatalf("the push on its way changed the reported review from %+v to %+v", reviewer, got)
						}
						mustSpend(t, "the own head arrives", apply("synchronize-own", arrived))
					} else {
						mustSpend(t, "the own head arrives", apply("synchronize-own", arrived))
						mustSpend(t, "deliver the push after its synchronize", apply("push-own", push))
					}
					merged := order == "merge-of-the-base"
					mustSpend(t, "judge the own move", apply("judged-own", moveJudged(merged, [2]string{headOne, headTwo})))
					if merged {
						// CI settles the new head and GitHub answers it clean, which judges the join
						// again (settleJoin): both reports stand at the new head, so neither step runs
						// again and the join advances.
						mustSpend(t, "CI settles the new head", apply("settled-own", intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42,
							HeadSHA: headTwo, Generation: 2, Snapshot: "settled-" + headTwo, CheckRuns: []record.AttemptRun{{Name: "ci", ID: 2}},
							Failing: []string{}, Cancelled: []string{}}))
						zero := 0
						mustSpend(t, "GitHub answers the new head clean", apply("own-clean-at-merge", intake.PullRequestMergeability{
							Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headTwo, Mergeable: record.MergeabilityMergeable,
							MergeState: record.MergeStateClean, HeadChecks: record.HeadChecksConcluded, ReviewsRequested: &zero}))
						for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
							if starts := roleStartsOf(t, pool, root.Key, role); len(starts) != 1 {
								t.Fatalf("after a merge of the base into the own head the %s started %d times, want its first alone", role, len(starts))
							}
						}
						if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Accepting {
							t.Fatalf("after GitHub answered the merged head clean the join stands in %s, want accepting: both reports stand there", got.Phase)
						}
						return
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
					mustSpend(t, "judge the linked move a plain commit", apply("judged-linked",
						movesJudgedOn(deployLink.Repo, deployLink.Number, false, [2]string{reviewLinkedHead, linkedHead})))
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

// A move of a linked head after the join's review is judged before it decides anything, in either
// order of the join's reports (oweMoveRead; the join holds the reviewer's step, so its approval
// carries, approvalCarries). A move judged no forward merge of main sets the linked approval to no:
// only the reviewer restarts, and the tester's current-head pass stays. A forward merge of main keeps
// the linked approval yes at the new head (the owner's answer of 2026-12-19): nobody restarts.
func TestAStoredJoinReopensAReviewWhoseLinkedHeadMoved(t *testing.T) {
	t.Parallel()
	for _, reviewerFirst := range []bool{false, true} {
		for _, forward := range []bool{false, true} {
			t.Run(fmt.Sprintf("reviewer-first=%t/merge-of-the-base=%t", reviewerFirst, forward), func(t *testing.T) {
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
				if got := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number).MoveReads; len(got) != 1 || got[0].Forward != nil {
					t.Fatalf("after the linked move its move reads are %+v, want the one move owed", got)
				}
				mustSpend(t, "judge the linked move", apply("judged-linked",
					movesJudgedOn(deployLink.Repo, deployLink.Number, forward, [2]string{reviewLinkedHead, reviewLinkedHeadNext})))
				testerReports(t, pool, engine, root.Key, "pass", headOne, "test-1", 0)

				at := phase.Testing
				if reviewerFirst {
					at = phase.Reviewing
				}
				if forward {
					if starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer); len(starts) != 1 {
						t.Fatalf("after a merge of the base into the linked head the reviewer started %d times, want its first alone", len(starts))
					}
					linked := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number)
					if !classify.ApprovalStands(*linked) {
						t.Fatalf("after a merge of the base into the linked head its approval %+v does not stand at %s", linked.ReviewDecision, linked.HeadSHA)
					}
					return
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
}
