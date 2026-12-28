package api

import (
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestPersonalContentReadsAndMarksUseCurrentSourceProtection(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, "bob@example.com", "full", "")
	type content struct{ issue, ask, thread, marker string }
	makeContent := func(project, marker string) content {
		t.Helper()
		issue := rig.issue(t, project, marker+" issue", nil)
		ask := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": marker + " question?"}))
		answered := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{"text": marker + " answer.", "expected_edited_at": nil}, "bob@example.com")
		requireTaken(t, "answer the question", answered, http.StatusOK)
		var event int64
		if err := rig.database.Pool.QueryRow(t.Context(), `select id from events where type = 'ask.answered' and payload->>'id' = $1 order by id desc limit 1`, ask).Scan(&event); err != nil {
			t.Fatal(err)
		}
		agreed := dispatchRequest(t, rig.handler, http.MethodPut, "/api/v1/asks/"+ask+"/agreement", map[string]any{"answer_event_id": event, "agreed": true}, "bob@example.com")
		requireTaken(t, "mark the answer agreed", agreed, http.StatusOK)
		thread := createdID(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": marker + " thread."}, "bob@example.com"))
		createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": marker + " reply.", "reply_to": thread}))
		createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": marker + " open question?", "asked_of": "bob@example.com"}))
		document := createProjectDocument(t, rig.handler, project, marker+" review document", "# Review\n")
		reviewed := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/reviews", map[string]any{"state": "changes_requested", "reason": marker + " review."}, "bob@example.com")
		requireTaken(t, "record the document review", reviewed, http.StatusCreated)
		return content{issue: issue, ask: ask, thread: thread, marker: marker}
	}
	visible := makeContent(brokerTestProject, "Visible personal content")
	hidden := makeContent(privateTestProject, "Hidden personal content")
	rig.makePrivate(t)
	seedMember(t, rig.database, rig.deps, "bob@example.com", "restricted", brokerTestProject)
	for _, route := range []struct{ path, visible string }{
		{"/api/v1/me/answers", visible.marker},
		{"/api/v2/me/answers", visible.marker},
		{"/api/v1/me/agreements", visible.ask},
		{"/api/v1/me/reviews", visible.marker},
		{"/api/v1/me/replies?state=inbox", visible.thread},
		{"/api/v2/me/threads?state=inbox", visible.thread},
		{"/api/v1/inbox?assignee=me", visible.marker},
	} {
		read := dispatchRequest(t, rig.handler, http.MethodGet, route.path, nil, "bob@example.com")
		requireTaken(t, "the limited participant reads "+route.path, read, http.StatusOK)
		if !strings.Contains(read.Body.String(), route.visible) {
			t.Fatalf("%s lost visible content: %s", route.path, read.Body)
		}
		for _, secret := range []string{hidden.marker, hidden.ask, hidden.thread, hidden.issue} {
			if strings.Contains(read.Body.String(), secret) {
				t.Errorf("%s disclosed hidden content %q: %s", route.path, secret, read.Body)
			}
		}
	}
	before := threadStates(t, rig.database, "bob@example.com", []string{hidden.thread})
	through := time.Now().UTC().Format(time.RFC3339Nano)
	for _, thread := range []string{hidden.thread, missingResult} {
		read := dispatchRequest(t, rig.handler, http.MethodPut, "/api/v1/me/threads/"+thread+"/read", map[string]any{"read_through": through}, "bob@example.com")
		requireTaken(t, "hidden and missing thread reads are no-ops", read, http.StatusNoContent)
		dismissed := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/me/inbox/dismiss", map[string]any{"threads": []string{"reply:" + thread}, "seen_replies": map[string]any{"reply:" + thread: map[string]any{"version": 0}}}, "bob@example.com")
		requireTaken(t, "hidden and missing thread dismissals are no-ops", dismissed, http.StatusOK)
		if got := decodeBody[struct {
			Dismissed int `json:"dismissed"`
		}](t, dismissed).Dismissed; got != 0 {
			t.Fatalf("dismissed %d hidden or missing threads", got)
		}
	}
	read := dispatchRequest(t, rig.handler, http.MethodPut, "/api/v1/me/threads/"+visible.thread+"/read", map[string]any{"read_through": through}, "bob@example.com")
	requireTaken(t, "the limited participant marks the visible thread read", read, http.StatusNoContent)
	if _, unread := threadMark(t, rig.database, "bob@example.com", visible.thread); unread {
		t.Fatal("the visible thread stayed unread")
	}
	for _, route := range []struct {
		path, field string
		typed       bool
	}{
		{"/api/v1/me/inbox/read", "read_through", false},
		{"/api/v1/me/inbox/read-by-type", "read_through", true},
		{"/api/v1/me/inbox/dismiss", "dismiss_through", false},
		{"/api/v1/me/inbox/dismiss-by-type", "dismiss_through", true},
	} {
		body := map[string]any{route.field: through}
		if route.typed {
			body["type"] = []string{"comment"}
		}
		marked := dispatchRequest(t, rig.handler, http.MethodPost, route.path, body, "bob@example.com")
		requireTaken(t, "the limited participant uses "+route.path, marked, http.StatusOK)
	}
	if after := threadStates(t, rig.database, "bob@example.com", []string{hidden.thread}); !reflect.DeepEqual(before, after) {
		t.Fatalf("personal marks changed the hidden thread: before=%+v after=%+v", before, after)
	}
	listed := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/me/replies?state=dismissed", nil, "bob@example.com")
	requireTaken(t, "read the limited participant's dismissed threads", listed, http.StatusOK)
	if !strings.Contains(listed.Body.String(), visible.thread) || strings.Contains(listed.Body.String(), hidden.thread) {
		t.Fatalf("dismissed threads lost source protection: %s", listed.Body)
	}
}
