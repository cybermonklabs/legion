//go:build unix

package main

import (
	"slices"
	"strings"
	"testing"
)

// From the security audit of round 12: p's backlog expires while the tail, with quorum working,
// stores only above it. No row of the expired range was stored anywhere and quorum never failed, so
// the gap reads as a loss, "expired before covered", not "expired while quorum failed; rows may be
// stored". TestAReplicaDownPastRetentionRecordsThatRowsMayBeStored is the case where the fallback
// did store rows of the range.
func TestABacklogExpiredBelowTheTailIsALoss(t *testing.T) {
	t.Parallel()
	r := newRig(t, "gaps-1", "first", "second")
	w := r.writer(rigTiming(), captureFilters, r.a, r.b)
	publishAt(r, gapSubject, "a", 1, 10)
	r.setup(w)
	for range 5 {
		r.round(w)
	}
	if v := w.view(); v.p != 10 {
		t.Fatalf("p = %d, want 10: the case judges nothing", v.p)
	}
	publishAt(r, gapSubject, "b", 11, 600)
	r.setup(w) // no tail runs yet, so setup starts one at the stream's last sequence, 600
	publishAt(r, gapSubject, "c", 601, 650)
	for range 5 {
		if _, err := w.tailRound(r.ctx); err != nil {
			t.Fatalf("tail round: %v", err)
		}
	}
	plain := slices.ContainsFunc(insertSummary(r.cluster.inserts(fakeBus)), func(s string) bool { return strings.Contains(s, " quorum 0 ") })
	if v := w.view(); v.p != 10 || v.tail.q < 650 || plain {
		t.Fatalf("p = %d, the tail's q %d, an events.bus insert without quorum %t; want 10, at least 650 and none: the case judges nothing", v.p, v.tail.q, plain)
	}
	r.purgeBelow(401) // b-11..b-400 leave the stream, never stored
	for range 10 {
		_, _ = w.round(r.ctx)
	}
	var reasons []string
	for _, g := range r.a.gapsFinal() {
		if g.Stream == r.key() && g.First <= 11 && g.Last >= 400 {
			reasons = append(reasons, g.Reason)
		}
	}
	want := reasonExpired + endingCountUnknown
	if !slices.Equal(reasons, []string{want}) {
		t.Fatalf("the gaps over b-11..b-400, which expired with no copy stored while quorum held, read %q; want one, %q", reasons, want)
	}
}
