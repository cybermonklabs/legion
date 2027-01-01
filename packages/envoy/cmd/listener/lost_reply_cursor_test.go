package main

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestAKeptLaneCursorWriteWhoseAckTheDropLostIsReadBackAsLanded(t *testing.T) {
	t.Parallel()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	const role = "lost-cursor-role"
	lane := &roleKeepLaneCursor{
		cfg:     listenerDeliveryHandlerConfig{client: client, logger: logging.NewWithWriter("test", &cmdtest.LockedBuffer{})},
		role:    role,
		subject: bus.KeptRoleCursorSubject(role),
	}
	cursor := bus.KeptRoleCursor{Kept: 7}

	held := hold.Hold(lane.subject)
	type answer struct {
		landed bool
		err    error
	}
	answered := make(chan answer, 1)
	own, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t, testwait.Margin()+5*time.Second))
	defer cancel()
	go func() {
		confirmed, err := lane.confirm(own, cursor)
		answered <- answer{confirmed, err}
	}()
	testwait.Receive(t, "the hold to withhold the acknowledgement of the cursor write", held.Withheld())
	dropped := time.Now()
	hold.Drop()
	got := testwait.Receive(t, "an answer of the cursor write whose acknowledgement the drop lost", answered)
	if !got.landed || got.err != nil {
		t.Fatalf("confirm answered landed %t with %v %s after the drop (ErrCursorMoved: %t), want the write read back as landed with no error",
			got.landed, got.err, time.Since(dropped), errors.Is(got.err, bus.ErrCursorMoved))
	}
	stored, err := client.ReadKeptRoleCursor(testwait.Context(t), role)
	if err != nil {
		t.Fatalf("read the cursor back: %v", err)
	}
	if !reflect.DeepEqual(stored.Cursor, cursor) || lane.seq != stored.Sequence {
		t.Fatalf("the stream holds cursor %+v at %d and the walk names %d next, want %+v at the sequence the walk names", stored.Cursor, stored.Sequence, lane.seq, cursor)
	}
	t.Logf("confirm read its own write back as landed %s after the drop, at sequence %d", time.Since(dropped), stored.Sequence)
}
