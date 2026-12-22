package workflow

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// storedJoinAt is the root on its explicitly stored joined plan, standing at the group of
// tester+reviewer at steps 3 and 4 of task default (defaultAtJoin), with both steps' reports taken
// by the group as a release before the workflow core wrote them (record.Store.ReportJoinedStep),
// and its pull request #42 at headTwo, merged to main where merged and open otherwise, at a merge
// state GitHub would merge from. tester and reviewer edit the two steps' phases rows as the store
// holds them.
func storedJoinAt(t *testing.T, merged bool, tester, reviewer func(*record.PhaseRow)) (*pgxpool.Pool, *Engine, record.Issue) {
	t.Helper()
	pool := migratedPool(t)
	engine := returnEngine()
	root, _ := defaultAtJoin(t, pool, engine)
	pr := record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42, Branch: claim.IssueBranch(root.Key),
		Base: "main", HeadSHA: headTwo, Failing: []string{}, Cancelled: []string{}, CheckRuns: []record.AttemptRun{},
		Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean}
	if merged {
		pr.State, pr.MergeSHA = record.PullRequestMerged, "merge"
	}
	seedPR(t, pool, pr)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		rows, err := records.Phases(ctx, tx, root.Key)
		if err != nil {
			return err
		}
		for _, step := range []struct {
			role  claim.Role
			place int
			edit  func(*record.PhaseRow)
		}{{claim.RoleTester, 3, tester}, {claim.RoleReviewer, 4, reviewer}} {
			row, _ := record.StepRowOf(rows, step.role, defaultTask, step.place)
			row.Issue, row.Role, row.StepTask, row.StepPlace = root.Key, step.role, defaultTask, step.place
			step.edit(&row)
			if err := records.PutPhase(ctx, tx, row); err != nil {
				return err
			}
			if err := records.ReportJoinedStep(ctx, tx, root.Key, root.Generation, defaultTask, step.place, 0); err != nil {
				return err
			}
		}
		return nil
	})
	if reported := tasksOf(t, pool, engine, root.Key)[defaultTask].JoinReported; !slices.Equal(reported, []int{3, 4}) {
		t.Fatalf("setup: the group of %s took the reports of steps %v, want both, 3 and 4", root.Key, reported)
	}
	return pool, engine, root
}

// aComment is a maintainer's comment on #42 at headTwo: it decides nothing, and its fact settles
// the review round of the root's task as it stands (settleReview).
var aComment = intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 9, State: "commented", CommitID: headTwo, HeadSHA: headTwo,
	Author: "maintainer", AuthorCanWrite: true, Body: "a note"}

// latestEntry is the entry the latest start of role key's outbox holds names, 0 for none: a start
// replaces a pending start of the same plan task (record.SuperviseRequest.PlanTask), so a start
// again is read by its entry, not by the count of rows.
func latestEntry(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role) int64 {
	t.Helper()
	starts := roleStartsOf(t, pool, key, role)
	if len(starts) == 0 {
		return 0
	}
	return starts[len(starts)-1].Entry
}

// The root stands at the group of tester+reviewer (storedJoinAt), each step's report taken: the
// tester passed at headTwo, and the reviewer completed with its verdict pass at headTwo, its row
// holding the review App's approval of headOne, which a push to headTwo set aside. A maintainer's
// comment settles the round.
//
// With #42 open, GitHub decides the review step: the approval of another head than #42's no longer
// ends the round, so the workflow core takes the reviewer's report back and starts it again, at its
// next entry, on headTwo, the task standing at the group in testing (the core's rerunMembers).
//
// With #42 merged to main at headTwo, the task's own work is on main, so no review on GitHub decides
// its review step: the reviewer's completed report alone does.
// The group reads the reviewer's pass at headTwo, the head its completion reported, and moves on to
// accepting, starting no reviewer again.
//
// The faults it catches: the group of work on main read by GitHub's round, which restarts a
// reviewer of work on main on a set-aside approval and holds the group on a round GitHub no longer
// decides; and a restart that owes the next entry while the start opens the run at the old one
// ("the core owes entry 2, and the engine's start left that place's run at entry 1").
func TestAStaleApprovalRestartsAJoinedReviewerUnlessItsWorkIsOnMain(t *testing.T) {
	t.Parallel()
	for _, merged := range []bool{true, false} {
		name := "#42 merged to main"
		if !merged {
			name = "control: #42 open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, engine, root := storedJoinAt(t, merged,
				func(row *record.PhaseRow) {
					row.HandoffCommit, row.HandoffRecord, row.HandoffVersion, row.Verdict, row.Summary = headTwo, "test-1", 1, "pass", "tested"
					row.CompletedAt = stepClock
				},
				func(row *record.PhaseRow) {
					row.HandoffCommit, row.HandoffRecord, row.HandoffVersion, row.Verdict, row.Summary = headTwo, "review-1", 1, "pass", "reviewed"
					row.CompletedAt = stepClock
					row.Decision = &record.ReviewDecision{State: "approved", Head: headOne}
				})
			before := latestEntry(t, pool, root.Key, claim.RoleReviewer)
			applyRefusingNothing(t, pool, engine, aComment)
			got, after := issuePhase(t, pool), latestEntry(t, pool, root.Key, claim.RoleReviewer)
			reported := tasksOf(t, pool, engine, root.Key)[defaultTask].JoinReported
			if !merged {
				if got != phase.Testing || after != before+1 || slices.Contains(reported, 4) {
					t.Fatalf("with #42 open, after the comment the issue is in %s, the reviewer's latest start names entry %d (before %d), the group holds the reports of %v; "+
						"want the group in testing, the reviewer started again at entry %d, its report taken back: GitHub decides the step", got, after, before, reported, before+1)
				}
				return
			}
			if got != phase.Accepting || after != before {
				t.Fatalf("with #42 merged to main, after the comment the issue is in %s and the reviewer's latest start names entry %d (before %d), the group holding the "+
					"reports of %v; want accepting and no start: the reviewer's report at headTwo decides its step, not GitHub's round", got, after, before, reported)
			}
		})
	}
}

