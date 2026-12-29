package auditreader

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/jsaudit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func replacementDiscardPreservesAcceptedCurrentMiss(t *testing.T) {
	t.Parallel()
	d, currentPeer, log := fenceDriven(t)
	current := d.current
	replacement, _, gate, pub := realCloseLinks(t, d)
	d.adopt(dialled{link: replacement})
	d.receives(t, currentPeer, "57s", "FIFTH_PLACE_CURRENT_BEFORE_X")

	const missed = "FIFTH_PLACE_REPLACEMENT_ONLY_X"
	gate.hold(missed)
	publishAudit(t, pub, missed, at("58s"))
	frame := testwait.Receive(t, "B's actual server frame held before parser delivery", gate.held)
	t.Logf("B's received audit frame before close: %s", frame)
	event, err := jsaudit.Read(frame)
	require.NoError(t, err)
	require.Equal(t, missed, event.ID)
	require.Equal(t, at("58s"), event.Time)
	write, isWrite, err := event.StreamWrite()
	require.NoError(t, err)
	require.True(t, isWrite)
	require.Equal(t, jsaudit.Delete, write.Verb)
	require.Equal(t, missed, write.Stream)
	require.Nil(t, write.Refusal)
	require.Zero(t, replacement.conn.Stats().InMsgs)
	require.Empty(t, replacement.events)
	drops, err := replacement.sub.Dropped()
	require.NoError(t, err)
	require.Zero(t, drops)

	d.at = at("59s")
	replacement.close()
	require.True(t, replacement.conn.IsClosed())
	require.False(t, replacement.sub.IsValid())
	gate.parsed(t, replacement.conn, 1)
	require.Equal(t, uint64(1), replacement.conn.Stats().InMsgs)
	require.Empty(t, replacement.events, "B parsed X only after its subscription closed")
	closed, ok := d.closed(d.next)
	require.True(t, ok)
	d.loseNext(closed)
	require.Nil(t, d.next)
	require.Same(t, current, d.current)

	d.receives(t, currentPeer, "59.5s", "FIFTH_PLACE_CURRENT_AFTER_X")
	d.at = at("60s")
	d.ledger.roll(d.at)
	assert.Equal(t, []string{"12:00:00 to 12:01:00 read 2 dropped 0"}, d.out.heartbeats(t))
	assert.Empty(t, d.out.gaps(t))
	var ids []any
	for _, line := range d.out.lines(t, "write") {
		ids = append(ids, line["event_id"])
	}
	require.Equal(t, []any{"FIFTH_PLACE_CURRENT_BEFORE_X", "FIFTH_PLACE_CURRENT_AFTER_X"}, ids)
	require.Equal(t, uint64(2), current.conn.Stats().InMsgs, "A received only its two surrounding events, not X")
	require.Empty(t, current.events)
	require.False(t, current.conn.IsClosed())
	require.Same(t, current, d.current)
	require.NotContains(t, log.String(), `"minute_end"`)
	require.NoError(t, d.ledger.err)
	require.NoError(t, d.ledger.ready(d.at))
	require.Zero(t, replacement.dropped)
}
