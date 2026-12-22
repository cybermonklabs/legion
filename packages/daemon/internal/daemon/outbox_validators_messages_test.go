package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	outboxkit "github.com/sjawhar/legion/daemon/internal/outbox"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// runValidatedByHand runs payload's row as its descriptor runs it (outboxkit.Describe), for a test
// that hands an executor a row with no payload of its own: validate, then execute with what the
// validator read while the row is still owed. A drop answers nil, as the row then finishes.
func runValidatedByHand[P record.OutboxPayload, R any](ctx context.Context, row record.OutboxRow, payload P,
	validate func(context.Context, record.OutboxRow, P) (R, outboxkit.Verdict, error),
	execute func(context.Context, record.OutboxRow, P, R) error) error {
	read, verdict, err := validate(ctx, row, payload)
	if err != nil || verdict.Drop != "" {
		return err
	}
	return execute(ctx, row, payload, read)
}

// messagesExecuted is each row whose executor ran under s's seam.
func messagesExecuted(s *staleRun) []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int64(nil), s.executed...)
}

// unreadGitHub wires every read a merge-queue read, a conflict confirm and a branch read require
// into runner, each failing t where it is made: a stale row reads nothing of GitHub.
func unreadGitHub(t *testing.T, runner *outbox) {
	t.Helper()
	runner.readPullRequest = func(context.Context, record.PullRequest) (client githubrest.Client, pull githubPullRequest, err error) {
		t.Error("the stale row read its pull request from GitHub")
		return client, pull, errors.New("no read")
	}
	runner.followHead = func(_ context.Context, _ githubrest.Client, pr record.PullRequest, _ githubPullRequest) (record.PullRequest, error) {
		t.Error("the stale row followed a head")
		return pr, nil
	}
	runner.applyMergeability = func(context.Context, githubrest.Client, record.PullRequest, githubPullRequest, time.Time, string) (applied intake.PullRequestMergeability, err error) {
		t.Error("the stale row applied a mergeability")
		return applied, errors.New("no apply")
	}
	runner.readMergeabilityAnswer = func(_ context.Context, _ record.PullRequest, pull githubPullRequest, at time.Time) (githubPullRequest, time.Time) {
		t.Error("the stale row read a mergeability answer")
		return pull, at
	}
	runner.applyMergeabilityAnswer = func(context.Context, githubrest.Client, record.PullRequest, githubPullRequest, time.Time, string) (applied intake.PullRequestMergeability, err error) {
		t.Error("the stale row applied a mergeability answer")
		return applied, errors.New("no apply")
	}
	runner.mergeStateWait = func() time.Duration { return time.Minute }
	runner.queueMergeStateFollow = func(*record.PullRequest) { t.Error("the stale row queued a merge state follow") }
	runner.openPullRequestsOn = func(context.Context, string, string) ([]githubrest.PullRequest, error) {
		t.Error("the stale row listed a branch's pull requests")
		return nil, errors.New("no list")
	}
	runner.heardSpelling = func(repo string) string { return repo }
}

