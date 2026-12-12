package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type myAnswerRowRead struct {
	Kind     string           `json:"kind"`
	At       string           `json:"at"`
	AskID    string           `json:"ask_id"`
	Ref      string           `json:"ref"`
	Question string           `json:"question"`
	AskKind  string           `json:"ask_kind"`
	AskState string           `json:"ask_state"`
	EditedAt *string          `json:"edited_at"`
	Owner    openAskOwner     `json:"owner"`
	Answer   *model.AskAnswer `json:"answer"`
	Current  bool             `json:"current"`
	Reply    *struct {
		ID   string `json:"id"`
		Body string `json:"body"`
	} `json:"reply"`
	Priority         *int    `json:"priority"`
	ResolvedPriority *int    `json:"resolved_priority"`
	PriorityFrom     *string `json:"priority_from"`
	Urgency          string  `json:"urgency"`
	WaitingOnPerson  string  `json:"waiting_on_person"`
	BlockID          *string `json:"block_id"`
}

type myAnswersRead struct {
	Rows   []myAnswerRowRead `json:"rows"`
	Total  int               `json:"total"`
	Limit  int               `json:"limit"`
	Offset int               `json:"offset"`
}

// myAnswerV1OnlyKeys are the keys a GET /api/v1/me/answers row (displaymodel.MyAnswerRow) adds to
// the frozen v2 row (displaymodel.MyAnswerItem): the ask's issue context and what the Inbox
// narrows an ask by. The v2 schema MyAnswerRow is closed (additionalProperties: false), so a
// reader of GET /api/v2/me/answers that refuses an unknown property refuses a row with any of them.
var myAnswerV1OnlyKeys = []string{
	"project", "root",
	"priority", "resolved_priority", "priority_from", "urgency", "waiting_on_person", "block_id",
}

// requireNoV1OnlyAnswerKeys fails the test for each key of myAnswerV1OnlyKeys that an item of a
// GET /api/v2/me/answers page carries; body is that page, printed with each failure.
func requireNoV1OnlyAnswerKeys(t *testing.T, items []map[string]any, body string) {
	t.Helper()
	for _, item := range items {
		for _, key := range myAnswerV1OnlyKeys {
			if _, present := item[key]; present {
				t.Errorf("the v2 row of ask %v carries v1's %q, which the closed v2 MyAnswerRow refuses: v2=%s", item["ask_id"], key, body)
			}
		}
	}
}

func createAnswerListAsk(t *testing.T, handler http.Handler, issueKey, question string) model.Ask {
	t.Helper()
	created := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/asks", map[string]any{
		"question": question,
		"actor":    sessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create ask %q: status=%d body=%s", question, created.Code, created.Body.String())
	}
	return decodeBody[model.Ask](t, created)
}

func createAnswerListIssue(t *testing.T, handler http.Handler, title string) model.Issue {
	t.Helper()
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST",
		"title":   title,
		"spec":    "A spec",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue %q: status=%d body=%s", title, created.Code, created.Body.String())
	}
	return decodeBody[model.Issue](t, created)
}

func getMyAnswers(t *testing.T, handler http.Handler, login, query string) myAnswersRead {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/answers"+query, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("list my answers: status=%d body=%s", response.Code, response.Body.String())
	}
	return decodeBody[myAnswersRead](t, response)
}

