package record

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestAFailedOwnedEventGoesToItsArchitectAndAnAbandonedUnownedOneLeavesNoRetryRecordOrNotice(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	ctx := context.Background()
	st := migratedStore(t)
	registerIntakeController(t, st, "LEGION")
	seedGiveUpIssue(t, st, "LEGION", "LEGION-208")
	records := NewStore()
	consumer := intakeConsumers("LEGION")[0]

	owned := failingMessage("LEGION", 41)
	unowned := failingMessage("LEGION", 42)
	unowned.Subject = "notifications.dispatch.issue.LEGION-999.issue.updated"
	given := map[string]IntakeFailure{}
	inTx(t, st, func(tx pgx.Tx) {
		for name, message := range map[string]IntakeMessage{"owned": owned, "unowned": unowned} {
			failed, err := records.NoteFailure(ctx, tx, message, 21, "apply the fact: the database refused the write", now)
			must(t, err)
			failure, gaveUp, err := records.GiveUpIntakeMessage(ctx, tx, "LEGION", failed.ID, GiveUpBound, failed.LastError, now)
			if err != nil || !gaveUp {
				t.Fatalf("the give-up of the %s event's open failure %d = %t, %v, want it given up", name, failed.ID, gaveUp, err)
			}
			given[name] = failure
		}
	})

	t.Run("the failed owned event goes to its architect alone", func(t *testing.T) {
		notice := noticeIDOf(t, st, given["owned"].ID)
		want := []queuedRow{{id: notice, kind: "notice", issue: "LEGION-208", of: "message-refused", forRole: "architect"}}
		if queued := queuedRows(t, st); notice == 0 || !reflect.DeepEqual(queued, want) {
			t.Errorf("the give-up of LEGION-208's event names notice %d and the outbox holds %+v, want only %+v: one notice to the issue's architect and none to the controller",
				notice, queued, want)
		}
	})

	t.Run("the abandoned unowned event is neither retried nor recorded nor told", func(t *testing.T) {
		var kept []string
		inTx(t, st, func(tx pgx.Tx) {
			all, err := records.IntakeRecords(ctx, tx)
			must(t, err)
			for _, failure := range all {
				if failure.Subject == unowned.Subject {
					kept = append(kept, failure.Subject)
				}
			}
		})
		if len(kept) != 0 {
			t.Errorf("the intake keeps %d records of the event of LEGION-999, which no Legion issue owns, want none", len(kept))
		}
		var replayed []string
		inTx(t, st, func(tx pgx.Tx) {
			claimed, err := records.ClaimIntakeReplay(ctx, tx, "LEGION", IntakeSelector{Consumer: consumer, ThroughSeq: 99}, 10, time.Minute, now.Add(time.Hour))
			must(t, err)
			for _, failure := range claimed.Records {
				replayed = append(replayed, failure.Subject)
			}
			byID, err := records.ClaimIntakeReplay(ctx, tx, "LEGION", IntakeSelector{ID: given["unowned"].ID}, 10, time.Minute, now.Add(time.Hour))
			if err == nil {
				for _, failure := range byID.Records {
					replayed = append(replayed, failure.Subject)
				}
			}
		})
		if want := []string{owned.Subject}; !reflect.DeepEqual(replayed, want) {
			t.Errorf("the replays of %s through sequence 99 and of give-up %d take %q, want only %q: the event of LEGION-999 is not tried again",
				consumer, given["unowned"].ID, replayed, want)
		}
		for _, row := range queuedRows(t, st) {
			if row.issue == "LEGION-999" || row.kind == "controller_notice" {
				t.Errorf("the outbox holds %+v, want no notice of the event of LEGION-999 to anyone", row)
			}
		}
	})
}
