package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func followerProjectionFixture(t *testing.T) followerReachFixture {
	t.Helper()
	f := newFollowerReachFixture(t, false)
	// References, the global log and the live socket admit full members only. This
	// reader still has no grant to PRIV, unlike the owner using the same routes.
	seedExec(t, f.database, "a full member without access to PRIV", `update people set member_kind = 'full' where email = $1`, followerReader)
	return f
}

func followerProjectionGET(t *testing.T, f followerReachFixture, path, reader string) *httptest.ResponseRecorder {
	t.Helper()
	r := dispatchRequest(t, f.handler, http.MethodGet, path, nil, reader)
	if r.Code != http.StatusOK {
		t.Fatalf("%s GET %s: %d %s", reader, path, r.Code, r.Body.String())
	}
	return r
}

func TestFollowerReadRedactionReferences(t *testing.T) {
	t.Parallel()
	f := followerProjectionFixture(t)
	askPath := "/api/v1/asks/" + f.askID
	for _, session := range []string{publicFollower, unregisteredFollower} {
		f.mustFollow(t, askPath, session, followerOwner)
	}
	query := "?from=" + url.QueryEscape("dispatch://TEST-1/ask/"+f.askID) + "&kind=followed_by"
	v1, v2 := "/api/v1/references"+query, "/api/v2/references"+query
	readV1 := func(reader string) []string {
		t.Helper()
		answer := decodeBody[graphReferencesRead](t, followerProjectionGET(t, f, v1, reader))
		if answer.Node.Kind != "ask" || answer.Node.ID != f.askID {
			t.Fatalf("%s references returned node %s/%s, want ask/%s", reader, answer.Node.Kind, answer.Node.ID, f.askID)
		}
		return followerReferenceIDs(t, answer.Edges)
	}
	baseline := readV1(followerReader)
	if !slices.Contains(baseline, publicFollower) || !slices.Contains(baseline, unregisteredFollower) || slices.Contains(baseline, privateFollower) {
		t.Fatalf("visible references before the private follow = %v, want both visible sessions and no private session", baseline)
	}

	f.mustFollow(t, askPath, privateFollower, followerOwner)
	owner := readV1(followerOwner)
	if !slices.Contains(owner, privateFollower) || !slices.Equal(slices.DeleteFunc(slices.Clone(owner), func(id string) bool { return id == privateFollower }), baseline) || len(owner) != len(baseline)+1 {
		t.Fatalf("owner sees %v, want the visible references %v plus %s", owner, baseline, privateFollower)
	}
	if got := readV1(followerReader); !slices.Equal(got, baseline) {
		t.Errorf("v1 reader references = %v after private follow, want unchanged %v", got, baseline)
	}

	// The owner must see the private edge in the paged route too. Compare the reader's
	// first page, subsequent offsets and empty end page with the visible graph without it.
	for _, tc := range []struct {
		reader string
		want   []string
	}{
		{followerOwner, owner},
		{followerReader, baseline},
	} {
		for offset := 0; offset <= len(tc.want); offset++ {
			path := fmt.Sprintf("%s&limit=1&offset=%d", v2, offset)
			answer := decodeBody[referencesV2](t, followerProjectionGET(t, f, path, tc.reader))
			want := tc.want[offset:min(offset+1, len(tc.want))]
			if got := followerReferenceIDs(t, answer.Items); !slices.Equal(got, want) || answer.Total != len(tc.want) {
				t.Errorf("%s references offset %d = %v, total %d; want %v, total %d", tc.reader, offset, got, answer.Total, want, len(tc.want))
			}
		}
	}
	if got := readV1(followerOwner); !slices.Equal(got, owner) {
		t.Errorf("owner references after the limited-sight reads = %v, want %v", got, owner)
	}

	t.Run("conditional references after loss of access", func(t *testing.T) {
		path := v2 + "&limit=100"
		seedExec(t, f.database, "grant the reader access to the private follower", `
			insert into project_access (project_key, principal_kind, principal, added_by)
			values ('PRIV', 'person', $1, '{"kind":"user","id":"alice"}')`, followerReader)
		first := followerProjectionGET(t, f, path, followerReader)
		if ids := followerReferenceIDs(t, decodeBody[referencesV2](t, first).Items); !slices.Equal(ids, owner) {
			t.Fatalf("with access, references = %v, want %v", ids, owner)
		}
		etag := first.Header().Get("ETag")
		if etag == "" {
			t.Fatal("v2 references did not provide a validator")
		}
		seedExec(t, f.database, "revoke access with no issue event", `
			delete from project_access where project_key = 'PRIV' and principal_kind = 'person' and principal = $1`, followerReader)
		next := followerProjectionConditionalGET(f, path, followerReader, etag)
		if next.Code != http.StatusOK {
			t.Fatalf("revalidating previously visible references returned %d, want 200: %s", next.Code, next.Body)
		}
		answer := decodeBody[referencesV2](t, next)
		if ids := followerReferenceIDs(t, answer.Items); !slices.Equal(ids, baseline) || answer.Total != len(baseline) {
			t.Errorf("after revocation, references = %v, total %d; want %v, total %d", ids, answer.Total, baseline, len(baseline))
		}
	})
}

