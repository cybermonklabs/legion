package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/issuelock"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestAStatusRowWritesNothingOverAnAcceptanceTheRecordHolds(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	for _, tc := range []struct {
		key    string
		at     phase.Phase
		writes []string
	}{
		{key: "LEGION-781", at: phase.Retro},
		{key: "LEGION-782", at: phase.Merging},
		{key: "LEGION-783", at: phase.Accepting, writes: []string{"in_progress"}},
	} {
		t.Run(string(tc.at), func(t *testing.T) {
			putOutboxIssue(t, pool, records, record.Issue{Key: tc.key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: tc.key, Title: tc.key, Phase: tc.at, Generation: 1, Status: "retro", DispatchStatus: "retro"})
			client := &outboxDispatch{issue: dispatch.Issue{Key: tc.key, Status: "retro", LastSeq: 9}}
			runner := &outbox{pool: pool, records: records, dispatch: client, log: quietLogger(), issueLocks: &issuelock.Locks{}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			if err := runner.execute(context.Background(), leasedOutboxRow(t, pool, records, mustOutboxRow(t, tc.key, record.OrdinaryStatusWrite("in_progress", "retro", ""), time.Now()))); err != nil {
				t.Fatalf("execute the row: %v", err)
			}
			if !slices.Equal(client.statuses, tc.writes) {
				t.Fatalf("Dispatch writes with the record in %s = %q, want %q", tc.at, client.statuses, tc.writes)
			}
		})
	}
}

func TestAStatusRowDroppedWhileItWaitsOnTheLockRunsNothing(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	for _, tc := range []struct {
		name, key string
		drop      func(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error
	}{
		{name: "close_root's drop of the issue's status rows", key: "LEGION-804", drop: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
			return records.DropStatusWrites(ctx, tx, row.Issue)
		}},
		{name: "a delete of the row", key: "LEGION-805", drop: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
			return records.DropOutboxRows(ctx, tx, []int64{row.ID})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			putOutboxIssue(t, pool, records, record.Issue{Key: tc.key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: tc.key, Title: tc.key, Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress"})
			leased := leasedOutboxRow(t, pool, records, mustOutboxRow(t, tc.key, record.OrdinaryStatusWrite("in_progress", "todo", ""), time.Now()))
			client := &outboxDispatch{getErr: errors.New("Dispatch is unreachable")}
			waiting := make(chan string, 1)
			locks := &issuelock.Locks{Waiting: func(issue string) { waiting <- issue }}
			runner := &outbox{pool: pool, records: records, dispatch: client, log: quietLogger(), issueLocks: locks, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			release := locks.Accept(tc.key)
			done := make(chan error, 1)
			go func() { done <- runner.execute(context.Background(), leased) }()
			select {
			case err := <-done:
				release()
				t.Fatalf("the status row ran while the act held its issue's lock: %v", err)
			case <-waiting:
			case <-time.After(time.Minute):
				release()
				t.Fatal("the status row neither ran nor waited on its issue's lock within a minute")
			}
			if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
				return tc.drop(ctx, tx, leased)
			}); err != nil {
				release()
				t.Fatalf("drop the status row while it waits: %v", err)
			}
			release()
			select {
			case err := <-done:
				if !errors.Is(err, record.ErrOutboxLeaseLost) {
					t.Fatalf("the dropped status row answered %v, want its lost lease: a run that reads Dispatch fails on its read", err)
				}
			case <-time.After(time.Minute):
				t.Fatal("the status row did not finish within a minute of the lock's release")
			}
		})
	}
}

