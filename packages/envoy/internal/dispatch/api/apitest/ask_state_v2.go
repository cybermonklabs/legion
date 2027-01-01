//go:build testhooks

package apitest

import (
	"maps"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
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

func setAskStateV2(t testing.TB, handler http.Handler, askID, login string, body map[string]any, stored string) model.Ask {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+askID+"/state", body, login)
	if response.Code != http.StatusOK {
		t.Fatalf("set the state of ask %s to %v: status=%d body=%s", askID, body["state"], response.Code, response.Body.String())
	}
	ask := DecodeBody[model.Ask](t, response)
	if ask.State != stored {
		t.Fatalf("ask %s is %q after the write of %v, want it %q", askID, ask.State, body["state"], stored)
	}
	return ask
}
