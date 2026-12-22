package workflow

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The pass lists GitHub before it applies what it found, and the record can change in between, so
// the workflow tells the architect a pull request is missing only while the issue still waits for
// one at the completion the pass named: in implementing, its implementer's handoff at that commit,
// and no open or merged pull request recorded. A pull request recorded closed is not an open one;
// one recorded merged told the architect (pr-merged), and a completion moves the issue on it. One
// recorded merged into another issue's branch (record.PullRequest.MergedIntoIssueBase) is no merge
// of the issue, which no completion moves on (record.LetsImplementationMove), so the issue still
// waits for a pull request of its own and is told.
func TestAMissingPullRequestIsToldOnlyWhileTheCompletionWaitsForOne(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		phase    phase.Phase
		handoff  string
		recorded record.PullRequestState
		stacked  bool
		told     bool
	}{
		{"the completion waits with no pull request", phase.Implementing, "handoff", "", false, true},
		{"the completion waits with its pull request closed", phase.Implementing, "handoff", record.PullRequestClosed, false, true},
		{"the completion waits with its pull request merged into another issue's branch", phase.Implementing, "handoff", record.PullRequestMerged, true, true},
		{"an open pull request is recorded since", phase.Implementing, "handoff", record.PullRequestOpen, false, false},
		{"its pull request merged since", phase.Implementing, "handoff", record.PullRequestMerged, false, false},
		{"the implementer completed again at another commit", phase.Implementing, "later", "", false, false},
		{"the issue moved on", phase.Testing, "handoff", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION",
				Title: "root", Phase: tc.phase, Generation: 1, Status: "in_progress", Rank: "U"}, tc.phase)
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim", HandoffCommit: tc.handoff})
			if tc.recorded != "" {
				pr := record.PullRequest{State: tc.recorded, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: "handoff", Failing: []string{}}
				if tc.stacked {
					pr.Base, pr.MergedIntoIssueBase = "legion/LEGION-300", true
				}
				seedPR(t, pool, pr)
			}
			fact := intake.PullRequestMissing{Issue: "LEGION-208", Repo: "sjawhar/legion", Branch: "legion/LEGION-208", HandoffCommit: "handoff"}
			if _, err := intake.ApplyFact(context.Background(), countedFixturePool(pool), "github", "missing", fact, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("apply the missing pull request: %v", err)
			}
			if told := slices.Contains(noticeKinds(t, pool, "LEGION-208"), "pull-request-missing"); told != tc.told {
				t.Fatalf("pull-request-missing told: %v, want %v (notices %v)", told, tc.told, noticeKinds(t, pool, "LEGION-208"))
			}
		})
	}
}

// A linked pull request can share the task's branch name without being its own pull request.
// Suppressing the missing-pull-request notice on that linked row would strand the completion.
func TestAMissingPullRequestIsToldBesideALinkedOneOfAnotherRepositoryOnItsBranch(t *testing.T) {
	t.Parallel()
	const key, repo = "LEGION-208", "acme/widgets"
	branch := claim.IssueBranch(key)
	link := record.PullRequestLink{Repo: "acme/gadgets", Number: 7}
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: key, Repo: repo, DefaultBranch: "main", GitHubRepo: repo, Tree: key, Project: "LEGION",
		Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
	seedPhase(t, pool, record.PhaseRow{Issue: key, Role: claim.RoleImplementer, Claim: "implement-claim", HandoffCommit: "handoff"})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().ReplacePullRequestLinks(t.Context(), tx, key, []record.PullRequestLink{link})
	})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: link.Repo, Number: link.Number, Branch: branch, Base: "main",
		HeadSHA: "head-7", Failing: []string{}})
	if pr := storedPullRequest(t, pool, link.Repo, link.Number); pr == nil || !pr.Linked || pr.State != record.PullRequestOpen || pr.Branch != branch {
		t.Fatalf("premise: acme/gadgets#7 is %+v, want it open on %s and linked by %s", pr, branch, key)
	}
	fact := intake.PullRequestMissing{Issue: key, Repo: repo, Branch: branch, HandoffCommit: "handoff"}
	if _, err := intake.ApplyFact(context.Background(), countedFixturePool(pool), "github", "missing", fact, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the missing pull request: %v", err)
	}
	if !slices.Contains(noticeKinds(t, pool, key), "pull-request-missing") {
		t.Fatalf("after GitHub showed no pull request of %s on %s the notices of %s are %v, want pull-request-missing: acme/gadgets#7 is no pull request of %s",
			repo, branch, key, noticeKinds(t, pool, key), repo)
	}
}

