//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func QmSetNodeVisibility(t *testing.T, db *store.Store, kind, id, vis, madeByJSON string) {
	t.Helper()
	SeedExec(t, db, "set node visibility "+kind+"/"+id, `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ($1, $2, $1, $3, 'live', now(), $4::jsonb, 0)
		on conflict (kind, id) do update
		set visibility = excluded.visibility, made_by = excluded.made_by
	`, kind, id, vis, madeByJSON)
}

func QmArtifactRefKey(t *testing.T, db *store.Store, artifactID string) string {
	t.Helper()
	var refKey string
	if err := db.Pool.QueryRow(context.Background(), `select ref_key from artifacts where id = $1::uuid`, artifactID).Scan(&refKey); err != nil {
		t.Fatalf("read ref_key for %s: %v", artifactID, err)
	}
	return refKey
}
