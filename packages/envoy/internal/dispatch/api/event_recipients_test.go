package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	hiddenRecipient   = "a-recipient-in-the-hidden-project"
	shownRecipient    = "a-recipient-in-the-shown-project"
	retitledRecipient = "a-recipient-titled-in-the-hidden-project"
)

// recipientEvent is an event that names a session: its payload as it is stored, and as it reaches a
// reader who may not see that session. untitled is what reaches a reader who sees the session and not
// its title, where the event carries one. HOLDER stands for the session's id and PLACE for its project.
type recipientEvent struct {
	kind, stored, hidden, untitled string
	byHolder                       bool
}

func recipientEvents() []recipientEvent {
	const (
		post     = `"5a660655-04ad-4ce0-8a9b-93dd03c412b7"`
		holder   = `"HOLDER"`
		envelope = `"envelope-for-the-holder"`
		refusal  = `"session HOLDER (The holder) does not advertise btw"`
		failed   = `"the delivery failed"`
	)
	messageReceipt := func(session, title, outcome string) string {
		return `{"message_id":` + post + `,"attempt":1,"delivery":"btw","session_id":` + session + `,"target":"role:reviewer","title":` + title + `,` + outcome + `}`
	}
	commentReceipt := func(session, outcome string) string {
		return `{"comment_id":` + post + `,"ask_id":null,"target":"role:reviewer","attempt":1,"delivery":"btw","session_id":` + session + `,"reply_id":null,` + outcome + `}`
	}
	commentAttempt := func(session, envelope, state, failure string) string {
		return `{"comment_id":` + post + `,"target":"role:reviewer","attempt":1,"delivery":"btw","session_id":` + session + `,"envelope_id":` + envelope +
			`,"duplicate":false,"state":"` + state + `","error":` + failure + `,"resolve_error":` + failure + `,"reply_id":null,"created_at":"2026-12-27T10:00:00Z"}`
	}
	messageAttempt := func(session, envelope, state, failure string) string {
		return `{"message_id":` + post + `,"attempt":1,"delivery":"btw","session_id":` + session + `,"envelope_id":` + envelope +
			`,"duplicate":false,"state":"` + state + `","error":` + failure + `,"reply_id":null,"created_at":"2026-12-27T10:00:00Z",` +
			`"requested_by":null,"accepted_at":null,"accepted_as":null}`
	}
	comment := func(mentioned, deliveries string) string {
		return `{"id":` + post + `,"body":"Readable","mentions":[{"target":"role:reviewer","delivery":"btw","session_id":` + mentioned + `},` +
			`{"target":"session:named-in-the-text","delivery":"btw","session_id":"named-in-the-text"}],"deliveries":[` + deliveries + `]}`
	}
	message := func(deliveries string) string {
		return `{"id":` + post + `,"body":"Readable","target":"role:reviewer","deliveries":[` + deliveries + `]}`
	}
	accepted := func(session string) string {
		return `{"message_id":` + post + `,"attempt":1,"session_id":` + session + `,"accepted_as":"user_turn","target":"role:reviewer"}`
	}
	withdrawn := func(session string) string {
		return `{"message_id":` + post + `,"attempt":1,"session_id":` + session + `,"target":"role:reviewer","turn_id":"turn-1"}`
	}
	removal := func(session, by, rest string) string {
		return `{` + session + `"by":` + by + `,"topics":["notifications.dispatch.issue.SHOWN.SHOWN-1.>"],` + rest + `}`
	}
	const person, itself, system = `{"kind":"user","id":"` + accessAdmin + `"}`, `{"kind":"session","id":"HOLDER","project":"PLACE"}`, `{"kind":"system","id":"dispatch"}`
	cases := []recipientEvent{
		{kind: "message.delivery", stored: messageReceipt(holder, `"The holder"`, `"state":"sent"`),
			hidden: messageReceipt(`""`, `""`, `"state":"sent"`), untitled: messageReceipt(holder, `""`, `"state":"sent"`)},
		{kind: "message.delivery", stored: messageReceipt(holder, `"The holder"`, `"state":"failed","error":`+refusal),
			hidden: messageReceipt(`""`, `""`, `"state":"failed","error":`+failed), untitled: messageReceipt(holder, `""`, `"state":"failed","error":`+failed)},
		{kind: "message.delivery", stored: messageReceipt(`""`, `""`, `"state":"failed","error":`+refusal),
			hidden: messageReceipt(`""`, `""`, `"state":"failed","error":`+failed), untitled: messageReceipt(`""`, `""`, `"state":"failed","error":`+failed)},
		{kind: "message.delivery", stored: messageReceipt(holder, `"The holder"`, `"state":"failed","error":"the stream did not answer"`),
			hidden:   messageReceipt(`""`, `""`, `"state":"failed","error":"the stream did not answer"`),
			untitled: messageReceipt(holder, `""`, `"state":"failed","error":"the stream did not answer"`)},
		{kind: "comment.delivery", stored: commentReceipt(holder, `"state":"sent"`), hidden: commentReceipt(`null`, `"state":"sent"`)},
		{kind: "comment.delivery", stored: commentReceipt(holder, `"state":"failed","error":`+refusal),
			hidden: commentReceipt(`null`, `"state":"failed","error":`+failed), untitled: commentReceipt(holder, `"state":"failed","error":`+failed)},
		{kind: "message.accepted", stored: accepted(holder), hidden: accepted(`""`), byHolder: true},
		{kind: "message.withdrawn", stored: withdrawn(holder), hidden: withdrawn(`""`)},
		{kind: "comment.created", stored: `{"id":` + post + `,"body":"Readable","suppressed_route":"role:reviewer","suppressed_route_session_id":` + holder + `}`,
			hidden: `{"id":` + post + `,"body":"Readable","suppressed_route":"role:reviewer"}`},
		{kind: "subscription.remove_requested", stored: removal(`"session_id":`+holder+`,`, person, `"pending":true`), hidden: removal(``, person, `"pending":true`)},
		{kind: "subscription.removed", stored: removal(`"session_id":`+holder+`,`, itself, `"request_event_id":1`), hidden: removal(``, system, `"request_event_id":1`)},
	}
	for _, kind := range []string{
		"comment.created", "comment.answered", "comment.edited", "comment.deleted", "comment.resolved", "comment.reopened", "comment.anchor_refreshed",
		"suggestion.accepted", "suggestion.rejected",
	} {
		cases = append(cases, recipientEvent{kind: kind,
			stored: comment(holder, commentAttempt(holder, envelope, "sent", `null`)+`,`+commentAttempt(holder, `null`, "failed", refusal)),
			hidden: comment(`null`, commentAttempt(`null`, `null`, "sent", `null`)+`,`+commentAttempt(`null`, `null`, "failed", failed))})
	}
	for _, kind := range []string{"message.created", "message.answered", "message.edited", "message.deleted"} {
		cases = append(cases, recipientEvent{kind: kind,
			stored: message(messageAttempt(holder, envelope, "sent", `null`) + `,` + messageAttempt(holder, `null`, "failed", refusal)),
			hidden: message(messageAttempt(`""`, `null`, "sent", `null`) + `,` + messageAttempt(`""`, `null`, "failed", failed))})
	}
	// One kind of each stands for the others where only the title is hidden: the log is one commit, and a live
	// reader's buffer holds liveEventsBuffer events.
	for index := range cases {
		switch event := &cases[index]; {
		case event.kind == "comment.created" && strings.Contains(event.stored, refusal):
			event.untitled = comment(holder, commentAttempt(holder, envelope, "sent", `null`)+`,`+commentAttempt(holder, `null`, "failed", failed))
		case event.kind == "message.created":
			event.untitled = message(messageAttempt(holder, envelope, "sent", `null`) + `,` + messageAttempt(holder, `null`, "failed", failed))
		}
	}
	return cases
}

