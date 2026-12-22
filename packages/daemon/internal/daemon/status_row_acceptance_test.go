package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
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
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A status row queued while the issue stood in accepting with Dispatch at its sign-off's retro —
// the status repair's needs_review — runs after the sign-off's fact has recorded the acceptance.
// Dispatch shows the retro the daemon records, so the row writes nothing: written, it would show
// the issue unaccepted while the daemon records it accepted. The control is the same row while the
// record still holds the issue in accepting, which writes.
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
		{key: "LEGION-783", at: phase.Accepting, writes: []string{"needs_review"}},
	} {
		t.Run(string(tc.at), func(t *testing.T) {
			putOutboxIssue(t, pool, records, record.Issue{Key: tc.key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: tc.key, Title: tc.key, Phase: tc.at, Generation: 1, Status: "retro", DispatchStatus: "retro"})
			client := &outboxDispatch{issue: dispatch.Issue{Key: tc.key, Status: "retro", LastSeq: 9}}
			runner := &outbox{pool: pool, records: records, dispatch: client, log: quietLogger(), issueLocks: &issuelock.Locks{}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			if err := runner.execute(context.Background(), leasedOutboxRow(t, pool, records, mustOutboxRow(t, tc.key, record.OrdinaryStatusWrite("needs_review", "retro", ""), time.Now()))); err != nil {
				t.Fatalf("execute the row: %v", err)
			}
			if !slices.Equal(client.statuses, tc.writes) {
				t.Fatalf("Dispatch writes with the record in %s = %q, want %q", tc.at, client.statuses, tc.writes)
			}
		})
	}
}

// lateLanding is outboxDispatch in front of which an act's request lands just before the
// set-back's fence posts: the issue moves to landed at the next sequence, and the fence takes the
// one after. With landed empty, nothing lands, and the fence alone moves the sequence.
type lateLanding struct {
	*outboxDispatch
	landed string
}

func (d *lateLanding) PostMessage(ctx context.Context, key, body, idempotencyKey string) error {
	if d.landed != "" {
		d.issue.Status, d.issue.LastSeq = d.landed, d.issue.LastSeq+1
	}
	d.issue.LastSeq++
	return d.outboxDispatch.PostMessage(ctx, key, body, idempotencyKey)
}

