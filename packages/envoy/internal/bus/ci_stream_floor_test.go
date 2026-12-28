package bus

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/streamfloor"
)

// TestTheOldestPendingBelowTheReadFloorIsTheFloorsStoreTime stores three messages of one size on
// a filter's subject, with the read floor two messages from the end, at the second. From an ack
// floor below the read floor, the oldest pending message must read as the floor's store time, said
// to be the floor's bound, with no read by subject sent. From an ack floor at the second message,
// the oldest pending must be the third's store time, read by subject from the third and measured.
func TestTheOldestPendingBelowTheReadFloorIsTheFloorsStoreTime(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	client, err := ConnectOwningStream([]string{uri}, WithReplicas(1), WithName(t.Name()))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	const subject = "notifications.team.ci-oldest-pending"
	var stored []StoredMessage
	for range 3 {
		ack, err := client.JS().Publish(subject, []byte(`{"pending":true}`), nats.Context(ctx))
		if err != nil {
			t.Fatal(err)
		}
		message, err := client.StoredMessageAt(ctx, ack.Sequence)
		if err != nil {
			t.Fatal(err)
		}
		stored = append(stored, message)
	}
	info, err := client.JS().StreamInfo(Stream, nats.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	client.ciReadFloorBounds = streamfloor.Bounds{Window: time.Hour, Bytes: 2*info.State.Bytes/info.State.Msgs + 1}
	wire := watchReadsBySubject(t, uri)

	oldest, found, bounded, err := client.FirstStoredAfter(ctx, 0, []string{subject})
	if err != nil || !found || !bounded || !oldest.Equal(stored[1].Time) {
		t.Fatalf("the oldest pending from an ack floor of 0 is %v (found %t, bounded %t, %v), want the floor's store time %v at %d as its bound, not the first message's %v",
			oldest, found, bounded, err, stored[1].Time, stored[1].Sequence, stored[0].Time)
	}
	if sent := wire.of(client, subject); len(sent) != 0 {
		t.Fatalf("the oldest pending below the floor read %s by subject from %v, want no read", subject, sent)
	}
	oldest, found, bounded, err = client.FirstStoredAfter(ctx, stored[1].Sequence, []string{subject})
	if err != nil || !found || bounded || !oldest.Equal(stored[2].Time) {
		t.Fatalf("the oldest pending from an ack floor at %d is %v (found %t, bounded %t, %v), want the third message's store time %v, measured", stored[1].Sequence, oldest, found, bounded, err, stored[2].Time)
	}
	if sent := wire.of(client, subject); len(sent) != 1 || sent[0] != stored[2].Sequence {
		t.Fatalf("the oldest pending above the floor read %s by subject from %v, want one read from %d", subject, sent, stored[2].Sequence)
	}
}
