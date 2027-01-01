package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dedupe"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

var errDelivererRefused = errors.New("the row refused this call")

type delivererRig struct {
	*relayRig
	clock *stateClock

	claimReads      atomic.Int64
	copies          atomic.Int64
	refuseClaimRead atomic.Bool
	refuseCopy      atomic.Bool
	holdPassCopies  atomic.Bool
}

func newDelivererRig(t *testing.T) *delivererRig {
	t.Helper()
	url := testnats.URL(t)
	client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	clock := &stateClock{}
	consumers := newSessionConsumerRigAt(t, client, url, clock.Now, session.WithSessionTTL(2*session.GoneHorizon))
	holdRouteBounds(consumers.deps)
	holdRigDeliveryBounds(t, consumers)
	relays, err := startSessionRelays(consumers.deps.consumers, consumers.harness.config, nil)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	t.Cleanup(func() { relays.stop(testwait.Context(t)) })
	relays.clock = newRelayBounds()
	relays.setOwned(endlessTerm())
	consumers.deps.confirmed = newConfirmedRecord(t)
	rig := &delivererRig{relayRig: &relayRig{sessionConsumerRig: consumers, relays: relays, url: url}, clock: clock}
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{
		relayClaimRead: func(string) error {
			rig.claimReads.Add(1)
			if rig.refuseClaimRead.Load() {
				return errDelivererRefused
			}
			return nil
		},
		relayCopy: func(string, uint64) error {
			rig.copies.Add(1)
			if rig.refuseCopy.Load() {
				return errDelivererRefused
			}
			return nil
		},
		beforeCopy: func(string, string, uint64) error {
			if rig.holdPassCopies.Load() {
				return errDelivererRefused
			}
			return nil
		},
	})
	return rig
}

func (rig *delivererRig) serveOK(t *testing.T, path string, body any) []byte {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	recorder := answeredByTheGiveUp(t, rig.mux, postJSON(path, string(encoded)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("POST %s %s: status %d, body %s; want 200", path, encoded, recorder.Code, recorder.Body.String())
	}
	return recorder.Body.Bytes()
}

func (rig *delivererRig) claim(t *testing.T, sessionID, role, instance string) {
	t.Helper()
	grantRoleClaim(t, rig.mux, sessionID, role, instance, false)
}

func (rig *delivererRig) release(t *testing.T, sessionID, role, instance string) {
	t.Helper()
	releaseRoleThrough(t, rig.mux, rig.harness.registry, sessionID, role, instance)
}

func (rig *delivererRig) publishToRole(t *testing.T, role, message string) string {
	t.Helper()
	var answer struct {
		EventID string `json:"event_id"`
	}
	raw := rig.serveOK(t, "/v1/messages/publish", roleMessage(role, "", message))
	if err := json.Unmarshal(raw, &answer); err != nil || answer.EventID == "" {
		t.Fatalf("decode the publish's answer %s: %v", raw, err)
	}
	return answer.EventID
}

func (rig *delivererRig) storeDispatchMessage(t *testing.T, sessionID, role string) string {
	t.Helper()
	item := listenerTestEnvelope(contracts.LegacyAgentSubject(sessionID), "dispatch-"+id.New())
	item.Source = "dispatch"
	item.Role = role
	rig.storeOn(t, sessionID, item)
	return item.EventID
}

func (rig *delivererRig) storeOn(t *testing.T, sessionID string, item contracts.Envelope) uint64 {
	t.Helper()
	ack, err := rig.harness.client.JS().Publish(contracts.LegacyAgentSubject(sessionID), marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatalf("store a message on %s's own subject: %v", sessionID, err)
	}
	return ack.Sequence
}

func (rig *delivererRig) storedOn(t *testing.T, subject string) []storedEnvelope {
	t.Helper()
	return storedEnvelopes(t, rig.harness.client, subject)
}

func (rig *delivererRig) lastSeqOf(t *testing.T, sessionID string, eventIDs ...string) uint64 {
	t.Helper()
	held := rig.storedOn(t, contracts.LegacyAgentSubject(sessionID))
	var last uint64
	for _, eventID := range eventIDs {
		index := slices.IndexFunc(held, func(stored storedEnvelope) bool { return stored.item.EventID == eventID })
		if index < 0 {
			t.Fatalf("the stream holds no message of event %s on %s's own subject: %v", eventID, sessionID, held)
		}
		last = max(last, held[index].seq)
	}
	return last
}

func (rig *delivererRig) keptCopies(t *testing.T, role, eventID string) int {
	t.Helper()
	return copiesOf(rig.storedOn(t, bus.KeptRoleSubject(role)), eventID)
}

func (rig *delivererRig) ackedThrough(t *testing.T, sessionID string, seq uint64) bool {
	t.Helper()
	info, err := rig.consumers.Info(testwait.Context(t), sessionID)
	return err == nil && info.AckFloor.Stream >= seq
}

func (rig *delivererRig) awaitAckedThrough(t *testing.T, sessionID string, seq uint64) {
	t.Helper()
	ctx := testwait.Context(t)
	testwait.Until(t, fmt.Sprintf("the consumer of %s to have every message through sequence %d acknowledged", sessionID, seq), func() (string, bool) {
		info, err := rig.consumers.Info(ctx, sessionID)
		if err != nil {
			return "read the consumer: " + err.Error(), false
		}
		return fmt.Sprintf("ack floor %d", info.AckFloor.Stream), info.AckFloor.Stream >= seq
	})
}

func (rig *delivererRig) relayLines(t *testing.T, sessionID, eventID string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for line := range strings.Lines(rig.harness.logs.String()) {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode the listener's log line %q: %v", line, err)
		}
		if _, names := record["holder"]; names && record["session_id"] == sessionID && record["event_id"] == eventID {
			lines = append(lines, record)
		}
	}
	return lines
}

