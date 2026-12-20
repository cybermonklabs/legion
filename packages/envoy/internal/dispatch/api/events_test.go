package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestReadEventsKeepsNonAskPayloadRaw(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "TEST", "Raw event payload", "A spec")
	fixtures := []struct {
		eventType string
		payload   string
	}{
		{"message.created", `{"body":"preserve","target":{"kind":"session","id":"other"}}`},
		{"message.answered", `{"body":"separate","target":{"kind":"session","id":"another"}}`},
	}
	for index, fixture := range fixtures {
		if _, err := database.Pool.Exec(context.Background(), `
			insert into events (issue_key, seq, type, actor, payload, notify)
			values ($1, $2, $3, '{"kind":"session","id":"session-0123456789abcdef"}'::jsonb, $4::jsonb, false)
		`, issue.Key, index+2, fixture.eventType, fixture.payload); err != nil {
			t.Fatalf("insert %s event: %v", fixture.eventType, err)
		}
	}

	events, err := directServer(deps).readEvents(context.Background(), model.Actor{}, issueOwner(issue.Key), eventListOptions{limit: 200})
	if err != nil {
		t.Fatalf("read events: %v", err)
	}
	for _, fixture := range fixtures {
		var persisted json.RawMessage
		if err := database.Pool.QueryRow(context.Background(), `
			select payload from events where issue_key = $1 and type = $2
		`, issue.Key, fixture.eventType).Scan(&persisted); err != nil {
			t.Fatalf("read persisted %s payload: %v", fixture.eventType, err)
		}
		found := false
		for _, event := range events {
			if event.Type != fixture.eventType {
				continue
			}
			payload, ok := event.Payload.(json.RawMessage)
			if !ok {
				t.Fatalf("%s payload type = %T, want json.RawMessage", fixture.eventType, event.Payload)
			}
			if !bytes.Equal(payload, persisted) {
				t.Fatalf("%s payload = %s, want stored JSON %s", fixture.eventType, payload, persisted)
			}
			found = true
			break
		}
		if !found {
			t.Fatalf("%s event was not returned", fixture.eventType)
		}
	}
}

