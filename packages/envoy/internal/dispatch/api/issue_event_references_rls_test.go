package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestANewTitleShowsNoSignOfItsOnlyHiddenReference(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssueWriteProjects(t, database)
	seedIssueWriteRow(t, database, "PRIV-1", "", "triage", "A", nil)
	seedIssueWriteRow(t, database, "PUB-1", "PRIV-1", "triage", "B", nil)
	seedIssueWriteRow(t, database, "PUB-2", "", "triage", "C", nil)
	seedIssueWriteRow(t, database, "PUB-3", "", "triage", "D", nil)
	mounted := newRLSServer(t, database, true, testServerOptions{})
	requireTaken(t, "block an issue", issueWriteRequest(t, mounted, "alice", http.MethodPatch, "/api/v2/issues/PUB-2", map[string]any{"blocked_by": []string{"PRIV-1"}}), http.StatusOK)
	issues := map[string]string{"PUB-1": "a hidden parent", "PUB-2": "a hidden blocker", "PUB-3": "neither"}
	for key := range issues {
		requireTaken(t, "retitle "+key, issueWriteRequest(t, mounted, "alice", http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"title": "A new title"}), http.StatusOK)
	}
	takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PRIV")
	for key, holds := range issues {
		for _, person := range []string{"alice", "bob"} {
			response := issueWriteRequest(t, mounted, person, http.MethodGet, "/api/v1/issues/"+key+"/events", nil)
			requireTaken(t, "read the events of "+key, response, http.StatusOK)
			events := decodeBody[[]struct {
				Type    string                     `json:"type"`
				Payload map[string]json.RawMessage `json:"payload"`
			}](t, response)
			newest := events[len(events)-1]
			references, named := newest.Payload["references_changed"]
			if want := person == "alice" && key != "PUB-3"; newest.Type != "issue.updated" || named != want {
				t.Errorf("%s reads the %s of an issue with %s with references_changed %s, present %t, want %t", person, newest.Type, holds, references, named, want)
			}
		}
	}
}

func TestTheCountOfReferencesLeavesOutAHiddenIssueThatWaits(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssueWriteProjects(t, database)
	for key, rank := range map[string]string{"PRIV-1": "A", "PUB-1": "B", "PUB-2": "C"} {
		seedIssueWriteRow(t, database, key, "", "triage", rank, nil)
	}
	mounted := newRLSServer(t, database, true, testServerOptions{})
	for _, key := range []string{"PRIV-1", "PUB-1"} {
		requireTaken(t, "have "+key+" wait", issueWriteRequest(t, mounted, "alice", http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"blocked_by": []string{"PUB-2"}}), http.StatusOK)
	}
	requireCount := func(stage, person string, want int) {
		t.Helper()
		for _, path := range []string{"/api/v1/issues/PUB-2", "/api/v2/issues/PUB-2?include=referenced_by_count"} {
			response := issueWriteRequest(t, mounted, person, http.MethodGet, path, nil)
			requireTaken(t, path, response, http.StatusOK)
			if got := decodeBody[struct {
				Count *int `json:"referenced_by_count"`
			}](t, response).Count; got == nil || *got != want {
				t.Errorf("%s, %s as %s counts %s references, want %d", stage, path, person, jsonOf(got), want)
			}
		}
	}
	requireCount("while public", "bob", 2)
	takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PRIV")
	requireCount("once private", "bob", 1)
	requireCount("once private", "alice", 2)
}

func TestAShortReferenceKeepsATargetItsWriterMayNotSee(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssueWriteProjects(t, database)
	seedIssueWriteRow(t, database, "PRIV-1", "", "triage", "A", nil)
	seedIssueWriteRow(t, database, "PUB-1", "", "triage", "B", nil)
	mounted := newRLSServer(t, database, true, testServerOptions{})
	ask := createSessionAsk(t, mounted.handler, "PRIV-1", "Which way?")
	takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PRIV")
	requireTaken(t, "cite the hidden ask by its short id", issueWriteRequest(t, mounted, "bob", http.MethodPost, "/api/v1/issues/PUB-1/comments",
		map[string]any{"body": "Decided in dispatch://PRIV-1/ask/" + ask[:8] + "."}), http.StatusCreated)
	read := issueWriteRequest(t, mounted, "alice", http.MethodGet, "/api/v1/references?"+url.Values{"to": {"dispatch://PRIV-1/ask/" + ask}}.Encode(), nil)
	requireTaken(t, "read what cites the ask as one who sees it", read, http.StatusOK)
	if edges := decodeBody[model.GraphReferences](t, read).Edges; len(edges) != 1 {
		t.Errorf("the ask is cited by %d texts, want bob's comment: %s", len(edges), read.Body)
	}
}