func requireOneRelayLineEach(t *testing.T, rig *delivererRig, session, role, holder string, eventIDs ...string) {
	t.Helper()
	for _, eventID := range eventIDs {
		lines := rig.relayLines(t, session, eventID)
		if len(lines) != 1 {
			t.Errorf("the listener logged %d lines naming session %s, event %s and a holder, want exactly one: %v", len(lines), session, eventID, lines)
			continue
		}
		if lines[0]["role"] != role || lines[0]["holder"] != holder {
			t.Errorf("the line for session %s and event %s names role %v and holder %v, want %s and %s: %v",
				session, eventID, lines[0]["role"], lines[0]["holder"], role, holder, lines[0])
		}
	}
}

func aSessionMessageIsDeliveredWithNoClaimRead(t *testing.T, rig *delivererRig, sessionID string, heard *heardFrames) {
	t.Helper()
	t.Run("4 a message to the session that is not a role message is delivered with no claim read", func(t *testing.T) {
		before := rig.claimReads.Load()
		item, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
		heard.awaitEach(t, fmt.Sprintf("%s to receive the message %s to itself", sessionID, item.EventID), item.EventID)
		if reads := rig.claimReads.Load() - before; reads != 0 {
			t.Errorf("the session relay read a role claim %d times while it delivered a message that is no role message, want none", reads)
		}
	})
}

func requireOneCopyLine(t *testing.T, rig *delivererRig, session, role, holder string, seq uint64) {
	t.Helper()
	lines := linesIn(rig.harness.logs.String(), relayCopiedLine, map[string]any{"session_id": session, "stream_seq": float64(seq)})
	if len(lines) != 1 {
		t.Errorf("the listener logged %d copy lines for session %s's message at %d, want exactly one: %v", len(lines), session, seq, lines)
		return
	}
	if lines[0]["role"] != role || lines[0]["holder"] != holder {
		t.Errorf("the copy line for session %s's message at %d names role %v and holder %v, want %s and %q: %v", session, seq, lines[0]["role"], lines[0]["holder"], role, holder, lines[0])
	}
}

func TestTheRelaySaysItCopiedARoleMessageOnlyWhereItStoredTheCopy(t *testing.T) {
	t.Parallel()
	const reader, seq = "ses_relay_stored_reader", 7
	for _, row := range []struct {
		name, line        string
		withdrawn, resent bool
	}{
		{"a first copy", relayCopiedLine, false, false},
		{"a first copy sent again after its acknowledgement was lost", relayCopiedLine, false, true},
		{"a copy whose id a withdrawal mark took first", relayNotCopiedLine, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness, role := newListenerDeliveryHarness(t), "relay-stored-"+id.New()[:8]
			ctx, cfg := testwait.Context(t), harness.config
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "relay-stored-"+id.New())
			if row.withdrawn {
				if withdrawn, err := withdrawLateForward(ctx, cfg, role, reader, item, seq, bus.Keep{}); err != nil || !withdrawn {
					t.Fatalf("store the withdrawal mark: %t, %v", withdrawn, err)
				}
			}
			if publish := cfg.keepPublish; row.resent {
				cfg.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
					if _, err := publish(ctx, subject, item, msgID, keep); err != nil {
						return bus.StoredAck{}, err
					}
					ack, err := publish(ctx, subject, item, msgID, keep)
					ack.Resent = true
					return ack, err
				}
			}
			before := len(storedEnvelopes(t, harness.client, bus.KeptRoleSubject(role)))
			relays := &sessionRelays{cfg: cfg, logger: cfg.logger}
			msg := bus.SessionMessage{Subject: contracts.LegacyAgentSubject(reader), Data: marshalListenerEnvelope(t, item),
				StreamSeq: seq, Delivered: 1, StoredAt: time.Now(), SessionAcker: &failingAcker{}}
			taken := relays.takeOverCheckedFrame(ctx, reader, "stream-1", msg, checkedStoredFrame(t, msg.Subject, msg.Data), nil)
			if !taken.handled || taken.ended {
				t.Fatalf("the relay handled the message %t and acknowledged it %t, want it handled and its acknowledgement refused", taken.handled, taken.ended)
			}
			if stored := len(storedEnvelopes(t, harness.client, bus.KeptRoleSubject(role))) - before; stored != map[bool]int{false: 1, true: 0}[row.withdrawn] {
				t.Fatalf("the relay stored %d copies on the role's kept lane, want one only where no mark took its id", stored)
			}
			for _, line := range []string{relayCopiedLine, relayNotCopiedLine} {
				if lines := linesIn(harness.logs.String(), line, map[string]any{"level": "INFO", "event_id": item.EventID}); len(lines) != map[bool]int{true: 1}[line == row.line] {
					t.Errorf("the relay logged %v, want one line, saying %q", lines, row.line)
				}
			}
			if lines := linesIn(harness.logs.String(), relayUnacknowledgedLine, map[string]any{"event_id": item.EventID, "copied": !row.withdrawn}); len(lines) != 1 {
				t.Errorf("the relay logged %v for its refused acknowledgement, want one line with copied %t", lines, !row.withdrawn)
			}
		})
	}
}