func TestEventPayloadsAreServedAsStoredForEveryEventKind(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	handler, database := rig.handler, rig.database
	issue := createInteractionIssue(t, handler, "TEST", "Event response bytes", "A spec")
	created := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which path?",
		"actor":    sessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", created.Code, created.Body.String())
	}
	ask := decodeBody[struct {
		ID string `json:"id"`
	}](t, created)

	eventTypes := []string{
		"issue.created", "issue.updated", "issue.closed", "issue.reopened", "issue.claimed", "issue.released", "issue.deployed",
		"issue.pull_request_attribution_changed", "issue.pull_request_closed", "issue.role_holders_changed",
		"child.added", "child.removed", "child.status",
		"artifact.created", "artifact.version", "artifact.human_edited", "artifact.approved", "artifact.changes_requested",
		"ask.opened", "ask.anchor_refreshed", "ask.answered", "ask.resolved", "ask.edited", "ask.handed_back", "ask.asked_of",
		"ask.follower_added", "ask.follower_removed", "thread.follower_added", "thread.follower_removed",
		"comment.created", "comment.delivery", "comment.answered", "comment.resolved", "comment.reopened",
		"comment.edited", "comment.deleted", "comment.anchor_refreshed", "suggestion.accepted", "suggestion.rejected",
		"subscription.remove_requested", "subscription.removed",
		"message.created", "message.answered", "message.edited", "message.deleted", "message.delivery",
		"message.accepted", "message.withdrawn", "handoff.recorded", "role.undelivered",
		"block.repaired", "block.invalid", "result.recorded", "result.retracted",
		"project.created", "project.updated", "settings.repo_project.updated", "settings.architecture_source.updated",
		"settings.project_default_assignee.updated", "settings.spec_source.updated",
		"architecture.synced", "architecture.sync_failed", "user_state.updated", "user_agent_state.updated",
		"user_thread_state.updated", "decision.kept", "priority.updated",
	}
	askEventTypes := map[string]bool{
		"ask.opened": true, "ask.anchor_refreshed": true, "ask.answered": true, "ask.resolved": true,
		"ask.edited": true, "ask.handed_back": true, "ask.asked_of": true,
	}
	type storedEvent struct {
		eventType string
		ask       bool
		payload   []byte
	}
	var lastSeq int
	if err := database.Pool.QueryRow(context.Background(), `select last_seq from issues where key = $1`, issue.Key).Scan(&lastSeq); err != nil {
		t.Fatalf("read issue sequence: %v", err)
	}
	firstSeq := lastSeq
	var firstID int64
	stored := map[int64]storedEvent{}
	const nonAskPayload = `{"zeta":"last","scaled":1.00,"precise":9007199254740993,"alpha":{"kept":true},"values":["one","two"],"html":"a < b && c > d","separators":"x\u2028y\u2029z"}`
	for _, eventType := range eventTypes {
		lastSeq++
		payload := nonAskPayload
		isAsk := askEventTypes[eventType]
		if isAsk {
			payload = fmt.Sprintf(`{"id":%q,"anchor":null}`, ask.ID)
		}
		var id int64
		var text string
		if err := database.Pool.QueryRow(context.Background(), `
			insert into events (issue_key, seq, type, actor, payload, notify)
			values ($1, $2, $3, '{"kind":"session","id":"session-0123456789abcdef"}'::jsonb, $4::jsonb, false)
			returning id, payload::text
		`, issue.Key, lastSeq, eventType, payload).Scan(&id, &text); err != nil {
			t.Fatalf("insert %s event: %v", eventType, err)
		}
		if firstID == 0 {
			firstID = id
		}
		var compacted bytes.Buffer
		if err := json.Compact(&compacted, []byte(text)); err != nil {
			t.Fatalf("compact stored %s payload %s: %v", eventType, text, err)
		}
		var escaped bytes.Buffer
		json.HTMLEscape(&escaped, compacted.Bytes())
		stored[id] = storedEvent{eventType: eventType, ask: isAsk, payload: escaped.Bytes()}
	}

	type servedEvent struct {
		ID      int64           `json:"id"`
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
	}
	checkServed := func(surface string, served []servedEvent) {
		t.Helper()
		seen := map[int64]bool{}
		for _, event := range served {
			want, ok := stored[event.ID]
			if !ok {
				continue
			}
			seen[event.ID] = true
			if event.Type != want.eventType {
				t.Fatalf("%s event %d type = %s, want %s", surface, event.ID, event.Type, want.eventType)
			}
			if !want.ask {
				if !bytes.Equal(event.Payload, want.payload) {
					t.Fatalf("%s %s payload = %s, want stored jsonb text %s", surface, event.Type, event.Payload, want.payload)
				}
				continue
			}
			var payload map[string]json.RawMessage
			if err := json.Unmarshal(event.Payload, &payload); err != nil {
				t.Fatalf("%s decode %s payload: %v", surface, event.Type, err)
			}
			for _, field := range []string{"opened_event_id", "referenced_by_count"} {
				if _, ok := payload[field]; !ok {
					t.Fatalf("%s %s payload = %s, want hydrated %s", surface, event.Type, event.Payload, field)
				}
			}
			if string(payload["id"]) != fmt.Sprintf("%q", ask.ID) {
				t.Fatalf("%s %s payload id = %s, want %q", surface, event.Type, payload["id"], ask.ID)
			}
		}
		if len(seen) != len(stored) {
			t.Fatalf("%s returned %d of %d inserted events", surface, len(seen), len(stored))
		}
	}

	response := dispatchRequest(t, handler, http.MethodGet, fmt.Sprintf("/api/v1/issues/%s/events?after=%d&limit=200", issue.Key, firstSeq), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read issue events: status=%d body=%s", response.Code, response.Body.String())
	}
	checkServed("HTTP", decodeBody[[]servedEvent](t, response))

	// The event feed's catch-up replays them through the same read, one event frame each.
	client := rig.dial(t, withBearer("agent-token"))
	subscribeEvents(t, client, "events", new(firstID-1))
	frames := make([]servedEvent, 0, len(stored))
	for read := 0; len(frames) < len(stored); read++ {
		if read == len(stored)+20 {
			t.Fatalf("the event feed's replay held %d of %d inserted events after %d frames", len(frames), len(stored), read)
		}
		frame := client.event(t, "events")
		var event servedEvent
		if err := json.Unmarshal(frame.Event, &event); err != nil {
			t.Fatalf("decode event frame %+v: %v", frame, err)
		}
		if _, ok := stored[event.ID]; ok {
			frames = append(frames, event)
		}
	}
	checkServed("event feed replay", frames)
}

