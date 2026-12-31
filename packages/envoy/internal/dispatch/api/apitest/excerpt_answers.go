//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func WithHiddenDocument(t *testing.T, database *store.Store, refKey string, fn func()) {
	t.Helper()
	ctx := context.Background()
	setVisibility := func(visibility string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `
			update graph_nodes set visibility = $2
			where (kind = 'artifact' and id = $1) or (kind = 'block' and starts_with(id, $1 || '#'))
		`, refKey, visibility); err != nil {
			t.Fatalf("set visibility %q on %s: %v", visibility, refKey, err)
		}
	}
	setVisibility(graphstore.VisibilityAuthor)
	defer setVisibility(graphstore.VisibilityProject)
	fn()
}

func CreateExcerptTargetIssue(t *testing.T, handler http.Handler, project, title string) model.Issue {
	t.Helper()
	return CreatedIssue(t, fmt.Sprintf("create target issue %q in %s", title, project), CreateIssueUnder(t, handler, project, title, "", nil))
}

type storedExcerptRow struct {
	BlockID *string
	Text    *string
	Version *int
	Seq     *int64
}

func ReadArtifactRefRows(t *testing.T, database *store.Store, artifactID string) map[refs.Target]storedExcerptRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select to_kind, to_id, excerpt_block_id, excerpt_text, excerpt_version, source_seq
		from refs where from_kind = 'artifact' and from_id = $1
	`, artifactID)
	if err != nil {
		t.Fatalf("read refs of %s: %v", artifactID, err)
	}
	defer rows.Close()
	out := map[refs.Target]storedExcerptRow{}
	for rows.Next() {
		var target refs.Target
		var row storedExcerptRow
		if err := rows.Scan(&target.Kind, &target.ID, &row.BlockID, &row.Text, &row.Version, &row.Seq); err != nil {
			t.Fatalf("scan ref of %s: %v", artifactID, err)
		}
		out[target] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate refs of %s: %v", artifactID, err)
	}
	return out
}

func LatestArtifactEventID(t *testing.T, database *store.Store, issueKey, eventType, artifactID string, versionNumber int) int64 {
	t.Helper()
	var id int64
	var err error
	if eventType == "artifact.created" {
		err = database.Pool.QueryRow(context.Background(), `
			select id from events
			where issue_key = $1 and type = 'artifact.created' and payload->'artifact'->>'id' = $2
			order by id desc limit 1
		`, issueKey, artifactID).Scan(&id)
	} else {
		err = database.Pool.QueryRow(context.Background(), `
			select id from events
			where issue_key = $1 and type = 'artifact.version'
			  and payload->>'artifact_id' = $2 and payload->'version'->>'number' = $3
			order by id desc limit 1
		`, issueKey, artifactID, strconv.Itoa(versionNumber)).Scan(&id)
	}
	if err != nil {
		t.Fatalf("read %s event for %s v%d: %v", eventType, artifactID, versionNumber, err)
	}
	return id
}