type recipientEventRow struct {
	ID      int64           `json:"id"`
	Type    string          `json:"type"`
	Actor   model.Actor     `json:"actor"`
	Payload json.RawMessage `json:"payload"`
}

// recipientEventLog is every recipientEvent of two sessions on one issue of the project SHOWN, and those that title
// a third, whose title was written in the project HIDDEN. withheld is an event as it reaches a reader who may not
// see HIDDEN.
type recipientEventLog struct {
	projectEventFixture
	issue       string
	since, last int64
	stored      map[int64]recipientEventRow
	withheld    map[int64]recipientEventRow
	holders     map[int64]string
}

func appendRecipientEvents(t *testing.T, f projectEventFixture) recipientEventLog {
	t.Helper()
	seedExec(t, f.database, "a recipient in the hidden project and two in the shown one", `
		insert into agent_sessions (id, project_key, placed_by_broker, person, target_project_keys)
		values ($1, 'HIDDEN', true, $4, array['HIDDEN']), ($2, 'SHOWN', true, $4, array['SHOWN']), ($3, 'SHOWN', true, $4, array['SHOWN'])
	`, hiddenRecipient, shownRecipient, retitledRecipient, accessOwner)
	for session, project := range map[string]string{shownRecipient: "SHOWN", retitledRecipient: "HIDDEN"} {
		seedExec(t, f.database, "the title that a credential of "+project+" stored for "+session, `
			insert into session_titles (session_id, title, titled_at, writer_actor)
			values ($1, 'The holder', now(), jsonb_build_object('kind', 'session', 'id', $1::text, 'project', $2::text))
		`, session, project)
	}
	log := recipientEventLog{projectEventFixture: f, stored: map[int64]recipientEventRow{}, withheld: map[int64]recipientEventRow{}, holders: map[int64]string{}}
	log.issue = createdIssue(t, "file the addressed issue", f.send(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "SHOWN", "title": "An addressed issue", "force": true}, accessOwner)).Key
	var events []model.Event
	var stored, withheld []recipientEventRow
	var holders []string
	for _, recipient := range []struct {
		id, project string
		withheld    func(event recipientEvent) string
	}{
		{hiddenRecipient, "HIDDEN", func(event recipientEvent) string { return event.hidden }},
		{shownRecipient, "SHOWN", func(event recipientEvent) string { return event.stored }},
		{retitledRecipient, "SHOWN", func(event recipientEvent) string { return event.untitled }},
	} {
		named := strings.NewReplacer("HOLDER", recipient.id, "PLACE", recipient.project)
		for _, event := range recipientEvents() {
			withheldPayload := recipient.withheld(event)
			if withheldPayload == "" {
				continue
			}
			actor := model.Actor{Kind: "user", ID: accessOwner}
			if event.byHolder {
				actor = model.Actor{Kind: "session", ID: recipient.id}
			}
			whole := recipientEventRow{Type: event.kind, Actor: actor, Payload: json.RawMessage(named.Replace(event.stored))}
			part := recipientEventRow{Type: event.kind, Actor: actor, Payload: json.RawMessage(named.Replace(withheldPayload))}
			if event.byHolder && recipient.id == hiddenRecipient {
				part.Actor = model.Actor{Kind: "system", ID: "dispatch"}
			}
			events = append(events, issueOwner(log.issue).event(event.kind, actor, whole.Payload))
			stored, withheld, holders = append(stored, whole), append(withheld, part), append(holders, recipient.id)
		}
	}
	ids := f.appendEvents(t, events...)
	for index, id := range ids {
		log.stored[id], log.withheld[id], log.holders[id] = stored[index], withheld[index], holders[index]
	}
	log.since, log.last = ids[0]-1, ids[len(ids)-1]
	return log
}