func requireNoKeptCopyEnded(t *testing.T, rig *delivererRig) {
	t.Helper()
	if lines := linesIn(rig.harness.logs.String(), hourUndecodableLine, nil); len(lines) != 0 {
		t.Errorf("the listener logged %q, want no such line: %v", hourUndecodableLine, lines)
	}
	if body := metricsBody(t, rig.harness); counterValue(t, body, hourUndecodable) != -1 {
		t.Errorf("%s has a series, want none:\n%s", hourUndecodable, body)
	}
}

func TestARoleMessageIsNotDeliveredToASessionWhoseRoleWasTaken(t *testing.T) {
	t.Parallel()
	t.Run("1 after a takeover the previous holder registers again and receives none of the role's messages, each reaches the new holder, one relay line per message", func(t *testing.T) {
		t.Parallel()
		rig := newDelivererRig(t)
		const (
			previous = "ses_deliverer_one_previous"
			next     = "ses_deliverer_one_next"
			role     = "deliverer-one"
		)
		first := startSessionStandIn(t, rig.url, previous, answerReceived)
		heardFirst := hear(t, first)
		rig.subscribe(t, consumerRegistration(previous, "epoch-1"))
		rig.claim(t, previous, role, "")
		events := []string{
			rig.publishToRole(t, role, "first role message"),
			rig.publishToRole(t, role, "second role message"),
			rig.storeDispatchMessage(t, previous, role),
		}
		heardFirst.awaitEach(t, fmt.Sprintf("the holder %s to receive each of %v", previous, events), events...)
		last := rig.lastSeqOf(t, previous, events...)
		first.close()

		nextStandIn := startSessionStandIn(t, rig.url, next, answerDone)
		heardNext := hear(t, nextStandIn)
		rig.subscribe(t, consumerRegistration(next, "epoch-1"))
		rig.claim(t, next, role, "")
		heardNext.awaitEach(t, fmt.Sprintf("the new holder %s to receive each of %v once it claimed %s", next, events, role), events...)

		awaitSessionConsumerStored(t, rig.harness.client.Conn, previous)
		second := startSessionStandIn(t, rig.url, previous, answerDone)
		heardSecond := hear(t, second)
		rig.subscribe(t, consumerRegistration(previous, "epoch-2"))
		rig.awaitAckedThrough(t, previous, last)
		aSessionMessageIsDeliveredWithNoClaimRead(t, rig, previous, heardSecond)
		requireNoneHeard(t, heardSecond, "the previous holder "+previous+" registered again", events...)
		requireOneRelayLineEach(t, rig, previous, role, next, events...)
	})

	t.Run("2 with no takeover a holder that continues after more than 5 minutes without a registration receives its role messages", func(t *testing.T) {
		t.Parallel()
		rig := newDelivererRig(t)
		const (
			holder = "ses_deliverer_two_holder"
			role   = "deliverer-two"
		)
		first := startSessionStandIn(t, rig.url, holder, answerReceived)
		heardFirst := hear(t, first)
		rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
		rig.claim(t, holder, role, "")
		events := []string{
			rig.publishToRole(t, role, "first role message"),
			rig.publishToRole(t, role, "second role message"),
			rig.storeDispatchMessage(t, holder, role),
		}
		heardFirst.awaitEach(t, fmt.Sprintf("the holder %s to receive each of %v", holder, events), events...)
		last := rig.lastSeqOf(t, holder, events...)
		first.close()

		rig.clock.advance(session.LiveWindow + 30*time.Second)
		if _, state := rig.harness.sessions.Lookup(holder); state != session.Unresponsive {
			t.Fatalf("the holder %s reads %s with its last registration more than %s old, want %s", holder, state, session.LiveWindow, session.Unresponsive)
		}

		awaitSessionConsumerStored(t, rig.harness.client.Conn, holder)
		second := startSessionStandIn(t, rig.url, holder, answerDone)
		heardSecond := hear(t, second)
		rig.subscribe(t, consumerRegistration(holder, "epoch-2"))
		heardSecond.awaitEach(t, fmt.Sprintf("the holder %s that continued to receive each of %v once it registered again", holder, events), events...)
		rig.awaitAckedThrough(t, holder, last)
		aSessionMessageIsDeliveredWithNoClaimRead(t, rig, holder, heardSecond)
	})

	t.Run("2b the new holder received the copies and released the role, the previous holder registers again and receives none of them, the kept lane holds one copy of each", func(t *testing.T) {
		t.Parallel()
		rig := newDelivererRig(t)
		const (
			previous     = "ses_deliverer_twob_previous"
			next         = "ses_deliverer_twob_next"
			nextInstance = "instance-twob-next"
			role         = "deliverer-twob"
		)
		first := startSessionStandIn(t, rig.url, previous, answerReceived)
		heardFirst := hear(t, first)
		rig.subscribe(t, consumerRegistration(previous, "epoch-1"))
		rig.claim(t, previous, role, "")
		events := []string{
			rig.publishToRole(t, role, "first role message"),
			rig.publishToRole(t, role, "second role message"),
			rig.storeDispatchMessage(t, previous, role),
		}
		heardFirst.awaitEach(t, fmt.Sprintf("the holder %s to receive each of %v", previous, events), events...)
		last := rig.lastSeqOf(t, previous, events...)
		first.close()

		nextStandIn := startSessionStandIn(t, rig.url, next, answerDone)
		heardNext := hear(t, nextStandIn)
		rig.subscribe(t, consumerRegistration(next, "epoch-1"))
		rig.claim(t, next, role, nextInstance)
		heardNext.awaitEach(t, fmt.Sprintf("the new holder %s to receive each of %v once it claimed %s", next, events, role), events...)
		rig.release(t, next, role, nextInstance)

		awaitSessionConsumerStored(t, rig.harness.client.Conn, previous)
		second := startSessionStandIn(t, rig.url, previous, answerDone)
		heardSecond := hear(t, second)
		rig.subscribe(t, consumerRegistration(previous, "epoch-2"))
		rig.awaitAckedThrough(t, previous, last)
		aSessionMessageIsDeliveredWithNoClaimRead(t, rig, previous, heardSecond)
		requireNoneHeard(t, heardSecond, "the previous holder "+previous+" registered again", events...)
		for _, eventID := range events {
			if copies := rig.keptCopies(t, role, eventID); copies != 1 {
				t.Errorf("role %s's kept lane holds %d copies of event %s, want exactly one", role, copies, eventID)
			}
		}
	})

	t.Run("3a a claim read that fails neither delivers nor acknowledges the role message, which is delivered once the read answers", func(t *testing.T) {
		t.Parallel()
		rig := newDelivererRig(t)
		const (
			holder = "ses_deliverer_threea_holder"
			role   = "deliverer-threea"
		)
		standIn := startSessionStandIn(t, rig.url, holder, answerDone)
		heard := hear(t, standIn)
		rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
		rig.claim(t, holder, role, "")

		rig.refuseClaimRead.Store(true)
		eventID := rig.publishToRole(t, role, "while the claim cannot be read")
		seq := rig.lastSeqOf(t, holder, eventID)
		testwait.Until(t, fmt.Sprintf("the session relay to read role %s's claim at least twice once the message was stored", role), func() (int64, bool) {
			reads := rig.claimReads.Load()
			return reads, reads >= 2
		})
		requireNoneHeard(t, heard, "the holder "+holder+" while its role's claim could not be read", eventID)
		if rig.ackedThrough(t, holder, seq) {
			t.Errorf("the consumer of %s acknowledged the role message at sequence %d while its role's claim could not be read", holder, seq)
		}

		rig.refuseClaimRead.Store(false)
		heard.awaitEach(t, fmt.Sprintf("the holder %s to receive event %s once its role's claim answered again", holder, eventID), eventID)
		rig.awaitAckedThrough(t, holder, seq)
		aSessionMessageIsDeliveredWithNoClaimRead(t, rig, holder, heard)
	})

	t.Run("3b a copy whose publish fails neither delivers nor acknowledges the role message, which is copied once the publish answers", func(t *testing.T) {
		t.Parallel()
		rig := newDelivererRig(t)
		const (
			previous = "ses_deliverer_threeb_previous"
			next     = "ses_deliverer_threeb_next"
			role     = "deliverer-threeb"
		)
		rig.holdPassCopies.Store(true)
		previousStandIn := startSessionStandIn(t, rig.url, previous, answerDone)
		heardPrevious := hear(t, previousStandIn)
		rig.subscribe(t, consumerRegistration(previous, "epoch-1"))
		rig.claim(t, previous, role, "")
		nextStandIn := startSessionStandIn(t, rig.url, next, answerDone)
		heardNext := hear(t, nextStandIn)
		rig.subscribe(t, consumerRegistration(next, "epoch-1"))
		rig.claim(t, next, role, "")

		rig.refuseCopy.Store(true)
		late := listenerTestEnvelope(contracts.RoleTopicPrefix+role, roleForwardDedupePrefix+"late-forward-"+id.New())
		seq := rig.storeOn(t, previous, late)
		testwait.Until(t, fmt.Sprintf("the session relay to try to copy the role message %s at least twice once it was stored", late.EventID), func() (int64, bool) {
			copies := rig.copies.Load()
			return copies, copies >= 2
		})
		requireNoneHeard(t, heardPrevious, "the previous holder "+previous+" while the copy could not be stored", late.EventID)
		if rig.ackedThrough(t, previous, seq) {
			t.Errorf("the consumer of %s acknowledged the role message at sequence %d while its copy could not be stored", previous, seq)
		}
		if copies := rig.keptCopies(t, role, late.EventID); copies != 0 {
			t.Errorf("role %s's kept lane holds %d copies of event %s while the copy could not be stored, want none", role, copies, late.EventID)
		}

		rig.refuseCopy.Store(false)
		rig.awaitAckedThrough(t, previous, seq)
		if copies := rig.keptCopies(t, role, late.EventID); copies != 1 {
			t.Errorf("role %s's kept lane holds %d copies of event %s once the copy could be stored, want exactly one", role, copies, late.EventID)
		}
		heardNext.awaitEach(t, fmt.Sprintf("the new holder %s to receive event %s", next, late.EventID), late.EventID)
		aSessionMessageIsDeliveredWithNoClaimRead(t, rig, previous, heardPrevious)
		requireNoneHeard(t, heardPrevious, "the previous holder "+previous, late.EventID)
	})

	t.Run("5a role messages a strict read refuses or misreads, while another session holds the role, each reach the holder once from the role's kept lane and not the session", func(t *testing.T) {
		t.Parallel()
		rig := newDelivererRig(t)
		const (
			sessionID = "ses_deliverer_fivea_session"
			holder    = "ses_deliverer_fivea_holder"
			role      = "deliverer-fivea"
		)
		heard := hearMarks(t, rig.url, sessionID)
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		heardHolder := hearMarks(t, rig.url, holder)
		rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
		rig.claim(t, holder, role, "")

		frames := roleFramesOfEveryShape(t, role)
		seqs := rig.storeFrames(t, sessionID, frames)
		rig.awaitAckedThrough(t, sessionID, seqs[len(seqs)-1])
		heardHolder.awaitEachMark(t, fmt.Sprintf("the holder %s to receive every role message from role %s's kept lane", holder, role), frames...)
		later := laterRoleMessage(t, role)
		rig.storeFrames(t, sessionID, []markedFrame{later})
		heardHolder.awaitEachMark(t, fmt.Sprintf("the holder %s to receive %q, stored after the frames", holder, later), later)
		rig.awaitHandoverReceived(t, role, holder, heardHolder)
		aSessionMessageIsDeliveredWithNoClaimRead(t, rig, sessionID, heard)
		for i, frame := range frames {
			t.Run("case: "+frame.shape, func(t *testing.T) {
				if n := heard.countMark(frame.mark); n != 0 {
					t.Errorf("the session %s, which does not hold role %s, received %q %d times, want none: it received %v", sessionID, role, frame, n, heard.allMarks())
				}
				if n := heardHolder.countMark(frame.mark); n != 1 {
					t.Errorf("the holder %s received %q %d times, want once: it received %v", holder, frame, n, heardHolder.allMarks())
				}
				heardHolder.requireIssuedAt(t, "the holder "+holder, frame)
				if marked, _ := keptMarks(t, rig.harness.client, role, frame.mark); marked != 1 {
					t.Errorf("role %s's kept lane holds %d copies of %q, want exactly one", role, marked, frame)
				}
				requireOneCopyLine(t, rig, sessionID, role, holder, seqs[i])
			})
		}
		requireNoKeptCopyEnded(t, rig)
	})

	t.Run("5b role messages a strict read refuses or misreads, while the session holds the role, are delivered to it as before", func(t *testing.T) {
		t.Parallel()
		rig := newDelivererRig(t)
		const (
			holder = "ses_deliverer_fiveb_holder"
			role   = "deliverer-fiveb"
		)
		heard := hearMarks(t, rig.url, holder)
		rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
		rig.claim(t, holder, role, "")

		frames := roleFramesOfEveryShape(t, role)
		seqs := rig.storeFrames(t, holder, frames)
		heard.awaitEachMark(t, fmt.Sprintf("the holder %s to receive each of its role messages", holder), frames...)
		rig.awaitAckedThrough(t, holder, seqs[len(seqs)-1])
		if _, held := keptMarks(t, rig.harness.client, role, ""); held != 0 {
			t.Errorf("role %s's kept lane holds %d messages, want none: the claim names the session", role, held)
		}
		if body := metricsBody(t, rig.harness); counterValue(t, body, hourUndecodable) != -1 {
			t.Errorf("%s has a series, want none:\n%s", hourUndecodable, body)
		}
	})

	t.Run("5c messages whose role no read can tell, while another session holds a role, reach the session as every message that is no role message does, with no claim read", func(t *testing.T) {
		t.Parallel()
		rig := newDelivererRig(t)
		const (
			sessionID = "ses_deliverer_fivec_session"
			holder    = "ses_deliverer_fivec_holder"
			role      = "deliverer-fivec"
		)
		heard := hearMarks(t, rig.url, sessionID)
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		heardHolder := hearMarks(t, rig.url, holder)
		rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
		rig.claim(t, holder, role, "")

		frames := framesNoReadCanTellTheRoleOf(t)
		before := rig.claimReads.Load()
		seqs := rig.storeFrames(t, sessionID, frames)
		heard.awaitEachMark(t, fmt.Sprintf("the session %s to receive each of its messages", sessionID), frames...)
		rig.awaitAckedThrough(t, sessionID, seqs[len(seqs)-1])
		if reads := rig.claimReads.Load() - before; reads != 0 {
			t.Errorf("the session relay read a role claim %d times for messages whose role no read can tell, want none", reads)
		}
		if _, held := keptMarks(t, rig.harness.client, role, ""); held != 0 {
			t.Errorf("role %s's kept lane holds %d messages, want none", role, held)
		}
		for _, frame := range frames {
			t.Run("case: "+frame.shape, func(t *testing.T) {
				if n := heard.countMark(frame.mark); n != 1 {
					t.Errorf("the session %s received %q %d times, want once: it received %v", sessionID, frame, n, heard.allMarks())
				}
				if n := heardHolder.countMark(frame.mark); n != 0 {
					t.Errorf("the holder %s received %q %d times, want none: it received %v", holder, frame, n, heardHolder.allMarks())
				}
			})
		}
	})

	t.Run("5e a session's own frames that are no role message - plain text, a topic that is a JSON object, and one nested 10,001 deep - reach it, with no role claimed anywhere", func(t *testing.T) {
		t.Parallel()
		rig := newDelivererRig(t)
		const sessionID = "ses_deliverer_fivee_session"
		heard := hearMarks(t, rig.url, sessionID)
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))

		all := framesNoReadCanTellTheRoleOf(t)
		own := listenerTestEnvelope(contracts.AgentTopicPrefix+sessionID, "nested-deep-"+id.New())
		deep := markedFrame{shape: "a message to the session nested 10,001 deep", mark: frameMark()}
		own.PayloadSummary = deep.String()
		deep.data = nestedDeep(marshalListenerEnvelope(t, own))
		frames := []markedFrame{all[0], all[2], deep}
		before := rig.claimReads.Load()
		seqs := rig.storeFrames(t, sessionID, frames)
		heard.awaitEachMark(t, fmt.Sprintf("the session %s to receive each of its messages", sessionID), frames...)
		rig.awaitAckedThrough(t, sessionID, seqs[len(seqs)-1])
		if reads := rig.claimReads.Load() - before; reads != 0 {
			t.Errorf("the session relay read a role claim %d times for messages that are no role message, want none", reads)
		}
		for _, frame := range frames {
			t.Run("case: "+frame.shape, func(t *testing.T) {
				if n := heard.countMark(frame.mark); n != 1 {
					t.Errorf("the session %s received %q %d times, want once: it received %v", sessionID, frame, n, heard.allMarks())
				}
			})
		}
		requireNoKeptCopyEnded(t, rig)
	})

	t.Run("5d role messages of a role no session holds reach no session: the relay copies each to the role's kept lane", func(t *testing.T) {
		t.Parallel()
		rig := newDelivererRig(t)
		const (
			sessionID = "ses_deliverer_fived_session"
			role      = "deliverer-fived"
		)
		heard := hearMarks(t, rig.url, sessionID)
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))

		valid := listenerTestEnvelope(contracts.RoleTopicPrefix+role, roleForwardDedupePrefix+"no-holder-"+id.New())
		ruled := markedFrame{shape: "a role message the listener's rules take", mark: frameMark()}
		valid.PayloadSummary = ruled.String()
		ruled.data = marshalListenerEnvelope(t, valid)
		frames := []markedFrame{ruled, roleFramesOfEveryShape(t, role)[0]}
		seqs := rig.storeFrames(t, sessionID, frames)
		rig.awaitAckedThrough(t, sessionID, seqs[len(seqs)-1])
		aSessionMessageIsDeliveredWithNoClaimRead(t, rig, sessionID, heard)
		for i, frame := range frames {
			t.Run("case: "+frame.shape, func(t *testing.T) {
				if n := heard.countMark(frame.mark); n != 0 {
					t.Errorf("the session %s, while no session holds role %s, received %q %d times, want none: it received %v", sessionID, role, frame, n, heard.allMarks())
				}
				if marked, _ := keptMarks(t, rig.harness.client, role, frame.mark); marked != 1 {
					t.Errorf("role %s's kept lane holds %d copies of %q, want exactly one", role, marked, frame)
				}
				requireOneCopyLine(t, rig, sessionID, role, "", seqs[i])
			})
		}
		requireNoKeptCopyEnded(t, rig)
	})
}

