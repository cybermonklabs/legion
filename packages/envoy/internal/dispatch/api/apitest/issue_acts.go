//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func issueKey(issue model.Issue) string { return issue.Key }

func claimedKey(answer core.ClaimAnswer) string { return answer.Key }

func issueAct[T any](t testing.TB, handler http.Handler, method, path string, body any, login string, want int, key func(T) string) T {
	t.Helper()
	target := "/api/v2/issues" + path
	response := DispatchRequest(t, handler, method, target, body, login)
	if response.Code != want {
		t.Fatalf("%s %s with %v as %q: status=%d body=%s, want %d", method, target, body, login, response.Code, response.Body.String(), want)
	}
	answer := DecodeBody[T](t, response)
	if key(answer) == "" {
		t.Fatalf("%s %s with %v as %q names no issue: %s", method, target, body, login, response.Body.String())
	}
	return answer
}

// CreateIssue creates an issue from the fields in body and fails the test unless the create makes one.
func CreateIssue(t testing.TB, handler http.Handler, body any, login string) model.Issue {
	t.Helper()
	return issueAct(t, handler, http.MethodPost, "", body, login, http.StatusCreated, issueKey)
}

// ReadIssue reads an issue's own fields. Its documents, asks and children are no part of them.
func ReadIssue(t testing.TB, handler http.Handler, key, login string) model.Issue {
	t.Helper()
	return issueAct(t, handler, http.MethodGet, "/"+key, nil, login, http.StatusOK, issueKey)
}

// ChangeIssue writes the fields in body on an issue and answers the issue as the write left it. It
// takes none of the options that write other issues too: ChangeIssueStatus does.
func ChangeIssue(t testing.TB, handler http.Handler, key string, body any, login string) model.Issue {
	t.Helper()
	return issueAct(t, handler, http.MethodPatch, "/"+key, body, login, http.StatusOK, issueKey)
}

// ChangeIssueStatus writes body's status on an issue, and on the issues that body's options name.
func ChangeIssueStatus(t testing.TB, handler http.Handler, key string, body map[string]any, login string) core.StatusChangeAnswer {
	t.Helper()
	sent := map[string]any{}
	for name, value := range body {
		if name == "status" {
			name = "state"
		}
		sent[name] = value
	}
	return issueAct(t, handler, http.MethodPut, "/"+key+"/state", sent, login, http.StatusOK,
		func(answer core.StatusChangeAnswer) string { return answer.Issue.Key })
}

// ClaimIssue claims an issue for the caller, or for the session that body names as its actor.
func ClaimIssue(t testing.TB, handler http.Handler, key string, body any, login string) core.ClaimAnswer {
	t.Helper()
	if body == nil {
		body = map[string]any{}
	}
	return issueAct(t, handler, http.MethodPut, "/"+key+"/claim", body, login, http.StatusOK, claimedKey)
}

// ReleaseIssueClaim releases the claim on an issue, whoever of the callers it allows holds it.
func ReleaseIssueClaim(t testing.TB, handler http.Handler, key, login string) core.ClaimAnswer {
	t.Helper()
	return issueAct(t, handler, http.MethodDelete, "/"+key+"/claim", nil, login, http.StatusOK, claimedKey)
}

// ListIssues reads every page of the issues that the filters in query keep, in the order it names. It
// fails the test on a list the server does not count, such as one with changed_after.
func ListIssues(t testing.TB, handler http.Handler, query, login string) []displaymodel.IssueSummary {
	t.Helper()
	send := func(target string) *httptest.ResponseRecorder {
		return DispatchRequest(t, handler, http.MethodGet, target, nil, login)
	}
	items, _ := FetchAllV2IssuePages(t, send, WithQuery("/api/v2/issues", query), contracts.MaxIssuePageLimit)
	listed := make([]displaymodel.IssueSummary, len(items))
	for index, item := range items {
		listed[index] = item.IssueSummary
	}
	return listed
}
