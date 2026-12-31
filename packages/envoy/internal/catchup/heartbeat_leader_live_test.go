//go:build natslive && testhooks

package catchup_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/calls"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestFiftyHeartbeatsAreAnsweredInTimeBesideAServerThatKnowsNoLeader(t *testing.T) {
	t.Parallel()
	for _, stream := range []string{bus.Stream, native.MailboxStream, recordsStream, fanoutStream} {
		t.Run(stream, func(t *testing.T) { fiftyHeartbeatsBesideAServerThatKnowsNoLeader(t, stream) })
	}
}

func fiftyHeartbeatsBesideAServerThatKnowsNoLeader(t *testing.T, stream string) {
	const sessions, limit = 50, 4 * time.Second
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
	lists := func() time.Duration {
		began := time.Now()
		got := other.call(startOn(nil))
		require.NotNil(t, got.Refusal, "%+v", got.Result)
		return time.Since(began)
	}
	member.Answers(testnats.AnswersAlone, testnats.AnswersAlone)
	alone := lists()
	member.Answers(testnats.AnswersNever, testnats.AnswersNever)
	other.comesToStand(r)
	require.Equal(t, base.Topics, other.rests(startOn(nil), r).List.Topics)

	type sent struct {
		of     *mailSession
		answer <-chan []byte
		at     time.Time
	}
	crowded := func() time.Duration {
		all := make([]sent, 0, sessions)
		for _, s := range speaks {
			_, answer := s.posts()
			all = append(all, sent{s, answer, time.Now()})
		}
		took := lists()
		for _, each := range all {
			answer, err := native.DecodeHeartbeatAnswer(testwait.Receive(t, "the answer to a heartbeat of "+each.of.id, each.answer))
			require.NoError(t, err)
			require.Less(t, time.Since(each.at), limit)
			require.Equal(t, native.HeartbeatPresenceStands, answer.Presence, "%+v", answer.Refusal)
			require.Equal(t, native.HeartbeatMailStateUnknown, answer.Mail.State)
			requireWait(t, answer.Mail.RetryAfterMs, calls.RetryMin, calls.RetryMax)
		}
		return took
	}
	member.Answers(testnats.AnswersAlone, testnats.AnswersAlone)
	beside := crowded()
	require.Less(t, beside, alone+time.Second, "a list waited behind the heartbeats; alone it took %s", alone)

	member.Answers(testnats.AnswersAlone, testnats.AnswersNever)
	lists()
	again := crowded()
	require.Less(t, again, time.Second, "the stream's state was asked for a whole second again")
	t.Logf("a list took %s alone and %s beside %d heartbeats, and %s once the stream was known to have no leader", alone, beside, sessions, again)

	member.Answers(testnats.AnswersNever, testnats.AnswersNever)
	speaks[0].comesToStand(r)
}