// A role takeover acknowledges the session's message outside any frame's answer once it copied the
// message to the role's kept lane for the role's new holder, and that acknowledgement settles the
// message: once the stream removes the message the removal counts no stream_removed. Where the
// session naked its copy, no client entry of the message is open, and the floor that the next start
// reads drops it from the record. Where the session answered received and a new epoch of the same
// client sent the message again, the client's entry and its receipt stay open, so that floor keeps
// it and the session's done through the forgotten reply token counts one completion.
// Control: a takeover's acknowledgement that the record does not take leaves the message owed, so
// its removal counts one stream_removed.
func TestARoleTakeoversAcknowledgementSettlesTheMessage(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, holder string
		open         bool
	}{
		{"the session naked its copy", "ses_taken_ack_naked", false},
		{"the session's entry is open", "ses_taken_ack_open", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newDelivererRig(t)
			rig.relays.nakDelay = 20 * time.Millisecond
			counted := &outcomeRig{relayRig: rig.relayRig, met: countOutcomes(rig.relayRig)}
			const role = "taken-ack"
			taker := row.holder + "_taker"
			standIn := startSessionStandIn(t, rig.url, row.holder, nil)
			rig.subscribe(t, consumerRegistration(row.holder, "epoch-1"))
			rig.claim(t, row.holder, role, "")
			event := rig.storeDispatchMessage(t, row.holder, role)
			frame := standIn.receive(t, 1)[0]
			if frame.item.EventID != event {
				t.Fatalf("the holder was sent %s, want the role message %s", frame.item.EventID, event)
			}
			rig.subscribe(t, consumerRegistration(taker, "epoch-1"))
			rig.claim(t, taker, role, "")
			if row.open {
				standIn.reply(frame, bus.RelayReplyReceived)
				awaitCounts(t, counted.met, outcomeCounts{outcomeSeries(outcomeReceived): 1, openReceiptsMetric: 1})
				awaitSessionConsumerStored(t, rig.harness.client.Conn, row.holder)
				rig.subscribe(t, consumerRegistration(row.holder, "epoch-2"))
			} else {
				standIn.reply(frame, bus.RelayReplyNak)
			}
			awaitAcked(t, rig.consumers, row.holder, frame.seq)
			relayPassedTo(t, rig.relayRig, standIn, row.holder)
			counted.streamRemoved(t, frame.seq)
			open := 0.0
			if row.open {
				open = 1
			}
			requireCounts(t, counted.met, outcomeCounts{expirySeries(expiryStreamRemoved): 0, openReceiptsMetric: open})
			view := counted.restartedView(t, standIn, row.holder, consumerRegistration(row.holder, "epoch-3"))
			if held := slices.Contains(view.kept, frame.seq) || slices.Contains(view.identities, frame.seq); held != row.open {
				t.Fatalf("after the restart's floor read the record holds messages %v and settled %v, want %d held: %t", view.identities, view.kept, frame.seq, row.open)
			}
			if !row.open {
				return
			}
			standIn.reply(frame, bus.RelayReplyDone)
			awaitCounts(t, counted.met, outcomeCounts{outcomeSeries(outcomeDone): 3})
			requireCounts(t, counted.met, outcomeCounts{
				expirySeries(expiryStreamRemoved): 0, outcomeSeries(outcomeReceived): 3, openReceiptsMetric: 0,
			})
		})
	}
}

