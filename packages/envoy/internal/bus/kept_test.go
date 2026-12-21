package bus_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestKeepTimeRoleSubjects checks the two lane formats and the parser a sweep uses to tell
// stored copies apart from cursors, expiry notices and malformed subjects.
func TestKeepTimeRoleSubjects(t *testing.T) {
	t.Parallel()
	const prefix = "notifications.envoy.kept."
	for _, row := range []struct {
		role, minutes string
		keepFor       time.Duration
	}{
		{"legion-priv-controller", "1", time.Minute},
		{"PRIV.lead-reviewer", "180", 3 * time.Hour},
		{"_.lead-reviewer", "90", 90 * time.Minute},
	} {
		lane := prefix + "for." + row.minutes + ".role." + row.role
		cursor := prefix + "for." + row.minutes + ".cursor." + row.role
		if got := bus.KeptRoleForSubject(row.keepFor, row.role); got != lane {
			t.Errorf("keep-time lane = %q, want %q", got, lane)
		}
		if got := bus.KeptRoleForCursorSubject(row.keepFor, row.role); got != cursor {
			t.Errorf("keep-time cursor = %q, want %q", got, cursor)
		}
		if role, keepFor, ok := bus.ParseKeptRoleSubject(lane); !ok || role != row.role || keepFor != row.keepFor {
			t.Errorf("parse %q = %q, %v, %t; want %q, %v, true", lane, role, keepFor, ok, row.role, row.keepFor)
		}
		legacy := prefix + "role." + row.role
		if role, keepFor, ok := bus.ParseKeptRoleSubject(legacy); !ok || role != row.role || keepFor != 0 {
			t.Errorf("parse %q = %q, %v, %t; want %q, 0, true", legacy, role, keepFor, ok, row.role)
		}
	}
	for _, subject := range []string{
		prefix + "cursor.lead-reviewer",
		prefix + "for.180.cursor.PRIV.lead-reviewer",
		prefix + "expired.PRIV.lead-reviewer",
		prefix + "for.NaN.role.lead-reviewer",
		prefix + "for.0.role.lead-reviewer",
		prefix + "for.181.role.lead-reviewer",
		prefix + "for.01.role.lead-reviewer",
		prefix + "for.1.role.",
		prefix + "for.1.role.PRIV.lead.reviewer",
		prefix + "role.>",
		"notifications.role.lead-reviewer",
	} {
		if role, keepFor, ok := bus.ParseKeptRoleSubject(subject); ok {
			t.Errorf("parse %q = %q, %v, true; want no role lane", subject, role, keepFor)
		}
	}
}

// TestKeepTimeRoleWildcards checks the filters for one role and for all roles, which a claim
// drain and a sweep use to find keep-time lanes without also reading cursors.
func TestKeepTimeRoleWildcards(t *testing.T) {
	t.Parallel()
	const prefix = "notifications.envoy.kept.for.*.role."
	for _, role := range []string{"lead-reviewer", "PRIV.lead-reviewer", ">"} {
		if got, want := bus.KeptRoleForSubjects(role), prefix+role; got != want {
			t.Errorf("keep-time lane filter for %q = %q, want %q", role, got, want)
		}
	}
}

// TestKeepForTakesOnlyWholeMinutes checks the inclusive bounds and that different Go duration
// spellings of a whole minute choose the same keep time.
func TestKeepForTakesOnlyWholeMinutes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		raw  string
		want time.Duration
	}{
		{"1m", time.Minute},
		{"60s", time.Minute},
		{"1.5h", 90 * time.Minute},
		{"3h", 3 * time.Hour},
		{"", 0},
		{"invalid", 0},
		{"0", 0},
		{"-1h", 0},
		{"59s", 0},
		{"90s", 0},
		{"3h1m", 0},
	} {
		got, ok := bus.ParseKeepFor(row.raw)
		if got != row.want || ok != (row.want != 0) {
			t.Errorf("parse keep_for %q = %v, %t; want %v, %t", row.raw, got, ok, row.want, row.want != 0)
		}
	}
}