// A restart of a step of a group whose start waits for its agent leaves it in the agent queue: the
// workflow core holds that start, and it starts when its agent is free. Tasks b,
// `implementer:k`, and c, `implementer tester+reviewer:k`, run at their implementer's steps, and
// z, a tester's, needs both. c's implementer passes: c enters its group at the tester, whose start
// is owed, and its reviewer's step waits for k, which does b's step. The operator restarts the
// reviewer: no start of the reviewer reaches k while k works b, and the reviewer's wait stays in
// the queue the core loads. The control is the tester's restart, a member that runs: its start
// is sent again.
//
// The fault it catches is the retry's engine-side restart of each unreported step of a group
// (stepsToStart, then restart), which sends a waiting member's start beside its queue: two starts
// of one agent.
func TestARestartOfAJoinedStepThatWaitsForItsAgentLeavesItWaiting(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "b", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "c", steps: []string{"implementer", "tester", plan.JoinMark + "reviewer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"b", "c"}, state: record.TaskWaiting})
	seedTaskPRs(t, pool, root.Key, "c")
	taskMoves(t, pool, engine, root.Key, "c", TriggerImplementationReady, "")
	waits := func(when string) {
		t.Helper()
		s := committedCoreState(t, pool, engine, root.Key)
		if !slices.ContainsFunc(s.AgentWaiters, func(w coreworkflow.AgentWaiter) bool { return w.Task == "c" && w.Place == 3 && w.Episode != 0 }) {
			t.Fatalf("c's joined reviewer %s does not wait for k at its place 3 in the loaded state (waiters %+v)", when, s.AgentWaiters)
		}
	}
	waits("after c's implementer")
	reviewers := len(roleStartsOf(t, pool, root.Key, claim.RoleReviewer))
	tester := newestStart(t, pool, root.Key, claim.RoleTester)

	if result := applyFacts(t, pool, engine)("restart-reviewer", intake.RestartPhase{Issue: root.Key, Role: claim.RoleReviewer}); result.Refusal != nil {
		t.Logf("the reviewer's restart was refused: %+v", *result.Refusal)
	}
	if got := len(roleStartsOf(t, pool, root.Key, claim.RoleReviewer)); got != reviewers {
		t.Fatalf("after the reviewer's restart its starts number %d, want %d: a step that waits for its agent starts when the agent is free, not beside its wait", got, reviewers)
	}
	waits("after the reviewer's restart")

	applyRefusingNothing(t, pool, engine, intake.RestartPhase{Issue: root.Key, Role: claim.RoleTester})
	if again := newestStart(t, pool, root.Key, claim.RoleTester); again.Task == tester.Task {
		t.Fatalf("control: after the tester's restart its newest start is the one c's entry sent (%q), want its start sent again with the restart's task", again.Task)
	}
}

func TestAJoinedReviewerWaitingForItsAgentDoesNotBlockTheEarlierWaiter(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		enter      [3]string
		wantJoined bool
	}{
		{"joined reviewer starts first", [3]string{"joined", "holder", "earlier"}, true},
		{"joined reviewer waits behind the serial reviewer", [3]string{"holder", "earlier", "joined"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine, _ := waitEngine()
			root := stepRoot(t, pool, phase.Implementing)
			seedKeyed(t, pool, root.Key, root.Generation,
				keyedTask{id: "holder", steps: []string{"implementer", "reviewer:x"}, state: record.TaskRunning, place: stepPlace(1)},
				keyedTask{id: "joined", steps: []string{"implementer", "tester", plan.JoinMark + "reviewer:x"}, state: record.TaskRunning, place: stepPlace(1)},
				keyedTask{id: "earlier", steps: []string{"implementer", "reviewer:x"}, state: record.TaskRunning, place: stepPlace(1)},
				keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"holder", "joined", "earlier"}, state: record.TaskWaiting})
			seedTaskPRs(t, pool, root.Key, "holder", "joined", "earlier")
			assertSupportedPlan(t, pool, root.Key, root.Generation)

			for _, task := range tc.enter {
				taskMoves(t, pool, engine, root.Key, task, TriggerImplementationReady, "")
			}
			first, next, last := tc.enter[0], tc.enter[1], tc.enter[2]
			assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleReviewer), first)
			assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleTester), "joined")
			waitPlace := func(task string) record.TaskPlace {
				if task == "joined" {
					return stepPlace(3)
				}
				return stepPlace(2)
			}
			assertNothingStarted(t, pool, root.Key, next, waitPlace(next))
			assertNothingStarted(t, pool, root.Key, last, waitPlace(last))

			running := issueOf(t, pool, engine, root.Key).Running
			joined := slices.ContainsFunc(running, func(step record.RunningStep) bool {
				return step.Task == "joined" && step.Role == claim.RoleReviewer
			})
			if joined != tc.wantJoined {
				t.Errorf("the record lists joined's reviewer as running = %t, want %t (running steps: %+v)", joined, tc.wantJoined, running)
			}
			state := committedCoreState(t, pool, engine, root.Key)
			var queued []string
			for _, waiter := range state.AgentWaiters {
				if waiter.Agent == "x" && waiter.Episode != 0 {
					queued = append(queued, waiter.Task)
				}
			}
			if !slices.Equal(queued, []string{next, last}) {
				t.Fatalf("agent x's queue is %v, want [%s %s]", queued, next, last)
			}

			if tc.wantJoined {
				mustTake(t, "request for changes on the joined review", applyFacts(t, pool, engine)("reject-joined", intake.PullRequestReview{
					Repo: root.Repo, Number: 45, ID: 1, State: "changes_requested", CommitID: "head-joined", HeadSHA: "head-joined",
					Author: "maintainer", AuthorCanWrite: true, Body: "Please change the implementation.",
				}))
			} else {
				taskMoves(t, pool, engine, root.Key, first, TriggerReviewApproved, "")
			}
			assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleReviewer), next)
			assertNothingStarted(t, pool, root.Key, last, waitPlace(last))

			taskMoves(t, pool, engine, root.Key, next, TriggerReviewApproved, "")
			assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleReviewer), last)
		})
	}
}

