package bus_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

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

// If this test fails because it is brittle, delete it.
func TestKeepTimeRoleWildcards(t *testing.T) {
	t.Parallel()
	const prefix = "notifications.envoy.kept.for.*.role."
	for _, role := range []string{"lead-reviewer", "PRIV.lead-reviewer", ">"} {
		if got, want := bus.KeptRoleForSubjects(role), prefix+role; got != want {
			t.Errorf("keep-time lane filter for %q = %q, want %q", role, got, want)
		}
	}
}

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

func keptClient(t *testing.T, options ...bus.ConnectOption) *bus.Client {
	t.Helper()
	client, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, options...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	return client
}

func storedOn(t *testing.T, client *bus.Client, subject string) uint64 {
	t.Helper()
	info, err := client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatalf("stream info for %s: %v", subject, err)
	}
	return info.State.Subjects[subject]
}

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

func TestLastStoredMessageAnswersTheNewestMessageOnTheSubject(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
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

func TestDirectSendOnFrameRequiresOwnDispatchFormAndValidEnrollment(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	ctx := testwait.Context(t)
	info, err := client.JS().StreamInfo(bus.Stream, natsgo.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	config := info.Config
	config.Subjects = append(config.Subjects, "notifications.envoy.brokerwake.>", "notifications.envoy.notice.>")
	if _, err := client.JS().UpdateStream(&config, natsgo.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	streamID, err := client.StreamID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const session = "ses_form_receipt"
	const message = "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4a"
	const epoch = "receipt-v1-26e7bc18-8092-4c8f-aec8-25f9528cbe7e.09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	const own = "notifications.dispatch.agent.PRIV." + session
	for _, row := range []struct {
		name, subject string
		mutate        func(*bus.SessionMessage)
		want          bool
	}{
		{"legacy", "notifications.agent." + session, nil, true},
		{"project", own, nil, true},
		{"no_project", "notifications.dispatch.agent._." + session, nil, true},
		{"another_session", "notifications.dispatch.agent.PRIV.ses_other", nil, false},
		{"another_session_no_project", "notifications.dispatch.agent._.ses_other", nil, false},
		{"merge_state", "notifications.github._._.merge_state." + session + ".acme.widgets.7", nil, false},
		{"broker_wake", "notifications.envoy.brokerwake." + session, nil, false},
		{"notice", "notifications.envoy.notice.PRIV." + session, nil, false},
		{"missing_project", "notifications.dispatch.agent." + session, nil, false},
		{"extra_token", own + ".extra", nil, false},
		{"invalid_project", "notifications.dispatch.agent.priv." + session, nil, false},
		{"invalid_epoch", own, func(msg *bus.SessionMessage) { msg.Header.Set(bus.FirstHandlingHeader, "receipt-v1-invalid") }, false},
		{"invalid_message_key", own, func(msg *bus.SessionMessage) { msg.Header.Set("Envoy-Direct-Send-Message", "not-a-uuid") }, false},
		{"zero_attempt", own, func(msg *bus.SessionMessage) { msg.Header.Set("Envoy-Direct-Send-Attempt", "0") }, false},
		{"missing_event", own, func(msg *bus.SessionMessage) { msg.Header.Del("Envoy-Direct-Send-Event") }, false},
		{"zero_sequence", own, func(msg *bus.SessionMessage) { msg.StreamSeq = 0 }, false},
		{"server_subject_header", own, func(msg *bus.SessionMessage) { msg.Header.Set(natsgo.JSSubject, own) }, false},
		{"server_status_header", own, func(msg *bus.SessionMessage) { msg.Header.Set("Status", "200") }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			item := contracts.AgentSendEnvelope(session, row.name, contracts.Message{Source: "dispatch", Text: "A person's Send."})
			item.Topic = row.subject
			ack, err := client.PublishEnrolledDirectSend(ctx, item, listenerwire.DirectSend{MessageID: message, Attempt: 1}, epoch)
			if err != nil || ack.Duplicate || ack.Sequence == 0 {
				t.Fatalf("store the enrolled publication: %+v, %v", ack, err)
			}
			raw, err := client.JS().GetMsg(bus.Stream, ack.Sequence, natsgo.Context(ctx))
			if err != nil {
				t.Fatal(err)
			}
			msg := bus.SessionMessage{Subject: raw.Subject, Header: raw.Header, StreamSeq: raw.Sequence}
			if row.mutate != nil {
				row.mutate(&msg)
			}
			attempt, publication := bus.DirectSendOnFrame(session, streamID, msg)
			if !row.want {
				if attempt != (bus.DirectSendAttempt{}) || publication != (bus.DirectSendPublication{}) {
					t.Fatalf("the stored frame qualified as a direct Send: attempt %+v, publication %+v", attempt, publication)
				}
				return
			}
			if attempt != (bus.DirectSendAttempt{Session: session, Message: message, Attempt: 1}) ||
				publication != (bus.DirectSendPublication{StreamID: streamID, Sequence: ack.Sequence, EventID: item.EventID, Epoch: epoch}) {
				t.Fatalf("the stored Send lost its enrollment: attempt %+v, publication %+v", attempt, publication)
			}
		})
	}
}

func answeredToTheGiveUp(t *testing.T) []bus.ConnectOption {
	held := clocktest.TimeoutsAtGiveUp(t, clock.Real())
	return []bus.ConnectOption{bus.WithClock(held), bus.WithPublishAcknowledgementClock(held)}
}

func countOriginReads(t *testing.T, client *bus.Client, session string) *atomic.Int32 {
	t.Helper()
	watching := testnats.Connect(t, client.Conn.ConnectedUrl())
	t.Cleanup(watching.Close)
	reads := &atomic.Int32{}
	if _, err := watching.Subscribe("$JS.API.STREAM.MSG.GET."+bus.Stream, func(msg *natsgo.Msg) {
		if bytes.Contains(msg.Data, []byte(bus.DirectSendReceiptPrefix+"origin."+session+".")) {
			reads.Add(1)
		}
	}); err != nil {
		t.Fatalf("watch the reads of the stream: %v", err)
	}
	if err := watching.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the watch of the reads: %v", err)
	}
	return reads
}

func TestDispatchDirectSendHandlingRequiresAuthenticatedOrigin(t *testing.T) {
	t.Parallel()
	client := keptClient(t, answeredToTheGiveUp(t)...)
	ctx := testwait.Context(t)
	const session = "ses_origin_receipt"
	const message = "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4a"
	const epoch = "receipt-v1-26e7bc18-8092-4c8f-aec8-25f9528cbe7e.09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	const key = "09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	const token = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	item := contracts.AgentSendEnvelope(session, message+":steer", contracts.Message{Source: "dispatch", Text: "A person's Send."})
	item.Topic = "notifications.dispatch.agent.PRIV." + session
	ack, err := client.PublishEnrolledDirectSend(ctx, item, listenerwire.DirectSend{MessageID: message, Attempt: 1}, epoch)
	if err != nil || ack.Duplicate || ack.Sequence == 0 {
		t.Fatalf("store the publication with enrollment headers: %+v, %v", ack, err)
	}
	raw, err := client.JS().GetMsg(bus.Stream, ack.Sequence, natsgo.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	streamID, err := client.StreamID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	attempt, publication := bus.DirectSendOnFrame(session, streamID, bus.SessionMessage{
		Subject: raw.Subject, Header: raw.Header, StreamSeq: raw.Sequence,
	})
	if attempt != (bus.DirectSendAttempt{Session: session, Message: message, Attempt: 1}) ||
		publication != (bus.DirectSendPublication{StreamID: streamID, Sequence: ack.Sequence, EventID: item.EventID, Epoch: epoch}) {
		t.Fatalf("the stored Send lost its enrollment: attempt %+v, publication %+v", attempt, publication)
	}
	at := time.Now().UTC()
	if err := client.RecordDirectSendHandling(ctx, attempt, publication, key, token, at); err != nil {
		t.Fatal(err)
	}
	type receipt struct {
		at    time.Time
		event string
		err   error
	}
	originReads := countOriginReads(t, client, session)
	lookup, end := context.WithCancel(ctx)
	defer end()
	answered := make(chan receipt, 1)
	go func() {
		got, event, err := client.DirectSendReceivedAt(lookup, session, message, 1, key, token)
		answered <- receipt{got, event, err}
	}()
	testwait.UntilBeforeAnswer(t, "the lookup to read the origin again after a read that found none", "the lookup", answered, func() (int32, bool) {
		reads := originReads.Load()
		return reads, reads >= 2
	})
	end()
	if unproven := testwait.Receive(t, "the lookup to end", answered); !unproven.at.IsZero() || unproven.event != "" || !errors.Is(unproven.err, context.Canceled) {
		t.Fatalf("enrollment headers and handling without an authenticated origin returned %v %q %v", unproven.at, unproven.event, unproven.err)
	}
	if err := client.RecordDirectSendOrigin(ctx, attempt, publication); err != nil {
		t.Fatal(err)
	}
	got, event, err := client.DirectSendReceivedAt(ctx, session, message, 1, key, token)
	if err != nil || !got.Equal(at) || event != item.EventID {
		t.Fatalf("read the independently authenticated proof: %v %q %v, want %v %q", got, event, err, at, item.EventID)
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

func TestPublishStoredAsKeepsTheEnvelopesOwnTopicAndCollapsesRepeats(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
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

func TestPublishCursorAtRefusesAWriteWhoseCursorMoved(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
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