func TestListMyAnswersReturnsOwnAnswersAndRepliesNewestFirst(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	firstIssue := createInteractionIssue(t, handler, "TEST", "First answer", "A spec")
	secondIssue := createAnswerListIssue(t, handler, "Second answer")
	thirdIssue := createAnswerListIssue(t, handler, "Reply only")
	firstAsk := createAnswerListAsk(t, handler, firstIssue.Key, "First question")
	secondAsk := createAnswerListAsk(t, handler, secondIssue.Key, "Second question")
	thirdAsk := createAnswerListAsk(t, handler, thirdIssue.Key, "Reply question")

	for _, answer := range []struct {
		ask   model.Ask
		login string
		text  string
	}{
		{firstAsk, "alice", "First answer."},
		{secondAsk, "alice", "Second answer."},
		{createAnswerListAsk(t, handler, thirdIssue.Key, "Bob question"), "bob", "Bob answer."},
	} {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+answer.ask.ID+"/answer", map[string]any{
			"text": answer.text,
		}, answer.login)
		if response.Code != http.StatusOK {
			t.Fatalf("answer %q: status=%d body=%s", answer.ask.Question, response.Code, response.Body.String())
		}
	}
	replied := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+thirdIssue.Key+"/comments", map[string]string{
		"ask_id": thirdAsk.ID,
		"body":   "Alice's reply.",
	}, "alice")
	if replied.Code != http.StatusCreated {
		t.Fatalf("write ask reply: status=%d body=%s", replied.Code, replied.Body.String())
	}

	answers := getMyAnswers(t, handler, "alice", "")
	if answers.Total != 3 || len(answers.Rows) != 3 || answers.Limit != 50 || answers.Offset != 0 {
		t.Fatalf("answer page = %#v, want three default-page rows", answers)
	}
	if got := []string{answers.Rows[0].Kind, answers.Rows[1].AskID, answers.Rows[2].AskID}; strings.Join(got, ",") != "reply,"+secondAsk.ID+","+firstAsk.ID {
		t.Fatalf("answer order = %v, want reply, second answer, first answer", got)
	}
	if reply := answers.Rows[0].Reply; reply == nil || reply.Body != "Alice's reply." {
		t.Fatalf("reply row = %#v", answers.Rows[0])
	}
	for _, row := range answers.Rows[1:] {
		if row.Kind != "answer" || row.Answer == nil || !row.Current || row.Answer.User != "alice" {
			t.Fatalf("answer row = %#v, want Alice current answer", row)
		}
		// An issue ask's ref is the SPA's item route: the bare issue page reads no `?ask=`, so a
		// caller following `/issues/KEY?ask=ID` would land on the issue and not the ask.
		if row.Owner.Issue == nil || row.Ref != "/issues/"+row.Owner.Issue.Key+"/asks/"+row.AskID {
			t.Fatalf("answer owner/ref = %#v, want the ask's item route", row)
		}
	}
	for _, row := range answers.Rows {
		if row.Question == "Bob question" {
			t.Fatalf("Bob's answer leaked into Alice's page: %#v", row)
		}
	}

	page := getMyAnswers(t, handler, "alice", "?limit=1&offset=1")
	if page.Total != 3 || page.Limit != 1 || page.Offset != 1 || len(page.Rows) != 1 || page.Rows[0].AskID != secondAsk.ID {
		t.Fatalf("answer page at offset one = %#v", page)
	}
	if invalid := dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/answers?limit=0", nil, "alice"); invalid.Code != http.StatusBadRequest || !strings.Contains(invalid.Body.String(), `"code":"INVALID_QUERY"`) {
		t.Fatalf("invalid answer page: status=%d body=%s", invalid.Code, invalid.Body.String())
	}
	// The page is the calling person's own, so the deployment's shared token, which holds no
	// scope, is turned away, and Alice's own token reads the three rows her browser reads.
	if bearer := sessionRequest(t, handler, http.MethodGet, "/api/v1/me/answers", nil); bearer.Code != http.StatusForbidden ||
		!strings.Contains(bearer.Body.String(), `"code":"`+apicode.OAuthScopeRequired.V1Name()+`"`) {
		t.Fatalf("the shared token's answer page: status=%d body=%s, want 403 %s", bearer.Code, bearer.Body.String(), apicode.OAuthScopeRequired.V1Name())
	}
	own := agentRequest(t, handler, http.MethodGet, "/api/v1/me/answers", nil,
		personalTokenHolding(t, database, model.ScopePerson))
	if own.Code != http.StatusOK {
		t.Fatalf("Alice's own token reading her answer page: status=%d body=%s", own.Code, own.Body.String())
	}
	if read := decodeBody[myAnswersRead](t, own); read.Total != 3 {
		t.Fatalf("Alice's own token read %d answers, want her three", read.Total)
	}
}

