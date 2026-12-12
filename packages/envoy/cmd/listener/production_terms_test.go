package main

import "testing"

// TestEveryWriterOfTheSessionInterestAndKnownBucketsHasATerm holds bucketWriterTerms to the code:
// every write of the session, interest and known-session buckets the production check reads is
// made through a member of the inventory, and every production call site of a member maps to
// exactly one term of the check, passing the series its row names.
//
// It type-checks internal/session, internal/store and cmd/listener from the checkout's source
// (testcheckout), with every package they import read from its export data (go list -export), as
// TestCopyLockComesBeforeEveryPendingRowAndEvent reads the Dispatch server. A write is a call of
// bus.KeyValue's Put, PutString, Create, Update, Delete, Purge, DeleteAtRead, DeleteAt,
// CreateWithin, UpdateWithin, PutWithin or DeleteWithin, of kvchunk.Write, Delete or Collect, or
// of nats.go's key-value Put, PutString, Create, Update, Delete or Purge. Its bucket is decided by
// the handle it writes through, traced back through the variables, parameters and accessors that
// carry it to the field that holds it (writerHandleFields); a copy of a handle that counts its
// sends (bus.KeyValue.CountingSends) is that handle, and a write through the handle parameter of a
// kvchunk.Write head is that Write call's own. A write through a handle that field table does not
// hold fails. Each function of internal/session and internal/store is walked with its function
// literals, and a call into another follows the handle it passes.
//
// It fails for a function that reaches a write of the three buckets other than through a member
// when no member reaches it, and for an exported one that does so at all; for a production call of
// a member, outside the members themselves, that no row maps to a term or that two rows map; for a
// row whose call site the code no longer has; for a member whose term says it writes none of the
// three buckets and that writes one; and, for a member that takes a series (a parameter of type
// bus.Sent, or such a field of its request), for a call site that passes another counter or label
// than its row names. The inventory is keyed by the innermost production call into a member, so a
// reaper whose pass reaches several (store.Registry.StartReaper) has a call site for each. A caller
// that hands a member a series it was given (recordFollowedTopics) is a member of its own, keyed by
// its own callers, and a series kept in a field is read where the field is set and where its
// setter is called.
func TestEveryWriterOfTheSessionInterestAndKnownBucketsHasATerm(t *testing.T) {
	t.Parallel()
	program, err := loadWriterProgram()
	if err != nil {
		t.Fatal(err)
	}
	program.check(t, bucketWriterTerms)
}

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