// An implementer's completion the workflow holds for a pull request at its own commit is told to
// the architect as a missing pull request is (pull-request-missing) when the pull request it waits
// on stands at another head: one recorded there after the completion, by its opened or by a push,
// and one the record held there when a completion the route applied with GitHub unread arrived.
// The reason names both heads and what moves the issue on in a way the `legion` tool takes: where
// the pull request's head holds the completion's commit, the implementer stands on that head and
// completes there; where the commit is newer, it carries the pull request with an empty commit,
// pushes it and completes there. A synchronize that moves no head tells nothing
// again, and the push of the completion's commit moves the issue on and tells nothing.
func TestAHeldCompletionIsToldWhenItsPullRequestStandsAtAnotherHead(t *testing.T) {
	t.Parallel()
	const handoff, pushed, later = "handoff", "pushed", "later"
	opened := time.Date(2026, 10, 26, 19, 30, 0, 0, time.UTC)
	told := func(t *testing.T, pool *pgxpool.Pool) []string {
		t.Helper()
		return outboxStrings(t, pool, "select payload->>'reason' from outbox where kind = 'notice' and issue = $1 and payload->>'kind' = 'pull-request-missing' order by id", "LEGION-208")
	}
	namesBoth := func(t *testing.T, reason, head string) {
		t.Helper()
		for _, want := range []string{"implementer completed at " + handoff, "is open at " + head,
			"if " + head + " holds " + handoff + ", to stand on it", "`jj -R \"$LEGION_WORKSPACE\" new 'exactly(remote_bookmarks(exact:\"legion/LEGION-208\", exact:\"origin\"), 1)'`), and complete again with a report whose `head` is " + head,
			"if " + handoff + " is newer, GitHub did not move the pull request onto the push", "-m 'LEGION-208: carry the pull request to the pushed commit'"} {
			if !strings.Contains(reason, want) {
				t.Fatalf("the pull-request-missing notice says %q, want it to say %q", reason, want)
			}
		}
	}
	seed := func(t *testing.T, implementer record.PhaseRow) *pgxpool.Pool {
		t.Helper()
		pool := migratedPool(t)
		seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION",
			Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
		seedPhase(t, pool, implementer)
		return pool
	}
	t.Run("a pull request recorded at another head after the completion", func(t *testing.T) {
		t.Parallel()
		implementer := wakeTokenOf(t, "LEGION-208", claim.RoleImplementer)
		pool := seed(t, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer})
		engine := testEngine(config.DesignGateRootIssues, nil)
		synchronized := func(before, head string, after time.Duration) intake.Fact {
			return intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Base: "main", Before: before, HeadSHA: head, UpdatedAt: opened.Add(after)}
		}
		// The completion before any pull request is held for one at its commit.
		applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer,
			Claim: implementer, Summary: "implemented", Commit: handoff, HandoffRecord: "implement-1", HandoffVersion: 1})
		assertPhase(t, pool, phase.Implementing)
		applyRefusingNothing(t, pool, engine, intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Base: "main", HeadSHA: pushed, UpdatedAt: opened})
		assertPhase(t, pool, phase.Implementing)
		reasons := told(t, pool)
		if len(reasons) != 1 {
			t.Fatalf("after #42 opened at %s the architect was told pull-request-missing %d times, want once: %q", pushed, len(reasons), reasons)
		}
		namesBoth(t, reasons[0], pushed)

		// The synchronize of the head the record holds moves nothing and tells nothing again; the
		// one that moves it to another head tells that head.
		applyRefusingNothing(t, pool, engine, synchronized("", pushed, time.Minute), synchronized(pushed, later, 2*time.Minute))
		assertPhase(t, pool, phase.Implementing)
		if reasons = told(t, pool); len(reasons) != 2 {
			t.Fatalf("after a synchronize at %s and one to %s the architect was told pull-request-missing %d times, want twice, once for the opened and once for the move: %q", pushed, later, len(reasons), reasons)
		}
		namesBoth(t, reasons[1], later)

		applyRefusingNothing(t, pool, engine, synchronized(later, handoff, 3*time.Minute))
		assertPhase(t, pool, phase.Testing)
		if reasons = told(t, pool); len(reasons) != 2 {
			t.Fatalf("after #42 moved to %s the architect was told pull-request-missing %d times, want the two before it: %q", handoff, len(reasons), reasons)
		}
	})
	t.Run("a completion applied with GitHub unread on a pull request recorded at another head", func(t *testing.T) {
		t.Parallel()
		implementer := wakeTokenOf(t, "LEGION-208", claim.RoleImplementer)
		pool := seed(t, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer})
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208",
			HeadSHA: pushed, HeadUpdatedAt: opened, Failing: []string{}})
		applyRefusingNothing(t, pool, testEngine(config.DesignGateRootIssues, nil), intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer,
			Claim: implementer, Summary: "implemented", Commit: handoff, HandoffRecord: "implement-1", HandoffVersion: 1, GitHubUnread: true})
		assertPhase(t, pool, phase.Implementing)
		reasons := told(t, pool)
		if len(reasons) != 1 {
			t.Fatalf("after the unread completion at %s the architect was told pull-request-missing %d times, want once: %q", handoff, len(reasons), reasons)
		}
		namesBoth(t, reasons[0], pushed)
	})
}

