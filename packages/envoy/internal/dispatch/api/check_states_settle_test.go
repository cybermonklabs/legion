// check_states_settle_test.go holds how a settle starts and runs (check_states.go): two writers
// and two settlers end with the state Dispatch computes; the background pass settles a mark no
// write's notification woke, on the production schedule; and a pass with no mark reads no CI
// record. The rig is check_states_test.go's.
package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTwoWritersAndTheSettlerEndWithThePublishedStateDispatchComputes: two settlers, A and B, as
// two processes, each on a lease connection of its own. Writer 1 records a pass of k1 at H1 as the
// implementer, writer 2 retracts it, and the settles run in a fixed order, held at the settler's
// hooks. After each step the published state of k1 at H1 is the one a fresh compute gives and no
// mark of ACME-1 is left, and the events of k1 at H1 are yes, no, yes, no and no for fail. The
// hooks also count A's computes and read the marks each of A's rounds read (dueMarksOf, the read
// the round has just made, with nothing between): in step 2 A computes twice and publishes nothing
// while it is held; in step 4 writer 2's mark merges into the issue's one row under a new id, and
// one compute settles both writes; in step 5 writer 3's mark merges into the row A's first round
// read, after that read, so the row takes a new id that A's delete misses, and A's second round
// reads the merged row and publishes writer 3's fail. Each of these is asserted after the step's
// stored-state comparison, so a fault that changes the step's events still fails at its events
// first.
func TestTwoWritersAndTheSettlerEndWithThePublishedStateDispatchComputes(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	a, b := rig.settler, rig.newSettler(t, "check states of a second process")
	settleOwedBy(t, rig.database, b)
	ctx := store.WithTransactionTracking(t.Context())
	var k1 []checkStatesEvent
	// computes counts A's computes; read holds the ids of the marks each of A's rounds read. The
	// hooks run on A's goroutine, and the test reads both once A's settle has answered.
	var computes atomic.Int32
	var read [][]int64
	var readErr error
	readMarks := func(issue string) {
		marks, _, err := dueMarksOf(context.Background(), rig.database.Pool, issue)
		if err != nil && readErr == nil {
			readErr = err
		}
		slices.Sort(marks) // dueMarksOf aggregates in no order; the marks compared with are in id order
		read = append(read, marks)
	}

	// 1. B publishes the first state of k1 at H1.
	if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k1"); held {
		t.Fatalf("step 1: a state of k1 at H1 is published before #70 is at H1: %s/%s", row.state, row.reason)
	}
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	wantEvents(t, "step 1", eventsOfCheck(settleBy(t, rig, b), "k1", eachHeadH1), stateWant{"k1", eachHeadH1, "no", "no_result"})
	wantPublishedIsComputed(t, "step 1", rig, "k1", eachHeadH1)

	// 2. Writer 1 records; A computes yes and is held; writer 2 retracts; B skips, since A holds
	// the lease; A publishes yes, and its next round computes no and publishes it.
	pass := eachHeadResult(t, rig.handler, rig.issue, "k1", "implementer", "pass", eachHeadH1)
	hold := newHoldOnce(t)
	a.hooks.afterCompute = func(issue string) {
		computes.Add(1)
		hold.hook(issue)
	}
	after := lastEventID(t, rig.database)
	settled := make(chan [3]bool, 1)
	go func() {
		ran, failed, owed := a.settle(ctx, rig.issue)
		settled <- [3]bool{ran, failed, owed}
	}()
	hold.await(t, "A's settle")
	if events := checkStateEventsAfter(t, rig.database, after); len(events) != 0 {
		t.Fatalf("step 2: A published %v while it was held after its compute, want nothing before its release", eventLines(events))
	}
	if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k1"); !held || row.state != "no" || row.reason != "no_result" {
		t.Fatalf("step 2: while A is held after its compute, the stored state of k1 at H1 is %s/%s (held %v), want no/no_result, step 1's", row.state, row.reason, held)
	}
	if retracted := retractAsPerson(t, rig.handler, pass, "Writer 2 retracts the pass."); retracted.Code != http.StatusCreated {
		t.Fatalf("writer 2's retraction: status=%d body=%s", retracted.Code, retracted.Body.String())
	}
	if ran, _, _ := b.settle(ctx, rig.issue); ran {
		t.Fatal("B settled ACME-1 while A held its lease")
	}
	hold.release()
	if outcome := <-settled; outcome != [3]bool{true, false, false} {
		t.Fatalf("A's settle answered ran, failed, owed = %v, want a settle that ran and left nothing", outcome)
	}
	a.hooks.afterCompute = nil
	// The retraction committed before A was released, so the yes A publishes first is the state A
	// computed before it was held, from writer 1's pass.
	step := eventsOfCheck(checkStateEventsAfter(t, rig.database, after), "k1", eachHeadH1)
	wantEvents(t, "step 2", step, stateWant{"k1", eachHeadH1, "yes", ""}, stateWant{"k1", eachHeadH1, "no", "no_result"})
	k1 = append(k1, step...)
	wantPublishedIsComputed(t, "step 2", rig, "k1", eachHeadH1)
	if n := computes.Load(); n != 2 {
		t.Fatalf("step 2: A computed %d times, want twice: yes before writer 2's retraction, and no after it", n)
	}

	// 3. Writer 1 records again and A settles it; writer 2 retracts and B settles it.
	pass = eachHeadResult(t, rig.handler, rig.issue, "k1", "implementer", "pass", eachHeadH1)
	step = eventsOfCheck(settleBy(t, rig, a), "k1", eachHeadH1)
	wantEvents(t, "step 3, A", step, stateWant{"k1", eachHeadH1, "yes", ""})
	k1 = append(k1, step...)
	if retracted := retractAsPerson(t, rig.handler, pass, "Writer 2 retracts the pass again."); retracted.Code != http.StatusCreated {
		t.Fatalf("writer 2's second retraction: status=%d body=%s", retracted.Code, retracted.Body.String())
	}
	step = eventsOfCheck(settleBy(t, rig, b), "k1", eachHeadH1)
	wantEvents(t, "step 3, B", step, stateWant{"k1", eachHeadH1, "no", "no_result"})
	k1 = append(k1, step...)
	wantPublishedIsComputed(t, "step 3", rig, "k1", eachHeadH1)

	// 4. Writers 1 and 2 record and retract before any settle: writer 2's mark merges into the row
	// writer 1's left, under a new id, and one compute reads that row and publishes no event.
	pass = eachHeadResult(t, rig.handler, rig.issue, "k1", "implementer", "pass", eachHeadH1)
	recorded := marksHeld(t, rig.database, rig.issue)
	if retracted := retractAsPerson(t, rig.handler, pass, "Writer 2 retracts before a settle."); retracted.Code != http.StatusCreated {
		t.Fatalf("writer 2's third retraction: status=%d body=%s", retracted.Code, retracted.Body.String())
	}
	both := marksHeld(t, rig.database, rig.issue)
	if len(recorded) != 1 || len(both) != 1 || both[0].id == recorded[0].id || !both[0].owedSince.Equal(recorded[0].owedSince) {
		t.Fatalf("step 4: writer 1's record left the marks %+v of %s and writer 2's retraction %+v, want one row each time, "+
			"under a new id and owed since the record once the retraction merged into it", recorded, rig.issue, both)
	}
	computes.Store(0)
	read = nil
	a.hooks.afterMarks = readMarks
	a.hooks.afterCompute = func(string) { computes.Add(1) }
	if events := settleBy(t, rig, a); len(events) != 0 {
		t.Fatalf("step 4: a record and its retraction settled together published %v, want nothing", eventLines(events))
	}
	a.hooks.afterMarks, a.hooks.afterCompute = nil, nil
	wantPublishedIsComputed(t, "step 4", rig, "k1", eachHeadH1)
	if readErr != nil {
		t.Fatalf("step 4: read the marks A read: %v", readErr)
	}
	if n := computes.Load(); n != 1 || len(read) != 1 || !slices.Equal(read[0], markIDs(both)) {
		t.Fatalf("step 4: A computed %d times over rounds that read the marks %v, want one compute over the merged row, %v", n, read, markIDs(both))
	}

	// 5. Writer 3's fail of k1 is inserted in a transaction held open; the implementer's pass of k2
	// commits. A reads the issue's row, computes and is held while writer 3 commits, whose mark
	// merges into that row under a new id; A publishes k2 and deletes the row it read by its id,
	// which leaves the merged row, and its next round reads the merged row and publishes k1, no for
	// fail.
	writer3, err := rig.database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin writer 3: %v", err)
	}
	testcleanup.Add(t, func() { _ = writer3.Rollback(context.Background()) })
	writerFail(t, rig, func(ctx context.Context, sql string, args ...any) error {
		_, err := writer3.Exec(ctx, sql, args...)
		return err
	}, "k1", eachHeadH1)
	eachHeadResult(t, rig.handler, rig.issue, "k2", "implementer", "pass", eachHeadH1)
	k2Marks := markIDs(marksHeld(t, rig.database, rig.issue))
	if len(k2Marks) != 1 {
		t.Fatalf("step 5: the marks of k2's pass are %v, want one row: writer 3's mark merges only at its commit", k2Marks)
	}
	computes.Store(0)
	read = nil
	hold = newHoldOnce(t)
	a.hooks.afterMarks = readMarks
	a.hooks.afterCompute = func(issue string) {
		computes.Add(1)
		hold.hook(issue)
	}
	after = lastEventID(t, rig.database)
	go func() {
		ran, failed, owed := a.settle(ctx, rig.issue)
		settled <- [3]bool{ran, failed, owed}
	}()
	hold.await(t, "A's settle of k2")
	if events := checkStateEventsAfter(t, rig.database, after); len(events) != 0 {
		t.Fatalf("step 5: A published %v while it was held after its compute, want nothing before its release", eventLines(events))
	}
	if err := writer3.Commit(context.Background()); err != nil {
		t.Fatalf("commit writer 3: %v", err)
	}
	merged := markIDs(marksHeld(t, rig.database, rig.issue))
	hold.release()
	if outcome := <-settled; outcome != [3]bool{true, false, false} {
		t.Fatalf("A's settle in step 5 answered ran, failed, owed = %v, want a settle that ran and left nothing", outcome)
	}
	a.hooks.afterMarks, a.hooks.afterCompute = nil, nil
	events := checkStateEventsAfter(t, rig.database, after)
	wantEvents(t, "step 5", events, stateWant{"k2", eachHeadH1, "yes", ""}, stateWant{"k1", eachHeadH1, "no", "fail"})
	k1 = append(k1, eventsOfCheck(events, "k1", eachHeadH1)...)
	wantPublishedIsComputed(t, "step 5", rig, "k1", eachHeadH1)
	if readErr != nil {
		t.Fatalf("step 5: read the marks A read: %v", readErr)
	}
	if len(merged) != 1 || merged[0] == k2Marks[0] {
		t.Fatalf("step 5: once writer 3 committed the marks of %s are %v, want one row under a new id, not %v", rig.issue, merged, k2Marks)
	}
	if len(read) != 2 || !slices.Equal(read[0], k2Marks) || !slices.Equal(read[1], merged) {
		t.Fatalf("step 5: A's rounds read the marks %v, want the row of k2's pass, %v, then the row writer 3's mark merged into, %v", read, k2Marks, merged)
	}
	if n := computes.Load(); n != 2 {
		t.Fatalf("step 5: A computed %d times, want twice: k2's change, then writer 3's", n)
	}

	wantEvents(t, "the events of k1 at H1 after step 1", k1,
		stateWant{"k1", eachHeadH1, "yes", ""}, stateWant{"k1", eachHeadH1, "no", "no_result"},
		stateWant{"k1", eachHeadH1, "yes", ""}, stateWant{"k1", eachHeadH1, "no", "no_result"},
		stateWant{"k1", eachHeadH1, "no", "fail"})
}

