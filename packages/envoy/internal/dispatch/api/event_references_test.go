package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

var referenceEventKinds = []string{
	"issue.created", "issue.updated", "issue.closed", "artifact.created", "artifact.version",
	"ask.opened", "ask.answered", "ask.edited", "ask.resolved", "ask.handed_back", "ask.asked_of", "ask.anchor_refreshed",
	"comment.created", "comment.edited", "comment.deleted", "comment.answered", "comment.resolved", "comment.reopened", "comment.anchor_refreshed",
	"suggestion.accepted", "suggestion.rejected", "message.created", "message.edited", "message.deleted", "message.answered", "references.published",
}

func TestEventReferencesUseTheSameProjectionOnListsReplayAndLive(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{lifetime: t.Context()})
	issue := rig.issue(t, brokerTestProject, "Readable reference event", nil)
	hidden := rig.issue(t, privateTestProject, "Hidden reference target", nil)
	document := createProjectDocument(t, rig.handler, brokerTestProject, "Reference target", "# Reference target\n")
	askResponse := rig.asPerson(t, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
		"question": "Ready?", "anchor": map[string]string{"artifact": document.Slug, "quote": "Reference target"},
	})
	requireTaken(t, "ask on the public document", askResponse, http.StatusCreated)
	ask := decodeBody[model.Ask](t, askResponse)
	rig.makePrivate(t)
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	dial := func(authorized bool) *socketClient {
		t.Helper()
		header := asUser(brokerTestPerson)
		if !authorized {
			header = rig.caller.presenting(t, http.MethodGet, "/ws/live", scopedToken, nil).Header
		}
		return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=reference-test", header).
			servedBy(rig.database).read()
	}
	after := eventHead(t, rig.database)
	inside, outside := dial(true), dial(false)
	subscribeEvents(t, inside, "events", nil)
	subscribeEvents(t, outside, "events", nil)
	tx, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	changes, err := refs.CountedChanges(t.Context(), tx, []refs.Target{{Kind: "issue", ID: hidden}, {Kind: "issue", ID: issue}, {Kind: "ask", ID: ask.ID}})
	if err != nil {
		t.Fatal(err)
	}
	stored := map[int64]model.Event{}
	for _, kind := range referenceEventKinds {
		payload := map[string]any{
			"id": ask.ID, "key": issue, "kind": "question", "question": "Guess " + hidden,
			"body": "Guess " + hidden, "artifact_id": document.ID,
			"artifact": map[string]any{"id": document.ID, "name": "Visible document"},
			"version":  map[string]any{"number": 1}, "version_event_id": nil,
		}
		if strings.HasPrefix(kind, "ask.") {
			encoded, err := json.Marshal(ask)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(encoded, &payload); err != nil {
				t.Fatal(err)
			}
			payload["body"], payload["question"] = "Guess "+hidden, "Guess "+hidden
		}
		model.NameReferenceChanges(payload, changes)
		var stated any = payload
		if kind == "ask.opened" {
			opened := ask
			opened.Question = "Guess " + hidden
			stated = model.NewAskEventPayload(opened, changes, document.ID)
		}
		event, err := rig.deps.Events.Append(t.Context(), tx, issueOwner(issue).event(kind, model.Actor{Kind: "user", ID: brokerTestPerson}, stated))
		if err != nil {
			t.Fatal(err)
		}
		stored[event.ID] = event
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	last := rig.issue(t, brokerTestProject, "End of reference projection", nil)
	assert := func(rows []json.RawMessage, authorized bool, ownerList bool) {
		t.Helper()
		seen := map[string]bool{}
		for _, raw := range rows {
			var event struct {
				ID      int64
				Type    string
				Payload struct {
					Body       string
					Question   string
					References []model.ChangedReference `json:"references_changed"`
				}
			}
			if err := json.Unmarshal(raw, &event); err != nil {
				t.Fatal(err)
			}
			if _, held := stored[event.ID]; !held {
				continue
			}
			seen[event.Type] = true
			wantBody := "Guess " + hidden
			if event.Type == "ask.opened" {
				wantBody = ""
			}
			if event.Payload.Body != wantBody || event.Payload.Question != "Guess "+hidden {
				t.Fatalf("visible text changed: %s", raw)
			}
			if namesReference(event.Payload.References, "issue", hidden) != authorized ||
				!namesReference(event.Payload.References, "issue", issue) || !namesReference(event.Payload.References, "ask", ask.ID) {
				t.Errorf("%s references authorized=%t: %s", event.Type, authorized, raw)
			}
		}
		for _, kind := range referenceEventKinds {
			if ownerList && kind == "references.published" {
				continue
			}
			if !seen[kind] {
				t.Errorf("%s was not served", kind)
			}
		}
	}
	readSocket := func(client *socketClient) []json.RawMessage {
		t.Helper()
		var rows []json.RawMessage
		for {
			frame, event := nextEvent(t, client, "events")
			if event.IssueKey != nil && *event.IssueKey == last {
				return rows
			}
			rows = append(rows, frame.Event)
		}
	}
	assert(readSocket(inside), true, false)
	assert(readSocket(outside), false, false)
	for _, authorized := range []bool{true, false} {
		client := dial(authorized)
		if start := subscribeEventsStart(t, client, "events", &after); !start.ReplayComplete {
			t.Fatalf("replay skipped the page: %+v", start)
		}
		assert(readSocket(client), authorized, false)
		for _, base := range []string{"/api/v1/events/log", "/api/v2/events", "/api/v1/issues/" + issue + "/events", "/api/v2/issues/" + issue + "/events"} {
			path := fmt.Sprintf("%s?after=%d&limit=1000", base, after)
			var response *httptest.ResponseRecorder
			if authorized {
				response = rig.asPerson(t, http.MethodGet, path, nil)
			} else {
				response = rig.send(t, scopedToken, http.MethodGet, path, nil)
			}
			requireTaken(t, path, response, http.StatusOK)
			var rows []json.RawMessage
			if strings.HasPrefix(base, "/api/v1/") {
				rows = decodeBody[[]json.RawMessage](t, response)
			} else {
				rows = decodeBody[struct{ Items []json.RawMessage }](t, response).Items
			}
			assert(rows, authorized, strings.Contains(base, "/issues/"))
		}
	}
}