// issueEventFields is what an issue.created, issue.updated or issue.closed says about its write.
type issueEventFields struct {
	Key               string                   `json:"key"`
	Title             string                   `json:"title"`
	Status            string                   `json:"status"`
	Changed           []string                 `json:"changed"`
	Ancestors         []string                 `json:"ancestors"`
	ThreadLogins      []string                 `json:"thread_logins"`
	ReferencesChanged []model.ChangedReference `json:"references_changed"`
}

// newestEventPayload decodes the stored payload of the newest eventType event on issueKey, or on
// no issue when issueKey is "" (a project's or a conversation's).
func newestEventPayload[T any](t *testing.T, database *store.Store, eventType, issueKey string) T {
	t.Helper()
	var payload []byte
	if err := database.Pool.QueryRow(context.Background(), `
		select payload from events where type = $1 and coalesce(issue_key, '') = $2 order by id desc limit 1
	`, eventType, issueKey).Scan(&payload); err != nil {
		t.Fatalf("read the newest %s event of %q: %v", eventType, issueKey, err)
	}
	var decoded T
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatalf("decode %s payload %s: %v", eventType, payload, err)
	}
	return decoded
}

func createTitledChild(t *testing.T, handler http.Handler, title, parent string) model.Issue {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "TEST", "title": title, "parent": parent, "force": true,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create %q under %s: status=%d body=%s", title, parent, response.Code, response.Body.String())
	}
	return decodeBody[model.Issue](t, response)
}

