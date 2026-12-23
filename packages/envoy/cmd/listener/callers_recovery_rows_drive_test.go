package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A role message the role lane resolved to its holder and handed its forwarder (roleTopicDelivery,
// roleForwarder.publish), whose forward lost its reply with the connection, is reported by the
// forwarder (finishRoleForward): the sender is answered delivery_failed, the forward's slot is
// freed and the attempt is cleared, so the next send of the message is forwarded again, under the
// same Nats-Msg-Id, and the stream keeps one copy of it on the holder's agent subject.
//
//   - The forward's start (bus.Client.StartRequestStoredWithin, through startRoleForward): the hold
//     withholds the PONG of the forward's flush and the stream's acknowledgement, so the forward
//     reaches the stream while the start waits on its flush, then cuts the connection, refusing
//     every reconnect, and the start answers bus.ErrRequestLostWithConnection after its publish
//     went out.
//   - The forward's acknowledgement (bus.PendingForward.Wait, through the wait startRoleForward
//     returns): the hold withholds the acknowledgement once the forward's flush came back, then
//     cuts the connection, and the wait answers the loss.
//
// The forwards go through the row's client over the hold, whose forward windows run on a clock
// nothing moves (newHeldBounds), so the bus ends each forward; the exceptions go through the
// harness's client straight to the server. The row lets the connection back once the forwarder has
// reported the loss, and hands the role lane the same message again.
//
// The control is roleForwarder.publish freeing the slot of a forward that failed without reporting
// it (roleForwarder.release in place of roleForwarder.finish), after the start's error in one row
// and after the wait's in the other: the attempt stays recorded, and the row fails at its read of
// the attempt cache.
func TestARoleLaneForwardTheDropLostIsReportedDeliveryFailedAndForwardedAgainAtTheNextSend(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// start says the row loses the forward's start, and not its acknowledgement.
		start bool
	}{
		{"the forward's start (StartRequestStoredWithin)", true},
		{"the forward's acknowledgement (PendingForward.Wait)", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hold := testnats.StartReplyHold(t, testnats.URL(t))
			client := setupPublishTestClientOn(t, hold.URL(), bus.WithReconnectWait(10*time.Millisecond))
			harness := newListenerDeliveryHarness(t)
			const holder = "ses_lane_forward_lost_holder"
			role := "lane-forward-lost-" + id.New()[:8]
			claimRoleFor(t, harness.registry, harness.sessions, holder, role, nil)
			subject := contracts.LegacyAgentSubject(holder)

			forwards := newRowsDriveForwards(startRoleForward(client, newHeldBounds()))
			cfg := harness.config
			cfg.forwardRole = forwards.forward
			cfg = wireTestRoleForwarder(t, cfg)
			deliver := coreNATSDeliveryHandler(cfg)
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "lane-forward-lost-"+id.New())
			message := func() *natsgo.Msg {
				return &natsgo.Msg{Subject: item.Topic, Data: marshalListenerEnvelope(t, item)}
			}
			probe, err := harness.client.Conn.SubscribeSync(bus.ExceptionTopicPrefix + item.Topic)
			if err != nil {
				t.Fatalf("subscribe the exception probe: %v", err)
			}
			t.Cleanup(func() { _ = probe.Unsubscribe() })
			if err := harness.client.Conn.FlushWithContext(testwait.Context(t)); err != nil {
				t.Fatalf("flush the exception probe: %v", err)
			}

			if row.start {
				flush := hold.HoldFlush(subject)
				hold.Hold(subject)
				deliver(message())
				testwait.Receive(t, "the hold to withhold the PONG of the flush of the lane's forward", flush.Withheld())
				cutMainConnection(t, hold, client)
				lost := testwait.Receive(t, "the start of the lane's forward to end", forwards.started)
				if !errors.Is(lost, bus.ErrRequestLostWithConnection) || bus.RequestUnsent(lost) {
					t.Fatalf("the lane's forward's start ended %v while the connection was down; want bus.ErrRequestLostWithConnection after its publish went out", lost)
				}
			} else {
				held := hold.Hold(subject)
				deliver(message())
				testwait.Receive(t, "the hold to withhold the acknowledgement of the lane's forward", held.Withheld())
				testwait.Receive(t, "the hold to forward the PONG of the forward's flush", held.Flushed())
				cutMainConnection(t, hold, client)
				if err := testwait.Receive(t, "the start of the lane's forward to end", forwards.started); err != nil {
					t.Fatalf("the lane's forward's start ended %v; want it to have flushed and left the loss to its wait", err)
				}
				if lost := testwait.Receive(t, "the wait of the lane's forward to end", forwards.waited); !errors.Is(lost, bus.ErrRequestLostWithConnection) {
					t.Fatalf("the lane's forward's wait ended %v while the connection was down; want bus.ErrRequestLostWithConnection", lost)
				}
			}
			cfg.roleForwards.settled(t)
			if cfg.attemptCache.Seen(bus.MsgIDKey(item), holder) {
				t.Fatalf("the attempt of %s to %s is still recorded once the forwarder settled the lost forward; want it cleared, so the next send is forwarded again", item.DedupeKey, holder)
			}
			assertDeliveryException(t, probe, item, "delivery_failed")
			failed := linesIn(harness.logs.String(), "listener role forward failed", map[string]any{"event_id": item.EventID})
			if len(failed) != 1 || !strings.Contains(fmt.Sprint(failed[0]["error"]), bus.ErrRequestLostWithConnection.Error()) {
				t.Fatalf("the forwarder logged %v; want one failed forward naming the loss (%v)", failed, bus.ErrRequestLostWithConnection)
			}

			hold.Restore()
			testwait.Until(t, "the row's client to read its connection back", func() (bool, bool) {
				up := client.Connected()
				return up, up
			})
			deliver(message())
			cfg.roleForwards.settled(t)
			if forwarded := linesIn(harness.logs.String(), "listener role forwarded", map[string]any{"event_id": item.EventID}); len(forwarded) != 1 {
				t.Fatalf("the forwarder logged %d delivered forwards of the message sent again; want 1", len(forwarded))
			}
			forwards.requireTwoUnderOneID(t)
			if got := storedForwards(t, harness.client, subject); got != 1 {
				t.Fatalf("the stream holds %d copies on %s; want 1: both forwards carry one Nats-Msg-Id", got, subject)
			}
		})
	}
}