type eventReferenceQueries struct {
	mu    sync.Mutex
	count int
}

func (queries *eventReferenceQueries) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == eventReferenceReadStatement {
		queries.mu.Lock()
		queries.count++
		queries.mu.Unlock()
	}
	return ctx
}

func (*eventReferenceQueries) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (queries *eventReferenceQueries) take() int {
	queries.mu.Lock()
	defer queries.mu.Unlock()
	count := queries.count
	queries.count = 0
	return count
}

func TestUnknownEventReferencesUseOneCurrentRequestRoleRead(t *testing.T) {
	t.Parallel()
	queries := &eventReferenceQueries{}
	rig := newPrivateProjectRig(t, testServerOptions{tracer: queries})
	issue := rig.issue(t, brokerTestProject, "Visible page owner", nil)
	document := createProjectDocument(t, rig.handler, brokerTestProject, "Public question document", "# Public\n")
	ids := []string{uuid.NewString(), uuid.NewString(), uuid.NewString()}
	for index, author := range []string{"alice", "bob", "alice"} {
		var reader any
		if index == 2 {
			reader = "alice"
		}
		if _, err := rig.database.Pool.Exec(t.Context(), `insert into asks (id, artifact_id, author, question, reader_person)
			values ($1::uuid, $2::uuid, jsonb_build_object('kind', 'user', 'id', $3::text), 'Which?', $4)`, ids[index], document.ID, author, reader); err != nil {
			t.Fatal(err)
		}
	}
	rig.makePrivate(t)
	viewer := model.Viewer{Open: true, Person: "bob", Sees: []string{brokerTestProject}, AnyPrivate: true}
	makeEvent := func(references []model.ChangedReference) model.Event {
		raw, err := json.Marshal(map[string]any{"body": "Visible text", "references_changed": references})
		if err != nil {
			t.Fatal(err)
		}
		return model.Event{Type: "message.created", Payload: json.RawMessage(raw), Project: brokerTestProject}
	}
	events := []model.Event{makeEvent([]model.ChangedReference{
		{Kind: "ask", ID: ids[0], ArtifactID: &document.ID},
		{Kind: "ask", ID: ids[1], ArtifactID: &document.ID},
		{Kind: "ask", ID: ids[2], IssueKey: &issue, Project: new("")},
	})}
	queries.take()
	reads, err := rig.served.eventReferenceReader(store.WithSystemWork(t.Context()), viewer, len(events), func(index int) model.Event { return events[index] })
	if err != nil {
		t.Fatal(err)
	}
	if !reads("ask", ids[0]) || !reads("ask", ids[1]) || reads("ask", ids[2]) || queries.take() != 1 {
		t.Fatal("one request-role lookup must keep public-document asks and reject the reserved ask")
	}
	for _, page := range [][]model.Event{{makeEvent(nil)}, {makeEvent([]model.ChangedReference{{Kind: "issue", ID: issue}})}} {
		if _, err := rig.served.eventReferenceReader(t.Context(), viewer, len(page), func(index int) model.Event { return page[index] }); err != nil {
			t.Fatal(err)
		}
		if count := queries.take(); count != 0 {
			t.Fatalf("a page with no unresolved reference made %d lookups", count)
		}
	}
	all := viewer
	all.AnyPrivate = false
	if _, err := rig.served.eventReferenceReader(t.Context(), all, len(events), func(index int) model.Event { return events[index] }); err != nil || queries.take() != 0 {
		t.Fatalf("all-public compatibility made a lookup: %v", err)
	}
	owner := viewer
	owner.Person = "alice"
	reads, err = rig.served.eventReferenceReader(t.Context(), owner, len(events), func(index int) model.Event { return events[index] })
	if err != nil || !reads("ask", ids[2]) {
		t.Fatalf("the recorded reader lost the reserved ask: %v", err)
	}
}

