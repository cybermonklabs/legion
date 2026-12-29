//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

func CreateAnswerListAsk(t *testing.T, handler http.Handler, issueKey, question string) model.Ask {
	t.Helper()
	created := SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/asks", map[string]any{
		"question": question,
		"actor":    SessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create ask %q: status=%d body=%s", question, created.Code, created.Body.String())
	}
	return DecodeBody[model.Ask](t, created)
}

func CreateAnswerListIssue(t *testing.T, handler http.Handler, title string) model.Issue {
	t.Helper()
	created := DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST",
		"title":   title,
		"spec":    "A spec",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue %q: status=%d body=%s", title, created.Code, created.Body.String())
	}
	return DecodeBody[model.Issue](t, created)
}

func GetMyAnswers(t *testing.T, handler http.Handler, login, query string) MyAnswersRead {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/answers"+query, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("list my answers: status=%d body=%s", response.Code, response.Body.String())
	}
	return DecodeBody[MyAnswersRead](t, response)
}
