//go:build testhooks

package main

import (
	"testing"
)

// TestTheWritesOfEachPathToTheSessionInterestAndKnownBuckets holds the production check's
// weights to the bucket subjects. Request-weighted rows isolate the entry write: a clean stop's
// delete, a claim's PutClearingGap (with and without takeover), and a session reap's delete.
// Interest and known-record writes of those paths have their own sent-write terms.
//
// Every other writing row is either an unchanged registration, which must write the entry alone,
// or a sent-write term whose weight is one. A chunked reap record must produce several bucket
// writes, not just one increment for the record. A fault-free consumer delete repair must make
// one entry rewrite, and its counter must equal the wrapped handle's compare-and-swaps. The
// role-claim reap and edge role release rows free an actual claim and write none of these three
// buckets. Every row logs its observed writes and counter rise separately.
func TestTheWritesOfEachPathToTheSessionInterestAndKnownBuckets(t *testing.T) {
	t.Parallel()
	for _, path := range []string{
		"unchanged registration",
		"clean stop",
		"role claim without takeover",
		"role claim with takeover",
		"session reap",
		"reap known write",
		"consumer repair rewrite",
		"interest stop",
		"interest delete",
		"interest chunk collection",
		"known chunk collection",
		"known refresh",
		"edge renewal",
		"edge gap mark set",
		"edge gap mark clear",
		"role-claim reap",
		"edge role release",
	} {
		t.Run(path, func(t *testing.T) {
			runTermWeight(t, path)
		})
	}
}
