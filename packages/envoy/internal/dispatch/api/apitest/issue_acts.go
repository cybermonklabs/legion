//go:build testhooks

package apitest

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func answered[T any](t testing.TB, handler http.Handler, method, target string, body any, login string, want int, holds func(T) bool) T {
	t.Helper()
	call := fmt.Sprintf("%s %s with %v as %q", method, target, body, login)
	response := DispatchRequest(t, handler, method, target, body, login)
	if response.Code != want {
		t.Fatalf("%s: status=%d body=%s, want %d", call, response.Code, response.Body.String(), want)
	}
	var answer T
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatalf("%s: decode %s: %v", call, response.Body.String(), err)
	}
	if !holds(answer) {
		t.Fatalf("%s answers something other than what was asked for: %s", call, response.Body.String())
	}
	return answer
}

func namesIssue(issue model.Issue) bool { return issue.Key != "" }

func namesClaimedIssue(answer core.ClaimAnswer) bool { return answer.Key != "" }

// CreateIssue creates an issue from the fields in body and fails the test unless the create makes one.
func CreateIssue(t testing.TB, handler http.Handler, body any, login string) model.Issue {
	t.Helper()
	return answered(t, handler, http.MethodPost, "/api/v2/issues", body, login, http.StatusCreated, namesIssue)
}

// ReadIssue reads an issue's own fields. Its documents, asks and children are no part of them.
func ReadIssue(t testing.TB, handler http.Handler, key, login string) model.Issue {
	t.Helper()
	return answered(t, handler, http.MethodGet, "/api/v2/issues/"+key, nil, login, http.StatusOK, namesIssue)
}

// ReadIssuePart reads an issue together with part, which the read answers only when include names it,
// such as open_asks. It fails the test when the answer lacks the part or holds null for it.
func ReadIssuePart[T any](t testing.TB, handler http.Handler, key, part, login string) (model.Issue, T) {
	t.Helper()
	var issue model.Issue
	var parts map[string]json.RawMessage
	var read *T
	answered(t, handler, http.MethodGet, "/api/v2/issues/"+key+"?include="+part, nil, login, http.StatusOK,
		func(body json.RawMessage) bool {
			return json.Unmarshal(body, &issue) == nil && namesIssue(issue) && json.Unmarshal(body, &parts) == nil &&
				json.Unmarshal(parts[part], &read) == nil && read != nil
		})
	return issue, *read
}

// ChangeIssue writes the fields in body on an issue and answers the issue as the write left it. It
// fails the test when body names an option of ChangeIssueStatus, which answers more than the issue.
func ChangeIssue(t testing.TB, handler http.Handler, key string, body any, login string) model.Issue {
	t.Helper()
	return answered(t, handler, http.MethodPatch, "/api/v2/issues/"+key, body, login, http.StatusOK, namesIssue)
}

// ChangeIssueStatus writes body's status on an issue, and on the issues that body's options name. It
// adds include_parent, which moves no parent: it selects the answer that names each issue changed.
func ChangeIssueStatus(t testing.TB, handler http.Handler, key string, body map[string]any, login string) core.StatusChangeAnswer {
	t.Helper()
	sent := maps.Clone(body)
	sent["include_parent"] = true
	return answered(t, handler, http.MethodPatch, "/api/v2/issues/"+key, sent, login, http.StatusOK,
		func(answer core.StatusChangeAnswer) bool { return answer.Issue.Key != "" })
}

// ClaimIssue claims an issue for login. With no login, body's actor names the session that the
// handler's own bearer token stands for.
func ClaimIssue(t testing.TB, handler http.Handler, key string, body any, login string) core.ClaimAnswer {
	t.Helper()
	if body == nil {
		body = map[string]any{}
	}
	return answered(t, handler, http.MethodPut, "/api/v2/issues/"+key+"/claim", body, login, http.StatusOK, namesClaimedIssue)
}

type releaseAnswer struct {
	core.ClaimAnswer
	Claim json.RawMessage `json:"claim"`
}

// ReleaseIssueClaim releases the claim on an issue, whoever of the callers it allows holds it, and
// fails the test unless the answer states that the issue has no claim. With no login, body's actor
// names the session, as in ClaimIssue.
func ReleaseIssueClaim(t testing.TB, handler http.Handler, key string, body any, login string) core.ClaimAnswer {
	t.Helper()
	return answered(t, handler, http.MethodDelete, "/api/v2/issues/"+key+"/claim", body, login, http.StatusOK,
		func(answer releaseAnswer) bool {
			return namesClaimedIssue(answer.ClaimAnswer) && string(answer.Claim) == "null"
		}).ClaimAnswer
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