func TestAStatusRowWaitsForAnAcceptanceOfItsIssue(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const key = "LEGION-784"
	putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: key, Title: key, Phase: phase.Testing, Generation: 1, Status: "retro", DispatchStatus: "in_progress"})
	client := &outboxDispatch{issue: dispatch.Issue{Key: key, Status: "in_progress", LastSeq: 4}}
	waiting := make(chan string, 1)
	locks := &issuelock.Locks{Waiting: func(issue string) { waiting <- issue }}
	runner := &outbox{pool: pool, records: records, dispatch: client, log: quietLogger(), issueLocks: locks, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

	accepted := locks.Accept(key)
	done := make(chan error, 1)
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, key, record.OrdinaryStatusWrite("retro", "in_progress", ""), time.Now()))
	go func() { done <- runner.execute(context.Background(), row) }()
	select {
	case err := <-done:
		accepted()
		t.Fatalf("the row ran while an acceptance of its issue held the lock: %v, writes %q", err, client.statuses)
	case issue := <-waiting:
		if issue != key {
			accepted()
			t.Fatalf("the row waited on the lock of %s, want %s", issue, key)
		}
	case <-time.After(time.Minute):
		accepted()
		t.Fatal("the row neither ran nor waited on its issue's lock within a minute")
	}
	if len(client.statuses) != 0 {
		accepted()
		t.Fatalf("the row wrote %q before it waited on its issue's lock", client.statuses)
	}
	accepted()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("execute the row: %v", err)
		}
	case <-time.After(time.Minute):
		t.Fatal("the row did not run within a minute of the acceptance's end")
	}
	if want := []string{"retro"}; !slices.Equal(client.statuses, want) {
		t.Fatalf("Dispatch writes = %q, want %q once the acceptance ended", client.statuses, want)
	}
}

