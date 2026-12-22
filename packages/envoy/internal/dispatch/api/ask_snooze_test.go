package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// inboxSnoozes reads one login's inbox as the id -> snoozed_until map the SPA partitions from.
// A listed row with no snooze carries a JSON null, which decodes to the zero-value pointer.
func inboxSnoozes(t *testing.T, handler http.Handler, login string) map[string]*string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s inbox: status=%d body=%s", login, response.Code, response.Body.String())
	}
	rows := decodeBody[[]struct {
		ID           string  `json:"id"`
		SnoozedUntil *string `json:"snoozed_until"`
	}](t, response)
	snoozes := map[string]*string{}
	for _, row := range rows {
		snoozes[row.ID] = row.SnoozedUntil
	}
	return snoozes
}

func createSnoozeAsk(t *testing.T, handler http.Handler, target, question string) string {
	t.Helper()
	response := sessionRequest(t, handler, http.MethodPost, target, map[string]any{
		"question": question, "actor": sessionActor(),
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("create ask on %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	return decodeBody[model.Ask](t, response).ID
}

func askReadSnooze(t *testing.T, handler http.Handler, askID, login string) json.RawMessage {
	t.Helper()
	target := "/api/v1/asks/" + askID
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s as %q: status=%d body=%s", target, login, response.Code, response.Body.String())
	}
	if scope := response.Header().Get("Cache-Control"); scope != "private, no-store" {
		t.Fatalf("ask read with a private mark carried Cache-Control %q", scope)
	}
	mark := decodeBody[map[string]json.RawMessage](t, response)["mark"]
	if mark == nil {
		return nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(mark, &fields); err != nil {
		t.Fatalf("decode ask mark: %v", err)
	}
	return fields["snoozed_until"]
}

func TestIssueAskThreadsReturnOnlyTheCurrentPersonsSnooze(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Viewer's issue ask threads", "spec")
	list := "/api/v1/issues/" + issue.Key + "/asks"
	snoozed := createSnoozeAsk(t, handler, list, "Snoozed question")
	clear := createSnoozeAsk(t, handler, list, "Unsnoozed question")
	until := time.Now().UTC().Add(3 * time.Hour).Truncate(time.Millisecond)
	saved := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/asks/"+snoozed+"/snooze",
		map[string]string{"snoozed_until": until.Format(time.RFC3339Nano)}, "alice")
	if saved.Code != http.StatusOK {
		t.Fatalf("save snooze: %d %s", saved.Code, saved.Body)
	}

	cut := url.QueryEscape(time.Now().UTC().Format(time.RFC3339Nano))
	for _, tc := range []struct {
		name, query, login string
		marked, paged      bool
	}{
		{name: "unpaged owner", query: "?thread=1", login: "alice", marked: true},
		{name: "paged owner", query: "?thread=1&order=activity", login: "alice", marked: true, paged: true},
		{name: "other reader", query: "?thread=1", login: "bob", marked: true},
		{name: "session", query: "?thread=1"},
		{name: "at a cut", query: "?thread=1&as_of=" + cut, login: "alice"},
		{name: "bare", login: "alice"},
		{name: "bare page", query: "?order=activity", login: "alice", paged: true},
		{name: "open list owner", query: "?state=open", login: "alice", marked: true},
		{name: "open list other reader", query: "?state=open", login: "bob", marked: true},
		{name: "open list session", query: "?state=open"},
		{name: "open list at a cut", query: "?state=open&as_of=" + cut, login: "alice"},
		{name: "open page without threads", query: "?state=open&order=activity", login: "alice", paged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var response *httptest.ResponseRecorder
			if tc.login == "" {
				response = sessionRequest(t, handler, http.MethodGet, list+tc.query, nil)
			} else {
				response = dispatchRequest(t, handler, http.MethodGet, list+tc.query, nil, tc.login)
			}
			if response.Code != http.StatusOK {
				t.Fatalf("read issue asks: %d %s", response.Code, response.Body)
			}
			if header := response.Header().Get("Cache-Control"); tc.marked && header != "private, no-store" {
				t.Errorf("Cache-Control = %q, want private, no-store", header)
			}
			var rows []map[string]json.RawMessage
			if tc.paged {
				rows = decodeBody[struct {
					Threads []map[string]json.RawMessage `json:"threads"`
				}](t, response).Threads
			} else {
				rows = decodeBody[[]map[string]json.RawMessage](t, response)
			}
			found := make(map[string]bool, len(rows))
			for _, row := range rows {
				var id string
				if err := json.Unmarshal(row["id"], &id); err != nil {
					t.Fatal(err)
				}
				found[id] = true
				if _, present := row["thread"]; present != strings.Contains(tc.query, "thread=1") {
					t.Errorf("%s: thread presence = %t for %s", id, present, tc.query)
				}
				raw, present := row["mark"]
				if present != tc.marked {
					t.Errorf("%s: mark = %s, want presence %t", id, raw, tc.marked)
					continue
				}
				if !present {
					continue
				}
				var mark map[string]json.RawMessage
				if err := json.Unmarshal(raw, &mark); err != nil {
					t.Fatal(err)
				}
				stamp := mark["snoozed_until"]
				if id == snoozed && tc.login == "alice" {
					var moment string
					if err := json.Unmarshal(stamp, &moment); err != nil || !parseTimestamp(t, moment).Equal(until) {
						t.Errorf("%s: snoozed_until = %s, want %s", id, stamp, until)
					}
				} else if string(stamp) != "null" {
					t.Errorf("%s: snoozed_until = %s, want explicit null", id, stamp)
				}
			}
			if len(rows) != 2 || !found[snoozed] || !found[clear] {
				t.Fatalf("expected both asks, got %v", found)
			}
		})
	}
}

// Snoozing is a viewer's own mark on an ask. It moves rather than accumulating, reaches no
// other login, and is cleared by the un-snooze. The Inbox and the single-ask read agree for
// both issue and document asks.
func TestAskSnoozeSurfacesOnTheSnoozersInboxOnly(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create CORE project: status=%d body=%s", response.Code, response.Body.String())
	}
	issueResponse := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "CORE", "title": "Issue",
	}, "alice")
	if issueResponse.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", issueResponse.Code, issueResponse.Body.String())
	}
	issue := decodeBody[model.Issue](t, issueResponse)
	issueAsk := createSnoozeAsk(t, handler, "/api/v1/issues/"+issue.Key+"/asks", "Issue question")
	artifact := createProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")
	documentAsk := createSnoozeAsk(t, handler, "/api/v1/artifacts/"+artifact.ID+"/asks", "Document question")

	before := inboxSnoozes(t, handler, "alice")
	if got, listed := before[issueAsk]; !listed || got != nil {
		t.Fatalf("issue ask before any snooze: listed=%t snoozed_until=%v, want listed and null", listed, got)
	}

	until := time.Now().UTC().Add(3 * time.Hour).Truncate(time.Millisecond)
	for _, askID := range []string{issueAsk, documentAsk} {
		saved := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/asks/"+askID+"/snooze", map[string]any{
			"snoozed_until": until.Format(time.RFC3339Nano),
		}, "alice")
		if saved.Code != http.StatusOK {
			t.Fatalf("snooze %s: status=%d body=%s", askID, saved.Code, saved.Body.String())
		}
		if got := decodeBody[userAskSnooze](t, saved); !parseTimestamp(t, got.SnoozedUntil).Equal(until) {
			t.Fatalf("snooze %s answered %q, want %s", askID, got.SnoozedUntil, until.Format(time.RFC3339Nano))
		}
	}

	snoozed := inboxSnoozes(t, handler, "alice")
	for _, askID := range []string{issueAsk, documentAsk} {
		got, listed := snoozed[askID]
		if !listed {
			t.Fatalf("snoozed ask %s left Alice's inbox; a snooze is surfaced, never filtered", askID)
		}
		if got == nil || !parseTimestamp(t, *got).Equal(until) {
			t.Fatalf("inbox snoozed_until for %s = %v, want %s", askID, got, until.Format(time.RFC3339Nano))
		}
		mark := askReadSnooze(t, handler, askID, "alice")
		var stamp string
		if err := json.Unmarshal(mark, &stamp); err != nil || !parseTimestamp(t, stamp).Equal(until) {
			t.Fatalf("Alice's ask read snooze for %s = %s, want %s", askID, mark, until.Format(time.RFC3339Nano))
		}
		if got := askReadSnooze(t, handler, askID, "bob"); string(got) != "null" {
			t.Fatalf("Bob's ask read snooze for %s = %s, want explicit null", askID, got)
		}
	}
	withoutPerson := sessionRequest(t, handler, http.MethodGet, "/api/v1/asks/"+issueAsk, nil)
	if withoutPerson.Code != http.StatusOK {
		t.Fatalf("session's ask read: status=%d body=%s", withoutPerson.Code, withoutPerson.Body.String())
	}
	if _, present := decodeBody[map[string]json.RawMessage](t, withoutPerson)["mark"]; present {
		t.Fatal("ask read without the person scope carried a private mark")
	}
	for _, version := range []string{"v1", "v2"} {
		path := referenceReadsOf(version, "/api/v1/asks/"+issueAsk)
		batch := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if batch.Code != http.StatusOK || batch.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("%s ask batch: status=%d Cache-Control=%q, want 200 and private, no-store", version, batch.Code, batch.Header().Get("Cache-Control"))
		}
	}

	// Snoozing again moves the moment; the row stays one row.
	later := until.Add(24 * time.Hour)
	if moved := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/asks/"+issueAsk+"/snooze", map[string]any{
		"snoozed_until": later.Format(time.RFC3339Nano),
	}, "alice"); moved.Code != http.StatusOK {
		t.Fatalf("re-snooze: status=%d body=%s", moved.Code, moved.Body.String())
	}
	moved := inboxSnoozes(t, handler, "alice")
	if len(moved) != 2 {
		t.Fatalf("Alice's inbox has %d rows after a re-snooze, want 2", len(moved))
	}
	if got := moved[issueAsk]; got == nil || !parseTimestamp(t, *got).Equal(later) {
		t.Fatalf("inbox snoozed_until after a re-snooze = %v, want %s", got, later.Format(time.RFC3339Nano))
	}

	for id, got := range inboxSnoozes(t, handler, "bob") {
		if got != nil {
			t.Fatalf("Alice's snooze reached Bob's inbox on %s: %q", id, *got)
		}
	}

	cleared := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/me/asks/"+issueAsk+"/snooze", nil, "alice")
	if cleared.Code != http.StatusNoContent {
		t.Fatalf("un-snooze: status=%d body=%s", cleared.Code, cleared.Body.String())
	}
	if got := inboxSnoozes(t, handler, "alice")[issueAsk]; got != nil {
		t.Fatalf("inbox snoozed_until after an un-snooze = %q, want null", *got)
	}
	if got := askReadSnooze(t, handler, issueAsk, "alice"); string(got) != "null" {
		t.Fatalf("ask read after an un-snooze = %s, want explicit null", got)
	}
	// Un-snoozing a row nobody snoozed is the state the caller asked for.
	if repeated := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/me/asks/"+issueAsk+"/snooze", nil, "alice"); repeated.Code != http.StatusNoContent {
		t.Fatalf("repeated un-snooze: status=%d body=%s", repeated.Code, repeated.Body.String())
	}
}

