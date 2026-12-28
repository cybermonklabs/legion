package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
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

func TestSocketChildEventsRespectTheChildsProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{lifetime: t.Context()})
	parent := rig.issue(t, brokerTestProject, "Visible parent", nil)
	hidden := rig.issue(t, privateTestProject, "Hidden child", nil)
	allowed := rig.issue(t, brokerTestProject, "Visible child", nil)
	rig.makePrivate(t)
	requireTaken(t, "read the visible parent with the scoped login",
		rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+parent, nil), http.StatusOK)
	requireTaken(t, "read the hidden child with the scoped login",
		rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+hidden, nil), http.StatusNotFound)

	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	dial := func(t *testing.T) *socketClient {
		t.Helper()
		header := rig.caller.presenting(t, http.MethodGet, "/ws/live", scopedToken, nil).Header
		return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=private-read-test", header).
			servedBy(rig.database).read()
	}
	live := dial(t)
	after := subscribeEvents(t, live, "events", nil)
	for _, child := range []string{hidden, allowed} {
		for _, write := range []struct {
			action string
			fields map[string]any
		}{
			{"link", map[string]any{"parent": parent}},
			{"change status of", map[string]any{"status": "in_progress"}},
			{"unlink", map[string]any{"parent": nil}},
		} {
			requireTaken(t, write.action+" "+child,
				rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+child, write.fields), http.StatusOK)
		}
	}
	records, err := rig.served.readEventRows(withHeldViewer(t.Context(), *model.ServerViewer), model.Actor{}, eventSelect+`
		where e.issue_key = $1 and e.type in ('child.added', 'child.status', 'child.removed') and e.id > $2
		order by e.id
	`, parent, after)
	kinds := []string{"child.added", "child.status", "child.removed"}
	if err != nil || len(records) != 2*len(kinds) {
		t.Fatalf("fixture must write %d child events on %s after %d: got %d, err %v", 2*len(kinds), parent, after, len(records), err)
	}
	requireChild := func(t *testing.T, kind string, payload json.RawMessage, want string) {
		t.Helper()
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(payload, &fields); err != nil || string(fields["child_key"]) != fmt.Sprintf("%q", want) {
			t.Fatalf("%s payload = %s, want child_key %q (decode error: %v)", kind, payload, want, err)
		}
	}
	hiddenEvents, allowedEvents := records[:len(kinds)], records[len(kinds):]
	hiddenByID := make(map[int64]model.Event, len(kinds))
	for i, kind := range kinds {
		if hiddenEvents[i].Type != kind || allowedEvents[i].Type != kind {
			t.Fatalf("fixture did not write %s for both children: %s, %s", kind, hiddenEvents[i].Type, allowedEvents[i].Type)
		}
		requireChild(t, kind, hiddenEvents[i].Payload.(json.RawMessage), hidden)
		requireChild(t, kind, allowedEvents[i].Payload.(json.RawMessage), allowed)
		hiddenByID[hiddenEvents[i].ID] = hiddenEvents[i]
	}
	markerID := allowedEvents[len(allowedEvents)-1].ID
	hiddenKey := fmt.Sprintf("%q", hidden)

	readThroughMarker := func(t *testing.T, client *socketClient) ([]feedEvent, []LiveEventFrame) {
		t.Helper()
		var leaked []feedEvent
		var visible []LiveEventFrame
		for _, want := range allowedEvents {
			for {
				frame, event := nextEvent(t, client, "events")
				_, knownHidden := hiddenByID[event.ID]
				if knownHidden || slices.Contains(kinds, event.Type) && strings.Contains(string(frame.Event), hiddenKey) {
					leaked = append(leaked, event)
				}
				if event.ID < want.ID {
					continue
				}
				if event.ID != want.ID || event.Type != want.Type || event.IssueKey == nil || *event.IssueKey != parent {
					t.Fatalf("expected the visible %s marker %d on %s, got %s", want.Type, want.ID, parent, frame.Event)
				}
				requireChild(t, want.Type, event.Payload, allowed)
				visible = append(visible, frame)
				break
			}
		}
		return leaked, visible
	}
	requireHidden := func(t *testing.T, leaked []feedEvent) {
		t.Helper()
		for _, event := range leaked {
			t.Errorf("delivered hidden %s event %d for %s before visible marker %d: %s", event.Type, event.ID, hidden, markerID, event.Payload)
		}
	}
	liveLeak, visibleFrames := readThroughMarker(t, live)
	_ = live.conn.Close()
	t.Run("live", func(t *testing.T) {
		requireHidden(t, liveLeak)
	})
	t.Run("replay", func(t *testing.T) {
		client := dial(t)
		if start := subscribeEventsStart(t, client, "events", &after); !start.ReplayComplete || start.Since != fmt.Sprint(after) {
			t.Fatalf("resume did not replay from %d: %+v", after, start)
		}
		replayLeak, _ := readThroughMarker(t, client)
		requireHidden(t, replayLeak)
	})
	t.Run("reread", func(t *testing.T) {
		var frames []queuedLiveEvent
		for _, event := range records {
			encoded, err := encodeLiveEvent(event)
			if err != nil {
				t.Fatal(err)
			}
			frames = append(frames, liveEventFrameAt("events", relayedEvent{Event: event, Encoded: encoded}, nil))
		}
		delivery := socketEventDelivery{
			server: rig.served,
			ctx:    withHeldViewer(t.Context(), model.Viewer{Sees: []string{brokerTestProject}}),
		}
		if err := delivery.rereadDiscarded(after, frames); err != nil {
			t.Fatal(err)
		}
		for i, kind := range kinds {
			if got, want := frames[i+len(kinds)].wire, visibleFrames[i]; got.ID != want.ID || string(got.Event) != string(want.Event) {
				t.Errorf("reread changed the visible %s marker %s: %+v", kind, want.ID, got)
			}
			if frames[i].wire.Event != nil {
				t.Errorf("reread retained hidden %s event %d for %s: %s", kind, hiddenEvents[i].ID, hidden, frames[i].wire.Event)
			}
		}
	})
}

