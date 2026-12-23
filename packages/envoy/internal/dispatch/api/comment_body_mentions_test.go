package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func partyListener(t *testing.T) (*httptest.Server, func() []map[string]any) {
	t.Helper()
	var mutex sync.Mutex
	sent := []map[string]any{}
	const session = `{"session_id":"s1","title":"planner","capabilities":["aside","btw","steer"]}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			_, _ = w.Write([]byte(session))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte("[" + session + "]"))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/reviewer":
			_, _ = w.Write([]byte(`{"role":"reviewer","holder":"s1","title":"planner","capabilities":["aside","btw","steer"]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var input map[string]any
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Errorf("decode send: %v", err)
			}
			mutex.Lock()
			sent = append(sent, input)
			mutex.Unlock()
			_, _ = w.Write([]byte(`{"event_id":"party-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	return server, func() []map[string]any {
		mutex.Lock()
		defer mutex.Unlock()
		return append([]map[string]any(nil), sent...)
	}
}

func TestCommentBodyMentionDelivers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body string
	}{
		{"a mention and its sentence", "[planner](dispatch://agent/s1) please look."},
		{"a word typed straight after a mention's address", "[@Bob](dispatch://agent/s1)hello"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener, sends := partyListener(t)
			defer listener.Close()
			handler, database := newTargetedMessageHandler(t, listener.URL)
			issue := createInteractionIssue(t, handler, "TEST", "Body mention", "before")

			created := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
				"body": tc.body, "delivery": "btw",
			}))
			read := readCommentThread(t, handler, created.ID).Comment
			if read.Body != tc.body {
				t.Fatalf("%s: stored body = %q, want %q", tc.name, read.Body, tc.body)
			}
			if len(created.Mentions) != 1 || created.Mentions[0].Target != "session:s1" ||
				created.Mentions[0].Delivery != "btw" {
				t.Fatalf("%s: body mention = %#v, want one btw mention of session:s1", tc.name, created.Mentions)
			}
			attempts := settledCommentDeliveries(t, database, created.ID)
			if len(attempts) != 1 || attempts[0].Target != "session:s1" || attempts[0].State != "sent" ||
				attempts[0].Delivery != "btw" {
				t.Fatalf("%s: body delivery = %#v, want one sent btw attempt of session:s1", tc.name, attempts)
			}
			if len(sends()) != 1 {
				t.Fatalf("%s: sends = %#v, want one", tc.name, sends())
			}
		})
	}
}

func TestCommentBodyMentionRepeatDeliversOnce(t *testing.T) {
	t.Parallel()
	listener, sends := partyListener(t)
	defer listener.Close()
	handler, database := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Repeated party", "before")

	created := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "[planner](dispatch://agent/s1) and [planner](dispatch://agent/s1) again.",
	}))
	if len(created.Mentions) != 1 || created.Mentions[0].Target != "session:s1" {
		t.Fatalf("repeated party = %#v, want one mention", created.Mentions)
	}
	if attempts := settledCommentDeliveries(t, database, created.ID); len(attempts) != 1 {
		t.Fatalf("repeated party deliveries = %#v, want one", attempts)
	}
	if len(sends()) != 1 {
		t.Fatalf("sends = %#v, want one", sends())
	}
}

func TestCommentArrayAndBodyNameOneParty(t *testing.T) {
	t.Parallel()
	listener, sends := partyListener(t)
	defer listener.Close()
	handler, database := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Array and body", "before")

	created := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body":     "[planner](dispatch://agent/s1) please look.",
		"mentions": []map[string]any{{"target": "session:s1"}},
	}))
	attempts := settledCommentDeliveries(t, database, created.ID)
	if len(created.Mentions) != 1 || len(attempts) != 1 || len(sends()) != 1 {
		t.Fatalf("array and body = %#v / %#v / %#v, want one of each",
			created.Mentions, attempts, sends())
	}
}

func TestCommentMentionsArrayStillServed(t *testing.T) {
	t.Parallel()
	listener, sends := partyListener(t)
	defer listener.Close()
	handler, database := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Array caller", "before")

	created := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body":     "Nothing in these words names anybody.",
		"mentions": []map[string]any{{"target": "session:s1"}},
		"delivery": "aside",
	}))
	attempts := settledCommentDeliveries(t, database, created.ID)
	if len(created.Mentions) != 1 || created.Mentions[0].Delivery != "aside" ||
		len(attempts) != 1 || attempts[0].State != "sent" {
		t.Fatalf("array caller = %#v / %#v", created.Mentions, attempts)
	}
	if len(sends()) != 1 {
		t.Fatalf("sends = %#v, want one", sends())
	}
}

func TestCommentBodyPersonDoesNotCountTowardTheCap(t *testing.T) {
	t.Parallel()
	listener, _ := partyListener(t)
	defer listener.Close()
	handler, _ := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Person and the cap", "before")

	words := []string{"[Alice](dispatch://person/alice@example.com)"}
	for index := range 10 {
		words = append(words, fmt.Sprintf("[r%d](dispatch://role/r%d)", index, index))
	}
	response := postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": strings.Join(words, " "),
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("ten parties and a person: status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestCommentPartySetRefusals(t *testing.T) {
	t.Parallel()
	listener, sends := partyListener(t)
	defer listener.Close()
	handler, _ := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Party refusals", "before")

	eleven := make([]string, 0, 11)
	for index := range 11 {
		eleven = append(eleven, fmt.Sprintf("[r%d](dispatch://role/r%d)", index, index))
	}
	for _, tc := range []struct {
		name   string
		input  map[string]any
		reason string
	}{
		{
			"a delivery mode with no party named anywhere",
			map[string]any{"body": "Nobody at all.", "delivery": "btw"},
			"delivery requires mentions",
		},
		{
			"more delivering parties in the body than the cap",
			map[string]any{"body": strings.Join(eleven, " ")},
			"mentions allow at most 10 targets",
		},
		{
			"a delivery mode outside the three, on a party the body names",
			map[string]any{"body": "[planner](dispatch://agent/s1)", "delivery": "interrupt"},
			"delivery must be one of btw, aside, steer",
		},
		{
			"an array target of no known form, beside a party the body names",
			map[string]any{
				"body":     "[planner](dispatch://agent/s1)",
				"mentions": []map[string]any{{"target": "agent:s1"}},
			},
			"mention target must be role:",
		},
		{
			"an array that repeats one of its own targets",
			map[string]any{
				"body":     "[planner](dispatch://agent/s1)",
				"mentions": []map[string]any{{"target": "role:reviewer"}, {"target": "role:reviewer"}},
			},
			"mentions must not repeat a target",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := postMentionedComment(t, handler, issue.Key, tc.input)
			if response.Code != http.StatusBadRequest ||
				!strings.Contains(response.Body.String(), `"code":"MENTION_INPUT"`) ||
				!strings.Contains(response.Body.String(), tc.reason) {
				t.Fatalf("%s: status=%d body=%s", tc.name, response.Code, response.Body.String())
			}
			if rows := countCommentRows(t, handler, issue.Key); rows != 0 {
				t.Fatalf("%s: the issue holds %d comments, want none", tc.name, rows)
			}
			if len(sends()) != 0 {
				t.Fatalf("%s: sends = %#v, want none", tc.name, sends())
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestCommentBodyRoleTokensAreTheRouteRoleTokens(t *testing.T) {
	t.Parallel()
	for _, token := range []string{"reviewer", "rev-2", "r", "9", "Reviewer", "sre_oncall", "rev.2", ""} {
		found := text.Extract("Waiting on dispatch://role/"+token+" today.", text.Origins{})
		named := len(found) == 1 && found[0].Kind == "role" && found[0].ID == token
		_, err := model.ParseRoute("role:" + token)
		if named != (err == nil) {
			t.Errorf("role token %q: the grammar names a role %v, ParseRoute takes the route %v",
				token, named, err == nil)
		}
	}
}

func TestCommentEditChangesWhoItNamesAndCommitsTheAddedMentionsIntent(t *testing.T) {
	t.Parallel()
	listener, sends := partyListener(t)
	defer listener.Close()
	handler, database := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Edited mention", "before")

	created := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Nobody yet.",
	}))
	if len(sends()) != 0 {
		t.Fatalf("sends before the edit = %#v, want none", sends())
	}
	body := "[planner](dispatch://agent/s1) please look."
	read := editMentionedComment(t, handler, created.ID, body)
	if read.Body != body {
		t.Fatalf("edited body = %q", read.Body)
	}
	if len(read.Mentions) != 1 || read.Mentions[0].Target != "session:s1" ||
		read.Mentions[0].Delivery != "steer" {
		t.Fatalf("the edit's mentions = %#v, want one steer mention of session:s1", read.Mentions)
	}
	if len(read.Deliveries) != 1 || read.Deliveries[0].Target != "session:s1" ||
		read.Deliveries[0].Attempt != 1 {
		t.Fatalf("the edit's attempts = %#v, want attempt 1 of session:s1", read.Deliveries)
	}
	intents := intentsOf(t, database, created.ID)
	if len(intents) != 1 || intents[0].Target != "session:s1" || intents[0].Attempt != 1 ||
		intents[0].Reason != model.IntentReasonMention || intents[0].PostKind != model.IntentPostComment {
		t.Fatalf("the edit's delivery intents = %#v, want one mention intent of session:s1, attempt 1", intents)
	}
	attempts := settledCommentDeliveries(t, database, created.ID)
	if len(attempts) != 1 || attempts[0].Target != "session:s1" || attempts[0].State != "sent" {
		t.Fatalf("the edited comment's attempts = %#v, want one sent attempt of session:s1", attempts)
	}
	if len(sends()) != 1 {
		t.Fatalf("sends after the edit = %#v, want the relay's one send of the mention the edit added", sends())
	}
}

func TestCommentBodyMentionInCodeIsNeverDelivered(t *testing.T) {
	t.Parallel()
	listener, sends := partyListener(t)
	defer listener.Close()
	handler, _ := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Party in code", "before")

	for _, tc := range []struct {
		name string
		body string
	}{
		{"a fenced code block", "Run this:\n\n```\ndispatch://agent/s1\n```"},
		{"an indented code block", "Run this:\n\n    dispatch://agent/s1\n"},
		{"a code span", "The address `dispatch://agent/s1` names the planner."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			created := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key,
				map[string]any{"body": tc.body}))
			if len(created.Mentions) != 0 || len(created.Deliveries) != 0 {
				t.Fatalf("%s = %#v / %#v, want neither", tc.name, created.Mentions, created.Deliveries)
			}
			if read := readCommentThread(t, handler, created.ID).Comment; len(read.Deliveries) != 0 {
				t.Fatalf("%s deliveries = %#v, want none", tc.name, read.Deliveries)
			}
		})
	}
	if len(sends()) != 0 {
		t.Fatalf("sends = %#v, want none", sends())
	}
}