// rowsDriveForwards is a role forward's start that records the Nats-Msg-Id of each forward made
// through it, and hands on the first forward's start error and, for a start that answered nil, the
// first forward's wait error.
type rowsDriveForwards struct {
	start   roleForwardStart
	started chan error
	waited  chan error
	mu      sync.Mutex
	msgIDs  []string
}

func newRowsDriveForwards(start roleForwardStart) *rowsDriveForwards {
	return &rowsDriveForwards{start: start, started: make(chan error, 1), waited: make(chan error, 1)}
}

func (r *rowsDriveForwards) forward(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
	r.mu.Lock()
	r.msgIDs = append(r.msgIDs, msgID)
	first := len(r.msgIDs) == 1
	r.mu.Unlock()
	wait, err := r.start(ctx, subject, item, msgID, timeout, keep)
	if !first {
		return wait, err
	}
	r.started <- err
	if err != nil {
		return nil, err
	}
	return func() (bus.StoredAck, error) {
		ack, err := wait()
		r.waited <- err
		return ack, err
	}, nil
}

// requireTwoUnderOneID fails the test unless two forwards were made, the lost one and the one the
// next send made, under one Nats-Msg-Id.
func (r *rowsDriveForwards) requireTwoUnderOneID(t *testing.T) {
	t.Helper()
	r.mu.Lock()
	msgIDs := slices.Clone(r.msgIDs)
	r.mu.Unlock()
	if len(msgIDs) != 2 || msgIDs[0] != msgIDs[1] {
		t.Fatalf("the forwards were made under the Nats-Msg-Ids %q; want the lost one and the one the next send made, under one id", msgIDs)
	}
}

