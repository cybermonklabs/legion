//go:build testhooks

package bus

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAConsumerMadeAfterALossWhoseCreateHadNoAnswerIsKeptAndToldOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		again func(ctx context.Context, r *oldEndRig) (SessionConsumerStart, error)
	}{
		{"by the relay's next restart", func(ctx context.Context, r *oldEndRig) (SessionConsumerStart, error) {
			return r.consumers.RestartAtFloor(ctx, r.session, r.filters)
		}},
		{"by a registration", func(ctx context.Context, r *oldEndRig) (SessionConsumerStart, error) {
			return r.consumers.Ensure(ctx, r.session, r.filters, 0)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			eachNamingMode(t, func(t *testing.T, mode consumernames.Mode) {
				r := newOldEndRig(t, mode, 5)
				ctx := testwait.Context(t)
				first := streamStateOf(t, r.consumers).firstSeq
				r.copies.NameEnd(r.stored[1], -serverClocksApart)
				r.requireKept(t, r.restart(t), true)
				r.copies.StoreLaterFrom(r.stored[1])
				r.copies.NameEnd(r.stored[1], testnats.PastServerClocks)
				lost := errors.New("the create had no answer")
				var landed *jetstream.ConsumerInfo
				r.consumers.SetCreateFault(func(name string) error {
					config := r.consumers.freshConfig(name, r.session, first, SessionConsumerFilters(SessionOwnSubjects(r.session), r.filters), 0)
					if mode == consumernames.ModeFixed {
						config.Metadata = nil
					}
					info, err := r.consumers.upsert(ctx, name, config, "create")
					landed = info
					return errors.Join(lost, err)
				})
				start, err := r.consumers.RestartAtFloor(ctx, r.session, r.filters)
				r.consumers.SetCreateFault(nil)
				if landed == nil {
					t.Fatalf("the restart whose create had no answer = %+v, %v, and left no consumer", start, err)
				}
				if mode == consumernames.ModeFixed {
					if !errors.Is(err, lost) {
						t.Fatalf("the restart whose create had no answer = %+v, %v; want %v", start, err, lost)
					}
					start, err = row.again(ctx, r)
				}
				if err != nil || !start.Clamped || start.Name != landed.Name || !start.CreatedAt.Equal(landed.Created) {
					t.Fatalf("the next start = %+v, %v; want the consumer %s made at %s, told as a start after a loss", start, err, landed.Name, landed.Created)
				}
				r.handleStored(t, start.Name)
				r.copies.NameTrueEnd()
				if again, err := row.again(ctx, r); err != nil || again.Created || again.Clamped || again.Unsettled || !again.CreatedAt.Equal(landed.Created) {
					t.Fatalf("the start after it = %+v, %v; want the consumer kept, and nothing told again", again, err)
				}
			})
		})
	}
}

func TestADeleteThatBroughtNoAnswerIsRepeatedWithWhatWasKnownOfTheLoss(t *testing.T) {
	t.Parallel()
	r := newOldEndRig(t, consumernames.ModeFixed, 5)
	ctx := testwait.Context(t)
	first := streamStateOf(t, r.consumers).firstSeq
	r.copies.NameEnd(r.stored[1], 0)
	r.requireKept(t, r.restart(t), true)
	r.copies.StoreLaterFrom(r.stored[2])
	r.copies.NameTrueEnd()
	publishStored(t, r.owner, r.filters[0], "stored after the loss")
	waitUntil(t, "the consumer to count the message that waits", func() (bool, string) {
		waits := consumerInfo(t, r.consumers, r.session).NumPending
		return waits == 1, fmt.Sprintf("it counts %d", waits)
	})
	r.consumers.SetDeleteSendFault(func(string) error { return errors.New("the delete's request was lost") })
	deleted, err := r.consumers.Delete(ctx, r.session, nil)
	r.consumers.SetDeleteSendFault(nil)
	if !errors.Is(err, errDeleteUnanswered) || deleted.Deleted || deleted.Floor != first-1 || deleted.Owed != 1 {
		t.Fatalf("Delete whose request was lost = %+v, %v; want %v, the floor %d, before the stream's first message, and the message that waits owed", deleted, err, errDeleteUnanswered, first-1)
	}
	if deleted, err := r.consumers.Delete(ctx, r.session, nil); err != nil || !deleted.Deleted || deleted.Floor != first-1 {
		t.Fatalf("the repeat of the delete = %+v, %v; want the consumer deleted and the floor %d again, since the stream lost messages that the consumer was past", deleted, err, first-1)
	}
}
