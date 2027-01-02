//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func RemoveAsTheReleaseBefore(t *testing.T, database *store.Store, artifact model.Artifact) int64 {
	t.Helper()
	var removal int64
	if err := pgx.BeginFunc(context.Background(), database.Pool, func(tx pgx.Tx) (err error) {
		removal, err = deleteAsTheReleaseBefore(context.Background(), tx, artifact)
		return err
	}); err != nil {
		t.Fatalf("remove %s as the release before does: %v", artifact.ID, err)
	}
	return removal
}

func deleteAsTheReleaseBefore(ctx context.Context, tx pgx.Tx, artifact model.Artifact) (int64, error) {
	owners := events.OwnerRows{}
	owners.Add(*artifact.IssueKey, artifact.ID)
	if err := events.LockOwnerRows(ctx, tx, owners); err != nil {
		return 0, err
	}
	if err := DeleteArtifactRows(ctx, tx, artifact); err != nil {
		return 0, err
	}
	return appendIssueEventDirectly(ctx, tx, *artifact.IssueKey, "artifact.removed", artifact)
}

func appendIssueEventDirectly(ctx context.Context, tx pgx.Tx, issue, eventType string, artifact model.Artifact) (int64, error) {
	payload, err := json.Marshal(map[string]any{"artifact": artifact})
	if err != nil {
		return 0, err
	}
	var id int64
	err = tx.QueryRow(ctx, `
		with next as (update issues set last_seq = last_seq + 1 where key = $1 returning last_seq)
		insert into events (issue_key, seq, type, actor, payload, notify)
		select $1, next.last_seq, $2, '{"kind":"user","id":"alice"}', $3::jsonb, false from next
		returning id
	`, issue, eventType, payload).Scan(&id)
	return id, err
}
