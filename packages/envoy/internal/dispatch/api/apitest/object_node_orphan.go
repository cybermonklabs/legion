//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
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
