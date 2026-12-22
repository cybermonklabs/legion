package daemon

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestACloseRowThatDispatchRefusesForItsChecksTellsTheArchitect(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	const message = "Check c-tests has not passed."
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	now := time.Now().UTC()
	putOutboxIssue(t, pool, records, record.Issue{Key: issue, Project: "LEGION", Tree: issue,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Title: issue, Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "in_progress"})
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, record.CloseStatusWrite("done", "in_progress", "merged", 1), now))
	board := &outboxDispatch{
		issue:     dispatch.Issue{Key: issue, Status: "in_progress", LastSeq: 4},
		statusErr: &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CHECKS_NOT_PASSING", Message: message, Echoed: true},
	}
	runner := &outbox{pool: pool, records: records, dispatchProject: "LEGION", dispatch: board,
		log: quietLogger(), now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}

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
		from outbox where issue = $1 and kind = $2`, issue, record.OutboxKindNotice).Scan(&kind, &role, &reason); err != nil {
		t.Fatalf("read the architect's notice after the refused close (the close must not be retried): %v", err)
	}
	if kind != "message-refused" || role != string(claim.RoleArchitect) || !strings.Contains(reason, message) {
		t.Fatalf("notice = kind %q role %q reason %q, want an architect's refusal notice naming %q", kind, role, reason, message)
	}
}