// rowsDrivePastTheEnd is how far past the stream's last sequence a resume point stands.
const rowsDrivePastTheEnd = 1000

// A read of the stream's state (bus.Client.readStreamState, under StreamIDAndLastSequence) whose
// reply the drop of its connection lost is answered by each caller that answers the loss rather
// than make the read again itself:
//
//   - resumeGap's second read, which a registration whose resume point is past the stream's end
//     makes of a consumer it found (sessionDelivery.resumeGap): the registration is refused with the
//     bus-unavailable 503 naming the loss, rather than answered a gap it did not judge, and the
//     registration its client sends again once the connection is back is answered 200 with the gap.
//     The listener's main connection goes straight to the hub, and the session-consumer connection
//     through a hold, which withholds the reply to that read, then cuts the connection and refuses
//     every reconnect until the connection reads down.
//   - The relay probe's read of the stream's identity (sessionRelays.probeIncarnationMatches,
//     Client.StreamID): the probe logs the read it could not make, answers that nothing is known
//     (probeUnknown), sends nothing, keeps the consumer and pauses again to the next rung of the
//     backoff; once the connection is back, the next probe reads again and sends the paused frame.
//     The listener's main connection goes through the hold (pausedBeforeProbeLoss).
//
// The controls are resumeGap answering its read's error as a gap, with no error, with which the
// registration is answered 200 and the row fails at its read of the 503; and probeNATS answering
// probeUnknown with a rewind, as it answers a mismatch, with which the row fails at its read of the
// probe's outcome.
func TestAStreamStateReadTheDropLostIsAnsweredByEachCallerThatAnswersTheLoss(t *testing.T) {
	t.Parallel()
	t.Run("resumeGap's second read refuses the registration 503", func(t *testing.T) {
		t.Parallel()
		rig, hold := registrationCallRig(t)
		sessionID := "ses_resume_gap_read_lost_" + id.New()
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		streamID, last, err := rig.consumers.StreamIDAndLastSequence(testwait.Context(t))
		if err != nil {
			t.Fatalf("read the stream's identity and last sequence: %v", err)
		}
		registration := consumerResumeRegistration(sessionID, "epoch-1", streamID, last+rowsDrivePastTheEnd)

		// The session's lock is the one step between the registration's first stream read
		// (consumerFor) and resumeGap's that the row can hold. The registration takes it on the
		// unchanged path first, which it leaves, and again after its first read; a lock let go goes
		// to the caller that waited first, so the row's second take is granted only once the
		// registration has let its first go, and the registration waits behind it after its first
		// read.
		locks := &rig.deps.consumers.locks
		unlock := locks.lock(sessionID)
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			recorder := httptest.NewRecorder()
			rig.mux.ServeHTTP(recorder, postJSON("/v1/interests/subscribe", registration))
			answered <- recorder
		}()
		awaitLockUsers(t, locks, sessionID, 2)
		unlock()
		unlock = locks.lock(sessionID)
		awaitLockUsers(t, locks, sessionID, 2)
		held := hold.Hold("$JS.API.STREAM.INFO." + bus.Stream)
		unlock()
		testwait.Receive(t, "the hold to withhold the reply to resumeGap's read of the stream", held.Withheld())
		testwait.Receive(t, "the hold to forward the PONG of the read's flush", held.Flushed())
		hold.Cut()
		delivery := sessionConsumersConnection{ctx: testwait.Context(t), consumers: rig.deps.consumers.consumers}
		testwait.Until(t, "the session-consumer connection to read down once the hold was cut", func() (bool, bool) {
			up := delivery.Connected()
			return up, !up
		})
		hold.Restore()
		refused := testwait.Receive(t, "the registration's answer once the connection was back", answered)
		if refused.Code != http.StatusServiceUnavailable || !strings.Contains(refused.Body.String(), bus.ErrRequestLostWithConnection.Error()) {
			t.Fatalf("the registration whose resumeGap read the drop lost answered %d %s; want 503 naming the loss (%v), not a gap it did not judge",
				refused.Code, refused.Body.String(), bus.ErrRequestLostWithConnection)
		}

		again := rig.subscribe(t, registration)
		if again.Delivery == nil || again.Delivery.Gap == nil || !*again.Delivery.Gap {
			t.Fatalf("the registration sent again once the connection was back answered %s; want gap true: its resume point is %d past the stream's end", again.raw, rowsDrivePastTheEnd)
		}
	})
	t.Run("the relay probe's stream identity read pauses the relay (probeUnknown)", func(t *testing.T) {
		t.Parallel()
		p := pausedBeforeProbeLoss(t, "ses_probe_stream_read_lost")
		before := p.rig.sessionConsumer(t, p.sessionID)
		held := p.hold.Hold("$JS.API.STREAM.INFO." + bus.Stream)
		p.fake.Set(p.backoff)
		testwait.Receive(t, "the hold to withhold the answer to the probe's read of the stream", held.Withheld())
		p.hold.Cut()
		next := p.backoff.Add(2 * relayPauseFirst)
		receipt := p.backoff.Add(relayReceiptWait)
		const rewindLine = "session relay ends its pause probe and restarts at the ack floor"
		outcome := testwait.Until(t, "the probe to pause again, arming its next backoff or the receipt wait of a frame it sent, or to rewind", func() (string, bool) {
			if len(linesIn(p.rig.harness.logs.String(), rewindLine, map[string]any{"session_id": p.sessionID})) > 0 {
				return "rewound", true
			}
			armed := p.fake.Armed()
			if slices.ContainsFunc(armed, next.Equal) || slices.ContainsFunc(armed, receipt.Equal) {
				return "paused", true
			}
			return "", false
		})
		if outcome != "paused" {
			t.Fatalf("the probe whose read of the stream the drop lost %s; want it paused again with nothing known to have changed:\n%s", outcome, p.rig.harness.logs.String())
		}
		if p.client.Connection().IsConnected() {
			t.Fatal("the probe paused again only once the main connection was back; want it paused while the connection was down")
		}
		requireRelayStillPaused(t, p.fake, next, p.silent)
		unread := edgeSessionLogLines(p.rig.harness.logs.String(), "WARN", relayProbeUnreadPrefix, p.sessionID)
		if len(unread) != 1 || unread[0]["read"] != "stream" || !strings.Contains(fmt.Sprint(unread[0]["error"]), bus.ErrRequestLostWithConnection.Error()) {
			t.Fatalf("the relay logged %v; want one WARN %q with read stream naming %q", unread, relayProbeUnreadPrefix, bus.ErrRequestLostWithConnection)
		}
		after := p.rig.sessionConsumer(t, p.sessionID)
		requireSameConsumer(t, "a probe whose read of the stream was lost", before, after)
		if after.AckFloor.Stream != p.e0Seq {
			t.Fatalf("the consumer's ack floor is %d after the probe whose read was lost; want %d: the paused frame unanswered", after.AckFloor.Stream, p.e0Seq)
		}

		p.restore(t)
		p.fake.Set(next)
		requireFrames(t, p.silent.receive(t, 1), p.e1)
		requireRewinds(t, p.rig, p.sessionID)
	})
}