// Every identity names a person by lowercase email, whatever casing the identity header carried,
// so one person reaching the API under two spellings holds one snooze, not two, and un-snoozes
// under either.
func TestAskSnoozeHoldsOnePersonUnderAnyCasing(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Casing", "spec")
	askID := createSnoozeAsk(t, handler, "/api/v1/issues/"+issue.Key+"/asks", "Which approach?")
	until := time.Now().UTC().Add(4 * time.Hour).Truncate(time.Millisecond)

	// Written under a mixed-case header.
	if saved := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/asks/"+askID+"/snooze", map[string]any{
		"snoozed_until": until.Format(time.RFC3339Nano),
	}, "Alice"); saved.Code != http.StatusOK {
		t.Fatalf("snooze as Alice: status=%d body=%s", saved.Code, saved.Body.String())
	}
	for _, login := range []string{"Alice", "alice"} {
		got, listed := inboxSnoozes(t, handler, login)[askID]
		if !listed {
			t.Fatalf("%s's inbox does not list the ask", login)
		}
		if got == nil || !parseTimestamp(t, *got).Equal(until) {
			t.Fatalf("snoozed_until read back as %s = %v, want %s", login, got, until.Format(time.RFC3339Nano))
		}
	}

	// The un-snooze is issued under the mixed-case header too, and clears the one snooze.
	if cleared := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/me/asks/"+askID+"/snooze", nil, "Alice"); cleared.Code != http.StatusNoContent {
		t.Fatalf("un-snooze as Alice: status=%d body=%s", cleared.Code, cleared.Body.String())
	}
	if got := inboxSnoozes(t, handler, "alice")[askID]; got != nil {
		t.Fatalf("snoozed_until after an un-snooze under the mixed-case header = %q, want null", *got)
	}
}

