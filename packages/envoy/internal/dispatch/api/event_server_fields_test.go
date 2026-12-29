package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestEventAnswersCutServerFieldsAfterTheStoredEventIsRead(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	issue := createPlainIssue(t, rig.handler, "PUB")
	document := uploadDocument(t, rig.handler, "/api/v1/issues/"+issue, "proof.md", "Visible document").Artifact
	since := eventHead(t, rig.database)
	live := rig.dial(t, withBearer("agent-token"))
	subscribeEvents(t, live, "live", &since)
	const payload = `{"title":"Visible title","references_changed":[{"kind":"issue","id":"PUB-2","project":"PUB"}],"references_changed_truncated_projects":{"issue":{"PUB":101}},"result_sources":[{"project":"PUB","role":"tester"}],"event_projects":["PUB"]}`
	appendEvent := func(event model.Event) model.Event {
		t.Helper()
		tx, err := rig.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		written, err := rig.served.deps.Events.Append(t.Context(), tx, event)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		return written
	}
	issueEvent := appendEvent(model.Event{IssueKey: &issue, Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: json.RawMessage(payload)})
	artifactEvent := appendEvent(model.Event{ArtifactID: &document.ID, Type: "artifact.updated", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: json.RawMessage(payload)})
	assertCut := func(where string, payload json.RawMessage) {
		t.Helper()
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(payload, &fields); err != nil {
			t.Fatalf("%s payload: %v: %s", where, err, payload)
		}
		for _, field := range []string{"references_changed_truncated_projects", "result_sources", "event_projects"} {
			if _, held := fields[field]; held {
				t.Errorf("%s exposed %s: %s", where, field, payload)
			}
		}
		if bytes.Contains(fields["references_changed"], []byte(`"project"`)) || string(fields["title"]) != `"Visible title"` || !bytes.Contains(fields["references_changed"], []byte("PUB-2")) {
			t.Errorf("%s did not cut only server fields: %s", where, payload)
		}
	}
	for _, written := range []model.Event{issueEvent, artifactEvent} {
		_, got := nextEvent(t, live, "live")
		if got.ID != written.ID {
			t.Fatalf("live event %d, want %d", got.ID, written.ID)
		}
		assertCut("live", got.Payload)
	}
	replay := rig.dial(t, withBearer("agent-token"))
	subscribeEvents(t, replay, "replay", &since)
	for _, written := range []model.Event{issueEvent, artifactEvent} {
		_, got := nextEvent(t, replay, "replay")
		if got.ID != written.ID {
			t.Fatalf("replayed event %d, want %d", got.ID, written.ID)
		}
		assertCut("replay", got.Payload)
	}
	for _, path := range []string{
		"/api/v1/issues/" + issue + "/events?ids=" + strconv.FormatInt(issueEvent.ID, 10),
		"/api/v1/artifacts/" + document.ID + "/events",
		"/api/v1/events/log?after=" + strconv.FormatInt(since, 10),
		"/api/v2/issues/" + issue + "/events",
		"/api/v2/artifacts/" + document.ID + "/events",
		"/api/v2/events?after=" + strconv.FormatInt(since, 10),
	} {
		response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, response.Code, response.Body)
		}
		var rows []feedEvent
		if bytes.HasPrefix(response.Body.Bytes(), []byte("[")) {
			rows = decodeBody[[]feedEvent](t, response)
		} else {
			rows = decodeBody[struct {
				Items []feedEvent `json:"items"`
			}](t, response).Items
		}
		seen := false
		for _, row := range rows {
			if row.ID == issueEvent.ID || row.ID == artifactEvent.ID {
				seen = true
				assertCut(path, row.Payload)
			}
		}
		if !seen {
			t.Errorf("%s returned neither fixture event: %s", path, response.Body)
		}
	}
	for _, written := range []model.Event{issueEvent, artifactEvent} {
		var stored json.RawMessage
		if err := rig.database.Pool.QueryRow(t.Context(), `select payload from events where id = $1`, written.ID).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		internal, err := rig.served.readEventRows(t.Context(), model.Actor{Kind: "user", ID: "alice"}, eventSelect+` where e.id = $1`, written.ID)
		if err != nil || len(internal) != 1 {
			t.Fatalf("raw auth/projection input: %v, %v", internal, err)
		}
		for _, held := range []json.RawMessage{stored, internal[0].Payload.(json.RawMessage)} {
			for _, field := range []string{"project", "references_changed_truncated_projects", "result_sources", "event_projects"} {
				if !bytes.Contains(held, []byte(`"`+field+`"`)) {
					t.Errorf("the stored/auth/projection input lost %s: %s", field, held)
				}
			}
		}
	}
}

func TestAnEventWithoutServerFieldsKeepsItsPayloadBytes(t *testing.T) {
	t.Parallel()
	const payload = `{ "title" : "Public title", "references_changed" : [{"kind":"issue","id":"PUB-2"}] }`
	event := liveFixtureEvent()
	event.Payload = json.RawMessage(payload)
	shown, err := eventAnswerPayload(event)
	if err != nil || !bytes.Equal(shown.(json.RawMessage), []byte(payload)) || string(event.Payload.(json.RawMessage)) != payload {
		t.Fatalf("a public payload changed: %s, %v", shown, err)
	}
	bad := event
	bad.Payload = json.RawMessage(`{"references_changed":[7]}`)
	if _, err := encodeLiveEvent(bad); err == nil {
		t.Fatal("a malformed reference entry was sent as a live event")
	}
}
