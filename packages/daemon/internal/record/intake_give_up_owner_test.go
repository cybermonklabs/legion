package record

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func seedGiveUpIssue(t *testing.T, st *store.Store, project, key string) {
	t.Helper()
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key, Project: project,
			Title: "an issue whose event is given up", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
	})
}

type queuedRow struct {
	id                       int64
	kind, issue, of, forRole string
}

func queuedRows(t *testing.T, st *store.Store) []queuedRow {
	t.Helper()
	var queued []queuedRow
	inTx(t, st, func(tx pgx.Tx) {
		rows, err := tx.Query(context.Background(), `select id, kind, issue, coalesce(payload->>'kind', ''), coalesce(payload->>'role', '')
			from outbox order by id`)
		must(t, err)
		defer rows.Close()
		for rows.Next() {
			var row queuedRow
			must(t, rows.Scan(&row.id, &row.kind, &row.issue, &row.of, &row.forRole))
			queued = append(queued, row)
		}
		must(t, rows.Err())
	})
	return queued
}

func TestAGiveUpOfAnEventNoLegionIssueOwnsQueuesNothingAndKeepsNoRecord(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	ctx := context.Background()
	st := migratedStore(t)
	registerIntakeController(t, st, "LEGION")
	records := NewStore()

	unrecorded := failingMessage("LEGION", 41)
	var given IntakeFailure
	inTx(t, st, func(tx pgx.Tx) {
		failed, err := records.NoteFailure(ctx, tx, unrecorded, 21, "apply the fact: the database refused the write", now)
		must(t, err)
		var gaveUp bool
		given, gaveUp, err = records.GiveUpIntakeMessage(ctx, tx, "LEGION", failed.ID, GiveUpBound, failed.LastError, now)
		if err != nil || !gaveUp {
			t.Fatalf("the give-up of the open failure %d = %t, %v", failed.ID, gaveUp, err)
		}
	})
	if _, kept := failureOf(t, st, given.ID); kept || !given.Dropped || given.NoticeID != 0 {
		t.Errorf("the give-up of an event of LEGION-208, which no one records, kept its record %t, answered dropped %t and notice %d; want no record, dropped and no notice",
			kept, given.Dropped, given.NoticeID)
	}

	github := failingMessage("LEGION", 42)
	github.Consumer, github.Subject, github.EventSource = intakeConsumers("LEGION")[1], "notifications.github.acme.widgets.pull_request", "github"
	kept := giveUpAt(t, st, github, now)
	if kept.GivenUpAt.IsZero() || kept.Dropped || kept.NoticeID != 0 || noticeIDOf(t, st, kept.ID) != 0 {
		t.Errorf("the give-up of %s reads %+v, want a given-up record an operator can replay, with no notice", github.Subject, kept)
	}
	if queued := queuedRows(t, st); len(queued) != 0 {
		t.Fatalf("give-ups of events no Legion issue owns queued %+v, want no outbox row", queued)
	}
}

func TestAGiveUpOfALegionIssuesEventGoesToItsArchitectNotTheController(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	st := migratedStore(t)
	registerIntakeController(t, st, "LEGION")
	seedGiveUpIssue(t, st, "LEGION", "LEGION-208")

	given := giveUpAt(t, st, failingMessage("LEGION", 41), now)
	queued := queuedRows(t, st)
	want := []queuedRow{{id: given.NoticeID, kind: "notice", issue: "LEGION-208", of: "message-refused", forRole: "architect"}}
	if given.NoticeID == 0 || noticeIDOf(t, st, given.ID) != given.NoticeID || !reflect.DeepEqual(queued, want) {
		t.Fatalf("the give-up of an event of LEGION-208 keeps notice %d (answered %d) and queued %+v, want %+v",
			noticeIDOf(t, st, given.ID), given.NoticeID, queued, want)
	}
}

// A child parked in backlog has left the workflow but stays in its recorded tree, so a give-up of its
// event is owned: it keeps its record for a replay and is told to an architect.
func TestAGiveUpOfAParkedChildsEventKeepsItsRecord(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	st := migratedStore(t)
	registerIntakeController(t, st, "LEGION")
	seedGiveUpIssue(t, st, "LEGION", "LEGION-208")
	parent := "LEGION-208"
	var child Issue
	inTx(t, st, func(tx pgx.Tx) {
		child = seedAt(t, tx, Issue{Key: "LEGION-209", Parent: &parent, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Tree: parent, Project: "LEGION", Title: "a child parked in backlog", Phase: phase.Done, Generation: 1, Status: "backlog", Rank: "V"}, phase.Done)
	})
	if TreeMember(child) {
		t.Fatalf("UNKNOWN: the seeded child %+v is in the workflow, so this case tests nothing", child)
	}
	message := failingMessage("LEGION", 44)
	message.Subject = "notifications.dispatch.issue.LEGION-209.issue.updated"
	given := giveUpAt(t, st, message, now)
	if given.Dropped || given.NoticeID == 0 {
		t.Fatalf("the give-up of the parked child's event = %+v, want its record kept and told in a notice", given)
	}
}