// An issue event says what its write changed, beside the issue's fields as the write left them:
// issue.created every field the new issue holds, a PATCH the fields whose values it moved, each
// with the issue's ancestors, parent first. A status move names everyone whose Replies row on one
// of the issue's open asks it moves, and nobody else; a write that moves neither the status nor
// the assignee names nobody at all, carrying no thread_logins; a retitle names the issues whose
// panels show the title.
func TestIssueEventsSayWhatTheWriteChanged(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	root := createInteractionIssue(t, handler, "TEST", "Root of the tree", "A spec")
	child := createTitledChild(t, handler, "Middle of the tree", root.Key)
	grandchild := createTitledChild(t, handler, "Leaf of the tree", child.Key)

	rootCreated := newestEventPayload[issueEventFields](t, database, "issue.created", root.Key)
	if rootCreated.Ancestors == nil || len(rootCreated.Ancestors) != 0 {
		t.Fatalf("a root's issue.created ancestors = %#v, want []", rootCreated.Ancestors)
	}
	created := newestEventPayload[issueEventFields](t, database, "issue.created", grandchild.Key)
	if want := []string{"title", "status", "rank", "assignee", "parent"}; !slices.Equal(created.Changed, want) {
		t.Fatalf("issue.created changed = %#v, want every field the new issue holds, %#v", created.Changed, want)
	}
	if want := []string{child.Key, root.Key}; !slices.Equal(created.Ancestors, want) {
		t.Fatalf("a grandchild's issue.created ancestors = %#v, want %#v", created.Ancestors, want)
	}
	if created.Key != grandchild.Key || created.Title != "Leaf of the tree" || created.ThreadLogins != nil {
		t.Fatalf("issue.created = %#v, want the issue's own fields and no thread_logins", created)
	}

	patch := func(body map[string]any) {
		t.Helper()
		if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+grandchild.Key, body, "alice"); response.Code != http.StatusOK {
			t.Fatalf("patch %v: status=%d body=%s", body, response.Code, response.Body.String())
		}
	}
	patch(map[string]any{"title": "Renamed leaf"})
	retitled := newestEventPayload[issueEventFields](t, database, "issue.updated", grandchild.Key)
	if !slices.Equal(retitled.Changed, []string{"title"}) || retitled.Title != "Renamed leaf" {
		t.Fatalf("a title-only PATCH's issue.updated = %#v, want changed [title] and the new title", retitled)
	}
	if want := []string{child.Key, root.Key}; !slices.Equal(retitled.Ancestors, want) || retitled.ThreadLogins != nil {
		t.Fatalf("a title-only PATCH's issue.updated = %#v, want ancestors %#v and no thread_logins", retitled, want)
	}
	// The child_of edge to the parent stays, and the parent's referenced-by panel shows this title.
	if want := []model.ChangedReference{{Kind: "issue", ID: child.Key}}; !reflect.DeepEqual(retitled.ReferencesChanged, want) {
		t.Fatalf("a retitle's references_changed = %#v, want the parent whose panel shows the title, %#v", retitled.ReferencesChanged, want)
	}
	// The tree holds no priority, so the grandchild resolved none: its own priority of 1 moves the
	// priority it resolves to with it, and priority_from stays none (dispatch://INFRA-5793, J1).
	patch(map[string]any{"priority": 1})
	if reprioritised := newestEventPayload[issueEventFields](t, database, "issue.updated", grandchild.Key); !slices.Equal(reprioritised.Changed, []string{"priority", "resolved_priority"}) || reprioritised.ReferencesChanged != nil {
		t.Errorf("a priority-only PATCH's issue.updated = %#v, want changed [priority resolved_priority] naming no reference", reprioritised)
	}

	// Alice writes in the thread of one of the issue's open asks, the rows a close or reopen moves
	// between the Inbox and the Replies page; Bob writes only in a plain comment thread, which no
	// close moves. A close withdraws the open ask before its own event, so the withdrawal's
	// ask.resolved names the thread's logins and the close names nobody left open.
	ask := createAnswerListAsk(t, handler, grandchild.Key, "Still needed?")
	createThreadComment(t, handler, grandchild.Key, map[string]any{"body": "Is this still needed?", "ask_id": ask.ID}, "alice")
	createThreadComment(t, handler, grandchild.Key, map[string]any{"body": "Unrelated."}, "bob")
	patch(map[string]any{"status": "done"})
	closed := newestEventPayload[issueEventFields](t, database, "issue.closed", grandchild.Key)
	if !slices.Equal(closed.Changed, []string{"status", "closed_at"}) || closed.ThreadLogins == nil || len(closed.ThreadLogins) != 0 {
		t.Fatalf("issue.closed = %#v, want changed [status closed_at] and thread_logins []", closed)
	}
	requireThreadLogins(t, database, "ask.resolved", ask.ID, "alice")
	patch(map[string]any{"status": "backlog"})
	reopened := newestEventPayload[issueEventFields](t, database, "issue.updated", grandchild.Key)
	if !slices.Equal(reopened.Changed, []string{"status", "closed_at"}) || reopened.Status != "backlog" {
		t.Fatalf("a reopen's issue.updated = %#v, want changed [status closed_at] and the new status", reopened)
	}
	if !slices.Equal(reopened.ThreadLogins, []string{"alice"}) || slices.Contains(reopened.ThreadLogins, "bob") {
		t.Fatalf("a reopen's thread_logins = %#v, want alice, who wrote in a thread, and not bob", reopened.ThreadLogins)
	}
	// The reopen restores the ask before its own event, and the restore's ask.opened names its
	// thread's logins too.
	requireThreadLogins(t, database, "ask.opened", ask.ID, "alice")
	if want := []string{child.Key, root.Key}; !slices.Equal(reopened.Ancestors, want) {
		t.Fatalf("a reopen's ancestors = %#v, want %#v", reopened.Ancestors, want)
	}
}

