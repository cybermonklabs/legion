//go:build natslive && testhooks

package catchup_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/calls"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func TestFiftyHeartbeatsAreAnsweredInTimeBesideAServerThatKnowsNoLeader(t *testing.T) {
	t.Parallel()
	for _, stream := range []string{bus.Stream, native.MailboxStream, recordsStream, fanoutStream} {
		t.Run(stream, func(t *testing.T) { fiftyHeartbeatsBesideAServerThatKnowsNoLeader(t, stream) })
	}
}

func fiftyHeartbeatsBesideAServerThatKnowsNoLeader(t *testing.T, stream string) {
	const (
		sessions           = 50
		callsAtOnce        = sessions + 1
		repeatsInOneSecond = 20
		questionsOfOneCall = 3
	)
	store := natsgrant.CatchupStore()
	store.Publish = append(store.Publish, "test.leaderless.>")
	h := startMailHubWith(t, store, nil, everyone)
	member := testnats.StartLeaderlessMember(t, h.store.URLs()[0], stream)
	member.Answers(testnats.AnswersNever, testnats.AnswersNever)
	r := h.run(runsAs{url: member.URL()})
	tryAgain(t, attendsAfter, r)
	crowd := h.login(everyone)
	speaks := make([]*mailSession, sessions)
	for i := range speaks {
		speaks[i] = crowd.of(fmt.Sprintf("ses_%d", i))
		speaks[i].signIn(ownTopic)
	}
	other := crowd.of("ses_other")
	base := other.signIn(ownTopic)
	other.comesToStand(r)

	list := func() {
		got := other.call(startOn(nil))
		require.NotNil(t, got.Refusal, "%+v", got.Result)
	}
	beats := func(s *mailSession) (answered func()) {
		_, sent := s.posts()
		return func() {
			answer, err := native.DecodeHeartbeatAnswer(testwait.Receive(t, "the answer to a heartbeat of "+s.id, sent))
			require.NoError(t, err)
			require.Equal(t, native.HeartbeatPresenceStands, answer.Presence, "%+v", answer.Refusal)
			require.Equal(t, native.HeartbeatMailStateUnknown, answer.Mail.State)
			requireWait(t, answer.Mail.RetryAfterMs, calls.RetryMin, calls.RetryMax)
		}
	}
	allAtOnce := func() {
		answered := make([]func(), 0, sessions)
		for _, s := range speaks {
			answered = append(answered, beats(s))
		}
		list()
		for _, each := range answered {
			each()
		}
	}
	member.Answers(testnats.AnswersAlone, testnats.AnswersAlone)
	allAtOnce()
	first := member.StatesAsked()
	require.LessOrEqual(t, first, callsAtOnce+repeatsInOneSecond, "the calls at once did not share the second in which the stream's state is asked for again")

	asks := func(call func()) int {
		member.Answers(testnats.AnswersAlone, testnats.AnswersNever)
		call()
		return member.StatesAsked()
	}
	asks(list)
	asks(list)
	alone := map[string]int{"a list": asks(list), "a heartbeat": asks(func() { beats(speaks[0])() })}
	for call, questions := range alone {
		require.NotZero(t, questions, "%s did not ask for the stream's state", call)
		require.LessOrEqual(t, questions, questionsOfOneCall, "%s asked for a second again after a server that knows no leader had answered", call)
	}
	again := asks(allAtOnce)
	require.LessOrEqual(t, again, callsAtOnce, "a call asked more than once for a state that is known to have no leader")
	t.Logf("questions for the state of %s: %d by %d calls at once, then %v, and %d by %d calls at once", stream, first, callsAtOnce, alone, again, callsAtOnce)

	member.Answers(testnats.AnswersNever, testnats.AnswersNever)
	speaks[0].comesToStand(r)
	require.Equal(t, base.Topics, other.rests(startOn(nil), r).List.Topics)
}