// TestAMarkThatNoStartSettledIsSettledByTheBackgroundPass: the loop runs as the server runs it
// (Background.RunCheckStates), with its wake from the store's listener hub (store.Pool.Wake). In
// the first case it runs on the production schedule (checkStatesProduction): once it has run its
// boot pass and the pass the hub's LISTEN owes it, and rests, the hub's connection is ended and its
// redial held (storetest.DropListenerHub); the tester's fail, recorded then, notifies no listener
// and is not settled; once the redial is released the pass the hub's next LISTEN owes the loop
// publishes it and leaves no mark. In the second the loop starts after the write, as a process
// starts after a crash, and its first pass publishes it.
func TestAMarkThatNoStartSettledIsSettledByTheBackgroundPass(t *testing.T) {
	t.Parallel()
	t.Run("a write whose notification no listener heard, on the production schedule", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesTwoChecks)
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		settleOwed(t, rig)
		if rig.served.checkStatesSchedule != checkStatesProduction {
			t.Fatalf("the server runs the schedule %+v, want production's %+v", rig.served.checkStatesSchedule, checkStatesProduction)
		}
		// Each wait the loop reports: true for one armed for a pass, false for a rest.
		waits := make(chan bool, 64)
		rig.served.checkStatesHooks.waiting = func(_ time.Time, ok bool) { waits <- ok }
		leases, err := rig.callers.For("check states loop")
		if err != nil {
			t.Fatalf("reserve the loop's lease connection: %v", err)
		}
		background := rig.served.background()
		runCheckStatesLoop(t, func(ctx context.Context) { background.RunCheckStates(ctx, leases) })
		// The boot pass and the pass the hub's LISTEN owes the loop each follow a wait armed for
		// it, so a rest after two of those comes once the loop has taken the LISTEN's wake.
		for armed := 0; ; {
			if testwait.Receive(t, "the loop's waits up to its rest after the pass its wake's LISTEN owes", waits) {
				armed++
			} else if armed >= 2 {
				break
			}
		}
		release := storetest.DropListenerHub(t, rig.database)
		after := lastEventID(t, rig.database)
		eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "fail", eachHeadH1)
		if events, left := checkStateEventsAfter(t, rig.database, after), marksOf(t, rig.database, rig.issue); len(events) != 0 || left != 1 {
			t.Fatalf("while the hub's redial is held the fail published %v and left %d marks of %s, want nothing published and its mark held",
				eventLines(events), left, rig.issue)
		}
		release()
		events := awaitEvents(t, rig.database, after, 10*time.Second, func(events []checkStatesEvent) bool { return len(events) > 0 })
		wantEvents(t, "the pass the hub's reconnect owes", events, stateWant{"k1", eachHeadH1, "no", "fail"})
		if left := marksOf(t, rig.database, rig.issue); left != 0 {
			t.Fatalf("the pass the hub's reconnect owes left %d marks of %s", left, rig.issue)
		}
	})
	t.Run("a write before the loop's start", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesTwoChecks)
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		settleOwed(t, rig)
		after := lastEventID(t, rig.database)
		eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "fail", eachHeadH1)
		leases, err := rig.callers.For("check states loop")
		if err != nil {
			t.Fatalf("reserve the loop's lease connection: %v", err)
		}
		background := rig.served.background()
		runCheckStatesLoop(t, func(ctx context.Context) { background.RunCheckStates(ctx, leases) })
		events := awaitEvents(t, rig.database, after, 2*time.Second, func(events []checkStatesEvent) bool { return len(events) > 0 })
		wantEvents(t, "the first pass", events, stateWant{"k1", eachHeadH1, "no", "fail"})
		if left := marksOf(t, rig.database, rig.issue); left != 0 {
			t.Fatalf("the first pass left %d marks of %s", left, rig.issue)
		}
	})
}