// TestListMyAnswersListsAnAnswerStoredInAnotherCase holds both halves of
// GET /api/v1/me/answers to the one canonicalisation of who a person is (R14) on a row an
// earlier build stored: such a row keeps the case its login was written in, and no backfill
// rewrites it, so the read compares the stored login through user_threads_login, as
// model.CanonicalLogin reads the caller. Alice answers one ask and replies on another, and both
// rows are then restated under "Alice", in case only, as a build before sign-in lower-cased
// every login stored them: the answer's ask.answered event in its actor and its answer, and the
// reply's author. Alice's page lists both.
func TestListMyAnswersListsAnAnswerStoredInAnotherCase(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Answers stored in another case", "A spec")
	answeredAsk := createAnswerListAsk(t, handler, issue.Key, "Answered under another case")
	repliedAsk := createAnswerListAsk(t, handler, issue.Key, "Replied to under another case")
	if answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+answeredAsk.ID+"/answer",
		map[string]string{"text": "Alice's answer, stored as an earlier build spelled her login."}, "alice"); answered.Code != http.StatusOK {
		t.Fatalf("answer the ask: status=%d body=%s", answered.Code, answered.Body.String())
	}
	replied := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]string{
		"ask_id": repliedAsk.ID,
		"body":   "Alice's reply, stored as an earlier build spelled her login.",
	}, "alice")
	if replied.Code != http.StatusCreated {
		t.Fatalf("write ask reply: status=%d body=%s", replied.Code, replied.Body.String())
	}
	reply := decodeBody[model.Comment](t, replied)

	moved, err := database.Pool.Exec(context.Background(),
		`update events set actor = jsonb_set(actor, '{id}', '"Alice"'),
		        payload = jsonb_set(payload, '{answer,user}', '"Alice"')
		 where type = 'ask.answered' and payload->>'id' = $1`, answeredAsk.ID)
	if err != nil {
		t.Fatalf("store the answer under \"Alice\": %v", err)
	}
	if moved.RowsAffected() != 1 {
		t.Fatalf("restated %d ask.answered event(s) of ask %s, want the one the answer appended", moved.RowsAffected(), answeredAsk.ID)
	}
	if moved, err := database.Pool.Exec(context.Background(),
		`update comments set author = jsonb_set(author, '{id}', '"Alice"') where id = $1`, reply.ID); err != nil {
		t.Fatalf("store the reply under \"Alice\": %v", err)
	} else if moved.RowsAffected() != 1 {
		t.Fatalf("restated %d comment(s) with id %s, want the reply", moved.RowsAffected(), reply.ID)
	}

	answers := getMyAnswers(t, handler, "alice", "")
	var replies, answersToAsk int
	for _, row := range answers.Rows {
		switch {
		case row.Kind == "reply" && row.Reply != nil && row.Reply.ID == reply.ID:
			replies++
		case row.Kind == "answer" && row.AskID == answeredAsk.ID:
			answersToAsk++
		}
	}
	// Each half is held on its own, so a read that drops one half's rows names that half, and the
	// counts are held apart from both: the total, and the rows the page lists.
	if replies != 1 {
		t.Errorf("alice's answers = %#v, want her one reply %s, stored under \"Alice\" by an earlier build", answers, reply.ID)
	}
	if answersToAsk != 1 {
		t.Errorf("alice's answers = %#v, want her one answer to ask %s, stored under \"Alice\" by an earlier build", answers, answeredAsk.ID)
	}
	if answers.Total != 2 {
		t.Errorf("alice's answers hold %d row(s) in total, want 2: her one reply and her one answer", answers.Total)
	}
	if len(answers.Rows) != 2 {
		t.Errorf("alice's answers list %d row(s) on the page, want 2: her one reply and her one answer", len(answers.Rows))
	}
}

