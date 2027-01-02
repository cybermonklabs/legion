//go:build testhooks

package apitest

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// AnswerAskV2 answers an ask that was never edited, with the members of body beside its state.
func AnswerAskV2(t testing.TB, handler http.Handler, askID, login string, body map[string]any) model.Ask {
	t.Helper()
	answer := map[string]any{"state": "answered", "expected_edited_at": nil}
	maps.Copy(answer, body)
	ask := setAskStateV2(t, handler, askID, login, answer, "answered")
	if ask.Answer == nil {
		t.Fatalf("ask %s is answered and carries no answer", askID)
	}
	return ask
}

func DeclineAskV2(t testing.TB, handler http.Handler, askID, login string) model.Ask {
	t.Helper()
	return setAskStateV2(t, handler, askID, login, map[string]any{"state": "declined"}, "resolved")
}

// CloseAsk closes an ask without an answer. state is resolved or retracted.
func CloseAsk(send Sender, askID, state, reason string) *httptest.ResponseRecorder {
	return putAskState(send, askID, map[string]any{"state": state, "reason": reason})
}

func putAskState(send Sender, askID string, body map[string]any) *httptest.ResponseRecorder {
	return send(http.MethodPut, "/api/v2/asks/"+askID+"/state", body)
}

func setAskStateV2(t testing.TB, handler http.Handler, askID, login string, body map[string]any, stored string) model.Ask {
	t.Helper()
	response := putAskState(SendAs(t, handler, login), askID, body)
	if response.Code != http.StatusOK {
		t.Fatalf("set the state of ask %s to %v: status=%d body=%s", askID, body["state"], response.Code, response.Body.String())
	}
	ask := DecodeBody[model.Ask](t, response)
	if ask.State != stored {
		t.Fatalf("ask %s is %q after the write of %v, want it %q", askID, ask.State, body["state"], stored)
	}
	return ask
}
