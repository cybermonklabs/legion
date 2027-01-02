package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func refuseNewMessages(t *testing.T, js natsgo.JetStreamContext) (takeThem func()) {
	t.Helper()
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	taking := info.Config
	full := taking
	full.MaxMsgs = max(1, int64(info.State.Msgs))
	testnats.UpdateStream(t, js, full)
	return func() {
		t.Helper()
		testnats.UpdateStream(t, js, taking)
	}
}

func hearOn(t *testing.T, conn *natsgo.Conn, subject string) *natsgo.Subscription {
	t.Helper()
	heard, err := conn.SubscribeSync(subject)
	if err != nil {
		t.Fatalf("subscribe to %s: %v", subject, err)
	}
	t.Cleanup(func() { _ = heard.Unsubscribe() })
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription to %s: %v", subject, err)
	}
	return heard
}

func TestAMessageSentWhileTheStreamIsFullIsStoredOnceWithinItsRequest(t *testing.T) {
	t.Parallel()
	rig := newSenderLimitRig(t)
	rig.deps.clock = heldToTheGiveUp(t)
	rig.limit(600, 60)
	conn := testnats.Connect(t, rig.url)
	t.Cleanup(conn.Close)
	const sender, target, holder = "ses_full_wait", "ses_full_wait_target", "ses_full_wait_holder"
	unheld, held := "full-wait-unheld-"+id.New()[:8], "full-wait-held-"+id.New()[:8]
	team := "notifications.team.full-wait-" + id.New()
	rig.knownSender(t, sender)
	rig.live(t, target, nil)
	claimRoleFor(t, rig.deps.registry, rig.deps.sessions, holder, held, nil)
	rig.publishFrom(t, sender, "notifications.team.full-wait-first", nil).requireStatus(t, "the message that the stream holds before it is full", http.StatusOK)
	for _, row := range []struct {
		name, subject string
		status        int
		request       func() *http.Request
	}{
		{"a publish to a team topic", team, http.StatusOK, func() *http.Request { return rig.publishRequestFrom(t, sender, team, nil) }},
		{"a send to a live session", contracts.LegacyAgentSubject(target), http.StatusOK, func() *http.Request { return rig.sendRequestFrom(t, sender, target, nil) }},
		{"a publish to a role nobody holds", bus.KeptRoleSubject(unheld), http.StatusAccepted, func() *http.Request {
			return rig.publishRequestFrom(t, sender, contracts.RoleTopicPrefix+unheld, nil)
		}},
		{"a publish to a role with a live holder", contracts.LegacyAgentSubject(holder), http.StatusOK, func() *http.Request {
			return rig.publishRequestFrom(t, sender, contracts.RoleTopicPrefix+held, nil)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			heard := hearOn(t, conn, row.subject)
			takeThem := refuseNewMessages(t, rig.harness.client.JS())
			pending := rig.start(row.request())
			tries := awaitHanded(t, heard, 2)
			pending.requireUnanswered(t, "the stream took messages again")
			if first, second := tries[0].Header.Get(natsgo.MsgIdHdr), tries[1].Header.Get(natsgo.MsgIdHdr); first == "" || first != second {
				t.Errorf("the two tries carry Nats-Msg-Id %q and %q, want one id on both", first, second)
			}
			takeThem()
			pending.answer(t).requireStatus(t, row.name+" once the stream took messages again", row.status)
			if stored := rig.storedOn(t, row.subject); stored != 1 {
				t.Fatalf("the stream holds %d messages on %s, want 1", stored, row.subject)
			}
		})
	}
}

func TestAHandOffToALegionDaemonWaitsForAFullStreamOnlyWhileItsSenderWaits(t *testing.T) {
	t.Parallel()
	rig := newInProcessRig(t)
	full := fmt.Errorf("%w: refused", bus.ErrStreamFull)
	item := envelopeFor(contracts.LegacyAgentSubject(handoffAgent), "agent."+handoffAgent+"."+id.New(), "agent")
	for _, row := range []struct {
		name        string
		senderWaits bool
		tries       int
	}{
		{"its sender waits", true, 2},
		{"no sender waits", false, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			handoff := rig.stoppedAgentHandoff(t)
			tries := 0
			handoff.retain = func(context.Context, string, []byte, string) (bus.StoredAck, error) {
				if tries++; tries == 1 {
					return bus.StoredAck{}, full
				}
				return bus.StoredAck{Sequence: 7}, nil
			}
			handed, err := handoff.handOffToLegion(testwait.Context(t), legionHandoffTarget{envelope: item, session: handoffAgent, senderWaits: row.senderWaits})
			if tries != row.tries {
				t.Errorf("the hand-off was tried %d times, want %d", tries, row.tries)
			}
			if stored := err == nil && handed != nil; stored != row.senderWaits {
				t.Errorf("the hand-off = %+v, %v; want it stored: %t", handed, err, row.senderWaits)
			}
		})
	}
}

