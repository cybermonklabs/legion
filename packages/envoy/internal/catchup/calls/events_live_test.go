//go:build natslive

package calls

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type eventGiven struct {
	seq                  uint64
	source, payload, why string
}

func eventsIn(t *testing.T, page StoredPage) (given []eventGiven) {
	t.Helper()
	for _, message := range page.Result.Messages {
		var envelope contracts.Envelope
		require.NoError(t, json.Unmarshal([]byte(message.Body), &envelope))
		require.Equal(t, "message", message.Kind)
		given = append(given, eventGiven{message.LogSeq, envelope.Source, envelope.Payload, message.CIEvent})
	}
	return given
}

func (s ciRig) hearsOf(delivery, note string) (full eventGiven, raw uint64, without func(why string) eventGiven) {
	s.t.Helper()
	body, raw, reference := s.stores(delivery, note)
	seq := s.refers(reference).LogSeq
	return eventGiven{seq, "github", body, ""}, raw, func(why string) eventGiven { return eventGiven{seq, "envoy", reference.Payload, why} }
}

func TestAPageBringsEachCIEventOrSaysWhyItIsMissing(t *testing.T) {
	const topic = "notifications.github.acme.widgets.ci.>"
	s := startCIRig(t)
	first, _, _ := s.hearsOf("delivery-first", "first")
	_, raw, gone := s.hearsOf("delivery-gone", "gone")
	require.NoError(t, s.js.DeleteMsg(ciStore, raw))
	_, _, large := s.hearsOf("delivery-large", strings.Repeat("x", 1_010_000))
	medium, _, _ := s.hearsOf("delivery-medium", strings.Repeat("x", 200_000))
	behind, _, _ := s.hearsOf("delivery-behind", "behind what one page reads")
	page := s.pageForFullMember(newSearcher(), native.SessionReadRequest{Topic: topic})
	require.Equal(t, []eventGiven{first, gone("ended"), large("too_large"), medium}, eventsIn(t, page))
	require.Equal(t, behind.seq-1, page.Result.Reached)
	require.True(t, page.Result.More)

	_, _, former := s.stores("delivery-former", "former")
	former.Topic = "notifications.github.acme.old-widgets.ci.workflow_job.completed"
	unknown := eventGiven{s.refers(former).LogSeq, "envoy", former.Payload, "unavailable"}
	page = s.pageForFullMember(newSearcher(), native.SessionReadRequest{Topic: "notifications.github.acme.old-widgets.ci.>"})
	require.Equal(t, []eventGiven{unknown}, eventsIn(t, page))

	relay := testnats.StartUnansweredRelayOn(t, s.cluster.URLs()[0], "$JS.API.STREAM.MSG.GET."+ciStore)
	p, moving := s.equips(s.startReplica(relay.URL())), clocktest.New(testwait.Now())
	p.calls.settings.Clock = moving
	asks := func(searcher Searcher, after uint64) <-chan StoredPage {
		answers := make(chan StoredPage, 1)
		ctx, ending, caller := s.context(), testnats.Context(t), callerOf(t, pageReader, fullMember())
		request := native.SessionReadRequest{RequestID: readNonce, Topic: topic, After: &native.SessionLogPlace{LogID: logIdentity, LogSeq: after}, Limit: 50}
		go func() {
			page, cleanup, err := p.calls.ReadPage(ctx, p.conn, searcher, caller, request)
			cleanup(ending)
			assert.NoError(t, err)
			answers <- page
		}()
		return answers
	}
	getsNoAnswer := func(question int) {
		testwait.Until(t, "the question that gets no answer", func() (int, bool) { return relay.Sent(), relay.Sent() == question })
	}
	_, _, silent := s.hearsOf("delivery-silent", "silent")
	_, _, second := s.hearsOf("delivery-second", "second")
	_, _, third := s.hearsOf("delivery-third", "third")

	relay.PassThenDrop(1, 1000)
	slow := asks(searcherWith{Searcher: newSearcher(), after: func() { moving.Advance(12 * time.Second) }}, medium.seq)
	getsNoAnswer(2)
	moving.Advance(3 * time.Second)
	page = testwait.Receive(t, "the page whose 15 seconds are over", slow)
	require.Equal(t, []eventGiven{behind}, eventsIn(t, page))
	require.True(t, page.Result.More)

	relay.Arm(1000)
	held := asks(newSearcher(), page.Result.Reached)
	getsNoAnswer(1)
	moving.Advance(5 * time.Second)
	page = testwait.Receive(t, "the page after one wait", held)
	require.Equal(t, []eventGiven{silent("unavailable"), second("unavailable"), third("unavailable")}, eventsIn(t, page))
	require.False(t, page.Result.More)
	require.Equal(t, 1, relay.Sent())
}