func TestUnknownReferencesKeepReadableItemsAcrossAnUnrelatedPrivateProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	issue := rig.issue(t, brokerTestProject, "Historical reference owner", nil)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	seedMember(t, rig.database, rig.deps, "carol", "full", "")
	public := createProjectDocument(t, rig.handler, brokerTestProject, "Public reference", "# Public\n")
	ownFile, otherFile, hiddenFile := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, file := range []struct{ id, author, project string }{
		{ownFile, "alice", ""}, {otherFile, "bob", ""}, {hiddenFile, "carol", privateTestProject},
	} {
		actor := model.Actor{Kind: "user", ID: file.author}
		if file.project != "" {
			actor.Project = &file.project
		}
		by, err := json.Marshal(actor)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rig.database.Pool.Exec(t.Context(), `insert into artifacts (id, session_id, slug, name, kind, created_by)
			values ($1::uuid, $2, $3, $3, 'file', $4::jsonb)`, file.id, "session-"+file.author, "reference-"+file.author, by); err != nil {
			t.Fatal(err)
		}
	}
	publicAsk, ownAsk, otherAsk, reserved := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, ask := range []struct {
		id, document, author string
		reader               any
	}{
		{publicAsk, public.ID, "alice", nil}, {ownAsk, ownFile, "alice", nil}, {otherAsk, otherFile, "bob", nil}, {reserved, public.ID, "alice", "alice"},
	} {
		if _, err := rig.database.Pool.Exec(t.Context(), `insert into asks (id, artifact_id, author, question, reader_person)
			values ($1::uuid, $2::uuid, jsonb_build_object('kind','user','id',$3::text), 'Which?', $4)`, ask.id, ask.document, ask.author, ask.reader); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	event, err := rig.deps.Events.Append(t.Context(), tx, issueOwner(issue).event("message.created", model.Actor{Kind: "user", ID: "alice"}, map[string]any{
		"body": "Guess PRIV-1", "references_changed": []model.ChangedReference{
			{Kind: "ask", ID: publicAsk, ArtifactID: &public.ID},
			{Kind: "ask", ID: ownAsk, ArtifactID: &ownFile},
			{Kind: "ask", ID: otherAsk, ArtifactID: &otherFile},
			{Kind: "ask", ID: reserved, IssueKey: &issue, Project: new("")},
			{Kind: "artifact", ID: hiddenFile, Ref: "dispatch://agent/session-carol/artifact/reference-carol", Project: new("")},
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	read := func(version, login string) []model.ChangedReference {
		t.Helper()
		path := "/api/" + version + "/issues/" + issue + "/events"
		response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
		requireTaken(t, path, response, http.StatusOK)
		type item struct {
			ID      int64
			Payload struct {
				Body       string
				References []model.ChangedReference `json:"references_changed"`
			}
		}
		var rows []item
		if version == "v1" {
			rows = decodeBody[[]item](t, response)
		} else {
			rows = decodeBody[struct{ Items []item }](t, response).Items
		}
		for _, row := range rows {
			if row.ID == event.ID {
				if row.Payload.Body != "Guess PRIV-1" {
					t.Fatal("visible text changed")
				}
				return row.Payload.References
			}
		}
		t.Fatalf("event %d missing: %s", event.ID, response.Body)
		return nil
	}
	for _, version := range []string{"v1", "v2"} {
		if !namesReference(read(version, "bob"), "ask", publicAsk) {
			t.Fatal("all-public reference missing")
		}
	}
	rig.makePrivate(t)
	for _, version := range []string{"v1", "v2"} {
		named := read(version, "bob")
		if !namesReference(named, "ask", publicAsk) || namesReference(named, "ask", reserved) || namesReference(named, "artifact", hiddenFile) {
			t.Fatalf("full member references = %+v", named)
		}
	}
	accessWrite(t, rig.database, "grant the limited reader the visible project", func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, rig.deps.Events, brokerTestProject, "person", "alice", model.Actor{Kind: "user", ID: brokerTestPerson})
		return err
	})
	seedMember(t, rig.database, rig.deps, "alice", "restricted", "")
	for _, version := range []string{"v1", "v2"} {
		named := read(version, "alice")
		if !namesReference(named, "ask", ownAsk) || !namesReference(named, "ask", reserved) || namesReference(named, "ask", otherAsk) || namesReference(named, "artifact", hiddenFile) {
			t.Fatalf("limited member references = %+v", named)
		}
	}
}
