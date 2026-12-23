package main

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/listenerwire"
)

var errDeliveryWithheld = errors.New("the original frame is not addressed to this registration")
var errDeliveryAttemptTerminal = errors.New("the original delivery write is already terminal")
var errDeliveryRelayOwnerMoved = errors.New("the registration no longer selects this relay publisher")

type preparedDeliveryKey struct{}

type preparedDelivery struct {
	proof        oauthwire.DeliveryRegistrationRequest
	registration oauthwire.DeliveryRegistration
}

func preparedDeliveryOf(ctx context.Context) (preparedDelivery, bool) {
	p, ok := ctx.Value(preparedDeliveryKey{}).(preparedDelivery)
	return p, ok
}

func (run *relayRun) receiptSession() string {
	if run.registration != nil {
		return bus.RegistrationConsumerKey(run.registration.ID)
	}
	return run.sessionID
}
type registeredRelays struct {
	relays  *sessionRelays
	privacy *listenerPrivacy
	mu      sync.Mutex
	running map[string]*relayRun
}

// checkPrepared verifies the exact credential again and probes the prepared subject.
// This is not a content receipt and neither an absent subscription nor silence activates it.
func (m *registeredRelays) checkPrepared(ctx context.Context, r *http.Request, body listenerwire.SubscribeRequest) (preparedDelivery, error) {
	id := subscribeDelivery(body).RegistrationID
	input, proved := deliveryRequest(r, body.SessionID, id, "check")
	if m == nil || !proved || !deliveryUUID(id) {
		return preparedDelivery{}, errDeliveryNotVerified
	}
	registration, err := m.privacy.broker.request(ctx, input)
	if err != nil {
		return preparedDelivery{}, err
	}
	activation, cancel := context.WithTimeout(ctx, connectionProbeTimeout)
	defer cancel()
	key := bus.RegistrationConsumerKey(id)
	reply := bus.SessionReplySubject(m.relays.inbox, key)
	msg, err := m.relays.cfg.client.RequestCore(activation, registration.Subject, reply,
		nats.Header{bus.ConnectionProbeHeader: []string{"1"}})
	if err != nil || string(msg.Data) != "done" {
		return preparedDelivery{}, errDeliveryNotVerified
	}
	return preparedDelivery{proof: input, registration: registration}, nil
}

func (m *registeredRelays) probeCurrent(ctx context.Context, sessionID string) bool {
	probe, cancel := context.WithTimeout(ctx, connectionProbeTimeout)
	defer cancel()
	current, err := m.privacy.broker.current(probe, sessionID, "")
	if err != nil {
		return false
	}
	for _, registration := range current.Registrations {
		reply := bus.SessionReplySubject(m.relays.inbox, bus.RegistrationConsumerKey(registration.ID))
		msg, err := m.relays.cfg.client.RequestCore(probe, registration.Subject, reply,
			nats.Header{bus.ConnectionProbeHeader: []string{"1"}})
		if err == nil && string(msg.Data) == "done" {
			return true
		}
	}
	return false
}

// registerPreparedConsumer uses the original session's filters but keeps the cursor,
// lock and consumer of one authenticated registration. A new registration cannot use
// another registration's persisted client cursor.
func (m *sessionDelivery) registerPreparedConsumer(ctx context.Context, body listenerwire.SubscribeRequest, topics []string, prepared preparedDelivery) (sessionDeliveryOutcome, *deliveryRefusal, func()) {
	key := bus.RegistrationConsumerKey(prepared.registration.ID)
	unlock, err := m.locks.lockWithin(ctx, key)
	if err != nil {
		return sessionDeliveryOutcome{}, m.lockRefused(body.SessionID, err), noUnlock
	}
	if err := m.consumers.OpenMarker(ctx); err != nil {
		return sessionDeliveryOutcome{}, m.refused(body.SessionID, err), unlock
	}
	streamID, last, err := m.consumers.StreamIDAndLastSequence(ctx)
	if err != nil {
		return sessionDeliveryOutcome{}, m.refused(body.SessionID, err), unlock
	}
	delivery := subscribeDelivery(body)
	startSeq := uint64(0)
	if prepared.registration.Active && delivery.Resume != nil && delivery.Resume.Seq != nil &&
		delivery.Resume.StreamID == streamID && *delivery.Resume.Seq < math.MaxUint64 {
		startSeq = *delivery.Resume.Seq + 1
	}
	start, err := m.consumers.Ensure(ctx, key, sessionConsumerFilter(body.SessionID, topics), startSeq)
	if err != nil {
		return sessionDeliveryOutcome{}, m.refused(body.SessionID, err), unlock
	}
	gap, err := m.resumeGap(ctx, key, delivery.Resume, streamID, last, start)
	if err != nil {
		return sessionDeliveryOutcome{}, m.refused(body.SessionID, err), unlock
	}
	answer := m.consumerAnswer(key, streamID, delivery.Epoch, start, gap, false)
	answer.answer.Subject = prepared.registration.Subject
	return answer, nil, unlock
}

