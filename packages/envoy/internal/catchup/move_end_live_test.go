//go:build natslive

package catchup_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/sessionmove/live"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func TestTheMoveToolEndsTheListOfASession(t *testing.T) {
	const session, move = "ses_a", 7
	h := startMailHubWith(t, natsgrant.CatchupStore(), []string{moveToolUser()}, session)
	h.run(runsAs{old: h.box})
	h.session(session).signIn(ownTopic)
	h.fanoutReads(session)
	h.holds(session)
	standsLast := func() *native.LogPlace {
		t.Helper()
		return &native.LogPlace{LogID: h.logName(), LogSeq: h.lastEntry(session).seq}
	}

	asks := h.moveTool(session)
	read := standsLast()
	counted := asks(native.MoveEndRequest{Entry: read, CountOnly: true})
	require.Equal(t, native.MoveEndStatusCounted, counted.Status)
	require.True(t, counted.Left.Known)
	require.EqualValues(t, 1, counted.Left.Messages)
	require.Equal(t, native.MoveEndResult{Status: native.MoveEndStatusChanged, Newer: read}, asks(native.MoveEndRequest{Move: move}), "the tool has not read the list")
	require.Equal(t, read, standsLast())

	request := native.MoveEndRequest{Entry: read, Move: move}
	ended := asks(request)
	require.Equal(t, native.MoveEndStatusEnded, ended.Status)
	require.Equal(t, standsLast(), ended.End)
	last := h.lastEntry(session)
	require.Equal(t, listentry.MoveEnd, last.Kind())
	require.EqualValues(t, move, *last.List.LeftBy)
	require.Equal(t, ended.End, asks(request).End)
	require.Equal(t, ended.End, standsLast(), "a repeat writes nothing")
}

func moveToolUser() string {
	return userEntry(natscred.ServiceUser, "tool", natsgrant.SessionMove())
}

func (h *mailHub) moveTool(session string) (asks func(native.MoveEndRequest) native.MoveEndResult) {
	t := h.t
	t.Helper()
	hub, err := live.Open([]string{h.url}, natscred.ServiceFile(tokenFile(t, "tool"), "--token-file"), clock.Real())
	require.NoError(t, err)
	t.Cleanup(hub.Close)
	tool := hub.NewSide(hub)
	return func(request native.MoveEndRequest) native.MoveEndResult {
		t.Helper()
		request.RequestID = newRequestID()
		result, err := tool.MoveEnd(testwait.Context(t), session, request)
		require.NoError(t, err)
		return result
	}
}