// keptClient is a client of the package's shared NATS server that owns the notification stream,
// as every test of the kept lanes needs: the kept subjects are captured by that stream alone.
func keptClient(t *testing.T) *bus.Client {
	t.Helper()
	client, err := bus.ConnectOwningStream([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	return client
}

// storedOn is how many messages the stream holds on subject.
func storedOn(t *testing.T, client *bus.Client, subject string) uint64 {
	t.Helper()
	info, err := client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatalf("stream info for %s: %v", subject, err)
	}
	return info.State.Subjects[subject]
}

// keptEnvelope is a role message the listener could not deliver: its topic is the role topic it
// was published on, which the kept copy keeps whatever subject it is stored under.
func keptEnvelope(role, eventID string) contracts.Envelope {
	return contracts.Envelope{
		EventID:        eventID,
		Source:         "agent",
		Topic:          contracts.RoleTopicPrefix + role,
		DedupeKey:      "role." + role + "." + eventID,
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "a role message nobody held",
		TraceID:        "trace-" + eventID,
	}
}

// The kept lane holds the one message that matters per subject, so the listener reads it with
// last_by_subj: nothing stored on the subject is nats.ErrMsgNotFound, and a subject written three
// times answers the newest of the three, with its own sequence and subject.
func TestLastStoredMessageAnswersTheNewestMessageOnTheSubject(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	// No span of its own: an answer can come late on a loaded machine with nothing wrong.
	ctx := testwait.Context(t)
	subject := bus.KeptRoleSubject("last-stored-reader")

	if _, err := client.LastStoredMessage(ctx, subject); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("read of a subject the stream holds nothing on = %v, want nats.ErrMsgNotFound", err)
	}

	var last uint64
	for _, body := range []string{`{"n":1}`, `{"n":2}`, `{"n":3}`} {
		ack, err := client.JS().Publish(subject, []byte(body))
		if err != nil {
			t.Fatalf("publish %s: %v", body, err)
		}
		last = ack.Sequence
	}

	stored, err := client.LastStoredMessage(ctx, subject)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if stored.Sequence != last {
		t.Fatalf("sequence = %d, want the newest message's %d", stored.Sequence, last)
	}
	if stored.Subject != subject {
		t.Fatalf("subject = %q, want %q", stored.Subject, subject)
	}
	if string(stored.Data) != `{"n":3}` {
		t.Fatalf("body = %q, want the newest of the three", stored.Data)
	}
}