func TestAGitHubHeadReleasesAHeldImplementerJoinedToAPlanner(t *testing.T) {
	t.Parallel()
	root := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U"}
	pool, engine := migratedPool(t), returnEngine()
	seedIssue(t, pool, root)
	seedTreeLifecycle(t, pool, root.Key)
	pr := joinPullRequest(root.Key, headOne)
	pr.Base = root.DefaultBranch
	seedPR(t, pool, pr)
	plannerPR := pr
	plannerPR.Number, plannerPR.Base = 43, "other-base"
	seedPR(t, pool, plannerPR)
	steps := reviewJoinSteps(root.Key, root.Generation, "a", false)[:3]
	steps[1].Together = true
	seedPlanSteps(t, pool, root.Key, root.Generation, steps)
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	planner := claim.Token(treeRoleToken(t, root.Key, claim.RolePlanner))
	applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Issue: root.Key, Generation: 1, Task: "a",
		Role: claim.RolePlanner, Claim: planner, Commit: headTwo,
		Summary: "planned", HandoffRecord: "plan-1", HandoffVersion: 1})
	report := implementerCompletion(t, root.Key, headTwo, "implement-1")
	report.Task, report.GitHubUnread = "a", true
	applyRefusingNothing(t, pool, engine, report)
	task := taskOf(t, pool, engine, root.Key)
	checkHeld := func() {
		t.Helper()
		got := taskOf(t, pool, engine, root.Key)
		if got.Place != stepPlace(1) || !slices.Equal(got.JoinReported, []int{1}) {
			t.Fatalf("task is at %+v with reports %v; want only the planner's report taken", got.Place, got.JoinReported)
		}
	}
	checkHeld()
	// A taken report can leave its run open until the group moves. Give this case a
	// recorded prior planner run, and verify both bindings before either webhook.
	prior := seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{
		Task: "a", Kind: record.PlaceStep, Place: 1,
	}, planner, record.RunEntry{Entry: 1, Task: "plan the change"}, stepClock, false)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(t.Context(), `update step_starts set pr_repo = $2, pr_number = $3
			where issue = $1 and generation = 1 and task = 'a' and kind = 'step' and place = 1 and run = 'ended' and starts = $4`,
			root.Key, plannerPR.Repo, plannerPR.Number, prior.Ref.Starts())
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			t.Fatalf("bound %d planner runs; want exactly one ended run", tag.RowsAffected())
		}
		for _, want := range []struct{ place, number int }{{1, plannerPR.Number}, {2, pr.Number}} {
			named, ran, err := engine.store.LatestRunPullRequest(t.Context(), tx, task.ID, stepPlace(want.place))
			if err != nil || !ran || named == nil || named.Number != want.number {
				t.Fatalf("run at place %d names %+v (found %t, error %v); want #%d", want.place, named, ran, err, want.number)
			}
		}
		return nil
	})
	applyRefusingNothing(t, pool, engine, intake.PullRequestSynchronized{Repo: plannerPR.Repo, Number: plannerPR.Number,
		Branch: plannerPR.Branch, Base: plannerPR.Base, Before: headOne, HeadSHA: headTwo, UpdatedAt: stepClock.Add(time.Minute)})
	if got := storedPullRequest(t, pool, plannerPR.Repo, plannerPR.Number); got == nil || got.HeadSHA != headTwo {
		t.Fatalf("planner's pull request after synchronize = %+v; want its head recorded at %s", got, headTwo)
	}
	checkHeld()
	applyRefusingNothing(t, pool, engine, intake.PullRequestSynchronized{Repo: pr.Repo, Number: pr.Number, Branch: pr.Branch,
		Base: root.DefaultBranch, Before: headOne, HeadSHA: headTwo, UpdatedAt: stepClock.Add(2 * time.Minute)})
	if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Testing {
		t.Fatalf("the pull request synchronized to %s but %s stayed in %s; want testing", headTwo, root.Key, got.Phase)
	}
}

