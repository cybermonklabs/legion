package bus

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// singleWritePermitClient serves a client over a stream that takes no atomic batches.
func singleWritePermitClient(t *testing.T) *Client {
	t.Helper()
	ctx := testwait.Context(t)
	_, url := testnats.Start(t)
	client := serverClient(t, url)
	js, err := jetstream.New(client.Connection())
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{
		Name: Stream, Subjects: StreamCarriedSubjects(), Storage: jetstream.MemoryStorage,
	})
	if err != nil {
		t.Fatal(err)
	}
	if stream.CachedInfo().Config.AllowAtomicPublish {
		t.Fatal("UNKNOWN: the stream takes atomic batches")
	}
	return client
}

// TestACommitBrokenOffAfterAnyWriteLeavesEachEffectWithItsVerdict breaks a permit's commit, on a
// stream that takes no atomic batches, before each of its single writes and resolves the permit. The
// permit ends committed exactly where its effect is stored, a canceled permit leaves no effect, and
// the duplicate marker holds only a committed effect: a new permit for a canceled effect stores it
// once, and one for a committed effect stores nothing.
func TestACommitBrokenOffAfterAnyWriteLeavesEachEffectWithItsVerdict(t *testing.T) {
	t.Parallel()
	const writes = 4 // the marker, the seal, the effect and the committed record
	for k := 0; k <= writes; k++ {
		t.Run(fmt.Sprintf("after %d writes", k), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			client := singleWritePermitClient(t)
			session := fmt.Sprintf("ses_break_%d", k)
			effect := nats.Msg{
				Subject: contracts.LegacyAgentSubject(session), Data: []byte("effect"),
				Header: nats.Header{nats.MsgIdHdr: {fmt.Sprintf("break-%d", k)}},
			}
			marker := automaticDeliveryDuplicate(session, effect)
			permit, err := client.PrepareDeliveryPermit(ctx, fmt.Sprintf("break-%d", k))
			if err != nil {
				t.Fatal(err)
			}
			published := 0
			broken := errors.New("the run broke off")
			ack, err := client.commitDeliveryPermit(ctx, permit, effect, marker, nil, time.Time{}, func() error {
				if published == k {
					return broken
				}
				published++
				return nil
			})
			if k < writes && (err == nil || ack != (StoredAck{})) {
				t.Fatalf("a commit broken off after %d writes answered %+v, %v", k, ack, err)
			}
			if k == writes && err != nil {
				t.Fatalf("a commit with no break answered %v", err)
			}
			result, err := client.ResolveDeliveryPermit(ctx, permit)
			if err != nil {
				t.Fatalf("resolve the permit: %v", err)
			}
			want := DeliveryPermitCanceled
			if k >= 3 {
				want = DeliveryPermitCommitted
			}
			if result != want {
				t.Fatalf("the permit broken off after %d writes resolved %s, want %s", k, result, want)
			}
			if again, err := client.ResolveDeliveryPermit(ctx, permit); err != nil || again != result {
				t.Fatalf("a second resolve = %s, %v; want %s", again, err, result)
			}

			stored, err := client.LastStoredMessage(ctx, effect.Subject)
			if result == DeliveryPermitCommitted && err != nil {
				t.Fatalf("a committed permit left no effect: %v", err)
			}
			if result == DeliveryPermitCanceled && !errors.Is(err, nats.ErrMsgNotFound) {
				t.Fatalf("a canceled permit left %+v, %v on the effect's subject; want nothing", stored, err)
			}

			next, err := client.PrepareDeliveryPermit(ctx, fmt.Sprintf("break-%d-again", k))
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.commitDeliveryPermit(ctx, next, effect, marker, nil, time.Time{}, nil)
			if result == DeliveryPermitCanceled && err != nil {
				t.Fatalf("a new permit for the effect after a canceled one answered %v", err)
			}
			if result == DeliveryPermitCommitted && !errors.Is(err, ErrDeliveryPermitLost) {
				t.Fatalf("a new permit for a committed effect answered %v; want the marker's refusal", err)
			}
			first, err := client.NextStoredMessage(ctx, effect.Subject, 1)
			if err != nil {
				t.Fatalf("read the effect: %v", err)
			}
			if extra, err := client.NextStoredMessage(ctx, effect.Subject, first.Sequence+1); !errors.Is(err, nats.ErrMsgNotFound) {
				t.Fatalf("the effect's subject holds a second copy %+v, %v", extra, err)
			}
		})
	}
}
