//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type myAnswerRowRead struct {
	Kind     string                 `json:"kind"`
	At       string                 `json:"at"`
	AskID    string                 `json:"ask_id"`
	Ref      string                 `json:"ref"`
	Question string                 `json:"question"`
	AskKind  string                 `json:"ask_kind"`
	AskState string                 `json:"ask_state"`
	EditedAt *string                `json:"edited_at"`
	Owner    askroutes.OpenAskOwner `json:"owner"`
	Answer   *model.AskAnswer       `json:"answer"`
	Current  bool                   `json:"current"`
	Reply    *struct {
		ID   string `json:"id"`
		Body string `json:"body"`
	} `json:"reply"`
}

type MyAnswersRead struct {
	Rows   []myAnswerRowRead `json:"rows"`
	Total  int               `json:"total"`
	Limit  int               `json:"limit"`
	Offset int               `json:"offset"`
}

func GetMyAnswers(t *testing.T, handler http.Handler, login, query string) MyAnswersRead {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/answers"+query, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("list my answers: status=%d body=%s", response.Code, response.Body.String())
	}
	return apitest.DecodeBody[MyAnswersRead](t, response)
}