func TestACloseRootKeepsTheTreeThroughAdmissionUntilDispatchClosesIt(t *testing.T) {
	t.Parallel()
	for _, daemonAsked := range []bool{true, false} {
		ctx := context.Background()
		pool := isolatedOutboxPool(t)
		w := tickRuntimeIn(t, pool, &tickDispatch{}, "LEGION")
		seedTickIssue(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
			Title: "Root", Tree: "LEGION-1", Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A",
			HandedOver: true, LastDispatchSeq: 1})
		if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := record.NewStore().PutSlot(ctx, tx, record.Slot{Issue: "LEGION-1", Index: 0, AdmittedAt: time.Now()}); err != nil {
				return err
			}
			return openTreeTx(ctx, tx, "LEGION", "LEGION-1")
		}); err != nil {
			t.Fatalf("give LEGION-1 its slot and open its tree: %v", err)
		}
		if daemonAsked {
			if result, err := intake.ApplyFact(ctx, pool, "api", "close", intake.CloseRoot{Issue: "LEGION-1", Reason: "moot"}, w.handlers...); err != nil || result.Refusal != nil {
				t.Fatalf("the close = %+v, %v; want it taken", result.Refusal, err)
			}
			got := recordOf(t, pool, record.NewStore(), "LEGION-1")
			if !record.InWorkflow(got) || got.Status != "in_progress" || got.DispatchStatus != "in_progress" {
				t.Fatalf("after the close's fact, LEGION-1 = phase %s status %s, Dispatch %s; want it in the workflow at in_progress until Dispatch closes it",
					got.Phase, got.Status, got.DispatchStatus)
			}
			var closes int
			if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = $2 and payload->>'kind' = $3 and payload->>'status' = 'done'`,
				"LEGION-1", string(record.OutboxKindDispatchStatus), string(record.CloseStatusRow)).Scan(&closes); err != nil {
				t.Fatalf("count the close requests of LEGION-1: %v", err)
			}
			if closes != 1 {
				t.Fatalf("after the close's fact, LEGION-1 holds %d close requests, want one", closes)
			}
		}
		done := intake.DispatchIssue{Key: "LEGION-1", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed", Status: "done", Title: "Root", Rank: "A",
			HandedOver: true, DaemonActor: daemonAsked}
		if _, err := intake.ApplyFact(ctx, pool, "dispatch", "done-event", done, w.handlers...); err != nil {
			t.Fatalf("apply the done event: %v", err)
		}
		if got := recordOf(t, pool, record.NewStore(), "LEGION-1"); record.InWorkflow(got) {
			t.Fatalf("after Dispatch's done (asked by the daemon: %t), LEGION-1 = phase %s status %s, want it out of the workflow", daemonAsked, got.Phase, got.Status)
		}
	}
}

func TestNoOutboxFinishWritesTheRecordsDispatchStatus(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const key = "LEGION-208"
	putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: key, Title: key, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "todo",
		Rank: "U", HandedOver: true, LastDispatchSeq: 1})
	enqueueOutbox(t, pool, records, mustOutboxRow(t, key, record.OrdinaryStatusWrite("in_progress", "todo", ""), time.Now()))
	client := &outboxDispatch{issue: dispatch.Issue{Key: key, Status: "todo", LastSeq: 1}}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: client, log: quietLogger(), issueLocks: &issuelock.Locks{},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("drain the outbox: %v", err)
	}

	if want := []string{"in_progress"}; !slices.Equal(client.statuses, want) {
		t.Fatalf("Dispatch was written %v, want the start's %v", client.statuses, want)
	}
	if got := outboxRows(t, pool); got != 0 {
		t.Fatalf("outbox rows after the write = %d, want the row finished", got)
	}
	if got := readIssue(t, pool, key); got == nil || got.Status != "in_progress" || got.DispatchStatus != "todo" || got.LastDispatchSeq != 1 {
		t.Fatalf("the record = %+v, want status in_progress and the todo Dispatch last told the daemon at 1: the write's own event records it", got)
	}
}

// An issue the daemon closed on its checks keeps the status it ended in until Dispatch's close
// arrives, so its record never carries a status of done in the window between Dispatch committing
// the verified close and the record applying issue.closed. A status row that runs in that window
// must still write nothing over the close, which record.ClosedByItsRecord states: a recorded
// status of done is only one of its two forms. The row observes the done Dispatch shows, since a
// row whose observed status Dispatch has moved away from is dropped before the close is judged
// (statusMoved). A record whose checks have not closed it is still written, so the read drops no
// row of an issue the daemon has not finished with.
func TestAStatusRowWritesNothingOverTheCloseOfAnIssueClosedOnItsChecks(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	closedAt := time.Date(2026, 12, 25, 19, 59, 43, 0, time.UTC)
	for _, tc := range []struct {
		name, key, status string
		at                phase.Phase
		closedOnChecks    bool
		writes            []string
	}{
		{name: "closed on its checks, before the record applies Dispatch's close", key: "LEGION-791",
			at: phase.Done, status: "testing", closedOnChecks: true},
		{name: "the close applied, the record at done", key: "LEGION-792", at: phase.Done, status: record.DoneStatus},
		{name: "verifying, its checks still to come", key: "LEGION-793", at: phase.Verifying, status: "testing",
			writes: []string{"in_progress"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := record.Issue{Key: tc.key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: tc.key, Title: tc.key, Phase: tc.at, Generation: 1, Status: tc.status,
				DispatchStatus: tc.status, LastDispatchSeq: 4}
			if tc.closedOnChecks {
				issue.ClosedOnChecksAt = &closedAt
			}
			putOutboxIssue(t, pool, records, issue)
			client := &outboxDispatch{issue: dispatch.Issue{Key: tc.key, Status: record.DoneStatus, LastSeq: 9}}
			runner := &outbox{pool: pool, records: records, dispatch: client, log: quietLogger(), issueLocks: &issuelock.Locks{}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			row := mustOutboxRow(t, tc.key, record.OrdinaryStatusWrite("in_progress", record.DoneStatus, ""), time.Now())
			if err := runner.execute(context.Background(), leasedOutboxRow(t, pool, records, row)); err != nil {
				t.Fatalf("execute the row: %v", err)
			}
			if !slices.Equal(client.statuses, tc.writes) {
				t.Fatalf("Dispatch writes with the record at %s holding %s (closed on its checks: %t) = %q, want %q",
					tc.at, tc.status, tc.closedOnChecks, client.statuses, tc.writes)
			}
		})
	}
}

type sendingBoard struct {
	*historyBoard
	wrote  []string
	unread error
	meets  func()
}

func (b *sendingBoard) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	if b.unread != nil {
		return dispatch.EventPage{}, b.unread
	}
	return b.historyBoard.EventsPage(ctx, key, after)
}

func (b *sendingBoard) SetStatusAt(_ context.Context, issue dispatch.Issue, status string) (dispatch.Issue, error) {
	if meets := b.meets; meets != nil {
		b.meets = nil
		meets()
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CHANGED", Message: "the issue changed after its read"}
	}
	b.wrote = append(b.wrote, status)
	return issue, nil
}

func (h *historyRig) sendsStatusRows() []string {
	h.t.Helper()
	wrote, err := h.sendStatusRows(nil, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	return wrote
}

func (h *historyRig) sendStatusRows(unread error, meets func()) ([]string, error) {
	h.t.Helper()
	rows, err := h.pool.Query(h.t.Context(), `select id from outbox where issue = $1 and kind = $2 order by id`, xpRoot, string(record.OutboxKindDispatchStatus))
	if err != nil {
		h.t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		h.t.Fatal(err)
	}
	board := &sendingBoard{historyBoard: h.served, unread: unread, meets: meets}
	runner := &outbox{pool: h.pool, records: record.NewStore(), dispatch: board, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	for _, id := range ids {
		var row record.OutboxRow
		if err := store.Transact(h.t.Context(), h.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			row, _, err = record.NewStore().ClaimRow(ctx, tx, id, time.Now().Add(time.Hour), outboxLease)
			return err
		}); err != nil {
			h.t.Fatal(err)
		}
		if err := runner.execute(h.t.Context(), row); err != nil {
			return board.wrote, fmt.Errorf("status row %d: %w", id, err)
		}
	}
	return board.wrote, nil
}

func TestAStatusRowWaitsForTheLogOfItsRoot(t *testing.T) {
	t.Parallel()
	h := newHistoryRig(t, renameOfAFreeRoot)
	for _, step := range []rootStep{parkRoot, todoRoot} {
		h.deliver(h.store(step))
		h.admit()
	}
	h.store(editRoot)
	unavailable := &dispatch.TransientError{Err: errors.New("Dispatch does not answer")}
	if wrote, err := h.sendStatusRows(unavailable, nil); !errors.Is(err, unavailable) || len(wrote) != 0 {
		t.Fatalf("with an event log that cannot be read the daemon writes %v and answers %v, want no write and the read's failure, so the row is tried again", wrote, err)
	}
}

func TestAStatusRowWritesNothingOverAStopThatItsWriteMeets(t *testing.T) {
	t.Parallel()
	h := newHistoryRig(t, renameOfAFreeRoot)
	for _, step := range []rootStep{parkRoot, todoRoot} {
		h.deliver(h.store(step))
		h.admit()
	}
	if wrote, err := h.sendStatusRows(nil, func() { h.storeAll([]rootStep{parkRoot, sessionTodo}) }); err != nil || len(wrote) != 0 {
		t.Fatalf("after a write that Dispatch refuses, since a person parked the issue first, the daemon writes %v and answers %v, want no write", wrote, err)
	}
}

func TestAStatusRowWritesNothingOverAStopOfItsRoot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		later  []rootStep
		writes bool
	}{
		{"nothing later", nil, true},
		{"an edit", []rootStep{editRoot}, true},
		{"a session's in_progress and todo", []rootStep{begunBySome, sessionTodo}, true},
		{"a session's in_progress and a person's todo", []rootStep{begunBySome, todoRoot}, true},
		{"the label removed", []rootStep{unlabelled}, false},
		{"the label removed and set again", []rootStep{unlabelled, relabelled}, false},
		{"a stop notice", []rootStep{stopFromAbove}, false},
		{"a park and a session's todo", []rootStep{parkRoot, sessionTodo}, false},
	} {
		for _, taken := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, taken by the daemon: %t", tc.name, taken), func(t *testing.T) {
				t.Parallel()
				h := newHistoryRig(t, renameOfAFreeRoot)
				for _, step := range []rootStep{parkRoot, todoRoot} {
					h.deliver(h.store(step))
					h.admit()
				}
				if got := h.end(); got.Ends != "runs" || got.Status != "in_progress" {
					t.Fatalf("premise: the todo starts no run: %+v", got)
				}
				later := h.storeAll(tc.later)
				if taken {
					h.deliver(later...)
				}
				if got := h.sendsStatusRows(); (len(got) > 0) != tc.writes {
					t.Errorf("the daemon writes %v, want a write: %t; root %+v", got, tc.writes, h.end())
				}
			})
		}
	}
}