func TestListMyAnswersIncludesDocumentAnswers(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	if created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key":  "TEST",
		"name": "Test project",
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", created.Code, created.Body.String())
	}
	document := createProjectDocument(t, handler, "TEST", "Runbook", "# Runbook\n")
	created := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
		"question": "Document question",
		"actor":    sessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create document ask: status=%d body=%s", created.Code, created.Body.String())
	}
	ask := decodeBody[model.Ask](t, created)
	if answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]string{"text": "Document answer."}, "alice"); answered.Code != http.StatusOK {
		t.Fatalf("answer document ask: status=%d body=%s", answered.Code, answered.Body.String())
	}

	answers := getMyAnswers(t, handler, "alice", "")
	if len(answers.Rows) != 1 {
		t.Fatalf("document answers = %#v", answers)
	}
	row := answers.Rows[0]
	if row.Owner.Document == nil || row.Owner.Document.Project != "TEST" || row.Owner.Document.Slug != document.Slug || row.Ref != "/projects/TEST/documents/"+document.Slug+"?ask="+ask.ID {
		t.Fatalf("document answer owner/ref = %#v", row)
	}
}

func TestListMyAnswersCollapsesRestoredAnswerEvents(t *testing.T) {
	t.Parallel()
	handler, database := blockAskHandler(t)
	issue, askID := seedBlockAsk(t, handler, "Restored answer", "decision", transportAsk, "Which transport?")
	before := readBlockAsk(t, handler, askID)
	if answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
		"selected":           []string{"REST"},
		"expected_edited_at": before.EditedAt,
	}, "alice"); answered.Code != http.StatusOK {
		t.Fatalf("answer block ask: status=%d body=%s", answered.Code, answered.Body.String())
	}
	if deleted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "delete", "block": "decision"}},
	}, "bob"); deleted.Code != http.StatusOK {
		t.Fatalf("delete answered block: status=%d body=%s", deleted.Code, deleted.Body.String())
	}
	settleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-delete")
	// Current settlement leaves an answered row when its block is deleted. Rows written before that
	// rule can still hold settlement's retraction while their answer survives only in events.
	if _, err := database.Pool.Exec(context.Background(), `
		update asks
		set state = 'resolved', answer = null,
		    resolution = jsonb_build_object(
		      'kind', 'retracted',
		      'reason', 'removed from the document in version 3',
		      'actor', jsonb_build_object('kind', 'system', 'id', 'document-settlement'),
		      'at', now()
		    )
		where id = $1
	`, askID); err != nil {
		t.Fatalf("seed legacy settlement retraction: %v", err)
	}
	if restored := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": transportAsk}},
	}, "bob"); restored.Code != http.StatusOK {
		t.Fatalf("restore answered block: status=%d body=%s", restored.Code, restored.Body.String())
	}
	settleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-restore")

	var answeredEvents []askEvent
	for _, event := range issueAskEvents(t, handler, issue.Key) {
		if event.Type == "ask.answered" && event.Payload.ID == askID {
			answeredEvents = append(answeredEvents, event)
		}
	}
	if len(answeredEvents) != 2 {
		t.Fatalf("ask.answered events = %d, want initial answer and restoration", len(answeredEvents))
	}
	// The restoration records no new answer: it says so (restored), so a reader of the event that
	// takes an ask.answered for a person's answer — the Legion daemon waking a root — does not.
	if answeredEvents[0].Payload.Restored || !answeredEvents[1].Payload.Restored {
		t.Fatalf("restored flags = %t, %t; want the answer unmarked and the restoration marked", answeredEvents[0].Payload.Restored, answeredEvents[1].Payload.Restored)
	}
	if bob := getMyAnswers(t, handler, "bob", ""); len(bob.Rows) != 0 {
		t.Fatalf("restorer got an answer row: %#v", bob.Rows)
	}
	alice := getMyAnswers(t, handler, "alice", "")
	if len(alice.Rows) != 1 || alice.Rows[0].AskID != askID || !alice.Rows[0].Current {
		t.Fatalf("restored answer rows = %#v, want Alice's one current answer", alice.Rows)
	}
}