func TestAJoinedReviewerWhoseRoundEndsWhileWaitingDoesNotStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, review string }{
		{name: "request for changes", review: "changes_requested"},
		{name: "comment leaves the round open", review: "commented"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine, logged := waitEngine()
			root := stepRoot(t, pool, phase.Implementing)
			seedKeyed(t, pool, root.Key, root.Generation,
				keyedTask{id: "b", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
				keyedTask{id: "c", steps: []string{"implementer", "tester", plan.JoinMark + "reviewer:k"}, state: record.TaskRunning, place: stepPlace(1)},
				keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"b", "c"}, state: record.TaskWaiting})
			seedTaskPRs(t, pool, root.Key, "c")
			assertSupportedPlan(t, pool, root.Key, root.Generation)
			taskMoves(t, pool, engine, root.Key, "c", TriggerImplementationReady, "")
			before := committedCoreState(t, pool, engine, root.Key)
			isReviewWait := func(w coreworkflow.AgentWaiter) bool {
				return w.Task == "c" && w.Place == 3 && w.Role == coreworkflow.Reviewer && w.Episode != 0
			}
			if !slices.ContainsFunc(before.AgentWaiters, isReviewWait) {
				t.Fatalf("reviewer's start was never held: waits = %+v", before.AgentWaiters)
			}
			assertNothingStarted(t, pool, root.Key, "c", stepPlace(3))
			mustTake(t, "the maintainer's review", applyFacts(t, pool, engine)("review-while-c-waits", intake.PullRequestReview{
				Repo: "sjawhar/legion", Number: 44, ID: 1, State: tc.review, CommitID: "head-c", HeadSHA: "head-c",
				Author: "maintainer", AuthorCanWrite: true, Body: "The maintainer reviewed this head.", SubmittedAt: stepClock,
			}))
			took := tc.review == "changes_requested"
			task := tasksOf(t, pool, engine, root.Key)["c"]
			if task.Place != stepPlace(2) || slices.Contains(task.JoinReported, 3) != took {
				row, _ := record.StepRowOf(issuePhases(t, pool, root.Key), claim.RoleReviewer, "c", 3)
				t.Fatalf("after the review c stands at %+v with reports %v and decision %+v, want it at the join with reviewer taken = %t; workflow log:\n%s",
					task.Place, task.JoinReported, row.Decision, took, logged.String())
			}
			taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")
			after := committedCoreState(t, pool, engine, root.Key)
			if slices.ContainsFunc(after.AgentWaiters, isReviewWait) {
				t.Errorf("reviewer's held start survived the agent's release: waits = %+v", after.AgentWaiters)
			}
			if took {
				assertNothingStarted(t, pool, root.Key, "c", stepPlace(3))
			} else {
				assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleReviewer), "c")
			}
		})
	}
}
