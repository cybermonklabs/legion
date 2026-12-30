package admit

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestAPersonsHandoverSeenBeforeTheDaemonsOwnTodoWriteIsNotQueuedAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	var logged bytes.Buffer
	admission := newAdmission(t, 1, slog.New(slog.NewJSONHandler(&logged, nil)))
	const key = "LEGION-320"
	listed := intake.ListedIssue(dispatch.IssueSummary{Key: key, ResolvedRepo: "acme/widgets", Title: "labelled by a person", Status: "triage", Rank: "A", HandedOver: true, LastSeq: 2})
	listed.LabelSetter = "user"
	list := func() {
		t.Helper()
		if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
			if err := testpg.TakeExclusive(ctx, tx); err != nil {
				return err
			}
			ctx, settle := intake.OpenSettlers(ctx, admission)
			if _, err := admission.Reconcile(ctx, tx, []intake.DispatchIssue{listed}, 2, intake.DispatchConsumerPosition{AckFloorStream: 2, Idle: true}); err != nil {
				return err
			}
			return settle(ctx, tx)
		}); err != nil {
			t.Fatalf("Reconcile: %v", err)
		}
		drainRank(t, pool, admission)
	}
	asker := record.OwnWriteAsker{Issue: key, ReadingSeq: 2, Status: "todo", Operation: string(record.OutboxKindDispatchStatus)}
	inTx := func(what string, run func(ctx context.Context, tx pgx.Tx) error) {
		t.Helper()
		if err := store.Transact(context.Background(), testpg.ForProject(pool), run); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	queued := []effect{{kind: record.OutboxKindDispatchStatus, issue: key, payload: record.PersonHandoverStatusWrite("todo", "triage")}}

	list()
	assertEffects(t, pool, queued)
	// The outbox sends the row: the daemon's own write of todo is recorded at the reading 2 before the
	// send, and the row leaves the outbox. The todo's event, which records the issue, has not applied.
	inTx("send the handover row", func(ctx context.Context, tx pgx.Tx) error {
		if _, _, err := record.NewStore().RecordOwnWriteAsker(ctx, tx, asker); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `delete from outbox where kind = $1 and issue = $2`, string(record.OutboxKindDispatchStatus), key)
		return err
	})

	list()
	labelled := intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "triage", Title: "labelled by a person", Rank: "A", HandedOver: true, LabelSetter: "user"}
	apply(t, pool, admission, "the-label-redelivered", labelled, engineStub{})
	assertEffects(t, pool, nil)
	if lines := personHandoverLines(t, &logged, key, "listing"); lines != 1 {
		t.Fatalf("queued-a-person's-handover lines from the listing = %d, want the first one alone; admission logged:\n%s", lines, logged.String())
	}
	if lines := personHandoverLines(t, &logged, key, "event"); lines != 0 {
		t.Fatalf("queued-a-person's-handover lines from the event = %d, want none; admission logged:\n%s", lines, logged.String())
	}
	if lines := ownWriteHeldHandoverLines(t, &logged, key); lines != 2 {
		t.Fatalf("lines saying the own write at 2 decides %s = %d, want one from the listing and one from the event; admission logged:\n%s", key, lines, logged.String())
	}

	// Without the own write's row, the same listing queues the handover again: the row alone held it.
	inTx("drop the own write", func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().DropOwnWriteAsker(ctx, tx, asker)
	})
	list()
	assertEffects(t, pool, queued)
	if lines := personHandoverLines(t, &logged, key, "listing"); lines != 2 {
		t.Fatalf("queued-a-person's-handover lines from the listing after the own write's row went = %d, want two; admission logged:\n%s", lines, logged.String())
	}
}

func ownWriteHeldHandoverLines(t *testing.T, logged *bytes.Buffer, issue string) int {
	t.Helper()
	lines := 0
	for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) == nil &&
			entry["msg"] == "admission: a person's handover seen no later than the daemon's own status write of the issue is not queued; that write's event decides it" &&
			entry["issue"] == issue && entry["write_reading"] == float64(2) {
			lines++
		}
	}
	return lines
}
