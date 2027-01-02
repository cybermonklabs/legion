//go:build natslive

package catchup_test

import (
	"encoding/json"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const storedTopic = "notifications.dispatch.issue.ALPHA.ALPHA-1.issue.updated"

var storedEvent = contracts.Envelope{
	EventID: "event-1", Source: "dispatch", SourceEventID: "s-1", DedupeKey: "key-1", IssuedAt: 1798387100000, TraceID: "trace-1",
	PayloadSummary: "a summary", Payload: `{"type":"issue.updated","issue_key":"ALPHA-1","actor":{"kind":"user","id":"alice"},"payload":{}}`,
}

func (h *mailHub) publishes(topic string, envelope contracts.Envelope) uint64 {
	h.t.Helper()
	envelope.Topic = topic
	text, err := json.Marshal(envelope)
	require.NoError(h.t, err)
	ack, err := h.log.stored.Publish(topic, text)
	require.NoError(h.t, err)
	return ack.Sequence
}

func (s *mailSession) asksRead(request native.SessionReadRequest) []byte {
	t := s.h.t
	t.Helper()
	request.RequestID = newRequestID()
	body, err := native.EncodeSessionReadRequest(request)
	require.NoError(t, err)
	return testwait.Receive(t, "the answer to a read of "+s.id, s.publishes(native.SessionCallVerbRead, request.RequestID, body, s.scope))
}

func (s *mailSession) page(request native.SessionReadRequest) native.SessionReadPageResult {
	s.h.t.Helper()
	answer, err := native.DecodeSessionReadPageAnswer(s.asksRead(request))
	require.NoError(s.h.t, err)
	require.Nil(s.h.t, answer.Refusal)
	require.Equal(s.h.t, native.SessionReadPageStatusPage, answer.Result.Status)
	return *answer.Result
}

func (s *mailSession) event(asked native.SessionReadOneRequest) native.SessionCallAnswer[native.SessionReadOneResult] {
	s.h.t.Helper()
	answer, err := native.DecodeSessionReadOneAnswer(s.asksRead(native.SessionReadRequest{One: &asked}))
	require.NoError(s.h.t, err)
	return answer
}

func TestASessionReadsStoredMessagesByTheRightsOfTheService(t *testing.T) {
	h := startMailHub(t, "ses_a")
	r := h.run(runsAs{sourceCheck: true})
	s := h.session("ses_a")
	first := h.publishes(storedTopic, storedEvent)
	h.publishes("notifications.dispatch.issue.BETA.BETA-1.issue.updated", storedEvent)
	forged := storedEvent
	forged.Source = "github"
	h.publishes(storedTopic, forged)
	second := h.publishes(storedTopic, storedEvent)

	page := s.page(native.SessionReadRequest{Topic: ownTopic, Limit: 1})
	require.True(t, page.More)
	require.Len(t, page.Messages, 1)
	require.Equal(t, first, page.Messages[0].LogSeq)
	require.Equal(t, h.logName(), page.LogID)
	page = s.page(native.SessionReadRequest{Topic: ownTopic, Limit: 50, After: &native.SessionLogPlace{LogID: page.LogID, LogSeq: page.Reached}})
	require.False(t, page.More)
	require.Len(t, page.Messages, 1)
	require.Equal(t, second, page.Messages[0].LogSeq)
	require.EqualValues(t, 1, r.metric(t, `envoy_catchup_stored_left_out_total{why="forged"}`))
	one := s.event(native.SessionReadOneRequest{LogID: page.LogID, LogSeq: first})
	require.Nil(t, one.Refusal)
	require.Equal(t, native.SessionReadOneStatusNotForYou, one.Result.Status)
	testwait.Until(t, "the readers of both pages to be deleted", func() ([]string, bool) {
		var names []string
		for name := range h.log.stored.ConsumerNames(bus.Stream, natsgo.Context(testnats.Context(t))) {
			names = append(names, name)
		}
		return names, len(names) == 0
	})
}