// check compares every event of the log with what its reader may see. seesHidden is whether that is every session.
func (log recipientEventLog) check(t *testing.T, got []recipientEventRow, seesHidden bool) {
	t.Helper()
	seen := map[int64]bool{}
	for _, event := range got {
		want, held := log.stored[event.ID]
		if !held {
			continue
		}
		seen[event.ID] = true
		if !seesHidden {
			want = log.withheld[event.ID]
		}
		var payload, expected any
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(want.Payload, &expected); err != nil {
			t.Fatal(err)
		}
		if event.Type != want.Type || !event.Actor.SameAs(want.Actor) || !reflect.DeepEqual(payload, expected) {
			t.Errorf("%s of %s reads\n%s by %+v, want\n%s by %+v", want.Type, log.holders[event.ID], event.Payload, event.Actor, want.Payload, want.Actor)
		}
	}
	if len(seen) != len(log.stored) {
		t.Errorf("the reader got %d of the %d events", len(seen), len(log.stored))
	}
}

func (log recipientEventLog) read(t *testing.T, path, login string) []recipientEventRow {
	t.Helper()
	response := log.send(t, http.MethodGet, path, nil, login)
	requireTaken(t, path+" as "+login, response, http.StatusOK)
	if strings.HasPrefix(path, "/api/v2/") {
		return decodeBody[logPage[recipientEventRow]](t, response).Items
	}
	return decodeBody[[]recipientEventRow](t, response)
}

