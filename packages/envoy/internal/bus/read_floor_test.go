package bus

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
)

// TestReadFloorBoundsTheReadsByTimeAndByBytes stores one message, waits two seconds, and stores
// four more of the same size. A one-second window must start at the first message after the
// wait, with its store time, and an hour's window at the stream's first message. A byte bound of
// two messages' worth by the stream's own count, under an hour's window, must start two messages
// before the end instead. An empty stream answers none, and a window that starts past the newest
// message, which the server answers with no message, must fail rather than read as the end of
// the stream.
func TestReadFloorBoundsTheReadsByTimeAndByBytes(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	client, err := ConnectOwningStream([]string{uri}, WithReplicas(1), WithName(t.Name()))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if seq, _, found, err := client.ReadFloor(ctx, time.Hour, math.MaxUint64); err != nil || found {
		t.Fatalf("ReadFloor of an empty stream = %d, %v, %v; want none and no error", seq, found, err)
	}
	var stored []uint64
	store := func() {
		t.Helper()
		ack, err := client.JS().Publish(KeptRoleSubject("read-floor"), []byte("{}"), nats.Context(ctx))
		if err != nil {
			t.Fatalf("store a message: %v", err)
		}
		stored = append(stored, ack.Sequence)
	}
	store()
	time.Sleep(2 * time.Second)
	for range 4 {
		store()
	}
	info, err := client.JS().StreamInfo(Stream, nats.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	afterGap, err := client.StoredMessageAtInTurn(ctx, stored[1])
	if err != nil {
		t.Fatal(err)
	}
	twoMessages := 2 * info.State.Bytes / info.State.Msgs

	for _, row := range []struct {
		name     string
		window   time.Duration
		maxBytes uint64
		want     uint64
	}{
		{name: "a one-second window starts after the two-second gap", window: time.Second, maxBytes: math.MaxUint64, want: stored[1]},
		{name: "control: an hour's window with no byte bound starts at the stream's first message", window: time.Hour, maxBytes: math.MaxUint64, want: stored[0]},
		{name: "an hour's window bounded to two messages' bytes starts two messages before the end", window: time.Hour, maxBytes: twoMessages, want: stored[len(stored)-2]},
	} {
		got, at, found, err := client.ReadFloor(ctx, row.window, row.maxBytes)
		if err != nil || !found || got != row.want {
			t.Errorf("%s: ReadFloor(%v, %d) = %d, %v, %v; want %d", row.name, row.window, row.maxBytes, got, found, err, row.want)
		}
		if row.want == stored[1] && !at.Equal(afterGap.Time) {
			t.Errorf("%s: ReadFloor's store time is %v, want %v, the store time of the message at %d", row.name, at, afterGap.Time, stored[1])
		}
	}
	got, _, found, err := client.ReadFloor(ctx, -time.Hour, math.MaxUint64)
	if err == nil || !errors.Is(err, nats.ErrMsgNotFound) {
		t.Errorf("ReadFloor(-1h), a start past the newest message, = %d, %v, %v; want the server's answer of no message as an error", got, found, err)
	}
}
