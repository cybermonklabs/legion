package daemon

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestARefusedMergeNoticeStaysOnItsIssueOnce(t *testing.T) {
	t.Parallel()
	refusedMergeNoticeOnce(t, nil)
}

func TestARefusedMergeNoticeIsNotRepeatedWhenItsIssueRefusesThePost(t *testing.T) {
	t.Parallel()
	refusedMergeNoticeOnce(t, &dispatch.Error{Status: http.StatusNotFound, Code: dispatch.IssueNotFound, Message: "the issue no longer exists"})
}

func TestARefusedMergeNoticeDoesNotRetryAfterDispatchReportsKeyReuse(t *testing.T) {
	t.Parallel()
	refusedMergeNoticeOnce(t, &dispatch.Error{Status: http.StatusUnprocessableEntity, Code: dispatch.IdempotencyKeyReused, Message: "the key was used with a different comment", Echoed: true})
}

func refusedMergeNoticeOnce(t *testing.T, postErr error) {
	t.Helper()
	const issue, repo, head = "LEGION-208", "acme/widgets", "sha-1"
	const kind = record.OutboxKindRoleMessage
	t.Run(string(kind), func(t *testing.T) {
		now := time.Now().UTC()
		publisher := &outboxPublisher{err: notify.ErrMessageRefused{Status: http.StatusRequestEntityTooLarge,
			Message: "bus: the message is too large: nats: maximum payload exceeded"}}
		runner, sup, pool, _ := pullRequestDeliveryRunnerAt(t, publisher, phase.Merging, "retro")
		board := &noticeOutageIssueBoard{
			refusingNoticeBoard: refusingNoticeBoard{postingDispatch: postingDispatch{t: t}},
			postErr:             postErr,
		}
		runner.dispatch = board
		merger := launchedClaim(t, sup, issue, issue, claim.RoleMerger)
		pr := record.PullRequest{Issue: issue, Repo: repo, Number: 86, Branch: claim.IssueBranch(issue), Base: "main",
			HeadSHA: head, ConflictingHead: head, HeadUpdatedAt: now, State: record.PullRequestOpen,
			Mergeability: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
			Failing: []string{}, CheckRuns: []record.AttemptRun{}}
		pr.ConflictNotice = &record.ConflictNoticeState{Head: head, Generation: 1, Phase: phase.Merging, Owner: merger}
		payload := record.RoleMessage{Role: string(merger), Body: record.ConflictNotice(&pr), Conflict: &record.ConflictDelivery{
			Generation: 1, Phase: phase.Merging, Repo: repo, Number: pr.Number, Head: head}}
		row := mustOutboxRow(t, issue, payload, now.Add(-time.Minute))
		var original int64
		if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := runner.records.PutPullRequest(ctx, tx, pr); err != nil {
				return err
			}
			var err error
			original, err = runner.records.EnqueueID(ctx, tx, row)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var ran []int64
		for sweep := range 3 {
			at := now.Add(time.Duration(sweep) * time.Minute)
			runner.now = func() time.Time { return at }
			due, err := runner.listDue(t.Context(), issue, []record.OutboxKind{kind}, at)
			if err != nil {
				t.Fatal(err)
			}
			if sweep == 0 && (len(due) != 1 || due[0].ID != original) {
				t.Fatalf("first sweep found %v, want original %s row %d", due, kind, original)
			}
			for _, row := range due {
				ran = append(ran, row.ID)
				if err := runner.runRow(t.Context(), row); err != nil {
					t.Fatal(err)
				}
			}
		}
		publishes := publisher.publishes()
		board.mu.Lock()
		posts := append([]string(nil), board.posted[issue]...)
		board.mu.Unlock()
		t.Logf("REFUSAL COUNTS kind=%s topic=%s publishes=%d issue_attempts=%d issue_posts=%d row_ids=%v",
			kind, merger, len(publishes), len(board.attempts), len(posts), ran)
		if len(publishes) == 0 || publishes[0].topic != notify.RoleTopicPrefix+string(merger) {
			t.Fatalf("original row %d did not reach the refusing merger publish", original)
		}
		wantPosts := 1
		if postErr != nil {
			wantPosts = 0
		}
		if len(publishes) != 1 || len(board.attempts) != 1 || len(posts) != wantPosts || len(ran) != 1 || ran[0] != original {
			t.Fatalf("after three sweeps: publishes=%d issue_attempts=%d issue_posts=%d row_ids=%v; want one refused publish, one issue attempt, %d posts, and only original row %d",
				len(publishes), len(board.attempts), len(posts), ran, wantPosts, original)
		}
		if remaining := outboxRowsOfKind(t, pool, issue, kind); remaining != 0 {
			t.Fatalf("the original row ended but %d %s rows remain for the same launch", remaining, kind)
		}
		sent := publishes[0].message
		attempt := board.attempts[0]
		if sent == "" || attempt.issue != issue || !strings.Contains(attempt.body, sent) ||
			!strings.HasSuffix(attempt.body, fmt.Sprintf("<!-- legion-outbox:%d -->", original)) || wantPosts == 1 && posts[0] != attempt.body {
			t.Fatalf("the one issue attempt did not carry the refused %s request %q and original row %d's marker: %+v", kind, sent, original, attempt)
		}
		var stored *record.PullRequest
		if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			stored, err = runner.records.PullRequestRowByNumber(ctx, tx, repo, pr.Number)
			return err
		}); err != nil || stored == nil {
			t.Fatalf("read the still-open conflict after fallback: %v", err)
		}
		if stored.ConflictNotice == nil || stored.ConflictNotice.Delivered || stored.ConflictNotice.SentLaunch != 0 {
			t.Fatalf("the fallback must keep the conflict and credit no launch: %+v", stored.ConflictNotice)
		}
	})
}