func TestFollowerReadRedactionIssueAndArtifactReferenceScopes(t *testing.T) {
	t.Parallel()
	f := followerProjectionFixture(t)
	// The reader sees TEST because it is public, not because the reader participates in it.
	seedExec(t, f.database, "remove the public reader's explicit project grant", `
		delete from project_access where project_key = 'TEST' and principal_kind = 'person' and principal = $1`, followerReader)
	doc := createProjectDocument(t, f.handler, "TEST", "Follower reference scope", "dispatch://TEST-1")
	docRef := "dispatch://TEST/artifact/" + doc.Slug
	createReferenceAPIComment(t, f.handler, "TEST-1", docRef)
	awaitSettled(t, f.database, doc.ID)
	opened := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/artifacts/"+doc.ID+"/asks",
		map[string]string{"question": "Where should we publish it?"}, followerOwner)
	if opened.Code != http.StatusCreated {
		t.Fatalf("open a document ask: %d %s", opened.Code, opened.Body.String())
	}
	docAsk := decodeBody[model.Ask](t, opened)
	for _, target := range []struct{ id, ref string }{
		{f.askID, "dispatch://TEST-1/ask/" + f.askID},
		{docAsk.ID, docRef + "/ask/" + docAsk.ID},
	} {
		for _, follower := range []string{publicFollower, privateFollower} {
			f.mustFollow(t, "/api/v1/asks/"+target.id, follower, followerOwner)
		}
		t.Run(target.ref, func(t *testing.T) {
			query := url.Values{"from": {target.ref}, "kind": {"followed_by"}}.Encode()
			for _, reader := range []string{followerOwner, followerReader} {
				v1 := decodeBody[graphReferencesRead](t, followerProjectionGET(t, f, "/api/v1/references?"+query, reader))
				if v1.Node.Kind != "ask" || v1.Node.ID != target.id {
					t.Fatalf("graph read for %s returned %s/%s, want ask/%s", target.ref, v1.Node.Kind, v1.Node.ID, target.id)
				}
				v2 := decodeBody[referencesV2](t, followerProjectionGET(t, f, "/api/v2/references?"+query, reader))
				for _, edges := range [][]graphEdgeRead{v1.Edges, v2.Items} {
					ids := followerReferenceIDs(t, edges)
					if !slices.Contains(ids, publicFollower) || slices.Contains(ids, privateFollower) != (reader == followerOwner) {
						t.Errorf("%s references = %v; want public follower and the private follower only for its project owner", reader, ids)
					}
				}
			}
		})
	}

	// These summaries list citations, not the follower tuples of their owned asks. Require a real
	// citation as a control; a blank response would not prove that the summaries omit followers.
	for _, read := range []struct{ path, citation string }{
		{"/api/v1/issues/TEST-1/references", doc.Slug},
		{"/api/v2/issues/TEST-1/references?relation=links", doc.Slug},
		{"/api/v1/artifacts/" + doc.ID + "/references", "TEST-1"},
		{"/api/v2/artifacts/" + doc.ID + "/references?direction=out", "TEST-1"},
	} {
		t.Run(read.path, func(t *testing.T) {
			for _, reader := range []string{followerOwner, followerReader} {
				body := followerProjectionGET(t, f, read.path, reader).Body.String()
				if !strings.Contains(body, read.citation) || strings.Contains(body, `"followed_by"`) ||
					strings.Contains(body, publicFollower) || strings.Contains(body, privateFollower) {
					t.Errorf("%s: want the citation %q and no follower edges, got %s", reader, read.citation, body)
				}
			}
		})
	}
}