func (log recipientEventLog) paths() []string {
	return []string{
		fmt.Sprintf("/api/v1/events/log?after=%d&limit=200", log.since), fmt.Sprintf("/api/v2/events?after=%d&limit=200", log.since),
		"/api/v1/issues/" + log.issue + "/events?limit=200", "/api/v2/issues/" + log.issue + "/events?limit=200",
	}
}

func (log recipientEventLog) awaitRead(t *testing.T, path, login string) []recipientEventRow {
	t.Helper()
	return awaitHorizonRead(t, log.database, path, func() []recipientEventRow { return log.read(t, path, login) },
		func(got []recipientEventRow) bool { return len(got) >= len(log.stored) }, func(got []recipientEventRow) string { return fmt.Sprint(len(got), " events") })
}

func TestEventsNameARecipientOnlyToWhoeverSeesIt(t *testing.T) {
	t.Parallel()
	queries := &projectEventQueries{}
	f, _ := newProjectEventFixture(t, queries)
	const elsewhere = "elsewhere@example.com"
	f.project(t, "ELSEWHERE")
	f.makePrivate(t, "ELSEWHERE")
	seedMember(t, f.database, f.deps, elsewhere, "full", "ELSEWHERE")
	server := httptest.NewServer(f.handler)
	testcleanup.Add(t, server.Close)
	dial := func(login string) *socketClient {
		t.Helper()
		return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=recipient-event-test", asUser(login)).
			servedBy(f.database).read()
	}
	readers := map[string]bool{accessRestricted: false, accessFull: false, elsewhere: false, accessOwner: true}
	live := map[string]*socketClient{}
	for login := range readers {
		live[login] = dial(login)
		subscribeEvents(t, live[login], "events", nil)
	}
	log := appendRecipientEvents(t, f)
	readSocket := func(t *testing.T, client *socketClient) []recipientEventRow {
		t.Helper()
		var got []recipientEventRow
		for {
			frame, event := nextEvent(t, client, "events")
			var row recipientEventRow
			if err := json.Unmarshal(frame.Event, &row); err != nil {
				t.Fatal(err)
			}
			got = append(got, row)
			if event.ID == log.last {
				return got
			}
		}
	}
	for login, seesHidden := range readers {
		for _, path := range log.paths() {
			t.Run(login+path, func(t *testing.T) {
				if login == accessRestricted && !strings.Contains(path, "/issues/") {
					wantAccess(t, path+" as "+login, log.send(t, http.MethodGet, path, nil, login), http.StatusForbidden, apicode.RestrictedMember)
					return
				}
				log.check(t, log.awaitRead(t, path, login), seesHidden)
			})
		}
		t.Run(login+"/live", func(t *testing.T) { log.check(t, readSocket(t, live[login]), seesHidden) })
		t.Run(login+"/replay", func(t *testing.T) {
			client := dial(login)
			if start := subscribeEventsStart(t, client, "events", &log.since); !start.ReplayComplete {
				t.Fatalf("the replay left out events: %+v", start)
			}
			log.check(t, readSocket(t, client), seesHidden)
		})
	}
	for _, path := range log.paths() {
		queries.take()
		queries.takeTitles()
		log.read(t, path, accessFull)
		if _, sessions := queries.take(); sessions != 1 {
			t.Errorf("%s reads which sessions its reader sees %d times for one page, want once", path, sessions)
		}
		if titles := queries.takeTitles(); titles != 1 {
			t.Errorf("%s reads the titles of its sessions %d times for one page, want once", path, titles)
		}
	}
}

