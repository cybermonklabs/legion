//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

type StoredLink struct {
	BlockID, Kind          string
	To                     refs.Target
	CreatedAt              time.Time
	CreatedVersion         int
	SourceSeq, SourceEvent int64
	Transaction            string
}

func StoredLinks(t *testing.T, database *store.Store, artifactID string) []StoredLink {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select block_id, kind, to_kind, to_id, created_at, coalesce(created_version, 0), coalesce(source_seq, 0), coalesce(source_event, 0), xmin::text
		from text_links where from_kind = 'artifact' and from_id = $1
		order by block_id collate "C", kind, to_kind, to_id collate "C"
	`, artifactID)
	if err != nil {
		t.Fatalf("read the links of %s: %v", artifactID, err)
	}
	links, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (StoredLink, error) {
		var link StoredLink
		err := row.Scan(&link.BlockID, &link.Kind, &link.To.Kind, &link.To.ID, &link.CreatedAt, &link.CreatedVersion, &link.SourceSeq, &link.SourceEvent, &link.Transaction)
		return link, err
	})
	if err != nil {
		t.Fatalf("read the links of %s: %v", artifactID, err)
	}
	return links
}

func StoredBlockLinks(t *testing.T, database *store.Store, artifactID, blockID, kind string) []StoredLink {
	t.Helper()
	return slices.DeleteFunc(StoredLinks(t, database, artifactID), func(link StoredLink) bool {
		return link.BlockID != blockID || link.Kind != kind
	})
}

func StoredLinksTo(t *testing.T, database *store.Store, artifactID string, target refs.Target) []StoredLink {
	t.Helper()
	return slices.DeleteFunc(StoredLinks(t, database, artifactID), func(link StoredLink) bool { return link.To != target })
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
