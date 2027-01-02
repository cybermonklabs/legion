package bus

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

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

// TestAnEffectTheStreamRefusesComesBackAsTheRefusal holds that the stream's refusal of an effect
// under its seal is the commit's answer, with no doubt about the outcome, so that a caller can send
// a smaller stand-in; the permit then resolves canceled.
func TestAnEffectTheStreamRefusesComesBackAsTheRefusal(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	client := singleWritePermitClient(t)
	js, err := jetstream.New(client.Connection())
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(ctx, Stream)
	if err != nil {
		t.Fatal(err)
	}
	config := stream.CachedInfo().Config
	config.MaxMsgSize = 2048
	if _, err := js.UpdateStream(ctx, config); err != nil {
		t.Fatal(err)
	}
	permit, err := client.PrepareDeliveryPermit(ctx, "refused-effect")
	if err != nil {
		t.Fatal(err)
	}
	target := contracts.LegacyAgentSubject("ses_refused_effect")
	_, err = client.CommitDeliveryPermit(ctx, permit, nats.Msg{Subject: target, Data: bytes.Repeat([]byte("p"), 4096)})
	var refusal *nats.APIError
	if errors.Is(err, ErrUnacknowledged) || !errors.As(err, &refusal) ||
		refusal.ErrorCode != nats.ErrorCode(jetstream.JSErrCodeStreamMessageExceedsMaximum) {
		t.Fatalf("a commit of an effect past the stream's max message size = %v; want the stream's refusal, with no doubt", err)
	}
	if result, err := client.ResolveDeliveryPermit(ctx, permit); err != nil || result != DeliveryPermitCanceled {
		t.Fatalf("resolve the permit of the refused effect = %s, %v; want canceled", result, err)
	}
	if stored, err := client.LastStoredMessage(ctx, target); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("the effect's subject holds %+v, %v; want nothing", stored, err)
	}
}

// TestAnEffectWithItsOwnConditionHoldsToItsSealAndToThatCondition commits, with no frontier, an
// effect that carries its own sequence condition, as the listener's guarded cursor end does, and
// writes between the seal and the effect. The commit passes over an unrelated write; a write that
// moves the condition's subject, or a close of the seal, leaves the effect unstored and the permit
// canceled.
func TestAnEffectWithItsOwnConditionHoldsToItsSealAndToThatCondition(t *testing.T) {
	t.Parallel()
	type between func(t *testing.T, ctx context.Context, js jetstream.JetStream, target, permitSubject string, first uint64) uint64
	for _, row := range []struct {
		name    string
		between between
		stored  bool
	}{
		{name: "no write between", stored: true},
		{name: "an unrelated write between", stored: true, between: func(t *testing.T, ctx context.Context, js jetstream.JetStream, _, _ string, _ uint64) uint64 {
			ack, err := js.Publish(ctx, contracts.LegacyAgentSubject("ses_own_condition_other"), []byte("other"))
			if err != nil {
				t.Fatal(err)
			}
			return ack.Sequence
		}},
		{name: "a write that moves the condition between", between: func(t *testing.T, ctx context.Context, js jetstream.JetStream, target, _ string, first uint64) uint64 {
			ack, err := js.Publish(ctx, target, []byte("moved"), jetstream.WithExpectLastSequencePerSubject(first))
			if err != nil {
				t.Fatal(err)
			}
			return ack.Sequence
		}},
		{name: "a close of the seal between", between: func(t *testing.T, ctx context.Context, js jetstream.JetStream, _, permitSubject string, _ uint64) uint64 {
			stream, err := js.Stream(ctx, Stream)
			if err != nil {
				t.Fatal(err)
			}
			seal, err := stream.GetLastMsgForSubject(ctx, permitSubject)
			if err != nil || string(seal.Data) != string(deliveryPermitSealed) {
				t.Fatalf("the permit's last record before the effect = %+v, %v; want its seal", seal, err)
			}
			ack, err := js.Publish(ctx, permitSubject, []byte(deliveryPermitClosed), jetstream.WithExpectLastSequencePerSubject(seal.Sequence))
			if err != nil {
				t.Fatal(err)
			}
			return ack.Sequence
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			client := singleWritePermitClient(t)
			js, err := jetstream.New(client.Connection())
			if err != nil {
				t.Fatal(err)
			}
			target := contracts.LegacyAgentSubject("ses_own_condition")
			first, err := client.publishStoredRaw(ctx, target, []byte("first"), expectLastSubjectSequence(0))
			if err != nil {
				t.Fatal(err)
			}
			permit, err := client.PrepareDeliveryPermit(ctx, "own-condition")
			if err != nil {
				t.Fatal(err)
			}
			permitSubject := ControllerDeliveryPermits + permit.ID
			var published int
			var written uint64
			ack, err := client.commitDeliveryPermit(ctx, permit, nats.Msg{
				Subject: target, Data: []byte("guarded"),
				Header: nats.Header{nats.ExpectedLastSubjSeqHdr: {strconv.FormatUint(first.Sequence, 10)}},
			}, "", nil, time.Time{}, func() error {
				// The first publish is the seal, the second the effect's first write.
				if published++; published == 2 && row.between != nil {
					written = row.between(t, ctx, js, target, permitSubject, first.Sequence)
				}
				return nil
			})
			want := DeliveryPermitCanceled
			if row.stored {
				want = DeliveryPermitCommitted
				if err != nil || ack.Sequence <= max(first.Sequence, written) {
					t.Fatalf("the commit = %+v, %v; want the effect stored after %d and %d", ack, err, first.Sequence, written)
				}
			} else if ack != (StoredAck{}) || !errors.Is(err, ErrDeliveryPermitLost) || errors.Is(err, ErrUnacknowledged) {
				t.Fatalf("the commit = %+v, %v; want ErrDeliveryPermitLost with no doubt", ack, err)
			}
			if result, err := client.ResolveDeliveryPermit(ctx, permit); err != nil || result != want {
				t.Fatalf("resolve the permit = %s, %v; want %s", result, err, want)
			}
			last, err := client.LastStoredMessage(ctx, target)
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case row.stored && (last.Sequence != ack.Sequence || string(last.Data) != "guarded"):
				t.Fatalf("the effect's subject ends at %d %q; want the effect at %d", last.Sequence, last.Data, ack.Sequence)
			case !row.stored && string(last.Data) == "guarded":
				t.Fatalf("the effect's subject ends at the effect %d; want no effect", last.Sequence)
			}
		})
	}
}
