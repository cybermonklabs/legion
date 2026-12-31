//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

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
