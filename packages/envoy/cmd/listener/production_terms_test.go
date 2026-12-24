package main

import "testing"

<<<<<<< ours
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

// TestTheWriterInventoryRefusesAWriteThroughAHeadNoChunkWriteIsHanded holds the inventory's walk
// to failing closed: a write of the known-session bucket that no member reaches fails it whether
// the write goes straight through the watcher's handle or through the handle parameter of a
// function literal of kvchunk.Write's head type that its own function calls with a handle of its
// choosing. The walk may read a head's handle parameter as the Write call's own handle only where
// kvchunk.Write is the caller that hands the head that handle; a head called anywhere else writes
// through whatever handle its caller chose. That holds for a head that is also handed to
// kvchunk.Write: where its own function calls it with the session registry's handle as well, the
// write of that call must be judged, as the bucket it writes or as a handle the walk cannot trace,
// beside the known-session write of the Write call. And it holds for a head that only
// kvchunk.Write calls but that sets its handle parameter to another handle before it writes:
// that write goes through the handle the head set, so the walk must judge it as that handle's
// bucket or refuse it, never read it as the Write call's own. The same holds for a declared
// function that sets its handle parameter to another handle before it writes: its callers'
// arguments no longer name the handle that write goes through.
//
// check reports through t, so each plant runs in a process of its own, the test binary again
// running only this test with writerPlantChildEnv naming the plant, as
// TestHoldsSeedAllocatesAtMostOneCopyPerDecoding measures in internal/bus. The child type-checks
// the plant into internal/session as loaded and runs check over it; the parent requires the
// child to fail naming the plant's function, on a line that also names the write the plant hides
// where the plant says which words show it judged. The direct plant is the control that a planted
// write the walk can trace fails the check.
func TestTheWriterInventoryRefusesAWriteThroughAHeadNoChunkWriteIsHanded(t *testing.T) {
	t.Parallel()
	if plant := os.Getenv(writerPlantChildEnv); plant != "" {
		program, err := loadWriterProgram()
		if err != nil {
			t.Fatal(err)
		}
		program.plantSessionFile(t, writerPlants[plant])
		program.check(t, bucketWriterTerms)
		return
	}
	for _, name := range []string{"direct", "head", "dual", "reassigned", "reassigned-parameter"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plant := writerPlants[name]
			child := exec.Command(os.Args[0], "-test.run", "^TestTheWriterInventoryRefusesAWriteThroughAHeadNoChunkWriteIsHanded$", "-test.count=1", "-test.v")
			child.Env = append(os.Environ(), writerPlantChildEnv+"="+name)
			output, err := child.CombinedOutput()
			if err == nil || !writerPlantJudged(string(output), plant) {
				t.Fatalf("with %s planted in internal/session, the inventory's check must fail naming %s on a line holding one of %q; the child exited %v:\n%s", plant.file, plant.function, plant.judged, err, output)
			}
		})
	}
}
||||||| base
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

// TestTheWriterInventoryRefusesAWriteThroughAHeadNoChunkWriteIsHanded holds the inventory's walk
// to failing closed: a write of the known-session bucket that no member reaches fails it whether
// the write goes straight through the watcher's handle or through the handle parameter of a
// function literal of kvchunk.Write's head type that its own function calls with a handle of its
// choosing. The walk may read a head's handle parameter as the Write call's own handle only where
// kvchunk.Write is the caller that hands the head that handle; a head called anywhere else writes
// through whatever handle its caller chose. That holds for a head that is also handed to
// kvchunk.Write: where its own function calls it with the session registry's handle as well, the
// write of that call must be judged, as the bucket it writes or as a handle the walk cannot trace,
// beside the known-session write of the Write call. And it holds for a head that only
// kvchunk.Write calls but that sets its handle parameter to another handle before it writes:
// that write goes through the handle the head set, so the walk must judge it as that handle's
// bucket or refuse it, never read it as the Write call's own. The same holds for a declared
// function that sets its handle parameter to another handle before it writes: its callers'
// arguments no longer name the handle that write goes through.
//
// check reports through t, so each plant runs in a process of its own, the test binary again
// running only this test with writerPlantChildEnv naming the plant, as
// TestHoldsSeedAllocatesAtMostOneCopyPerDecoding measures in internal/bus. The child type-checks
// the plant into internal/session as loaded and runs check over it; the parent requires the
// child to fail naming the plant's function, on a line that also names the write the plant hides
// where the plant says which words show it judged. The direct plant is the control that a planted
// write the walk can trace fails the check.
func TestTheWriterInventoryRefusesAWriteThroughAHeadNoChunkWriteIsHanded(t *testing.T) {
	t.Parallel()
	if plant := os.Getenv(writerPlantChildEnv); plant != "" {
		program, err := loadWriterProgram()
		if err != nil {
			t.Fatal(err)
		}
		program.plantSessionFile(t, writerPlants[plant])
		program.check(t, bucketWriterTerms)
		return
	}
	for _, name := range []string{"direct", "head", "dual", "reassigned", "reassigned-parameter"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plant := writerPlants[name]
			child := exec.Command(os.Args[0], "-test.run", "^TestTheWriterInventoryRefusesAWriteThroughAHeadNoChunkWriteIsHanded$", "-test.count=1", "-test.v")
			child.Env = append(os.Environ(), writerPlantChildEnv+"="+name)
			output, err := child.CombinedOutput()
			if err == nil || !writerPlantJudged(string(output), plant) {
				t.Fatalf("with %s planted in internal/session, the inventory's check must fail naming %s on a line holding one of %q; the child exited %v:\n%s", plant.file, plant.function, plant.judged, err, output)
			}
		})
	}
}
=======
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
>>>>>>> theirs