func TestAClosedPullRequestRetiresTheBusyJoinedImplementersPriorRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		busy, promoted bool
	}{
		{name: "agent already queued", busy: true},
		{name: "agent already queued after promotion recorded its run", busy: true, promoted: true},
		{name: "agent free control"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine, _ := waitEngine()
			root := stepRoot(t, pool, phase.Planning)
			seedKeyed(t, pool, root.Key, root.Generation,
				keyedTask{id: "a", steps: []string{"planner", plan.JoinMark + "implementer:k", "tester"}, state: record.TaskRunning, place: stepPlace(1)},
				keyedTask{id: "b", steps: []string{"implementer:k"}, state: record.TaskWaiting},
				keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().DeletePullRequest(t.Context(), tx, root.Repo, 42)
			})
			seedTaskPRs(t, pool, root.Key, "a", "b")
			assertSupportedPlan(t, pool, root.Key, root.Generation)
			onTask(t, pool, engine, root.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				return engine.start(ctx, tx, s, claim.RolePlanner, record.WaitedStart{}, taskPull{})
			})
			deliverStart(t, pool, root.Key, "a", claim.RoleImplementer)
			prior := taskRoleRun(t, pool, engine, root.Key, "a", claim.RoleImplementer)
			report := completedBy(t, root.Key, claim.RoleImplementer, "k", "a", "")
			report.Entry = prior.Entry.Entry
			if tc.promoted {
				onTask(t, pool, engine, root.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
					return engine.EndRun(ctx, tx, s.issue, prior)
				})
				onStored(t, pool, engine, root.Key, engine.StartStepRecord)
				report.Entry = 0
			}
			report.Commit, report.HandoffRecord, report.GitHubUnread = "unseen-a", "held-implementation-a", true
			mustTake(t, "the hold at an unread head", completeRaw(t, pool, engine, "hold-a", report))
			if tc.busy {
				coreWait(t, pool, engine, root.Key, "b", stepPlace(1), claim.RoleImplementer)
			}
			before := committedCoreState(t, pool, engine, root.Key)
			isImplementation := func(r coreworkflow.OpenRun) bool {
				return r.Task == "a" && r.Place == 2 && r.Role == coreworkflow.Implementer && r.Generation == int64(root.Generation)
			}
			isPriorRun := func(r coreworkflow.OpenRun) bool {
				return isImplementation(r) && r.Entry == report.Entry
			}
			if !slices.ContainsFunc(before.OpenRuns, isPriorRun) || !slices.ContainsFunc(before.Rows, func(r coreworkflow.Row) bool {
				return r.Task == "a" && r.Place == 2 && r.Commit == report.Commit && r.Completed != 0
			}) {
				t.Fatal("the joined implementation needs both a held completion and its open run before the close")
			}
			if tc.promoted && !slices.ContainsFunc(before.Runs, func(r coreworkflow.Run) bool {
				return r.Task == "a" && r.Place == 2 && r.Role == coreworkflow.Implementer && r.Entry > 0 && r.Entry == prior.Entry.Entry
			}) {
				t.Fatalf("the zero-entry open run needs a different stored entry for its member: %+v", before.Runs)
			}
			pr := pullRequestsOf(t, pool, root.Key)[44]
			closedAt := stepClock.Add(time.Minute)
			mustTake(t, "the own pull request close", applyFactsRaw(t, pool, engine)("close-a", intake.PullRequestClosed{
				Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, UpdatedAt: closedAt, ClosedAt: closedAt,
			}))
			after := committedCoreState(t, pool, engine, root.Key)
			waited := slices.ContainsFunc(after.AgentWaiters, func(w coreworkflow.AgentWaiter) bool {
				return w.Task == "a" && w.Place == 2 && w.Episode != 0
			})
			if waited != tc.busy || slices.ContainsFunc(after.OpenRuns, isImplementation) == tc.busy ||
				slices.ContainsFunc(after.OpenRuns, isPriorRun) {
				t.Fatalf("after close: a/2 waits = %t, open runs %+v; want prior run %d ended and a/2 wait = %t",
					waited, after.OpenRuns, report.Entry, tc.busy)
			}
		})
	}
}

