//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type TurnAskRow struct {
	ID        string              `json:"id"`
	Question  string              `json:"question"`
	WaitingOn string              `json:"waiting_on"`
	EditedAt  *string             `json:"edited_at"`
	LastReply *model.AskLastReply `json:"last_reply"`

	LastActivityAt string `json:"last_activity_at"`
}

func ReadInboxRow(t *testing.T, handler http.Handler, askID string) TurnAskRow {
	t.Helper()
	inbox := DispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "alice")
	if inbox.Code != http.StatusOK {
		t.Fatalf("read inbox: status=%d body=%s", inbox.Code, inbox.Body.String())
	}
	for _, row := range DecodeBody[[]TurnAskRow](t, inbox) {
		if row.ID == askID {
			return row
		}
	}
	t.Fatalf("inbox has no row for ask %s", askID)
	return TurnAskRow{}
}

func ReadAskDetail(t *testing.T, handler http.Handler, askID string) TurnAskRow {
	t.Helper()
	response := SessionRequest(t, handler, http.MethodGet, "/api/v1/asks/"+askID, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("read ask: status=%d body=%s", response.Code, response.Body.String())
	}
	return DecodeBody[struct {
		Ask TurnAskRow `json:"ask"`
	}](t, response).Ask
}

func LatestCommentCreatedPayload(t *testing.T, handler http.Handler, issueKey string) map[string]any {
	t.Helper()
	log := DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey+"/events", nil, "alice")
	if log.Code != http.StatusOK {
		t.Fatalf("read events: status=%d body=%s", log.Code, log.Body.String())
	}
	events := DecodeBody[[]struct {
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
	}](t, log)
	for index := len(events) - 1; index >= 0; index-- {
		if events[index].Type != "comment.created" {
			continue
		}
		var payload map[string]any
		if err := json.Unmarshal(events[index].Payload, &payload); err != nil {
			t.Fatalf("decode comment.created payload: %v", err)
		}
		return payload
	}
	t.Fatalf("no comment.created event on %s", issueKey)
	return nil
}
