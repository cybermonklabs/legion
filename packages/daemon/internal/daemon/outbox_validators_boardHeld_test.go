package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// boardHeldDispatch is a Dispatch whose issue holds bodies among its messages, and which no other
// call reaches: each other method panics.
type boardHeldDispatch struct {
	unusedDispatch
	bodies []string
}

func (d boardHeldDispatch) MessageBodiesSince(context.Context, string, time.Time) ([]string, error) {
	return d.bodies, nil
}

// staleBoardHeldCases are the stale rows of the board lane's kinds, status aside, and of the kinds
// whose message is held for its role (deliverHeld), each finished by its validator before its
// executor runs, with the line its check writes and nothing published: a notice whose architect
// stopped with its finished tree, a message an earlier attempt posted, a close-wait.md row of an
// issue with no stored wait, a role message to a released role no wake brings back, a conflict
// notice the workflow no longer owes, a merge-queue removal of an issue that left merging at its
// head, a merge-forward ask the workflow no longer delivers, and a conflict notice, a merge-queue
// removal and a merge-forward ask whose role's claim has failed or retired. A held message's end
// on its claim deletes an ask's or a conflict notice's row itself (endMergeForwardAsk, the conflict
// notice's end), which run finds gone all the same.
func staleBoardHeldCases(t *testing.T) {
	t.Run("a notice whose architect stopped with its finished tree", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		noticeTree(t, pool, records, true)
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		architectClaim(t, sup, "LEGION-1", supervise.StateSuspended)
		publisher := &holderPublisher{}
		runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now}
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-2",
			record.Notice{Kind: "child-status", Role: claim.RoleArchitect, Reason: "LEGION-2 is backlog"}, time.Now()))
		s.run(t, runner, pool, row, "its architect stopped with its finished tree")
		if lines := textLines(s.logs.String(), `msg="outbox notice finished undelivered: its architect stopped with its finished tree"`); len(lines) != 1 {
			t.Fatalf("logged %q, want the notice's one finished-undelivered line", lines)
		}
		if attempts, _ := publisher.snapshot(); attempts != 0 {
			t.Fatalf("published %d times, want nothing to an architect stopped with its finished tree", attempts)
		}
	})

	t.Run("a message an earlier attempt posted", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		putOutboxIssue(t, pool, records, boardHeldIssue(phase.Implementing, "in_progress"))
		message := record.MessagePost{Body: "The checks passed."}
		row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", message, time.Now()))
		// The post a call would make panics: the marker the earlier post carried ends the row.
		runner := &outbox{pool: pool, records: records, project: "legion", dispatchProject: "LEGION", now: time.Now,
			dispatch: boardHeldDispatch{bodies: []string{message.Posted(row.ID)}}}
		var s staleRun
		s.watch(runner)
		s.run(t, runner, pool, row, "Dispatch holds its marker: an earlier attempt posted it")
	})

	t.Run("a close-wait.md row of an issue with no stored wait", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		putOutboxIssue(t, pool, records, boardHeldIssue(phase.Implementing, "in_progress"))
		// A read or a write of the document panics.
		runner := &outbox{pool: pool, records: records, project: "legion", dispatchProject: "LEGION", now: time.Now, dispatch: unusedDispatch{}}
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", record.CloseWaitPublish{Generation: 1}, time.Now()))
		s.run(t, runner, pool, row, "its issue stores no wait to write")
		if lines := textLines(s.logs.String(), `msg="`+closeWaitNoneStored+`"`); len(lines) != 1 {
			t.Fatalf("logged %q, want the row's one line that it found no stored wait", lines)
		}
	})

	t.Run("a role message to a released role no wake brings back", func(t *testing.T) {
		t.Parallel()
		publisher := &outboxPublisher{}
		runner, sup, pool := hookRunner(t, publisher)
		releasedClaim(t, sup, claim.RoleImplementer)
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208",
			record.RoleMessage{Role: string(mustClaimToken(t, "LEGION-208", claim.RoleImplementer)), Body: "CI settled at head"}, time.Now().Add(-time.Minute)))
		s.run(t, runner, pool, row, "its role's pod is released, and the message is not worth a wake")
		if lines := textLines(s.logs.String(), `msg="outbox role message finished undelivered: its role's pod is released, and the message is not worth a wake"`); len(lines) != 1 {
			t.Fatalf("logged %q, want the row's one finished-undelivered line", lines)
		}
		if published := publisher.publishes(); len(published) != 0 {
			t.Fatalf("published %#v, want nothing to a released role with no wake coming", published)
		}
	})

	t.Run("a conflict notice the workflow no longer owes", func(t *testing.T) {
		t.Parallel()
		publisher := &holderPublisher{}
		runner, _, pool := hookRunner(t, publisher)
		var s staleRun
		s.watch(runner)
		// The notice names generation 99 of an issue at generation 1.
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", record.RoleMessage{
			Role: string(mustClaimToken(t, "LEGION-208", claim.RoleImplementer)), Body: "the pull request conflicts",
			Conflict: &record.ConflictDelivery{Generation: 99, Phase: phase.Implementing, Repo: "acme/widgets", Number: 86, Head: "sha-2"}},
			time.Now().Add(-time.Minute)))
		s.run(t, runner, pool, row, "the workflow no longer owes it")
		if lines := textLines(s.logs.String(), `msg="outbox conflict notice finished undelivered: the workflow no longer owes it"`); len(lines) != 1 {
			t.Fatalf("logged %q, want the row's one finished-undelivered line", lines)
		}
		if attempts, _ := publisher.snapshot(); attempts != 0 {
			t.Fatalf("published %d times, want nothing", attempts)
		}
	})

	t.Run("a conflict notice whose role's claim has retired", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		publisher := &holderPublisher{}
		runner, sup, pool := hookRunner(t, publisher)
		token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
		if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
			Role: claim.RoleImplementer, State: supervise.StateRetired}, ""); err != nil {
			t.Fatalf("create the retired implementer: %v", err)
		}
		// The record owes the implementer the notice of #86's conflict at sha-2 (workflow.ConflictNoticeAt).
		pr := record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "acme/widgets", Number: 86, Branch: "legion/LEGION-208",
			Base: "main", HeadSHA: "sha-2", HeadUpdatedAt: time.Now(), Failing: []string{}, CheckRuns: []record.AttemptRun{},
			ConflictingHead: "sha-2", Mergeability: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
			ConflictNotice: &record.ConflictNoticeState{Head: "sha-2", Generation: 1, Phase: phase.Implementing, Owner: token}}
		boardHeldPullRequest(t, pool, runner.records, pr)
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", record.RoleMessage{Role: string(token), Body: record.ConflictNotice(&pr),
			Conflict: &record.ConflictDelivery{Generation: 1, Phase: phase.Implementing, Repo: pr.Repo, Number: pr.Number, Head: pr.HeadSHA}},
			time.Now().Add(-time.Minute)))
		s.run(t, runner, pool, row, "its role's claim has failed or retired")
		if lines := textLines(s.logs.String(), `msg="outbox conflict notice finished undelivered: the role's claim has failed or retired"`); len(lines) != 1 {
			t.Fatalf("logged %q, want the row's one line naming its retired claim", lines)
		}
		if attempts, _ := publisher.snapshot(); attempts != 0 {
			t.Fatalf("published %d times, want nothing to a retired claim", attempts)
		}
	})

	t.Run("a merge-queue removal of an issue that left merging at its head", func(t *testing.T) {
		t.Parallel()
		publisher := &holderPublisher{}
		runner, _, pool := hookRunner(t, publisher)
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", record.MergeQueueRemoval{Number: 86, Head: "sha-1"}, time.Now().Add(-time.Minute)))
		s.run(t, runner, pool, row, "the issue left merging at that head")
		if lines := textLines(s.logs.String(), `msg="outbox merge-queue removal finished undelivered: the issue left merging at that head"`); len(lines) != 1 {
			t.Fatalf("logged %q, want the row's one finished-undelivered line", lines)
		}
		if attempts, _ := publisher.snapshot(); attempts != 0 {
			t.Fatalf("published %d times, want nothing", attempts)
		}
	})

	t.Run("a merge-queue removal whose merger's claim has retired", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		publisher := &holderPublisher{}
		runner, sup, pool, _ := mergeForwardRunnerAt(t, publisher, phase.Merging, "retro", record.PullRequestOpen, nil)
		merger, err := runner.workerToken(ctx, "LEGION-208", claim.RoleMerger)
		if err != nil {
			t.Fatalf("read the merger's claim: %v", err)
		}
		if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: merger, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
			Role: claim.RoleMerger, State: supervise.StateRetired}, ""); err != nil {
			t.Fatalf("create the retired merger: %v", err)
		}
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", record.MergeQueueRemoval{Number: 86, Head: "sha-1"}, time.Now().Add(-time.Minute)))
		s.run(t, runner, pool, row, "its role's claim has failed or retired")
		if lines := textLines(s.logs.String(), `msg="outbox merge-queue removal finished undelivered: the merger's claim has failed or retired"`); len(lines) != 1 {
			t.Fatalf("logged %q, want the row's one line naming its retired merger", lines)
		}
		if attempts, _ := publisher.snapshot(); attempts != 0 {
			t.Fatalf("published %d times, want nothing to a retired merger", attempts)
		}
	})

	ask := record.MergeForwardMessage{Role: claim.RoleImplementer, Step: record.MergeForwardAsk, Head: "sha-1", Base: "main",
		Phase: phase.Testing, PullRequest: 86, Why: record.ConflictCheckNotGreen}

	t.Run("a merge-forward ask the workflow no longer delivers", func(t *testing.T) {
		t.Parallel()
		publisher := &holderPublisher{}
		// The record holds no merge forward: the workflow dropped the ask.
		runner, _, pool, _ := mergeForwardRunner(t, publisher, nil)
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", ask, time.Now().Add(-time.Minute)))
		s.run(t, runner, pool, row, "the workflow no longer delivers it")
		if lines := textLines(s.logs.String(), `msg="outbox merge-forward message finished undelivered: the workflow no longer delivers it"`); len(lines) != 1 {
			t.Fatalf("logged %q, want the row's one finished-undelivered line", lines)
		}
		if attempts, _ := publisher.snapshot(); attempts != 0 {
			t.Fatalf("published %d times, want nothing", attempts)
		}
	})

	t.Run("a merge-forward ask whose role's claim has retired", func(t *testing.T) {
		t.Parallel()
		publisher := &holderPublisher{}
		runner, sup, pool, _ := mergeForwardRunner(t, publisher, &record.MergeForward{Head: "sha-1", Base: "main", Phase: phase.Testing,
			Why: record.ConflictCheckNotGreen, AskedAt: time.Now()})
		if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: mustClaimToken(t, "LEGION-208", claim.RoleImplementer),
			Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleImplementer, State: supervise.StateRetired}, ""); err != nil {
			t.Fatalf("create the retired implementer: %v", err)
		}
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", ask, time.Now().Add(-time.Minute)))
		s.run(t, runner, pool, row, "its role's claim has failed or retired")
		if lines := textLines(s.logs.String(), `msg="outbox merge-forward message finished undelivered: the role's claim has failed or retired"`); len(lines) != 1 {
			t.Fatalf("logged %q, want the row's one line naming its retired claim", lines)
		}
		if attempts, _ := publisher.snapshot(); attempts != 0 {
			t.Fatalf("published %d times, want nothing to a retired claim", attempts)
		}
	})
}

// boardHeldIssue is LEGION-208, the issue the board and held-message cases' rows are of, standing
// in at with status.
func boardHeldIssue(at phase.Phase, status string) record.Issue {
	return record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Work", Phase: at, Generation: 1, Status: status, Rank: "U"}
}

// boardHeldPullRequest records pr.
func boardHeldPullRequest(t *testing.T, pool *store.Pool, records record.Store, pr record.PullRequest) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPullRequest(ctx, tx, pr, record.PullRequestWritePut)
	}); err != nil {
		t.Fatalf("record pull request #%d: %v", pr.Number, err)
	}
}