// A pull request event of a task that has left implementing moves nothing and tells nothing: only
// a task that stands in implementing on its implementer's held completion moves on its own pull
// request at that completion's commit, and only there is a pull request at another head told. The
// workflow core's pull_request rule decides both from where the task stands, for every phase the
// event comes in, so a synchronize to another head, one back to the completion's commit and a reopen
// at that commit, each while the task stands in testing, leave it in testing and tell the architect
// nothing.
func TestAPullRequestEventPastImplementingMovesAndTellsNothing(t *testing.T) {
	t.Parallel()
	const handoff, later = "handoff", "later"
	opened := time.Date(2026, 10, 26, 19, 30, 0, 0, time.UTC)
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION",
		Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
	implementer := wakeTokenOf(t, "LEGION-208", claim.RoleImplementer)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer})
	engine := testEngine(config.DesignGateRootIssues, nil)
	told := func() []string {
		return outboxStrings(t, pool, "select payload->>'reason' from outbox where kind = 'notice' and issue = $1 and payload->>'kind' = 'pull-request-missing' order by id", "LEGION-208")
	}
	applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer,
		Claim: implementer, Summary: "implemented", Commit: handoff, HandoffRecord: "implement-1", HandoffVersion: 1},
		intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Base: "main", HeadSHA: handoff, UpdatedAt: opened})
	assertPhase(t, pool, phase.Testing)
	before := told()
	for _, step := range []struct {
		name string
		fact intake.Fact
	}{
		{"a synchronize to another head", intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Base: "main",
			Before: handoff, HeadSHA: later, UpdatedAt: opened.Add(time.Minute)}},
		{"a synchronize back to the completion's commit", intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208",
			Base: "main", Before: later, HeadSHA: handoff, UpdatedAt: opened.Add(2 * time.Minute)}},
		{"a reopen at the completion's commit", intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Base: "main",
			HeadSHA: handoff, UpdatedAt: opened.Add(3 * time.Minute), Reopened: true}},
		{"a close", intake.PullRequestClosed{Repo: "sjawhar/legion", Number: 42, HeadSHA: handoff, UpdatedAt: opened.Add(4 * time.Minute),
			ClosedAt: opened.Add(4 * time.Minute)}},
	} {
		applyRefusingNothing(t, pool, engine, step.fact)
		assertPhase(t, pool, phase.Testing)
		if after := told(); !slices.Equal(after, before) {
			t.Fatalf("after %s in testing the architect was told pull-request-missing %q, want only the %q told before", step.name, after, before)
		}
	}
}

