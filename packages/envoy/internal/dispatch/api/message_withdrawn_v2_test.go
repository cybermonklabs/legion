package api

// message_withdrawn_v2_test.go holds R9 of dispatch://INFRA-4771 (check c-withdrawn-at): each
// /api/v2 read that answers a message's delivery attempts answers withdrawn_at on the attempt a
// stop withdrew, the value the /api/v1 message reads answer from the same column, and no
// withdrawn_at member on an attempt no stop withdrew; at a cut it answers the member only from the
// withdrawal's time on, as /api/v1 does.

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// withdrawalRead is a message as a read answers it, as far as these tests read it: its id and the
// members of each of its delivery attempts as the answer wrote them.
type withdrawalRead struct {
	ID         string                       `json:"id"`
	Deliveries []map[string]json.RawMessage `json:"deliveries"`
}

// withdrawalConversation is one conversation as a /api/v1 message read answers it: its root
// message under message.
type withdrawalConversation struct {
	Message withdrawalRead `json:"message"`
}

// withdrawalReadOf is the message id names among reads, the messages what answered.
func withdrawalReadOf(t *testing.T, what string, reads []withdrawalRead, id string) withdrawalRead {
	t.Helper()
	for _, read := range reads {
		if read.ID == id {
			return read
		}
	}
	t.Fatalf("%s answers no message %s among %d", what, id, len(reads))
	return withdrawalRead{}
}

// withdrawnAtOf is each attempt of read by its number: the withdrawn_at member it answers as the
// answer wrote it, nil where it answers none.
func withdrawnAtOf(t *testing.T, what string, read withdrawalRead) map[int]json.RawMessage {
	t.Helper()
	members := map[int]json.RawMessage{}
	for _, attempt := range read.Deliveries {
		var number int
		if err := json.Unmarshal(attempt["attempt"], &number); err != nil {
			t.Fatalf("%s answers an attempt whose number %s is no integer: %v", what, attempt["attempt"], err)
		}
		members[number] = attempt["withdrawn_at"]
	}
	return members
}

// withdrawnAtText is a withdrawn_at member for a failure message: none where the answer wrote none.
func withdrawnAtText(member json.RawMessage) string {
	if member == nil {
		return "none"
	}
	return string(member)
}

// requireSameWithdrawnAt fails t unless read answers the attempts want holds, each with the
// withdrawn_at member want holds for it, byte for byte, and none where want holds none.
func requireSameWithdrawnAt(t *testing.T, what string, read withdrawalRead, want map[int]json.RawMessage) {
	t.Helper()
	got := withdrawnAtOf(t, what, read)
	if !slices.Equal(slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want))) {
		t.Errorf("%s answers the attempts %v, want %v", what, slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
		return
	}
	for _, attempt := range slices.Sorted(maps.Keys(want)) {
		if answered, wanted := got[attempt], want[attempt]; !bytes.Equal(answered, wanted) || (answered == nil) != (wanted == nil) {
			t.Errorf("%s answers withdrawn_at %s on attempt %d, want %s, as /api/v1 answers it",
				what, withdrawnAtText(answered), attempt, withdrawnAtText(wanted))
		}
	}
}

