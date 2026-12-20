//go:build natslive

package catchup_test

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

func TestTheServiceCommitsEquivalentOwnerRetirementRequestsOnce(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	r.start("b", 1, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	head := r.writer.Head(c.sid, c.ctx)
	request := listenerwire.CatchupOwnerRetirementRequest{SessionID: c.sid, ContextID: c.ctx, Term: 7, Revision: head.Revision}
	subject := native.RetirementRequestSubject(0)
	r.writer.Notification(subject, encode(t, request))
	last := r.writer.Notification(subject, []byte(fmt.Sprintf("{\n \"revision\": %d, \"ctx\": %q, \"v\": 2, \"sid\": %q, \"term\": 7\n}", head.Revision, c.ctx, c.sid)))
	retired := testwait.Until(t, "the owner request to commit a retired head", func() (uint64, bool) {
		value := r.writer.Head(c.sid, c.ctx)
		return value.Revision, value.Value != nil && value.Value.Status == listenerwire.CatchupStatusRetired
	})
	cut := r.writer.Landed(c.sid, c.ctx, retired)
	consumer, err := r.js.Consumer(testnats.Context(t), bus.Stream, topology.CatchupRetirementsDurable)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "both equivalent owner requests to be acknowledged", func() (bool, bool) {
		info, err := consumer.Info(testnats.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		return true, info.AckFloor.Stream >= last
	})
	commits := 0
	for _, record := range r.writer.Records(c.sid, c.ctx) {
		if value := record.Value; value != nil && value.Retirement != nil {
			commits++
			if record.Revision != retired || value.Change.ID != catchup.OwnerRetirementChange(request) || value.Retirement.Term != request.Term || value.Retirement.Revision != request.Revision {
				t.Errorf("owner request committed %+v at revision %d, want one retirement at %d of %+v", value, record.Revision, retired, request)
			}
		}
	}
	if commits != 1 {
		t.Errorf("equivalent owner requests made %d retired head records, want one", commits)
	}
	answer := c.tailCheck()
	if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalRetired || answer.Refusal.RetirementSeq == nil || *answer.Refusal.RetirementSeq != cut {
		t.Errorf("tail after owner retirement answered %+v, want retired at %d", answer, cut)
	}
}
