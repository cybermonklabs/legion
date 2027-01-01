package topics

import (
	"context"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/visible"
)

func TestWhereAndHowLongAReadingCounts(t *testing.T) {
	t.Parallel()
	conn, other := &nats.Conn{}, &nats.Conn{}
	began := time.Now()
	for _, row := range []struct {
		name       string
		list       visible.PrivateList
		underWay   bool
		conn       *nats.Conn
		reconnects uint64
		now        time.Time
		want       bool
	}{
		{"at_once", whole("PRIV"), false, conn, 1, began, true},
		{"after_a_minute", whole("PRIV"), false, conn, 1, began.Add(PrivateFor), true},
		{"after_more_than_a_minute", whole("PRIV"), false, conn, 1, began.Add(PrivateFor + 1), false},
		{"after_the_machine_slept", whole("PRIV"), false, conn, 1, clocktest.AfterSleep(t, began, PrivateFor+1), false},
		{"on_another_connection", whole("PRIV"), false, other, 1, began, false},
		{"after_a_reconnect", whole("PRIV"), false, conn, 2, began, false},
		{"unread", unread, false, conn, 1, began, false},
		{"without_the_synced_key", partial, false, conn, 1, began, false},
		{"under_way", unread, true, conn, 1, began, true},
		{"under_way_on_another_connection", unread, true, other, 1, began, false},
		{"under_way_before_a_reconnect", unread, true, conn, 2, began, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := &reading{conn: conn, reconnects: 1, began: began, ended: make(chan struct{}), list: row.list}
			if !row.underWay {
				close(r.ended)
			}
			require.Equal(t, row.want, r.counts(row.conn, row.reconnects, row.now))
		})
	}
}

func TestAStoreThatDoesNotAnswerLeavesACallHalfItsTime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		conn := stores.Conns{Log: &nats.Conn{}}
		private := NewPrivate(clock.Real(), slog.New(slog.DiscardHandler))
		private.last = &reading{conn: conn.Log, began: time.Now(), ended: make(chan struct{})}
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		asked := time.Now()
		require.Equal(t, unread, private.List(ctx, conn, nil))
		require.Equal(t, 2*time.Second, time.Since(asked))

		private.last.list = whole("PRIV")
		close(private.last.ended)
		require.Equal(t, whole("PRIV"), private.List(ctx, conn, nil))
	})
}
