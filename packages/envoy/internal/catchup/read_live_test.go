//go:build natslive

package catchup_test

import (
	"encoding/json"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolecaller"
)

func (h *mailHub) stores(topic string, envelope contracts.Envelope) uint64 {
	h.t.Helper()
	envelope.Topic = topic
	text, err := json.Marshal(envelope)
	require.NoError(h.t, err)
	ack, err := h.stored.Publish(topic, text)
	require.NoError(h.t, err)
	return ack.Sequence
}

func (s *mailSession) asksRead(request native.SessionReadRequest) []byte {
	t := s.h.t
	t.Helper()
	request.RequestID = newRequestID()
	body, err := native.EncodeSessionReadRequest(request)
	require.NoError(t, err)
	authority, err := native.EncodeRoleRequestAuthority(native.RoleRequestAuthority{Scope: &s.scope})
	require.NoError(t, err)
	subject, err := native.SessionServiceSubject(native.SessionCallVerbRead, s.id, s.context)
	require.NoError(t, err)
	s.h.store.AwaitInterest(t, subject)
	answered := s.inbox.await(request.RequestID)
	require.NoError(t, s.conn.PublishMsg(&natsgo.Msg{Subject: subject, Data: body, Header: natsgo.Header{rolecaller.AuthorityHeader: {string(authority)}}}))
	return testwait.Receive(t, "the answer to a read of "+s.id, answered)
}

func (s *mailSession) page(request native.SessionReadRequest) native.SessionReadPageResult {
	s.h.t.Helper()
	answer, err := native.DecodeSessionReadPageAnswer(s.asksRead(request))
	require.NoError(s.h.t, err)
	require.Nil(s.h.t, answer.Refusal)
	require.Equal(s.h.t, native.SessionReadPageStatusPage, answer.Result.Status)
	return *answer.Result
}

func (s *mailSession) event(asked native.SessionReadOne) native.SessionCallAnswer[native.SessionReadOneResult] {
	s.h.t.Helper()
	answer, err := native.DecodeSessionReadOneAnswer(s.asksRead(native.SessionReadRequest{One: &asked}))
	require.NoError(s.h.t, err)
	return answer
}

func TestASessionReadsStoredMessagesByTheRightsOfTheService(t *testing.T) {
	h := startMailHub(t, "ses_a")
	r := h.run(runsAs{sourceCheck: true})
	s := h.session("ses_a")
	event := contracts.Envelope{
		EventID: "event-1", Source: "dispatch", SourceEventID: "s-1", DedupeKey: "key-1", IssuedAt: 1798387100000, TraceID: "trace-1",
		PayloadSummary: "a summary", Payload: `{"type":"issue.updated","issue_key":"ALPHA-1","actor":{"kind":"user","id":"alice"},"payload":{}}`,
	}
	const topic = "notifications.dispatch.issue.ALPHA.ALPHA-1.issue.updated"
	first := h.stores(topic, event)
	h.stores("notifications.dispatch.issue.BETA.BETA-1.issue.updated", event)
	forged := event
	forged.Source = "github"
	h.stores(topic, forged)
	second := h.stores(topic, event)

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
	one := s.event(native.SessionReadOne{SessionLogPlace: native.SessionLogPlace{LogID: page.LogID, LogSeq: first}})
	require.Nil(t, one.Refusal)
	require.Equal(t, native.SessionReadOneStatusNotForYou, one.Result.Status)
	testwait.Until(t, "the readers of both pages to be deleted", func() ([]string, bool) {
		var names []string
		for name := range h.stored.ConsumerNames(bus.Stream, natsgo.Context(testnats.Context(t))) {
			names = append(names, name)
		}
		return names, len(names) == 0
	})
}
