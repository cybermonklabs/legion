package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
)

// TestFirstSequenceWithinFindsTheFirstMessageOfTheWindow stores one message, waits two seconds,
// and stores two more. A one-second window must start at the first message after the wait and an
// hour's window at the stream's first message; an empty stream answers none; and a window that
// starts past the newest message, which the server answers with no message, must fail rather
// than read as the end of the stream.
func TestFirstSequenceWithinFindsTheFirstMessageOfTheWindow(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	client, err := ConnectOwningStream([]string{uri}, WithReplicas(1), WithName(t.Name()))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if seq, found, err := client.FirstSequenceWithin(ctx, time.Hour); err != nil || found {
		t.Fatalf("FirstSequenceWithin of an empty stream = %d, %v, %v; want none and no error", seq, found, err)
	}
	store := func() uint64 {
		t.Helper()
		ack, err := client.JS().Publish(KeptRoleSubject("first-within"), []byte("{}"), nats.Context(ctx))
		if err != nil {
			t.Fatalf("store a message: %v", err)
		}
		return ack.Sequence
	}
	before := store()
	time.Sleep(2 * time.Second)
	after := store()
	store()

	for _, row := range []struct {
		name   string
		window time.Duration
		want   uint64
	}{
		{name: "a one-second window starts after the two-second gap", window: time.Second, want: after},
		{name: "an hour's window starts at the stream's first message", window: time.Hour, want: before},
	} {
		got, found, err := client.FirstSequenceWithin(ctx, row.window)
		if err != nil || !found || got != row.want {
			t.Errorf("%s: FirstSequenceWithin(%v) = %d, %v, %v; want %d", row.name, row.window, got, found, err, row.want)
		}
	}
	got, found, err := client.FirstSequenceWithin(ctx, -time.Hour)
	if err == nil || !errors.Is(err, nats.ErrMsgNotFound) {
		t.Errorf("FirstSequenceWithin(-1h), a start past the newest message, = %d, %v, %v; want the server's answer of no message as an error", got, found, err)
	}
}
