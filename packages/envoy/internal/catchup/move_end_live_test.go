//go:build natslive

package catchup_test

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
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

func moveToolUser() string { return userEntry("tool", "tool", natsgrant.SessionMove()) }

func (h *mailHub) moveTool(session string) (asks func(native.MoveEndRequest) native.MoveEndResult) {
	t := h.t
	t.Helper()
	tool := connectAs(t, h.url, natsgo.UserInfo("tool", "tool"), natsgo.CustomInboxPrefix(natsgrant.CatchupSessionMoveInbox))
	subject, err := native.CatchupMoveEndSubject(session)
	require.NoError(t, err)
	return func(request native.MoveEndRequest) native.MoveEndResult {
		t.Helper()
		request.RequestID = newRequestID()
		body, err := native.EncodeMoveEndRequest(request)
		require.NoError(t, err)
		msg, err := tool.RequestWithContext(testwait.Context(t), subject, body)
		require.NoError(t, err)
		answer, err := native.DecodeMoveEndAnswer(msg.Data)
		require.NoError(t, err)
		require.Equal(t, request.RequestID, answer.RequestID)
		require.Nil(t, answer.Refusal)
		return *answer.Result
	}
}
