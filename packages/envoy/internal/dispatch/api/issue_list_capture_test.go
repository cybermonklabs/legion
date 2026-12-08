package api

//ci:reads packages/contracts/fixtures/dispatch-issue-list-api-capture.json TestTheIssueListCaptureIsWhatTheHandlersAnswer

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

const issueListCaptureCommand = "cd packages/envoy && DISPATCH_TEST_DATABASE_URL=\"$LEGION_TEST_PG_DSN\" go test -count=1 -timeout 20m -run '^TestTheIssueListCaptureIsWhatTheHandlersAnswer$' ./internal/dispatch/api -update"

var issueListCapturePath = filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "dispatch-issue-list-api-capture.json")

type issueListCaptureRequest struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Body   any    `json:"body,omitempty"`
}

type issueListCapture struct {
	Provenance struct {
		Command  string                    `json:"command"`
		Driver   string                    `json:"driver"`
		Login    string                    `json:"login"`
		Requests []issueListCaptureRequest `json:"requests"`
		Source   string                    `json:"source"`
	} `json:"provenance"`
	Events map[string]json.RawMessage `json:"events"`
}

// TestTheIssueListCaptureIsWhatTheHandlersAnswer keeps the decoder samples reproducible through
// production handlers, including a child comment's ancestry and the pending priority/unlink
// samples. Earlier event bytes must survive later membership edits unchanged.
// Negative control: dropping parent or ancestors in QueueAppend changes the captured member;
// reconstructing snapshots on read changes the earlier events after the later edits.
func TestTheIssueListCaptureIsWhatTheHandlersAnswer(t *testing.T) {
	t.Parallel()
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{})
	const login = "octocat@example.com"
	capture := issueListCapture{Events: map[string]json.RawMessage{}}
	capture.Provenance.Command = issueListCaptureCommand
	capture.Provenance.Driver = "Committed api/issue_list_capture_test.go drives newRegisteredTestServer and dispatchRequest through the production handlers on a disposable test database."
	capture.Provenance.Login = login
	capture.Provenance.Source = "Complete events from GET /api/v1/issues/{key}/events. Numeric event ids, UUIDs and timestamps are normalized; no membership field is reconstructed. Earlier samples are re-read byte-for-byte after later edits."
	call := func(method, path string, body any) []byte {
		t.Helper()
		capture.Provenance.Requests = append(capture.Provenance.Requests, issueListCaptureRequest{method, path, body})
		response := dispatchRequest(t, handler, method, path, body, login)
		if response.Code < 200 || response.Code >= 300 {
			t.Fatalf("%s %s: status=%d body=%s", method, path, response.Code, response.Body.String())
		}
		return slices.Clone(response.Body.Bytes())
	}
	read := func(key string) []json.RawMessage {
		t.Helper()
		var events []json.RawMessage
		if err := json.Unmarshal(call(http.MethodGet, "/api/v1/issues/"+key+"/events", nil), &events); err != nil {
			t.Fatal(err)
		}
		return events
	}
	find := func(events []json.RawMessage, kind, body string) json.RawMessage {
		t.Helper()
		for _, raw := range events {
			var event struct {
				Type    string `json:"type"`
				Payload struct {
					Body     string   `json:"body"`
					Changed  []string `json:"changed"`
					Priority *int     `json:"priority"`
				} `json:"payload"`
			}
			if err := json.Unmarshal(raw, &event); err != nil {
				t.Fatal(err)
			}
			if event.Type == kind && ((body != "" && event.Payload.Body == body) ||
				(body == "" && slices.Contains(event.Payload.Changed, "priority") && event.Payload.Priority != nil && *event.Payload.Priority == 0)) {
				return raw
			}
		}
		t.Fatalf("no %s event with body %q in %s", kind, body, events)
		return nil
	}
	call(http.MethodPost, "/api/v1/projects", map[string]any{"key": "CAP", "name": "Event decoder capture"})
	call(http.MethodPost, "/api/v1/issues", map[string]any{"labels": []string{"ui"}, "priority": 1, "project": "CAP", "title": "Capture numeric then unknown priority"})
	call(http.MethodPatch, "/api/v1/issues/CAP-1", map[string]any{"status": "todo"})
	const numericBody = "Known numeric priority before later membership changes."
	call(http.MethodPost, "/api/v1/issues/CAP-1/comments", map[string]any{"body": numericBody})
	capture.Events["numeric"] = find(read("CAP-1"), "comment.created", numericBody)
	call(http.MethodPatch, "/api/v1/issues/CAP-1", map[string]any{"priority": 0, "status": "in_progress"})
	capture.Events["priority_write"] = find(read("CAP-1"), "issue.updated", "")
	call(http.MethodPatch, "/api/v1/issues/CAP-1", map[string]any{"assignee": nil, "labels": []string{}, "priority": nil, "status": "triage"})
	const nullableBody = "Known null priority and assignee after the priority transaction committed."
	call(http.MethodPost, "/api/v1/issues/CAP-1/comments", map[string]any{"body": nullableBody})
	capture.Events["nullable"] = find(read("CAP-1"), "comment.created", nullableBody)
	call(http.MethodPost, "/api/v1/issues", map[string]any{"priority": 1, "project": "CAP", "title": "Parent of the real unlink helper comment"})
	call(http.MethodPatch, "/api/v1/issues/CAP-2", map[string]any{"status": "todo"})
	call(http.MethodPost, "/api/v1/issues", map[string]any{"labels": []string{"ui"}, "parent": "CAP-2", "project": "CAP", "title": "Child removed by status change"})
	call(http.MethodPatch, "/api/v1/issues/CAP-3", map[string]any{"assignee": nil, "status": "todo"})
	call(http.MethodPost, "/api/v1/issues/CAP-2/status-change", map[string]any{"status": "done", "unlink_children": true})
	const unlinkBody = "Dispatch removed this issue from CAP-2, because octocat@example.com's status change of CAP-2 passed `unlink_children`. Dispatch keeps a parent's status in line with its children's: a parent is done only when each child is done, and while a child is in work its parent is in work too."
	capture.Events["unlink_comment"] = find(read("CAP-3"), "comment.created", unlinkBody)
	later := read("CAP-1")
	for _, sample := range []struct{ name, kind, body string }{{"numeric", "comment.created", numericBody}, {"priority_write", "issue.updated", ""}, {"nullable", "comment.created", nullableBody}} {
		if got := find(later, sample.kind, sample.body); !bytes.Equal(got, capture.Events[sample.name]) {
			t.Fatalf("later edits changed %s's stored event\nbefore: %s\nafter: %s", sample.name, capture.Events[sample.name], got)
		}
	}
	call(http.MethodPost, "/api/v1/issues", map[string]any{"parent": "CAP-1", "project": "CAP", "title": "Child with stored ancestry"})
	call(http.MethodPatch, "/api/v1/issues/CAP-4", map[string]any{"assignee": nil, "status": "todo"})
	const childBody = "The stored chain is nearest first."
	call(http.MethodPost, "/api/v1/issues/CAP-4/comments", map[string]any{"body": childBody})
	capture.Events["child"] = find(read("CAP-4"), "comment.created", childBody)

	got := normalizedIssueListCapture(t, capture)
	if *updateFixtures {
		if err := os.WriteFile(issueListCapturePath, got, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s", issueListCapturePath)
		return
	}
	fixture, err := os.ReadFile(issueListCapturePath)
	if err != nil {
		t.Fatalf("read capture (%s writes it): %v", issueListCaptureCommand, err)
	}
	var held issueListCapture
	if err := json.Unmarshal(fixture, &held); err != nil {
		t.Fatal(err)
	}
	if want := normalizedIssueListCapture(t, held); !bytes.Equal(got, want) {
		t.Fatalf("capture differs from production handler answers; rewrite with %s\nwant: %s\ngot: %s", issueListCaptureCommand, want, got)
	}
}

// normalizedIssueListCapture uses the package's UUID/time normalizer after canonicalizing raw
// events. Event ids are normalized independently, since the template and background writes can
// consume ids before the scenario starts. Sequences and every nonvarying event field stay intact.
func normalizedIssueListCapture(t *testing.T, capture issueListCapture) []byte {
	t.Helper()
	events := make(map[string]json.RawMessage, len(capture.Events))
	for name, raw := range capture.Events {
		var event map[string]any
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatal(err)
		}
		event["id"] = 1
		encoded, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		events[name] = encoded
	}
	capture.Events = events
	encoded, err := json.MarshalIndent(capture, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return normalizeAskReplyFixture(append(encoded, '\n'))
}