// The set-back an act queues before its request (the API's queueSetBack) settles the request from
// Dispatch alone, and never sends it again under its key, whose answer Dispatch keeps for a day:
//   - Dispatch still at the request's sequence, at the status before it: the request may still be
//     in flight, so the row posts a fence, after which no request fenced on that sequence lands, and
//     judges the read after it: a request that landed just before the fence is set back, and one
//     that did not leaves nothing to write;
//   - Dispatch past the request's sequence, at the request's status, a day later and with no key
//     the row could read: the request landed, and its status is set back;
//   - Dispatch past the request's sequence, at the status before it: the request never lands, and
//     nothing is written.
func TestASetBackSettlesItsRequestFromDispatchAlone(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	for _, tc := range []struct {
		name, key, shows, landed string
		seq                      int64
		fences                   int
		writes                   []string
	}{
		{name: "at the request's sequence, it lands before the fence", key: "LEGION-787", shows: "in_progress", landed: "done", seq: 9, fences: 1, writes: []string{"in_progress"}},
		{name: "at the request's sequence, nothing lands", key: "LEGION-788", shows: "in_progress", seq: 9, fences: 1},
		{name: "past the request's sequence, landed, its key long expired", key: "LEGION-789", shows: "done", seq: 10, writes: []string{"in_progress"}},
		{name: "past the request's sequence, never landed", key: "LEGION-790", shows: "in_progress", seq: 11},
	} {
		t.Run(tc.name, func(t *testing.T) {
			putOutboxIssue(t, pool, records, record.Issue{Key: tc.key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: tc.key, Title: tc.key, Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress"})
			client := &lateLanding{outboxDispatch: &outboxDispatch{issue: dispatch.Issue{Key: tc.key, Status: tc.shows, LastSeq: tc.seq}}, landed: tc.landed}
			runner := &outbox{pool: pool, records: records, dispatch: client, log: quietLogger(), issueLocks: &issuelock.Locks{}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			if err := runner.execute(context.Background(), leasedOutboxRow(t, pool, records, mustOutboxRow(t, tc.key, record.ReassertStatusWrite("in_progress", "done", 9), time.Now()))); err != nil {
				t.Fatalf("execute the row: %v", err)
			}
			if len(client.messages) != tc.fences || tc.fences > 0 && !strings.Contains(client.messages[0], "ends any chance that it lands later") {
				t.Fatalf("messages = %q, want %d fence", client.messages, tc.fences)
			}
			if !slices.Equal(client.statuses, tc.writes) || len(client.acceptanceWrites) != 0 {
				t.Fatalf("Dispatch writes %q and keyed resends %+v, want %q and no resend", client.statuses, client.acceptanceWrites, tc.writes)
			}
		})
	}
}

// A set-back left standing over a close the record holds writes nothing (overAcceptance). The
// control is a set-back left standing over a close the record does not hold (a refused close whose
// write back failed), which writes the old status back.
func TestASetBackOverACloseTheRecordHoldsWritesNothing(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	for _, tc := range []struct {
		name, key, recorded string
		at                  phase.Phase
		writes              []string
	}{
		{name: "standing over a close the record holds", key: "LEGION-802", recorded: "done", at: phase.Done},
		{name: "control: standing over a close the record does not hold", key: "LEGION-803", recorded: "in_progress", at: phase.Admitted, writes: []string{"in_progress"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			putOutboxIssue(t, pool, records, record.Issue{Key: tc.key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: tc.key, Title: tc.key, Phase: tc.at, Generation: 1, Status: tc.recorded, DispatchStatus: "done"})
			leased := leasedOutboxRow(t, pool, records, mustOutboxRow(t, tc.key, record.ReassertStatusWrite("in_progress", "done", 9), time.Now()))
			client := &outboxDispatch{issue: dispatch.Issue{Key: tc.key, Status: "done", LastSeq: 10}}
			runner := &outbox{pool: pool, records: records, dispatch: client, log: quietLogger(), issueLocks: &issuelock.Locks{}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			if err := runner.execute(context.Background(), leased); err != nil {
				t.Fatalf("execute the set-back: %v", err)
			}
			if !slices.Equal(client.statuses, tc.writes) || len(client.messages) != 0 {
				t.Fatalf("Dispatch writes %q and messages %q, want %q and none", client.statuses, client.messages, tc.writes)
			}
		})
	}
}

func TestAForbiddenCloseSetBackRetriesOnlyWhileItCanLand(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION"}, nil, workflowtest.Core)
	const (
		statusRefused = "STATUS_WRITE_NOT_PERMITTED: status write refused"
		waitEnded     = "the close no longer waits in the daemon"
	)
	for _, tc := range []struct {
		name, key, code                 string
		lastErrorAfterFirst             string
		waits, acceptsOnRetry, waitEnds bool
		daemonClosed                    bool
		writes                          int
		finished, wantUndoRetry         bool
		noticeCause                     string
	}{
		{name: "state arrives before retry", key: "LEGION-811", code: "STATUS_WRITE_NOT_PERMITTED", waits: true,
			acceptsOnRetry: true, writes: 2, finished: true, wantUndoRetry: true},
		{name: "refusal persists", key: "LEGION-812", code: "STATUS_WRITE_NOT_PERMITTED", waits: true,
			writes: 3, finished: true, wantUndoRetry: true, noticeCause: statusRefused},
		{name: "close no longer waits", key: "LEGION-813", code: "STATUS_WRITE_NOT_PERMITTED", waits: true,
			waitEnds: true, writes: 1, finished: true, wantUndoRetry: true, noticeCause: waitEnded},
		{name: "outside the close wait", key: "LEGION-814", code: "STATUS_WRITE_NOT_PERMITTED",
			writes: 1, finished: true, noticeCause: statusRefused},
		{name: "credential refusal", key: "LEGION-815", code: "FORBIDDEN", writes: 3},
		{name: "undo retry survives changed diagnostic text", key: "LEGION-817", code: "STATUS_WRITE_NOT_PERMITTED", waits: true,
			waitEnds: true, writes: 1, finished: true, wantUndoRetry: true, noticeCause: waitEnded,
			lastErrorAfterFirst: "the saved diagnostic was replaced"},
		{name: "credential failure does not acquire an undo retry", key: "LEGION-818", code: "FORBIDDEN", writes: 3,
			lastErrorAfterFirst: "retry the refused close undo: " + statusRefused},
		{name: "the daemon's committed close supersedes the retry", key: "LEGION-819", code: "STATUS_WRITE_NOT_PERMITTED",
			waits: true, waitEnds: true, daemonClosed: true, writes: 1, finished: true, wantUndoRetry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			now := time.Now().UTC().Truncate(time.Microsecond)
			issue := record.Issue{Key: tc.key, Tree: tc.key, Project: "LEGION", Title: tc.key, Repo: "acme/widgets",
				GitHubRepo: "acme/widgets", DefaultBranch: "main", Generation: 1, Status: "in_progress", DispatchStatus: "done"}
			write := func(waits bool) {
				t.Helper()
				issue.OwnState, issue.Phase = "", phase.Admitted
				if waits {
					issue.OwnState, issue.Phase = record.IssueVerifying, phase.Verifying
				} else if tc.daemonClosed {
					issue.Phase, issue.Status = phase.Done, record.DoneStatus
				}
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					return engine.WriteIssue(ctx, tx, issue)
				}); err != nil {
					t.Fatal(err)
				}
			}
			write(tc.waits)
			row := mustOutboxRow(t, tc.key, record.ReassertStatusWrite("in_progress", "done", 9), now)
			enqueueOutbox(t, pool, records, row)
			if err := pool.QueryRow(ctx, "select id from outbox where issue = $1 and kind = $2", tc.key, row.Kind).Scan(&row.ID); err != nil {
				t.Fatal(err)
			}
			client := &outboxDispatch{issue: dispatch.Issue{Key: tc.key, Status: "done", LastSeq: 9},
				statusErr: &dispatch.Error{Status: http.StatusForbidden, Code: tc.code, Message: "status write refused"}}
			r := &outbox{pool: pool, records: records, dispatch: client, log: quietLogger(),
				issueLocks: &issuelock.Locks{}, now: func() time.Time { return now }}
			for run := range 3 {
				if err := r.runRow(ctx, row); err != nil {
					t.Fatal(err)
				}
				var attempts int
				var next time.Time
				var closeUndoRefused bool
				err := pool.QueryRow(ctx, "select attempts, next_at, close_undo_refused from outbox where id = $1", row.ID).
					Scan(&attempts, &next, &closeUndoRefused)
				if errors.Is(err, pgx.ErrNoRows) {
					if run == 0 && tc.wantUndoRetry {
						t.Error("the first refusal ended the status row instead of recording a close undo retry")
					}
					break
				}
				if err != nil || attempts != run+1 || !next.Equal(now.Add(retryDelay(row.Kind, run))) {
					t.Fatalf("after try %d, attempts and next due = %d, %v (%v); want the status lane's backoff", run+1, attempts, next, err)
				}
				if closeUndoRefused != tc.wantUndoRetry {
					t.Errorf("after try %d, persisted close_undo_refused = %t, want %t", run+1, closeUndoRefused, tc.wantUndoRetry)
				}
				now = next
				if tc.acceptsOnRetry {
					client.statusErr, client.statusApplied = nil, true
				}
				if run == 0 && tc.lastErrorAfterFirst != "" {
					if _, err := pool.Exec(ctx, "update outbox set last_error = $1 where id = $2", tc.lastErrorAfterFirst, row.ID); err != nil {
						t.Fatal(err)
					}
				}
				if tc.waitEnds {
					write(false)
				}
			}
			if got := len(client.statuses); got != tc.writes {
				t.Fatalf("Dispatch status writes = %d, want %d", got, tc.writes)
			}
			wantStatus := "done"
			if tc.acceptsOnRetry {
				wantStatus = "in_progress"
			}
			if client.issue.Status != wantStatus {
				t.Fatalf("Dispatch shows %q, want %q after writes %q", client.issue.Status, wantStatus, client.statuses)
			}
			if finished := outboxRowsOfKind(t, pool, tc.key, record.OutboxKindDispatchStatus) == 0; finished != tc.finished {
				t.Fatalf("status row finished = %t, want %t", finished, tc.finished)
			}
			wantNotices := 0
			if tc.noticeCause != "" {
				wantNotices = 1
			}
			if got := outboxRowsOfKind(t, pool, tc.key, record.OutboxKindNotice); got != wantNotices {
				t.Fatalf("notice rows = %d, want %d", got, wantNotices)
			}
			if wantNotices == 1 {
				var kind, role, reason string
				err := pool.QueryRow(ctx, `select payload->>'kind', payload->>'role', payload->>'reason'
					from outbox where issue = $1 and kind = $2`, tc.key, record.OutboxKindNotice).Scan(&kind, &role, &reason)
				wantReason := "Dispatch kept " + tc.key + " closed. The daemon did not restore its previous status and will not retry. " + tc.noticeCause + "."
				if err != nil || kind != "message-refused" || role != "architect" || reason != wantReason {
					t.Fatalf("notice kind, role, reason = %q, %q, %q (%v); want message-refused for the architect: %q", kind, role, reason, err, wantReason)
				}
			}
		})
	}
}

// A close that beats the published wait can interrupt the move to testing. Dispatch only lets
// the daemon undo that close to the status it replaced.
func TestASetBackToTestingRestoresTheStatusAWaitingCloseReplaced(t *testing.T) {
	t.Parallel()
	t.Run("legacy close", func(t *testing.T) {
		t.Parallel()
		testSetBackRestoresPriorStatus(t, false)
	})
	t.Run("close carries its prior status", func(t *testing.T) {
		t.Parallel()
		testSetBackRestoresPriorStatus(t, true)
	})
}

func testSetBackRestoresPriorStatus(t *testing.T, priorFromEvent bool) {
	t.Helper()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const key = "LEGION-816"
	issue := record.Issue{Key: key, Tree: key, Project: "LEGION", Repo: "acme/widgets",
		DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Verifying, OwnState: record.IssueVerifying,
		Generation: 1, Status: "testing", DispatchStatus: "done"}
	putOutboxIssue(t, pool, records, issue)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.SetObservedCloseWaits(ctx, tx, issue.Key, true, "")
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	row := mustOutboxRow(t, key, record.ReassertStatusWrite("testing", "done", 9), now)
	if priorFromEvent {
		var err error
		row.Payload, err = json.Marshal(struct {
			record.StatusWrite
			PreviousStatus string `json:"previousStatus"`
		}{record.ReassertStatusWrite("testing", "done", 9), "in_progress"})
		if err != nil {
			t.Fatal(err)
		}
	}
	enqueueOutbox(t, pool, records, row)
	if err := pool.QueryRow(ctx, "select id from outbox where issue = $1 and kind = $2", key, row.Kind).Scan(&row.ID); err != nil {
		t.Fatal(err)
	}
	client := &strictCloseUndoDispatch{outboxDispatch: outboxDispatch{
		issue: dispatch.Issue{Key: key, Status: "done", LastSeq: 9},
		eventLog: []json.RawMessage{
			json.RawMessage(`{"seq":8,"type":"issue.updated","payload":{"key":"LEGION-816","status":"in_progress","changed":["status"]}}`),
			json.RawMessage(`{"seq":9,"type":"issue.closed","actor":{"kind":"session","id":"controller"},"payload":{"key":"LEGION-816","status":"done"}}`),
		},
	}}
	runner := &outbox{pool: pool, records: records, dispatch: client, log: quietLogger(),
		issueLocks: &issuelock.Locks{}, now: func() time.Time { return now }}
	if err := runner.runRow(ctx, row); err != nil {
		t.Fatal(err)
	}
	if client.issue.Status != "testing" || !slices.Equal(client.statuses, []string{"testing", "in_progress", "testing"}) ||
		!slices.Equal(client.statusSeqs, []int64{9, 9, 10}) {
		t.Fatalf("Dispatch shows %q after writes %v at %v; want the undo to in_progress at 9, then testing at 10",
			client.issue.Status, client.statuses, client.statusSeqs)
	}
	if priorFromEvent && slices.Contains(client.afters, int64(0)) {
		t.Fatalf("a close carrying its prior status read history from sequence 0: %v", client.afters)
	}
}

type strictCloseUndoDispatch struct{ outboxDispatch }

func (d *strictCloseUndoDispatch) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	events, err := d.EventsAfter(ctx, key, after)
	return dispatch.EventPage{Events: events, Last: d.issue.LastSeq}, err
}

