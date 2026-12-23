package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/store"
)

// runExistingCounterTerm drives the five store-owned sent-write terms with the counter test's
// fixtures. A chunked rewrite has several writes, each with weight one; the chunk-collection rows
// delete one orphan and the delete row deletes a head and its chunks.
func runExistingCounterTerm(t *testing.T, r *termWeightRig, path string) {
	t.Helper()
	counter := map[string]string{
		"interest stop":             "envoy_interest_reaper_stopped_total",
		"interest delete":           "envoy_interest_reaper_deleted_total",
		"interest chunk collection": "envoy_interest_chunks_collected_total",
		"known chunk collection":    "envoy_known_session_chunks_collected_total",
		"known refresh":             "envoy_known_session_refreshes_total",
	}[path]
	switch path {
	case "interest stop", "interest delete":
		r.seedInterest(t, true)
	case "known refresh":
		r.seedKnown(t, true)
	case "interest chunk collection":
		r.seedOrphan(t, false)
	case "known chunk collection":
		r.seedOrphan(t, true)
	}
	countBefore := termCounter(t, r.met, counter, "")
	before := r.writes.snapshot(t)
	switch path {
	case "interest stop":
		r.stamp.Advance(store.InterestReapAllowance(store.InterestReapGrace) + time.Millisecond)
		r.reap(t)
	case "interest delete":
		r.stamp.Advance(store.InterestReapAllowance(store.StoppedInterestRetention) + time.Millisecond)
		r.reap(t)
	case "interest chunk collection":
		r.interestLoop(t)
		r.interestTimers.AwaitArmedAt(t, "the interest collection to finish", r.interestTimers.Now().Add(time.Hour))
	case "known chunk collection":
		r.knownPass(t)
	case "known refresh":
		r.stamp.Advance(25 * time.Hour)
		r.knownPass(t)
	}
	writes := termWriteDifference(r.writes.snapshot(t), before)
	count := termCounter(t, r.met, counter, "") - countBefore
	t.Logf("%s: sessions=%d interests=%d known_sessions=%d; %s rise=%d", path, writes[0], writes[1], writes[2], counter, count)
	if termWriteTotal(writes) == 0 {
		t.Errorf("%s made no bucket write, want an occurrence to measure", path)
	}
	if count != termWriteTotal(writes) {
		t.Errorf("%s counter rose by %d, want %d bucket writes (weight 1 per write)", path, count, termWriteTotal(writes))
	}
}
