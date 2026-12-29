package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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

// A control reads through the owner's pool, which no row policy filters: it counts the hidden citation.
func TestACountOfReferencesIsTheLengthOfItsReadersList(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssueWriteProjects(t, database)
	for key, rank := range map[string]string{"PRIV-1": "A", "PUB-1": "B", "PUB-2": "C"} {
		seedIssueWriteRow(t, database, key, "", "triage", rank, nil)
	}
	mounted := newRLSServer(t, database, true, testServerOptions{})
	asOwner := newRLSServer(t, database, false, testServerOptions{})
	opened := issueWriteRequest(t, mounted, "alice", http.MethodPost, "/api/v1/issues/PUB-2/asks", map[string]any{"question": "Which release ships first?", "asked_of": "bob"})
	requireTaken(t, "open a question", opened, http.StatusCreated)
	ask := decodeBody[writtenRecord](t, opened).ID
	issueRef, askRef := "dispatch://PUB-2", "dispatch://PUB-2/ask/"+ask
	for _, key := range []string{"PRIV-1", "PUB-1"} {
		requireTaken(t, "cite both on "+key, issueWriteRequest(t, mounted, "alice", http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "See " + issueRef + " and " + askRef + "."}), http.StatusCreated)
	}
	type count struct {
		Count *int `json:"referenced_by_count"`
	}
	counts := func(server *rlsServer, person string) map[string]*int {
		t.Helper()
		get := func(path string) *httptest.ResponseRecorder {
			response := issueWriteRequest(t, server, person, http.MethodGet, path, nil)
			requireTaken(t, path+" as "+person, response, http.StatusOK)
			return response
		}
		answered := map[string]*int{
			"the issue read v1": decodeBody[count](t, get("/api/v1/issues/PUB-2")).Count,
			"the issue read v2": decodeBody[count](t, get("/api/v2/issues/PUB-2?include=referenced_by_count")).Count,
			"the question read": decodeBody[struct{ Ask count }](t, get("/api/v1/asks/"+ask)).Ask.Count,
		}
		if person == "bob" {
			answered["the Inbox"] = countsByAskID(decodeBody[[]askBacklinkCount](t, get("/api/v1/inbox")))[ask]
		}
		return answered
	}
	requireCounts := func(stage, person string, want int) {
		t.Helper()
		for _, ref := range []string{issueRef, askRef} {
			path := "/api/v1/references?to=" + url.QueryEscape(ref)
			response := issueWriteRequest(t, mounted, person, http.MethodGet, path, nil)
			requireTaken(t, path, response, http.StatusOK)
			if edges := decodeBody[model.GraphReferences](t, response).Edges; len(edges) != want {
				t.Errorf("%s, %s lists %d references to %s, want %d: %s", stage, person, len(edges), ref, want, jsonOf(edges))
			}
		}
		for read, got := range counts(mounted, person) {
			if got == nil || *got != want {
				t.Errorf("%s, %s as %s counts %s references, want the %d of the list", stage, read, person, jsonOf(got), want)
			}
		}
	}
	requireStages := func(stage string, bob int) {
		t.Helper()
		requireCounts(stage+" and counted live", "bob", bob)
		requireCounts(stage+" and counted live", "alice", 2)
		worker := &refs.KeptCounts{Pool: database.Pool}
		for {
			worked, err := worker.Pass(t.Context())
			if err != nil {
				t.Fatalf("store the counts: %v", err)
			}
			if !worked {
				break
			}
		}
		requireCounts(stage+" with the counts stored", "bob", bob)
		requireCounts(stage+" with the counts stored", "alice", 2)
	}
	requireStages("while public", 2)
	takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PRIV")
	requireStages("once private", 1)
	for read, got := range counts(asOwner, "bob") {
		if got == nil || *got != 2 {
			t.Errorf("control: %s through the owner's pool counts %s references, want the hidden one too, 2", read, jsonOf(got))
		}
	}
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
