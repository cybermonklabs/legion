package daemon

import (
	"context"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/logtest"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const slotTakenLine = "admission: slot taken"

func heldRuntimeTick(t *testing.T, w *workflowRuntime, eventID string) {
	t.Helper()
	if _, err := intake.ApplyFact(context.Background(), w.pool, "controller", eventID, intake.ControllerTick{}, w.handlers...); err != nil {
		t.Fatalf("apply the tick %s: %v", eventID, err)
	}
}

func waitingLine(t *testing.T, pool *store.Pool) []string {
	t.Helper()
	var line []string
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		state, err := projection.Project(context.Background(), projection.Inputs{
			Tx: tx, Store: record.NewStore(), Project: "CAPTURE", Now: catchUpClock(),
		})
		if err != nil {
			return err
		}
		line = state.Admission.Waiting
		return nil
	}); err != nil {
		t.Fatalf("read the waiting line: %v", err)
	}
	return line
}

func TestTheBootCatchUpHoldKeepsItsRootsPlaceOnTheRuntime(t *testing.T) {
	t.Parallel()
	answered := catchUpClock().Add(-time.Hour)
	client := &awaitingDispatch{}
	var logs logtest.Buffer
	pool, w := catchUpRigLogging(t, client, 1, slog.New(slog.NewJSONHandler(&logs, nil)))
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		held := record.Issue{Key: "CAPTURE-1", Tree: "CAPTURE-1", Project: "CAPTURE", Title: "answered root", Phase: phase.AwaitingPerson,
			Generation: 1, Status: "in_progress", Rank: "A", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			LastDispatchSeq: catchUpHandout,
			Awaiting:        &record.Awaiting{Ask: "ask-CAPTURE-1", AnsweredAt: &answered, AnsweredBy: record.AnsweredByAsk}}
		if _, err := seedIssueAt(ctx, tx, records, held, phase.AwaitingPerson); err != nil {
			return err
		}
		return recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: "CAPTURE-2", Tree: "CAPTURE-2", Project: "CAPTURE", Title: "root that never ran",
			Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "B", HandedOver: true,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})

	})
	seedFixtureRank(t, pool, "CAPTURE", []string{"CAPTURE-1"}, []string{"CAPTURE-2"}, []string{"CAPTURE-1", "CAPTURE-2"})
	if want := []string{"CAPTURE-1", "CAPTURE-2"}; !reflect.DeepEqual(waitingLine(t, pool), want) {
		t.Fatalf("the line before the boot = %v, want %v: the answered root first, the root that never ran behind it",
			waitingLine(t, pool), want)
	}

	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return w.holdForCatchUp(context.Background(), tx)
	}); err != nil {
		t.Fatalf("hold the roots to catch up: %v", err)
	}
	heldRuntimeTick(t, w, "tick-held")
	if lines := loggedLines(t, logs.String(), slotTakenLine); len(lines) != 0 {
		t.Fatalf("the pass logged %v, want no slot taken: a hold stops it where it stands", lines)
	}
	if holders := slotHolders(t, pool); len(holders) != 0 {
		t.Fatalf("the slots are held by %v, want nobody while the root at the front is held", holders)
	}
	if want := []string{"CAPTURE-1", "CAPTURE-2"}; !reflect.DeepEqual(waitingLine(t, pool), want) {
		t.Fatalf("the line under the hold = %v, want %v: a held root keeps its place", waitingLine(t, pool), want)
	}

	if err := w.catchUpAwaiting(context.Background()); err != nil {
		t.Fatalf("catch up the held root: %v", err)
	}
	lines := loggedLines(t, logs.String(), slotTakenLine)
	if len(lines) != 1 || lines[0]["issue"] != "CAPTURE-1" {
		t.Fatalf("the slots taken after the release = %v, want the held root's one", lines)
	}
	if holders := slotHolders(t, pool); !reflect.DeepEqual(holders, []string{"CAPTURE-1"}) {
		t.Fatalf("the slots are held by %v, want the released root alone: the cap is one", holders)
	}
	if want := []string{"CAPTURE-2"}; !reflect.DeepEqual(waitingLine(t, pool), want) {
		t.Fatalf("the line after the release = %v, want %v: the root behind the held one waits for the next slot",
			waitingLine(t, pool), want)
	}
}
