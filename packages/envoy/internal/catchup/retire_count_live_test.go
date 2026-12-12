//go:build natslive

package catchup_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

// Retiring a context that follows 1 topic and one that follows 256 topics, each with no other
// request in flight, sends the same JetStream API requests on the replica's two connections, which
// its proxy records: one read of the context subject's record in force, and none under
// $JS.API.CONSUMER., apart from the pulls of the service's own durable; and each publishes one
// record, on the context's subject. A retirement is a direct service request, which no broker
// delivers twice, so the count is no count of work a broker may repeat.
func TestRetiringOneOr256TopicsSendsTheSameJetStreamRequestsAndNoConsumerRequest(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	topics := make([]string, listenerwire.CatchupTopicsMax)
	for i := range topics {
		topics[i] = fmt.Sprintf("notifications.team.topic%03d", i)
	}
	one := r.contextOf(1, rigSession, 0)
	one.registered(topics[:1]...)
	many := r.contextOf(1, rigSession, 1)
	many.registered(topics...)
	pull := "$JS.API.CONSUMER.MSG.NEXT." + topology.CatchupRequestsStream + "." + topology.CatchupRequestsDurable
	retirement := func(c *contextClient) (requests []string, records int) {
		t.Helper()
		before := len(a.subjects(t))
		c.retired()
		for _, subject := range a.subjects(t)[before:] {
			switch {
			case subject == pull:
			case strings.HasPrefix(subject, "$JS.API."):
				requests = append(requests, subject)
			case subject == c.contextSubject():
				records++
			}
		}
		return requests, records
	}
	oneRequests, oneRecords := retirement(one)
	manyRequests, manyRecords := retirement(many)
	read := []string{"$JS.API.STREAM.MSG.GET." + bus.Stream}
	if !slices.Equal(oneRequests, read) || !slices.Equal(manyRequests, read) {
		t.Errorf("retiring 1 topic sent the JetStream requests %v and 256 topics %v, want the one read of the record in force %v for each", oneRequests, manyRequests, read)
	}
	for _, request := range slices.Concat(oneRequests, manyRequests) {
		if strings.HasPrefix(request, "$JS.API.CONSUMER.") {
			t.Errorf("a retirement sent the consumer request %s", request)
		}
	}
	if oneRecords != 1 || manyRecords != 1 {
		t.Errorf("the retirements published %d and %d records on their subjects, want one each", oneRecords, manyRecords)
	}
}

// A retirement answers once its record is stored: with the acknowledgement of its record's store
// held back at the replica's proxy, the retirement does not answer before its record is stored;
// once the acknowledgement goes on, it answers that record's sequence.
func TestARetirementAnswersOnceItsRecordIsStored(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	next := r.streamInfo(bus.Stream).State.LastSeq + 1
	held := a.proxy.WithholdPublishAck(bus.Stream, next)
	t.Cleanup(held.Release)
	request := listenerwire.CatchupRetireRequest{RequestID: newRequestID(), Change: newChangeID()}
	answers := askAsync[listenerwire.CatchupRetireAnswer](c, listenerwire.CatchupVerbRetire, encode(t, request))
	select {
	case got := <-answers:
		t.Fatalf("the retirement answered %+v (%v) before its record's store was acknowledged", got.answer, got.err)
	case <-held.Held():
	case <-testwait.Context(t).Done():
		t.Fatalf("the retirement's record was not stored before the test's deadline")
	}
	records := c.records()
	if last := records[len(records)-1]; last.seq != next || last.record.Kind != listenerwire.CatchupContextRetirement || last.record.Change != request.Change {
		t.Fatalf("the context subject's newest record is a %s at %d, want the retirement at %d", last.record.Kind, last.seq, next)
	}
	held.Release()
	got := testwait.Receive(t, "the retirement's answer", answers)
	if got.err != nil {
		t.Fatalf("the retirement's answer: %v", got.err)
	}
	if seq := stored(t, "the retirement", got.answer.Result, got.answer.Refusal); seq != next {
		t.Errorf("the retirement answered the sequence %d, want its record's %d", seq, next)
	}
}
