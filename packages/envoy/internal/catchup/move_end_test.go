package catchup_test

import (
	"errors"
	"fmt"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func TestOnlyTheMoveToolsAddressHearsOfAnEnd(t *testing.T) {
	t.Parallel()
	fake := &fakeCalls{ends: func(session string, request native.MoveEndRequest) (native.MoveEndResult, error) {
		if request.CountOnly {
			return native.MoveEndResult{}, errors.New("a fault")
		}
		return native.MoveEndResult{Status: native.MoveEndStatusChanged, Newer: &native.LogPlace{LogID: session, LogSeq: request.Move}}, nil
	}}
	b := startBench(t, benchWith{calls: fake})
	tool := testnats.Connect(t, b.conn.ConnectedUrl())
	answers := make(chan *natsgo.Msg, 16)
	_, err := tool.ChanSubscribe(natsgrant.SessionMoveInbox+".>", answers)
	require.NoError(t, err)
	id, replies := benchID(), natsgrant.CatchupSessionMoveInbox+"."
	outcome := func(what string) string {
		return fmt.Sprintf("envoy_catchup_calls_total{call=%q,outcome=%q}", "move_end", what)
	}
	asks := func(session, reply, request string) {
		t.Helper()
		require.NoError(t, tool.PublishMsg(&natsgo.Msg{Subject: native.CatchupMoveEndPrefix + session, Reply: reply, Data: fmt.Appendf(nil, request, id)}))
	}
	hears := func(reply string) native.SessionCallAnswer[native.MoveEndResult] {
		t.Helper()
		msg := testwait.Receive(t, "the answer to "+reply, answers)
		require.Equal(t, reply, msg.Subject)
		answer, err := native.DecodeMoveEndAnswer(msg.Data)
		require.NoError(t, err)
		require.Equal(t, id, answer.RequestID)
		return answer
	}

	const good = `{"request_id":"%s","move":7}`
	for _, reply := range []string{"", natsgrant.SessionMoveInbox + ".1", b.replies + "." + id} {
		asks(benchSession, reply, good)
	}
	b.awaitMetric(t, outcome("no_reply_address"), 3)
	asks(benchSession, replies+"1", `{"move":7,"id":"%s"}`)
	b.awaitMetric(t, outcome("no_request_id"), 1)
	asks(benchSession, replies+"2", `{"request_id":"%s"}`)
	require.Equal(t, native.SessionCallRefusalBadRequest, hears(replies+"2").Refusal.Code)
	require.Empty(t, b.answers, "an answer to a session")
	require.Zero(t, fake.asked.Load())

	asks(benchSession, replies+"3", good)
	require.Equal(t, native.MoveEndResult{Status: native.MoveEndStatusChanged, Newer: &native.LogPlace{LogID: benchSession, LogSeq: 7}}, *hears(replies + "3").Result)
	b.awaitMetric(t, outcome("changed"), 1)
	asks(benchSession, replies+"4", `{"request_id":"%s","count_only":true}`)
	refusal := hears(replies + "4").Refusal
	require.Equal(t, native.SessionCallRefusalUnavailable, refusal.Code)
	require.NotZero(t, refusal.RetryAfterMs)
	b.awaitMetric(t, outcome("unavailable"), 1)
}