func (d *strictCloseUndoDispatch) SetStatusAt(_ context.Context, issue dispatch.Issue, status string) (dispatch.Issue, error) {
	d.statuses = append(d.statuses, status)
	d.statusSeqs = append(d.statusSeqs, issue.LastSeq)
	if issue.LastSeq != d.issue.LastSeq {
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CHANGED"}
	}
	if d.issue.Status == "done" && status != "in_progress" {
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusForbidden, Code: "STATUS_WRITE_NOT_PERMITTED"}
	}
	d.issue.Status = status
	d.issue.LastSeq++
	return d.issue, nil
}

// A set-back the lane leased, and that waits on its issue's lock while the act holds it, is
// dropped meanwhile: by the act's taken close (DropStatusWrites), or by the route once nothing is
// left to undo (DropOutboxRows). Once the lock is free, the row reads its own lease and finishes
// with no Dispatch read and no error. Dispatch's issue read fails, so a run that reads Dispatch at
// all answers that read's error. The case fails with no lease check, and with the check read before
// the lock, which sees the lease the drop has not yet ended.
func TestASetBackDroppedWhileItWaitsOnTheLockRunsNothing(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	for _, tc := range []struct {
		name, key string
		drop      func(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error
	}{
		{name: "the taken close drops it", key: "LEGION-804", drop: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
			return records.DropStatusWrites(ctx, tx, row.Issue)
		}},
		{name: "the route deletes it once nothing is left to undo", key: "LEGION-805", drop: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
			return records.DropOutboxRows(ctx, tx, []int64{row.ID})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			putOutboxIssue(t, pool, records, record.Issue{Key: tc.key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: tc.key, Title: tc.key, Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress"})
			leased := leasedOutboxRow(t, pool, records, mustOutboxRow(t, tc.key, record.ReassertStatusWrite("in_progress", "done", 9), time.Now()))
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
				t.Fatalf("the set-back ran while the act held its issue's lock: %v", err)
			case <-waiting:
			case <-time.After(time.Minute):
				release()
				t.Fatal("the set-back neither ran nor waited on its issue's lock within a minute")
			}
			if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
				return tc.drop(ctx, tx, leased)
			}); err != nil {
				release()
				t.Fatalf("drop the set-back while it waits: %v", err)
			}
			release()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("the dropped set-back answered %v, want no error: a run that reads Dispatch fails on its read", err)
				}
			case <-time.After(time.Minute):
				t.Fatal("the set-back did not finish within a minute of the lock's release")
			}
		})
	}
}