func TestDirectSendProofKeepsItsFirstHandlingWhenTheWriteAnswerIsLost(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testnats.URL(t)
	owner, err := bus.ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	proxy := testnats.StartProxy(t, url)
	writer, err := bus.Connect([]string{proxy.URL()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(writer.Close)
	const session = "ses_proof"
	const message = "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4a"
	const epoch = "receipt-v1-26e7bc18-8092-4c8f-aec8-25f9528cbe7e.09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	const key = "09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	const token = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	item := contracts.AgentSendEnvelope(session, message+":steer", contracts.Message{Source: "dispatch", Text: "A person's Send."})
	ack, err := writer.PublishEnrolledDirectSend(ctx, item, listenerwire.DirectSend{MessageID: message, Attempt: 1}, epoch)
	if err != nil || ack.Duplicate || ack.Sequence == 0 {
		t.Fatalf("store the original publication: %+v, %v", ack, err)
	}
	repeated := contracts.AgentSendEnvelope(session, message+":steer", contracts.Message{Source: "dispatch", Text: "The same mode retry."})
	repeat, err := writer.PublishEnrolledDirectSend(ctx, repeated, listenerwire.DirectSend{MessageID: message, Attempt: 2}, epoch)
	if err != nil || !repeat.Duplicate || repeat.Sequence != ack.Sequence {
		t.Fatalf("same-mode retry = %+v, %v; want the original sequence %d", repeat, err, ack.Sequence)
	}
	raw, err := owner.JS().GetMsg(bus.Stream, ack.Sequence, natsgo.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	streamID, err := owner.StreamID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	attempt, pub := bus.DirectSendOnFrame(session, streamID, bus.SessionMessage{
		Subject: raw.Subject, Header: raw.Header, StreamSeq: raw.Sequence,
	})
	if attempt != (bus.DirectSendAttempt{Session: session, Message: message, Attempt: 1}) ||
		pub.EventID != item.EventID || pub.Sequence != ack.Sequence || pub.StreamID != streamID {
		t.Fatalf("the first stored copy was replaced: attempt %+v, publication %+v", attempt, pub)
	}
	if err := writer.RecordDirectSendOrigin(ctx, attempt, pub); err != nil {
		t.Fatal(err)
	}
	info, err := owner.JS().StreamInfo(bus.Stream, natsgo.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	held := proxy.WithholdPublishAck(bus.Stream, info.State.LastSeq+1)
	at := time.Now().UTC()
	written := make(chan error, 1)
	go func() { written <- writer.RecordDirectSendHandling(ctx, attempt, pub, key, token, at) }()
	testwait.Receive(t, "the handling write to be stored without its acknowledgement", held.Held())
	if err := testwait.Receive(t, "the handling writer to confirm through readback", written); err != nil {
		t.Fatalf("confirm the handling without its acknowledgement: %v", err)
	}
	held.Release()
	if err := writer.RecordDirectSendHandling(ctx, attempt, pub, key, token, at.Add(time.Minute)); !errors.Is(err, bus.ErrCursorMoved) {
		t.Fatalf("replayed handling = %v, want the original record left untouched", err)
	}
	if got, event, err := owner.DirectSendReceivedAt(ctx, session, message, 1, key, token); err != nil || !got.Equal(at) || event != item.EventID {
		t.Fatalf("read the exact proof: %v %q %v, want %v %q", got, event, err, at, item.EventID)
	}
	for _, row := range []struct {
		name, session, key, token string
		attempt                   int
	}{
		{"different invocation", session, "26e7bc18-8092-4c8f-aec8-25f9528cbe7e", token, 1},
		{"different capability", session, key, "ZYXWVUTSRQPONMLKJIHGFEDCBA", 1},
		{"different attempt", session, key, token, 2},
		{"different recipient", "ses_other", key, token, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			proofCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
			defer cancel()
			if got, event, _ := owner.DirectSendReceivedAt(proofCtx, row.session, message, row.attempt, row.key, row.token); !got.IsZero() || event != "" {
				t.Fatalf("the mismatched request got a first receipt: %v %q", got, event)
			}
		})
	}
}

// A kept copy is stored on the role's kept subject while the envelope still names the role topic
// it was published on, so the next holder is handed the message as its sender sent it. Every
// listener that could not deliver that message writes its copy under one id (KeptMsgID), so the
// second write is collapsed into the first and the stream still holds one message on the subject.
func TestPublishStoredAsKeepsTheEnvelopesOwnTopicAndCollapsesRepeats(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	// No span of its own: an answer can come late on a loaded machine with nothing wrong.
	ctx := testwait.Context(t)
	const role = "kept-writer"
	subject := bus.KeptRoleSubject(role)
	item := keptEnvelope(role, "kept-1")
	msgID := bus.KeptMsgID(item.DedupeKey, role)

	if err := client.PublishStoredAs(ctx, subject, item, msgID); err != nil {
		t.Fatalf("first kept publish: %v", err)
	}

	stored, err := client.LastStoredMessage(ctx, subject)
	if err != nil {
		t.Fatalf("read the kept copy: %v", err)
	}
	if stored.Subject != subject {
		t.Fatalf("the kept copy is stored on %q, want %q", stored.Subject, subject)
	}
	var kept contracts.Envelope
	if err := json.Unmarshal(stored.Data, &kept); err != nil {
		t.Fatalf("read the kept envelope: %v", err)
	}
	if kept.Topic != contracts.RoleTopicPrefix+role {
		t.Fatalf("the kept envelope's topic = %q, want the role topic it was published on", kept.Topic)
	}
	if kept.EventID != item.EventID {
		t.Fatalf("the kept envelope's event id = %q, want %q", kept.EventID, item.EventID)
	}

	if err := client.PublishStoredAs(ctx, subject, item, msgID); err != nil {
		t.Fatalf("second kept publish: %v", err)
	}
	if held := storedOn(t, client, subject); held != 1 {
		t.Fatalf("the stream holds %d messages on %s, want 1", held, subject)
	}
}

// Two listeners draining one role must not both advance its cursor: a write names the sequence
// its caller read, and the stream takes only the write whose expectation still holds. The loser's
// error wraps ErrCursorMoved and leaves the cursor where it was; a write at the sequence the first
// returned lands.
func TestPublishCursorAtRefusesAWriteWhoseCursorMoved(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	// No span of its own: an answer can come late on a loaded machine with nothing wrong.
	ctx := testwait.Context(t)
	subject := bus.KeptRoleCursorSubject("cursor-racer")

	first, err := client.PublishCursorAt(ctx, subject, []byte(`{"seq":11}`), 0)
	if err != nil {
		t.Fatalf("the first cursor write: %v", err)
	}
	if first == 0 {
		t.Fatal("the first cursor write returned no sequence")
	}

	_, err = client.PublishCursorAt(ctx, subject, []byte(`{"seq":22}`), 0)
	if !errors.Is(err, bus.ErrCursorMoved) {
		t.Fatalf("a write at a stale expectation = %v, want an error wrapping bus.ErrCursorMoved", err)
	}
	stored, err := client.LastStoredMessage(ctx, subject)
	if err != nil {
		t.Fatalf("read the cursor after the refusal: %v", err)
	}
	if string(stored.Data) != `{"seq":11}` || stored.Sequence != first {
		t.Fatalf("the refused write changed the cursor: %+v, want the first value at %d", stored, first)
	}

	second, err := client.PublishCursorAt(ctx, subject, []byte(`{"seq":33}`), first)
	if err != nil {
		t.Fatalf("the cursor write at the sequence the first returned: %v", err)
	}
	stored, err = client.LastStoredMessage(ctx, subject)
	if err != nil {
		t.Fatalf("read the cursor after the second write: %v", err)
	}
	if stored.Sequence != second || string(stored.Data) != `{"seq":33}` {
		t.Fatalf("the cursor = %+v, want the new value at %d", stored, second)
	}
}
