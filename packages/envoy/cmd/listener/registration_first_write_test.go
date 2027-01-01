package main

import (
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAFreshRegistrationIsSentAgainWhereNoLeaderAnswersItsFirstWrite(t *testing.T) {
	t.Parallel()
	const (
		sessionID  = "ses_leaderless_first_write"
		stream     = "KV_" + consumernames.SessionBucket
		member     = "test.leaderless.preferred"
		guardReads = 4

		preferredMember = `{"type":"io.nats.jetstream.api.v1.stream_info_response","total":0,"config":{"name":"` + stream + `","num_replicas":3},` +
			`"state":{"messages":0,"last_seq":0},"cluster":{"name":"hub","leader":"n1","replicas":[{"name":"n1","current":true},{"name":"n3","current":true}]}}`
	)
	filter := []string{contracts.LegacyAgentSubject(sessionID)}
	uri, admin := selectionHub(t)
	testnats.RespondOn(t, admin, member, preferredMember)
	guard := testnats.StartUnansweredSubjectInfoRelayOn(t, uri, stream, "$KV."+consumernames.SessionBucket+"."+sessionID)
	delivery, register := freshDelivery(t, guard.URL())

	guard.Misdirect(0, guardReads, member)
	if start, err := delivery.consumers.Ensure(testwait.Context(t), sessionID, filter, 0); !errors.Is(err, bus.ErrNoLeaderAnswer) {
		t.Fatalf("control: one call whose first %d reads a member that does not lead answers = %+v, %v; want %v", guardReads, start, err, bus.ErrNoLeaderAnswer)
	}
	if _, _, err := consumernames.NewKVStore(bus.ConnRequester{Conn: admin}).Read(testwait.Context(t), sessionID); !errors.Is(err, consumernames.ErrNoRecord) {
		t.Fatalf("control: the selection record of %s after that call: %v, want %v", sessionID, err, consumernames.ErrNoRecord)
	}

	guard.Misdirect(0, guardReads, member)
	refusal, outcome := register(sessionID)
	if refusal != nil || outcome.answer == nil || outcome.answer.Mode != deliveryModeConsumer {
		t.Fatalf("the registration whose first %d reads that member answers = %+v, refusal %+v; want consumer delivery from the leader's next answer", guardReads, outcome.answer, refusal)
	}
	if got := guard.Sent(); got != guardReads+1 {
		t.Errorf("the registration asked who holds its record %d times, want the member's %d and the leader's one", got, guardReads)
	}
	record, _ := freshSessionRecord(t, admin, sessionID)
	if names := consumersOf(t, admin, sessionID); record.Current == "" || !slices.Equal(names, []string{record.Current}) {
		t.Errorf("after the registration the stream holds %v for %s, want its record's current %q alone", names, sessionID, record.Current)
	}
}
