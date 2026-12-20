//go:build natslive

package catchup_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestARetryWhoseIndexLastAndRangeReadsMissUsesTheFilteredIndex(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("writer", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	change := newChangeID()
	result, refusal := c.followAs(change, betaTopic)
	cut := stored(t, "the original follow", result, refusal)
	c.unfollowed(betaTopic)
	stopReplica(t, a)
	reader := r.start("reader", 2, replicaConfig{})
	subject := c.contextSubject()
	missed, restore := missPinnedReads(t, reader, func(read bus.StreamRead) bool {
		return read.Stream == bus.Stream && read.Subject == subject
	})
	revision, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	result, refusal = c.followAs(change, betaTopic)
	contextRefusedAs(t, "the retry whose index reads missed a listed subject", native.ContextRefusalUnavailable, result, refusal)
	if missed.Load() == 0 {
		t.Fatal("the retry did not read its index subject")
	}
	committedNothing(t, r, c, "the false-empty index", revision, before)
	restore()
	result, refusal = c.followAs(change, betaTopic)
	if got := stored(t, "the readable index retry", result, refusal); got != cut {
		t.Fatalf("the retry answered %d, want the original follow at %d", got, cut)
	}
	committedNothing(t, r, c, "the readable index", revision, before)
}
