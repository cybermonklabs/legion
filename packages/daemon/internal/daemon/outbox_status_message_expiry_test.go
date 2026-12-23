package daemon

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestStatusReasonExpiryDoesNotEndTheStatusWrite(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Now().UTC()
	const issue = "LEGION-208"
	pool, records := isolatedOutboxPool(t), record.NewStore()
	payload := record.OrdinaryStatusWrite("in_progress", "todo", "Move back to implementation after testing.")
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, payload, now))
	client := &outboxDispatch{issue: dispatch.Issue{Key: issue, Status: "todo"}, postErr: errors.New("lost reason POST reply")}
	runner := &outbox{pool: pool, records: records, dispatch: client, dispatchProject: "LEGION", now: func() time.Time { return now }}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(client.messages) != 1 || len(client.statuses) != 0 || outboxRows(t, pool) != 1 {
		t.Fatalf("before expiry: posts = %q, statuses = %q; want one POST, no status write and one pending row", client.messages, client.statuses)
	}

	now = now.Add(25 * time.Hour)
	client.postErr = nil
	client.statusErr = errors.New("Dispatch unavailable for status write")
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(client.statuses, []string{"in_progress"}) || len(client.messages) != 1 || outboxRows(t, pool) != 1 {
		t.Fatalf("after reason expiry: posts = %q, statuses = %q; want no new POST, one failed status write and one pending row", client.messages, client.statuses)
	}

	now = now.Add(time.Hour)
	client.statusErr = nil
	client.statusApplied = true
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if client.issue.Status != "in_progress" || len(client.messages) != 1 || outboxRows(t, pool) != 0 {
		t.Fatalf("after status retry: issue status = %q, posts = %q; want in_progress, no new POST and no pending row", client.issue.Status, client.messages)
	}
}

func TestStatusReadFailureDoesNotStartTheReasonKeyWindow(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Now().UTC()
	const issue = "LEGION-208"
	pool, records := isolatedOutboxPool(t), record.NewStore()
	payload := record.OrdinaryStatusWrite("in_progress", "todo", "Move back to implementation after testing.")
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, payload, now))
	client := &outboxDispatch{issue: dispatch.Issue{Key: issue, Status: "todo"}, getErr: errors.New("Dispatch unavailable for issue read"), statusApplied: true}
	runner := &outbox{pool: pool, records: records, dispatch: client, dispatchProject: "LEGION", now: func() time.Time { return now }}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(client.messages) != 0 || len(client.statuses) != 0 || outboxRows(t, pool) != 1 {
		t.Fatalf("failed issue read: posts = %q, statuses = %q; want no writes and one pending row", client.messages, client.statuses)
	}

	now = now.Add(25 * time.Hour)
	client.getErr = nil
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(client.messages) != 1 || client.issue.Status != "in_progress" || outboxRows(t, pool) != 0 {
		t.Fatalf("after read recovered: posts = %q, issue status = %q; want one POST, in_progress and no pending row", client.messages, client.issue.Status)
	}
}

func TestSetBackWithExpiredFenceStillRestoresAStatusWriteThatLanded(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Now().UTC()
	const issue = "LEGION-208"
	pool, records := isolatedOutboxPool(t), record.NewStore()
	payload := record.ReassertStatusWrite("in_progress", "done", 42)
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, payload, now))
	client := &outboxDispatch{issue: dispatch.Issue{Key: issue, Status: "todo", LastSeq: 42}, postErr: errors.New("lost fence POST reply")}
	runner := &outbox{pool: pool, records: records, dispatch: client, dispatchProject: "LEGION", now: func() time.Time { return now }}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(client.messages) != 1 || len(client.afters) != 0 || outboxRows(t, pool) != 1 {
		t.Fatalf("before expiry: posts = %q, event reads = %v; want one POST, no event reads and one pending row", client.messages, client.afters)
	}

	now = now.Add(25 * time.Hour)
	client.postErr = nil
	client.statusApplied = true
	reads := 0
	client.issueRead = func() {
		reads++
		if reads == 2 {
			client.issue.Status, client.issue.LastSeq = "done", 43
		}
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(client.messages) != 1 || !slices.Equal(client.afters, []int64{42}) ||
		!slices.Equal(client.statusSeqs, []int64{43}) || client.issue.Status != "in_progress" || outboxRows(t, pool) != 0 {
		t.Fatalf("after fence expiry: posts = %q, event reads = %v, status = %q, write sequences = %v; want no new POST, a read after 42, restoration at 43 and no pending row",
			client.messages, client.afters, client.issue.Status, client.statusSeqs)
	}
}