// A message on an issue to a session has two attempts to it; a stop of that session withdraws the
// newer one, attempt 2, and leaves attempt 1. Every /api/v2 read that answers the message's
// attempts - GET /api/v2/messages/{id}, GET /api/v2/agents/{session_id}/messages, and the issue's
// message list and message threads - answers on attempt 2 the withdrawn_at GET
// /api/v1/messages/{id} and GET /api/v1/agents/{session_id}/messages answer, the time the stop
// stored, and no withdrawn_at member on attempt 1; each answer holds to dispatch-openapi-v2.json.
// At a cut before the stop GET /api/v2/messages/{id} answers no withdrawn_at, and at a cut after
// it the one /api/v1 answers at that cut, as the other delivery members of the read are answered
// at a cut.
func TestBothVersionsAnswerTheSameWithdrawnAtOnAMessagesDeliveries(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{agentStream: stream, envoyURL: withdrawalListenerURL(t)})
	issue := createInteractionIssue(t, handler, "STOP", "A message a stop withdrew one attempt of", "Spec")
	message := sendWithdrawalMessage(t, handler, issue.Key, interruptTestSession)
	seedExec(t, database, "a newer attempt to the same session", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state)
		values ($1, 2, 'steer', $2, 'queued')
	`, message.ID, interruptTestSession)
	before := databaseCut(t, database)
	setStopped(t, stream, interruptTestSession, message.ID)
	expectInterrupt(t, postInterrupt(t, handler, "turn"), "turn", agentstream.Stopped, []string{message.ID}, "")
	after := databaseCut(t, database)

	var stored []*time.Time
	rows, err := database.Pool.Query(t.Context(), `select withdrawn_at from message_deliveries where message_id = $1 order by attempt`, message.ID)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var withdrawnAt *time.Time
		if err := rows.Scan(&withdrawnAt); err != nil {
			t.Fatal(err)
		}
		stored = append(stored, withdrawnAt)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(stored) != 2 || stored[0] != nil || stored[1] == nil {
		t.Fatalf("the stop stored withdrawn_at %v on the message's attempts, want it on attempt 2 alone", stored)
	}

	read := func(t *testing.T, target string) *httptest.ResponseRecorder {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s, want 200", target, response.Code, response.Body)
		}
		return response
	}
	want := withdrawnAtOf(t, "GET /api/v1/messages/{id}", decodeBody[withdrawalConversation](t, read(t, "/api/v1/messages/"+message.ID)).Message)
	var answered time.Time
	if len(want) != 2 || want[1] != nil || want[2] == nil || json.Unmarshal(want[2], &answered) != nil || !answered.Equal(*stored[1]) {
		t.Fatalf("GET /api/v1/messages/{id} answers withdrawn_at %s on attempt 1 and %s on attempt 2, want none and %s",
			withdrawnAtText(want[1]), withdrawnAtText(want[2]), stored[1].Format(time.RFC3339Nano))
	}
	var conversations []withdrawalRead
	for _, conversation := range decodeBody[[]withdrawalConversation](t, read(t, "/api/v1/agents/"+interruptTestSession+"/messages")) {
		conversations = append(conversations, conversation.Message)
	}
	requireSameWithdrawnAt(t, "GET /api/v1/agents/{session_id}/messages",
		withdrawalReadOf(t, "GET /api/v1/agents/{session_id}/messages", conversations, message.ID), want)

	contract := newTourContract(t)
	routes := map[string]apiRoute{}
	for _, mounted := range served.routes() {
		if mounted.Method == http.MethodGet {
			routes[mounted.Pattern] = mounted
		}
	}
	// v2Read is the message as the GET of pattern at target answers it, held to the document.
	v2Read := func(t *testing.T, pattern, target string, list bool) withdrawalRead {
		t.Helper()
		route, mounted := routes[pattern]
		if !mounted {
			t.Fatalf("the server mounts no GET %s", pattern)
		}
		response := read(t, target)
		contract.hold(t, route, response)
		if list {
			return withdrawalReadOf(t, "GET "+pattern, decodeBody[page[withdrawalRead]](t, response).Items, message.ID)
		}
		return decodeBody[withdrawalRead](t, response)
	}
	for _, v2 := range []struct {
		pattern, target string
		list            bool
	}{
		{"/api/v2/messages/{id}", "/api/v2/messages/" + message.ID, false},
		{"/api/v2/agents/{session_id}/messages", "/api/v2/agents/" + interruptTestSession + "/messages", true},
		{"/api/v2/issues/{key}/messages", "/api/v2/issues/" + issue.Key + "/messages", true},
		{"/api/v2/issues/{key}/message-threads", "/api/v2/issues/" + issue.Key + "/message-threads", true},
	} {
		t.Run(v2.pattern, func(t *testing.T) {
			requireSameWithdrawnAt(t, "GET "+v2.pattern, v2Read(t, v2.pattern, v2.target, v2.list), want)
		})
	}

	for _, cut := range []struct {
		name      string
		at        asof.Cut
		withdrawn bool
	}{{"before the stop", before, false}, {"after the stop", after, true}} {
		t.Run("at a cut "+cut.name, func(t *testing.T) {
			query := "?as_of=" + url.QueryEscape(cut.at.String())
			atCut := withdrawnAtOf(t, "GET /api/v1/messages/{id} at the cut",
				decodeBody[withdrawalConversation](t, read(t, "/api/v1/messages/"+message.ID+query)).Message)
			if atCut[1] != nil || (atCut[2] != nil) != cut.withdrawn || (cut.withdrawn && !bytes.Equal(atCut[2], want[2])) {
				t.Fatalf("GET /api/v1/messages/{id} at the cut answers withdrawn_at %s on attempt 1 and %s on attempt 2, want none and withdrawn %t",
					withdrawnAtText(atCut[1]), withdrawnAtText(atCut[2]), cut.withdrawn)
			}
			requireSameWithdrawnAt(t, "GET /api/v2/messages/{id} at the cut",
				v2Read(t, "/api/v2/messages/{id}", "/api/v2/messages/"+message.ID+query, false), atCut)
		})
	}
}