func TestSignedChildRemovalMarksAnEmptyVisibleAncestorList(t *testing.T) {
	t.Parallel()
	for _, hiddenAncestor := range []bool{false, true} {
		name := "root"
		if hiddenAncestor {
			name = "all ancestors hidden"
		}
		t.Run(name, func(t *testing.T) {
			rig := newPrivateProjectRig(t, testServerOptions{lifetime: t.Context()})
			fields := map[string]any{}
			if hiddenAncestor {
				ancestor := rig.issue(t, privateTestProject, "Private ancestor", nil)
				fields["parent"] = ancestor
				rig.makePrivate(t)
				requireTaken(t, "read private ancestor as the scoped viewer",
					rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+ancestor, nil), http.StatusNotFound)
			}
			parent := rig.issue(t, brokerTestProject, "Former parent", fields)
			child := rig.issue(t, brokerTestProject, "Departing child", map[string]any{"parent": parent})
			requireTaken(t, "read former parent as the scoped viewer",
				rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+parent, nil), http.StatusOK)
			server := httptest.NewServer(rig.handler)
			testcleanup.Add(t, server.Close)
			header := rig.caller.presenting(t, http.MethodGet, "/ws/live", scopedToken, nil).Header
			client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=private-read-test", header).
				servedBy(rig.database).read()
			after := eventHead(t, rig.database)
			if start := subscribeEventsStart(t, client, "events", &after); !start.ReplayComplete {
				t.Fatalf("socket did not resume from before the removal: %+v", start)
			}

			requireTaken(t, "unlink the child", rig.asPerson(t, http.MethodPatch, "/api/v2/issues/"+child,
				map[string]any{"parent": nil}), http.StatusOK)
			frame, _ := eventOfType(t, client, "events", "child.removed")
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
			if event.IssueKey != parent || event.Payload.Child != child ||
				event.Payload.Ancestors == nil || len(event.Payload.Ancestors) != 0 {
				t.Fatalf("removal must name parent %s, child %s and an explicit empty ancestor list: %s", parent, child, frame.Event)
			}

			history := rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+parent+"/events", nil)
			requireTaken(t, "read former parent's event history", history, http.StatusOK)
			var removals []string
			for _, entry := range decodeBody[[]struct {
				Type    string          `json:"type"`
				Payload json.RawMessage `json:"payload"`
			}](t, history) {
				if entry.Type == "child.removed" {
					removals = append(removals, string(entry.Payload))
				}
			}
			if want := fmt.Sprintf(`{"child_key":%q}`, child); !slices.Equal(removals, []string{want}) {
				t.Fatalf("removal history payloads = %s, want only %s", removals, want)
			}
		})
	}
}

func TestLiveRemovalLeavesMalformedPayloadAsStored(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, brokerTestProject, "Former parent", nil)
	var id int64
	var stored string
	err := rig.database.Pool.QueryRow(t.Context(), `
		insert into events (issue_key, seq, type, actor, payload, notify)
		select key, last_seq + 1, 'child.removed', '{"kind":"user","id":"alice"}',
		       '{"child_key":"not-an-issue","scaled":1.00}', false
		from issues where key = $1
		returning id, payload::text
	`, parent).Scan(&id, &stored)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := rig.served.readEventsAfterIDOnLog(t.Context(), model.Actor{}, 0, time.Time{}, id, maxEventReplay)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range rows {
		if event.ID == id {
			if raw := event.Payload.(json.RawMessage); string(raw) != stored {
				t.Fatalf("malformed removal payload = %s, want stored %s", raw, stored)
			}
			return
		}
	}
	t.Fatalf("live selection did not return removal %d", id)
}

func TestChildRemovalReplaysAndRereadsAfterAccessChanges(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{lifetime: t.Context()})
	root := rig.issue(t, brokerTestProject, "Visible ancestor", nil)
	newRoot := rig.issue(t, brokerTestProject, "New visible ancestor", nil)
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
	requireTaken(t, "move the private ancestor after the removal was queued",
		rig.asPerson(t, http.MethodPatch, "/api/v2/issues/"+middle,
			map[string]any{"parent": newRoot}), http.StatusOK)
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
			event.Payload.Ancestors[0] != newRoot || strings.Contains(string(frame.Event), middle) {
			t.Fatalf("removal must name parent %s, child %s and only the current visible ancestor %s: %s", parent, child, newRoot, frame.Event)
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