func (m *registeredRelays) activate(ctx context.Context, prepared preparedDelivery) error {
	prepared.proof.Operation = "activate"
	prepared.proof.Publisher = m.privacy.publisher
	registration, err := m.privacy.broker.request(ctx, prepared.proof)
	if err != nil {
		return err
	}
	if !registration.Active {
		return errDeliveryNotVerified
	}
	m.start(registration)
	return nil
}

func (m *registeredRelays) start(registration oauthwire.DeliveryRegistration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var previous <-chan struct{}
	if old := m.running[registration.ID]; old != nil {
		if old.registration.ExpiresAt.Equal(registration.ExpiresAt) {
			return
		}
		old.cancel(context.Canceled)
		previous = old.done
	}
	ctx, expire := context.WithDeadline(m.relays.ctx, registration.ExpiresAt)
	ctx, cancel := context.WithCancelCause(ctx)
	run := &relayRun{sessionID: registration.Session, registration: &registration, cancel: cancel,
		done: make(chan struct{}), replied: make(chan struct{}, 1)}
	m.running[registration.ID] = run
	m.relays.runs.Go(func() {
		defer expire()
		defer close(run.done)
		defer func() {
			m.mu.Lock()
			if m.running[registration.ID] == run {
				delete(m.running, registration.ID)
			}
			m.mu.Unlock()
		}()
		if previous != nil {
			select {
			case <-previous:
			case <-ctx.Done():
				return
			}
		}
		m.pull(ctx, run)
	})
}

func (m *registeredRelays) checkOwner(ctx context.Context, registration oauthwire.DeliveryRegistration) error {
	active, err := m.privacy.broker.request(ctx, oauthwire.DeliveryRegistrationRequest{
		Operation: "serve", Session: registration.Session, ID: registration.ID, Publisher: m.privacy.publisher,
	})
	if errors.Is(err, errDeliveryNotVerified) {
		return errDeliveryRelayOwnerMoved
	}
	if err != nil {
		return err
	}
	if !active.Active || active.BindingID != registration.BindingID {
		return errDeliveryRelayOwnerMoved
	}
	return nil
}

