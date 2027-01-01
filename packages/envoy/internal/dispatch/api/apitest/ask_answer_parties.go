//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type recordedParties struct {
	Targets []string
	Present bool
}

func AnsweredParties(t *testing.T, database *store.Store, askID string) []recordedParties {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select payload->'named_targets' from events
		where type = 'ask.answered' and payload->>'id' = $1 order by id
	`, askID)
	if err != nil {
		t.Fatalf("read the ask.answered events of ask %s: %v", askID, err)
	}
	defer rows.Close()
	var recorded []recordedParties
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("scan an ask.answered event of ask %s: %v", askID, err)
		}
		var parties recordedParties
		if raw != nil {
			parties.Present = true
			if err := json.Unmarshal(raw, &parties.Targets); err != nil {
				t.Fatalf("decode named_targets %s: %v", raw, err)
			}
		}
		recorded = append(recorded, parties)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the ask.answered events of ask %s: %v", askID, err)
	}
	return recorded
}

func AnswerWithText(t *testing.T, handler http.Handler, askID, text string, replaces *string) model.Ask {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+askID+"/state", map[string]any{
		"state": "answered", "expected_edited_at": nil, "selected": []string{"Ship"}, "text": text, "expected_answer_at": replaces,
	}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("answer %q: status=%d body=%s", text, response.Code, response.Body.String())
	}
	return DecodeBody[model.Ask](t, response)
}
