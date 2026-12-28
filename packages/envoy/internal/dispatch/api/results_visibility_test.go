package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestResultEventsConcealThePrivateRecordingIssue records and retracts a result on a visible issue and one on a hidden issue, both
// for the visible issue's check, whose log holds all four events. A reader outside finds the hidden issue's two without that issue
// but with the reason of the retraction, and the visible issue's two whole.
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
	reasons := map[string]string{visibleResult: "The visible result was mistaken.", hiddenResult: "The hidden result was mistaken."}
	for id, reason := range reasons {
		retract := rig.asPerson(t, http.MethodPost, "/api/v1/results/"+id+"/retract", map[string]any{"reason": reason})
		requireTaken(t, "retract the result "+id, retract, http.StatusCreated)
	}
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
		for _, event := range decodeBody[[]feedEvent](t, readEvents) {
			if event.Type != "result.recorded" && event.Type != "result.retracted" {
				continue
			}
			var fields struct {
				Result     string  `json:"result_id"`
				Issue      *string `json:"issue"`
				CheckIssue string  `json:"check_issue"`
				Reason     *string `json:"reason"`
			}
			if err := json.Unmarshal(event.Payload, &fields); err != nil {
				t.Fatal(err)
			}
			seen[event.Type+" "+fields.Result] = true
			retraction := event.Type == "result.retracted"
			if fields.CheckIssue != parent {
				t.Errorf("%s names the check's issue %q, want %s: %s", event.Type, fields.CheckIssue, parent, event.Payload)
			}
			if retraction != (fields.Reason != nil) || retraction && *fields.Reason != reasons[fields.Result] {
				t.Errorf("%s for authorized=%t has the wrong reason: %s", event.Type, authorized, event.Payload)
			}
			if fields.Result == hiddenResult && !authorized {
				if bytes.Contains(event.Payload, []byte(`"issue"`)) {
					t.Errorf("%s names the hidden issue to a reader outside: %s", event.Type, event.Payload)
				}
				continue
			}
			if issue := map[string]string{visibleResult: parent, hiddenResult: child}[fields.Result]; fields.Issue == nil || *fields.Issue != issue {
				t.Errorf("%s for authorized=%t does not name %s: %s", event.Type, authorized, issue, event.Payload)
			}
		}
		if len(seen) != 4 {
			t.Errorf("wrong result events for authorized=%t, want two of each result: %s", authorized, readEvents.Body)
		}
	}
}