// relayNoConsumerLine begins the INFO line a relay writes for a restart that found the session with
// no consumer (sessionRelays.restartFailed): it pauses until the session's next registration.
const relayNoConsumerLine = "session relay paused: the session has no consumer; its next registration creates one"

// A restart of a session's relay that finds the session's consumer missing reads the session's
// repair claims before it creates anything (consumerRepairs.beforeCreate, repairStore.list: one
// stream message get of the repair bucket per claim, repairStore.message). A listing whose reply
// the drop of the session-consumer connection lost ends the restart with ErrRepairStoreFailed over
// the loss, having created nothing, and the relay reads it as a restart whose call lost its
// connection (restartFailed, connectionLost): it waits for the connection, restarts once it is back
// and lists the claims again, and, finding none, pauses until the session's next registration
// creates its consumer. The row deletes the session's consumer, then gives the relays the binding;
// the hold withholds the listing's reply, cuts the connection and refuses every reconnect until the
// relay has logged the end of its restart. The relays run on a fake clock the row never moves
// (deliveryHeldRelayRig), so only their wait for the connection restarts the relay.
//
// The control is beforeCreate answering a listing that failed as one that found no claim: the
// restart made with the connection down reads the consumer missing at once and pauses the relay,
// and the row fails at its read of the restart's end.
func TestARepairClaimsListingTheDropLostIsMadeAgainAtTheRelaysNextRestart(t *testing.T) {
	t.Parallel()
	rig, hold := deliveryHeldRelayRig(t)
	sessionID, _ := registerForRelay(t, rig)
	name, _ := bus.SessionConsumerName(sessionID)
	js, err := testnats.Connect(t, rig.url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on the server: %v", err)
	}
	if err := js.DeleteConsumer(bus.Stream, name); err != nil {
		t.Fatalf("delete the consumer of %s: %v", sessionID, err)
	}
	listing := "$JS.API.STREAM.MSG.GET.KV_" + bus.ConsumerRepairsBucket
	held := hold.Hold(listing)
	rig.relays.setOwned(true)
	testwait.Receive(t, "the hold to withhold the reply to the restart's listing of the session's repair claims", held.Withheld())
	testwait.Receive(t, "the hold to forward the PONG of the listing's flush", held.Flushed())
	hold.Cut()
	listedAgain := hold.WatchReply(listing)
	logged := testwait.Until(t, "the relay to read the end of its restart", func() (string, bool) {
		logs := rig.harness.logs.String()
		for _, line := range []string{relayLostRestartLine, relayRetryRestartLine, relayNoConsumerLine} {
			if strings.Contains(logs, line) {
				return line, true
			}
		}
		return "", false
	})
	if logged != relayLostRestartLine {
		t.Fatalf("the relay whose listing of the repair claims the drop lost logged %q; want %q: a restart it makes again once the connection is back; log:\n%s", logged, relayLostRestartLine, rig.harness.logs.String())
	}
	hold.Restore()
	testwait.Receive(t, "the restart made once the connection was back to list the session's repair claims again and be answered", listedAgain)
	testwait.Until(t, "the restart made again to find no claim and pause the relay for the session's next registration", func() (int, bool) {
		paused := len(linesIn(rig.harness.logs.String(), relayNoConsumerLine, map[string]any{"session_id": sessionID}))
		return paused, paused == 1
	})
}

