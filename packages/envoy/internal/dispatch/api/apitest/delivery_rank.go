//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func SetBoardRank(t *testing.T, db *store.Store, issue, rank string) {
	t.Helper()
	SeedExec(t, db, "the board rank of "+issue, `update issues set rank = $2 where key = $1`, issue, rank)
}

func AssertRankRouteRefusal(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var refusal struct{ Code string }
	if err := json.Unmarshal(response.Body.Bytes(), &refusal); err != nil || response.Code != status || refusal.Code != code {
		t.Fatalf("refusal: %d %s, want %d %s", response.Code, response.Body.String(), status, code)
	}
}

type rankOrderPublication struct {
	Notify  bool
	Payload struct {
		Changed      []string               `json:"changed"`
		RankRevision int64                  `json:"rank_revision"`
		RankOrder    model.ProjectRankOrder `json:"rank_order"`
	}
}

func RankOrderPublications(t *testing.T, database *store.Store, project string) []rankOrderPublication {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select notify, payload from events
		where project_key = $1 and type = 'project.updated' and jsonb_typeof(payload->'rank_order') = 'object'
		order by seq`, project)
	if err != nil {
		t.Fatalf("read the order publications of %s: %v", project, err)
	}
	published, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (rankOrderPublication, error) {
		var publication rankOrderPublication
		err := row.Scan(&publication.Notify, &publication.Payload)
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
	if response := DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, body, "alice"); response.Code != http.StatusOK {
		t.Fatalf("PATCH %s %v: %d %s", key, body, response.Code, response.Body.String())
	}
}
