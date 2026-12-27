package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestGlobalChildEventsConcealPrivateParent(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{lifetime: t.Context()})
	parent := rig.issue(t, privateTestProject, "Private parent", nil)
	child := rig.issue(t, brokerTestProject, "Public child", map[string]any{"parent": parent})
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	dial := func(t *testing.T, authorized bool) *socketClient {
		t.Helper()
		header := asUser(brokerTestPerson)
		if !authorized {
			header = rig.caller.presenting(t, http.MethodGet, "/ws/live", scopedToken, nil).Header
		}
		return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=private-read-test", header).
			servedBy(rig.database).read()
	}
	after := eventHead(t, rig.database)
	inside, outside := dial(t, true), dial(t, false)
	subscribeEvents(t, inside, "events", nil)
	subscribeEvents(t, outside, "events", nil)
	rig.makePrivate(t)
	requireTaken(t, "read the private parent without access",
		rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+parent, nil), http.StatusNotFound)
	requireTaken(t, "change the public child's status",
		rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "in_progress"}), http.StatusOK)
	const markerTitle = "End of public child events"
	last := rig.issue(t, brokerTestProject, markerTitle, nil)

	assert := func(t *testing.T, events []json.RawMessage, authorized bool) {
		t.Helper()
		for _, raw := range events {
			var event struct {
				Type     string          `json:"type"`
				IssueKey json.RawMessage `json:"issue_key"`
				Project  *string         `json:"project"`
				Payload  struct {
					Child string `json:"child_key"`
					To    string `json:"to"`
				} `json:"payload"`
			}
			if err := json.Unmarshal(raw, &event); err != nil {
				t.Fatal(err)
			}
			if event.Type != "child.status" || event.Payload.Child != child {
				continue
			}
			if event.Payload.To != "in_progress" {
				t.Errorf("visible child status missing: %s", raw)
			}
			if authorized {
				if string(event.IssueKey) != fmt.Sprintf("%q", parent) || event.Project == nil || *event.Project != privateTestProject {
					t.Errorf("authorized reader lost the parent address: %s", raw)
				}
			} else if string(event.IssueKey) != "null" || event.Project == nil || *event.Project != "" || strings.Contains(string(raw), parent) {
				t.Errorf("public child event names its private parent: %s", raw)
			}
			return
		}
		t.Errorf("public child's status event is missing (authorized=%t): %s", authorized, events)
	}
	readSocket := func(t *testing.T, client *socketClient) []json.RawMessage {
		t.Helper()
		var events []json.RawMessage
		for {
			frame, event := nextEvent(t, client, "events")
			if event.IssueKey != nil && *event.IssueKey == last && event.Type == "issue.created" {
				return events
			}
			events = append(events, frame.Event)
		}
	}
	t.Run("live", func(t *testing.T) {
		assert(t, readSocket(t, inside), true)
		assert(t, readSocket(t, outside), false)
	})
	t.Run("replay", func(t *testing.T) {
		for _, authorized := range []bool{true, false} {
			client := dial(t, authorized)
			if start := subscribeEventsStart(t, client, "events", &after); !start.ReplayComplete {
				t.Fatalf("resume skipped the backlog: %+v", start)
			}
			assert(t, readSocket(t, client), authorized)
		}
	})
	for _, base := range []string{"/api/v1/events/log", "/api/v2/events"} {
		t.Run(base, func(t *testing.T) {
			path := fmt.Sprintf("%s?after=%d", base, after)
			for _, authorized := range []bool{true, false} {
				body := awaitHorizonRead(t, rig.database, path, func() string {
					var response *httptest.ResponseRecorder
					if authorized {
						response = rig.asPerson(t, http.MethodGet, path, nil)
					} else {
						response = rig.send(t, scopedToken, http.MethodGet, path, nil)
					}
					requireTaken(t, path, response, http.StatusOK)
					return response.Body.String()
				}, func(body string) bool { return strings.Contains(body, markerTitle) }, func(body string) string { return body })
				var events []json.RawMessage
				var err error
				if base == "/api/v2/events" {
					var page struct{ Items []json.RawMessage }
					err = json.Unmarshal([]byte(body), &page)
					events = page.Items
				} else {
					err = json.Unmarshal([]byte(body), &events)
				}
				if err != nil {
					t.Fatal(err)
				}
				assert(t, events, authorized)
			}
		})
	}
}

