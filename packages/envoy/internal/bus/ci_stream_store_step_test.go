package bus

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

func TestAnUnansweredReadOfTheCICopyStreamInAStoreAsksAgainOnceAndEndsAtAPublishsBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		read func(ctx context.Context, client *Client, epoch int64) error
		step bool
	}{
		{name: "the copy stream's state, read as a step of a store", step: true, read: func(ctx context.Context, client *Client, _ int64) error {
			_, err := client.CIStreamInfo(WithStoreStep(ctx), ciCopyStream)
			return err
		}},
		{name: "the confirmation of a copy's fence", step: true, read: func(ctx context.Context, client *Client, epoch int64) error {
			_, err := client.newCICopyFenceMarker(ctx, epoch)
			return err
		}},
		{name: "the copy stream's state, read outside a store", read: func(ctx context.Context, client *Client, _ int64) error {
			_, err := client.CIStreamInfo(ctx, ciCopyStream)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.STREAM.INFO."+ciCopyStream)
			fake := movedAtTheGiveUp(t, clocktest.New(time.Now()))
			client, err := ConnectOwningStream([]string{relay.URL()}, answered(t, WithName(t.Name()), WithClock(fake),
				WithPublishAcknowledgementClock(fake), WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour))...)
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(func() { closeClient(t, client) })
			info, err := client.JS().AddStream(&nats.StreamConfig{
				Name: ciCopyStream, Subjects: []string{topology.CICopiesSubjects}, Storage: nats.MemoryStorage,
			}, testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("make the CI copy stream: %v", err)
			}
			ctx, end := context.WithCancel(rowWait(t))
			defer end()
			relay.Arm(2)
			began := fake.Now()
			again, bound := began.Add(PublishBound/2), began.Add(PublishBound)
			read := runCall(func() (struct{}, error) { return struct{}{}, row.read(ctx, client, StreamEpoch(info.Created)) })
			if !row.step {
				testwait.Until(t, "the read's STREAM.INFO to reach the relay", func() (int, bool) { n := relay.Sent(); return n, n == 1 })
				if armed := fake.Armed(); slices.ContainsFunc(armed, bound.Equal) {
					t.Fatalf("a read outside a store armed a bound at PublishBound (%s; armed: %v), want only its context's", bound, armed)
				}
				end()
				if _, err := read.await(t, "the read whose context ended"); !errors.Is(err, context.Canceled) {
					t.Fatalf("the read outside a store ended with %v, want its context's end", err)
				}
				if sent := relay.Sent(); sent != 1 {
					t.Fatalf("the read outside a store sent %d STREAM.INFO requests, want 1", sent)
				}
				return
			}
			standJustBefore(t, fake, again, "the read's wait before it asks again")
			if sent := relay.Sent(); sent != 1 || read.ended() {
				t.Fatalf("a nanosecond before half of PublishBound the read had sent %d STREAM.INFO requests (ended: %t), want 1 and the read waiting", sent, read.ended())
			}
			fake.Set(again)
			testwait.Until(t, "the read's second STREAM.INFO to reach the relay", func() (int, bool) { n := relay.Sent(); return n, n == 2 })
			endsOnlyAt(t, fake, bound, "the read's PublishBound", read.done)
			if _, err := read.await(t, "the read that its bound ended"); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("the unanswered read ended with %v, want its PublishBound passed", err)
			}
			if sent := relay.Sent(); sent != 2 {
				t.Fatalf("the unanswered read sent %d STREAM.INFO requests, want 2: the first and one more at half of PublishBound", sent)
			}
		})
	}
}