func TestCommentBodyMentionInCodeNamesNobodyForDelivery(t *testing.T) {
	t.Parallel()
	listener, _ := partyListener(t)
	defer listener.Close()
	handler, _ := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Code and delivery", "before")

	for _, tc := range []struct {
		name string
		body string
	}{
		{"an agent in a fenced block", "```\ndispatch://agent/s1\n```"},
		{"a role in a code span", "Write `dispatch://role/reviewer` here."},
		{"a person in a code span", "Write `dispatch://person/alice@example.com` here."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := postMentionedComment(t, handler, issue.Key,
				map[string]any{"body": tc.body, "delivery": "btw"})
			if response.Code != http.StatusBadRequest ||
				!strings.Contains(response.Body.String(), `"code":"MENTION_INPUT"`) ||
				!strings.Contains(response.Body.String(), "delivery requires mentions") {
				t.Fatalf("%s: status=%d body=%s", tc.name, response.Code, response.Body.String())
			}
		})
	}
}

func TestCommentBodyMentionInCodeDoesNotCountTowardTheCap(t *testing.T) {
	t.Parallel()
	listener, _ := partyListener(t)
	defer listener.Close()
	handler, _ := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Code and the cap", "before")

	words := []string{"`dispatch://role/spelled-out`"}
	for index := range 10 {
		words = append(words, fmt.Sprintf("[r%d](dispatch://role/r%d)", index, index))
	}
	response := postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": strings.Join(words, " "),
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("ten parties and one in code: status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestCommentBodyMentionOutsideCodeStillDelivers(t *testing.T) {
	t.Parallel()
	listener, sends := partyListener(t)
	defer listener.Close()
	handler, database := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Code and prose", "before")

	created := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "The address is `dispatch://agent/s1`, so [planner](dispatch://agent/s1) please look.",
	}))
	if len(created.Mentions) != 1 || created.Mentions[0].Target != "session:s1" {
		t.Fatalf("code and prose = %#v, want one mention of session:s1", created.Mentions)
	}
	attempts := settledCommentDeliveries(t, database, created.ID)
	if len(attempts) != 1 || attempts[0].Target != "session:s1" || attempts[0].State != "sent" {
		t.Fatalf("code and prose deliveries = %#v, want one sent attempt of session:s1", attempts)
	}
	if len(sends()) != 1 {
		t.Fatalf("sends = %#v, want one", sends())
	}
}

