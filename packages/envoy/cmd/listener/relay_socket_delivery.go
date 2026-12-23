package main

import (
	"bytes"
	"context"
	"errors"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// registeredWrite makes a fresh visibility decision on the stored original, immediately before
// the socket's real write (not on the relayed notice, and not at enqueue time). When the writer
// returns an ambiguous or partial write, its public promise stays open.
func (socket *relaySocket) registeredWrite(msg *nats.Msg, frame relayMsgFrame) error {
	p := socket.sockets.deliveryPrivacy
	registration := socket.deliveryRegistration
	if p == nil || registration == nil || msg.Subject != registration.Subject {
		return errDeliveryVisibilityUnknown
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	subject, seq, stream, err := relayNoticeIdentity(msg.Header)
	if err != nil {
		return errDeliveryVisibilityUnknown
	}
	client := socket.sockets.client
	streamID, err := client.StreamID(ctx)
	if err != nil || streamID != stream {
		return errDeliveryVisibilityUnknown
	}
	actual, err := client.NextStoredMessage(ctx, subject, seq)
	if err != nil || actual.Sequence != seq || actual.Subject != subject {
		return errDeliveryVisibilityUnknown
	}
	streamID, err = client.StreamID(ctx)
	if err != nil || streamID != stream {
		return errDeliveryVisibilityUnknown
	}
	entry, found, err := socket.sockets.sessions.StoredByWriter(ctx, socket.session)
	if err != nil || !found || !entry.BoundTo(socket.admitted.TokenID) {
		return errDeliveryVisibilityUnknown
	}
	original := bus.SessionMessage{Subject: actual.Subject, Data: actual.Data, StreamSeq: seq}
	projects, complete := registeredFrameProjects(socket.session, original, entry.Projects, actual.Keep.DeliveryProjects)
	if !complete {
		return errDeliveryVisibilityUnknown
	}
	public, private, err := p.readVisibility(ctx, projects)
	if err != nil {
		return err
	}
	socket.writeMu.Lock()
	defer socket.writeMu.Unlock()
	if socket.ended.Load() || !socket.liveAnswer() {
		return errDeliveryNotVerified
	}
	// The queue and write lock can both outlive the credential or a handover.
	// Admit the personal token again, then check the precise registration.
	final, finish := context.WithTimeout(context.Background(), 9*time.Second+oauthwire.DeliveryCurrentCallTimeout)
	defer finish()
	caller, err := socket.sockets.tokens.Admit(final, socket.raw)
	if errors.Is(err, agenttoken.ErrNotAccepted) {
		return errDeliveryWithheld
	}
	if err != nil {
		return err
	}
	if caller.TokenID != socket.admitted.TokenID {
		return errDeliveryWithheld
	}
	live, err := p.broker.request(final, oauthwire.DeliveryRegistrationRequest{
		Operation: "check", Session: socket.session, ID: registration.ID,
		Edge: edgeDeliveryCredential(socket.session, caller),
	})
	if errors.Is(err, errDeliveryNotVerified) {
		return errDeliveryWithheld
	}
	if err != nil {
		return err
	}
	if !live.Active || live.BindingID != registration.BindingID {
		return errDeliveryWithheld
	}
	variant := "frame"
	if !bytes.Equal(actual.Data, msg.Data) {
		variant = "notice"
	}
	key := oauthwire.DeliveryWriteKey{Registration: live.ID, Stream: streamID, Sequence: seq, Transport: "socket", Variant: variant}
	promise, err := p.beginPublic(final, key, public)
	if err != nil {
		return err
	}
	if err := p.authorizeFrame(final, live, actual.Keep, streamID, seq, projects, private); err != nil {
		// Synchronously refused before invoking the socket writer. A writer
		// error below is ambiguous and must not take this branch.
		if settleErr := p.settlePublic(context.WithoutCancel(final), promise, oauthwire.DeliveryUnsent); settleErr != nil {
			return settleErr
		}
		return err
	}
	if err := final.Err(); err != nil {
		if settleErr := p.settlePublic(context.WithoutCancel(final), promise, oauthwire.DeliveryUnsent); settleErr != nil {
			return settleErr
		}
		return err
	}
	socket.remember(msg.Reply)
	if err := socket.writeLocked(frame); err != nil {
		return err
	}
	return p.settlePublic(context.WithoutCancel(final), promise, oauthwire.DeliveryAccepted)
}
