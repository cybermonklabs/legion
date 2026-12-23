package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

// If this test fails because it is brittle, delete it.
func TestAPublishWithAnEndedContextSendsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		topic string
		core  bool
	}{
		{"a role lane", contracts.RoleTopicPrefix + "ended-context", true},
		{"an uncaptured topic", "notifications.lxspec.ended-context", true},
		{"a topic the stream captures", contracts.LegacyAgentSubject("ses_ended_context"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uri := testnats.URL(t)
			// The live publish's own bound (publishBound) runs on the client's clock for a core
			// topic and on its acknowledgement clock for a stored one: a fake held until the
			// test's give-up, so only the publish's own context ends it.
			heldClock := movedAtTheGiveUp(t, clocktest.New(time.Now()))
			client, err := ConnectOwningStream([]string{uri}, AnsweredUnderAnyTimeout(t, WithClock(heldClock), WithPublishAcknowledgementClock(heldClock))...)
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(client.Close)
			if got := client.UsesCoreTransport(tc.topic); got != tc.core {
				t.Fatalf("UsesCoreTransport(%q) = %t, want %t: the case would not exercise the transport it names", tc.topic, got, tc.core)
			}
			subscriber := testnats.Connect(t, uri)
			t.Cleanup(subscriber.Close)
			received, err := subscriber.SubscribeSync(tc.topic)
			if err != nil {
				t.Fatalf("subscribe: %v", err)
			}
			if err := subscriber.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the subscription: %v", err)
			}
			envelope := contracts.Envelope{
				EventID:        "evt-ended-context",
				Source:         "agent",
				SourceEventID:  "source-ended-context",
				Topic:          tc.topic,
				DedupeKey:      "publish.ended-context",
				IssuedAt:       contracts.NowMillis(),
				PayloadSummary: "published after its window",
				TraceID:        "trace-ended-context",
			}

			past, cancelPast := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			defer cancelPast()
			cancelled, cancel := context.WithTimeout(context.Background(), time.Minute)
			cancel()
			for _, ended := range []struct {
				name string
				ctx  context.Context
				err  error
			}{
				{"a deadline already past", past, context.DeadlineExceeded},
				{"a cancelled context", cancelled, context.Canceled},
			} {
				publishErr := client.PublishWithin(ended.ctx, envelope)
				if publishErr == nil {
					t.Fatalf("publish under %s succeeded, want it refused", ended.name)
				}
				if !errors.Is(publishErr, ended.err) {
					t.Fatalf("publish under %s = %v, want an error naming %v", ended.name, publishErr, ended.err)
				}
			}

			// The live publish is the marker: the server hands the subscriber one connection's
			// messages in the order that connection sent them, so a refused publish that was sent
			// anyway arrives ahead of it. Its own event id keeps the stream's duplicate window from
			// taking it for the refused one.
			live := rowWait(t)
			marker := envelope
			marker.EventID = "evt-live-context"
			if err := client.PublishWithin(live, marker); err != nil {
				t.Fatalf("publish under a live context: %v", err)
			}
			first, err := received.NextMsgWithContext(live)
			if err != nil {
				t.Fatalf("the subscriber received nothing from the live publish: %v", err)
			}
			var got contracts.Envelope
			if err := json.Unmarshal(first.Data, &got); err != nil || got.EventID != marker.EventID {
				t.Fatalf("the subscriber received %s ahead of the live publish, %s: a publish under an ended context, whose caller was told it failed, was sent", first.Data, marker.EventID)
			}
			if !tc.core {
				info, err := client.JS().StreamInfo(Stream, &nats.StreamInfoRequest{SubjectsFilter: tc.topic})
				if err != nil {
					t.Fatalf("read the stream's messages on %s: %v", tc.topic, err)
				}
				if held := info.State.Subjects[tc.topic]; held != 1 {
					t.Fatalf("the stream holds %d messages on %s, want the live publish alone: a refused publish was stored", held, tc.topic)
				}
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAPublishConfirmedWithASpentDeadlinePublishesNothing(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Conn
	const subject = "notifications.team.spent-window"
	published := 0
	publish := func(msg *nats.Msg) error {
		published++
		return conn.PublishMsg(msg)
	}

	past, cancelPast := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelPast()
	cancelled, cancel := context.WithTimeout(context.Background(), time.Minute)
	cancel()
	for _, ended := range []struct {
		name string
		ctx  context.Context
		err  error
	}{
		{"a spent deadline", past, context.DeadlineExceeded},
		{"a cancelled context", cancelled, context.Canceled},
	} {
		err = client.publishConfirmed(ended.ctx, conn, &nats.Msg{Subject: subject, Data: []byte("{}")}, publish)
		want := `bus: window elapsed before the publish to "` + subject + `" was flushed: ` + ended.err.Error()
		if err == nil || err.Error() != want || !errors.Is(err, ended.err) || !errors.Is(err, ErrWindowEndedBeforePublish) {
			t.Fatalf("publishConfirmed with %s = %v, want %q wrapping %v and ErrWindowEndedBeforePublish", ended.name, err, want, ended.err)
		}
		if published != 0 {
			t.Fatalf("publishConfirmed with %s called publish %d times, want none", ended.name, published)
		}
	}

	short, cancelShort := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancelShort()
	late := 0
	lateErr := client.publishConfirmed(short, conn, &nats.Msg{Subject: subject, Data: []byte("{}")}, func(msg *nats.Msg) error {
		<-short.Done()
		late++
		return conn.PublishMsg(msg)
	})
	if late != 1 {
		t.Fatalf("publishConfirmed with a deadline that passes during the publish called publish %d times, want 1", late)
	}
	if lateErr == nil || errors.Is(lateErr, ErrWindowEndedBeforePublish) {
		t.Fatalf("publishConfirmed whose window ended after its publish = %v, want the spent window's error, not ErrWindowEndedBeforePublish", lateErr)
	}

	live := rowWait(t)
	if err := client.publishConfirmed(live, conn, &nats.Msg{Subject: subject, Data: []byte("{}")}, publish); err != nil {
		t.Fatalf("publishConfirmed with a deadline ahead: %v", err)
	}
	if published != 1 {
		t.Fatalf("publishConfirmed with a deadline ahead called publish %d times, want 1", published)
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // each answer has a wall-clock bound, heldBound and heldMargin.
func TestAPublishWhoseStateReadItsContextEndedIsAWindowEndedBeforeThePublish(t *testing.T) {
	client, hold := heldHandshakeClient(t, answered(t)...)
	conn := client.Connection()
	subject := fmt.Sprintf("held-handshake.ended-read.%d", time.Now().UnixNano())
	var published atomic.Int64
	publish := func(msg *nats.Msg) error {
		published.Add(1)
		return conn.PublishMsg(msg)
	}
	confirmed := func(t *testing.T, when string) {
		t.Helper()
		ctx := testnats.Context(t)
		if err := client.publishConfirmed(ctx, conn, &nats.Msg{Subject: subject, Data: []byte("{}")}, conn.PublishMsg); err != nil {
			t.Fatalf("control: a core publish %s answered %v, want nil", when, err)
		}
	}
	confirmed(t, "before the hold")

	hold.HoldReconnect(t, conn)
	answerByName(t, hold, conn, []heldRow{
		atBound("publishConfirmed", waitEnded, func(ctx context.Context) error {
			err := client.publishConfirmed(ctx, conn, &nats.Msg{Subject: subject, Data: []byte("{}")}, publish)
			if !errors.Is(err, ErrWindowEndedBeforePublish) {
				return fmt.Errorf("%w, which is not ErrWindowEndedBeforePublish", err)
			}
			return err
		}),
	})
	if n := published.Load(); n != 0 {
		t.Fatalf("the core publish made during the held handshake was called %d time(s), want none", n)
	}

	releaseUntilConnected(t, hold, conn)
	confirmed(t, "once the hold was released")
	if n := published.Load(); n != 0 {
		t.Fatalf("the core publish made during the held handshake was called %d time(s) after the hold's release, want none", n)
	}
}