func TestListMyAnswersMarksAChangedAnswerAsNoLongerCurrent(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Changed answer page", "A spec")
	ask := createChangeableAsk(t, handler, issue.Key)
	first := answerAskForChange(t, handler, ask.ID, "alice", "Ship", nil)
	if first.Answer == nil {
		t.Fatal("first answer is missing")
	}
	firstAt := timestampValue(first.Answer.At)
	answerAskForChange(t, handler, ask.ID, "alice", "Hold", &firstAt)

	answers := getMyAnswers(t, handler, "alice", "")
	if answers.Total != 2 || len(answers.Rows) != 2 {
		t.Fatalf("changed answer page = %#v, want both answers", answers)
	}
	newest, earlier := answers.Rows[0], answers.Rows[1]
	if newest.Answer == nil || newest.Answer.Selected[0] != "Hold" || !newest.Current {
		t.Fatalf("newest answer row = %#v, want current Hold", newest)
	}
	if earlier.Answer == nil || earlier.Answer.Selected[0] != "Ship" || earlier.Current {
		t.Fatalf("earlier answer row = %#v, want replaced Ship", earlier)
	}
}

// TestListMyAnswersCarriesWhatTheInboxNarrowsAnAskBy holds each answer row to what the Inbox's
// Done narrows an answered ask by (the panels design's 6.8), read as the Inbox's own read reads an
// ask row: the priority the ask's issue resolves to through its parents, with the issue's own
// priority and the issue the resolved one comes from; the ask's urgency; and the person it waits
// on, whoever it was handed to. A reply row carries the same, since it is a row of the same ask.
// An ask on an issue that resolves no priority leaves the three priority fields out, and an ask in
// no decision block leaves its block out. GET /api/v2/me/answers lists the same rows with none of
// these keys, since its row is the frozen v2 row, which a strict v2 reader reads.
func TestListMyAnswersCarriesWhatTheInboxNarrowsAnAskBy(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	parent := createInteractionIssue(t, handler, "TEST", "Narrowing parent", "A spec")
	setIssuePriority(t, handler, parent.Key, 1)
	child := createChildIssue(t, handler, "TEST", parent.Key, "A child spec")
	plain := createAnswerListIssue(t, handler, "Narrowing plain")
	inherited := createAnswerListAsk(t, handler, child.Key, "Inherited question")
	if edited := sessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+inherited.ID, map[string]any{
		"actor": sessionActor(), "urgency": "high",
	}); edited.Code != http.StatusOK {
		t.Fatalf("raise the ask's urgency: status=%d body=%s", edited.Code, edited.Body.String())
	}
	handAskOn(t, handler, inherited.ID, "bob", "alice")
	unprioritised := createAnswerListAsk(t, handler, plain.Key, "Plain question")
	// Raising the urgency is an edit of the ask, so each answer names the revision it read, as the
	// card does.
	for _, ask := range []model.Ask{inherited, unprioritised} {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]any{
			"text": "An answer.", "expected_edited_at": readBlockAsk(t, handler, ask.ID).EditedAt,
		}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("answer %q: status=%d body=%s", ask.Question, response.Code, response.Body.String())
		}
	}
	replied := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+child.Key+"/comments", map[string]string{
		"ask_id": inherited.ID,
		"body":   "A reply on the inherited ask.",
	}, "alice")
	if replied.Code != http.StatusCreated {
		t.Fatalf("write ask reply: status=%d body=%s", replied.Code, replied.Body.String())
	}

	answers := getMyAnswers(t, handler, "alice", "")
	if len(answers.Rows) != 3 {
		t.Fatalf("answer page = %#v, want two answers and a reply", answers)
	}
	for _, row := range answers.Rows {
		if row.BlockID != nil {
			t.Errorf("row %#v carries a block, want none for an ask in no decision block", row)
		}
		switch row.AskID {
		case inherited.ID:
			if row.Priority != nil || row.ResolvedPriority == nil || *row.ResolvedPriority != 1 ||
				row.PriorityFrom == nil || *row.PriorityFrom != parent.Key {
				t.Errorf("%s row of the child's ask: priority=%v resolved=%v from=%v, want none of its own and P1 from %s",
					row.Kind, row.Priority, row.ResolvedPriority, row.PriorityFrom, parent.Key)
			}
			if row.Urgency != "high" || row.WaitingOnPerson != "bob" {
				t.Errorf("%s row of the child's ask: urgency=%q person=%q, want high and bob", row.Kind, row.Urgency, row.WaitingOnPerson)
			}
		case unprioritised.ID:
			if row.Priority != nil || row.ResolvedPriority != nil || row.PriorityFrom != nil {
				t.Errorf("row of the plain ask: priority=%v resolved=%v from=%v, want all three left out",
					row.Priority, row.ResolvedPriority, row.PriorityFrom)
			}
			if row.Urgency == "" || row.WaitingOnPerson == "" {
				t.Errorf("row of the plain ask: urgency=%q person=%q, want the ask's own and its issue's holder", row.Urgency, row.WaitingOnPerson)
			}
		default:
			t.Errorf("row %#v names an ask this test did not answer", row)
		}
	}
	// The v1 rows above carry resolved_priority, priority_from, urgency and waiting_on_person, so a
	// v2 row that shared the v1 fields would carry those keys too.
	v2 := dispatchRequest(t, handler, http.MethodGet, "/api/v2/me/answers", nil, "alice")
	if v2.Code != http.StatusOK {
		t.Fatalf("list my answers in v2: status=%d body=%s", v2.Code, v2.Body.String())
	}
	var frozen struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(v2.Body.Bytes(), &frozen); err != nil {
		t.Fatal(err)
	}
	if len(frozen.Items) != len(answers.Rows) {
		t.Fatalf("v2 answer page = %s, want the %d rows v1 lists", v2.Body, len(answers.Rows))
	}
	requireNoV1OnlyAnswerKeys(t, frozen.Items, v2.Body.String())
}

