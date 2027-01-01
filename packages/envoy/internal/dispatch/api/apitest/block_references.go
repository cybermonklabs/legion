//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func CreateSpecIssue(t *testing.T, handler http.Handler, project, spec string) model.Issue {
	t.Helper()
	response := CreateIssueRequest(t, handler, map[string]any{"project": project, "title": "Block index", "spec": spec})
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue with spec: status=%d body=%s", response.Code, response.Body.String())
	}
	return DecodeBody[model.Issue](t, response)
}

type IndexedBlock struct {
	Type           string
	Excerpt        string
	ChangedVersion int
}

func ReadIndexedBlocks(t *testing.T, database *store.Store, artifactID string) (map[string]IndexedBlock, map[string]time.Time) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select d.block_id, d.node_id, a.ref_key, d.type, d.excerpt, d.changed_version, d.changed_at
		from document_blocks d join artifacts a on a.id = d.artifact_id where d.artifact_id = $1
	`, artifactID)
	if err != nil {
		t.Fatalf("read document_blocks: %v", err)
	}
	defer rows.Close()
	blocks, changedAt := map[string]IndexedBlock{}, map[string]time.Time{}
	for rows.Next() {
		var id, node, refKey string
		var block IndexedBlock
		var at time.Time
		if err := rows.Scan(&id, &node, &refKey, &block.Type, &block.Excerpt, &block.ChangedVersion, &at); err != nil {
			t.Fatalf("scan document_blocks: %v", err)
		}
		if node != refKey+"#"+id {
			t.Fatalf("block %q node id = %q, want %q", id, node, refKey+"#"+id)
		}
		blocks[id], changedAt[id] = block, at
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate document_blocks: %v", err)
	}
	return blocks, changedAt
}

func RequireIndexedAt(t *testing.T, database *store.Store, artifactID string, version int) {
	t.Helper()
	var indexed *int
	var recorded bool
	if err := database.Pool.QueryRow(context.Background(), `
		select (select version from document_block_versions where artifact_id = $1),
		       exists (select 1 from document_indexed_versions where artifact_id = $1 and version = $2)
	`, artifactID, version).Scan(&indexed, &recorded); err != nil {
		t.Fatalf("read the block index version: %v", err)
	}
	if indexed == nil || *indexed != version || !recorded {
		t.Fatalf("document %s blocks indexed at %v (version %d recorded indexed: %v), want version %d", artifactID, indexed, version, recorded, version)
	}
}

func LatestVersion(t testing.TB, database *store.Store, artifactID string) model.Version {
	t.Helper()
	var version model.Version
	if err := database.Pool.QueryRow(context.Background(), `
		select number, created_at from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, artifactID).Scan(&version.Number, &version.CreatedAt); err != nil {
		t.Fatalf("read the latest version of %s: %v", artifactID, err)
	}
	return version
}

// LatestVersionText is the text the database holds for a document's newest version, as it was stored.
func LatestVersionText(t *testing.T, database *store.Store, artifactID string) string {
	t.Helper()
	return StoredText(t, database, "the newest version of "+artifactID, `
		select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, artifactID)
}

func ShipIt(body string) string {
	return ":::callout{#ship_it kind=\"note\" title=\"\"}\n" + body + "\n:::"
}

func CreateShipItSpec(t *testing.T, handler http.Handler, project string) (model.Issue, string) {
	t.Helper()
	issue := CreateSpecIssue(t, handler, project, ShipIt("Ship it.")+"\n\nOther paragraph.\n")
	return issue, "dispatch://" + issue.Key + "/spec#b-ship%5Fit"
}
