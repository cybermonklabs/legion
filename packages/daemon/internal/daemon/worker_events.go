package daemon

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (w *workflowRuntime) queueWorkerEvent(ctx context.Context, tx pgx.Tx, event supervise.WorkerEvent) error {
	at := time.Now().UTC()
	payload := record.WorkerEvent{Project: w.dispatchProject, Run: w.stateRun, At: at, Events: []record.WorkerEventItem{{
		Kind: event.Kind, Issue: event.Issue, Role: event.Role, Session: event.Session,
		Model: event.Model, Release: event.Release, Image: event.Image, Start: event.Start,
		Resumes: event.Resumes, Reason: event.Reason, Outcome: event.Outcome, Pod: event.Pod,
	}}}
	row, err := record.NewOutboxRow(w.dispatchProject, payload, at)
	if err != nil {
		return err
	}
	return w.records.Enqueue(ctx, tx, row)
}

func (w *workflowRuntime) enqueueWorkerEvent(ctx context.Context, event supervise.WorkerEvent) error {
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		return w.queueWorkerEvent(ctx, tx, event)
	})
}
