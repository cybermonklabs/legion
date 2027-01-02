//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func RequestNamedBy(t *testing.T, what string, response *httptest.ResponseRecorder) int64 {
	t.Helper()
	if response.Code != http.StatusAccepted {
		t.Fatalf("%s: status=%d body=%s, want 202", what, response.Code, response.Body.String())
	}
	members := DecodeBody[map[string]json.RawMessage](t, response)
	named := DecodeBody[struct {
		conversationkit.UnsubscribeAnswer
		Recipients model.WriteRecipients `json:"write_recipients"`
	}](t, response).Recipients.EventIDs
	if len(members) != 1 || len(named) != 1 {
		t.Fatalf("%s: body=%s, want write_recipients alone, with the id of one event", what, response.Body.String())
	}
	return named[0]
}