// countingCIRecords is the listener's CI record that counts each read of it.
type countingCIRecords struct {
	records interface {
		Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error)
	}
	reads atomic.Int32
}

func (c *countingCIRecords) Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	c.reads.Add(1)
	return c.records.Head(ctx, owner, repo, number, sha)
}

// TestTheSettlerReadsNoCIRecordWithoutAMark: a settle of an issue whose head carries k3, a check CI
// proves, reads the head's record; then ten passes with no mark read none, so the settler polls
// no record. It fails at main, which has no settler.
func TestTheSettlerReadsNoCIRecordWithoutAMark(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesWithCI)
	owner, name, _ := strings.Cut(ciJobRepository, "/")
	rig.ci.webhook(owner, name, 70, eachHeadH1, checkStatesJob, 901, "completed", "success", time.Now().UTC().Format(time.RFC3339))
	counting := &countingCIRecords{records: rig.ci.reader}
	rig.settler.ciRecords = counting
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	wantEventSet(t, "#70 at H1", settleOwed(t, rig),
		stateWant{"k1", eachHeadH1, "no", "no_result"}, stateWant{"k2", eachHeadH1, "no", "no_result"}, stateWant{"k3", eachHeadH1, "yes", ""})
	if reads := counting.reads.Load(); reads == 0 {
		t.Fatal("the settle of #70 read no CI record, want the record of H1")
	}
	counting.reads.Store(0)
	ctx := store.WithTransactionTracking(t.Context())
	for range 10 {
		rig.settler.pass(ctx)
	}
	if reads := counting.reads.Load(); reads != 0 {
		t.Fatalf("ten passes with no mark read %d CI records, want none", reads)
	}
}
