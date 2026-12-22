package record

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestAFaultIsRecordedOncePerDedupe(t *testing.T) {
	testFaultDuplicates(t, false)
}

func TestAFaultIsRecordedOncePerNoticeRow(t *testing.T) {
	testFaultDuplicates(t, true)
}

func testFaultDuplicates(t *testing.T, byNotice bool) {
	t.Helper()
	st, records := migratedStore(t), NewStore()
	at := time.Unix(600, 0).UTC()
	fault := OperatorFault{Kind: "workspace-no-reader", Issue: "LEGION-208", Dedupe: "workspace:one", OpenedAt: at,
		Evidence: ControllerNotice{Kind: WorkspaceNoReaderNotice, Reason: "No reader for pod A.", Ref: "read:42"}}
	inTx(t, st, func(tx pgx.Tx) {
		ctx := context.Background()
		if byNotice {
			notice, err := NewOutboxRow(fault.Issue, ControllerNotice{Kind: WorkspaceKeptNotice, Reason: "No reader for pod A."}, at)
			must(t, err)
			id, err := records.EnqueueID(ctx, tx, notice)
			must(t, err)
			fault.NoticeRow = &id
		}
		if newFault, err := records.RecordOperatorFault(ctx, tx, fault, true); err != nil || !newFault {
			t.Fatalf("record first fault: new=%v err=%v", newFault, err)
		}
		duplicate := fault
		duplicate.Evidence.Reason = "Do not replace the initial evidence."
		if byNotice {
			duplicate.Dedupe = "workspace:another-episode-key"
		}
		if newFault, err := records.RecordOperatorFault(ctx, tx, duplicate, true); err != nil || newFault {
			t.Fatalf("record duplicate: new=%v err=%v", newFault, err)
		}
		got, err := records.OperatorFaults(ctx, tx, "LEGION", 100)
		must(t, err)
		if len(got) != 1 || got[0].Evidence.Reason != "No reader for pod A." || got[0].Evidence.Ref != "read:42" || got[0].Dedupe != fault.Dedupe {
			t.Fatalf("read faults: %+v", got)
		}
		var posts int
		must(t, tx.QueryRow(ctx, `select count(*) from outbox where kind = $1`, OutboxKindDispatchMessage).Scan(&posts))
		if posts != 1 {
			t.Fatalf("queued %d issue messages, want exactly one", posts)
		}
	})
}

func TestAnIssueFaultPostsItsReasonOnTheIssueOnce(t *testing.T) {
	testFaultPost(t, "LEGION-208", true)
}

func TestAProjectFaultPostsNothing(t *testing.T) {
	testFaultPost(t, "LEGION", false)
}

func testFaultPost(t *testing.T, key string, issue bool) {
	t.Helper()
	st, records := migratedStore(t), NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		ctx := context.Background()
		fault := OperatorFault{Kind: "worker-stalled", Issue: key, Dedupe: "one", OpenedAt: time.Unix(600, 0).UTC(),
			Evidence: ControllerNotice{Kind: "worker-stalled", Reason: "The worker is still stopped."}}
		for range 2 {
			_, err := records.RecordOperatorFault(ctx, tx, fault, true)
			must(t, err)
		}
		var posts int
		must(t, tx.QueryRow(ctx, `select count(*) from outbox where kind = $1`, OutboxKindDispatchMessage).Scan(&posts))
		if !issue {
			if posts != 0 {
				t.Fatalf("the project fault queued %d issue messages", posts)
			}
			return
		}
		var target, body string
		must(t, tx.QueryRow(ctx, `select issue, payload->>'body' from outbox where kind = $1`, OutboxKindDispatchMessage).Scan(&target, &body))
		if posts != 1 || target != key || body != "The worker is still stopped." {
			t.Fatalf("queued %d issue messages, first to %s with %q", posts, target, body)
		}
	})
}

func TestGiveUpsOfOneMinuteJoinOneFault(t *testing.T) {
	st, records := migratedStore(t), NewStore()
	at := time.Unix(600, 0).UTC()
	longError := strings.Repeat("é", 220)
	inTx(t, st, func(tx pgx.Tx) {
		ctx := context.Background()
		for i := range 101 {
			must(t, records.CountIntakeGiveUpFault(ctx, tx, "LEGION", NoticeGiveUp{
				ID: int64(i + 1), Consumer: "dispatch", Subject: fmt.Sprint(i), LastError: longError,
			}, at.Add(30*time.Second)))
		}
		must(t, records.CountIntakeGiveUpFault(ctx, tx, "LEGION", NoticeGiveUp{ID: 102, Consumer: "dispatch", Subject: "next minute"}, at.Add(time.Minute)))
		got, err := records.OperatorFaults(ctx, tx, "LEGION", 100)
		must(t, err)
		if len(got) != 2 || got[0].Evidence.Count != 1 || got[1].Evidence.Count != 101 || len(got[1].Evidence.GiveUps) != 100 || got[1].Evidence.GiveUps[99].ID != 100 {
			t.Fatalf("intake fault counts: %+v", got)
		}
		if lastError := got[1].Evidence.GiveUps[0].LastError; lastError != strings.Repeat("é", 199)+"…" {
			t.Fatalf("fault did not retain a bounded prefix of the terminal error: %q", lastError)
		}
	})
}

func TestAGiveUpWithNoControllerIsAFault(t *testing.T) {
	testGiveUpOperatorFault(t, false)
}

func TestAGiveUpWithAControllerAlsoRecordsAFault(t *testing.T) {
	testGiveUpOperatorFault(t, true)
}

func testGiveUpOperatorFault(t *testing.T, registered bool) {
	t.Helper()
	st, records := migratedStore(t), NewStore()
	if registered {
		registerIntakeController(t, st, "LEGION")
	}
	ctx := context.Background()
	at := time.Unix(600, 0).UTC()
	message := failingMessage("LEGION", 41)
	inTx(t, st, func(tx pgx.Tx) {
		failure, err := records.NoteFailure(ctx, tx, message, 21, "the handler failed", at)
		must(t, err)
		given, gaveUp, err := records.GiveUpIntakeMessage(ctx, tx, "LEGION", failure.ID, GiveUpBound, "the handler failed", at)
		must(t, err)
		if !gaveUp || (given.NoticeID != 0) != registered {
			t.Fatalf("controller registered=%t: give-up = %+v, fresh = %t", registered, given, gaveUp)
		}
		got, err := records.OperatorFaults(ctx, tx, "LEGION", 100)
		must(t, err)
		if len(got) != 1 || got[0].Kind != "intake-gave-up" || got[0].Issue != "LEGION" || got[0].Evidence.Count != 1 ||
			len(got[0].Evidence.GiveUps) != 1 || got[0].Evidence.GiveUps[0].ID != failure.ID {
			t.Fatalf("give-up %d did not open its project fault: %+v", failure.ID, got)
		}
		giveUp := got[0].Evidence.GiveUps[0]
		if giveUp.StreamSeq != 41 || giveUp.LastError != "the handler failed" {
			t.Fatalf("give-up %d lost the stream sequence or terminal error: %+v", giveUp.ID, giveUp)
		}
	})
}
