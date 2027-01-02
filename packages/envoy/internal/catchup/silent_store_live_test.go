//go:build natslive

package catchup_test

import (
	"context"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/calls"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestMailComesThoughAQuestionForItGotLost(t *testing.T) {
	const session, copies = "ses_a", 3
	h := startMailHub(t, session)
	relay := testnats.StartUnansweredRelayOn(t, h.store.URLs()[0], valueRead+fanoutStream)
	r := h.run(runsAs{url: relay.URL()})
	s := h.session(session)
	s.signIn(ownTopic)
	h.fanoutReads(session)
	h.fills(session, copies)
	relay.Arm(1)
	page, answered := s.program(r).asksOnce(0)
	require.True(t, answered)
	require.Len(t, page.Copies, copies)
}

func TestACallWaitsForAStoreThatItsServiceHasLost(t *testing.T) {
	const reads, returns, copies, leftToAnswer = "ses_a", "ses_b", 3, 2 * time.Second
	h := startTwoSets(t)
	log, mail := openDeafDoor(t, h.log.store.URLs()[0]), openDeafDoor(t, h.store.URLs()[0])
	r := h.run(runsAs{url: mail.url, logURL: log.url})
	all := h.login(everyone)
	reader, other := all.of(reads), all.of(returns)
	base := &other.signIn(ownTopic).SessionListBase
	reader.signIn(ownTopic)
	h.fanoutReads(reads, returns)
	h.fills(reads, copies)
	for _, lost := range []struct {
		side  string
		door  *deafDoor
		login func(*catchup.Service) *natsgo.Conn
	}{
		{"the log's", log, storageLogin},
		{"the mail's", mail, nativeStorageLogin},
	} {
		letsIn := lost.door.bars(natsgrant.KindCatchupStore)
		testwait.Eventually(t, "the service to lose "+lost.side+" servers", func() bool { return !lost.login(r.service).IsConnected() })
		page, resumed := reader.asksForMail(native.SessionMailRequest{}), other.send(startOn(base), other.scope)
		testwait.Until(t, "both calls to wait for "+lost.side+" servers", func() ([2]int, bool) {
			lists, _ := r.service.ListsHeld()
			held := [2]int{r.service.CallsUnderWay(native.SessionCallVerbMail), lists}
			return held, held == [2]int{1, 1}
		})
		ctx, cancel := context.WithTimeout(t.Context(), leftToAnswer+100*time.Millisecond)
		refused := r.service.BeginsJudged(ctx)
		require.Error(t, refused)
		require.NoError(t, ctx.Err(), "the call has no time left to say why")
		cancel()
		after, _ := calls.Wait(refused)
		require.LessOrEqual(t, after, soonMax)
		letsIn()
		got := page()
		require.Nil(t, got.Refusal, "%s servers: %+v", lost.side, got.Refusal)
		require.Len(t, got.Result.Copies, copies)
		require.Nil(t, resumed().Refusal, lost.side)
	}
}
