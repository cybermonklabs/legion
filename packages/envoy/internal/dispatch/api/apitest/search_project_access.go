//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const ProjectAccessWord = "quillwortage"

const ProjectAccessQuestion = "where is the quillwortage kept?"

const ProjectAccessCrowd = 101

func SeedVaultWalkCrowd(t *testing.T, database *store.Store, embedder embed.Embedder) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
		select 'issue', 'VAULT-' || (9000 + n), 'an issue vector of VAULT', md5(n::text), md5(n::text), $1, $2::vector, now(), array['b1'], 'VAULT'
		from generate_series(1, $3) n
	`, embedder.Identity(), embed.Literal(AngledVector(0.95, 2)), ProjectAccessCrowd); err != nil {
		t.Fatalf("seed VAULT's crowd of issue vectors: %v", err)
	}
	SeedExec(t, database, "VAULT-1's issue vector, unlabelled", `update embeddings set project_key = null where kind = 'issue' and id = 'VAULT-1'`)
}

type ProjectAccessAnswer struct {
	Hits      []string
	Named     []string
	Ranks     []string
	Placed    []string
	Total     int
	Reachable int
	Degraded  string
}