// pull binds the existing durable. It does not restart at a different registration's
// floor or move that floor on a refused/unknown address. JetStream redelivery, including
// retained frames, goes through the same final send again.
func (m *registeredRelays) pull(ctx context.Context, run *relayRun) {
	key := run.receiptSession()
	for ctx.Err() == nil {
		if err := m.checkOwner(ctx, *run.registration); errors.Is(err, errDeliveryRelayOwnerMoved) {
			return
		} else if err == nil {
			if info, err := m.relays.delivery.consumers.Info(ctx, key); err == nil {
				if streamID, err := m.relays.cfg.client.StreamID(ctx); err == nil {
					if pull, err := m.relays.delivery.consumers.Pull(ctx, key, info.Name); err == nil {
						m.serve(ctx, run, pull, streamID)
						pull.Stop()
					}
				}
			}
		}
		timer := time.NewTimer(relayRetryFirst)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (m *registeredRelays) serve(ctx context.Context, run *relayRun, pull *bus.SessionPull, streamID string) {
	for ctx.Err() == nil {
		msg, err := pull.Next(ctx)
		if err != nil {
			return
		}
		binding, verdict := m.relays.edgeWithholds(run.sessionID, msg)
		if verdict.action == framePass && bus.KeepOf(msg.Header).Recipient.ID == "" {
			if taken := m.relays.takeOverFrame(ctx, run.sessionID, msg, nil); taken.handled {
				continue
			}
		}
		switch verdict.action {
		case frameDrop:
			m.relays.acknowledgeWithheld(run.sessionID, streamID, msg, verdict.reason)
			continue
		case frameHold, frameGiveBack:
			_ = msg.NakWithDelay(relayNakDelayFor(m.relays.nakDelay, msg.Delivered))
			continue
		}
		err = m.relays.publishFrame(ctx, run, msg, streamID, false, bus.RelayGapRetention, binding)
		if err == nil {
			m.awaitReceipt(ctx, run)
		}
		pending := m.relays.forget(run)
		if errors.Is(err, errDeliveryDatabaseUnavailable) {
			m.relays.logger.LogEvent(slog.LevelWarn, "broker replied HTTP 503 DATABASE_UNAVAILABLE to a registered delivery",
				slog.String("registration_id", run.registration.ID), slog.String("stream_id", streamID),
				slog.Uint64("stream_sequence", msg.StreamSeq), slog.String("proposal_id", bus.KeepOf(msg.Header).Recipient.ID))
		}
		if errors.Is(err, errDeliveryAttemptTerminal) {
			m.relays.acknowledgeWithheld(run.sessionID, streamID, msg, "delivery_write_already_terminal")
		} else if errors.Is(err, errDeliveryWithheld) {
			m.relays.acknowledgeWithheld(run.sessionID, streamID, msg, "registration_not_addressed")
		} else if err != nil || len(pending) > 0 {
			_ = msg.NakWithDelay(relayNakDelayFor(m.relays.nakDelay, msg.Delivered))
			if errors.Is(err, errDeliveryRelayOwnerMoved) {
				run.cancel(err)
				return
			}
		}
	}
}

func (m *registeredRelays) awaitReceipt(ctx context.Context, run *relayRun) {
	timer := time.NewTimer(m.relays.receiptWait)
	defer timer.Stop()
	for {
		m.relays.framesMu.Lock()
		pending := len(run.outstanding) != 0
		m.relays.framesMu.Unlock()
		if !pending {
			return
		}
		select {
		case <-timer.C:
			return
		case <-ctx.Done():
			return
		case <-run.replied:
		}
	}
}

// publish is the last point before each NATS output, including oversized notices. The
// original frame and its project inventory are the same for the second publish.
func (m *registeredRelays) publish(ctx context.Context, run *relayRun, original bus.SessionMessage, streamID, variant string, out *nats.Msg) error {
	registration := *run.registration
	entry, found, err := m.relays.sessions.StoredByWriter(ctx, run.sessionID)
	if err != nil || !found {
		return errDeliveryVisibilityUnknown
	}
	keep := bus.KeepOf(original.Header)
	projects, complete := registeredFrameProjects(run.sessionID, original, entry.Projects, keep.DeliveryProjects)
	if !complete {
		return errDeliveryVisibilityUnknown
	}
	public, private, err := m.privacy.readVisibility(ctx, projects)
	if err != nil {
		return err
	}
	step, cancel := context.WithTimeout(ctx, 8*time.Second+2*oauthwire.DeliveryCurrentCallTimeout)
	defer cancel()
	var promise string
	var refusedBeforeSend bool
	err = m.relays.delivery.consumers.PublishDeliveryConfirmed(step, out, func() error {
		// The edge's internal NATS hop is not a recipient write. Its socket
		// rechecks the original and journals the actual output; an unreadable
		// socket decision must be able to retry the internal hop.
		if m.relays.cfg.edge == nil {
			key := oauthwire.DeliveryWriteKey{
				Registration: registration.ID, Stream: streamID, Sequence: original.StreamSeq, Transport: "nats", Variant: variant,
			}
			var admissionErr error
			promise, admissionErr = m.privacy.beginPublic(step, key, public)
			if admissionErr != nil {
				return admissionErr
			}
		}
		// A journal admission or a connection wait carries no recipient proof.
		// Read the release decision after both, inside the confirmed publish.
		if err := m.privacy.authorizeFrame(step, registration, keep, streamID, original.StreamSeq, projects, private); err != nil {
			refusedBeforeSend = true
			return err
		}
		if err := m.checkOwner(step, registration); err != nil {
			refusedBeforeSend = true
			return err
		}
		if err := step.Err(); err != nil {
			refusedBeforeSend = true
			return err
		}
		return nil
	})
	var state oauthwire.DeliveryDisposition
	var tooLarge *bus.MessageTooLargeError
	switch {
	case err == nil:
		// The flushed publish is positive evidence that the bytes left this
		// process, not a receipt from the reader. A failed flush proves nothing.
		state = oauthwire.DeliveryAccepted
	case refusedBeforeSend || errors.As(err, &tooLarge):
		state = oauthwire.DeliveryUnsent
	}
	if state != "" {
		if settleErr := m.privacy.settlePublic(context.WithoutCancel(ctx), promise, state); settleErr != nil {
			return settleErr
		}
	}
	return err
}
