//go:build natslive

package catchup_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

// TestAnEndByAMoveStopsTheCopies ends the list of a session by the move tool while fan-out's own loop still owes it mail.
func TestAnEndByAMoveStopsTheCopies(t *testing.T) {
	const session = "ses_a"
	h := startFullHubWith(t, []string{moveToolUser()}, session)
	h.fanout.held.holds(session)
	h.writes(session)
	h.writes(session)
	h.follows(session)
	testwait.Until(t, "fan-out to note that the session is behind", func() (native.FanoutBehind, bool) {
		mark, _, err := h.fanout.states.ReadBehind(testnats.Context(t), topology.FanoutSliceOf(session), session)
		return mark, err == nil
	})

	asks := h.moveTool(session)
	request := native.MoveEndRequest{Entry: &native.LogPlace{LogID: h.logName(), LogSeq: h.lastEntry(session).seq}, Move: 7}
	ended := asks(request)
	require.Equal(t, native.MoveEndStatusEnded, ended.Status)
	h.fanout.stands(ended.End.LogSeq)
	require.False(t, asks(request).Left.Known, "fan-out has passed the end and still owes the session its mail")

	h.fanout.held.goOn()
	left := testwait.Until(t, "the tool to know what stays", func() (native.MoveEndLeft, bool) {
		left := *asks(request).Left
		return left, left.Known
	})
	require.EqualValues(t, 2, left.Messages)
	stood := h.lastCopy()
	h.sends(session)
	h.passesAll()
	require.Equal(t, stood, h.lastCopy())
	require.Equal(t, left, *asks(request).Left)
}

func (h *mailHub) lastCopy() uint64 {
	h.t.Helper()
	info, err := h.stored.StreamInfo(native.MailboxStream)
	require.NoError(h.t, err)
	return info.State.LastSeq
}
