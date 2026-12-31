//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (w CommandWitness) SessionAsk(t *testing.T, issue, question string) model.Ask {
	t.Helper()
	created := apitest.SessionRequest(t, w.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": question,
		"options":  []map[string]string{{"label": "Ship"}, {"label": "Hold"}},
		"actor":    apitest.SessionActor(),
	})
	apitest.RequireCommandStatus(t, "an agent session asks", created, http.StatusCreated)
	return apitest.DecodeBody[model.Ask](t, created)
}

func (w CommandWitness) ReadAsk(t *testing.T, id string) model.Ask {
	t.Helper()
	res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v1/asks/"+id, nil, "")
	apitest.RequireCommandStatus(t, "read the ask", res, http.StatusOK)
	return apitest.DecodeBody[apitest.AnswerHistoryRead](t, res).Ask
}

func (w CommandWitness) Reviews(t *testing.T, document string) []model.ArtifactReview {
	t.Helper()
	res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/artifacts/"+document+"/reviews", nil, "")
	apitest.RequireCommandStatus(t, "read the document's reviews", res, http.StatusOK)
	return apitest.DecodeBody[core.PageForTest[model.ArtifactReview]](t, res).Items
}

func (w CommandWitness) Blockers(t *testing.T, issue string) []string {
	t.Helper()
	rows, err := w.Db.Pool.Query(t.Context(), `select target_key from issue_links
		where issue_key = $1 and kind = 'blocked_by' order by target_key`, issue)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return keys
}

func (w CommandWitness) RunEvents(t *testing.T, run, kind string) []string {
	t.Helper()
	rows, err := w.Db.Pool.Query(t.Context(), `select actor->>'id' from events
		where type = $1 and actor->'act'->>'run' = $2 order by seq`, kind, run)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var actors []string
	for rows.Next() {
		var actor string
		if err := rows.Scan(&actor); err != nil {
			t.Fatal(err)
		}
		actors = append(actors, actor)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return actors
}
