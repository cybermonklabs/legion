package bus

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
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
			_, err := client.CIStreamInfoWithin(ctx, ciCopyStream)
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

// A copy of the CI copy stream that is behind answers while its group has no leader; a store's read
// of the stream's state refuses that answer and asks again, taking the leader's, and a read that only
// the copy answers fails with ErrNotFromLeader once its second of questions (LeaderAsks) is spent.
// Mutant: CIStreamInfoWithin skips the leader check (the behind answer's last sequence 1 is taken).
func TestTheCICopyStreamStateOfAStoreTakesOnlyTheLeadersAnswer(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{
		Name: ciCopyStream, Subjects: []string{topology.CICopiesSubjects}, Storage: nats.MemoryStorage,
	}); err != nil {
		t.Fatalf("make the CI copy stream: %v", err)
	}
	for seq := uint64(1); seq <= 2; seq++ {
		if ack, err := js.Publish(cievidence.CopiesSubjectPrefix+"octo-org.octo-repo.check_run.completed", []byte("copy")); err != nil || ack.Sequence != seq {
			t.Fatalf("store copy %d: %v, %v", seq, ack, err)
		}
	}
	answer, err := conn.RequestWithContext(t.Context(), "$JS.API.STREAM.INFO."+ciCopyStream, nil)
	if err != nil {
		t.Fatal(err)
	}
	var info map[string]any
	if err := json.Unmarshal(answer.Data, &info); err != nil {
		t.Fatal(err)
	}
	info["config"].(map[string]any)["num_replicas"] = 3
	info["state"].(map[string]any)["last_seq"] = 1
	info["cluster"] = map[string]any{"name": "envoy-nats", "replicas": []map[string]any{{"name": "n1"}, {"name": "n2"}, {"name": "n3"}}}
	behind, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	behindSubject := conn.NewInbox()
	testnats.RespondOn(t, conn, behindSubject, string(behind))
	relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO."+ciCopyStream)
	client, err := ConnectOwningStream([]string{relay.URL()}, answered(t, WithName(t.Name()))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	relay.Misdirect(0, 1, behindSubject)
	if state, err := client.CIStreamInfoWithin(t.Context(), ciCopyStream); err != nil || state.LastSeq != 2 {
		t.Fatalf("the read first answered by a copy with no leader = %+v, %v; want the leader's last sequence 2", state, err)
	}
	if sent := relay.Sent(); sent != 2 {
		t.Fatalf("the read sent %d STREAM.INFO requests, want 2: one the copy answered and one the leader answered", sent)
	}
	relay.Misdirect(0, math.MaxInt, behindSubject)
	if state, err := client.CIStreamInfoWithin(t.Context(), ciCopyStream); !errors.Is(err, ErrNotFromLeader) {
		t.Fatalf("the read that only a copy with no leader answers = %+v, %v; want ErrNotFromLeader", state, err)
	}
	if sent := relay.Sent(); sent < 2 {
		t.Fatalf("the read that only a copy with no leader answers sent %d STREAM.INFO requests, want it to ask again", sent)
	}
}
