//go:build testhooks

package apitest

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func issueAct[T any](t testing.TB, handler http.Handler, method, path string, body any, login string, want int) T {
	t.Helper()
	target := "/api/v2/issues" + path
	response := DispatchRequest(t, handler, method, target, body, login)
	if response.Code != want {
		t.Fatalf("%s %s with %v as %q: status=%d body=%s, want %d", method, target, body, login, response.Code, response.Body.String(), want)
	}
	return DecodeBody[T](t, response)
}

// CreateIssue creates an issue from the fields in body and fails the test unless the create makes one.
func CreateIssue(t testing.TB, handler http.Handler, body any, login string) model.Issue {
	t.Helper()
	return issueAct[model.Issue](t, handler, http.MethodPost, "", body, login, http.StatusCreated)
}

// ReadIssue reads an issue's own fields. Its documents, asks and children are no part of them.
func ReadIssue(t testing.TB, handler http.Handler, key, login string) model.Issue {
	t.Helper()
	return issueAct[model.Issue](t, handler, http.MethodGet, "/"+key, nil, login, http.StatusOK)
}

// ChangeIssue writes the fields in body on an issue and answers the issue as the write left it.
func ChangeIssue(t testing.TB, handler http.Handler, key string, body any, login string) model.Issue {
	t.Helper()
	return issueAct[model.Issue](t, handler, http.MethodPatch, "/"+key, body, login, http.StatusOK)
}

// ChangeIssueStatus writes body's status on an issue, and on the issues that body's options name.
func ChangeIssueStatus(t testing.TB, handler http.Handler, key string, body map[string]any, login string) core.StatusChangeAnswer {
	t.Helper()
	sent := map[string]any{}
	for name, value := range body {
		if name == "none" {
			name = "state"
		}
		sent[name] = value
	}
	return issueAct[core.StatusChangeAnswer](t, handler, http.MethodPut, "/"+key+"/state", sent, login, http.StatusOK)
}

// ClaimIssue claims an issue for the caller, or for the session that body names as its actor.
func ClaimIssue(t testing.TB, handler http.Handler, key string, body any, login string) core.ClaimAnswer {
	t.Helper()
	if body == nil {
		body = map[string]any{}
	}
	return issueAct[core.ClaimAnswer](t, handler, http.MethodPut, "/"+key+"/claim", body, login, http.StatusOK)
}

// ReleaseIssueClaim releases the claim on an issue, whoever of the callers it allows holds it.
func ReleaseIssueClaim(t testing.TB, handler http.Handler, key, login string) core.ClaimAnswer {
	t.Helper()
	return issueAct[core.ClaimAnswer](t, handler, http.MethodDelete, "/"+key+"/claim", nil, login, http.StatusOK)
}

// ListIssues reads every page of the issues that the filters in query keep, in the order it names.
func ListIssues(t testing.TB, handler http.Handler, query, login string) []displaymodel.IssueSummary {
	t.Helper()
	var listed []displaymodel.IssueSummary
	for {
		page := WithQuery("?"+query, "limit="+strconv.Itoa(contracts.MaxIssuePageLimit)+"&offset="+strconv.Itoa(len(listed)))
		read := issueAct[struct {
			Items []displaymodel.IssueSummary `json:"items"`
			Total int                         `json:"total"`
		}](t, handler, http.MethodGet, page, nil, login, http.StatusOK)
		listed = append(listed, read.Items...)
		if len(read.Items) == 0 || len(listed) >= read.Total || len(listed) > 0 {
			return listed
		}
	}
}