const (
	relayBenchSession = "ses_relay_bench"
	relayBenchRole    = "relay-bench"
)

type relayBench struct {
	client *bus.Client
	frames chan uint64
}

func newRelayBench(b *testing.B) *relayBench {
	b.Helper()
	url := testnats.URL(b)
	client, err := bus.ConnectOwningStream([]string{url}, heldClient(b, bus.WithReplicas(1))...)
	if err != nil {
		b.Fatalf("connect the listener: %v", err)
	}
	b.Cleanup(client.Close)
	bustest.Fixture(client.Conn)
	quiet := slog.New(slog.DiscardHandler)
	registry, err := store.Open(b.Context(), client.Conn, store.WithReplicas(1), store.WithLogger(quiet), store.WithRequestWait(untilGiveUp(b)))
	if err != nil {
		b.Fatalf("open the interest registry: %v", err)
	}
	b.Cleanup(registry.StopWatch)
	sessions, err := session.OpenSessionRegistry(b.Context(), client.Conn, session.WithSessionReplicas(1), session.WithSessionLogger(quiet), session.WithSessionRequestWait(untilGiveUp(b)))
	if err != nil {
		b.Fatalf("open the session registry: %v", err)
	}
	b.Cleanup(sessions.StopWatch)
	ready := testwait.Context(b)
	if err := registry.WaitForCacheReady(ready); err != nil {
		b.Fatalf("wait for the registry's caches: %v", err)
	}
	if err := sessions.WaitForCacheReady(ready); err != nil {
		b.Fatalf("wait for the session registry's cache: %v", err)
	}
	dedupeCache := dedupe.New[bus.MsgKey](10 * time.Minute)
	attemptCache := dedupe.New[bus.MsgKey](5 * time.Minute)
	b.Cleanup(dedupeCache.Stop)
	b.Cleanup(attemptCache.Stop)
	met := metrics.New()
	logger := logging.NewWithWriter("relay-bench", io.Discard)
	held := newHeldBounds()
	cfg := wireRoleForwarder(listenerDeliveryHandlerConfig{
		client:              client,
		forwardRole:         startRoleForward(client, held, servesEachRole),
		registry:            registry,
		sessions:            sessions,
		machineID:           "test-machine",
		clock:               held,
		dedupeCache:         dedupeCache,
		attemptCache:        attemptCache,
		logger:              logger,
		messagesReceived:    met.NewCounter("bench_messages_received", "bench"),
		messagesDelivered:   met.NewCounter("bench_messages_delivered", "bench"),
		messagesNAKed:       met.NewCounter("bench_messages_naked", "bench"),
		deliveryDuration:    met.NewHistogram("bench_delivery_duration", "bench", metrics.DefaultBuckets),
		roleKeptExpired:     met.NewCounter("bench_role_kept_expired", "bench"),
		roleDeadLetters:     met.NewCounter("bench_role_dead_letters", "bench"),
		roleReceipts:        met.NewCounter("bench_role_receipts", "bench"),
		roleKeptUndecodable: met.NewCounter("bench_role_kept_undecodable", "bench"),
		publishDeadLetter:   client.PublishOwnNotice,
		publishExpiryNotice: client.PublishKeptCopyExpiry,
		keepPublish:         client.PublishStoredAckKeptFor,
		deferredUnplaceable: newUnplaceableDeferrals(0),
		roleKeepDrains:      newRoleKeepGuards(),
		followedWakes:       &followedWakeMemo{},
		reports:             newTestReportKeeper(b, held),
		now:                 time.Now,
		consumerGrant:       &consumerGrantAnswer{},
	})
	delivery, err := connectSessionDelivery([]string{url},
		inactiveThresholdFor(sessions, defaultSessionReapInterval, defaultSessionConsumerSweepInterval),
		client, logger, heldClient(b)...)
	if err != nil {
		b.Fatalf("open the session-consumer connection: %v", err)
	}
	b.Cleanup(delivery.close)
	awaitConsumerDeletesAtEnd(b, delivery)
	cfg.consumerGrant.set(delivery.holdsConsumerGrant)
	relays, err := startSessionRelays(delivery, cfg, nil)
	if err != nil {
		b.Fatalf("start the session relays: %v", err)
	}
	b.Cleanup(func() { relays.stop(testwait.Context(b)) })
	relays.clock = newRelayBounds()
	relays.setOwned(endlessTerm())
	mux := http.NewServeMux()
	registerV1Routes(mux, &listenerDeps{client: client, registry: registry, sessions: sessions, consumers: delivery, delivery: &cfg}, "test-machine", logger)

	bench := &relayBench{client: client, frames: make(chan uint64, 16)}
	standIn := testnats.Connect(b, url)
	b.Cleanup(standIn.Close)
	if _, err := standIn.Subscribe(bus.DeliverSubject(relayBenchSession), func(msg *natsgo.Msg) {
		if msg.Header.Get(bus.ConnectionProbeHeader) == "1" {
			_ = msg.Respond([]byte(bus.RelayReplyDone))
			return
		}
		seq, err := strconv.ParseUint(msg.Header.Get(bus.RelayHeaderStreamSeq), 10, 64)
		if err != nil {
			b.Errorf("a frame carries stream sequence %q: %v", msg.Header.Get(bus.RelayHeaderStreamSeq), err)
			return
		}
		bench.frames <- seq
		_ = standIn.Publish(msg.Reply, []byte(bus.RelayReplyReceived))
		_ = standIn.Publish(msg.Reply, []byte(bus.RelayReplyDone))
	}); err != nil {
		b.Fatalf("subscribe the stand-in to its relay subject: %v", err)
	}
	if err := standIn.Flush(); err != nil {
		b.Fatalf("flush the stand-in's subscription: %v", err)
	}
	serve := func(path, body string) {
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, postJSON(path, body))
		if recorder.Code != http.StatusOK {
			b.Fatalf("POST %s %s: status %d, body %s; want 200", path, body, recorder.Code, recorder.Body.String())
		}
	}
	serve("/v1/interests/subscribe", consumerRegistration(relayBenchSession, "epoch-1"))
	if recorder := postRoleClaim(mux, relayBenchSession, relayBenchRole, "", false); recorder.Code != http.StatusOK {
		b.Fatalf("claim %s: status %d, body %s; want 200", relayBenchRole, recorder.Code, recorder.Body.String())
	}
	return bench
}