func TestCommentPartiesOfNamesThePersonByKind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		body    string
		targets []string
		people  []string
		named   bool
		refused bool
	}{
		{"an agent", "[p](dispatch://agent/s1) please look.", []string{"session:s1"}, nil, true, false},
		{"a role", "[r](dispatch://role/reviewer) please look.", []string{"role:reviewer"}, nil, true, false},
		{"a person mention", "[@Alice](dispatch://person/alice@example.com) should see this.", nil, []string{"alice@example.com"}, true, false},
		{"a person citation", "[Alice](dispatch://person/alice@example.com) wrote this.", nil, nil, true, false},
		{"an agent address no route reaches", "[x](dispatch://agent/a.b) please look.", nil, nil, false, true},
		{"an agent address in a code span", "`dispatch://agent/s1` names nobody.", nil, nil, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parties, err := commentPartiesOf(commentInput{}, text.ExtractAt(tc.body, text.Origins{}))
			if (err != nil) != tc.refused {
				t.Fatalf("commentPartiesOf(%q) error = %v, want refusal: %v", tc.body, err, tc.refused)
			}
			if err != nil {
				return
			}
			if !slices.Equal(parties.targets, tc.targets) || !slices.Equal(parties.people, tc.people) ||
				parties.named != tc.named {
				t.Errorf("commentPartiesOf(%q) = %#v / people %#v / named %v, want %#v / people %#v / named %v",
					tc.body, parties.targets, parties.people, parties.named, tc.targets, tc.people, tc.named)
			}
		})
	}
}