// staleMessagesCases are the stale rows of the role-message, claim and documents lanes that their
// validators drop before the executor runs, each with the line its check wrote before and the
// runner's drop line:
//
//   - a phase-ended message and a task agent's prompt whose role's claim failed, or whose hour
//     passed with no wake coming (keptRoleMessageEnded);
//   - an update ask of a round the claim no longer records, or of a claim this daemon does not
//     supervise;
//   - a merge-queue read of an issue that left merging at the row's head (mergingAt);
//   - a conflict confirm whose first read the record no longer holds (conflictReadLeft);
//   - a branch read of an issue that moved on since the close: another generation, no record, no
//     GitHub repository;
//   - a forward-merge read no longer owed (workflow.ForwardMergeReadAt);
//   - a left session's claim release whose claim another holder holds, which writes nothing, and
//     a release whose claim stays, written into the record with its reason as before
//     (judgeClaim, recordClaimLeft), or of an issue the record does not hold;
//   - a design news reconcile of a root the record does not hold, or of a tree owed nothing;
//   - a close read of an issue the record does not hold.
//
// A hook prompt's end is no drop: its validator refuses the row, so settle finishes it refused and
// the issue's message names the prompt (hookPromptUndelivered, tellHookPromptUndelivered), with no
// executor run.
func staleMessagesCases(t *testing.T) {
	kept := []struct {
		name    string
		role    claim.Role
		payload func(t *testing.T) record.OutboxPayload
		failed  bool
		why     string
	}{
		{name: "a phase-ended message to a role whose claim failed", role: claim.RoleTester, failed: true,
			payload: func(*testing.T) record.OutboxPayload { return endedByTheWait },
			why:     "the role's claim is failed, so no session of it will hold the role again"},
		{name: "a phase-ended message past its hour", role: claim.RoleTester,
			payload: func(*testing.T) record.OutboxPayload { return endedByTheWait },
			why:     "the hour after the phase ended passed and no session of the role took the message"},
		{name: "a task agent's prompt to a role whose claim failed", role: claim.RoleImplementer, failed: true,
			payload: func(t *testing.T) record.OutboxPayload {
				return record.CapPrompt{Role: claim.RoleImplementer, Claim: mustClaimToken(t, "LEGION-208", claim.RoleImplementer), Body: "Stop at the cap."}
			},
			why: "the implementer's claim is failed, so no session of it will hold the role again"},
		{name: "a task agent's prompt past its hour", role: claim.RoleImplementer,
			payload: func(t *testing.T) record.OutboxPayload {
				return record.CapPrompt{Role: claim.RoleImplementer, Claim: mustClaimToken(t, "LEGION-208", claim.RoleImplementer), Body: "Stop at the cap."}
			},
			why: "the hour after the prompt was written passed and no session of the implementer took it"},
	}
	for _, tc := range kept {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			publisher := &holderPublisher{}
			runner, sup, pool := hookRunner(t, publisher)
			made := time.Now().Add(-2 * time.Hour)
			if tc.failed {
				failedClaim(t, sup, tc.role)
				made = time.Now()
			}
			var s staleRun
			s.watch(runner)
			row := mustOutboxRow(t, "LEGION-208", tc.payload(t), made)
			row.CreatedAt = made
			s.run(t, runner, pool, leasedOutboxRow(t, pool, runner.records, row), tc.why)
			if attempts, _ := publisher.snapshot(); attempts != 0 {
				t.Fatalf("publish attempts = %d, want none", attempts)
			}
		})
	}

	for _, tc := range []struct {
		name   string
		failed bool
		why    string
	}{
		{name: "a hook prompt to a role whose claim failed", failed: true, why: "the implementer's claim is failed, so no session of it will hold the role again"},
		{name: "a hook prompt past its hour", why: "the hour after the hook fired passed and no session of the implementer took it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			publisher := &holderPublisher{}
			runner, sup, pool := hookRunner(t, publisher)
			made := time.Now().Add(-2 * time.Hour)
			if tc.failed {
				failedClaim(t, sup, claim.RoleImplementer)
				made = time.Now()
			}
			var s staleRun
			s.watch(runner)
			row := mustOutboxRow(t, "LEGION-208", firedHook, made)
			row.CreatedAt = made
			row = leasedOutboxRow(t, pool, runner.records, row)
			err := runner.execute(ctx, row)
			runner.settle(ctx, row, err)
			if executed := messagesExecuted(&s); len(executed) != 0 {
				t.Fatalf("the executor ran for rows %v, want the hook prompt refused before it", executed)
			}
			var undelivered *keptRoleMessageUndelivered
			if !errors.As(err, &undelivered) || undelivered.why != tc.why {
				t.Fatalf("the hook prompt's run = %v, want it refused undelivered because %s", err, tc.why)
			}
			if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 0 {
				t.Fatalf("hook-prompt rows left = %d, want the row finished refused", left)
			}
			held := heldMessages(t, pool)
			if len(held) != 1 {
				t.Fatalf("messages on the issue = %+v, want one naming the prompt", held)
			}
			requireSays(t, held[0].body, tc.why, firedHook.Prompt)
			if lines := textLines(s.logs.String(), `msg="outbox row dropped by its validator"`); len(lines) != 0 {
				t.Fatalf("logged %q, want no drop: the hook prompt is refused, not dropped", lines)
			}
			if attempts, _ := publisher.snapshot(); attempts != 0 {
				t.Fatalf("publish attempts = %d, want none", attempts)
			}
		})
	}

	for _, tc := range []struct {
		name   string
		rounds map[claim.Role]string
	}{
		{name: "an update ask of a round the claim left", rounds: map[claim.Role]string{claim.RoleTester: "pod:51c2e8aa"}},
		{name: "an update ask of a claim this daemon does not supervise", rounds: map[claim.Role]string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			for role, round := range tc.rounds {
				if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: mustClaimToken(t, "LEGION-208", role), Project: "legion",
					Tree: "LEGION-208", Issue: "LEGION-208", Role: role, State: supervise.StateQueued, UpdateRound: round}, ""); err != nil {
					t.Fatalf("create the %s's claim: %v", role, err)
				}
			}
			publisher := &outboxPublisher{}
			runner := &outbox{project: "legion", pool: pool, records: record.NewStore(), notices: publisher, supervisor: sup, now: time.Now}
			var s staleRun
			s.watch(runner)
			row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208",
				record.UpdateAsk{Role: claim.RoleTester, Round: askedRound, Pod: askedPod, Text: askedText}, time.Now()))
			s.run(t, runner, pool, row, "the claim no longer records its round")
			if lines := textLines(s.logs.String(), askLeftLine); len(lines) != 1 {
				t.Fatalf("logged %q, want the one line of a round the claim left", lines)
			}
			if published := publisher.publishes(); len(published) != 0 {
				t.Fatalf("published %v, want nothing", published)
			}
		})
	}

	// readRig is an outbox over a database holding LEGION-208 at generation, in implementing at
	// GitHub repository acme/widgets, or holding no such issue when recorded is false, with every
	// read of GitHub wired to fail the test. noRepo blanks the record's GitHub spelling of the
	// repository, as a row from before the daemon recorded it holds it (migration
	// 0048_issue_github_repository), which no write of the record makes now.
	readRig := func(t *testing.T, recorded, noRepo bool, generation uint64) (*outbox, *store.Pool) {
		t.Helper()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		if recorded {
			putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: "LEGION-208", Title: "Work", Phase: phase.Implementing, Generation: generation, Status: "in_progress", Rank: "U"})
		}
		if noRepo {
			if _, err := pool.Exec(context.Background(), "update issues set github_repo = '' where key = 'LEGION-208'"); err != nil {
				t.Fatalf("blank LEGION-208's GitHub spelling of its repository: %v", err)
			}
		}
		runner := &outbox{pool: pool, records: records, project: "legion", dispatchProject: "LEGION", now: time.Now}
		unreadGitHub(t, runner)
		return runner, pool
	}

	for _, tc := range []struct {
		name     string
		recorded bool
		noRepo   bool
		payload  record.OutboxPayload
		why      string
	}{
		{name: "a merge-queue read of an issue that left merging", recorded: true,
			payload: record.MergeQueueRead{Repo: "acme/widgets", Number: 86, Head: "code"}, why: "the issue stands in implementing, not merging"},
		{name: "a merge-queue read of an issue the record does not hold",
			payload: record.MergeQueueRead{Repo: "acme/widgets", Number: 86, Head: "code"}, why: "the issue is not recorded"},
		{name: "a conflict confirm of a pull request the record does not hold", recorded: true,
			payload: record.ConflictConfirm{Repo: "acme/widgets", Number: 86, Head: "code", FirstReadAt: time.Now().UTC()},
			why:     "the record holds no pull request #86 for the issue"},
		{name: "a branch read of a generation its issue has left", recorded: true,
			payload: record.PullRequestBranchRead{Generation: 1, Repo: "acme/widgets", Number: 86, Branches: []string{"legion/LEGION-208"}},
			why:     "the issue moved on since the close of its last open pull request"},
		{name: "a branch read of an issue the record does not hold",
			payload: record.PullRequestBranchRead{Generation: 2, Repo: "acme/widgets", Number: 86, Branches: []string{"legion/LEGION-208"}},
			why:     "the issue moved on since the close of its last open pull request"},
		{name: "a branch read of an issue with no GitHub repository", recorded: true, noRepo: true,
			payload: record.PullRequestBranchRead{Generation: 2, Repo: "acme/widgets", Number: 86, Branches: []string{"legion/LEGION-208"}},
			why:     "the issue moved on since the close of its last open pull request"},
		{name: "a forward-merge read no longer owed", recorded: true,
			payload: record.ForwardMergeRead{ID: "read-1", Generation: 1, Task: "T1", Repo: "acme/widgets", Number: 86, BaseBranch: "main", From: "old", Head: "code"},
			why:     "it is no longer owed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner, pool := readRig(t, tc.recorded, tc.noRepo, 2)
			var s staleRun
			s.watch(runner)
			s.run(t, runner, pool, leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", tc.payload, time.Now())), tc.why)
		})
	}

	person := &dispatch.Claim{Kind: "user", ID: "alice"}
	for _, tc := range []struct {
		name     string
		shown    dispatch.Issue
		payload  record.ClaimRelease
		recorded bool
		why      string
		// left is the reason the record then names with holder, "" for none; line is the
		// executor's own line the release writes, "" for none.
		left   record.ClaimLeftReason
		holder string
		line   string
	}{
		{name: "a left session's claim release whose claim another holder holds", shown: dispatch.Issue{Claim: sessionClaim("ses-someone")},
			payload: record.ClaimRelease{Session: claimTreeLeftSession}, recorded: true, why: "another holder than the left session holds the claim"},
		{name: "a claim release of a claim a person holds", shown: dispatch.Issue{Claim: person}, recorded: true,
			why: "the claim stays: person", left: record.ClaimLeftPerson, holder: person.Holder()},
		{name: "a claim release of a claim Dispatch names no actor for", shown: dispatch.Issue{ClaimUnread: true}, recorded: true,
			why: "the claim stays: unread", left: record.ClaimLeftUnread, line: claimUnreadLine},
		{name: "a claim release of an issue the record does not hold", shown: dispatch.Issue{Claim: sessionClaim(claimTreeSession)},
			why: "the record holds no such issue"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newClaimReleaseRig(t, tc.shown, true, nil)
			if tc.recorded {
				rig.records(parkedIssue())
			}
			var s staleRun
			s.watch(rig.runner)
			row := leasedOutboxRow(t, rig.pool, rig.runner.records, mustOutboxRow(t, claimIssue, tc.payload, rig.clock.Now()))
			s.run(t, rig.runner, rig.pool, row, tc.why)
			rig.wantClaimLeft(tc.left, tc.holder)
			for _, line := range []string{claimUnreadLine, claimUnattributedLine, claimGaveUpLine, claimRefusedLine} {
				want := 0
				if line == tc.line {
					want = 1
				}
				if got := textLines(s.logs.String(), line); len(got) != want {
					t.Fatalf("logged %q %d times, want %d:\n%s", line, len(got), want, s.logs.String())
				}
			}
			if released := rig.client.releases(); len(released) != 0 {
				t.Fatalf("Dispatch was sent the claim releases of %v, want none", released)
			}
		})
	}

	for _, tc := range []struct {
		name  string
		issue string
		why   string
	}{
		{name: "a design news reconcile of a root the record does not hold", issue: "LEGION-699", why: "the record does not hold the tree's root"},
		{name: "a design news reconcile of a tree owed nothing", issue: reconcileRoot, why: "the tree owes nothing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// The tree's root is recorded with no design gate, so it owes no news. The reconcile asks
			// Dispatch nothing before its validator drops it; a call would panic.
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			putOutboxIssue(t, pool, records, record.Issue{Key: reconcileRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: reconcileRoot, Title: "Root", Phase: phase.Reviewing, Generation: 1, Status: "in_progress", Rank: "U"})
			runner := &outbox{pool: pool, records: records, dispatch: unusedDispatch{}, project: "legion", dispatchProject: "LEGION",
				gatedSteps: config.DesignGateRootIssues.Steps(), now: time.Now}
			var s staleRun
			s.watch(runner)
			s.run(t, runner, pool, leasedOutboxRow(t, pool, records, mustOutboxRow(t, tc.issue, record.DesignNewsReconcile{}, time.Now())), tc.why)
		})
	}

	t.Run("a close read of an issue the record does not hold", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		// A close read asks Dispatch nothing before its validator drops it; a call would panic.
		runner := &outbox{pool: pool, records: record.NewStore(), dispatch: unusedDispatch{}, project: "legion", dispatchProject: "LEGION", now: time.Now}
		var s staleRun
		s.watch(runner)
		s.run(t, runner, pool, leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", record.CloseRead{Generation: 1}, time.Now())),
			"the record holds no such issue")
		if lines := textLines(s.logs.String(), "outbox close read found no record of its issue; the row finishes"); len(lines) != 1 || !strings.Contains(lines[0], "level=WARN") {
			t.Fatalf("logged %q, want the one WARN line of a close read with no record", lines)
		}
	})
}
