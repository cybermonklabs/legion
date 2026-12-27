//go:build natslive

package catchup_test

import (
	"errors"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/listenerwire"
)

func removalAudit(t *testing.T, d *dispatchCase, c *contextClient, request listenerwire.CatchupDispatchUnfollowRequest, seq uint64) {
	t.Helper()
	lines := d.logs.committedLines(request.Change)[c.ctx]
	if len(lines) == 0 {
		t.Fatal("the committed removal has no INFO line")
	}
	want := topicDigests(t, []string{alphaTopic, betaTopic})
	slices.Sort(want)
	for _, line := range lines {
		digests, ok := line["topic_digests"].([]any)
		if !ok || len(digests) != 2 || digests[0] != want[0] || digests[1] != want[1] {
			t.Errorf("the removal's INFO line has topic_digests %v, want sorted digests %v", line["topic_digests"], want)
		}
		if line["identity"] != dispatchIdentity || line["asker_kind"] != string(request.Asker.Kind) || line["asker"] != request.Asker.ID ||
			line["session"] != c.sid || line["context"] != c.ctx || line["derived_change"] != derivedOf(t, request.Change, c) || line["seq"] != float64(seq) {
			t.Errorf("the committed removal's INFO line has wrong trace fields: %v", line)
		}
	}
}

func TestDispatchsRemovalLogsBeforeItsPostCommitRead(t *testing.T) {
	d := newDispatchCase(t, rigConfig{}, replicaConfig{})
	c := d.r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	key := headMessage(t, d.r, c).Subject
	var committed, failed atomic.Bool
	pinned := catchup.PinnedClientForTest(d.a.service)
	t.Cleanup(pinned.AnswerStoresForTest(func(write bus.StoredWrite, stream func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		ack, err := stream()
		if err == nil && write.Subject == key {
			committed.Store(true)
		}
		return ack, err
	}))
	answerPinnedReads(t, d.a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Subject == key && committed.Load() && failed.CompareAndSwap(false, true) {
			return bus.SubjectMessage{}, errors.New("the post-commit head read failed")
		}
		return leader()
	})
	request := removal(c.sid, newChangeID(), betaTopic, alphaTopic)
	refusedRemoval(t, "the removal whose post-commit read failed", request.RequestID, d.remove(request), listenerwire.CatchupRefusalUnavailable)
	if !failed.Load() {
		t.Fatal("the post-commit head read was not reached")
	}
	seq := unfollowedBy(t, c, derivedOf(t, request.Change, c), []string{alphaTopic}, nil)
	removalAudit(t, d, c, request, seq)
}

func TestDispatchsRemovalRetryLogsACommitWhoseFirstTryDidNotSeeItLand(t *testing.T) {
	d := newDispatchCase(t, rigConfig{}, replicaConfig{env: []string{catchup.LandingWaitSetting + "=" + unlandedLandingWait.String()}})
	c := d.r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	pauseHeadSource(t, d.r, 1)
	request := removal(c.sid, newChangeID(), betaTopic, alphaTopic)
	refusedRemoval(t, "the removal whose own record did not land", request.RequestID, d.remove(request), listenerwire.CatchupRefusalUnavailable)
	h := d.r.writer.Head(c.sid, c.ctx)
	if h.Value == nil || h.Value.Change.ID != derivedOf(t, request.Change, c) {
		t.Fatalf("the first try left %+v, want its committed removal", h)
	}
	if lines := d.logs.committedLines(request.Change)[c.ctx]; len(lines) != 0 {
		t.Fatalf("the unlanded first try logged %d committed lines, want none before its landing", len(lines))
	}
	retryBeforeLanding := again(request)
	refusedRemoval(t, "the retry while the committed removal has not landed", retryBeforeLanding.RequestID, d.remove(retryBeforeLanding), listenerwire.CatchupRefusalUnavailable)
	resumeHeadSource(t, d.r, 1)
	seq := d.r.writer.Landed(c.sid, c.ctx, h.Revision)
	retry := again(request)
	removedFrom(t, "the retry of the stored removal", retry, d.remove(retry), 1, seq)
	removalAudit(t, d, c, request, seq)
}
