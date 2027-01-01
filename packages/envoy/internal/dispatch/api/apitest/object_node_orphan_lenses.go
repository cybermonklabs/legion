//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphcensus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func RemoveAsABuildStatingTheNodeGone(t *testing.T, database *store.Store, artifact model.Artifact) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		removal, err := deleteAsTheReleaseBefore(ctx, tx, artifact)
		if err != nil {
			return err
		}
		at, err := graphstore.StatementTime(ctx, tx, graphstore.KindArtifact, artifact.RefKey)
		if err != nil {
			return err
		}
		gone := graphstore.ArtifactNode(artifact.RefKey, artifact.Project, "", model.Actor{Kind: "user", ID: "alice"}, at)
		gone.State, gone.SourceEvent = graphstore.StateGone, removal
		return graphstore.Write(ctx, tx, []graphstore.Node{gone}, nil)
	}); err != nil {
		t.Fatalf("remove %s as a build stating its node gone does: %v", artifact.ID, err)
	}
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

func SweepAsTheTick(t *testing.T, database *store.Store) []string {
	t.Helper()
	ctx := context.Background()
	owed, err := graphcensus.OrphanedDocumentNodes(ctx, database.Pool, 1)
	if err != nil {
		t.Fatalf("read the orphaned document nodes: %v", err)
	}
	for _, ref := range owed {
		if err := graphcensus.StateOrphanedGone(ctx, database, ref); err != nil && !errors.Is(err, graphcensus.ErrNotOrphaned) {
			t.Fatalf("sweep the orphaned node of %s: %v", ref, err)
		}
	}
	StateStaleLensesGoneAsTheTick(t, database)
	return owed
}

func StateStaleLensesGoneAsTheTick(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := graphcensus.StateStaleLensesGone(context.Background(), database); err != nil {
		t.Fatalf("state the stale lenses gone: %v", err)
	}
}