// A snooze moves only its writer's Inbox, so only that person's other tabs and devices hear of
// it: each snooze and un-snooze of an issue's or a project document's ask appends a
// user_state.updated that carries exactly the writer's login and `changed: ["snoozed"]`. Every
// signed-in feed replays it, so it names neither the ask nor the writer's issue state, nor
// anyone else - not even another person holding a snooze on the same row. A write that moves
// nothing announces nothing.
func TestAskSnoozeAnnouncesItselfToItsWriterAlone(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createReferenceAPIProject(t, handler, "CORE")
	issue := createReferenceAPIIssue(t, handler, "CORE")
	issueAsk := createSnoozeAsk(t, handler, "/api/v1/issues/"+issue.Key+"/asks", "Issue question")
	document := createProjectDocument(t, handler, "CORE", "Runbook", "# Runbook\n")
	documentAsk := createSnoozeAsk(t, handler, "/api/v1/artifacts/"+document.ID+"/asks", "Document question")
	until := time.Now().UTC().Add(3 * time.Hour).Truncate(time.Millisecond)
	snooze := func(askID, login string, at time.Time) {
		t.Helper()
		if response := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/asks/"+askID+"/snooze", map[string]any{
			"snoozed_until": at.Format(time.RFC3339Nano),
		}, login); response.Code != http.StatusOK {
			t.Fatalf("%s snoozes %s: status=%d body=%s", login, askID, response.Code, response.Body.String())
		}
	}
	unsnooze := func(askID string) {
		t.Helper()
		if response := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/me/asks/"+askID+"/snooze", nil, "alice"); response.Code != http.StatusNoContent {
			t.Fatalf("alice un-snoozes %s: status=%d body=%s", askID, response.Code, response.Body.String())
		}
	}
	// Bob holds his own snooze on both rows and his own pin on the issue, so a payload that
	// carried anyone else's state would name him.
	snooze(issueAsk, "bob", until.Add(time.Hour))
	snooze(documentAsk, "bob", until.Add(time.Hour))
	if response := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+issue.Key+"/state", map[string]any{"pinned": true}, "bob"); response.Code != http.StatusOK {
		t.Fatalf("bob pins the issue: status=%d body=%s", response.Code, response.Body.String())
	}

	requireAnnounced := func(write, askID string) {
		t.Helper()
		var project string
		var issueKey *string
		var payload []byte
		if err := database.Pool.QueryRow(context.Background(), `
			select project_key, issue_key, payload from events where type = 'user_state.updated' order by id desc limit 1
		`).Scan(&project, &issueKey, &payload); err != nil {
			t.Fatalf("read the %s event: %v", write, err)
		}
		var event map[string]any
		if err := json.Unmarshal(payload, &event); err != nil {
			t.Fatalf("decode the %s event %s: %v", write, payload, err)
		}
		changed, _ := event["changed"].([]any)
		if len(event) != 2 || event["login"] != "alice" || len(changed) != 1 || changed[0] != "snoozed" {
			t.Fatalf("%s of %s announced %s, want exactly alice's login and changed [snoozed]", write, askID, payload)
		}
		if strings.Contains(string(payload), askID) {
			t.Fatalf("%s of %s names the ask: %s", write, askID, payload)
		}
		if project != "CORE" || issueKey != nil {
			t.Fatalf("%s of %s is owned by project %q issue %v, want project CORE as every user_state.updated", write, askID, project, issueKey)
		}
		if strings.Contains(string(payload), "bob") {
			t.Fatalf("%s of %s names another person: %s", write, askID, payload)
		}
	}
	for _, askID := range []string{issueAsk, documentAsk} {
		before := countEvents(t, database, "user_state.updated")
		snooze(askID, "alice", until)
		requireAnnounced("a snooze", askID)
		snooze(askID, "alice", until)
		if got := countEvents(t, database, "user_state.updated"); got != before+1 {
			t.Fatalf("a snooze to the moment %s already holds appended an event: %d events, want %d", askID, got, before+1)
		}
		unsnooze(askID)
		requireAnnounced("an un-snooze", askID)
		unsnooze(askID)
		if got := countEvents(t, database, "user_state.updated"); got != before+2 {
			t.Fatalf("an un-snooze of %s nobody holds appended an event: %d events, want %d", askID, got, before+2)
		}
	}
}

