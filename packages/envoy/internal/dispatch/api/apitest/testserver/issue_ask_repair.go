//go:build testhooks

package testserver

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

func ReopenWithoutRestoring(t *testing.T, f RepairFixture, issue, status string, actor model.Actor) {
	t.Helper()
	handled := HandledIssueWakes(t, f, issue)
	ctx := poolguard.WithTransactionTracking(context.Background())
	if _, err := f.Database.Pool.Exec(ctx, `update issues set status = $2, closed_at = null, updated_at = now() where key = $1`, issue, status); err != nil {
		t.Fatalf("reopen %s: %v", issue, err)
	}
	AppendIssueEvent(t, f, issue, "issue.updated", status, actor)
	SignalIssueChange(t, f, issue)
	AwaitIssueWake(t, f, issue, handled)
}

func SignalIssueChange(t *testing.T, f RepairFixture, issue string) {
	t.Helper()
	other := roombus.New(f.Rooms, "another process", roombus.Options{})
	other.PublishSignal(roombus.Signal{Change: roombus.ChangeIssue, Issue: issue})
	other.Flush(testwait.Context(t))
}

func HandledIssueWakes(t *testing.T, f RepairFixture, issue string) map[string]int64 {
	t.Helper()
	rows, err := f.Database.Pool.Query(poolguard.WithTransactionTracking(context.Background()),
		`select id::text from artifacts where issue_key = $1 and kind = 'doc'`, issue)
	if err != nil {
		t.Fatalf("list the documents of %s: %v", issue, err)
	}
	documents, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the documents of %s: %v", issue, err)
	}
	handled := make(map[string]int64, len(documents))
	for _, document := range documents {
		handled[document] = notifiedIssueCloses(t, f, document)
	}
	return handled
}

func notifiedIssueCloses(t *testing.T, f RepairFixture, document string) int64 {
	t.Helper()
	counters, err := f.Documents.RoomCounters(document)
	if err != nil {
		t.Fatalf("read the room counters of document %s: %v", document, err)
	}
	return counters.NotifiedIssueCloses
}

func IssueWakeHandledSince(t *testing.T, f RepairFixture, before map[string]int64) (map[string]int64, bool) {
	t.Helper()
	handled, every := make(map[string]int64, len(before)), true
	for document, count := range before {
		handled[document] = notifiedIssueCloses(t, f, document)
		every = every && handled[document] > count
	}
	return handled, every
}

func AwaitIssueWake(t *testing.T, f RepairFixture, issue string, before map[string]int64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the wake of %s to be handled for each of its documents, past the counts %v (the counts handled)", issue, before), func() (map[string]int64, bool) {
		return IssueWakeHandledSince(t, f, before)
	})
}

func AppendIssueEvent(t *testing.T, f RepairFixture, issue, eventType, status string, actor model.Actor) {
	t.Helper()
	ctx := poolguard.WithTransactionTracking(context.Background())
	tx, err := f.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the %s event: %v", eventType, err)
	}
	defer tx.Rollback(ctx)
	if _, err := f.Deps.Events.Append(ctx, tx, core.OwnerEventForTest(core.IssueOwnerForTest(issue), eventType, actor, model.IssueEventPayload{Issue: model.Issue{Key: issue, Status: status}})); err != nil {
		t.Fatalf("append the %s event of %s: %v", eventType, issue, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the %s event of %s: %v", eventType, issue, err)
	}
}