// TestUserThreadsLoginReadsALoginAsCanonicalLoginDoes holds the one canonicalisation of who a
// person is (R14) on the SQL side: user_threads_login, which both halves of
// GET /api/v1/me/answers compare a stored author by (api/answers.go), lowercases a login and
// trims the ASCII white space around it, as model.CanonicalLogin reads the caller in Go. Every
// sign-in path stores a login in that form already (identity.HeaderIdentity, the dev sign-in and
// the sign-in rules), so no writer stores "Alice " and the answers tests above write the logins
// people sign in with, TestListMyAnswersListsAnAnswerStoredInAnotherCase restating its rows in
// the case alone, as an earlier build stored them; the trim is the function's own, and it is held
// here, on the function alone.
func TestUserThreadsLoginReadsALoginAsCanonicalLoginDoes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, login := range []string{"alice", "Alice ", " ALICE@Example.COM\t", "\n\v\f\ralice\r\n"} {
		var read string
		if err := database.Pool.QueryRow(context.Background(), `select user_threads_login($1)`, login).Scan(&read); err != nil {
			t.Fatalf("user_threads_login(%q): %v", login, err)
		}
		if want := model.CanonicalLogin(login); read != want {
			t.Errorf("user_threads_login(%q) = %q, want %q, the login model.CanonicalLogin reads", login, read, want)
		}
	}
}

// The filters must select before counting and paging, and must not confuse a token's
// recorded act with the credential used to read the page.
type answerFilterFixture struct {
	handler                  http.Handler
	root, child, leaf, other string
	asks                     []model.Ask
}