// A status row of an issue whose acceptance holds its lock waits for the acceptance to end before
// it reads or writes anything of Dispatch, so it never writes between the acceptance's own write
// and its fact. The row is seen blocked on the issue's lock through issuelock.Locks.Waiting, so
// the test times no window: either the row runs while the acceptance holds the lock, which fails
// at once, or it is seen waiting on that lock.
func TestAStatusRowWaitsForAnAcceptanceOfItsIssue(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const key = "LEGION-784"
	putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: key, Title: key, Phase: phase.Testing, Generation: 1, Status: "testing", DispatchStatus: "in_progress"})
	client := &outboxDispatch{issue: dispatch.Issue{Key: key, Status: "in_progress", LastSeq: 4}}
	waiting := make(chan string, 1)
	locks := &issuelock.Locks{Waiting: func(issue string) { waiting <- issue }}
	runner := &outbox{pool: pool, records: records, dispatch: client, log: quietLogger(), issueLocks: locks, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

	accepted := locks.Accept(key)
	done := make(chan error, 1)
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, key, record.OrdinaryStatusWrite("testing", "in_progress", ""), time.Now()))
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
	if want := []string{"testing"}; !slices.Equal(client.statuses, want) {
		t.Fatalf("Dispatch writes = %q, want %q once the acceptance ended", client.statuses, want)
	}
}

