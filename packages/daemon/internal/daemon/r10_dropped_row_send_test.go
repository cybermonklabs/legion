package daemon

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// ControlsR10 (INFRA-4730 round 10 tester): ruling 5a4e965f, "After a drop, a dropped row sends
// nothing ... Right before each send, the row checks under the fact lock that it still holds its
// lease and still owns its count." The controller's backlog on LEGION-843 is queued as an outbox
// row of its own (an id, unlike the unqueued row of
// TestAnEarlierCallsRowInFlightWritesNothingOverTheControllersLaterCall), and a later call drops
// it (record.Store.DropStatusWrites deletes it) while its run goes on from memory. The run must
// send nothing to Dispatch.
func TestR10AQueuedCallRowDroppedBeforeItsSendSendsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const key = "LEGION-843"
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger())
	admission := admit.New(records, engine, 1, "LEGION", quietLogger())
	putOutboxIssue(t, pool, records, record.Issue{
		Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: key, Title: key, Phase: phase.Implementing, Generation: 1,
		Status: "icebox", DispatchStatus: "in_progress",
		LastDispatchSeq: 5, SeenSeq: 5, HandedOver: true,
	})
	payload := record.OrdinaryStatusWrite("backlog", "in_progress", "")
	payload.Controller, payload.ObservedSeq, payload.Call, payload.Caller = true, 5, "set_status", "controller session ses_c1"
	var row record.OutboxRow
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if row, err = record.NewFencedRow(ctx, tx, records, key, payload, time.Now()); err != nil {
			return err
		}
		row.ID, err = records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		t.Fatalf("queue the controller's row: %v", err)
	}
	if row.ID == 0 {
		t.Fatalf("premise: the controller's row was queued without an id")
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		leased, claimed, err := records.ClaimRow(ctx, tx, row.ID, time.Now(), time.Minute)
		if err == nil && !claimed {
			return fmt.Errorf("the queued row %d could not be claimed", row.ID)
		}
		row = leased
		return err
	}); err != nil {
		t.Fatal(err)
	}
	client := &fencedDispatch{outboxDispatch: outboxDispatch{issue: dispatch.Issue{
		Key: key, Project: "LEGION", Status: "in_progress", Title: key, ResolvedRepo: "acme/widgets", LastSeq: 5, HandedOver: true,
	}}}
	var logs bytes.Buffer
	runner := &outbox{pool: pool, records: records, dispatch: client, handlers: []intake.Handler{engine, admission},
		log: slog.New(slog.NewJSONHandler(&logs, nil))}
	if allowed, err := runner.statusSendAllowed(ctx, row, payload, client.issue, nil); err != nil || !allowed {
		t.Fatalf("the claimed row must pass the send guard before the drop: allowed=%t, err=%v", allowed, err)
	}
	if _, err := pool.Exec(ctx, `delete from outbox where id = $1`, row.ID); err != nil {
		t.Fatalf("drop row %d: %v", row.ID, err)
	}
	// The durable attempt write also checks the token. Judge the lease check
	// alone first so that the second check cannot hide a missed lease guard.
	if allowed, err := runner.statusSendAllowed(ctx, row, payload, client.issue, nil); err != nil || allowed {
		t.Errorf("the dropped row %d passed its lease check (allowed=%t, err=%v): a dropped row sends nothing", row.ID, allowed, err)
	}
	execErr := runner.execute(ctx, row)
	t.Logf("the dropped row %d's run (err %v): Dispatch was sent %v at %v and shows %s at %d", row.ID, execErr, client.statuses, client.at,
		client.issue.Status, client.issue.LastSeq)
	if len(client.statuses) != 0 {
		t.Errorf("the dropped row %d sent %v at %v: a dropped row sends nothing (ruling 5a4e965f)", row.ID, client.statuses, client.at)
	}
}

func TestR10ATrackedPhaseRowSendsOnlyWhileItOwnsTheCount(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, status string
		wantSends    int
	}{{"owned", "testing", 1}, {"unowned", "in_progress", 0}, {"no record", "", 0}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const key = "LEGION-843"
			pool := isolatedOutboxPool(t)
			if tc.status != "" {
				seedRecord(t, pool, record.Issue{Key: key, Status: tc.status, DispatchStatus: "in_progress", SeenSeq: 10})
			}
			write := record.OrdinaryStatusWrite("testing", "in_progress", "")
			write.TracksCount = true
			row := queueStatusRow(t, pool, key, write, nil)
			if tc.wantSends != 0 {
				if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
					return record.NewStore().SetStatusOwner(ctx, tx, key, row.id, false)
				}); err != nil {
					t.Fatal(err)
				}
			}
			row.run()
			if len(row.client.statuses) != tc.wantSends {
				t.Errorf("a tracked phase row sent %v (want %d sends): it needs to own its count", row.client.statuses, tc.wantSends)
			}
		})
	}
}
