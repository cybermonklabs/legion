package main

import (
	"context"
	"slices"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// propose runs before the source write. Unknown current proof does not stop an all-public
// delivery, but it cannot be made up later to authorize a private copy of this record.
func (b *deliveryBroker) propose(ctx context.Context, session string, keep bus.Keep) bus.Keep {
	if b == nil || session == "" || keep.Recipient.ID != "" || keep.DeliveryCopy {
		return keep
	}
	if b.sessions != nil && len(keep.DeliveryProjects) == 0 {
		if entry, found, err := b.sessions.StoredByWriter(ctx, session); err == nil && found {
			keep.DeliveryProjects = entry.Projects
		}
	}
	current, err := b.current(ctx, session, "")
	if err != nil {
		return keep
	}
	keep.Recipient = bus.DeliveryProposal{ID: uuid.NewString(), Session: session, Generation: current.BindingID}
	return keep
}

func (b *deliveryBroker) address(ctx context.Context, proposal bus.DeliveryProposal, streamID string, seq uint64) (oauthwire.DeliveryAddress, error) {
	var result oauthwire.DeliveryAddress
	input := oauthwire.DeliveryAddressRequest{
		DeliveryProposal: oauthwire.DeliveryProposal{ID: proposal.ID, Session: proposal.Session, BindingID: proposal.Generation},
		StreamID: streamID, Sequence: seq, Confirm: true,
	}
	if err := b.post(ctx, "/v1/internal/delivery/addresses", input, &result); err != nil {
		return result, err
	}
	if result.DeliveryProposal != input.DeliveryProposal ||
		(result.State != "confirmed" && result.State != "pending" && result.State != "withheld") ||
		(result.State == "confirmed") != (len(result.Registrations) != 0) {
		return oauthwire.DeliveryAddress{}, errDeliveryBrokerUnavailable
	}
	return result, nil
}

// confirmStored reads the actual acknowledged source. A duplicate answer may name an
// older write with a different proposal; this must not attach a fresh address to it.
func (b *deliveryBroker) confirmStored(ctx context.Context, client *bus.Client, subject string, ack bus.StoredAck) {
	if b == nil || ack.Sequence == 0 {
		return
	}
	streamID, err := client.StreamID(ctx)
	if err != nil {
		return
	}
	stored, err := client.NextStoredMessage(ctx, subject, ack.Sequence)
	if err != nil || stored.Sequence != ack.Sequence || stored.Subject != subject {
		return
	}
	proposal := stored.Keep.Recipient
	if proposal.ID == "" || stored.Keep.DeliveryCopy {
		return
	}
	still, err := client.StreamID(ctx)
	if err != nil || still != streamID {
		return
	}
	_, _ = b.address(ctx, proposal, streamID, stored.Sequence)
}

func registeredPrivateTarget(address oauthwire.DeliveryAddress, registration oauthwire.DeliveryRegistration, projects []string) bool {
	return address.State == "confirmed" && address.Session == registration.Session &&
		address.BindingID == registration.BindingID && slices.Contains(address.Registrations, registration.ID) &&
		!slices.ContainsFunc(projects, func(project string) bool { return !slices.Contains(registration.Projects, project) })
}

// authorizeFrame reads the proof for this transport's exact registration. Public
// delivery does not call the private comparison; historical proof never authorizes
// a fresh public send to a former generation.
func (p *listenerPrivacy) authorizeFrame(ctx context.Context, registration oauthwire.DeliveryRegistration, keep bus.Keep, streamID string, sequence uint64, projects, private []string) error {
	// A named credential (including a restricted member's single-project
	// login) cannot use public visibility to broaden its credential scope.
	switch registration.ProjectScope {
	case oauthwire.ProjectScopeNamed, oauthwire.ProjectScopeReadNamed, oauthwire.ProjectScopeDelegated:
		if slices.ContainsFunc(projects, func(p string) bool { return !slices.Contains(registration.Projects, p) }) {
			return errDeliveryWithheld
		}
	}
	if len(private) == 0 {
		current, err := p.broker.current(ctx, registration.Session, "")
		if err != nil {
			return err
		}
		if current.BindingID != registration.BindingID || !slices.ContainsFunc(current.Registrations, func(r oauthwire.DeliveryRegistration) bool {
			return r.ID == registration.ID
		}) {
			return errDeliveryWithheld
		}
		return nil
	}
	if keep.DeliveryCopy {
		return errDeliveryWithheld
	}
	proposal := keep.Recipient
	if !deliveryUUID(proposal.ID) || proposal.Session != registration.Session || !deliveryUUID(proposal.Generation) {
		return errDeliveryWithheld
	}
	address, err := p.broker.address(ctx, proposal, streamID, sequence)
	if err != nil {
		return err
	}
	if address.State == "pending" {
		return errDeliveryVisibilityUnknown
	}
	if !registeredPrivateTarget(address, registration, private) {
		return errDeliveryWithheld
	}
	return nil
}
