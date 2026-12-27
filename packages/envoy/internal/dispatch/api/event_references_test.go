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
	if !slices.ContainsFunc(changes.Targets, func(reference model.ChangedReference) bool {
		return reference.ID == hidden && reference.Project != nil && *reference.Project == privateTestProject
	}) {
		t.Fatalf("the stored entries record no project for an answer to leave out: %+v", changes.Targets)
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
			for _, reference := range event.Payload.References {
				if reference.Project != nil {
					t.Errorf("%s answers the project %q that its stored entry of %s %s records", event.Type, *reference.Project, reference.Kind, reference.ID)
				}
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
			from := after
			if strings.Contains(base, "/issues/") {
				// An issue's list counts from the issue's own sequence, and not from the log's ids.
				from = 0
			}
			path := fmt.Sprintf("%s?after=%d&limit=%d", base, from, maxEventPage)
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
	hidden := rig.issue(t, privateTestProject, "Private question's issue", nil)
	document := createProjectDocument(t, rig.handler, brokerTestProject, "Public question document", "# Public\n")
	ids := []string{uuid.NewString(), uuid.NewString(), uuid.NewString()}
	seedExec(t, rig.database, "two questions on the public document and one in the private project", `insert into asks (id, artifact_id, issue_key, author, question)
		values ($1::uuid, $4::uuid, null, '{"kind":"user","id":"alice"}', 'Which?'),
		       ($2::uuid, $4::uuid, null, '{"kind":"user","id":"bob"}', 'Which?'),
		       ($3::uuid, null, $5, '{"kind":"user","id":"alice"}', 'Which?')`, ids[0], ids[1], ids[2], document.ID, hidden)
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
		{Kind: "ask", ID: ids[2], IssueKey: &hidden, Project: new("")},
	})}
	queries.take()
	reads, err := rig.served.eventReferenceReader(store.WithSystemWork(t.Context()), viewer, len(events), func(index int) model.Event { return events[index] })
	if err != nil {
		t.Fatal(err)
	}
	if !reads("ask", ids[0]) || !reads("ask", ids[1]) || reads("ask", ids[2]) || queries.take() != 1 {
		t.Fatal("one request-role lookup must keep public-document asks and reject the private project's ask")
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
	member := viewer
	member.Sees = []string{brokerTestProject, privateTestProject}
	reads, err = rig.served.eventReferenceReader(t.Context(), member, len(events), func(index int) model.Event { return events[index] })
	if err != nil || !reads("ask", ids[2]) {
		t.Fatalf("a member of the private project lost its ask: %v", err)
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
		{ownFile, "dave", ""}, {otherFile, "bob", ""}, {hiddenFile, "carol", privateTestProject},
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
	publicAsk := uuid.NewString()
	seedExec(t, rig.database, "a question on the public document", `insert into asks (id, artifact_id, author, question)
		values ($1::uuid, $2::uuid, '{"kind":"user","id":"alice"}', 'Which?')`, publicAsk, public.ID)
	tx, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	event, err := rig.deps.Events.Append(t.Context(), tx, issueOwner(issue).event("message.created", model.Actor{Kind: "user", ID: "alice"}, map[string]any{
		"body": "Guess PRIV-1", "references_changed": []model.ChangedReference{
			{Kind: "ask", ID: publicAsk, ArtifactID: &public.ID},
			{Kind: "artifact", ID: ownFile, Ref: "dispatch://agent/session-dave/artifact/reference-dave", Project: new("")},
			{Kind: "artifact", ID: otherFile, Ref: "dispatch://agent/session-bob/artifact/reference-bob", Project: new("")},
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
		if !namesReference(named, "ask", publicAsk) || !namesReference(named, "artifact", ownFile) || !namesReference(named, "artifact", otherFile) || namesReference(named, "artifact", hiddenFile) {
			t.Fatalf("full member references = %+v", named)
		}
	}
	seedMember(t, rig.database, rig.deps, "dave", "restricted", brokerTestProject)
	for _, version := range []string{"v1", "v2"} {
		named := read(version, "dave")
		if !namesReference(named, "ask", publicAsk) || !namesReference(named, "artifact", ownFile) || namesReference(named, "artifact", otherFile) || namesReference(named, "artifact", hiddenFile) {
			t.Fatalf("limited member references = %+v", named)
		}
	}
}
<<<<<<< 05a4f6ee
||||||| d853902591c6066fe414bd7f2036c97f2a665487

type eventReferenceCacheQueries struct {
	eventReferenceQueries
	bases  atomic.Int64
	pages  atomic.Int64
	armed  atomic.Bool
	revoke func()
}

func (queries *eventReferenceCacheQueries) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ctx = queries.eventReferenceQueries.TraceQueryStart(ctx, conn, data)
	if strings.HasPrefix(data.SQL, "select i.last_seq, i.created_at,") {
		queries.bases.Add(1)
	}
	if strings.HasPrefix(data.SQL, eventColumns) {
		queries.pages.Add(1)
	}
	if data.SQL == eventReferenceReadStatement && queries.armed.CompareAndSwap(true, false) {
		queries.revoke()
	}
	return ctx
}

func requireReferenceEvent(t *testing.T, response *httptest.ResponseRecorder, event model.Event, askID, artifactID, blockID string, askVisible, fileVisible bool) {
	t.Helper()
	requireTaken(t, "read current event references", response, http.StatusOK)
	type item struct {
		ID      int64 `json:"id"`
		Payload struct {
			Body       string                   `json:"body"`
			References []model.ChangedReference `json:"references_changed"`
		} `json:"payload"`
	}
	var rows []item
	if strings.HasPrefix(strings.TrimSpace(response.Body.String()), "[") {
		rows = decodeBody[[]item](t, response)
	} else {
		rows = decodeBody[struct {
			Items []item `json:"items"`
		}](t, response).Items
	}
	for _, row := range rows {
		if row.ID != event.ID {
			continue
		}
		if row.Payload.Body != "Visible reference event" {
			t.Fatalf("reference projection changed visible text: %s", response.Body)
		}
		for _, reference := range []struct {
			kind    string
			id      string
			visible bool
		}{{"ask", askID, askVisible}, {"artifact", artifactID, fileVisible}, {"block", blockID, fileVisible}} {
			if reference.id != "" && namesReference(row.Payload.References, reference.kind, reference.id) != reference.visible {
				t.Fatalf("%s %s visible=%t: %s", reference.kind, reference.id, reference.visible, response.Body)
			}
		}
		return
	}
	t.Fatalf("reference event %d missing: %s", event.ID, response.Body)
}

func appendReferenceCacheEvent(t *testing.T, rig *privateProjectRig, issue string, references []model.ChangedReference) model.Event {
	t.Helper()
	tx, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	event, err := rig.deps.Events.Append(t.Context(), tx, issueOwner(issue).event("message.created", model.BrowserActor("alice"), map[string]any{
		"body": "Visible reference event", "references_changed": references,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return event
}

func TestIssueEventCachesRecheckCurrentReferenceProtection(t *testing.T) {
	t.Parallel()
	queries := &eventReferenceCacheQueries{}
	rig := newPrivateProjectRig(t, testServerOptions{tracer: queries, files: filestest.NewMemory()})
	issue := rig.issue(t, brokerTestProject, "Current reference protection", nil)
	for _, login := range []string{"bob", "carol"} {
		seedMember(t, rig.database, rig.deps, login, "full", "")
	}
	document := createProjectDocument(t, rig.handler, brokerTestProject, "Current ask reference", "# Current\n")
	ask := uuid.NewString()
	seedExec(t, rig.database, "a current-reader ask", `insert into asks (id, artifact_id, author, question)
		values ($1::uuid, $2::uuid, '{"kind":"user","id":"bob"}', 'Which?')`, ask, document.ID)
	file := uploadConversationFile(t, rig, "bob", "current-reference.txt", "Bob's current file.")
	var refKey string
	if err := rig.database.Pool.QueryRow(t.Context(), `select ref_key from artifacts where id = $1::uuid`, file.Artifact.ID).Scan(&refKey); err != nil {
		t.Fatal(err)
	}
	block := refKey + "#current-block"
	event := appendReferenceCacheEvent(t, rig, issue, []model.ChangedReference{
		{Kind: "ask", ID: ask, Project: new("")},
		{Kind: "artifact", ID: file.Artifact.ID, Project: new("")},
		{Kind: "block", ID: block, Project: new("")},
	})
	sequence := issueLastSeq(t, rig.database, issue)
	paths := []string{"/api/v1/issues/" + issue + "/events", "/api/v2/issues/" + issue + "/events"}
	tags := map[string]string{}
	for _, path := range paths {
		first := listRead(t, rig.handler, path, listReadOptions{login: "bob"})
		requireReferenceEvent(t, first, event, ask, file.Artifact.ID, block, true, true)
		tags[path] = listETagOf(t, first, "all-public event references")
		if value := first.Header().Get("Cache-Control"); value != taggedAnswerCacheControl {
			t.Fatalf("public event feed Cache-Control = %q, want %q", value, taggedAnswerCacheControl)
		}
		if value := first.Header().Get("Content-Encoding"); value != "" {
			t.Fatalf("public event feed changed Content-Encoding to %q", value)
		}
		if first.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("public event feed content type changed: %v", first.Header())
		}
		requireListVary(t, first, "public event page")
		bases, pages, answered := queries.bases.Load(), queries.pages.Load(), rig.served.listAnswers.answered()
		conditional := listRead(t, rig.handler, path, listReadOptions{login: "bob", etag: tags[path]})
		requireNotModified(t, conditional, tags[path], "all-public reference validator")
		if conditional.Header().Get("Cache-Control") != taggedAnswerCacheControl || conditional.Header().Get("Content-Encoding") != "" {
			t.Fatalf("public conditional response changed cache headers: %v", conditional.Header())
		}
		requireListVary(t, conditional, "public event 304")
		warm := listRead(t, rig.handler, path, listReadOptions{login: "bob"})
		requireReferenceEvent(t, warm, event, ask, file.Artifact.ID, block, true, true)
		if warm.Header().Get("ETag") != tags[path] {
			t.Fatalf("public kept response changed validator: %v", warm.Header())
		}
		if queries.bases.Load()-bases != 2 || queries.pages.Load() != pages || rig.served.listAnswers.answered() != answered+1 || queries.take() != 0 {
			t.Fatal("public conditional and kept reads must each read only the original basis, without a page or reference lookup")
		}
	}
	rig.makePrivate(t)
	bob, err := access.Resolve(t.Context(), rig.database.Pool, model.BrowserActor("bob"))
	if err != nil {
		t.Fatal(err)
	}
	carol, err := access.Resolve(t.Context(), rig.database.Pool, model.BrowserActor("carol"))
	if err != nil {
		t.Fatal(err)
	}
	if !bob.Open || !carol.Open || !bob.AnyPrivate || !carol.AnyPrivate || !slices.Equal(bob.Sees, carol.Sees) {
		t.Fatalf("need full readers with identical projects and different parties: bob=%+v carol=%+v", bob, carol)
	}
	privateTags := map[string]map[string]string{}
	privateHeld, privateAnswers := rig.served.listAnswers.Held(), rig.served.listAnswers.answered()
	for _, path := range paths {
		privateTags[path] = map[string]string{}
		for _, login := range []string{"bob", "carol"} {
			response := listRead(t, rig.handler, path, listReadOptions{login: login, etag: tags[path]})
			requireReferenceEvent(t, response, event, ask, file.Artifact.ID, block, true, true)
			privateTags[path][login] = listETagOf(t, response, "private-context visible event references")
			queries.take()
			requireNotModified(t, listRead(t, rig.handler, path, listReadOptions{login: login, etag: privateTags[path][login]}),
				privateTags[path][login], "unchanged visible page beside an unrelated private project")
			queries.take()
		}
	}
	check := func(askVisible bool) {
		t.Helper()
		if got := issueLastSeq(t, rig.database, issue); got != sequence {
			t.Fatalf("reference-only writes changed parent last_seq from %d to %d", sequence, got)
		}
		for _, path := range paths {
			for index, login := range []string{"carol", "bob", "carol"} {
				queries.take()
				response := listRead(t, rig.handler, path, listReadOptions{login: login})
				requireReferenceEvent(t, response, event, ask, file.Artifact.ID, block, askVisible || login == "bob", true)
				if reads := queries.take(); reads != 1 {
					t.Fatalf("%s for %s made %d current-reference lookups, want one", path, login, reads)
				}
				tag := listETagOf(t, response, "current reader projection")
				queries.take()
				conditional := listRead(t, rig.handler, path, listReadOptions{login: login, etag: privateTags[path][login]})
				if index == 0 {
					requireReferenceEvent(t, conditional, event, ask, file.Artifact.ID, block, askVisible, true)
					if tag == privateTags[path][login] {
						t.Fatal("changed ask visibility reused its old validator")
					}
				} else {
					requireNotModified(t, conditional, privateTags[path][login], "unchanged projected references")
				}
				if queries.take() != 1 {
					t.Fatal("conditional page did not make exactly one current-reference lookup")
				}
				privateTags[path][login] = tag
			}
		}
	}
	seedExec(t, rig.database, "reserve the referenced ask", `update asks set reader_person = 'bob' where id = $1::uuid`, ask)
	check(false)
	seedExec(t, rig.database, "restore the referenced ask", `update asks set reader_person = null where id = $1::uuid`, ask)
	check(true)
	for _, writer := range []struct {
		project string
		visible bool
	}{{privateTestProject, false}, {"", true}} {
		actor := model.Actor{Kind: "user", ID: "bob"}
		if writer.project != "" {
			actor.Project = &writer.project
		}
		by, err := json.Marshal(actor)
		if err != nil {
			t.Fatal(err)
		}
		seedExec(t, rig.database, "replace the conversation file's current writer", `
			insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
			select $1::uuid, max(number) + 1, convert_to('Replacement file bytes', 'UTF8'), 'text/plain', 22::bigint, repeat('0', 64),
				jsonb_build_array($2::jsonb) from artifact_versions where artifact_id = $1::uuid`, file.Artifact.ID, by)
		if got := issueLastSeq(t, rig.database, issue); got != sequence {
			t.Fatalf("current file writer changed parent last_seq from %d to %d", sequence, got)
		}
		for _, path := range paths {
			queries.take()
			response := listRead(t, rig.handler, path, listReadOptions{login: "bob", etag: privateTags[path]["bob"]})
			requireReferenceEvent(t, response, event, ask, file.Artifact.ID, block, true, writer.visible)
			tag := listETagOf(t, response, "current file reference projection")
			if tag == privateTags[path]["bob"] {
				t.Fatal("changed current file protection reused its old validator")
			}
			privateTags[path]["bob"] = tag
			if reads := queries.take(); reads != 1 {
				t.Fatalf("current file projection made %d lookups, want one for UUID and ref_key together", reads)
			}
			requireNotModified(t, listRead(t, rig.handler, path, listReadOptions{login: "bob", etag: tag}), tag, "unchanged current file protection")
			if queries.take() != 1 {
				t.Fatal("unchanged current file page did not use one reference lookup")
			}
		}
	}
	for _, path := range paths {
		queries.take()
		response := listRead(t, rig.handler, path+"?limit=1", listReadOptions{login: "bob"})
		requireTaken(t, "read a page with no unresolved reference", response, http.StatusOK)
		if reads := queries.take(); reads != 0 {
			t.Fatalf("page without unresolved references made %d lookups", reads)
		}
	}
	if rig.served.listAnswers.Held() != privateHeld || rig.served.listAnswers.answered() != privateAnswers {
		t.Fatal("privacy-context event pages read or wrote shared answer bytes")
	}
}

func TestIssueEventReferenceRevocationAfterThePageRead(t *testing.T) {
	t.Parallel()
	queries := &eventReferenceCacheQueries{}
	rig := newPrivateProjectRig(t, testServerOptions{tracer: queries})
	issue := rig.issue(t, brokerTestProject, "Late reference revocation", nil)
	document := createProjectDocument(t, rig.handler, brokerTestProject, "Late ask reference", "# Late\n")
	ask := uuid.NewString()
	seedExec(t, rig.database, "a late-revoked ask", `insert into asks (id, artifact_id, author, question)
		values ($1::uuid, $2::uuid, '{"kind":"user","id":"alice"}', 'Which?')`, ask, document.ID)
	event := appendReferenceCacheEvent(t, rig, issue, []model.ChangedReference{{Kind: "ask", ID: ask, Project: new("")}})
	sequence := issueLastSeq(t, rig.database, issue)
	rig.makePrivate(t)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	queries.revoke = func() {
		seedExec(t, rig.database, "revoke the ask after event rows were read", `update asks set reader_person = 'alice' where id = $1::uuid`, ask)
	}
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			path := "/api/" + version + "/issues/" + issue + "/events"
			seedExec(t, rig.database, "restore the ask before warming the feed", `update asks set reader_person = null where id = $1::uuid`, ask)
			warm := listRead(t, rig.handler, path, listReadOptions{login: "bob"})
			requireReferenceEvent(t, warm, event, ask, "", "", true, false)
			tag := listETagOf(t, warm, "visible late-revoke page")
			queries.take()
			queries.armed.Store(true)
			response := listRead(t, rig.handler, path, listReadOptions{login: "bob", etag: tag})
			requireReferenceEvent(t, response, event, ask, "", "", false, false)
			if queries.armed.Load() || queries.take() != 1 {
				t.Fatal("late revocation must run before the page's single current-reference lookup")
			}
			if got := issueLastSeq(t, rig.database, issue); got != sequence {
				t.Fatalf("late ask revocation changed parent last_seq from %d to %d", sequence, got)
			}
		})
	}
}
=======

type eventReferenceCacheQueries struct {
	eventReferenceQueries
	bases  atomic.Int64
	pages  atomic.Int64
	armed  atomic.Bool
	revoke func()
}

func (queries *eventReferenceCacheQueries) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ctx = queries.eventReferenceQueries.TraceQueryStart(ctx, conn, data)
	if strings.HasPrefix(data.SQL, "select i.last_seq, i.created_at,") {
		queries.bases.Add(1)
	}
	if strings.HasPrefix(data.SQL, eventColumns) {
		queries.pages.Add(1)
	}
	if data.SQL == eventReferenceReadStatement && queries.armed.CompareAndSwap(true, false) {
		queries.revoke()
	}
	return ctx
}

func requireReferenceEvent(t *testing.T, response *httptest.ResponseRecorder, event model.Event, askID, artifactID, blockID string, askVisible, fileVisible bool) {
	t.Helper()
	requireTaken(t, "read current event references", response, http.StatusOK)
	type item struct {
		ID      int64 `json:"id"`
		Payload struct {
			Body       string                   `json:"body"`
			References []model.ChangedReference `json:"references_changed"`
		} `json:"payload"`
	}
	var rows []item
	if strings.HasPrefix(strings.TrimSpace(response.Body.String()), "[") {
		rows = decodeBody[[]item](t, response)
	} else {
		rows = decodeBody[struct {
			Items []item `json:"items"`
		}](t, response).Items
	}
	for _, row := range rows {
		if row.ID != event.ID {
			continue
		}
		if row.Payload.Body != "Visible reference event" {
			t.Fatalf("reference projection changed visible text: %s", response.Body)
		}
		for _, reference := range []struct {
			kind    string
			id      string
			visible bool
		}{{"ask", askID, askVisible}, {"artifact", artifactID, fileVisible}, {"block", blockID, fileVisible}} {
			if reference.id != "" && namesReference(row.Payload.References, reference.kind, reference.id) != reference.visible {
				t.Fatalf("%s %s visible=%t: %s", reference.kind, reference.id, reference.visible, response.Body)
			}
		}
		return
	}
	t.Fatalf("reference event %d missing: %s", event.ID, response.Body)
}

func appendReferenceCacheEvent(t *testing.T, rig *privateProjectRig, issue string, references []model.ChangedReference) model.Event {
	t.Helper()
	tx, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	event, err := rig.deps.Events.Append(t.Context(), tx, issueOwner(issue).event("message.created", model.BrowserActor("alice"), map[string]any{
		"body": "Visible reference event", "references_changed": references,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return event
}

// writeConversationFileFrom adds a version of a conversation's file that bob writes from project, which decides who
// may read the file from then on.
func writeConversationFileFrom(t *testing.T, rig *privateProjectRig, artifact, project string) {
	t.Helper()
	actor := model.Actor{Kind: "user", ID: "bob"}
	if project != "" {
		actor.Project = &project
	}
	by, err := json.Marshal(actor)
	if err != nil {
		t.Fatal(err)
	}
	seedExec(t, rig.database, "replace the conversation file's current writer", `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		select $1::uuid, max(number) + 1, convert_to('Replacement file bytes', 'UTF8'), 'text/plain', 22::bigint, repeat('0', 64),
			jsonb_build_array($2::jsonb) from artifact_versions where artifact_id = $1::uuid`, artifact, by)
}

func TestIssueEventCachesRecheckCurrentReferenceProtection(t *testing.T) {
	t.Parallel()
	queries := &eventReferenceCacheQueries{}
	rig := newPrivateProjectRig(t, testServerOptions{tracer: queries, files: filestest.NewMemory()})
	issue := rig.issue(t, brokerTestProject, "Current reference protection", nil)
	for _, login := range []string{"bob", "carol"} {
		seedMember(t, rig.database, rig.deps, login, "full", "")
	}
	const askProject = "ASKED"
	createReferenceAPIProject(t, rig.handler, askProject)
	document := createProjectDocument(t, rig.handler, askProject, "Current ask reference", "# Current\n")
	ask := uuid.NewString()
	seedExec(t, rig.database, "a current-reader ask", `insert into asks (id, artifact_id, author, question)
		values ($1::uuid, $2::uuid, '{"kind":"user","id":"bob"}', 'Which?')`, ask, document.ID)
	file := uploadConversationFile(t, rig, "bob", "current-reference.txt", "Bob's current file.")
	var refKey string
	if err := rig.database.Pool.QueryRow(t.Context(), `select ref_key from artifacts where id = $1::uuid`, file.Artifact.ID).Scan(&refKey); err != nil {
		t.Fatal(err)
	}
	block := refKey + "#current-block"
	event := appendReferenceCacheEvent(t, rig, issue, []model.ChangedReference{
		{Kind: "ask", ID: ask, Project: new("")},
		{Kind: "artifact", ID: file.Artifact.ID, Project: new("")},
		{Kind: "block", ID: block, Project: new("")},
	})
	sequence := issueLastSeq(t, rig.database, issue)
	paths := []string{"/api/v1/issues/" + issue + "/events", "/api/v2/issues/" + issue + "/events"}
	tags := map[string]string{}
	for _, path := range paths {
		wantCacheControl := ""
		if strings.HasPrefix(path, "/api/v2/") {
			wantCacheControl = taggedAnswerCacheControl
		}
		first := listRead(t, rig.handler, path, listReadOptions{login: "bob"})
		requireReferenceEvent(t, first, event, ask, file.Artifact.ID, block, true, true)
		tags[path] = listETagOf(t, first, "all-public event references")
		if value := first.Header().Get("Cache-Control"); value != wantCacheControl {
			t.Fatalf("public event feed %s Cache-Control = %q, want %q", path, value, wantCacheControl)
		}
		if value := first.Header().Get("Content-Encoding"); value != "" {
			t.Fatalf("public event feed changed Content-Encoding to %q", value)
		}
		if first.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("public event feed content type changed: %v", first.Header())
		}
		requireListVary(t, first, "public event page")
		bases, pages, answered := queries.bases.Load(), queries.pages.Load(), rig.served.listAnswers.answered()
		conditional := listRead(t, rig.handler, path, listReadOptions{login: "bob", etag: tags[path]})
		requireNotModified(t, conditional, tags[path], "all-public reference validator")
		if conditional.Header().Get("Cache-Control") != wantCacheControl || conditional.Header().Get("Content-Encoding") != "" {
			t.Fatalf("public conditional response changed cache headers: %v", conditional.Header())
		}
		requireListVary(t, conditional, "public event 304")
		warm := listRead(t, rig.handler, path, listReadOptions{login: "bob"})
		requireReferenceEvent(t, warm, event, ask, file.Artifact.ID, block, true, true)
		if warm.Header().Get("ETag") != tags[path] {
			t.Fatalf("public kept response changed validator: %v", warm.Header())
		}
		if queries.bases.Load()-bases != 2 || queries.pages.Load() != pages || rig.served.listAnswers.answered() != answered+1 || queries.take() != 0 {
			t.Fatal("public conditional and kept reads must each read only the original basis, without a page or reference lookup")
		}
	}
	rig.makePrivate(t)
	bob, err := access.Resolve(t.Context(), rig.database.Pool, model.BrowserActor("bob"))
	if err != nil {
		t.Fatal(err)
	}
	carol, err := access.Resolve(t.Context(), rig.database.Pool, model.BrowserActor("carol"))
	if err != nil {
		t.Fatal(err)
	}
	if !bob.Open || !carol.Open || !bob.AnyPrivate || !carol.AnyPrivate || !slices.Equal(bob.Sees, carol.Sees) {
		t.Fatalf("need full readers with identical projects and different parties: bob=%+v carol=%+v", bob, carol)
	}
	privateTags := map[string]map[string]string{}
	privateHeld, privateAnswers := rig.served.listAnswers.Held(), rig.served.listAnswers.answered()
	for _, path := range paths {
		privateTags[path] = map[string]string{}
		for _, login := range []string{"bob", "carol"} {
			response := listRead(t, rig.handler, path, listReadOptions{login: login, etag: tags[path]})
			requireReferenceEvent(t, response, event, ask, file.Artifact.ID, block, true, true)
			privateTags[path][login] = listETagOf(t, response, "private-context visible event references")
			queries.take()
			requireNotModified(t, listRead(t, rig.handler, path, listReadOptions{login: login, etag: privateTags[path][login]}),
				privateTags[path][login], "unchanged visible page beside an unrelated private project")
			queries.take()
		}
	}
	check := func(askVisible bool) {
		t.Helper()
		if got := issueLastSeq(t, rig.database, issue); got != sequence {
			t.Fatalf("reference-only writes changed parent last_seq from %d to %d", sequence, got)
		}
		for _, path := range paths {
			for index, login := range []string{"carol", "bob", "carol"} {
				queries.take()
				response := listRead(t, rig.handler, path, listReadOptions{login: login})
				requireReferenceEvent(t, response, event, ask, file.Artifact.ID, block, askVisible || login == "bob", true)
				if reads := queries.take(); reads != 1 {
					t.Fatalf("%s for %s made %d current-reference lookups, want one", path, login, reads)
				}
				tag := listETagOf(t, response, "current reader projection")
				queries.take()
				conditional := listRead(t, rig.handler, path, listReadOptions{login: login, etag: privateTags[path][login]})
				if index == 0 {
					requireReferenceEvent(t, conditional, event, ask, file.Artifact.ID, block, askVisible, true)
					if tag == privateTags[path][login] {
						t.Fatal("changed ask visibility reused its old validator")
					}
				} else {
					requireNotModified(t, conditional, privateTags[path][login], "unchanged projected references")
				}
				if queries.take() != 1 {
					t.Fatal("conditional page did not make exactly one current-reference lookup")
				}
				privateTags[path][login] = tag
			}
		}
	}
	seedExec(t, rig.database, "make the ask's project private", `update projects set visibility = 'private', owner = 'bob' where key = $1`, askProject)
	check(false)
	seedExec(t, rig.database, "make the ask's project public again", `update projects set visibility = 'public' where key = $1`, askProject)
	check(true)
	for _, writer := range []struct {
		project string
		visible bool
	}{{privateTestProject, false}, {"", true}} {
		writeConversationFileFrom(t, rig, file.Artifact.ID, writer.project)
		if got := issueLastSeq(t, rig.database, issue); got != sequence {
			t.Fatalf("current file writer changed parent last_seq from %d to %d", sequence, got)
		}
		for _, path := range paths {
			queries.take()
			response := listRead(t, rig.handler, path, listReadOptions{login: "bob", etag: privateTags[path]["bob"]})
			requireReferenceEvent(t, response, event, ask, file.Artifact.ID, block, true, writer.visible)
			tag := listETagOf(t, response, "current file reference projection")
			if tag == privateTags[path]["bob"] {
				t.Fatal("changed current file protection reused its old validator")
			}
			privateTags[path]["bob"] = tag
			if reads := queries.take(); reads != 1 {
				t.Fatalf("current file projection made %d lookups, want one for UUID and ref_key together", reads)
			}
			requireNotModified(t, listRead(t, rig.handler, path, listReadOptions{login: "bob", etag: tag}), tag, "unchanged current file protection")
			if queries.take() != 1 {
				t.Fatal("unchanged current file page did not use one reference lookup")
			}
		}
	}
	for _, path := range paths {
		queries.take()
		response := listRead(t, rig.handler, path+"?limit=1", listReadOptions{login: "bob"})
		requireTaken(t, "read a page with no unresolved reference", response, http.StatusOK)
		if reads := queries.take(); reads != 0 {
			t.Fatalf("page without unresolved references made %d lookups", reads)
		}
	}
	if rig.served.listAnswers.Held() != privateHeld || rig.served.listAnswers.answered() != privateAnswers {
		t.Fatal("privacy-context event pages read or wrote shared answer bytes")
	}
}

func TestIssueEventReferenceRevocationAfterThePageRead(t *testing.T) {
	t.Parallel()
	queries := &eventReferenceCacheQueries{}
	rig := newPrivateProjectRig(t, testServerOptions{tracer: queries, files: filestest.NewMemory()})
	issue := rig.issue(t, brokerTestProject, "Late reference revocation", nil)
	file := uploadConversationFile(t, rig, "bob", "late-reference.txt", "A file whose next version is private.").Artifact.ID
	event := appendReferenceCacheEvent(t, rig, issue, []model.ChangedReference{{Kind: "artifact", ID: file, Project: new("")}})
	sequence := issueLastSeq(t, rig.database, issue)
	rig.makePrivate(t)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	queries.revoke = func() { writeConversationFileFrom(t, rig, file, privateTestProject) }
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			path := "/api/" + version + "/issues/" + issue + "/events"
			writeConversationFileFrom(t, rig, file, "")
			warm := listRead(t, rig.handler, path, listReadOptions{login: "bob"})
			requireReferenceEvent(t, warm, event, "", file, "", false, true)
			tag := listETagOf(t, warm, "visible late-revoke page")
			queries.take()
			queries.armed.Store(true)
			response := listRead(t, rig.handler, path, listReadOptions{login: "bob", etag: tag})
			requireReferenceEvent(t, response, event, "", file, "", false, false)
			if queries.armed.Load() || queries.take() != 1 {
				t.Fatal("late revocation must run before the page's single current-reference lookup")
			}
			if got := issueLastSeq(t, rig.database, issue); got != sequence {
				t.Fatalf("late revocation of the file changed parent last_seq from %d to %d", sequence, got)
			}
		})
	}
}
>>>>>>> origin/legion/i19-e812
