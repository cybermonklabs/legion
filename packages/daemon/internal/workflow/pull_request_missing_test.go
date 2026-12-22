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
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// A read tells the worker only while the issue is still waiting on the completion it read:
// in implementing, its implementer's handoff at that commit,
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
			if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "github", "missing", fact, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("apply the missing pull request: %v", err)
			}
			if messages := pullRequestRecoveryMessages(t, pool, "LEGION-208"); (len(messages) == 1) != tc.told || len(messages) > 1 {
				t.Fatalf("pull-request-missing messages = %q, want exactly one: %v", messages, tc.told)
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
	if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "github", "missing", fact, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the missing pull request: %v", err)
	}
	if messages := pullRequestRecoveryMessages(t, pool, key); len(messages) != 1 {
		t.Fatalf("after GitHub showed no pull request of %s on %s, recovery messages = %q, want one", repo, branch, messages)
	}
}

// Only an unread completion offers a carry: the stored head alone does not say what GitHub holds.
func TestAHeldCompletionIsToldWhenItsPullRequestStandsAtAnotherHead(t *testing.T) {
	t.Parallel()
	const handoff, pushed, later = "handoff", "pushed", "later"
	opened := time.Date(2026, 10, 26, 19, 30, 0, 0, time.UTC)
	told := func(t *testing.T, pool *pgxpool.Pool) []string {
		t.Helper()
		return pullRequestRecoveryMessages(t, pool, "LEGION-208")
	}
	namesBoth := func(t *testing.T, reason, head string, unread bool) {
		t.Helper()
		for _, want := range []string{"You completed LEGION-208", " at " + handoff, " at " + head,
			"If the live head is " + handoff + ", do not push again.",
			"If the live head is newer and contains " + handoff,
			"`jj -R \"$LEGION_WORKSPACE\" new 'exactly(remote_bookmarks(exact:\"legion/LEGION-208\", exact:\"origin\"), 1)'`",
			"complete again at the live head", "set `head` in the implementation report"} {
			if !strings.Contains(reason, want) {
				t.Fatalf("the pull-request-missing notice says %q, want it to say %q", reason, want)
			}
		}
		hasCarry := strings.Contains(reason, "-m 'LEGION-208: carry the pull request to the pushed commit'")
		if hasCarry != unread || strings.Contains(reason, "GitHub did not move") {
			t.Fatalf("the held notice on an unread=%t completion gives incorrect carry instructions: %s", unread, reason)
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
			t.Fatalf("after #42 opened at %s, recovery messages = %q, want one", pushed, reasons)
		}
		namesBoth(t, reasons[0], pushed, false)

		// The synchronize of the head the record holds moves nothing and tells nothing again; the
		// one that moves it to another head tells that head.
		applyRefusingNothing(t, pool, engine, synchronized("", pushed, time.Minute), synchronized(pushed, later, 2*time.Minute))
		assertPhase(t, pool, phase.Implementing)
		if reasons = told(t, pool); len(reasons) != 2 {
			t.Fatalf("after a synchronize at %s and one to %s, recovery messages = %q, want two", pushed, later, reasons)
		}
		namesBoth(t, reasons[1], later, false)

		applyRefusingNothing(t, pool, engine, synchronized(later, handoff, 3*time.Minute))
		assertPhase(t, pool, phase.Testing)
		if reasons = told(t, pool); len(reasons) != 2 {
			t.Fatalf("after #42 moved to %s, recovery messages = %q, want only the two before it", handoff, reasons)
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
			t.Fatalf("after the unread completion at %s, recovery messages = %q, want one", handoff, reasons)
		}
		namesBoth(t, reasons[0], pushed, true)
	})
}

// A pull request event of a task that has left implementing moves nothing and tells nothing: only
// a task that stands in implementing on its implementer's held completion moves on its own pull
// request at that completion's commit, and only there is a pull request at another head told. The
// workflow core's pull_request rule decides both from where the task stands, for every phase the
// event comes in, so a synchronize to another head, one back to the completion's commit and a reopen
// at that commit, each while the task stands in testing, leave it in testing and tell its worker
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
		return pullRequestRecoveryMessages(t, pool, "LEGION-208")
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
			t.Fatalf("after %s in testing, recovery messages = %q, want only the %q sent before", step.name, after, before)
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

// A passed task has no held completion, so its own pull request's events send no new recovery
// message or phase-finished notice and leave the task passed.
func TestAPassedTasksOwnPullRequestMovesAndTellsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		kind string
		fact intake.Fact
	}{
		{"a synchronize to another head", "pull-request-missing", intake.PullRequestSynchronized{Repo: waitRepo, Number: 45,
			Branch: claim.TaskBranch(waitChild, "b"), Base: "main", Before: "head-b", HeadSHA: "head-b2", UpdatedAt: waitMergedAt}},
		{"a reopen at the passed head", "phase-finished", intake.PullRequestOpened{Repo: waitRepo, Number: 45, Branch: claim.TaskBranch(waitChild, "b"),
			Base: "main", HeadSHA: "head-b", UpdatedAt: waitMergedAt.Add(time.Minute), Reopened: true}},
		{"a merge at the passed head into another issue's branch", "phase-finished", intake.PullRequestMerged{Repo: waitRepo, Number: 45,
			MergeSHA: "6666666666666666666666666666666666666666", HeadSHA: "head-b", Base: claim.IssueBranch(waitRoot), MergedAt: waitMergedAt.Add(time.Minute)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := passedB(t)
			before := waitTreeNotices(t, rig, tc.kind)
			recovery := pullRequestRecoveryMessages(t, rig.pool, waitChild)
			if result := rig.fact(tc.fact); result.Refusal != nil {
				t.Fatalf("%s was refused: %+v", tc.name, result.Refusal)
			}
			assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "b", record.TaskPassed, stepPlace(1))
			if got := pullRequestRecoveryMessages(t, rig.pool, waitChild); !slices.Equal(got, recovery) {
				t.Fatalf("%s sent recovery messages %q, want only those sent before: %q", tc.name, got, recovery)
			}
			if after := waitTreeNotices(t, rig, tc.kind); len(after) != len(before) {
				t.Fatalf("%s of passed task b's own pull request told the architect %s:\n%s", tc.name, tc.kind,
					strings.Join(after[len(before):], "\n"))
			}
		})
	}
}

// Deliver to the claim that owns the open run, not to the claim named by a phase row.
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
			if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "github", "missing", fact, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("apply the missing pull request: %v", err)
			}
			var worker, body string
			if err := pool.QueryRow(context.Background(), `select payload->>'claim', payload->>'body' from outbox
				where kind = 'cap_prompt' and payload->>'body' like 'pull-request-missing: %'`).Scan(&worker, &body); err != nil {
				t.Fatalf("read the recovery message: %v", err)
			}
			if worker != tc.topic || !strings.Contains(body, "Open the task's pull request from legion/LEGION-208") {
				t.Fatalf("recovery for %s = %q, want opening instructions for %s", worker, body, tc.topic)
			}
		})
	}
}
