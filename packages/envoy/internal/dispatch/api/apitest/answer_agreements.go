//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func AnswerEventIDsOf(t *testing.T, database *store.Store, askID string) []int64 {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select id from events where type = 'ask.answered' and payload->>'id' = $1 order by id`, askID)
	if err != nil {
		t.Fatalf("read ask %s's answer events: %v", askID, err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan an answer event of ask %s: %v", askID, err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read ask %s's answer events: %v", askID, err)
	}
	return ids
}

func CreateAskForEventRead(t *testing.T, handler http.Handler, issue, question, person string) model.Ask {
	t.Helper()
	response := SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": question,
		"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
		"asked_of": person,
		"actor":    SessionActor(),
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("create the ask for %s: status=%d body=%s", person, response.Code, response.Body.String())
	}
	ask := DecodeBody[model.Ask](t, response)
	if ask.OpenedEventID == nil || *ask.OpenedEventID <= 0 {
		t.Fatalf("ask %s did not name its numeric opening event: %s", ask.ID, response.Body.String())
	}
	return ask
}
