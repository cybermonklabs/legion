package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestResultEventsConcealThePrivateRecordingIssue(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, brokerTestProject, "Visible issue with verification", nil)
	child := rig.issue(t, privateTestProject, "Private recording issue", map[string]any{"parent": parent})
	uploadDocument(t, rig.handler, "/api/v1/issues/"+parent, "verification.md", siblingChecks)
	record := func(issue string) string {
		t.Helper()
		body := resultBody("k1", "pass", headCommit, nil)
		delete(body, "role")
		response := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/results", body)
		requireTaken(t, "record a result against the visible issue's check", response, http.StatusCreated)
		id := decodeBody[recordedResult](t, response).Result.ID
		if id == "" {
			t.Fatalf("result has no ID: %s", response.Body)
		}
		return id
	}
	visibleResult, hiddenResult := record(parent), record(child)
	retract := rig.asPerson(t, http.MethodPost, "/api/v1/results/"+hiddenResult+"/retract", map[string]any{"reason": "The reported result was mistaken."})
	requireTaken(t, "retract the child's result", retract, http.StatusCreated)
	rig.makePrivate(t)
	for _, authorized := range []bool{true, false} {
		read := func(path string) *httptest.ResponseRecorder {
			t.Helper()
			var response *httptest.ResponseRecorder
			if authorized {
				response = rig.asPerson(t, http.MethodGet, path, nil)
			} else {
				response = rig.send(t, scopedToken, http.MethodGet, path, nil)
			}
			requireTaken(t, path, response, http.StatusOK)
			return response
		}
		readEvents := read("/api/v1/issues/" + parent + "/events")
		seen := map[string]bool{}
		seenVisible := false
		for _, event := range decodeBody[[]feedEvent](t, readEvents) {
			if event.Type != "result.recorded" && event.Type != "result.retracted" {
				continue
			}
			var fields struct {
				Result     string  `json:"result_id"`
				Issue      *string `json:"issue"`
				CheckIssue string  `json:"check_issue"`
			}
			if err := json.Unmarshal(event.Payload, &fields); err != nil {
				t.Fatal(err)
			}
			if fields.Result == visibleResult {
				seenVisible = true
				if fields.Issue == nil || *fields.Issue != parent {
					t.Errorf("visible result's issue is missing: %s", event.Payload)
				}
			}
			if fields.Result == hiddenResult {
				seen[event.Type] = true
				if fields.CheckIssue != parent || authorized && (fields.Issue == nil || *fields.Issue != child) ||
					!authorized && (fields.Issue != nil || bytes.Contains(event.Payload, []byte(`"issue"`))) {
					t.Errorf("%s for authorized=%t: %s", event.Type, authorized, event.Payload)
				}
			}
		}
		if !seenVisible || !seen["result.recorded"] || !seen["result.retracted"] {
			t.Errorf("wrong result events for authorized=%t: %s", authorized, readEvents.Body)
		}
	}
}
