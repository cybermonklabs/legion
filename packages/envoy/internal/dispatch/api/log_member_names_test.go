package api

import (
	"context"
	"encoding/json/jsontext"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
)

// cloudLineOf is the one line of logged whose message is message, read as logging.NewCloudHandler
// writes a line (logtest.CloudLine), failing t when there is no such line, more than one, or a line
// that holds the message and is not in that form, such as one that names a member twice: the
// handler writes the line's message as message, so an attribute of that name is a second member of
// it.
func cloudLineOf(t *testing.T, logged *logtest.Buffer, message string) map[string]jsontext.Value {
	t.Helper()
	var found []map[string]jsontext.Value
	for line := range strings.Lines(logged.String()) {
		if !strings.Contains(line, `"`+message+`"`) {
			continue
		}
		entry, err := logtest.CloudLine(strings.TrimSuffix(line, "\n"))
		if err != nil {
			t.Fatalf("the line of %q is not in the form logging.NewCloudHandler writes: %v\n%s", message, err, line)
		}
		if logtest.MemberText(entry["message"]) == message {
			found = append(found, entry)
		}
	}
	if len(found) != 1 {
		t.Fatalf("logged %d lines of %q, want one:\n%s", len(found), message, logged.String())
	}
	return found[0]
}

// requireStringMembers fails t for each member of want that entry does not hold as that string.
func requireStringMembers(t *testing.T, entry map[string]jsontext.Value, want map[string]string) {
	t.Helper()
	for key, value := range want {
		if raw := entry[key]; raw.Kind() != '"' || logtest.MemberText(raw) != value {
			t.Errorf("%s = %s, want the string %q: %v", key, raw, value, entry)
		}
	}
}

// The delivery sweep's line for an owed attempt it could not send names the message the attempt
// is of under message_id, so the line's message stays the event's. The attempt is one the sweep
// owes whose message it cannot read (its author is no actor), which its pass logs and leaves.
func TestTheResumeLineNamesTheMessageApart(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault).
	var logged logtest.Buffer
	logtest.SetDefault(t, logging.NewCloudHandler(&logged))
	listener, _ := newBroadcastListener(t, agentSessions)
	// The listener client's call window runs on a held clock, which nothing moves.
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, clock: clocktest.Held()})
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		with message as (
			insert into messages (author, body, target) values ('{"kind":1}', 'Status?', 'session:s1') returning id
		)
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		select id, 1, 'steer', 's1', 'pending', now() - interval '5 minutes', now() - interval '5 minutes',
		       '{"kind":"user","id":"alice"}' from message
		returning message_id::text
	`).Scan(&id); err != nil {
		t.Fatal(err)
	}

	if err := served.resumeOwedDeliveries(context.Background()); err != nil {
		t.Fatalf("resume the owed deliveries: %v", err)
	}

	entry := cloudLineOf(t, &logged, "dispatch: resume an owed delivery")
	requireStringMembers(t, entry, map[string]string{
		"severity": "ERROR", "message": "dispatch: resume an owed delivery", "message_id": id,
	})
	if raw := entry["error"]; raw.Kind() != '"' || len(raw) <= 2 {
		t.Errorf("error = %s, want a string naming the failure: %v", raw, entry)
	}
}

// A broadcast's delivery that fails names the copy's message under message_id, so the line's
// message stays the event's. The copy is sent bound to its attempt, unpinned, while its stored
// target is another session than the one its sender read, so each record of the attempt finds the
// target changed and the delivery fails.
func TestTheBroadcastDeliveryLinesNameTheMessageApart(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault).
	var logged logtest.Buffer
	logtest.SetDefault(t, logging.NewCloudHandler(&logged))
	listener, sends := newBroadcastListener(t, agentSessions)
	// The listener client's call window runs on a held clock, which nothing moves.
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, clock: clocktest.Held()})
	author := model.Actor{Kind: "user", ID: "alice"}
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		with message as (
			insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', 'Status?', 'session:s2') returning id
		)
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
		select id, 1, 'steer', '', 'pending', '{"kind":"user","id":"alice"}' from message
		returning message_id::text
	`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	read := "session:s1"

	served.deliverBroadcast(context.Background(),
		[]broadcastSend{{message: model.Message{ID: id, Author: author, Body: "Status?", Target: &read}, attempt: 1}},
		"steer", author)

	if keys := keysOf(sends); len(keys) != 0 {
		t.Fatalf("the listener was sent %v, want nothing: the copy's target changed under its delivery", keys)
	}
	entry := cloudLineOf(t, &logged, "dispatch: broadcast delivery")
	requireStringMembers(t, entry, map[string]string{
		"severity": "ERROR", "message": "dispatch: broadcast delivery", "message_id": id, "target": read,
	})
	if raw := entry["error"]; raw.Kind() != '"' || len(raw) <= 2 {
		t.Errorf("error = %s, want a string naming the failure: %v", raw, entry)
	}
}

// The wait for the answer to a rewrite's side question names the question's message under
// message_id when its read fails, so the line's message stays the event's. The id handed to it is
// one the store cannot read as a uuid, so the read fails at once while the wait's context still
// runs, which the wait logs and answers no answer.
func TestTheSideAnswerReadLineNamesTheMessageApart(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault).
	var logged logtest.Buffer
	logtest.SetDefault(t, logging.NewCloudHandler(&logged))
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{clock: clocktest.Held()})
	const id = "a message id that is no uuid"

	if answer := served.awaitSideAnswer(context.Background(), id, "s1", time.Now().Add(time.Minute)); answer != "" {
		t.Fatalf("the wait whose read failed answered %q, want no answer", answer)
	}

	entry := cloudLineOf(t, &logged, "dispatch: read the answer to a side question")
	requireStringMembers(t, entry, map[string]string{
		"severity": "WARNING", "message": "dispatch: read the answer to a side question", "message_id": id,
	})
	if raw := entry["error"]; raw.Kind() != '"' || len(raw) <= 2 {
		t.Errorf("error = %s, want a string naming the failure: %v", raw, entry)
	}
}