// rowsDriveWideTopics are the wide topics of the record size rows (wideTopics), past the server's
// max payload, less their last topic, a role lane, which would make the registration a claim of
// that role too.
func rowsDriveWideTopics(t *testing.T, conn *natsgo.Conn) []string {
	t.Helper()
	wide := wideTopics(300, 3900, "legion-controller")
	topics := wide[:len(wide)-1]
	if size, maxPayload := len(mustJSON(t, topics)), int(conn.MaxPayload()); size <= maxPayload {
		t.Fatalf("UNKNOWN: the topics take %d bytes as JSON, within the server's max payload of %d bytes: the records would be stored whole", size, maxPayload)
	}
	return topics
}

// registersAgainLine is the line a registration logs for each pass it makes again once a lost
// connection is back (registersAgain).
const registersAgainLine = "listener registers the session again: a store request lost its NATS connection, which is back"

// A registration whose call of a store the drop of the listener's main connection lost makes the
// call again and is answered 200: a pass's call returns the loss, which lets the session's lock
// go, and the registration waits for the connection holding nothing and makes the pass again
// (registerSession, registersAgain); the known-session record's write is sent again by the route
// (answerRegistration).
//
//   - The read of a new session's entry before its write (session.SessionRegistry.write, readLatest,
//     bus.KeyValue.GetLatest's Get, a direct get of the session's key).
//   - The read of a chunk of the session's interest record, stored in chunks past the server's max
//     payload, before the pass writes the record (store.Registry.UpsertPlanned, decodeEntry,
//     kvchunk.Read, a stream message get of the chunk from the bucket's leader).
//   - The create of a chunk of the interest record the pass writes (store.Registry.putInterestAt,
//     kvchunk.Write, bus.KeyValue.CreateWithin).
//   - The create of a chunk of the known-session record the registration writes before its answer
//     (session.KnownSessions.RecordRegistrationWithin, kvchunk.Write, bus.KeyValue.CreateWithin).
//
// The listener reaches the hub through a hold on its main connection. In the first three rows it
// withholds the call's reply and then drops the connection, which the client dials again at once
// (bus.WithPromptReconnect); in the known-session row it cuts the connection and refuses every
// reconnect until the connection reads down. The routes' bounds are held, so no budget ends the
// registration.
//
// The controls are registersAgain answering every loss as the pass's end, with which the first
// three rows are answered the bus-unavailable 503 and fail at their read of the status; and
// answerRegistration with its send-again loop taken out, with which the known-session row is
// answered 503 and fails at its read of the status.
func TestARegistrationStoreCallTheDropLostIsMadeAgainByItsRegistration(t *testing.T) {
	t.Parallel()
	t.Run("the entry write's read (GetLatest)", func(t *testing.T) {
		t.Parallel()
		rig, hold, _ := mainHeldRig(t, bus.WithPromptReconnect())
		sessionID := "ses_entry_read_lost_" + id.New()
		read := "$JS.API.DIRECT.GET.KV_" + bus.SessionBucket + ".$KV." + bus.SessionBucket + "." + sessionID
		answer := serveDropping(t, rig, hold, read, postJSON("/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1")))
		if answer.Code != http.StatusOK {
			t.Fatalf("the registration whose entry read the drop lost answered %d %s; want 200 once it registered again", answer.Code, answer.Body.String())
		}
		lines := rig.logLines(t, registersAgainLine, sessionID)
		if len(lines) != 1 {
			t.Fatalf("the registration logged %v; want the one pass it made again", lines)
		}
		if text, _ := lines[0]["error"].(string); !strings.HasPrefix(text, "write the session's entry") || strings.Contains(text, "to the bucket") || !strings.Contains(text, bus.ErrRequestLostWithConnection.Error()) {
			t.Fatalf("the registration made its pass again for %q; want the loss of its entry write's read, before any write", text)
		}
		if entry := rig.entry(t, sessionID); entry.Delivery != session.DeliveryConsumer {
			t.Fatalf("the session's entry after the registration: %+v; want consumer delivery", entry)
		}
	})
	t.Run("the interest record's chunk read (kvchunk.Read)", func(t *testing.T) {
		t.Parallel()
		rig, hold, client := mainHeldRig(t, bus.WithPromptReconnect())
		sessionID := "ses_chunk_read_lost_" + id.New()
		registration := consumerRegistration(sessionID, "epoch-1", rowsDriveWideTopics(t, client.Conn)...)
		rig.subscribe(t, registration)
		answer := serveDropping(t, rig, hold, "$JS.API.STREAM.MSG.GET.KV_"+bus.InterestBucket, postJSON("/v1/interests/subscribe", registration))
		if answer.Code != http.StatusOK {
			t.Fatalf("the registration whose read of a chunk of its interest record the drop lost answered %d %s; want 200 once it registered again", answer.Code, answer.Body.String())
		}
		lines := rig.logLines(t, registersAgainLine, sessionID)
		if len(lines) != 1 {
			t.Fatalf("the registration logged %v; want the one pass it made again", lines)
		}
		if text, _ := lines[0]["error"].(string); !strings.Contains(text, kvchunk.Prefix) || !strings.Contains(text, bus.ErrRequestLostWithConnection.Error()) {
			t.Fatalf("the registration made its pass again for %q; want the loss of its read of a chunk (%s) of the record", text, kvchunk.Prefix)
		}
	})
	t.Run("the interest record's chunk create (kvchunk.Write)", func(t *testing.T) {
		t.Parallel()
		rig, hold, client := mainHeldRig(t, bus.WithPromptReconnect())
		sessionID := "ses_chunk_create_lost_" + id.New()
		topics := rowsDriveWideTopics(t, client.Conn)
		answer := serveDropping(t, rig, hold, "$KV."+bus.InterestBucket+"."+kvchunk.Prefix, postJSON("/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1", topics...)))
		if answer.Code != http.StatusOK {
			t.Fatalf("the registration whose create of a chunk of its interest record the drop lost answered %d %s; want 200 once it registered again", answer.Code, answer.Body.String())
		}
		lines := rig.logLines(t, registersAgainLine, sessionID)
		if len(lines) != 1 {
			t.Fatalf("the registration logged %v; want the one pass it made again", lines)
		}
		if text, _ := lines[0]["error"].(string); !strings.Contains(text, "write chunk 1 of") || !strings.Contains(text, bus.ErrRequestLostWithConnection.Error()) {
			t.Fatalf("the registration made its pass again for %q; want the loss of its record's first chunk create", text)
		}
		row, _, err := rig.harness.registry.RefreshAt(testwait.Context(t), sessionID)
		if err != nil {
			t.Fatalf("read %s's interest record from the bucket: %v", sessionID, err)
		}
		for _, topic := range topics {
			if !slices.Contains(row.Topics, topic) {
				t.Fatalf("the bucket's record of %s lacks %s, one of the %d topics registered", sessionID, topic, len(topics))
			}
		}
	})
	t.Run("the known-session record's chunk create (kvchunk.Write)", func(t *testing.T) {
		t.Parallel()
		url := testnats.URL(t)
		hold := testnats.StartReplyHold(t, url)
		t.Cleanup(hold.Restore)
		client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithReplicas(1), bus.WithReconnectWait(10*time.Millisecond), answeredRequests(t))
		if err != nil {
			t.Fatalf("connect the listener's bus through the hold: %v", err)
		}
		t.Cleanup(client.Close)
		rig := newKnownSessionRigOn(t, client, url)
		rig.stillClock()
		sessionID := "ses_known_chunk_lost_" + id.New()
		held := hold.Hold("$KV." + bus.KnownSessionBucket + "." + kvchunk.Prefix)
		answers := serveInBackground(rig.mux, postJSON("/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1", rowsDriveWideTopics(t, client.Conn)...)))
		testwait.Until(t, "the hold to withhold the reply to the create of the record's first chunk", func() (struct{}, bool) {
			select {
			case recorder := <-answers:
				t.Fatalf("the registration answered %d %s before the hold withheld its record's chunk create", recorder.Code, recorder.Body.String())
			case <-held.Withheld():
				return struct{}{}, true
			default:
			}
			return struct{}{}, false
		})
		hold.Cut()
		testwait.Until(t, "the listener's connection to read down", func() (string, bool) {
			return client.Connection().Status().String(), !client.Connection().IsConnected()
		})
		hold.Restore()
		recorder := testwait.Receive(t, "the registration's answer once its connection is back", answers)
		if recorder.Code != http.StatusOK {
			t.Fatalf("the registration whose record's chunk create the drop lost answered %d %s; want 200 once it sent the record again", recorder.Code, recorder.Body.String())
		}
		retries := linesIn(rig.harness.logs.String(), "listener known-session record write sent again: no answer settled the attempt before", map[string]any{"session_id": sessionID})
		if len(retries) != 1 {
			t.Fatalf("the registration logged %d retry lines; want one", len(retries))
		}
		if cause, _ := retries[0]["error"].(string); !strings.Contains(cause, "write chunk") || !strings.Contains(cause, bus.ErrRequestLostWithConnection.Error()) {
			t.Fatalf("the retry line names %q; want the loss of the record's chunk create", cause)
		}
	})
}