func TestPublishPastFullAnswersTheLastRefusalUnlessACopyMayBeStored(t *testing.T) {
	t.Parallel()
	full := fmt.Errorf("publish: %w", bus.ErrStreamFull)
	lost := fmt.Errorf("publish: %w", bus.ErrUnacknowledged)
	refused := errors.New("the subject is not captured")
	const budget, longerBy = 600 * time.Millisecond, time.Second
	for _, row := range []struct {
		name      string
		answers   []error
		want      error
		mayStored bool
		resent    bool
		tries     int
	}{
		{name: "the stream stays full", answers: []error{full, full, full, full, full}, want: bus.ErrStreamFull, tries: 5},
		{name: "the stream takes it", answers: []error{full, nil}, tries: 2},
		{name: "a try lost its acknowledgement and a later one is stored", answers: []error{fmt.Errorf("%w: %w", full, lost), nil}, resent: true, tries: 2},
		{name: "a try lost its acknowledgement and the stream stays full", answers: []error{fmt.Errorf("%w: %w", full, lost), full, full, full, full}, want: bus.ErrStreamFull, mayStored: true, tries: 5},
		{name: "a refusal that is not a full stream's", answers: []error{refused}, want: refused, tries: 1},
		{name: "another refusal follows", answers: []error{full, refused}, want: refused, tries: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), budget)
				defer cancel()
				tries := 0
				ack, err := publishPastFull(ctx, clock.Real(), longerBy, func(ctx context.Context) (bus.StoredAck, error) {
					tries++
					if tries > len(row.answers) {
						t.Fatalf("try %d, want %d", tries, len(row.answers))
					}
					if ctx.Err() != nil {
						t.Errorf("try %d began after its budget: %v", tries, ctx.Err())
					}
					return bus.StoredAck{}, row.answers[tries-1]
				})
				if !errors.Is(err, row.want) {
					t.Errorf("err = %v, want %v", err, row.want)
				}
				if tries != row.tries {
					t.Errorf("%d tries, want %d", tries, row.tries)
				}
				if got := mayHaveStored(err); got != row.mayStored {
					t.Errorf("%v says that a copy may be stored: %t, want %t", err, got, row.mayStored)
				}
				if ack.Resent != row.resent {
					t.Errorf("resent = %t, want %t", ack.Resent, row.resent)
				}
			})
		})
	}
}

func TestASendToAStreamThatStaysFullIsRefusedOnceItsWindowEnds(t *testing.T) {
	t.Parallel()
	rig := newSenderLimitRig(t)
	rig.deps.clock = clock.Real()
	rig.limit(600, 60)
	const sender = "ses_full_window"
	rig.knownSender(t, sender)
	topic := "notifications.team.full-window-" + id.New()
	rig.publishFrom(t, sender, "notifications.team.full-window-first", nil).requireStatus(t, "the message that the stream holds before it is full", http.StatusOK)
	refuseNewMessages(t, rig.harness.client.JS())
	began := time.Now()
	refused := rig.publishFrom(t, sender, topic, nil)
	refused.requireStatus(t, "a publish while the stream stays full", http.StatusServiceUnavailable)
	refused.requireCode(t, "a publish while the stream stays full", listenerwire.CodeStreamFull)
	if took := time.Since(began); took < publishDeliveryWindow-time.Second || took >= contracts.ListenerCallTimeout {
		t.Errorf("the publish was refused after %s, want tries until %s before the end of its %s, and an answer before its client gives up at %s",
			took, fullStreamLastTry, publishDeliveryWindow, contracts.ListenerCallTimeout)
	}
}