// A blocker's referenced_by_count counts the blocked_by edges that point at it, so an issue event
// names every blocker its write added or removed, and no other: a create every blocker it holds, a
// PATCH the ones that came or went. A retitle that also moves blockers names each once.
func TestIssueEventsNameTheBlockersTheyMove(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	create := func(title string, blockedBy []string) model.Issue {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "TEST", "title": title, "blocked_by": blockedBy, "force": true,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return decodeBody[model.Issue](t, response)
	}
	named := func(eventType, key string) []string {
		t.Helper()
		payload := newestEventPayload[issueEventFields](t, database, eventType, key)
		keys := []string{}
		for _, reference := range payload.ReferencesChanged {
			if reference.Kind != "issue" {
				t.Fatalf("%s of %s names %#v, want only issues", eventType, key, payload.ReferencesChanged)
			}
			keys = append(keys, reference.ID)
		}
		slices.Sort(keys)
		return keys
	}
	sorted := func(keys ...string) []string {
		slices.Sort(keys)
		return keys
	}
	createTestProject(t, handler, "TEST")
	kept := create("Kept blocker", nil)
	dropped := create("Dropped blocker", nil)
	added := create("Added blocker", nil)
	dependent := create("Dependent", []string{kept.Key, dropped.Key})

	if got, want := named("issue.created", dependent.Key), sorted(kept.Key, dropped.Key); !slices.Equal(got, want) {
		t.Errorf("issue.created with blocked_by names %v, want its blockers %v", got, want)
	}

	patch := func(body map[string]any) issueEventFields {
		t.Helper()
		if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+dependent.Key, body, "alice"); response.Code != http.StatusOK {
			t.Fatalf("patch %v: status=%d body=%s", body, response.Code, response.Body.String())
		}
		return newestEventPayload[issueEventFields](t, database, "issue.updated", dependent.Key)
	}
	if updated := patch(map[string]any{"blocked_by": []string{kept.Key, added.Key}}); !slices.Equal(updated.Changed, []string{"blocked_by"}) {
		t.Fatalf("a blocked_by-only PATCH's changed = %v, want [blocked_by]", updated.Changed)
	}
	if got, want := named("issue.updated", dependent.Key), sorted(dropped.Key, added.Key); !slices.Equal(got, want) {
		t.Errorf("a blocked_by-only PATCH names %v, want the removed and the added blocker %v", got, want)
	}

	// The retitle names every blocker it still holds, whose panels show the title; the blocker
	// change names the one it adds back and the one it drops.
	patch(map[string]any{"title": "Renamed dependent", "blocked_by": []string{kept.Key, dropped.Key}})
	if got, want := named("issue.updated", dependent.Key), sorted(kept.Key, dropped.Key, added.Key); !slices.Equal(got, want) {
		t.Errorf("a retitle that moves blockers names %v, want %v, each once", got, want)
	}
}

// user_state.updated says which of pinned, last_read_seq and dismissed the write moved, so a tab
// refreshes its pinned list for a pin and not for a read mark. It carries no issue key.
func TestUserStateEventSaysWhichFieldsMoved(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Pinned", "A spec")
	type stateEvent struct {
		Login   string   `json:"login"`
		Changed []string `json:"changed"`
		Key     *string  `json:"key"`
	}
	put := func(body map[string]any, want []string) {
		t.Helper()
		if response := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+issue.Key+"/state", body, "alice"); response.Code != http.StatusOK {
			t.Fatalf("put state %v: status=%d body=%s", body, response.Code, response.Body.String())
		}
		event := newestEventPayload[stateEvent](t, database, "user_state.updated", "")
		if event.Login != "alice" || event.Key != nil || event.Changed == nil || !slices.Equal(event.Changed, want) {
			t.Fatalf("user_state.updated after %v = %#v, want alice's changed %#v and no issue key", body, event, want)
		}
	}
	put(map[string]any{"pinned": true}, []string{"pinned"})
	put(map[string]any{"last_read_seq": 3}, []string{"last_read_seq"})
	put(map[string]any{"dismissed": []string{"ask-1"}}, []string{"dismissed"})
	put(map[string]any{"pinned": true, "last_read_seq": 3}, []string{})
	put(map[string]any{"pinned": false, "last_read_seq": 5}, []string{"pinned", "last_read_seq"})
}

