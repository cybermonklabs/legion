package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestAKeptLaneCursorWriteWhoseAckTheDropLostIsReadBackAsLanded(t *testing.T) {
	t.Parallel()
	const role = "lost-cursor-role"
	cursor := bus.KeptRoleCursor{Kept: 7}
	for _, row := range []struct {
		name  string
		after *bus.KeptRoleCursor
	}{
		{"the walk's own write is the last", nil},
		{"another walk's write after it differs in its unconfirmed forward alone", &bus.KeptRoleCursor{Kept: 7, ForwardUnconfirmed: 9}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hold := testnats.StartReplyHold(t, testnats.URL(t))
			client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithReplicas(1))
			if err != nil {
				t.Fatalf("connect the listener through the hold: %v", err)
			}
			t.Cleanup(client.Close)
			lane := &roleKeepLaneCursor{
				cfg:     listenerDeliveryHandlerConfig{client: client, logger: logging.NewWithWriter("test", &cmdtest.LockedBuffer{})},
				role:    role,
				subject: bus.KeptRoleCursorSubject(role),
			}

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
			want := cursor
			if row.after != nil {
				other := setupPublishTestClient(t)
				mine, err := other.ReadKeptRoleCursor(testwait.Context(t), role)
				if err != nil || !mine.Cursor.Equal(cursor) {
					t.Fatalf("the stream holds cursor %+v, %v; want the walk's own %+v", mine.Cursor, err, cursor)
				}
				want = *row.after
				writeCursor(t, other, role, want, mine.Sequence)
			}
			dropped := time.Now()
			hold.Drop()
			got := testwait.Receive(t, "an answer of the cursor write whose acknowledgement the drop lost", answered)
			if moved := errors.Is(got.err, bus.ErrCursorMoved); !got.landed || moved != (row.after != nil) || !moved && got.err != nil {
				t.Fatalf("confirm answered landed %t with %v %s after the drop, want the write read back as landed, and ErrCursorMoved only where another walk went on from it",
					got.landed, got.err, time.Since(dropped))
			}
			stored, err := client.ReadKeptRoleCursor(testwait.Context(t), role)
			if err != nil {
				t.Fatalf("read the cursor back: %v", err)
			}
			if !stored.Cursor.Equal(want) || row.after == nil && lane.seq != stored.Sequence {
				t.Fatalf("the stream holds cursor %+v at %d and the walk names %d next, want %+v, and the walk's own at the sequence it names", stored.Cursor, stored.Sequence, lane.seq, want)
			}
		})
	}
}