func TestFollowerTopicVisibilityUsesPublicProjectsAndRetriesUnansweredChecks(t *testing.T) {
	t.Parallel()
	f := followerProjectionFixture(t)
	visible := f.server.background().FollowerTopicVisible
	// Check an unanswered read before the successful request fills the stopped-role cache.
	f.registryUnavailable.Store(true)
	if got, err := visible(t.Context(), stoppedFollower); got || err == nil {
		t.Errorf("public view with an unanswered registry = (%t, %v), want a retry", got, err)
	}
	if got, err := visible(t.Context(), privateFollower); got || err != nil {
		t.Errorf("private role known from the roster = (%t, %v), want a known denial", got, err)
	}
	f.registryUnavailable.Store(false)
	for _, row := range []struct {
		session string
		want    bool
	}{
		{privateFollower, false},
		{stoppedFollower, false},
		{publicFollower, true},
		{unregisteredFollower, true},
	} {
		if got, err := visible(t.Context(), row.session); got != row.want || err != nil {
			t.Errorf("public view of %s = (%t, %v), want (%t, nil)", row.session, got, err, row.want)
		}
	}
}

func TestFollowerReadRedactionEventPagesMetadata(t *testing.T) {
	t.Parallel()
	f := followerProjectionFixture(t)
	after := eventHead(t, f.database)
	for _, session := range []string{privateFollower, publicFollower} {
		f.mustFollow(t, "/api/v1/asks/"+f.askID, session, followerOwner)
	}
	token := mintPersonalToken(t, f.handler, followerOwner, "follow as the session", nil)
	followed := agentRequest(t, f.handler, http.MethodPut, "/api/v1/asks/"+f.askV2ID+"/followers/"+privateFollower,
		map[string]any{"actor": map[string]string{"kind": "session", "id": privateFollower}}, token.Token)
	if followed.Code != http.StatusNoContent {
		t.Fatalf("session follows the second ask itself: %d %s", followed.Code, followed.Body.String())
	}
	// The delegated shape can also name the follower without making it the recorded author.
	delegated := model.Actor{Kind: "user", ID: followerOwner, Act: &model.ActorAct{Session: privateFollower}}
	tx, err := f.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := f.server.appendEvent(t.Context(), tx, issueOwner("TEST-1").event(
		"thread.follower_added", delegated,
		model.ThreadFollowerEventPayload{CommentID: f.root, SessionID: privateFollower, By: delegated},
	)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.server.appendEvent(t.Context(), tx, issueOwner("TEST-1").event(
		"thread.follower_added", delegated,
		model.ThreadFollowerEventPayload{CommentID: f.root, SessionID: publicFollower, By: delegated},
	)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	stored := followerProjectionStoredEvents(t, f, after)
	if len(stored) != 5 {
		t.Fatalf("recorded %d follower events, want five", len(stored))
	}
	for i, want := range []string{privateFollower, publicFollower, privateFollower, privateFollower, publicFollower} {
		if got := followerProjectionPayload(t, stored[i])["session_id"]; got != want {
			t.Fatalf("recorded event %d names %v, want %s", stored[i].Seq, got, want)
		}
	}
	if stored[2].Actor.Kind != "session" || stored[2].Actor.ID != privateFollower {
		t.Fatalf("self-follow was recorded as %+v, want session %s", stored[2].Actor, privateFollower)
	}

	path := fmt.Sprintf("/api/v2/events/pages?issue=TEST-1&issue_before=TEST-1:%d", stored[len(stored)-1].Seq+1)
	for _, reader := range []string{followerOwner, followerReader} {
		answer := decodeBody[struct {
			Pages []struct {
				IssueKey string                       `json:"issue_key"`
				Events   []map[string]json.RawMessage `json:"events"`
				Error    *issueEventPageErrorV2       `json:"error"`
			} `json:"pages"`
		}](t, followerProjectionGET(t, f, path, reader))
		if len(answer.Pages) != 1 || answer.Pages[0].IssueKey != "TEST-1" || answer.Pages[0].Error != nil {
			t.Fatalf("%s did not read the issue's event page: %+v", reader, answer)
		}
		bySeq := map[int]map[string]json.RawMessage{}
		for _, row := range answer.Pages[0].Events {
			var seq int
			if err := json.Unmarshal(row["seq"], &seq); err != nil {
				t.Fatalf("%s event page row has no sequence: %v (%v)", reader, row, err)
			}
			bySeq[seq] = row
		}
		for i, event := range stored {
			row := bySeq[event.Seq]
			if string(row["type"]) != fmt.Sprintf("%q", event.Type) {
				t.Errorf("%s missing %s at seq %d: %v", reader, event.Type, event.Seq, row)
				continue
			}
			if _, hasPayload := row["payload"]; hasPayload {
				t.Errorf("%s event seq %d included a payload: %s", reader, event.Seq, row["payload"])
			}
			if _, hasSession := row["session_id"]; hasSession {
				t.Errorf("%s event seq %d included a top-level session_id: %s", reader, event.Seq, row["session_id"])
			}
			var actor model.Actor
			if err := json.Unmarshal(row["actor"], &actor); err != nil {
				t.Fatalf("%s event seq %d has no actor: %v", reader, event.Seq, err)
			}
			want := event.Actor
			if reader == followerReader {
				switch i {
				case 2:
					want = model.Actor{}
				case 3:
					want.Act = nil
				}
			}
			if !reflect.DeepEqual(actor, want) {
				t.Errorf("%s event seq %d actor = %+v, want %+v", reader, event.Seq, actor, want)
			}
		}
	}
}

func followerProjectionConditionalGET(f followerReachFixture, path, reader, etag string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.Header.Set("X-Dispatch-User", reader)
	request.Header.Set("If-None-Match", etag)
	answer := httptest.NewRecorder()
	f.handler.ServeHTTP(answer, request)
	return answer
}

func followerReferenceIDs(t *testing.T, edges []graphEdgeRead) []string {
	t.Helper()
	ids := make([]string, 0, len(edges))
	for _, edge := range edges {
		if edge.Kind != "followed_by" || edge.Direction != "out" || edge.Node.Kind != "session" || edge.Node.ID == "" {
			t.Fatalf("unexpected outgoing follower edge: %+v", edge)
		}
		ids = append(ids, edge.Node.ID)
	}
	return ids
}

type followerProjectionEvent struct {
	ID      int64           `json:"id"`
	Seq     int             `json:"seq"`
	Type    string          `json:"type"`
	Actor   model.Actor     `json:"actor"`
	Payload json.RawMessage `json:"payload"`
}

type followerProjectionChange struct {
	target, kind, session string
}

func followerProjectionStoredEvents(t *testing.T, f followerReachFixture, after int64) []followerProjectionEvent {
	t.Helper()
	rows, err := f.database.Pool.Query(t.Context(), `select id, seq, type, actor, payload from events
		where id > $1 and type in ('ask.follower_added', 'ask.follower_removed', 'thread.follower_added', 'thread.follower_removed')
		order by id`, after)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var events []followerProjectionEvent
	for rows.Next() {
		var event followerProjectionEvent
		if err := rows.Scan(&event.ID, &event.Seq, &event.Type, &event.Actor, &event.Payload); err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return events
}

func followerProjectionPayload(t *testing.T, event followerProjectionEvent) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(event.Payload, &payload); err != nil || payload == nil {
		t.Fatalf("event %d %s payload = %s, want an object: %v", event.ID, event.Type, event.Payload, err)
	}
	return payload
}

func assertFollowerProjectionEvents(t *testing.T, reader string, got, stored []followerProjectionEvent) {
	t.Helper()
	byID := make(map[int64]followerProjectionEvent, len(got))
	for _, event := range got {
		byID[event.ID] = event
	}
	for _, recorded := range stored {
		event, ok := byID[recorded.ID]
		if !ok || event.Seq != recorded.Seq || event.Type != recorded.Type {
			t.Errorf("%s: event %d must still be %s at seq %d, got %+v", reader, recorded.ID, recorded.Type, recorded.Seq, event)
			continue
		}
		want := followerProjectionPayload(t, recorded)
		wantActor := recorded.Actor
		if reader == followerReader && want["session_id"] == privateFollower {
			delete(want, "session_id")
			if recorded.Actor.Kind == "session" && recorded.Actor.ID == privateFollower {
				delete(want, "by")
				wantActor = model.Actor{}
			}
		}
		if payload := followerProjectionPayload(t, event); !reflect.DeepEqual(payload, want) {
			t.Errorf("%s: %s event %d payload = %v, want %v", reader, event.Type, event.ID, payload, want)
		}
		if !reflect.DeepEqual(event.Actor, wantActor) {
			t.Errorf("%s: %s event %d actor = %+v, want %+v", reader, event.Type, event.ID, event.Actor, wantActor)
		}
	}
}

func TestFollowerReadRedactionEvents(t *testing.T) {
	t.Parallel()
	f := followerProjectionFixture(t)
	docID := uploadProjectDocument(t, f.handler, "TEST", "follower-events.md", "# Follower events\n")
	docPath := "/api/v1/artifacts/" + docID
	opened := dispatchRequest(t, f.handler, http.MethodPost, docPath+"/asks", map[string]string{"question": "Which release?"}, followerOwner)
	if opened.Code != http.StatusCreated {
		t.Fatalf("open a document ask: %d %s", opened.Code, opened.Body.String())
	}
	docAskID := decodeBody[model.Ask](t, opened).ID
	posted := dispatchRequest(t, f.handler, http.MethodPost, docPath+"/comments", map[string]string{"body": "When do we ship?"}, followerOwner)
	if posted.Code != http.StatusCreated {
		t.Fatalf("start a document thread: %d %s", posted.Code, posted.Body.String())
	}
	docRoot := decodeBody[model.Comment](t, posted).ID
	awaitSettled(t, f.database, docID)
	afterID := eventHead(t, f.database)

	var changes []followerProjectionChange
	for _, target := range []struct{ path, kind, id string }{
		{"/api/v1/asks/" + f.askID, "ask", f.askID},
		{"/api/v1/comments/" + f.root, "thread", f.root},
		{"/api/v1/asks/" + docAskID, "ask", docAskID},
		{"/api/v1/comments/" + docRoot, "thread", docRoot},
	} {
		for _, session := range []string{privateFollower, publicFollower} {
			f.mustFollow(t, target.path, session, followerOwner)
			changes = append(changes, followerProjectionChange{target.id, target.kind + ".follower_added", session})
		}
		for _, session := range []string{privateFollower, publicFollower} {
			r := f.change(t, http.MethodDelete, target.path, session, followerOwner)
			if r.Code != http.StatusNoContent {
				t.Fatalf("owner unfollows %s on %s: %d %s", session, target.path, r.Code, r.Body.String())
			}
			changes = append(changes, followerProjectionChange{target.id, target.kind + ".follower_removed", session})
		}
	}
	stored := followerProjectionStoredEvents(t, f, afterID)
	if len(stored) != len(changes) {
		t.Fatalf("recorded %d follower events, want %d", len(stored), len(changes))
	}
	for i, event := range stored {
		want := changes[i]
		payload := followerProjectionPayload(t, event)
		target := payload["ask_id"]
		if strings.HasPrefix(want.kind, "thread.") {
			target = payload["comment_id"]
		}
		if event.Type != want.kind || target != want.target || payload["session_id"] != want.session {
			t.Fatalf("recorded event %d is %s with %v; want %+v", event.ID, event.Type, payload, want)
		}
	}

	for _, tc := range []struct {
		path   string
		events []followerProjectionEvent
	}{
		{"/api/v1/issues/TEST-1/events", stored[:8]},
		{"/api/v2/issues/TEST-1/events", stored[:8]},
		{docPath + "/events", stored[8:]},
		{"/api/v2/artifacts/" + docID + "/events", stored[8:]},
		{"/api/v1/events/log", stored},
		{"/api/v2/events", stored},
	} {
		t.Run(tc.path, func(t *testing.T) {
			after := int64(tc.events[0].Seq - 1)
			if tc.path == "/api/v1/events/log" || tc.path == "/api/v2/events" {
				after = afterID
			}
			for _, reader := range []string{followerOwner, followerReader} {
				path := fmt.Sprintf("%s?after=%d", tc.path, after)
				r := followerProjectionGET(t, f, path, reader)
				var events []followerProjectionEvent
				if strings.HasPrefix(tc.path, "/api/v1/") {
					events = decodeBody[[]followerProjectionEvent](t, r)
				} else {
					events = decodeBody[logPage[followerProjectionEvent]](t, r).Items
				}
				assertFollowerProjectionEvents(t, reader, events, tc.events)
			}
		})
	}

	t.Run("issue event page and continuation", func(t *testing.T) {
		private, public := stored[0], stored[1]
		// Select the two real events so background issue writes cannot move the page boundary.
		path := fmt.Sprintf("/api/v2/issues/TEST-1/events?ids=%d,%d&limit=1", private.ID, public.ID)
		for _, reader := range []string{followerOwner, followerReader} {
			first := decodeBody[page[followerProjectionEvent]](t, followerProjectionGET(t, f, path, reader))
			if len(first.Items) != 1 || first.Total != 2 {
				t.Errorf("%s first event page has %d items and total %d, want 1 and 2", reader, len(first.Items), first.Total)
			}
			assertFollowerProjectionEvents(t, reader, first.Items, []followerProjectionEvent{private})
			if len(first.Items) != 1 {
				continue
			}
			nextPath := fmt.Sprintf("%s&after=%d", path, first.Items[0].Seq)
			next := decodeBody[page[followerProjectionEvent]](t, followerProjectionGET(t, f, nextPath, reader))
			if len(next.Items) != 1 || next.Total != 1 {
				t.Errorf("%s next event page has %d items and total %d, want 1 and 1", reader, len(next.Items), next.Total)
			}
			assertFollowerProjectionEvents(t, reader, next.Items, []followerProjectionEvent{public})
		}
	})

	t.Run("live socket replay", func(t *testing.T) {
		host := httptest.NewServer(f.handler)
		testcleanup.Add(t, host.Close)
		endpoint := "ws" + strings.TrimPrefix(host.URL, "http") + "/ws/live?web_build=dev"
		for _, reader := range []string{followerOwner, followerReader} {
			client := openLiveSocketAt(t, gws.DefaultDialer, endpoint, asUser(reader)).servedBy(f.database).read()
			if start := subscribeEventsStart(t, client, "followers", &afterID); !start.ReplayComplete {
				t.Fatalf("%s follower event replay incomplete: %+v", reader, start)
			}
			var events []followerProjectionEvent
			for last := int64(0); last < stored[len(stored)-1].ID; {
				frame := eventFeedEvent(t, client, "followers")
				var event followerProjectionEvent
				if err := json.Unmarshal(frame.Event, &event); err != nil || event.ID <= last {
					t.Fatalf("%s replay after %d returned %s: %v", reader, last, frame.Event, err)
				}
				events = append(events, event)
				last = event.ID
			}
			assertFollowerProjectionEvents(t, reader, events, stored)
		}
	})

	if got := followerProjectionStoredEvents(t, f, afterID); !reflect.DeepEqual(got, stored) {
		t.Errorf("reading follower events changed the stored rows: got %+v, want %+v", got, stored)
	}

	t.Run("conditional issue events after loss of access", func(t *testing.T) {
		for _, version := range []string{"v1", "v2"} {
			path := fmt.Sprintf("/api/%s/issues/TEST-1/events?ids=%d,%d", version, stored[0].ID, stored[1].ID)
			seedExec(t, f.database, "grant access before warming the event feed", `
				insert into project_access (project_key, principal_kind, principal, added_by)
				values ('PRIV', 'person', $1, '{"kind":"user","id":"alice"}')`, followerReader)
			first := followerProjectionGET(t, f, path, followerReader)
			etag := first.Header().Get("ETag")
			if etag == "" || !strings.Contains(first.Body.String(), privateFollower) {
				t.Fatalf("%s with access: validator %q, body %s", version, etag, first.Body)
			}
			seedExec(t, f.database, "revoke access without appending to the event feed", `
				delete from project_access where project_key = 'PRIV' and principal_kind = 'person' and principal = $1`, followerReader)
			next := followerProjectionConditionalGET(f, path, followerReader, etag)
			if next.Code != http.StatusOK || strings.Contains(next.Body.String(), privateFollower) || !strings.Contains(next.Body.String(), publicFollower) {
				t.Errorf("%s after revocation: status %d, body %s; want 200 with only the visible identity", version, next.Code, next.Body)
			}
			fresh := followerProjectionGET(t, f, path, followerReader)
			if strings.Contains(fresh.Body.String(), privateFollower) || !strings.Contains(fresh.Body.String(), publicFollower) {
				t.Errorf("%s fresh read after revocation: body %s; want only the visible identity", version, fresh.Body)
			}
		}
	})

	t.Run("two subscribers receive newly committed followers", func(t *testing.T) {
		host := httptest.NewServer(f.handler)
		testcleanup.Add(t, host.Close)
		endpoint := "ws" + strings.TrimPrefix(host.URL, "http") + "/ws/live?web_build=dev"
		owner := openLiveSocketAt(t, gws.DefaultDialer, endpoint, asUser(followerOwner)).servedBy(f.database).read()
		reader := openLiveSocketAt(t, gws.DefaultDialer, endpoint, asUser(followerReader)).servedBy(f.database).read()
		// Start after the last known event, then write after both subscriptions are active.
		last := stored[len(stored)-1].ID
		subscribeEvents(t, owner, "followers", &last)
		subscribeEvents(t, reader, "followers", &last)
		f.mustFollow(t, "/api/v1/asks/"+f.askV2ID, privateFollower, followerOwner)
		// Append a receipt from a proven session to exercise the stored self-follow shape:
		// the destination appears in both writer fields as well as in session_id.
		tx, err := f.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		self := model.Actor{Kind: "session", ID: privateFollower, Proven: true}
		selfFollow, err := f.server.appendEvent(t.Context(), tx, issueOwner("TEST-1").event(
			"ask.follower_added", self, model.AskFollowerEventPayload{AskID: f.askV2ID, SessionID: privateFollower, By: self},
		))
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		f.server.publish(t.Context(), selfFollow)
		events := followerProjectionStoredEvents(t, f, last)
		if len(events) != 2 || events[1].ID != selfFollow.ID || events[1].Actor.ID != privateFollower {
			t.Fatalf("wanted two newly stored followers, ending in the session's own receipt, got %+v", events)
		}
		selfPayload := followerProjectionPayload(t, events[1])
		by, ok := selfPayload["by"].(map[string]any)
		if !ok || by["id"] != privateFollower || selfPayload["session_id"] != privateFollower {
			t.Fatalf("self-follow fixture did not record the destination in both payload fields: %v", selfPayload)
		}
		for _, subscriber := range []struct {
			who    string
			client *socketClient
		}{
			{followerReader, reader},
			{followerOwner, owner},
		} {
			var received []followerProjectionEvent
			for {
				frame := eventFeedEvent(t, subscriber.client, "followers")
				var event followerProjectionEvent
				if err := json.Unmarshal(frame.Event, &event); err != nil || event.ID > selfFollow.ID {
					t.Fatalf("%s did not read live event %d: %s: %v", subscriber.who, selfFollow.ID, frame.Event, err)
				}
				received = append(received, event)
				if event.ID == selfFollow.ID {
					assertFollowerProjectionEvents(t, subscriber.who, received, events)
					break
				}
			}
		}
	})
}

func TestFollowerReadRedactionAskReplySessions(t *testing.T) {
	t.Parallel()
	f := followerProjectionFixture(t)
	path := "/api/v1/asks/" + f.askID
	for _, id := range []string{privateFollower, publicFollower} {
		f.mustFollow(t, path, id, followerOwner)
	}
	after := eventHead(t, f.database)
	host := httptest.NewServer(f.handler)
	testcleanup.Add(t, host.Close)
	endpoint := "ws" + strings.TrimPrefix(host.URL, "http") + "/ws/live?web_build=dev"
	live := openLiveSocketAt(t, gws.DefaultDialer, endpoint, asUser(followerReader)).servedBy(f.database).read()
	if start := subscribeEventsStart(t, live, "ask-replies", &after); !start.ReplayComplete {
		t.Fatalf("live subscription did not catch up: %+v", start)
	}
	reply := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues/TEST-1/comments",
		map[string]string{"ask_id": f.askID, "body": "Ship the release."}, followerOwner)
	if reply.Code != http.StatusCreated {
		t.Fatalf("reply to ask: %d %s", reply.Code, reply.Body.String())
	}
	var stored followerProjectionEvent
	if err := f.database.Pool.QueryRow(t.Context(), `
		select id, seq, type, actor, payload from events where type = 'comment.created' and payload->>'id' = $1`,
		decodeBody[model.Comment](t, reply).ID).Scan(&stored.ID, &stored.Seq, &stored.Type, &stored.Actor, &stored.Payload); err != nil {
		t.Fatal(err)
	}
	want, present := askSessionsOf(t, followerProjectionPayload(t, stored))
	if !present || !slices.Contains(want, privateFollower) || !slices.Contains(want, publicFollower) {
		t.Fatalf("the stored event does not carry both followers: %v", want)
	}
	public := slices.DeleteFunc(slices.Clone(want), func(id string) bool { return id == privateFollower })
	check := func(surface string, event followerProjectionEvent, expected []string) {
		t.Helper()
		if got, present := askSessionsOf(t, followerProjectionPayload(t, event)); !present || !slices.Equal(got, expected) {
			t.Errorf("%s sees %v, present %t; want %v in original order", surface, got, present, expected)
		}
	}
	for _, version := range []string{"v1", "v2"} {
		path := fmt.Sprintf("/api/%s/issues/TEST-1/events?after=%d", version, stored.Seq-1)
		for _, reader := range []string{followerReader, followerOwner} {
			r := followerProjectionGET(t, f, path, reader)
			var rows []followerProjectionEvent
			if version == "v1" {
				rows = decodeBody[[]followerProjectionEvent](t, r)
			} else {
				rows = decodeBody[logPage[followerProjectionEvent]](t, r).Items
			}
			i := slices.IndexFunc(rows, func(row followerProjectionEvent) bool { return row.ID == stored.ID })
			if i < 0 {
				t.Fatalf("%s issue event log omitted reply event %d", version, stored.ID)
			}
			expected := public
			if reader == followerOwner {
				expected = want
			}
			check(version+" "+reader, rows[i], expected)
		}
	}
	frame := eventFeedEvent(t, live, "ask-replies")
	var event followerProjectionEvent
	if err := json.Unmarshal(frame.Event, &event); err != nil || event.ID != stored.ID {
		t.Fatalf("live event was not the stored reply: %s (%v)", frame.Event, err)
	}
	check("live event", event, public)
	replay := openLiveSocketAt(t, gws.DefaultDialer, endpoint, asUser(followerReader)).servedBy(f.database).read()
	if start := subscribeEventsStart(t, replay, "replies-replay", &after); !start.ReplayComplete {
		t.Fatalf("reply replay incomplete: %+v", start)
	}
	frame = eventFeedEvent(t, replay, "replies-replay")
	if err := json.Unmarshal(frame.Event, &event); err != nil || event.ID != stored.ID {
		t.Fatalf("replay did not return the stored reply: %s (%v)", frame.Event, err)
	}
	check("replay", event, public)
}

func TestFollowerAskReplyEventsKeepStablePagesForAnUnrestrictedViewer(t *testing.T) {
	t.Parallel()
	f := followerProjectionFixture(t)
	seedExec(t, f.database, "all projects are public", `update projects set visibility = 'public'`)
	f.mustFollow(t, "/api/v1/asks/"+f.askID, privateFollower, followerOwner)
	reply := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues/TEST-1/comments",
		map[string]string{"ask_id": f.askID, "body": "Ship the release."}, followerOwner)
	if reply.Code != http.StatusCreated {
		t.Fatalf("write ask reply: %d %s", reply.Code, reply.Body.String())
	}
	var event model.Event
	var payload json.RawMessage
	if err := f.database.Pool.QueryRow(t.Context(), `
		select id, type, payload from events where type = 'comment.created' and payload->>'id' = $1`,
		decodeBody[model.Comment](t, reply).ID).Scan(&event.ID, &event.Type, &payload); err != nil {
		t.Fatal(err)
	}
	event.Payload = payload
	view := func(ctx context.Context) (model.Viewer, error) {
		return access.RecordedViewer(ctx, f.database.Pool, model.Actor{Kind: "user", ID: followerReader})
	}
	events := []model.Event{event}
	if dynamic, changed, err := f.server.projectFollowerEvents(t.Context(), events, view); dynamic || changed || err != nil {
		t.Errorf("public-only deployment projected (%t, %t, %v); want the stable stored page", dynamic, changed, err)
	}
	for _, version := range []string{"v1", "v2"} {
		path := fmt.Sprintf("/api/%s/issues/TEST-1/events?ids=%d", version, event.ID)
		first := followerProjectionGET(t, f, path, followerReader)
		tag := first.Header().Get("ETag")
		if tag == "" || !strings.Contains(first.Body.String(), privateFollower) {
			t.Fatalf("%s without private projects: ETag %q, body %s", version, tag, first.Body.String())
		}
		if res := followerProjectionConditionalGET(f, path, followerReader, tag); res.Code != http.StatusNotModified {
			t.Errorf("%s repeated page returned %d; want 304", version, res.Code)
		}
		seedExec(t, f.database, "the follower's project becomes private", `update projects set visibility = 'private' where key = $1`, privateTestProject)
		res := followerProjectionConditionalGET(f, path, followerReader, tag)
		if res.Code != http.StatusOK || strings.Contains(res.Body.String(), privateFollower) {
			t.Errorf("%s after visibility change returned %d %s; want a fresh redacted page", version, res.Code, res.Body.String())
		}
		seedExec(t, f.database, "the project is public again", `update projects set visibility = 'public' where key = $1`, privateTestProject)
	}
}