// TestAnsweredEventStoredWithNullSelectedServesEmptyLists: an ask.answered event written before
// answers stored an empty list holds null in answer.selected and previous_answer.selected. The
// issue event log and the stream's catch-up send [] there instead, the reading model.AskAnswer
// gives an answer, so a client can read the list's length. A live frame is read through the same
// attachAskEventFields (TestLiveAskEventFrameCarriesTheReadTimeFields).
func TestAnsweredEventStoredWithNullSelectedServesEmptyLists(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	handler, database := rig.handler, rig.database
	issue := createInteractionIssue(t, handler, "TEST", "Null selected events", "A spec")
	ask := createChangeableAsk(t, handler, issue.Key)
	first := answerAskForChange(t, handler, ask.ID, "alice", "Ship", nil)
	firstAt := timestampValue(first.Answer.At)
	answerAskForChange(t, handler, ask.ID, "alice", "Hold", &firstAt)

	var changedID int64
	if err := database.Pool.QueryRow(context.Background(), `
		update events
		set payload = jsonb_set(jsonb_set(payload, '{answer,selected}', 'null'), '{previous_answer,selected}', 'null')
		where type = 'ask.answered' and payload->>'id' = $1 and payload->'previous_answer' is not null
		returning id
	`, ask.ID).Scan(&changedID); err != nil {
		t.Fatalf("store null selected on the changed answer's ask.answered event: %v", err)
	}

	requireBothSelectedEmpty := func(where string, payload json.RawMessage) {
		t.Helper()
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(payload, &fields); err != nil {
			t.Fatalf("%s: decode ask.answered payload %s: %v", where, payload, err)
		}
		requireEmptySelected(t, where+" answer", fields["answer"])
		requireEmptySelected(t, where+" previous_answer", fields["previous_answer"])
	}
	type servedEvent struct {
		ID      int64           `json:"id"`
		Payload json.RawMessage `json:"payload"`
	}

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read issue events: status=%d body=%s", response.Code, response.Body.String())
	}
	logged := false
	for _, event := range decodeBody[[]servedEvent](t, response) {
		if event.ID == changedID {
			requireBothSelectedEmpty("issue event log", event.Payload)
			logged = true
		}
	}
	if !logged {
		t.Fatalf("issue event log = %s, want event %d", response.Body.String(), changedID)
	}
	replay := rig.dial(t, withBearer("agent-token"))
	subscribeEvents(t, replay, "events", new(changedID-1))
	_, replayed := nextEvent(t, replay, "events")
	if replayed.ID != changedID {
		t.Fatalf("live replay sent ask.answered %d first, want %d", replayed.ID, changedID)
	}
	requireBothSelectedEmpty("live replay", replayed.Payload)
}