func TestChildRemovalReplaysAndRereadsAfterAccessChanges(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{lifetime: t.Context()})
	root := rig.issue(t, brokerTestProject, "Visible ancestor", nil)
	middle := rig.issue(t, privateTestProject, "Private ancestor", map[string]any{"parent": root})
	parent := rig.issue(t, brokerTestProject, "Visible parent", map[string]any{"parent": middle})
	child := rig.issue(t, brokerTestProject, "Departing child", map[string]any{"parent": parent})
	after := eventHead(t, rig.database)
	requireTaken(t, "unlink the child", rig.asPerson(t, http.MethodPatch, "/api/v2/issues/"+child,
		map[string]any{"parent": nil}), http.StatusOK)
	rows, err := rig.served.readEventsAfterIDOnLog(t.Context(), model.Actor{}, 0, time.Time{}, eventHead(t, rig.database), maxEventReplay)
	if err != nil {
		t.Fatal(err)
	}
	var frames []queuedLiveEvent
	for _, event := range rows {
		if event.ID <= after || event.Type != "child.removed" {
			continue
		}
		encoded, err := encodeLiveEvent(event)
		if err != nil {
			t.Fatal(err)
		}
		frames = append(frames, liveEventFrameAt("events", relayedEvent{Event: event, Encoded: encoded}, nil))
	}
	if len(frames) != 1 || !strings.Contains(string(frames[0].wire.Event), middle) {
		t.Fatalf("expected one queued removal naming %s before revocation, got %+v", middle, frames)
	}
	rig.makePrivate(t)
	requireTaken(t, "read the ancestor after revocation",
		rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+middle, nil), http.StatusNotFound)
	check := func(t *testing.T, frame LiveEventFrame) {
		t.Helper()
		var event struct {
			IssueKey string `json:"issue_key"`
			Payload  struct {
				Child     string   `json:"child_key"`
				Ancestors []string `json:"ancestors"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(frame.Event, &event); err != nil {
			t.Fatal(err)
		}
		if event.IssueKey != parent || event.Payload.Child != child || len(event.Payload.Ancestors) != 1 ||
			event.Payload.Ancestors[0] != root || strings.Contains(string(frame.Event), middle) {
			t.Fatalf("removal must name parent %s, child %s and only ancestor %s: %s", parent, child, root, frame.Event)
		}
	}
	t.Run("replay", func(t *testing.T) {
		server := httptest.NewServer(rig.handler)
		testcleanup.Add(t, server.Close)
		header := rig.caller.presenting(t, http.MethodGet, "/ws/live", scopedToken, nil).Header
		client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=private-read-test", header).
			servedBy(rig.database).read()
		if start := subscribeEventsStart(t, client, "events", &after); !start.ReplayComplete {
			t.Fatalf("resume skipped the removal: %+v", start)
		}
		frame, _ := eventOfType(t, client, "events", "child.removed")
		check(t, frame)
	})
	t.Run("reread", func(t *testing.T) {
		delivery := socketEventDelivery{
			server: rig.served,
			ctx:    withHeldViewer(t.Context(), model.Viewer{Sees: []string{brokerTestProject}}),
		}
		if err := delivery.rereadDiscarded(after, frames); err != nil {
			t.Fatal(err)
		}
		check(t, frames[0].wire)
	})
}

func TestLiveProjectionReadsGrantsBeforeALowerEventIDArrives(t *testing.T) {
	t.Parallel()
	held := clocktest.Held()
	rig := newPrivateProjectRig(t, testServerOptions{lifetime: t.Context(), clock: held, liveSocketClock: held})
	parent := rig.issue(t, privateTestProject, "Parent whose project closes", nil)
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	header := rig.caller.presenting(t, http.MethodGet, "/ws/live", scopedToken, nil).Header
	client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=private-read-test", header).
		servedBy(rig.database).read()
	subscribeEvents(t, client, "events", nil)
	child := rig.issue(t, brokerTestProject, "Visible child", map[string]any{"parent": parent})
	_, warm := eventOfType(t, client, "events", "issue.created")
	if warm.IssueKey == nil || *warm.IssueKey != child || !strings.Contains(string(warm.Payload), parent) {
		t.Fatalf("the reader did not first receive the child's public parent: %+v %s", warm, warm.Payload)
	}

	ctx := t.Context()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	queued, err := rig.deps.Events.Append(ctx, tx, issueOwner(child).event("issue.updated",
		model.Actor{Kind: "user", ID: brokerTestPerson}, map[string]any{"key": child, "parent": parent}))
	if err != nil {
		t.Fatal(err)
	}
	rig.makePrivate(t)
	if high := eventHead(t, rig.database); high <= queued.ID {
		t.Fatalf("the access change id %d must commit ahead of the lower id %d", high, queued.ID)
	}
	requireTaken(t, "read the parent after its project closes",
		rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+parent, nil), http.StatusNotFound)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for {
		_, event := nextEvent(t, client, "events")
		if event.ID < queued.ID {
			continue
		}
		if event.ID != queued.ID || event.IssueKey == nil || *event.IssueKey != child {
			t.Fatalf("the visible queued event %d was lost before the access-change event: %+v", queued.ID, event)
		}
		if strings.Contains(string(event.Payload), parent) {
			t.Errorf("queued event %d named the parent after revocation: %s", event.ID, event.Payload)
		}
		break
	}
}
