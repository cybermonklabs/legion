//go:build natslive

package catchup_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A session moved to native under one transfer moves again under a newer one, so the earlier
// transfer's activation stands on an idle head whose records have left ENVOY_NOTIFICATIONS by age:
// a landing wait proves such a head only by a sync, a write of the bucket. A new context's
// registration under the newer open transfer, which no head has activated, commits as its
// activation, and the idle head keeps its revision.
func TestAnOpenTransferActivatesBesideAnEarlierTransfersAgedHead(t *testing.T) {
	const sid = "ses_aged_activation_head"
	r := newRig(t, rigConfig{sessions: []string{sid}})
	histories := catchuptest.NewHistories()
	a := r.start("a", 0, replicaConfig{histories: histories, env: []string{catchup.LandingWaitSetting + "=2s"}})
	g := &gate{t: t, r: r, a: a, histories: histories, sid: sid, keyState: native.TransferOpen}
	earlier := id.New()
	histories.Set(sid, moved(t, earlier))
	earlierKey := g.put(g.key(native.TransferOpen, earlier, ""))
	first, answer := g.register(0, nil)
	g.activation(first, answer, earlierKey)
	idle := r.writer.Head(first.sid, first.ctx)
	resolutionState{expireThrough: r.writer.Landed(first.sid, first.ctx, idle.Revision)}.expireRecords(t, r)
	if records := r.writer.Records(first.sid, first.ctx); len(records) != 0 {
		t.Fatalf("the earlier transfer's head keeps %d records in %s, want none", len(records), bus.Stream)
	}

	newer := id.New()
	move := transition(catchup.ProfileNative, 9, moveReason(t, newer))
	histories.Set(sid, catchup.ProfileReading{Head: catchuptest.HistoryHead, Baseline: catchup.Profile{Name: catchup.ProfileLegacy, Version: "1"}, Newest: move, NewestMove: move})
	key := g.key(native.TransferOpen, newer, "")
	key.Commit.Transition.Place = move.Place
	key = g.put(key)
	second, answer := g.register(1, nil)
	g.activation(second, answer, key)
	if activated := activationsOf(r, newer, first, second); len(activated) != 1 || activated[0] != second.ctx {
		t.Fatalf("the contexts %v hold the activation of transfer %s, want the second, %s, alone", activated, newer, second.ctx)
	}
	if head := r.writer.Head(first.sid, first.ctx); head.Revision != idle.Revision {
		t.Fatalf("the registration moved the earlier transfer's head from revision %d to %d, want it untouched", idle.Revision, head.Revision)
	}
}