func (r *relayBench) deliver(b *testing.B, item contracts.Envelope) {
	data, err := json.Marshal(item)
	if err != nil {
		b.Fatal(err)
	}
	subject := contracts.LegacyAgentSubject(relayBenchSession)
	js := r.client.JS()
	roundTrip := func() {
		ack, err := js.Publish(subject, data)
		if err != nil {
			b.Fatalf("store the message on %s: %v", subject, err)
		}
		seq := testwait.Receive(b, "the session's frame of the message the benchmark stored", r.frames)
		if seq != ack.Sequence {
			b.Fatalf("the session received the frame of sequence %d, want %d", seq, ack.Sequence)
		}
	}
	roundTrip()
	b.ReportAllocs()
	for b.Loop() {
		roundTrip()
	}
}

func BenchmarkTheSessionRelayDeliversAFrame(b *testing.B) {
	bench := newRelayBench(b)
	b.Run("a role message of a role the session holds", func(b *testing.B) {
		bench.deliver(b, listenerTestEnvelope(contracts.RoleTopicPrefix+relayBenchRole, roleForwardDedupePrefix+"relay-bench"))
	})
	b.Run("a message to the session itself", func(b *testing.B) {
		bench.deliver(b, listenerTestEnvelope(contracts.LegacyAgentSubject(relayBenchSession), "relay-bench"))
	})
}