// An issue event's actor is answered as the caller may see it (visibleActor) on each route that
// answers issue events. A reader of the issue's project who cannot see the private project whose
// daemon wrote an event reads the session legion-daemon, and a reader who sees that project reads
// the daemon as stored; the issue's own daemon and a person are answered as stored to both. An
// issue feed keeps no page whose readers are answered apart, whichever reader reads it first and
// whatever coding it takes, and its ETag moves with the projects its reader can see; a page every
// reader is answered alike is kept as before.
func TestAnIssueEventActorIsAnsweredAsTheCallerMaySeeIt(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	rig.makePrivate(t)
	const privateDaemon, issueDaemon = "the private project's daemon", "the issue's daemon"
	rig.broker.Says(privateDaemon, liveDaemonTokenOf(rig.caller.jkt, privateTestProject))
	rig.broker.Says(issueDaemon, liveDaemonTokenOf(rig.caller.jkt, brokerTestProject))
	foreignDaemon := legionDaemonSessionPrefix + privateTestProject
	ownDaemon := legionDaemonSessionPrefix + brokerTestProject
	hiddenDaemon := model.Actor{Kind: "session", ID: "legion-daemon"}
	// retitle writes an issue.updated on issue as token's daemon, or as the person for no token.
	retitle := func(issue, token string) {
		t.Helper()
		path := "/api/v1/issues/" + issue
		var response *httptest.ResponseRecorder
		if token == "" {
			response = rig.asPerson(t, http.MethodPatch, path, map[string]any{"title": "Retitled by a person"})
		} else {
			response = rig.send(t, token, http.MethodPatch, path, map[string]any{"title": "Retitled by " + token})
		}
		if response.Code != http.StatusOK {
			t.Fatalf("retitle %s as %q: status=%d body=%s, want 200", issue, token, response.Code, response.Body.String())
		}
	}
	crossed := rig.issue(t, brokerTestProject, "Retitled across projects", nil)
	retitle(crossed, privateDaemon)
	retitle(crossed, issueDaemon)
	retitle(crossed, "")
	own := rig.issue(t, brokerTestProject, "Retitled by its own daemon", nil)
	retitle(own, issueDaemon)
	secret := rig.issue(t, privateTestProject, "Retitled by the private project's own daemon", nil)
	retitle(secret, privateDaemon)

	get := func(t *testing.T, token, path string, header map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		request := rig.caller.presenting(t, http.MethodGet, path, token, nil)
		for name, value := range header {
			request.Header.Set(name, value)
		}
		return rig.serve(request)
	}
	decodeAs := func(t *testing.T, response *httptest.ResponseRecorder, value any) {
		t.Helper()
		if response.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s, want 200", response.Code, response.Body.String())
		}
		body := response.Body.Bytes()
		if response.Header().Get("Content-Encoding") == compressedEncoding {
			body = gunzip(t, body)
		}
		if err := json.Unmarshal(body, value); err != nil {
			t.Fatalf("decode %s: %v", body, err)
		}
	}
	type route struct {
		name, path string
		feed       bool
		events     func(t *testing.T, response *httptest.ResponseRecorder) []model.Event
	}
	bare := func(t *testing.T, response *httptest.ResponseRecorder) []model.Event {
		var events []model.Event
		decodeAs(t, response, &events)
		return events
	}
	routes := []route{
		{"GET /api/v1/issues/{key}/events", "/api/v1/issues/{key}/events", true, bare},
		{"GET /api/v2/issues/{key}/events", "/api/v2/issues/{key}/events", true, func(t *testing.T, response *httptest.ResponseRecorder) []model.Event {
			var answer page[model.Event]
			decodeAs(t, response, &answer)
			return answer.Items
		}},
		{"GET /api/v1/events/log", "/api/v1/events/log", false, bare},
		{"GET /api/v2/events", "/api/v2/events", false, func(t *testing.T, response *httptest.ResponseRecorder) []model.Event {
			var answer logPage[model.Event]
			decodeAs(t, response, &answer)
			return answer.Items
		}},
		{"GET /api/v2/events/pages", "/api/v2/events/pages?issue={key}", false, func(t *testing.T, response *httptest.ResponseRecorder) []model.Event {
			var answer eventPagesV2
			decodeAs(t, response, &answer)
			var events []model.Event
			for _, issuePage := range answer.Pages {
				for _, event := range issuePage.Events {
					events = append(events, model.Event{IssueKey: &issuePage.IssueKey, Seq: event.Seq, Type: event.Type, CreatedAt: event.CreatedAt, Actor: event.Actor})
				}
			}
			return events
		}},
	}
	// read is the events of issue that token reads on the route, and the answer they came in.
	read := func(t *testing.T, on route, issue, token string, header map[string]string) ([]model.Event, *httptest.ResponseRecorder) {
		t.Helper()
		response := get(t, token, strings.ReplaceAll(on.path, "{key}", issue), header)
		events := slices.DeleteFunc(on.events(t, response), func(event model.Event) bool {
			return event.IssueKey == nil || *event.IssueKey != issue
		})
		return events, response
	}
	// requireAnswered fails t unless hidden is seen with the private project's daemon answered as
	// the session legion-daemon and every other actor as it is, and seen holds an event of each
	// of the three writers.
	requireAnswered := func(t *testing.T, what string, seen, hidden []model.Event) {
		t.Helper()
		writers := map[string]bool{}
		want := slices.Clone(seen)
		for index := range want {
			writers[want[index].Actor.Kind+" "+want[index].Actor.ID] = true
			if want[index].Actor.ID == foreignDaemon {
				want[index].Actor = hiddenDaemon
			}
		}
		for _, writer := range []string{"session " + foreignDaemon, "session " + ownDaemon, "user " + brokerTestPerson} {
			if !writers[writer] {
				t.Fatalf("%s: the reader who sees the private project reads no event of %s: %s", what, writer, asJSON(t, seen))
			}
		}
		if !reflect.DeepEqual(hidden, want) {
			t.Errorf("%s: the reader who cannot see the private project reads %s, want %s", what, asJSON(t, hidden), asJSON(t, want))
		}
	}

	for _, on := range routes {
		t.Run(on.name, func(t *testing.T) {
			for _, coding := range []string{"identity", compressedEncoding} {
				header := map[string]string{"Accept-Encoding": coding}
				answered := rig.served.listAnswers.answered()
				// The reader who cannot see the private project reads first, then the reader who
				// sees it, then the first again: what either read kept would answer the next.
				hidden, hiddenResponse := read(t, on, crossed, scopedToken, header)
				seen, seenResponse := read(t, on, crossed, namingToken, header)
				again, _ := read(t, on, crossed, scopedToken, header)
				requireAnswered(t, coding+" first read", seen, hidden)
				requireAnswered(t, coding+" second read", seen, again)
				if !on.feed {
					continue
				}
				if written := rig.served.listAnswers.answered() - answered; written != 0 {
					t.Errorf("%s: the feed wrote %d kept answers, want none for a page its readers are answered apart", coding, written)
				}
				if hiddenTag, seenTag := hiddenResponse.Header().Get("ETag"), seenResponse.Header().Get("ETag"); hiddenTag == "" || hiddenTag == seenTag {
					t.Errorf("%s: the two readers' answers carry the ETags %q and %q, want two", coding, hiddenTag, seenTag)
				}
			}
		})
	}

	t.Run("a feed's ETag moves with the projects its reader can see", func(t *testing.T) {
		setVisibility := func(visibility string) {
			seedExec(t, rig.database, "make "+privateTestProject+" "+visibility,
				`update projects set visibility = $1 where key = $2`, visibility, privateTestProject)
		}
		for _, on := range routes[:2] {
			private, privateResponse := read(t, on, crossed, scopedToken, nil)
			setVisibility("public")
			public, publicResponse := read(t, on, crossed, scopedToken, map[string]string{"If-None-Match": listETagOf(t, privateResponse, on.name)})
			setVisibility("private")
			again, _ := read(t, on, crossed, scopedToken, map[string]string{"If-None-Match": listETagOf(t, publicResponse, on.name)})
			requireAnswered(t, on.name+" once the private project is public", public, private)
			requireAnswered(t, on.name+" once it is private again", public, again)
		}
	})

	t.Run("a feed keeps a page every reader is answered alike", func(t *testing.T) {
		for _, on := range routes[:2] {
			first, firstResponse := read(t, on, own, scopedToken, nil)
			answered := rig.served.listAnswers.answered()
			second, secondResponse := read(t, on, own, namingToken, nil)
			if written := rig.served.listAnswers.answered() - answered; written != 1 {
				t.Errorf("%s: the second reader was written %d kept answers, want the page the first read kept", on.name, written)
			}
			if !bytes.Equal(firstResponse.Body.Bytes(), secondResponse.Body.Bytes()) || !reflect.DeepEqual(first, second) {
				t.Errorf("%s: the two readers read %s and %s, want one page", on.name, asJSON(t, first), asJSON(t, second))
			}
			if !slices.ContainsFunc(first, func(event model.Event) bool { return event.Actor.ID == ownDaemon }) {
				t.Errorf("%s: the page %s holds no event of the issue's own daemon %s", on.name, asJSON(t, first), ownDaemon)
			}
		}
	})

	// A reader who cannot see the issue's project takes no kept page and leaves none: the page the
	// private project's reader keeps names its daemon, and the page that reader is written must.
	// Whether such a reader reads the private issue's feed at all is the private project's read
	// gate's to decide; where it does, it reads the daemon as the session legion-daemon.
	t.Run("a reader who cannot see the issue's project neither reads nor fills its kept pages", func(t *testing.T) {
		for _, on := range routes[:2] {
			for _, order := range []struct {
				query       string
				hiddenFirst bool
			}{{"", false}, {"?limit=100", true}} {
				for _, coding := range []string{"identity", compressedEncoding} {
					header := map[string]string{"Accept-Encoding": coding}
					at := on
					at.path += order.query
					readHidden := func() {
						response := get(t, scopedToken, strings.ReplaceAll(at.path, "{key}", secret), header)
						switch response.Code {
						case http.StatusOK:
						case http.StatusNotFound, http.StatusForbidden:
							return
						default:
							t.Fatalf("%s %s: the reader who cannot see %s is answered %d %s, want 200 or a refusal of the issue",
								at.path, coding, privateTestProject, response.Code, response.Body.String())
						}
						for _, event := range at.events(t, response) {
							if event.Actor.ID == foreignDaemon || (event.Actor.Project != nil && *event.Actor.Project == privateTestProject) {
								t.Errorf("%s %s: the reader who cannot see %s reads the actor %s", at.path, coding, privateTestProject, asJSON(t, event.Actor))
							}
						}
					}
					if order.hiddenFirst {
						readHidden()
					}
					seen, _ := read(t, at, secret, namingToken, header)
					if !slices.ContainsFunc(seen, func(event model.Event) bool { return event.Actor.ID == foreignDaemon }) {
						t.Errorf("%s %s: the reader who sees %s reads no event of its daemon: %s", at.path, coding, privateTestProject, asJSON(t, seen))
					}
					if !order.hiddenFirst {
						readHidden()
					}
				}
			}
		}
	})
}
