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

func TestANewFaultIsQueuedOnceForTheOperatorRole(t *testing.T) {
	st, records := migratedStore(t), NewStore()
	ctx := context.Background()
	at := time.Unix(600, 0).UTC()
	fault := OperatorFault{Kind: "workspace-no-reader", Issue: "LEGION-208", Dedupe: "workspace:one", OpenedAt: at,
		Evidence: ControllerNotice{Kind: WorkspaceNoReaderNotice, Reason: "No reader for pod A."}}
	inTx(t, st, func(tx pgx.Tx) {
		for i := range 2 {
			inserted, err := records.RecordOperatorFault(ctx, tx, fault, false)
			must(t, err)
			if inserted != (i == 0) {
				t.Fatalf("record attempt %d: inserted=%t", i, inserted)
			}
		}
		var copies int
		must(t, tx.QueryRow(ctx, `select count(*) from outbox where kind = 'operator_notice'`).Scan(&copies))
		if copies != 1 {
			t.Fatalf("queued %d operator notices, want one", copies)
		}
		var issue string
		var id int64
		var due time.Time
		must(t, tx.QueryRow(ctx, `select issue, (payload->>'faultId')::bigint, next_at from outbox where kind = 'operator_notice'`).Scan(&issue, &id, &due))
		var faultID int64
		must(t, tx.QueryRow(ctx, `select id from operator_faults where dedupe = 'workspace:one'`).Scan(&faultID))
		if issue != fault.Issue || id != faultID || !due.Equal(at) {
			t.Fatalf("operator row = %s, fault %d, due %s; want %s, fault %d, due %s", issue, id, due, fault.Issue, faultID, at)
		}
	})
}

func TestIntakeOperatorNoticeWaitsForTheWholeMinute(t *testing.T) {
	st, records := migratedStore(t), NewStore()
	ctx := context.Background()
	at := time.Unix(600, 0).UTC()
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.CountIntakeGiveUpFault(ctx, tx, "LEGION", NoticeGiveUp{ID: 1}, at.Add(time.Second)))
		must(t, records.CountIntakeGiveUpFault(ctx, tx, "LEGION", NoticeGiveUp{ID: 2}, at.Add(37*time.Second)))
		var copies int
		must(t, tx.QueryRow(ctx, `select count(*) from outbox where kind = 'operator_notice'`).Scan(&copies))
		if copies != 1 {
			t.Fatalf("queued %d operator notices for one intake window, want one", copies)
		}
		var count int
		var due time.Time
		must(t, tx.QueryRow(ctx, `select (f.evidence->>'count')::integer, o.next_at
			from outbox o join operator_faults f on f.id = (o.payload->>'faultId')::bigint
			where o.kind = 'operator_notice'`).Scan(&count, &due))
		if count != 2 || !due.Equal(at.Add(time.Minute)) {
			t.Fatalf("operator row = %d give-ups, due %s; want two, due at %s", count, due, at.Add(time.Minute))
		}
	})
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

func TestALegacyIntakeBatchNeedsEvidenceForEveryFailure(t *testing.T) {
	st, records := migratedStore(t), NewStore()
	at := time.Unix(600, 0).UTC()
	ctx := t.Context()
	inTx(t, st, func(tx pgx.Tx) {
		const batch, total = 71, 101
		for id := 1; id <= total; id++ {
			_, err := tx.Exec(ctx, `insert into intake_failures
				(id, project, consumer, subject, stream_seq, stored_at, payload, first_failed_at, updated_at,
				 deliveries, given_up_at, give_up_reason, notice_id)
				values ($1, 'LEGION', 'dispatch', 'issue.LEGION-1'::bytea, $1, $2, ''::bytea,
					$2, $2, 1, $2, 'undecodable', $3)`, id, at, batch)
			must(t, err)
			must(t, records.CountIntakeGiveUpFault(ctx, tx, "LEGION", NoticeGiveUp{
				ID: int64(id), Consumer: "dispatch", Subject: "issue.LEGION-1",
			}, at))
		}
		// A count does not identify the members past the cap. A reopened give-up
		// may have moved to another minute since the old controller batch counted it.
		covered, err := IntakeGiveUpNoticeAlreadyCounted(ctx, tx, "LEGION", batch, total)
		must(t, err)
		if covered {
			t.Fatal("the minute fault does not identify the 101st give-up of the legacy batch")
		}
		_, err = tx.Exec(ctx, `update intake_failures set notice_id = null where id = $1`, total)
		must(t, err)
		covered, err = IntakeGiveUpNoticeAlreadyCounted(ctx, tx, "LEGION", batch, total-1)
		must(t, err)
		if !covered {
			t.Fatal("the minute fault identifies all 100 give-ups of the legacy batch")
		}
	})
}

func TestALegacyIntakeBatchKeepsTheEarlierGiveUpOfAReopenedReview(t *testing.T) {
	st, records := migratedStore(t), NewStore()
	at := time.Unix(600, 0).UTC()
	ctx := t.Context()
	inTx(t, st, func(tx pgx.Tx) {
		const batch = 72
		msg := IntakeMessage{Project: "LEGION", Consumer: "dispatch", Subject: "issue.LEGION-1",
			StreamSeq: 1, StoredAt: at, StreamCreated: at}
		var originalID int64
		must(t, tx.QueryRow(ctx, `insert into intake_failures
			(project, consumer, subject, stream_seq, stored_at, payload, first_failed_at, updated_at,
			 deliveries, given_up_at, give_up_reason, notice_id, closed_at, closed_how, closed_by)
			values ($1, $2, $3, $4, $5, ''::bytea, $5, $5, 1, $5, 'bound', $6, $5, 'applied', 'operator')
			returning id`, msg.Project, msg.Consumer, []byte(msg.Subject), msg.StreamSeq, at, batch).Scan(&originalID))
		must(t, KeepPullRequestFact(ctx, tx, KeptPullRequestFact{
			Project: msg.Project, Repo: "acme/example", Number: 1, Kind: "review", Source: "dispatch",
			EventID: "review-1", Fact: []byte("{}"), KeptAt: at, StreamCreated: at, StreamSeq: msg.StreamSeq,
		}, msg))
		var keptID int64
		must(t, tx.QueryRow(ctx, `select id from kept_pull_request_facts where project = $1`, msg.Project).Scan(&keptID))
		reopened, ok, err := records.GiveUpGoneKeptReview(ctx, tx, keptID, "the review no longer exists", at.Add(time.Minute))
		must(t, err)
		if !ok || reopened.ID != originalID || reopened.GiveUpReason != GiveUpGone || !reopened.GivenUpAt.Equal(at.Add(time.Minute)) {
			t.Fatalf("the review did not reopen the original record: %+v", reopened)
		}
		covered, err := IntakeGiveUpNoticeAlreadyCounted(ctx, tx, msg.Project, batch, 1)
		must(t, err)
		if covered {
			t.Fatal("the later fault counts the reopened review, not the original give-up in the old controller batch")
		}
	})
}

func TestAGiveUpWithNoControllerIsAFault(t *testing.T) {
	testGiveUpOperatorFault(t, false)
}

func TestAGiveUpWithAControllerRecordsOnlyTheFault(t *testing.T) {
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
		if !gaveUp || given.NoticeID != 0 {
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
