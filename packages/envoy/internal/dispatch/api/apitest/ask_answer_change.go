//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type AnswerHistoryRead struct {
	Ask     model.Ask         `json:"ask"`
	Answers []model.AskAnswer `json:"answers"`
}

func CreateChangeableAsk(t *testing.T, handler http.Handler, issueKey string) model.Ask {
	t.Helper()
	created := SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/asks", map[string]any{
		"question": "Should we ship?",
		"options":  []map[string]string{{"label": "Ship"}, {"label": "Hold"}},
		"actor":    SessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create changeable ask: status=%d body=%s", created.Code, created.Body.String())
	}
	return DecodeBody[model.Ask](t, created)
}

func AnswerAskForChange(t *testing.T, handler http.Handler, askID, login, selected string, expectedAnswerAt *string) model.Ask {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
		"selected":           []string{selected},
		"expected_answer_at": expectedAnswerAt,
	}, login)
	if response.Code != http.StatusOK {
		t.Fatalf("answer ask: status=%d body=%s", response.Code, response.Body.String())
	}
	return DecodeBody[model.Ask](t, response)
}