// A pull request opened under the name a transfer moved the issue's repository to is the task's own:
// the issue's record keeps sjawhar/legion, the record stores the pull request's row in that spelling
// (issueSpelling), and the opened fact names cybermonklabs/legion, the other name of a configured pair.
// The event carries the row the record holds, found under the pair's other name (workflowcore's
// storedPullRequest), and the loader reads the same row, so both name the repository as the record
// does and the core's identity holds; at the completion's commit the held implementation then moves
// on to testing.
func TestAPullRequestOpenedUnderTheRenamedRepositoryMovesTheHeldCompletionOn(t *testing.T) {
	t.Parallel()
	const handoff = "handoff"
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION",
		Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
	implementer := wakeTokenOf(t, "LEGION-208", claim.RoleImplementer)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer})
	engine := renamedEngine(renamedLegion)
	applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer,
		Claim: implementer, Summary: "implemented", Commit: handoff, HandoffRecord: "implement-1", HandoffVersion: 1})
	assertPhase(t, pool, phase.Implementing)
	applyRefusingNothing(t, pool, engine, intake.PullRequestOpened{Repo: "cybermonklabs/legion", Number: 42, Branch: "legion/LEGION-208", Base: "main",
		HeadSHA: handoff, UpdatedAt: time.Date(2026, 10, 26, 19, 30, 0, 0, time.UTC)})
	assertPhase(t, pool, phase.Testing)
}

// passedB is heldChildAwaitingAttestation with task b's implementer's row holding head-b, the
// commit its one step passed at: b stands passed at place 1, and its own pull request #45 is open at
// head-b.
func passedB(t *testing.T) *waitRig {
	t.Helper()
	rig := heldChildAwaitingAttestation(t, true)
	seedPhase(t, rig.pool, record.PhaseRow{Issue: waitChild, Role: claim.RoleImplementer, Claim: agentClaim(t, waitChild, "implementer-2"),
		HandoffCommit: "head-b", StepTask: "b", StepPlace: 1})
	return rig
}

// waitTreeNotices is each notice of kind in the outbox of the wait rig's tree, as issue: reason.
func waitTreeNotices(t *testing.T, rig *waitRig, kind string) []string {
	t.Helper()
	return outboxStrings(t, rig.pool, "select issue || ': ' || coalesce(payload->>'reason', '') from outbox where kind = 'notice' "+
		"and payload->>'kind' = '"+kind+"' and issue like $1 order by id", "LEGION-20%")
}

