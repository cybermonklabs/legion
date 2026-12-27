//go:build natslive

package catchup_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A change lookup cannot finish at an older nonempty tip after classification saw a later
// landed head; otherwise a retained follow can be committed again over its later unfollow.
func TestAChangeIndexCannotEndBelowTheHeadRecordItsClassificationRead(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("writer", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	h := landedHead(t, r, c)
	oldSeq := r.writer.Landed(c.sid, c.ctx, h.Revision)
	older, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), bus.Stream, oldSeq)
	if err != nil {
		t.Fatal(err)
	}
	change := newChangeID()
	result, refusal := c.followAs(change, betaTopic)
	first := stored(t, "the original follow", result, refusal)
	c.unfollowed(betaTopic)
	stopReplica(t, a)
	var enabled, armed atomic.Bool
	subject := c.contextSubject()
	headKey := catchuptest.HeadKey(t, c.sid, c.ctx)
	reader := r.start("reader", 2, replicaConfig{hooks: catchup.Hooks{
		Classified: func(_ context.Context, sid, cid string, _ uint64, _ catchup.Class) {
			if enabled.Load() && sid == c.sid && cid == c.ctx {
				armed.Store(true)
			}
		},
		BucketWriting: func(_ context.Context, key string) {
			if key == headKey && armed.Load() {
				enabled.Store(false)
				armed.Store(false)
			}
		},
	}})
	var olderTips, hiddenRanges atomic.Uint64
	restore := answerPinnedReads(t, reader, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if armed.Load() && read.Stream == bus.Stream && read.Subject == subject {
			if read.Seq == 0 {
				olderTips.Add(1)
				return older, nil
			}
			if read.Seq > older.Sequence {
				hiddenRanges.Add(1)
				return bus.SubjectMessage{}, noMessage
			}
		}
		return leader()
	})
	revision, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	enabled.Store(true)
	result, refusal = c.followAs(change, betaTopic)
	enabled.Store(false)
	armed.Store(false)
	restore()
	contextRefusedAs(t, "the retry hidden behind an older nonempty tip", native.ContextRefusalUnavailable, result, refusal)
	if olderTips.Load() == 0 || hiddenRanges.Load() == 0 {
		t.Fatalf("the index read %d older tips and %d hidden ranges; want both stale answers exercised", olderTips.Load(), hiddenRanges.Load())
	}
	t.Logf("the landed-record bound refused %d older tips and %d hidden ranges", olderTips.Load(), hiddenRanges.Load())
	committedNothing(t, r, c, "the hidden retained follow", revision, before)
	result, refusal = c.followAs(change, betaTopic)
	if got := stored(t, "the retry once the current leader answers", result, refusal); got != first {
		t.Errorf("the readable retry answered %d, want the original follow at %d", got, first)
	}
	committedNothing(t, r, c, "the readable retained follow", revision, before)
}