func TestEventsNameEveryRecipientWhileEverythingIsPublic(t *testing.T) {
	t.Parallel()
	queries := &projectEventQueries{}
	f := projectEventFixture{newAccessFixture(t, testServerOptions{lifetime: t.Context(), tracer: queries})}
	f.project(t, "SHOWN")
	f.project(t, "HIDDEN")
	log := appendRecipientEvents(t, f)
	for _, path := range log.paths() {
		t.Run(path, func(t *testing.T) {
			queries.take()
			queries.takeTitles()
			log.check(t, log.awaitRead(t, path, accessFull), true)
			if people, sessions := queries.take(); people != 0 || sessions != 0 {
				t.Errorf("the page reads the known people %d times and the sessions %d times, want no read of the reader", people, sessions)
			}
			if titles := queries.takeTitles(); titles != 0 {
				t.Errorf("the page reads the titles of its sessions %d times, want never", titles)
			}
		})
	}
}

func TestAKeptEventListForgetsARecipientThatBecomesHidden(t *testing.T) {
	t.Parallel()
	f, _ := newProjectEventFixture(t, nil)
	const recipient = "a-recipient-recorded-later"
	issue := createdIssue(t, "file the addressed issue", f.send(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "SHOWN", "title": "An addressed issue", "force": true}, accessOwner)).Key
	f.appendEvents(t, issueOwner(issue).event("message.withdrawn", model.Actor{Kind: "user", ID: accessOwner}, model.MessageWithdrawnEventPayload{
		MessageID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", Attempt: 1, SessionID: recipient, Target: "role:reviewer", TurnID: "turn-1",
	}))
	paths := []string{"/api/v1/issues/" + issue + "/events", "/api/v2/issues/" + issue + "/events"}
	etags := map[string]string{}
	for _, path := range paths {
		first := listRead(t, f.handler, path, listReadOptions{login: accessFull})
		if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), recipient) {
			t.Fatalf("%s answers %d %s before the session is recorded, want it named", path, first.Code, first.Body)
		}
		etags[path] = first.Header().Get("ETag")
		if again := listRead(t, f.handler, path, listReadOptions{login: accessFull, etag: etags[path]}); again.Code != http.StatusNotModified {
			t.Fatalf("an unchanged %s answers %d, want 304", path, again.Code)
		}
	}
	seedExec(t, f.database, "record the recipient in the hidden project", `
		insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys) values ($1, 'HIDDEN', true, array['HIDDEN'])
	`, recipient)
	for _, path := range paths {
		changed := listRead(t, f.handler, path, listReadOptions{login: accessFull, etag: etags[path]})
		if changed.Code != http.StatusOK || strings.Contains(changed.Body.String(), recipient) || !strings.Contains(changed.Body.String(), `"session_id":""`) {
			t.Errorf("%s answers %d %s once its recipient is hidden, want 200 without the session", path, changed.Code, changed.Body)
		}
	}
}