// A task whose steps passed holds no completion, so its own pull request's event moves and tells
// nothing, wherever its head goes: a synchronize to another head tells the architect no
// pull-request-missing, and a reopen at the passed head, or a merge there into another issue's
// branch, tells no phase-finished again and leaves the task passed. On main the engine raised the
// core's pull_request event only where TaskScope.at reads implementing, and it reads a passed task
// as done (record.PhaseAt). The workflow core now raises it in every phase and judges a passed task
// itself (State's stepsPassed guard in pullRequestEvent).
func TestAPassedTasksOwnPullRequestMovesAndTellsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		kind string
		fact intake.Fact
	}{
		{"a synchronize to another head", "pull-request-missing", intake.PullRequestSynchronized{Repo: waitRepo, Number: 45,
			Branch: claim.IssueBranch(waitChild), Base: "main", Before: "head-b", HeadSHA: "head-b2", UpdatedAt: waitMergedAt}},
		{"a reopen at the passed head", "phase-finished", intake.PullRequestOpened{Repo: waitRepo, Number: 45, Branch: claim.IssueBranch(waitChild),
			Base: "main", HeadSHA: "head-b", UpdatedAt: waitMergedAt.Add(time.Minute), Reopened: true}},
		{"a merge at the passed head into another issue's branch", "phase-finished", intake.PullRequestMerged{Repo: waitRepo, Number: 45,
			MergeSHA: "6666666666666666666666666666666666666666", HeadSHA: "head-b", Base: claim.IssueBranch(waitRoot), MergedAt: waitMergedAt.Add(time.Minute)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := passedB(t)
			before := waitTreeNotices(t, rig, tc.kind)
			if result := rig.fact(tc.fact); result.Refusal != nil {
				t.Fatalf("%s was refused: %+v", tc.name, result.Refusal)
			}
			assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "b", record.TaskPassed, stepPlace(1))
			if after := waitTreeNotices(t, rig, tc.kind); len(after) != len(before) {
				t.Fatalf("%s of passed task b's own pull request told the architect %s:\n%s", tc.name, tc.kind,
					strings.Join(after[len(before):], "\n"))
			}
		})
	}
}

// The notice names the topic of the implementer to tell: the claim that works the implementer's
// step, here `…-checker`, which the open run of the implementer's step names, and not a topic
// spelled from the role, which reaches the implementer's own claim. An implementer whose step's
// open run is its own claim's, as the seed at implementing opens it (seedAt), is told on its own
// claim's topic, whatever claim its phases row names.
func TestAMissingPullRequestNamesTheTopicOfTheImplementersStepWorker(t *testing.T) {
	t.Parallel()
	const keyed = "legion-legion-legion-208-checker"
	for _, tc := range []struct {
		name  string
		row   record.PhaseRow
		topic string
	}{
		{"the claim the open run of the implementer's step names", record.PhaseRow{Claim: keyed, StepTask: "a", StepPlace: 1}, keyed},
		{"the implementer's own claim, whose open run is its own", record.PhaseRow{Claim: keyed}, "legion-legion-legion-208-implementer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			issue := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION",
				Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}
			row := tc.row
			row.Issue, row.Role, row.HandoffCommit = "LEGION-208", claim.RoleImplementer, "handoff"
			if row.StepTask == "" {
				seedAt(t, pool, issue, phase.Implementing)
			} else {
				seedIssue(t, pool, issue)
			}
			seedPhase(t, pool, row)
			if row.StepTask != "" {
				seedStepRun(t, pool, "LEGION-208", 1, []claim.Role{claim.RoleImplementer}, 1, keyed)
				standAsRows(t, pool, "LEGION-208")
			}
			// The implementer stands on entry 1, on the open run of its step (seedEntry).
			seedEntry(t, pool, "LEGION-208", claim.RoleImplementer, record.RunEntry{Entry: 1}, seededRaisedAt)
			fact := intake.PullRequestMissing{Issue: "LEGION-208", Repo: "sjawhar/legion", Branch: "legion/LEGION-208", HandoffCommit: "handoff"}
			if _, err := intake.ApplyFact(context.Background(), countedFixturePool(pool), "github", "missing", fact, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("apply the missing pull request: %v", err)
			}
			var reason string
			if err := pool.QueryRow(context.Background(), `select payload->>'reason' from outbox where kind = 'notice' and payload->>'kind' = 'pull-request-missing'`).Scan(&reason); err != nil {
				t.Fatalf("read the notice: %v", err)
			}
			// The topic is the one the notice names in backticks, whatever words it says around it.
			if want := "`" + notify.RoleTopicPrefix + tc.topic + "`"; !strings.Contains(reason, want) {
				t.Fatalf("the notice names no topic %q: %q", want, reason)
			}
		})
	}
}