func TestCommentPartiesOfKeepsEachPersonsLoginOnceInOrder(t *testing.T) {
	t.Parallel()
	body := "[Bob wrote this](dispatch://person/bob@example.com), [@Bob](dispatch://person/bob@example.com), " +
		"[@Alice](dispatch://person/alice@example.com) and [@Bob again](dispatch://person/bob@example.com) should see this."
	parties, err := commentPartiesOf(commentInput{}, text.ExtractAt(body, text.Origins{}))
	if err != nil {
		t.Fatalf("commentPartiesOf(%q) = %v", body, err)
	}
	if want := []string{"bob@example.com", "alice@example.com"}; !slices.Equal(parties.people, want) {
		t.Fatalf("people = %#v, want %#v: each login once, in the order the body names them", parties.people, want)
	}
	if len(parties.targets) != 0 {
		t.Fatalf("targets = %#v, want none: nothing is delivered to a person", parties.targets)
	}
}

func TestCommentBodyNamingTwoPeopleDeliversToNeither(t *testing.T) {
	t.Parallel()
	listener, sends := partyListener(t)
	defer listener.Close()
	handler, _ := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Two people", "before")

	created := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "[@Bob](dispatch://person/bob@example.com), [@Alice](dispatch://person/alice@example.com) " +
			"and [@Bob again](dispatch://person/bob@example.com) should see this.",
		"delivery": "btw",
	}))
	if len(created.Mentions) != 0 || len(created.Deliveries) != 0 {
		t.Fatalf("two people = %#v / %#v, want neither delivered to", created.Mentions, created.Deliveries)
	}
	if len(sends()) != 0 {
		t.Fatalf("sends = %#v, want none", sends())
	}
}
