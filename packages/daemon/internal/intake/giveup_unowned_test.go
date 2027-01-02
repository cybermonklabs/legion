package intake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/subjectforms"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const capturedUpdateSubject = "notifications.dispatch.issue.CAPTURE-3.issue.updated"

// capturedUpdate is what the intake decodes from the captured issue.updated envelope: Dispatch event
// 15 of CAPTURE-3, in `todo` with no `legion` label and no parent.
var capturedUpdate = decodedMessage{Source: "dispatch", EventID: "dispatch-15"}

// No Legion tree records CAPTURE-3, so no Legion issue owns its event: nobody is told of its failure
// and no record is kept of it. However the give-up of the failed event comes, at the bound, at the end
// of the stream's retention or at the delivery after deliveries that did not end, the daemon drops the
// event: it terminates it, keeps no record, queues no notice and logs the dropped warning with the
// give-up's reason. The give-up still has the daemon read CAPTURE-3 from Dispatch, as the give-up of
// each Dispatch issue event does: a lost event can be the one that brings its issue into a Legion tree.
//
// The control arm records CAPTURE-3 and its architect. The same give-ups then keep their record and
// tell the architect.
func TestAFailedEventOfAnIssueNoLegionTreeRecordsIsDroppedAtItsGiveUp(t *testing.T) {
	t.Parallel()
	first := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	failOnce := func(t *testing.T, _ *pgxpool.Pool, run consumerRun, d *fakeDelivery) *fakeDelivery {
		run.failed(t.Context(), d, &d.metadata, capturedUpdate,
			nakOutcome("prepare the issue's repository", "nak the repository preparation", errAlwaysFails))
		return d
	}
	didNotEnd := func(t *testing.T, pool *pgxpool.Pool, run consumerRun, d *fakeDelivery) *fakeDelivery {
		seedFailure(t, pool, run.intakeMessage(d, &d.metadata, capturedUpdate.Source, capturedUpdate.EventID), 1, 21, first)
		again := d.deliveredAgain(22)
		if decided, _ := run.noteRedelivery(t.Context(), again, &again.metadata, capturedUpdate); !decided {
			t.Fatal("UNKNOWN: delivery 22, after deliveries 2 to 21 that did not end, was not decided, so no give-up came")
		}
		return again
	}
	for _, tc := range []struct {
		name        string
		reason      record.IntakeGiveUpReason
		logged      string
		now, stored time.Time
		bound       bool
		end         func(t *testing.T, pool *pgxpool.Pool, run consumerRun, d *fakeDelivery) *fakeDelivery
	}{
		{name: "at the bound", reason: record.GiveUpBound, logged: "reason=bound", now: first, stored: first, bound: true, end: failOnce},
		{name: "at the end of retention", reason: record.GiveUpRetention, logged: "reason=retention", now: first,
			stored: first.Add(-subjectforms.NotificationRetention), end: failOnce},
		{name: "after deliveries that did not end", reason: record.GiveUpDidNotEnd, logged: `reason="did not end"`,
			now: first.Add(2 * time.Hour), stored: first, end: didNotEnd},
	} {
		for _, owned := range []bool{false, true} {
			name := tc.name + ", no owner"
			if owned {
				name = tc.name + ", owned (control)"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				pool := migratedPool(t)
				if owned {
					seedArchitect(t, pool)
				}
				logs := &lockedBuffer{}
				run := productionRun(t, pool, logs, clocktest.New(tc.now))
				if tc.bound {
					run.spec.GiveUpDeliveries, run.spec.GiveUpAfter = 1, 0
				}
				var mu sync.Mutex
				var read []string
				run.spec.DispatchGivenUp = func(issue string) {
					mu.Lock()
					defer mu.Unlock()
					read = append(read, issue)
				}
				queued := outboxRows(t, pool)
				delivery := tc.end(t, pool, run, newDelivery(t, dispatchConsumerName("CAPTURE"), capturedUpdateSubject,
					capturedIssueUpdatedEnvelope(t), 15, tc.stored))
				if acks, terms, naks := delivery.asked(); acks != 0 || terms != 1 || len(naks) != 0 {
					t.Fatalf("the event asked %d acks, %d terms and naks %v, want one term at its give-up:\n%s", acks, terms, naks, logs)
				}
				mu.Lock()
				issues := slices.Clone(read)
				mu.Unlock()
				if !slices.Equal(issues, []string{"CAPTURE-3"}) {
					t.Errorf("the give-up had the daemon read %v from Dispatch, want CAPTURE-3 once", issues)
				}
				if !owned {
					requireNothingKept(t, pool, queued)
					requireLogLine(t, logs, "level=WARN", droppedFailedEventLine, "subject="+capturedUpdateSubject, tc.logged)
					return
				}
				given, found := intakeRecordOf(t, pool, dispatchConsumerName("CAPTURE"), 15)
				if !found || !given.GivenUp() || given.GiveUpReason != tc.reason {
					t.Fatalf("the owned event's record = %+v (found %t), want it kept, given up as %q", given, found, tc.reason)
				}
				var notices int
				if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind = 'notice' and issue = 'CAPTURE-3'
					and payload->>'kind' = 'event-given-up' and payload->>'role' = 'architect'`).Scan(&notices); err != nil {
					t.Fatal(err)
				}
				if rows := outboxRows(t, pool); notices != 1 || rows != queued+1 {
					t.Fatalf("the owned event's give-up queued %d outbox rows, %d of them a give-up notice to CAPTURE-3's architect; want that one notice",
						rows-queued, notices)
				}
			})
		}
	}
}

// A failed event that no Legion issue owns and that cannot bring its issue into a Legion tree needs no
// action, so the daemon drops it at its first failure, with no retry. Here the repository preparation
// of CAPTURE-3's issue.updated fails, after the intake read the event back from Dispatch: CAPTURE-3
// is in `todo` with no `legion` label and no parent, so the event cannot admit it. Two controls keep
// the retry: the same event with the `legion` label, which can admit CAPTURE-3 (the issue that then
// owns it), and the same event once a Legion tree records CAPTURE-3, whose architect owns it.
func TestAFailedEventNoIssueOwnsThatCannotAdmitItsIssueIsDroppedAtOnce(t *testing.T) {
	t.Parallel()
	first := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name                     string
		labelled, owned, dropped bool
	}{
		{name: "no owner, cannot admit its issue", dropped: true},
		{name: "no owner, can admit its issue (control)", labelled: true},
		{name: "owned (control)", owned: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			if tc.owned {
				seedArchitect(t, pool)
			}
			logs := &lockedBuffer{}
			run := productionRun(t, pool, logs, clocktest.New(first))
			if tc.labelled {
				run.spec.ReadDispatchEvent = labelledCapturedEvent
			}
			var prepared []DispatchIssue
			run.spec.PrepareRepository = func(_ context.Context, issue DispatchIssue) (DispatchIssue, error) {
				prepared = append(prepared, issue)
				return issue, errAlwaysFails
			}
			queued := outboxRows(t, pool)
			delivery := newDelivery(t, dispatchConsumerName("CAPTURE"), capturedUpdateSubject, capturedIssueUpdatedEnvelope(t), 15, first)
			consumeDelivery(t.Context(), delivery, run)
			if len(prepared) != 1 || prepared[0].HandedOver != tc.labelled || mayEnterWorkflow(prepared[0]) != tc.labelled {
				t.Fatalf("UNKNOWN: the preparation ran for %+v, want once for CAPTURE-3 read back with the label %t, so the failure under test did not happen:\n%s",
					prepared, tc.labelled, logs)
			}
			acks, terms, naks := delivery.asked()
			if tc.dropped {
				if acks != 0 || terms != 1 || len(naks) != 0 {
					t.Fatalf("the event asked %d acks, %d terms and naks %v, want one term at its first failure:\n%s", acks, terms, naks, logs)
				}
				requireNothingKept(t, pool, queued)
				requireLogLine(t, logs, "level=WARN", droppedFailedEventLine, "subject="+capturedUpdateSubject)
				return
			}
			if acks != 0 || terms != 0 || len(naks) != 1 {
				t.Fatalf("the event asked %d acks, %d terms and naks %v, want one nak and a retry:\n%s", acks, terms, naks, logs)
			}
			if failure, found := intakeRecordOf(t, pool, dispatchConsumerName("CAPTURE"), 15); !found || failure.GivenUp() || failure.Deliveries != 1 {
				t.Fatalf("the event's record = %+v (found %t), want the open failure of its first delivery", failure, found)
			}
			if rows := outboxRows(t, pool); rows != queued {
				t.Fatalf("the failure queued %d outbox rows, want none before a give-up", rows-queued)
			}
		})
	}
}

// labelledCapturedEvent reads the captured Dispatch event back with the `legion` label on its issue.
func labelledCapturedEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	event, found, err := readCapturedEvent(ctx, key, id)
	if err != nil || !found {
		return event, found, err
	}
	decoder := json.NewDecoder(bytes.NewReader(event))
	decoder.UseNumber()
	var fields map[string]any
	if err := decoder.Decode(&fields); err != nil {
		return nil, false, err
	}
	payload, ok := fields["payload"].(map[string]any)
	if !ok {
		return nil, false, errors.New("the captured event has no payload object")
	}
	payload["labels"] = []string{dispatch.LegionLabel}
	event, err = json.Marshal(fields)
	return event, err == nil, err
}
