//go:build natslive

package catchup_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// Topic count must not change retirement's storage work or create a consumer for a followed topic.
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
	retirementPull := "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS." + topology.CatchupRetirementsDurable
	retirement := func(c *contextClient) (requests []string, records int) {
		t.Helper()
		before := len(a.subjects(t))
		c.retired()
		for _, subject := range a.subjects(t)[before:] {
			switch {
			case subject == pull || subject == retirementPull:
			case strings.HasPrefix(subject, "$JS.API."):
				requests = append(requests, subject)
			case subject == catchuptest.HeadKey(t, c.sid, c.ctx):
				records++
			}
		}
		return requests, records
	}
	oneRequests, oneRecords := retirement(one)
	manyRequests, manyRecords := retirement(many)
	if !slices.Equal(oneRequests, manyRequests) {
		t.Errorf("retiring 1 topic sent %v and 256 topics sent %v; want identical JetStream requests", oneRequests, manyRequests)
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

// A retirement must not answer until the bucket's source has delivered its commit.
func TestARetirementAnswersOnceItsRecordIsStored(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	next := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq + 1
	held := a.proxy.WithholdPublishAck(catchuptest.ContextRecordsStream, next)
	t.Cleanup(held.Release)
	request := listenerwire.CatchupRetireRequest{RequestID: newRequestID(), Change: newChangeID()}
	answers := askContextAsync[native.ContextCommitAnswer](c, listenerwire.CatchupVerbRetire, encode(t, request))
	select {
	case got := <-answers:
		t.Fatalf("the retirement answered %+v (%v) before its record's store was acknowledged", got.answer, got.err)
	case <-held.Held():
	case <-testwait.Context(t).Done():
		t.Fatalf("the retirement's record was not stored before the test's deadline")
	}
	head := r.writer.Head(c.sid, c.ctx)
	if head.Revision != next || head.Value == nil || head.Value.Change.ID != request.Change {
		t.Fatalf("the head key holds %+v, want retirement %s at revision %d", head, request.Change, next)
	}
	held.Release()
	got := testwait.Receive(t, "the retirement's answer", answers)
	if got.err != nil {
		t.Fatalf("the retirement's answer: %v", got.err)
	}
	landed := r.writer.Landed(c.sid, c.ctx, head.Revision)
	if seq := stored(t, "the retirement", got.answer.Result, got.answer.Refusal); seq != landed {
		t.Errorf("the retirement answered %d, want its sourced record's %d", seq, landed)
	}
}