// The snooze window is absolute: an agent replying to a snoozed ask hands the turn back to
// the human, and the row must still carry its unchanged snooze so the Inbox keeps it folded
// away. Only the moment passing or an explicit un-snooze brings it back.
func TestAgentReplyLeavesASnoozeIntact(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Snoozed", "spec")
	askID := createSnoozeAsk(t, handler, "/api/v1/issues/"+issue.Key+"/asks", "Which approach?")
	// The reader defers it while the agent still owes the next move.
	if noted := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Working on it.", "ask_id": askID, "turn": "agent", "actor": sessionActor(),
	}); noted.Code != http.StatusCreated {
		t.Fatalf("progress note: status=%d body=%s", noted.Code, noted.Body.String())
	}
	until := time.Now().UTC().Add(6 * time.Hour).Truncate(time.Millisecond)
	if saved := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/asks/"+askID+"/snooze", map[string]any{
		"snoozed_until": until.Format(time.RFC3339Nano),
	}, "alice"); saved.Code != http.StatusOK {
		t.Fatalf("snooze: status=%d body=%s", saved.Code, saved.Body.String())
	}

	// The agent answers back: the turn is the reader's again.
	if reply := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Here is what I found.", "ask_id": askID, "actor": sessionActor(),
	}); reply.Code != http.StatusCreated {
		t.Fatalf("agent reply: status=%d body=%s", reply.Code, reply.Body.String())
	}

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read inbox: status=%d body=%s", response.Code, response.Body.String())
	}
	rows := decodeBody[[]struct {
		ID           string  `json:"id"`
		WaitingOn    string  `json:"waiting_on"`
		SnoozedUntil *string `json:"snoozed_until"`
	}](t, response)
	if len(rows) != 1 || rows[0].ID != askID {
		t.Fatalf("inbox rows = %#v, want the one snoozed ask", rows)
	}
	if rows[0].WaitingOn != "human" {
		t.Fatalf("waiting_on after the agent's reply = %q, want human", rows[0].WaitingOn)
	}
	if rows[0].SnoozedUntil == nil || !parseTimestamp(t, *rows[0].SnoozedUntil).Equal(until) {
		t.Fatalf("snoozed_until after the agent's reply = %v, want the unchanged %s",
			rows[0].SnoozedUntil, until.Format(time.RFC3339Nano))
	}
}

