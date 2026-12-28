package daemon

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const closeChecksIssue = "LEGION-208"

func queuedCloseForChecks(t *testing.T, refusal *dispatch.Error) (*outbox, *outboxDispatch) {
	t.Helper()
	const issue = closeChecksIssue
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	now := time.Now().UTC()
	putOutboxIssue(t, pool, records, record.Issue{Key: issue, Project: "LEGION", Tree: issue,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Title: issue, Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "in_progress"})
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, record.CloseStatusWrite("done", "in_progress", "merged", 1), now))
	board := &outboxDispatch{
		issue:     dispatch.Issue{Key: issue, Status: "in_progress", LastSeq: 4},
		statusErr: refusal,
	}
	runner := &outbox{pool: pool, records: records, dispatchProject: "LEGION", dispatch: board,
		log: quietLogger(), now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
	return runner, board
}

func TestACloseRowThatDispatchRefusesForItsChecksTellsTheArchitect(t *testing.T) {
	t.Parallel()
	const message = "Check c-tests has not passed."
	runner, board := queuedCloseForChecks(t, &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CHECKS_NOT_PASSING", Message: message})
	pool := runner.pool

	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatalf("run the close: %v", err)
	}
	if !slices.Equal(board.statuses, []string{"done"}) {
		t.Fatalf("Dispatch status writes = %q, want one done write", board.statuses)
	}
	if got := outboxRows(t, pool); got != 1 {
		t.Fatalf("outbox holds %d rows, want only the architect's notice", got)
	}
	var kind, role, reason string
	if err := pool.QueryRow(t.Context(), `select payload->>'kind', payload->>'role', payload->>'reason'
		from outbox where issue = $1 and kind = $2`, closeChecksIssue, record.OutboxKindNotice).Scan(&kind, &role, &reason); err != nil {
		t.Fatalf("read the architect's notice after the refused close (the close must not be retried): %v", err)
	}
	if kind != "message-refused" || role != string(claim.RoleArchitect) || !strings.Contains(reason, message) {
		t.Fatalf("notice = kind %q role %q reason %q, want an architect's refusal notice naming %q", kind, role, reason, message)
	}
}

func TestACloseRetriesWhenDispatchCannotReadItsChecks(t *testing.T) {
	t.Parallel()
	runner, board := queuedCloseForChecks(t, &dispatch.Error{
		Status: http.StatusServiceUnavailable, Code: "ISSUE_CHECKS_UNREADABLE", Message: "GitHub did not answer the check read.",
	})
	now := runner.now()
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatalf("run the close during the outage: %v", err)
	}
	if !slices.Equal(board.statuses, []string{"done"}) {
		t.Fatalf("Dispatch status writes = %q, want one done attempt", board.statuses)
	}
	if got := outboxRows(t, runner.pool); got != 1 {
		t.Fatalf("outbox holds %d rows, want only the pending close and no notice", got)
	}
	var attempts int
	var next time.Time
	if err := runner.pool.QueryRow(t.Context(), `select attempts, next_at from outbox where issue = $1 and kind = $2 and payload->>'kind' = $3`,
		closeChecksIssue, record.OutboxKindDispatchStatus, record.CloseStatusRow).Scan(&attempts, &next); err != nil {
		t.Fatalf("read pending close after the outage (it must not be retired): %v", err)
	}
	if attempts != 1 || !next.After(now) {
		t.Fatalf("close retry = attempt %d at %v, want one attempt and a later retry", attempts, next)
	}

	board.statusErr, board.statusApplied = nil, true
	runner.now = func() time.Time { return next }
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatalf("run the close after the outage: %v", err)
	}
	if !slices.Equal(board.statuses, []string{"done", "done"}) || board.issue.Status != "done" {
		t.Fatalf("Dispatch status writes = %q, issue status = %q, want the retry to close the issue", board.statuses, board.issue.Status)
	}
	if got := outboxRows(t, runner.pool); got != 0 {
		t.Fatalf("outbox holds %d rows after the close landed, want none", got)
	}
}
