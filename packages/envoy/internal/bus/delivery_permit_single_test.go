package bus

import (
	"errors"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAWriteUnderASealIsStoredOnlyWhileTheSealIsLast proves the header that holds an effect to its
// permit's seal: the stream checks the last sequence of the permit's subject, not of the effect's.
func TestAWriteUnderASealIsStoredOnlyWhileTheSealIsLast(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	client := singleWritePermitClient(t)
	watch, err := client.watchForSend(ctx)
	if err != nil {
		t.Fatal(err)
	}
	permit, err := client.PrepareDeliveryPermit(ctx, "seal-header")
	if err != nil {
		t.Fatal(err)
	}
	target := contracts.LegacyAgentSubject("ses_seal_header")
	permitSubject := ControllerDeliveryPermits + permit.ID
	sealed, err := client.writeDeliveryPart(ctx, watch, deliveryPermitSeal(permit, target, 0))
	if err != nil {
		t.Fatal(err)
	}
	effect := func(data string) *nats.Msg {
		msg := &nats.Msg{Subject: target, Data: []byte(data), Header: nats.Header{}}
		underSeal(msg.Header, permitSubject, sealed.Sequence)
		return msg
	}
	// Control: while the seal is last on the permit's subject, the stream stores the write, though
	// the effect's own subject holds nothing at the seal's sequence.
	stored, err := client.writeDeliveryPart(ctx, watch, effect("under the seal"))
	if err != nil || stored.Sequence <= sealed.Sequence {
		t.Fatalf("a write under the last seal = %+v, %v; want it stored", stored, err)
	}
	if _, err := client.writeDeliveryPart(ctx, watch, deliveryPermitRecord(permit, deliveryPermitClosed, sealed.Sequence)); err != nil {
		t.Fatal(err)
	}
	_, err = client.writeDeliveryPart(ctx, watch, effect("after the close"))
	var refusal *nats.APIError
	if !errors.Is(err, ErrDeliveryPermitLost) || !errors.As(err, &refusal) || refusal.ErrorCode != nats.JSErrCodeStreamWrongLastSequence {
		t.Fatalf("a write under a seal that is no longer last = %v; want the stream's wrong last sequence refusal", err)
	}
	last, err := client.LastStoredMessage(ctx, target)
	if err != nil || last.Sequence != stored.Sequence {
		t.Fatalf("the effect's subject holds %+v, %v; want only the write at %d", last, err, stored.Sequence)
	}
}

// TestNoEffectIsStoredUnderASealAfterItsPermitResolves breaks a commit after its seal and resolves
// the permit: the resolve closes the seal, so a write held to it is refused.
func TestNoEffectIsStoredUnderASealAfterItsPermitResolves(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	client := singleWritePermitClient(t)
	watch, err := client.watchForSend(ctx)
	if err != nil {
		t.Fatal(err)
	}
	permit, err := client.PrepareDeliveryPermit(ctx, "resolved-seal")
	if err != nil {
		t.Fatal(err)
	}
	target := contracts.LegacyAgentSubject("ses_resolved_seal")
	permitSubject := ControllerDeliveryPermits + permit.ID
	sealed, err := client.writeDeliveryPart(ctx, watch, deliveryPermitSeal(permit, target, 0))
	if err != nil {
		t.Fatal(err)
	}
	if result, err := client.ResolveDeliveryPermit(ctx, permit); err != nil || result != DeliveryPermitCanceled {
		t.Fatalf("resolve a sealed permit with no effect = %s, %v; want canceled", result, err)
	}
	late := &nats.Msg{Subject: target, Data: []byte("late"), Header: nats.Header{}}
	underSeal(late.Header, permitSubject, sealed.Sequence)
	if _, err := client.writeDeliveryPart(ctx, watch, late); !errors.Is(err, ErrDeliveryPermitLost) {
		t.Fatalf("a write under the seal after the resolve = %v; want the stream's refusal", err)
	}
	if stored, err := client.LastStoredMessage(ctx, target); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("the effect's subject holds %+v, %v; want nothing", stored, err)
	}
}
