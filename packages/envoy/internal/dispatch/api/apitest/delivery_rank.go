//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func SetBoardRank(t *testing.T, db *store.Store, issue, rank string) {
	t.Helper()
	SeedExec(t, db, "the board rank of "+issue, `update issues set rank = $2 where key = $1`, issue, rank)
}

type rankOrderPublication struct {
	Notify  bool
	Actor   model.Actor
	Payload struct {
		Changed      []string               `json:"changed"`
		RankRevision int64                  `json:"rank_revision"`
		RankOrder    model.ProjectRankOrder `json:"rank_order"`
	}
}

func RankOrderPublications(t *testing.T, database *store.Store, project string) []rankOrderPublication {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select notify, actor, payload from events
		where project_key = $1 and type = 'project.updated' and jsonb_typeof(payload->'rank_order') = 'object'
		order by seq`, project)
	if err != nil {
		t.Fatalf("read the order publications of %s: %v", project, err)
	}
	published, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (rankOrderPublication, error) {
		var publication rankOrderPublication
		err := row.Scan(&publication.Notify, &publication.Actor, &publication.Payload)
		return publication, err
	})
	if err != nil {
		t.Fatalf("read the order publications of %s: %v", project, err)
	}
	return published
}

func RankOrderIssues(t *testing.T, handler http.Handler, database *store.Store, project string, ranks ...string) []string {
	t.Helper()
	keys := CreateListedIssues(t, handler, project, len(ranks))
	for index, key := range keys {
		SetBoardRank(t, database, key, ranks[index])
	}
	return keys
}

func PatchRankOrderIssue(t *testing.T, handler http.Handler, key string, body map[string]any) {
	t.Helper()
	ChangeIssue(t, handler, key, body, "alice")
}
