//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func HandAskTo(t *testing.T, handler http.Handler, askID, askedOf, login string) *httptest.ResponseRecorder {
	t.Helper()
	return DispatchRequest(t, handler, http.MethodPut, "/api/v1/asks/"+askID+"/asked-of",
		map[string]any{"asked_of": askedOf}, login)
}

func HandAskOn(t *testing.T, handler http.Handler, askID, askedOf, login string) model.Ask {
	t.Helper()
	moved := HandAskTo(t, handler, askID, askedOf, login)
	if moved.Code != http.StatusOK {
		t.Fatalf("hand ask %s to %q: status=%d body=%s", askID, askedOf, moved.Code, moved.Body.String())
	}
	return DecodeBody[model.Ask](t, moved)
}

func AskedOfColumns(t *testing.T, database *store.Store, askID string) (askedOf, askedOfBy *string, askedOfAt *time.Time) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select asked_of, asked_of_by, asked_of_at from asks where id = $1
	`, askID).Scan(&askedOf, &askedOfBy, &askedOfAt); err != nil {
		t.Fatalf("read the asked_of columns of %s: %v", askID, err)
	}
	return askedOf, askedOfBy, askedOfAt
}

func AskEventPayloads(t *testing.T, database *store.Store, issueKey string) map[string][]map[string]json.RawMessage {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select type, payload from events where issue_key = $1 and type like 'ask.%' order by seq
	`, issueKey)
	if err != nil {
		t.Fatalf("read the ask events of %s: %v", issueKey, err)
	}
	defer rows.Close()
	payloads := map[string][]map[string]json.RawMessage{}
	for rows.Next() {
		var eventType string
		var raw []byte
		if err := rows.Scan(&eventType, &raw); err != nil {
			t.Fatalf("scan an ask event of %s: %v", issueKey, err)
		}
		var payload map[string]json.RawMessage
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decode the %s payload of %s: %v", eventType, issueKey, err)
		}
		payloads[eventType] = append(payloads[eventType], payload)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the ask events of %s: %v", issueKey, err)
	}
	return payloads
}