// A close_root's own done event, through the handlers a live delivery runs (the mirror, the engine
// and admission), leaves the root in the workflow at the status the record holds, with Dispatch's
// done observed: admission stops at the sequence the engine recorded and writes no done over the
// record. The close's fact then decides, and takes the tree out of the workflow. The control is a
// person's done, which leaves the tree on its event.
func TestACloseRootsOwnDoneEventKeepsTheTreeThroughAdmission(t *testing.T) {
	t.Parallel()
	for _, daemonWrote := range []bool{true, false} {
		ctx := context.Background()
		pool := isolatedOutboxPool(t)
		w := tickRuntimeIn(t, pool, &tickDispatch{}, "LEGION")
		seedTickIssue(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
			Title: "Root", Tree: "LEGION-1", Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A",
			HandedOver: true, LastDispatchSeq: 1})
		// The root holds its slot and its tree runs, as an admitted root does, so admission's pass
		// leaves it where it stands.
		if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := record.NewStore().PutSlot(ctx, tx, record.Slot{Issue: "LEGION-1", Index: 0, AdmittedAt: time.Now()}); err != nil {
				return err
			}
			return openTreeTx(ctx, tx, "LEGION", "LEGION-1")
		}); err != nil {
			t.Fatalf("give LEGION-1 its slot and open its tree: %v", err)
		}
		done := intake.DispatchIssue{Key: "LEGION-1", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed", Status: "done", Title: "Root", Rank: "A",
			HandedOver: true, DaemonActor: daemonWrote}
		if _, err := intake.ApplyFact(ctx, pool, "dispatch", "done-event", done, w.handlers...); err != nil {
			t.Fatalf("apply the done event: %v", err)
		}
		got := recordOf(t, pool, record.NewStore(), "LEGION-1")
		if !daemonWrote {
			if record.InWorkflow(got) {
				t.Fatalf("after a person's done, LEGION-1 = phase %s status %s, want it out of the workflow", got.Phase, got.Status)
			}
			continue
		}
		if !record.InWorkflow(got) || got.Status != "in_progress" || got.DispatchStatus != "done" || got.LastDispatchSeq != 2 {
			t.Fatalf("after the close's own done event, LEGION-1 = phase %s status %s, Dispatch %s at %d; want it in the workflow at in_progress with done observed at 2",
				got.Phase, got.Status, got.DispatchStatus, got.LastDispatchSeq)
		}
		if result, err := intake.ApplyFact(ctx, pool, "api", "close", intake.CloseRoot{Issue: "LEGION-1", Reason: "moot"}, w.handlers...); err != nil || result.Refusal != nil {
			t.Fatalf("the close = %+v, %v; want it taken", result.Refusal, err)
		}
		if got := recordOf(t, pool, record.NewStore(), "LEGION-1"); record.InWorkflow(got) {
			t.Fatalf("after the close's fact, LEGION-1 = phase %s status %s, want it out of the workflow", got.Phase, got.Status)
		}
	}
}
