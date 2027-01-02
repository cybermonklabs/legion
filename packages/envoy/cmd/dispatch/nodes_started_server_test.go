package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheStartedServerWritesANodeAtTheOneAddress(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := startDispatchProcess(t, database.Pool.Config().ConnString())
	process.waitHealthy(t)
	project := uniqueProjectKey(t, "NOD")
	process.createProject(t, project, "Nodes")
	issue, _ := process.createIssueIn(t, project, "One address", "spec")
	alice := asUser(dispatchTestLogin)
	for _, sent := range []struct {
		name, body string
		status     int
		code       string
	}{
		{"a constraint", `{"issue":"` + issue + `","kind":"constraint","standard":"WCAG 2.2 AA","reference":"https://www.w3.org/TR/WCAG22/"}`, http.StatusCreated, ""},
		{"a member of another kind", `{"issue":"` + issue + `","kind":"constraint","standard":"WCAG 2.2 AA","reference":"See it.","heading":"The disk fills"}`, http.StatusBadRequest, "INVALID_INPUT"},
		{"a member that no kind has", `{"issue":"` + issue + `","kind":"constraint","Standard":"WCAG 2.2 AA","reference":"See it."}`, http.StatusBadRequest, "INVALID_INPUT"},
		{"an issue that nobody has", `{"issue":"` + project + `-999","kind":"constraint","standard":"WCAG 2.2 AA","reference":"See it."}`, http.StatusNotFound, "ISSUE_NOT_FOUND"},
	} {
		answer := process.send(t, http.MethodPost, "/api/v2/nodes", sent.body, alice)
		t.Logf("LIVE %s: %d %s", sent.name, answer.status, answer.body)
		if answer.status != sent.status || answer.code() != sent.code {
			t.Errorf("%s answers %d %s, want %d %s", sent.name, answer.status, answer.code(), sent.status, sent.code)
		}
	}
	read := process.send(t, http.MethodGet, "/api/v2/issues/"+issue+"/constraints", "", alice)
	t.Logf("LIVE the issue's constraints: %d %s", read.status, read.body)
	if got := strings.Count(string(read.body), "WCAG 2.2 AA"); got == 0 {
		t.Errorf("the issue's constraints do not hold the one that was written")
	}
}