func newAnswerFilterFixture(t *testing.T) answerFilterFixture {
	t.Helper()
	handler, database := newTestHandlerWithStore(t)
	root := createInteractionIssue(t, handler, "TEST", "Filter root", "A spec")
	child := createAnswerListIssue(t, handler, "Filter child")
	leaf := createAnswerListIssue(t, handler, "Filter leaf")
	other := createInteractionIssue(t, handler, "OTHER", "Other project", "A spec")
	for _, link := range [][2]string{{child.Key, root.Key}, {leaf.Key, child.Key}} {
		if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+link[0], map[string]any{"parent": link[1]}, "alice"); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"parent":"`+link[1]+`"`) {
			t.Fatalf("parent: %d %s", response.Code, response.Body)
		}
	}
	token := mintPersonalToken(t, handler, "alice", "decision-reader", []string{model.ScopePerson})
	f := answerFilterFixture{handler: handler, root: root.Key, child: child.Key, leaf: leaf.Key, other: other.Key}
	for index, key := range []string{root.Key, child.Key, leaf.Key, other.Key} {
		ask := createAnswerListAsk(t, handler, key, fmt.Sprintf("Filter question %d", index))
		var answered *httptest.ResponseRecorder
		if index == 1 || index == 3 {
			answered = answerAsToken(t, handler, ask.ID, token.Token, "", map[string]any{"text": "Recorded answer"})
		} else {
			answered = dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]any{"text": "Recorded answer"}, "alice")
		}
		if answered.Code != http.StatusOK {
			t.Fatalf("answer: %d %s", answered.Code, answered.Body)
		}
		f.asks = append(f.asks, ask)
	}
	document := createProjectDocument(t, handler, "OTHER", "Filter document", "# Filter document\n")
	created := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{"question": "Document filter question", "actor": sessionActor()})
	if created.Code != http.StatusCreated {
		t.Fatalf("document ask: %d %s", created.Code, created.Body)
	}
	docAsk := decodeBody[model.Ask](t, created)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+docAsk.ID+"/answer", map[string]any{"text": "Document answer"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("document answer: %d %s", response.Code, response.Body)
	}
	f.asks = append(f.asks, docAsk)
	// Times are fixture state, not the wall clock. Both halves of the list must use
	// the recorded write's time, not the ask's creation or current answer time.
	for index, ask := range f.asks {
		at := time.Date(2026, 1, index+1, 12, 0, 0, 0, time.UTC)
		if _, err := database.Pool.Exec(context.Background(), `update events set created_at=$2 where type='ask.answered' and payload->>'id'=$1`, ask.ID, at); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f answerFilterFixture) require(t *testing.T, query string, indices ...int) {
	t.Helper()
	response := dispatchRequest(t, f.handler, http.MethodGet, "/api/v1/me/answers"+query, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("%s: %d %s", query, response.Code, response.Body)
	}
	page := decodeBody[myAnswersRead](t, response)
	if len(page.Rows) != len(indices) || page.Total != len(indices) {
		t.Fatalf("%s: rows=%d total=%d want %d: %s", query, len(page.Rows), page.Total, len(indices), response.Body)
	}
	for index, row := range page.Rows {
		if row.AskID != f.asks[indices[index]].ID {
			t.Fatalf("%s row %d = %+v want %s", query, index, row, f.asks[indices[index]].ID)
		}
	}
}

func TestMyAnswersFiltersByProject(t *testing.T) {
	t.Parallel()
	f := newAnswerFilterFixture(t)
	f.require(t, "?project=TEST", 2, 1, 0)
	f.require(t, "?project=OTHER", 4, 3)
	f.require(t, "?project=TEST&project=OTHER", 4, 3, 2, 1, 0)
	f.require(t, "?project=NONE")
	f.require(t, "?project=TEST&root="+f.child+"&through_token=yes", 1)
	page := getMyAnswers(t, f.handler, "alice", "?project=TEST&limit=1&offset=1")
	if page.Total != 3 || len(page.Rows) != 1 || page.Rows[0].AskID != f.asks[1].ID {
		t.Fatalf("filter before paging: %+v", page)
	}
}

func TestMyAnswersFiltersByRoot(t *testing.T) {
	t.Parallel()
	f := newAnswerFilterFixture(t)
	f.require(t, "?root="+f.root, 2, 1, 0)
	f.require(t, "?root="+f.child, 2, 1)
	f.require(t, "?root=TEST-999999")
	f.require(t, "?root="+f.child+"&project=OTHER")
	f.require(t, "?root="+f.child+"&through_token=no", 2)
}

func TestMyAnswersFiltersByThroughToken(t *testing.T) {
	t.Parallel()
	f := newAnswerFilterFixture(t)
	f.require(t, "?through_token=yes", 3, 1)
	f.require(t, "?through_token=no", 4, 2, 0)
	f.require(t, "?through_token=decision-reader", 3, 1)
	f.require(t, "?through_token=absent")
	f.require(t, "?through_token=decision-reader&project=TEST", 1)
}

func TestMyAnswersFiltersByTime(t *testing.T) {
	t.Parallel()
	f := newAnswerFilterFixture(t)
	f.require(t, "?since=2026-01-03T12:00:00Z", 4, 3, 2)
	f.require(t, "?until=2026-01-02T12:00:00Z", 1, 0)
	f.require(t, "?since=2026-01-03T12:00:00.000000001Z", 4, 3)
	f.require(t, "?until=2026-01-03T11:59:59.999999999Z", 1, 0)
	f.require(t, "?since=2026-01-03T12:00:00.000000001Z&until=2026-01-03T12:00:00.000000999Z")
	f.require(t, "?since=2026-01-02T12:00:00Z&until=2026-01-03T12:00:00Z", 2, 1)
	f.require(t, "?since=2027-01-01T00:00:00Z")
	f.require(t, "?project=TEST&root="+f.root+"&through_token=yes&since=2026-01-02T12:00:00Z&until=2026-01-03T12:00:00Z", 1)
	for _, query := range []string{"?since=yesterday", "?until=tomorrow", "?since=2026-01-03T12:00:00Z&until=2026-01-02T12:00:00Z"} {
		response := dispatchRequest(t, f.handler, http.MethodGet, "/api/v1/me/answers"+query, nil, "alice")
		if response.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", query, response.Code, response.Body)
		}
	}
}

func TestMyAnswersUnfilteredUnchanged(t *testing.T) {
	t.Parallel()
	f := newAnswerFilterFixture(t)
	f.require(t, "", 4, 3, 2, 1, 0)
	v1 := dispatchRequest(t, f.handler, http.MethodGet, "/api/v1/me/answers", nil, "alice")
	v2 := dispatchRequest(t, f.handler, http.MethodGet, "/api/v2/me/answers", nil, "alice")
	var old struct {
		Items []map[string]any `json:"items"`
		Total int              `json:"total"`
	}
	var current struct {
		Rows  []map[string]any `json:"rows"`
		Total int              `json:"total"`
	}
	if err := json.Unmarshal(v1.Body.Bytes(), &current); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(v2.Body.Bytes(), &old); err != nil {
		t.Fatal(err)
	}
	// Each key the projection drops from a v1 row is one the v2 row must not carry, so the
	// comparison below still sees every difference in a field both rows share.
	requireNoV1OnlyAnswerKeys(t, old.Items, v2.Body.String())
	for _, row := range current.Rows {
		for _, key := range myAnswerV1OnlyKeys {
			delete(row, key)
		}
	}
	if !reflect.DeepEqual(current.Rows, old.Items) || current.Total != old.Total {
		t.Fatalf("v1's existing properties differ from the frozen v2 row: v1=%s v2=%s", v1.Body, v2.Body)
	}
	response := dispatchRequest(t, f.handler, http.MethodGet, "/api/v1/me/answers?project=TEST", nil, "alice")
	var read struct {
		Rows []struct {
			Project string `json:"project"`
			Root    string `json:"root"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatal(err)
	}
	if len(read.Rows) != 3 || read.Rows[0].Project != "TEST" || read.Rows[0].Root != f.root {
		t.Fatalf("filtered issue metadata: %s", response.Body)
	}
}

func TestMyAnswersFiltersIncludeReplies(t *testing.T) {
	t.Parallel()
	f := newAnswerFilterFixture(t)
	posted := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.root+"/comments", map[string]any{
		"ask_id": f.asks[0].ID, "body": "A reply in the tree",
	}, "alice")
	if posted.Code != http.StatusCreated {
		t.Fatalf("reply: %d %s", posted.Code, posted.Body)
	}
	reply := decodeBody[model.Comment](t, posted)
	outside := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.other+"/comments", map[string]any{
		"ask_id": f.asks[3].ID, "body": "A later reply outside the tree",
	}, "alice")
	if outside.Code != http.StatusCreated {
		t.Fatalf("outside reply: %d %s", outside.Code, outside.Body)
	}
	query := "?project=TEST&root=" + f.root + "&through_token=no&since=" + url.QueryEscape(reply.CreatedAt.Format(time.RFC3339Nano))
	page := getMyAnswers(t, f.handler, "alice", query)
	if page.Total != 1 || len(page.Rows) != 1 || page.Rows[0].Kind != "reply" || page.Rows[0].Reply == nil || page.Rows[0].Reply.ID != reply.ID {
		t.Fatalf("reply filters: %+v", page)
	}
}