// Nothing sweeps user_ask_snooze, so a snooze whose moment has passed must read back as the
// ordinary row it is: still listed, carrying the moment the reader compares against now.
func TestInboxSurfacesASnoozeWhoseMomentHasPassed(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create CORE project: status=%d body=%s", response.Code, response.Body.String())
	}
	issueResponse := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "CORE", "title": "Issue",
	}, "alice")
	if issueResponse.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", issueResponse.Code, issueResponse.Body.String())
	}
	issue := decodeBody[model.Issue](t, issueResponse)
	askID := createSnoozeAsk(t, handler, "/api/v1/issues/"+issue.Key+"/asks", "Issue question")

	// The route refuses a past moment, so only time can produce one: write it directly.
	lapsed := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into user_ask_snooze (login, ask_id, snoozed_until) values ($1, $2, $3)
	`, "alice", askID, lapsed); err != nil {
		t.Fatalf("record a lapsed snooze: %v", err)
	}

	got, listed := inboxSnoozes(t, handler, "alice")[askID]
	if !listed {
		t.Fatal("a row whose snooze has passed left the inbox; the server never filters on the snooze")
	}
	if got == nil || !parseTimestamp(t, *got).Equal(lapsed) {
		t.Fatalf("inbox snoozed_until for a lapsed snooze = %v, want %s", got, lapsed.Format(time.RFC3339Nano))
	}
}

func TestAskSnoozeRefusesBadInputAndACredentialWithoutThePersonScope(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create CORE project: status=%d body=%s", response.Code, response.Body.String())
	}
	issueResponse := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "CORE", "title": "Issue",
	}, "alice")
	if issueResponse.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", issueResponse.Code, issueResponse.Body.String())
	}
	issue := decodeBody[model.Issue](t, issueResponse)
	askID := createSnoozeAsk(t, handler, "/api/v1/issues/"+issue.Key+"/asks", "Issue question")
	future := time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano)

	for _, probe := range []struct {
		name   string
		askID  string
		body   any
		status int
		code   string
	}{
		{"a non-uuid ask id", "CORE-1", map[string]any{"snoozed_until": future}, http.StatusBadRequest, "ASK_ID_INPUT"},
		{"an ask that does not exist", "00000000-0000-4000-8000-000000000000", map[string]any{"snoozed_until": future}, http.StatusNotFound, "NOT_FOUND"},
		{"no snoozed_until", askID, map[string]any{}, http.StatusBadRequest, "SNOOZE_INPUT"},
		{"a blank snoozed_until", askID, map[string]any{"snoozed_until": ""}, http.StatusBadRequest, "SNOOZE_INPUT"},
		{"a malformed snoozed_until", askID, map[string]any{"snoozed_until": "tomorrow"}, http.StatusBadRequest, "SNOOZE_INPUT"},
		{"a snoozed_until in the past", askID, map[string]any{
			"snoozed_until": time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano),
		}, http.StatusBadRequest, "SNOOZE_INPUT"},
	} {
		response := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/asks/"+probe.askID+"/snooze", probe.body, "alice")
		if response.Code != probe.status {
			t.Fatalf("snooze with %s: status=%d body=%s, want %d", probe.name, response.Code, response.Body.String(), probe.status)
		}
		if got := decodeBody[struct {
			Code string `json:"code"`
		}](t, response); got.Code != probe.code {
			t.Fatalf("snooze with %s: code=%q, want %q", probe.name, got.Code, probe.code)
		}
	}

	// The inbox needs the person scope, so the snooze that folds one of its rows away needs it
	// too, and the deployment's shared token holds none.
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		response := sessionRequest(t, handler, method, "/api/v1/me/asks/"+askID+"/snooze", map[string]any{
			"snoozed_until": future,
		})
		if response.Code != http.StatusForbidden {
			t.Fatalf("session %s snooze: status=%d body=%s, want 403", method, response.Code, response.Body.String())
		}
	}
	// A non-uuid id is refused on the un-snooze too, before it reaches a uuid column.
	if response := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/me/asks/CORE-1/snooze", nil, "alice"); response.Code != http.StatusBadRequest {
		t.Fatalf("un-snooze a non-uuid ask: status=%d body=%s, want 400", response.Code, response.Body.String())
	}
}
