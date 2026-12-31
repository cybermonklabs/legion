package record

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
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

func TestAGiveUpOfAnEventNoLegionIssueOwnsQueuesNothing(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	st := migratedStore(t)
	registerIntakeController(t, st, "LEGION")

	unrecorded := failingMessage("LEGION", 41)
	github := failingMessage("LEGION", 42)
	github.Consumer, github.Subject, github.EventSource = intakeConsumers("LEGION")[1], "notifications.github.acme.widgets.pull_request", "github"
	for _, message := range []IntakeMessage{unrecorded, github} {
		given := giveUpAt(t, st, message, now)
		if given.GivenUpAt.IsZero() {
			t.Errorf("the give-up of %s left no given-up record", message.Subject)
		}
		if given.NoticeID != 0 || noticeIDOf(t, st, given.ID) != 0 {
			t.Errorf("the give-up of %s keeps notice %d (answered %d), want none: no Legion issue owns the event",
				message.Subject, noticeIDOf(t, st, given.ID), given.NoticeID)
		}
	}
	if queued := queuedRows(t, st); len(queued) != 0 {
		t.Fatalf("give-ups of events no Legion issue owns queued %+v, want no outbox row: their records and the give-up log line keep them", queued)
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
	for _, row := range queued {
		if row.kind == "controller_notice" {
			t.Errorf("the give-up queued the controller notice %+v, want none: the issue's architect is told", row)
		}
	}
	want := []queuedRow{{id: given.NoticeID, kind: "notice", issue: "LEGION-208", of: "event-given-up", forRole: "architect"}}
	if given.NoticeID == 0 || noticeIDOf(t, st, given.ID) != given.NoticeID || len(queued) != 1 || queued[0] != want[0] {
		t.Fatalf("the give-up of an event of LEGION-208 keeps notice %d (answered %d) and queued %+v, want %+v",
			noticeIDOf(t, st, given.ID), given.NoticeID, queued, want)
	}
}
