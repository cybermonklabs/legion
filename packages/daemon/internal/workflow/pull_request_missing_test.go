package workflow

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

func TestAMissingPullRequestIsToldOnlyWhileTheCompletionWaitsForOne(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		phase    phase.Phase
		handoff  string
		recorded record.PullRequestState
		base     string
		told     bool
	}{
		{"the completion waits with no pull request", phase.Implementing, "handoff", "", "", true},
		{"the completion waits with its pull request closed", phase.Implementing, "handoff", record.PullRequestClosed, "", true},
		{"its pull request merged into another issue's branch since", phase.Implementing, "handoff", record.PullRequestMerged, "legion/LEGION-300", false},
		{"an open pull request is recorded since", phase.Implementing, "handoff", record.PullRequestOpen, "", false},
		{"its pull request merged since", phase.Implementing, "handoff", record.PullRequestMerged, "", false},
		{"the implementer completed again at another commit", phase.Implementing, "later", "", "", false},
		{"the issue moved on", phase.Testing, "handoff", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION",
				Title: "root", Phase: tc.phase, Generation: 1, Status: "in_progress", Rank: "U"}, tc.phase)
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim", HandoffCommit: tc.handoff})
			if tc.recorded != "" {
				seedPR(t, pool, record.PullRequest{State: tc.recorded, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208",
					Base: tc.base, HeadSHA: "handoff", Failing: []string{}})
			}
			fact := intake.PullRequestMissing{Issue: "LEGION-208", Repo: "sjawhar/legion", Branch: "legion/LEGION-208", HandoffCommit: "handoff"}
			if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "github", "missing", fact, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("apply the missing pull request: %v", err)
			}
			if told := slices.Contains(noticeKinds(t, pool, "LEGION-208"), "pull-request-missing"); told != tc.told {
				t.Fatalf("pull-request-missing told: %v, want %v (notices %v)", told, tc.told, noticeKinds(t, pool, "LEGION-208"))
			}
		})
	}
}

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
	if !slices.Contains(noticeKinds(t, pool, key), "pull-request-missing") {
		t.Fatalf("after GitHub showed no pull request of %s on %s the notices of %s are %v, want pull-request-missing: acme/gadgets#7 is no pull request of %s",
			repo, branch, key, noticeKinds(t, pool, key), repo)
	}
}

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

func passedB(t *testing.T) *waitRig {
	t.Helper()
	rig := heldChildAwaitingAttestation(t, true)
	seedPhase(t, rig.pool, record.PhaseRow{Issue: waitChild, Role: claim.RoleImplementer, Claim: agentClaim(t, waitChild, "implementer-2"),
		HandoffCommit: "head-b", StepTask: "b", StepPlace: 1})
	return rig
}

func waitTreeNotices(t *testing.T, rig *waitRig, kind string) []string {
	t.Helper()
	return outboxStrings(t, rig.pool, "select issue || ': ' || coalesce(payload->>'reason', '') from outbox where kind = 'notice' "+
		"and payload->>'kind' = '"+kind+"' and issue like $1 order by id", "LEGION-20%")
}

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
			seedEntry(t, pool, "LEGION-208", claim.RoleImplementer, record.RunEntry{Entry: 1}, seededRaisedAt)
			fact := intake.PullRequestMissing{Issue: "LEGION-208", Repo: "sjawhar/legion", Branch: "legion/LEGION-208", HandoffCommit: "handoff"}
			if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "github", "missing", fact, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("apply the missing pull request: %v", err)
			}
			var reason string
			if err := pool.QueryRow(context.Background(), `select payload->>'reason' from outbox where kind = 'notice' and payload->>'kind' = 'pull-request-missing'`).Scan(&reason); err != nil {
				t.Fatalf("read the notice: %v", err)
			}
			if want := "`" + notify.RoleTopicPrefix + tc.topic + "`"; !strings.Contains(reason, want) {
				t.Fatalf("the notice names no topic %q: %q", want, reason)
			}
		})
	}
}
