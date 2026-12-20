package daemon

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

// queueWorkerEvent queues event on the daemon project's worker lane, whose rows publish in their
// order (record's outboxInOrder). The message names the project of the event's issue: the
// daemon's own, or, for a claim the daemon runs of another project's issue (an operator's spawn),
// that issue's project, so a reader that keys on the message's project (the event store's
// public view among them) counts the work under the issue's project, never the daemon's.
func (w *workflowRuntime) queueWorkerEvent(ctx context.Context, tx pgx.Tx, event workerevent.Event) error {
	at := time.Now().UTC()
	project := w.dispatchProject
	if !claim.KeyOfProject(project, event.Issue) {
		project = claim.ProjectOfKey(event.Issue)
	}
	payload := record.WorkerEvent{Project: project, Run: w.stateRun, At: at, Events: []workerevent.Event{event}}
	row, err := record.NewOutboxRow(w.dispatchProject, payload, at)
	if err != nil {
		return err
	}
	return w.records.Enqueue(ctx, tx, row)
}

func (w *workflowRuntime) enqueueWorkerEvent(ctx context.Context, event workerevent.Event) error {
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		return w.queueWorkerEvent(ctx, tx, event)
	})
}
