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

// TestAMarkerWhosePermitHasNoVerdictHoldsANewPermitUnsent breaks a permit's commit off after its
// marker, its seal or its effect, on a stream that takes no atomic batches, and leaves the permit
// with no verdict, as a writer whose connection was lost before its resolve leaves it. A new permit
// for the same effect, before voidMarker may settle the old one (2*PublishBound), sends nothing: it
// answers ErrAutomaticDeliveryNotStarted with ErrDeliveryPermitLost, so its caller waits for the old
// permit's verdict and counts no failure. Once that verdict is in, the marker of a canceled permit
// gives way and the effect is stored once, and the marker of a committed permit refuses the new
// permit without ErrAutomaticDeliveryNotStarted.
func TestAMarkerWhosePermitHasNoVerdictHoldsANewPermitUnsent(t *testing.T) {
	t.Parallel()
	for k := 1; k <= 3; k++ { // broken off after the marker, the seal, the effect
		t.Run(fmt.Sprintf("after %d writes", k), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			client := singleWritePermitClient(t)
			session := fmt.Sprintf("ses_unsettled_%d", k)
			effect := nats.Msg{
				Subject: contracts.LegacyAgentSubject(session), Data: []byte("effect"),
				Header: nats.Header{nats.MsgIdHdr: {fmt.Sprintf("unsettled-%d", k)}},
			}
			marker := automaticDeliveryDuplicate(session, effect)
			stored := func() int {
				t.Helper()
				count := 0
				for after := uint64(1); ; count++ {
					message, err := client.NextStoredMessage(ctx, effect.Subject, after)
					if errors.Is(err, nats.ErrMsgNotFound) {
						return count
					}
					if err != nil {
						t.Fatalf("read the effect's subject: %v", err)
					}
					after = message.Sequence + 1
				}
			}
			permit := func(id string) DeliveryPermit {
				t.Helper()
				prepared, err := client.PrepareDeliveryPermit(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				return prepared
			}
			old := permit(fmt.Sprintf("unsettled-%d", k))
			published := 0
			if _, err := client.commitDeliveryPermit(ctx, old, effect, marker, nil, time.Time{}, func() error {
				if published == k {
					return errors.New("the connection was lost")
				}
				published++
				return nil
			}); err == nil {
				t.Fatalf("a commit broken off after %d writes answered no error", k)
			}
			effects := stored()
			if want := k / 3; effects != want {
				t.Fatalf("the commit broken off after %d writes left %d effects, want %d", k, effects, want)
			}

			_, err := client.commitDeliveryPermit(ctx, permit(fmt.Sprintf("unsettled-%d-next", k)), effect, marker, nil, time.Time{}, nil)
			if !errors.Is(err, ErrAutomaticDeliveryNotStarted) || !errors.Is(err, ErrDeliveryPermitLost) {
				t.Fatalf("a new permit beside a marker whose permit has no verdict answered %v; want %v with %v",
					err, ErrAutomaticDeliveryNotStarted, ErrDeliveryPermitLost)
			}
			if got := stored(); got != effects {
				t.Fatalf("the new permit beside a marker whose permit has no verdict left %d effects, want %d", got, effects)
			}

			result, err := client.ResolveDeliveryPermit(ctx, old)
			if err != nil {
				t.Fatalf("resolve the old permit: %v", err)
			}
			_, err = client.commitDeliveryPermit(ctx, permit(fmt.Sprintf("unsettled-%d-again", k)), effect, marker, nil, time.Time{}, nil)
			switch result {
			case DeliveryPermitCanceled:
				if err != nil {
					t.Fatalf("a new permit after the old one was canceled answered %v", err)
				}
			case DeliveryPermitCommitted:
				if !errors.Is(err, ErrDeliveryPermitLost) || errors.Is(err, ErrAutomaticDeliveryNotStarted) {
					t.Fatalf("a new permit after the old one committed answered %v; want the marker's refusal without %v",
						err, ErrAutomaticDeliveryNotStarted)
				}
			default:
				t.Fatalf("the old permit resolved %s", result)
			}
			if got := stored(); got != 1 {
				t.Fatalf("the effect's subject holds %d copies once the old permit has its verdict (%s), want 1", got, result)
			}
		})
	}
}
