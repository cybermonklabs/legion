package cistore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// fillStream makes the revisions stream take one message at most, and holds it with a message on
// another head's subject that Dispatch's durable has not acknowledged: the stream, which discards
// new messages, refuses the next one "maximum messages exceeded". It answers the func that frees it,
// which takes that message and acknowledges it, so interest retention removes it.
func (r *revisionRig) fillStream(t *testing.T) (jetstream.Consumer, func()) {
	t.Helper()
	r.makeStream(t, func(c *jetstream.StreamConfig) { c.MaxMsgs = 1 })
	durable := r.durable(t)
	if _, err := r.js.Publish(t.Context(), cievidence.RevisionsSubjectPrefix+"filler.filler.filler", []byte("filler")); err != nil {
		t.Fatalf("fill the stream: %v", err)
	}
	return durable, func() { take(t, durable, 1) }
}

// A restart before a settlement finds the revision a committed change owes: the change committed in a
// process that stopped before its summary loop settled it or its revision loop sent it, and a process
// started again on the same buckets publishes both, with no new delivery.
func TestARestartBeforeASettlementFindsItsOwedRevision(t *testing.T) {
	r := newRevisionRig(t, evidenceBucketConfig())
	r.makeStream(t, nil)
	durable := r.durable(t)
	o := capturedRunAt(t, "completed")
	head := evidenceHead(o)
	observeEvidence(t, r.store, o)
	owed := r.snapshot(t, head).owed()
	if len(owed) != 1 {
		t.Fatalf("the change owes %+v, want one revision", owed)
	}

	restarted := r.reopen(t)
	ctx, cancel := context.WithCancel(context.Background())
	pub := &recPub{}
	done := StartSummaryLoop(ctx, restarted, pub, 50*time.Millisecond, 20*time.Millisecond, metrics.New().NewGauge("held", ""), logging.New("test"))
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the summary loop to stop", done)
	})
	r.startLoop(t, restarted, RevisionLoopConfig{Revisions: r.js, Send: true})
	got := r.receive(t, durable, 1)[0].revision
	if got.Seq != owed[0].Seq || got.LowestSeq != owed[0].LowestSeq {
		t.Fatalf("the restarted process published %d to %d, want the owed revision %d to %d", got.LowestSeq, got.Seq, owed[0].LowestSeq, owed[0].Seq)
	}
	testwait.Eventually(t, "the restarted process to publish the settlement", func() bool { return pub.count() == 1 })
}

// A change the watch applies after a send found nothing owed, but before that send clears its
// in-flight marker, still wakes another send. The watch must not lose that change to the marker.
func TestAChangeDeliveredWhileAHeadFinishesSendingIsNotLost(t *testing.T) {
	// This regression also runs with -timeout 10s. The shared rig's waits reserve 30s, so use the
	// test's deadline less a second for setup and waiting pulls instead.
	ctx := t.Context()
	if deadline, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-time.Second))
		defer cancel()
	}
	conn, closeConn := connectNATS(t)
	t.Cleanup(closeConn)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateKeyValue(ctx, evidenceBucketConfig()); err != nil {
		t.Fatal(err)
	}
	legacy, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	handle, err := bus.OpenKeyValue(ctx, conn, legacy, cievidence.EvidenceBucketName)
	if err != nil {
		t.Fatal(err)
	}
	store, err := Open(ctx, conn, logging.New("test"), WithReplicas(1), WithTTL(time.Hour), WithEvidenceBucket(handle))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { forgetTestSummarizer(store) })
	if err := store.WaitForCacheReady(ctx); err != nil {
		t.Fatal(err)
	}
	r := &revisionRig{conn: conn, js: js, store: store}
	r.makeStream(t, nil)
	durable := r.durable(t)
	receive := func() cievidence.Revision {
		t.Helper()
		batch, err := durable.Fetch(1, jetstream.FetchContext(ctx))
		if err != nil {
			t.Fatalf("pull the durable: %v", err)
		}
		for msg := range batch.Messages() {
			revision, err := cievidence.DecodeRevision(msg.Subject(), msg.Data())
			if err != nil {
				t.Fatal(err)
			}
			if err := msg.DoubleAck(ctx); err != nil {
				t.Fatal(err)
			}
			return revision
		}
		t.Fatalf("the durable received no revision: %v", batch.Error())
		return cievidence.Revision{}
	}
	o := capturedRunAt(t, "queued")
	head := evidenceHead(o)
	idle := make(chan struct{}, 1)
	released := make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	running, stop := context.WithCancel(ctx)
	loop, err := StartRevisionLoop(running, store, RevisionLoopConfig{
		Revisions: js, Send: true,
		sendDoneHook: func(ctx context.Context, sent cievidence.Head, owes int, wait time.Duration) {
			if sent != head || owes != 0 || wait != 0 {
				return
			}
			select {
			case idle <- struct{}{}:
			default:
			}
			select {
			case <-released:
			case <-ctx.Done():
			}
		},
	})
	if err != nil {
		stop()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		release()
		stop()
		testwait.Eventually(t, "the revision loop to stop", func() bool {
			select {
			case <-loop.Done():
				return true
			default:
				return false
			}
		})
	})
	observeEvidence(t, store, o)
	first := receive()
	testwait.Eventually(t, "the sender to find no revision owed before clearing its in-flight marker", func() bool {
		return len(idle) > 0
	})

	observeEvidence(t, store, capturedRunAt(t, "in_progress"))
	snap, err := store.readHead(ctx, head)
	if err != nil {
		t.Fatal(err)
	}
	seq := snap.source.Seq
	if seq <= first.Seq {
		t.Fatalf("the new change has sequence %d, want greater than the published %d", seq, first.Seq)
	}
	key := indexKey(head)
	testwait.Eventually(t, "the watch to apply the new change while the empty send is still in flight", func() bool {
		loop.mu.Lock()
		defer loop.mu.Unlock()
		row := loop.rows[key]
		return row != nil && row.count == 1 && row.owed[0].Seq == seq &&
			loop.sending[key] && !loop.queued[key] && loop.retries[key] == nil
	})
	t.Logf("the watch applied revision %d while the sender that found owes=0 still holds its in-flight marker", seq)
	release()
	got := receive()
	if got.Head() != head || got.LowestSeq != seq || got.Seq != seq {
		t.Fatalf("published %+v, want head %s revision %d", got, head, seq)
	}
	testwait.Eventually(t, "the new revision's acknowledgement to commit before stopping the sender", func() bool {
		snap, err := store.readHead(ctx, head)
		return err == nil && len(snap.owed()) == 0
	})
}

// A complete reread repairs a stranded owed row even when every delivered revision was already
// applied. Its completion must also wake dispatch; Apply has no newer value to enqueue.
func TestACompleteReadRequeuesAnOwedHeadWithoutANewerValue(t *testing.T) {
	head := evidenceHead(capturedRunAt(t, "queued"))
	key := indexKey(head)
	row := &revisionRow{head: head, sourceRev: 2, count: 1}
	loop := &RevisionLoop{
		rows:   map[string]*revisionRow{key: row},
		queued: make(map[string]bool),
		leased: true,
		acct:   accounts{counting: true},
		wake:   make(chan struct{}, 1),
	}
	index := revisionIndex{loop}
	index.BeginRead(kvwatch.Read{})
	loop.applyHeadLocked(kvwatch.Entry{Revision: row.sourceRev}, key, true, head)
	if loop.queued[key] {
		t.Fatal("a previously applied value unexpectedly queued the head before the read completed")
	}
	index.CompleteRead(kvwatch.Read{})
	if !loop.queued[key] || len(loop.queue[1]) != 1 || loop.queue[1][0].head != head {
		t.Fatal("the complete reread did not queue the owed head")
	}
	select {
	case <-loop.wake:
	default:
		t.Fatal("the complete reread queued the head without waking dispatch")
	}
}

// A retry probes a head even if its row is missing or owes nothing in the watch's copy, but a row
// owing two must keep its place ahead of heads owing one.
func TestARetryKeepsTheHeadsOwedPriority(t *testing.T) {
	head := evidenceHead(capturedRunAt(t, "queued"))
	key := indexKey(head)
	for _, tc := range []struct {
		name     string
		row      *revisionRow
		priority int
	}{
		{name: "an evicted row", priority: 1},
		{name: "a row owing nothing", row: &revisionRow{}, priority: 1},
		{name: "a row owing one", row: &revisionRow{count: 1}, priority: 1},
		{name: "a row owing two", row: &revisionRow{count: 2}, priority: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loop := &RevisionLoop{rows: make(map[string]*revisionRow), queued: make(map[string]bool)}
			if tc.row != nil {
				loop.rows[key] = tc.row
			}
			loop.retry(key, head)
			if len(loop.queue[tc.priority]) != 1 || loop.queue[tc.priority][0].head != head || !loop.queued[key] {
				t.Fatalf("the retry queued %+v, want the head at priority %d", loop.queue, tc.priority)
			}
		})
	}
}

// Pending wakeups belong to the held lease, not to a later acquisition of it.
func TestLosingTheRevisionLeaseClearsPendingEnqueues(t *testing.T) {
	loop := &RevisionLoop{
		leased:  true,
		requeue: map[string]int{"head": 2},
		log:     logging.New("test").Slog(),
	}
	loop.setLease(false, 0)
	if loop.leased || len(loop.requeue) != 0 {
		t.Fatalf("the lost lease kept held=%t and pending=%v", loop.leased, loop.requeue)
	}
}

// leaseReads is the evidence bucket's legacy handle with the test's hand on the reads of the
// revision lease from the stream's leader (bus.LeaderReads): failNext answers the next one with an
// error. Every other read goes to the stream's leader through leader, the bucket's own handle.
type leaseReads struct {
	natsgo.KeyValue
	leader bus.KeyValue
	mu     sync.Mutex
	fail   error
}

func (kv *leaseReads) failNext(err error) {
	kv.mu.Lock()
	defer kv.mu.Unlock()
	kv.fail = err
}

func (kv *leaseReads) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	kv.mu.Lock()
	fail := kv.fail
	if key == revisionLeaseKey {
		kv.fail = nil
	} else {
		fail = nil
	}
	kv.mu.Unlock()
	if fail != nil {
		return nil, fail
	}
	return kv.leader.NewestFromLeader(ctx, key)
}

// putLease writes the revision lease as naming holder until until, or as a lease no process holds
// where holder is "", as a loop that lets it go writes it.
func (r *revisionRig) putLease(t *testing.T, holder string, until time.Time) {
	data, err := json.Marshal(revisionLease{Kind: revisionLeaseKind, Holder: holder, Until: until})
	if err == nil {
		_, err = r.evidence.Put(testwait.Context(t), revisionLeaseKey, data)
	}
	if err != nil {
		t.Errorf("write the revision lease naming %q: %v", holder, err)
	}
}

// A send the stream acknowledged is marked only once a read of the lease from the stream's leader
// names the send's own loop. A read that fails, or a lease no process holds, leaves the lease's
// holder unknown: the head waits revisionRetry.Wait(0), as after a mark that failed, and its send
// again, under the first send's message id, is marked once the lease names the loop again. Only a
// lease another process holds is a lease that moved: the loop logs it, naming that process, and
// leaves the revision owed and unmarked for the holder.
func TestOnlyALeaseAnotherProcessHoldsDropsAnAcknowledgedSend(t *testing.T) {
	unread := errors.New("the stream's leader did not answer")
	for _, row := range []struct {
		name string
		// plant runs once the stream acknowledged the head's first send, before the loop reads
		// the lease.
		plant func(t *testing.T, r *revisionRig, reads *leaseReads)
		// moved is the process a lease that moved names; reason, for a lease whose holder is
		// unknown, what the line of the unmarked acknowledgement says.
		moved, reason string
		// takeBack has the lease name the loop again before its send again, as its renewal does.
		takeBack bool
	}{
		{name: "a failed read of the lease", reason: unread.Error(),
			plant: func(_ *testing.T, _ *revisionRig, reads *leaseReads) { reads.failNext(unread) }},
		{name: "a lease no process holds", reason: "names no holder", takeBack: true,
			plant: func(t *testing.T, r *revisionRig, _ *leaseReads) { r.putLease(t, "", time.Time{}) }},
		{name: "a lease another process holds", moved: "another-process",
			plant: func(t *testing.T, r *revisionRig, _ *leaseReads) {
				r.putLease(t, "another-process", time.Now().Add(time.Hour))
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := standingFake()
			r := newRevisionRig(t, evidenceBucketConfig())
			r.makeStream(t, nil)
			durable := r.durable(t)
			reads := &leaseReads{KeyValue: r.handle.Legacy(), leader: r.handle}
			r.store.evidence = bus.NewKeyValue(reads, r.handle.WatchHandle(), r.handle.Streams())
			handle := &revisionsHandle{JetStream: r.js}
			handle.set(nil, func(_ context.Context, n int) error {
				if n == 1 {
					row.plant(t, r, reads)
				}
				return nil
			})
			type outcome struct {
				owes int
				wait time.Duration
			}
			outcomes := make(chan outcome, 16)
			loop, _ := r.startLoop(t, r.store, RevisionLoopConfig{Revisions: handle, Send: true, Clock: fake,
				sendDoneHook: func(_ context.Context, _ cievidence.Head, owes int, wait time.Duration) {
					outcomes <- outcome{owes, wait}
				}})
			o := capturedRunAt(t, "queued")
			head := evidenceHead(o)
			observeEvidence(t, r.store, o)
			got := testwait.Receive(t, "the first send's outcome", outcomes)
			snap := r.snapshot(t, head)
			if owed := snap.owed(); len(owed) != 1 || snap.sending() == nil || *snap.sending() != owed[0].owedRange || snap.acked() != 0 {
				t.Fatalf("the acknowledged send left %+v owing %+v, want its revision owed and unmarked", snap.sent, owed)
			}
			moved := loggedLines(r.logs, "ci revision acknowledged after the lease moved")
			unmarked := loggedLines(r.logs, "ci revision acknowledgement not marked")
			if row.moved != "" {
				if got != (outcome{}) {
					t.Fatalf("the send whose lease moved to %s answered %+v, want the head left to that holder", row.moved, got)
				}
				if len(moved) == 0 || slices.ContainsFunc(moved, func(line map[string]any) bool { return line["holder"] != row.moved }) || len(unmarked) != 0 {
					t.Fatalf("the lease that moved was logged %v as moved and %v as not marked, want it moved to %s alone:\n%s", moved, unmarked, row.moved, r.logs.String())
				}
				return
			}
			if want := (outcome{1, revisionRetry.Wait(0)}); got != want {
				t.Fatalf("the send whose lease's holder is unknown answered %+v, want %+v: the head sent again after the first failure's wait", got, want)
			}
			if len(moved) != 0 || !slices.ContainsFunc(unmarked, func(line map[string]any) bool {
				return line["sha"] == head.SHA && line["seq"] == float64(snap.source.Seq) && strings.Contains(fmt.Sprint(line["error"]), row.reason)
			}) {
				t.Fatalf("the lease whose holder is unknown was logged %v as moved and %v as not marked, want it not marked for %q alone:\n%s", moved, unmarked, row.reason, r.logs.String())
			}
			if row.takeBack {
				r.putLease(t, loop.holder, fake.Now().Add(revisionLeaseLife))
			}
			fake.AwaitArmedAt(t, "the wait before the send again", fake.Now().Add(revisionRetry.Wait(0)))
			fake.Advance(revisionRetry.Wait(0))
			r.awaitSnapshot(t, head, "the send again marked", func(marked headSnapshot) bool {
				return len(marked.owed()) == 0 && marked.acked() == snap.source.Seq
			})
			sends := handle.published()
			if len(sends) != 2 || sends[1].id != sends[0].id || !bytes.Equal(sends[1].data, sends[0].data) {
				t.Fatalf("the head was sent %d times, want the first send and one send again carrying its id and text", len(sends))
			}
			if rev := r.receive(t, durable, 1)[0]; rev.revision.Seq != snap.source.Seq || rev.MsgID != sends[0].id || r.streamLastSeq(t) != 1 {
				t.Fatalf("the durable took %d under %s, want the revision %d once, the send again inside the window not stored", rev.revision.Seq, rev.MsgID, snap.source.Seq)
			}
		})
	}
}

// A head whose row the loop's index drops before its failed send's wait is over is still sent at the
// end of that wait: the wait names the head, and the send reads it from the stream's leader, not from
// the row.
func TestAnEvictionBeforeItsTimerFindsItsOwedRevision(t *testing.T) {
	fake := standingFake()
	r := newRevisionRig(t, evidenceBucketConfig())
	durable, free := r.fillStream(t)
	loop, _ := r.startLoop(t, r.store, RevisionLoopConfig{Revisions: r.js, Send: true, Clock: fake})
	o := capturedRunAt(t, "queued")
	head := evidenceHead(o)
	observeEvidence(t, r.store, o)
	failed := r.awaitSnapshot(t, head, "the send the full stream refused", func(snap headSnapshot) bool { return snap.sent.Failures == 1 })
	if failed.sent.Failure != failFullStream {
		t.Fatalf("the full stream's refusal was recorded as %q", failed.sent.Failure)
	}
	key := indexKey(head)
	testwait.Until(t, "the index to hold the head's row", func() (bool, bool) {
		loop.mu.Lock()
		defer loop.mu.Unlock()
		return true, loop.rows[key] != nil && loop.retries[key] != nil
	})
	loop.mu.Lock()
	delete(loop.rows, key)
	loop.mu.Unlock()
	free()
	fake.AwaitArmedAt(t, "the failed send's wait", fake.Now().Add(revisionRetry.Wait(0)))
	fake.Advance(revisionRetry.Wait(0))
	got := r.receive(t, durable, 1)[0].revision
	if got.Seq != failed.source.Seq {
		t.Fatalf("published %d, want the owed revision %d", got.Seq, failed.source.Seq)
	}
}

// indexKey is head's key in the loop's index: its owner, repository and SHA segments.
func indexKey(head cievidence.Head) string {
	return cievidence.Segment(head.Owner) + "." + cievidence.Segment(head.Repo) + "." + cievidence.Segment(head.SHA)
}

// The rows the loop keeps for the heads with a live source series, and the settlement copy's rows,
// hold no check run, suite, status or revision text: by reflection, no map, slice, interface or
// evidence type at any depth of a row. A live head that owes has a row; the row stays, owing
// nothing, while its series lives, for its deadline; once the series' receipt is applied it is a
// tombstone of that series, and it is let go when the accounting's segment ends (D6).
func TestTheCacheRowsHoldNoCheckSuiteOrStatus(t *testing.T) {
	evidence := []reflect.Type{
		reflect.TypeFor[cievidence.Record](), reflect.TypeFor[cievidence.CheckRun](), reflect.TypeFor[cievidence.Status](),
		reflect.TypeFor[cievidence.Revision](), reflect.TypeFor[Check](), reflect.TypeFor[Suite](), reflect.TypeFor[Status](),
		reflect.TypeFor[contracts.CIObservation](), reflect.TypeFor[evidenceValue](), reflect.TypeFor[json.RawMessage](),
	}
	var walk func(path string, typ reflect.Type)
	walk = func(path string, typ reflect.Type) {
		if slices.Contains(evidence, typ) {
			t.Errorf("%s holds %s", path, typ)
			return
		}
		switch typ.Kind() {
		case reflect.Map, reflect.Slice, reflect.Interface, reflect.Chan, reflect.Func:
			t.Errorf("%s is a %s, which can hold evidence", path, typ.Kind())
		case reflect.Pointer, reflect.Array:
			walk(path+"[]", typ.Elem())
		case reflect.Struct:
			for i := range typ.NumField() {
				field := typ.Field(i)
				walk(path+"."+field.Name, field.Type)
			}
		}
	}
	for _, row := range []reflect.Type{reflect.TypeFor[revisionRow](), reflect.TypeFor[revisionHead](), reflect.TypeFor[cachedRecord]()} {
		walk(row.Name(), row)
	}

	r := newRevisionRig(t, evidenceBucketConfig())
	loop, _ := r.startLoop(t, r.store, RevisionLoopConfig{})
	o := capturedRunAt(t, "queued")
	head := evidenceHead(o)
	observeEvidence(t, r.store, o)
	row := testwait.Until(t, "the index's row of the owing head", func() (revisionRow, bool) {
		loop.mu.Lock()
		defer loop.mu.Unlock()
		row := loop.rows[indexKey(head)]
		if row == nil {
			return revisionRow{}, false
		}
		return *row, true
	})
	snap := r.snapshot(t, head)
	if row.head != head || row.count != 1 || row.owed[0] != snap.owed()[0].owedRange || row.sourceRev != snap.sourceAt {
		t.Fatalf("the row is %+v, want the head's one owed range at its source's revision", row)
	}
	rev, _, err := r.store.startSend(testwait.Context(t), head)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.ackSend(testwait.Context(t), head, rev, false, false); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the row of the head that owes nothing kept for its deadline", func() (bool, bool) {
		loop.mu.Lock()
		defer loop.mu.Unlock()
		row := loop.rows[indexKey(head)]
		return true, loop.acct.counting && row != nil && row.count == 0 && !row.expired && row.deadline != 0
	})
	sweeper := r.reopen(t)
	sweeper.clock = clocktest.WithNow(clock.Real(), func() time.Time { return time.Now().Add(evidenceLifetime) })
	if outcome, err := sweeper.expireHead(testwait.Context(t), head); err != nil || outcome != expiryWritten {
		t.Fatalf("the sweep of the due series answered %v, %v; want its receipt written", outcome, err)
	}
	testwait.Until(t, "the row a tombstone of its expired series", func() (bool, bool) {
		loop.mu.Lock()
		defer loop.mu.Unlock()
		row := loop.rows[indexKey(head)]
		return true, row != nil && row.expired && row.count == 0
	})
	loop.endSegment(testwait.Context(t))
	loop.mu.Lock()
	defer loop.mu.Unlock()
	if loop.rows[indexKey(head)] != nil {
		t.Fatal("the tombstone of the expired series outlived the accounting's segment")
	}
}

// A failed send leaves its revision owed, with its sequence and text, until the stream takes it: no
// stream, no grant, a full stream, a timeout and an error each record their reason, and once the
// stream takes revisions the same revision goes out. While no stream or grant takes a revision, the
// loop sends one probe a minute, not one for each head that owes.
func TestAFailedRevisionStaysOwedUntilTheStreamTakesIt(t *testing.T) {
	for _, row := range []struct {
		name   string
		reason string
		// setup makes the refusal and answers the handle the loop publishes through, the durable
		// where the stream is there, and the func that ends the refusal (which answers the durable
		// where it makes the stream).
		setup func(t *testing.T, r *revisionRig) (jetstream.JetStream, jetstream.Consumer, func() jetstream.Consumer)
		// conn is the connection the rig runs on, its own server's for a row that needs one.
		conn func(t *testing.T) (*natsgo.Conn, *testnats.Granted, string)
		// waits says the failure is a publish whose acknowledgement does not come.
		waits bool
		// after is how long after the failure the revision goes out again.
		after time.Duration
	}{
		{name: "no stream", reason: failNoStream, after: revisionProbeEvery,
			setup: func(t *testing.T, r *revisionRig) (jetstream.JetStream, jetstream.Consumer, func() jetstream.Consumer) {
				return r.js, nil, func() jetstream.Consumer { r.makeStream(t, nil); return r.durable(t) }
			}},
		{name: "a full stream", reason: failFullStream, after: revisionRetry.Wait(0),
			setup: func(t *testing.T, r *revisionRig) (jetstream.JetStream, jetstream.Consumer, func() jetstream.Consumer) {
				durable, free := r.fillStream(t)
				return r.js, durable, func() jetstream.Consumer { free(); return durable }
			}},
		{name: "a timeout", reason: failTimeout, waits: true, after: revisionRetry.Wait(0),
			setup: func(t *testing.T, r *revisionRig) (jetstream.JetStream, jetstream.Consumer, func() jetstream.Consumer) {
				r.makeStream(t, nil)
				durable := r.durable(t)
				handle := &revisionsHandle{JetStream: r.js}
				handle.set(func(ctx context.Context, _ int) error { <-ctx.Done(); return ctx.Err() }, nil)
				return handle, durable, func() jetstream.Consumer { handle.set(nil, nil); return durable }
			}},
		{name: "an error", reason: failError, after: revisionRetry.Wait(0),
			setup: func(t *testing.T, r *revisionRig) (jetstream.JetStream, jetstream.Consumer, func() jetstream.Consumer) {
				stream := r.makeStream(t, func(c *jetstream.StreamConfig) { c.MaxMsgSize = 64 })
				durable := r.durable(t)
				return r.js, durable, func() jetstream.Consumer {
					config := stream.CachedInfo().Config
					config.MaxMsgSize = -1
					if _, err := r.js.UpdateStream(t.Context(), config); err != nil {
						t.Fatalf("let the stream take the revision: %v", err)
					}
					return durable
				}
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := standingFake()
			r := newRevisionRig(t, evidenceBucketConfig())
			handle, durable, recover := row.setup(t, r)
			counted := &revisionsHandle{JetStream: handle}
			late := newLateArm(fake)
			loop, _ := r.startLoop(t, r.store, RevisionLoopConfig{Revisions: counted, Send: true, Clock: fake, sendDoneHook: late.hold})
			o := capturedRunAt(t, "queued")
			head := evidenceHead(o)
			observeEvidence(t, r.store, o)
			if row.waits {
				fake.AwaitArmedAt(t, "the publish's wait for its acknowledgement", fake.Now().Add(RevisionPublishWait))
				fake.Advance(RevisionPublishWait)
			}
			failed := assertOwedAfterAFailure(t, r, head, row.reason)
			if row.reason == failNoStream {
				// A second head that owes while the stream refuses waits for the next probe.
				probe := fake.Now().Add(revisionProbeEvery)
				other := capturedRunAt(t, "queued")
				other.SHA = "0123456789abcdef0123456789abcdef01234567"
				observeEvidence(t, r.store, other)
				late.awaitArmed(t, "the failed send's wait", fake.Now().Add(revisionRetry.Wait(0)))
				fake.Advance(revisionProbeEvery / 2)
				testwait.Until(t, "both heads waiting for the probe", func() (bool, bool) {
					loop.mu.Lock()
					defer loop.mu.Unlock()
					return true, len(loop.queued) == 2
				})
				// Each send reads the stream before it publishes, and a read that finds no stream
				// ends the send there, so the reads count the sends.
				if n := counted.streamReads(); n != 1 {
					t.Fatalf("%d sends while the stream refused, want the one probe", n)
				}
				fake.AwaitArmedAt(t, "the minute's probe", probe)
				fake.Advance(revisionProbeEvery / 2)
				testwait.Eventually(t, "the minute's probe", func() bool { return counted.streamReads() == 2 })
				testwait.Until(t, "the probe's failure", func() (bool, bool) {
					loop.mu.Lock()
					defer loop.mu.Unlock()
					return true, len(loop.sending) == 0
				})
				if n := counted.streamReads(); n != 2 || counted.attempts() != 0 {
					t.Fatalf("%d sends after a minute of refusals, %d of them published, want two probes, none published", n, counted.attempts())
				}
			}
			durable = recover()
			late.awaitArmed(t, "the wait the revision goes out again after", fake.Now().Add(row.after))
			fake.Advance(row.after)
			count := 1
			if row.reason == failNoStream {
				count = 2
			}
			got := r.receive(t, durable, count)
			for _, rev := range got {
				if rev.revision.Head() == head && (rev.revision.Seq != failed.seq || !bytes.Equal(rev.Data, failed.text)) {
					t.Fatalf("the revision went out as %d, want the failed revision %d with its first text", rev.revision.Seq, failed.seq)
				}
			}
		})
	}
	t.Run("no grant", func(t *testing.T) {
		seed, public := testnats.User(t)
		refused := testnats.Grant{Publish: testnats.GrantRules{Allow: []string{">"}, Deny: []string{cievidence.RevisionsSubjects}}, Subscribe: testnats.GrantRules{Allow: []string{">"}}}
		server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: refused})
		admin, err := testnats.ConnectSeed(t, server.AdminURL, "")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(admin.Close)
		user, err := testnats.ConnectSeed(t, server.URL(), seed)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(user.Close)
		userJS, err := jetstream.New(user)
		if err != nil {
			t.Fatal(err)
		}
		fake := standingFake()
		r := newRevisionRigOn(t, bustest.Fixture(admin), evidenceBucketConfig())
		r.makeStream(t, nil)
		durable := r.durable(t)
		late := newLateArm(fake)
		r.startLoop(t, r.store, RevisionLoopConfig{Revisions: userJS, Send: true, Clock: fake, sendDoneHook: late.hold})
		o := capturedRunAt(t, "queued")
		head := evidenceHead(o)
		observeEvidence(t, r.store, o)
		testwait.Eventually(t, "the server to refuse the publish", func() bool { return errors.Is(user.LastError(), natsgo.ErrPermissionViolation) })
		fake.AwaitArmedAt(t, "the publish's wait for its acknowledgement", fake.Now().Add(RevisionPublishWait))
		fake.Advance(RevisionPublishWait)
		failed := assertOwedAfterAFailure(t, r, head, failNoGrant)
		probe := fake.Now().Add(revisionProbeEvery)
		server.Regrant(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{Publish: testnats.GrantRules{Allow: []string{">"}}, Subscribe: testnats.GrantRules{Allow: []string{">"}}}})
		// The failed send's wait ends inside the minute; the probe that sends the revision is armed
		// only once that wait's end puts the head back in the queue.
		late.awaitArmed(t, "the failed send's wait", fake.Now().Add(revisionRetry.Wait(0)))
		fake.Advance(revisionRetry.Wait(0))
		fake.AwaitArmedAt(t, "the minute's probe", probe)
		fake.Set(probe)
		got := r.receive(t, durable, 1)[0]
		if got.revision.Seq != failed.seq || !bytes.Equal(got.Data, failed.text) {
			t.Fatalf("the revision went out as %d, want the failed revision %d with its first text", got.revision.Seq, failed.seq)
		}
	})
}

// The revision loop runs under the webhook listener's grant (natsgrant.WebhookListener) against a
// revisions stream no consumer reads yet. The grant holds the stream's info, so the loop reads that
// the stream has no consumer, publishes nothing, and keeps the revision owed, its send failed for no
// stream and the stream refusing revisions. Once Dispatch's durable is there, the next probe sends
// the revision, and the durable takes it. A grant without that info read refuses the read, which
// leaves the revision owed too, its send failed for no grant: a refused read never counts as a
// stream that keeps the revision.
func TestUnderTheWebhookListenersGrantARevisionWaitsForAConsumer(t *testing.T) {
	info := "$JS.API.STREAM.INFO." + cievidence.RevisionsStream
	for _, row := range []struct {
		name string
		// edit changes the grant's publish list.
		edit func([]string) []string
		// reason is why the send fails while the stream has no consumer.
		reason string
	}{
		{name: "the grant", edit: func(publish []string) []string { return publish }, reason: failNoStream},
		{name: "the grant without the stream's info", reason: failNoGrant, edit: func(publish []string) []string {
			return slices.DeleteFunc(slices.Clone(publish), func(entry string) bool { return entry == info })
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			grant := natsgrant.WebhookListener("revision-grant")
			seed, public := testnats.User(t)
			server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
				Publish:   testnats.GrantRules{Allow: row.edit(grant.Publish), Deny: grant.PublishDeny},
				Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
			}})
			admin, err := testnats.ConnectSeed(t, server.AdminURL, "")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(admin.Close)
			user, err := testnats.ConnectSeed(t, server.URL(), seed)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(user.Close)
			userJS, err := jetstream.New(user)
			if err != nil {
				t.Fatal(err)
			}
			fake := standingFake()
			r := newRevisionRigOn(t, bustest.Fixture(admin), evidenceBucketConfig())
			r.makeStream(t, nil)
			r.startLoop(t, r.store, RevisionLoopConfig{Revisions: userJS, Send: true, Clock: fake})
			o := capturedRunAt(t, "queued")
			head := evidenceHead(o)
			observeEvidence(t, r.store, o)
			if row.reason == failNoGrant {
				testwait.Eventually(t, "the server to refuse the stream's info", func() bool { return errors.Is(user.LastError(), natsgo.ErrPermissionViolation) })
				fake.AwaitArmedAt(t, "the send's wait for the stream's info", fake.Now().Add(RevisionPublishWait))
				fake.Advance(RevisionPublishWait)
			}
			failed := assertOwedAfterAFailure(t, r, head, row.reason)
			if state := r.publishing(t); state.RefusingSince.IsZero() || !state.EligibleFrom.IsZero() {
				t.Fatalf("the publishing state is %+v, want it refusing revisions and no eligibility boundary", state)
			}
			if seq := r.streamLastSeq(t); seq != 0 {
				t.Fatalf("the stream stored up to %d, want no revision published while it had no consumer", seq)
			}
			if row.reason == failNoGrant {
				return
			}
			probe := fake.Now().Add(revisionProbeEvery)
			durable := r.durable(t)
			fake.AwaitArmedAt(t, "the failed send's wait", fake.Now().Add(revisionRetry.Wait(0)))
			fake.Advance(revisionRetry.Wait(0))
			fake.AwaitArmedAt(t, "the minute's probe", probe)
			fake.Set(probe)
			got := r.receive(t, durable, 1)[0]
			if got.revision.Seq != failed.seq || !bytes.Equal(got.Data, failed.text) {
				t.Fatalf("the durable took %d, want the owed revision %d with its first text", got.revision.Seq, failed.seq)
			}
			r.awaitSnapshot(t, head, "the revision marked", func(snap headSnapshot) bool { return len(snap.owed()) == 0 && snap.acked() == failed.seq })
		})
	}
}

// failedRevision is the revision a failed send left owed: its sequence and its text.
type failedRevision struct {
	seq  uint64
	text []byte
}

// assertOwedAfterAFailure waits for head's send to have failed for reason, and fails unless the
// revision stays owed, frozen, with its failure counted and logged.
func assertOwedAfterAFailure(t *testing.T, r *revisionRig, head cievidence.Head, reason string) failedRevision {
	t.Helper()
	snap := r.awaitSnapshot(t, head, "the failed send recorded", func(snap headSnapshot) bool { return snap.sent.Failures >= 1 })
	owed := snap.owed()
	var counted failedCounts
	counted.add(reason)
	if snap.sent.Failure != reason || len(owed) != 1 || snap.sending() == nil || *snap.sending() != owed[0].owedRange || snap.sent.Ledger.Failed != counted {
		t.Fatalf("the failed send left %+v owing %+v, want its revision owed and one failure %q counted", snap.sent, owed, reason)
	}
	text, err := snap.text(owed[0])
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, line := range loggedLines(r.logs, "ci revision send failed") {
		found = found || line["reason"] == reason && line["sha"] == head.SHA
	}
	if !found {
		t.Fatalf("no line logs the failed send's reason %q:\n%s", reason, r.logs.String())
	}
	return failedRevision{owed[0].Seq, text}
}

// lateArm holds the loop's arm of a failed send's wait (its sendDoneHook, hold) until the row waits
// for that arm (awaitArmed), as a loaded machine may schedule it: a row that moves the fake before
// it waits for the arm then leaves the wait unarmed, and the revision unsent, on every run, not only
// on the rare run whose loop runs late.
type lateArm struct {
	fake     *clocktest.Fake
	released chan struct{}
	once     sync.Once
}

func newLateArm(fake *clocktest.Fake) *lateArm {
	return &lateArm{fake: fake, released: make(chan struct{})}
}

func (l *lateArm) hold(ctx context.Context, _ cievidence.Head, _ int, wait time.Duration) {
	if wait > 0 {
		select {
		case <-l.released:
		case <-ctx.Done():
		}
	}
}

func (l *lateArm) awaitArmed(t *testing.T, what string, at time.Time) {
	t.Helper()
	l.once.Do(func() { close(l.released) })
	l.fake.AwaitArmedAt(t, what, at)
}

// The revision loop and the store make no stream and no bucket: a loop sending while no revisions
// stream exists leaves the account's streams as they were, its revision owed; a loop that does not
// send starts no send and takes no lease though its index holds a head that owes; and a store with no
// evidence bucket starts no loop.
func TestTheRevisionLoopMakesNoStream(t *testing.T) {
	fake := standingFake()
	r := newRevisionRig(t, evidenceBucketConfig())
	streams := func() []string {
		var names []string
		lister := r.js.StreamNames(t.Context())
		for name := range lister.Name() {
			names = append(names, name)
		}
		if err := lister.Err(); err != nil {
			t.Fatal(err)
		}
		slices.Sort(names)
		return names
	}
	before := streams()
	_, stop := r.startLoop(t, r.store, RevisionLoopConfig{Revisions: r.js, Send: true, Clock: fake})
	o := capturedRunAt(t, "queued")
	head := evidenceHead(o)
	observeEvidence(t, r.store, o)
	assertOwedAfterAFailure(t, r, head, failNoStream)
	stop()
	if after := streams(); !slices.Equal(after, before) {
		t.Fatalf("the account's streams went from %v to %v", before, after)
	}

	r.makeStream(t, nil)
	other := capturedRunAt(t, "queued")
	other.SHA = "0123456789abcdef0123456789abcdef01234567"
	quiet, _ := r.startLoop(t, r.reopen(t), RevisionLoopConfig{})
	observeEvidence(t, r.store, other)
	testwait.Eventually(t, "the quiet loop's index to hold the head", func() bool {
		quiet.mu.Lock()
		defer quiet.mu.Unlock()
		return quiet.rows[indexKey(evidenceHead(other))] != nil
	})
	quiet.mu.Lock()
	leased, sending := quiet.leased, len(quiet.sending)
	quiet.mu.Unlock()
	if leased || sending != 0 || r.snapshot(t, evidenceHead(other)).sentAt != 0 || r.streamLastSeq(t) != 0 {
		t.Fatalf("a loop that does not send took the lease (%t) or sent (%d in flight)", leased, sending)
	}

	conn, closeConn := connectNATS(t)
	t.Cleanup(closeConn)
	if _, err := StartRevisionLoop(t.Context(), openStore(t, conn), RevisionLoopConfig{Revisions: r.js, Send: true}); err == nil {
		t.Fatal("a store with no evidence bucket started a revision loop")
	}
}

// A failed revision delays no settlement: while every send fails, the summary loop settles the head
// whose change the revision carries.
func TestAFailedRevisionDelaysNoSettlement(t *testing.T) {
	r := newRevisionRig(t, evidenceBucketConfig())
	r.startLoop(t, r.store, RevisionLoopConfig{Revisions: r.js, Send: true, Clock: standingFake()})
	ctx, cancel := context.WithCancel(context.Background())
	pub := &recPub{}
	done := StartSummaryLoop(ctx, r.store, pub, 50*time.Millisecond, 20*time.Millisecond, metrics.New().NewGauge("held", ""), logging.New("test"))
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the summary loop to stop", done)
	})
	o := capturedRunAt(t, "completed")
	observeEvidence(t, r.store, o)
	assertOwedAfterAFailure(t, r, evidenceHead(o), failNoStream)
	testwait.Eventually(t, "the settlement of the head whose revision fails", func() bool { return pub.count() == 1 })
	if len(r.snapshot(t, evidenceHead(o)).owed()) != 1 {
		t.Fatal("the failed revision is no longer owed")
	}
}

// The wait after a failed send of one revision starts at a second and doubles after each failure,
// to five minutes and no more, on the loop's own clock.
func TestTheWaitOfARevisionGrowsTo5Minutes(t *testing.T) {
	fake := standingFake()
	r := newRevisionRig(t, evidenceBucketConfig())
	r.fillStream(t)
	r.startLoop(t, r.store, RevisionLoopConfig{Revisions: r.js, Send: true, Clock: fake})
	o := capturedRunAt(t, "queued")
	head := evidenceHead(o)
	observeEvidence(t, r.store, o)
	waits := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second,
		64 * time.Second, 128 * time.Second, 256 * time.Second, 5 * time.Minute, 5 * time.Minute}
	for i, wait := range waits {
		failures := uint32(i + 1)
		r.awaitSnapshot(t, head, "the failed send", func(snap headSnapshot) bool { return snap.sent.Failures == failures })
		fake.AwaitArmedAt(t, "the wait after the failure", fake.Now().Add(wait))
		fake.Advance(wait)
	}
	r.awaitSnapshot(t, head, "the last failed send", func(snap headSnapshot) bool { return snap.sent.Failures == uint32(len(waits)+1) })
}

// The eligibility boundary the publishing state keeps survives each restart in one accepting period:
// it is set at the stream's first acknowledgement after it refused every revision, kept by every
// later acknowledgement of every process started again with the setting unchanged, and moved only by
// the first acknowledgement after the stream refused again. What turning the setting on and one
// head's activation do to it, TestActivationIsPerHeadWithinThePublishingEpoch holds. The hourly
// line's ages (D11, R4): a revision owed while the setting is off is aged from its first change, and
// not eligible; once the setting is on, a line with no eligibility boundary is incomplete; after
// another head's acknowledgement begins the accepting period, the oldest owed age still runs from the
// first change, the eligibility age from that boundary, and restarts in the period reset neither.
func TestPublicationEligibilitySurvivesRestart(t *testing.T) {
	fake := standingFake()
	r := newRevisionRig(t, evidenceBucketConfig())
	state := func() publishingState {
		t.Helper()
		entry, err := r.handle.GetFromLeader(testwait.Context(t), publishingKey)
		if err != nil {
			t.Fatalf("read the publishing state: %v", err)
		}
		var state publishingState
		if err := json.Unmarshal(entry.Value(), &state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	_, stop := r.startLoop(t, r.store, RevisionLoopConfig{Revisions: r.js, Send: true, Clock: fake})
	o := capturedRunAt(t, "queued")
	head := evidenceHead(o)
	observeEvidence(t, r.store, o)
	assertOwedAfterAFailure(t, r, head, failNoStream)
	if refusing := state(); refusing.RefusingSince.IsZero() || !refusing.EligibleFrom.IsZero() {
		t.Fatalf("the refusal left the publishing state %+v", refusing)
	}
	r.makeStream(t, nil)
	durable := r.durable(t)
	fake.Advance(revisionProbeEvery)
	r.receive(t, durable, 1)
	accepted := fake.Now()
	testwait.Until(t, "the eligibility boundary", func() (bool, bool) { return true, state().EligibleFrom.Equal(accepted) })
	stop()

	for i, status := range []string{"in_progress", "completed"} {
		fake.Advance(time.Hour)
		_, stop := r.startLoop(t, r.reopen(t), RevisionLoopConfig{Revisions: r.js, Send: true, Clock: fake})
		observeEvidence(t, r.store, capturedRunAt(t, status))
		r.receive(t, durable, 1)
		r.awaitSnapshot(t, head, "the revision marked", func(snap headSnapshot) bool { return len(snap.owed()) == 0 })
		if kept := state(); !kept.EligibleFrom.Equal(accepted) || !kept.RefusingSince.IsZero() {
			t.Fatalf("restart %d moved the publishing state to %+v, want eligible from %s", i+1, kept, accepted)
		}
		stop()
	}

	if err := r.js.DeleteStream(t.Context(), cievidence.RevisionsStream); err != nil {
		t.Fatal(err)
	}
	r.startLoop(t, r.reopen(t), RevisionLoopConfig{Revisions: r.js, Send: true, Clock: fake})
	other := capturedRunAt(t, "queued")
	other.CheckRunID++
	observeEvidence(t, r.store, other)
	testwait.Until(t, "the refusal recorded", func() (bool, bool) { return true, !state().RefusingSince.IsZero() })
	if refused := state(); !refused.EligibleFrom.Equal(accepted) {
		t.Fatalf("the refusal moved the boundary: %+v", refused)
	}
	r.makeStream(t, nil)
	durable = r.durable(t)
	fake.Advance(revisionProbeEvery)
	r.receive(t, durable, 1)
	recovered := fake.Now()
	testwait.Until(t, "the boundary of the new accepting period", func() (bool, bool) {
		return true, state().EligibleFrom.Equal(recovered) && state().RefusingSince.IsZero()
	})
	if !recovered.After(accepted) {
		t.Fatal("the new accepting period does not begin after the first")
	}

	t.Run("the hourly line's ages", func(t *testing.T) {
		// The row moves its clock 25 minutes: it starts where that ends no hour.
		start := time.Now()
		if next := start.Truncate(time.Hour).Add(time.Hour); next.Sub(start) < 30*time.Minute {
			start = next.Add(time.Minute)
		}
		fake := clocktest.New(start)
		r := newRevisionRig(t, evidenceBucketConfig(), WithClock(stampsOn(t, fake)))
		o, other := capturedRunAt(t, "queued"), runOn(t, shaA, 0)
		lastLine := func(loop *RevisionLoop) map[string]any {
			t.Helper()
			var last map[string]any
			for _, line := range loggedLines(r.logs, "ci revisions hour") {
				if line["process"] == loop.holder && line["repo"] == repoOf(o) {
					last = line
				}
			}
			if last == nil {
				t.Fatalf("the process %s logged no hourly line of %s:\n%s", loop.holder, repoOf(o), r.logs.String())
			}
			return last
		}
		process := func(send bool) (*RevisionLoop, func()) {
			store := r.reopen(t, WithClock(stampsOn(t, fake)))
			store.sweepHook = func() bool { return false }
			holdHeadSends(store, evidenceHead(o))
			loop, stop := r.startLoop(t, store, RevisionLoopConfig{Revisions: r.js, Send: send, Clock: fake})
			testwait.Until(t, "the process's accounting to count", func() (bool, bool) {
				loop.mu.Lock()
				defer loop.mu.Unlock()
				return true, loop.acct.counting && loop.acct.startCut != 0
			})
			return loop, stop
		}

		off, stop := process(false)
		observeEvidence(t, r.store, o)
		owedAt := fake.Now()
		fake.Advance(10 * time.Minute)
		stop()
		if line := lastLine(off); num(line, "oldest_owed_seconds") != 600 || num(line, "oldest_eligible_seconds") != 0 || line["eligible_from"] != "" {
			t.Fatalf("the line while off is %v, want the debt aged 600 s from its first change and not eligible", line)
		}

		r.makeStream(t, nil)
		durable := r.durable(t)
		first, stop := process(true)
		first.endSegment(testwait.Context(t))
		if line := lastLine(first); line["complete"] != false || !slices.Contains(line["incomplete"].([]any), any("eligibility boundary unknown")) {
			t.Fatalf("the line with the setting on and no eligibility boundary is %v, want it incomplete", line)
		}
		observeEvidence(t, r.store, other)
		r.receive(t, durable, 1)
		eligible := testwait.Until(t, "the eligibility boundary", func() (time.Time, bool) {
			from := r.publishing(t).EligibleFrom
			return from, !from.IsZero()
		})
		if !eligible.After(owedAt) {
			t.Fatalf("the accepting period began at %s, before the debt at %s: the row would not tell the ages apart", eligible, owedAt)
		}
		r.awaitSnapshot(t, evidenceHead(other), "the other head's revision marked", func(snap headSnapshot) bool { return len(snap.owed()) == 0 })
		for i, process := range []func() (*RevisionLoop, func()){func() (*RevisionLoop, func()) { return first, stop }, func() (*RevisionLoop, func()) { return process(true) }} {
			loop, stop := process()
			fake.Advance(5 * time.Minute)
			stop()
			line := lastLine(loop)
			now := owedAt.Add(time.Duration(15+5*i) * time.Minute)
			if num(line, "oldest_owed_seconds") != int64(now.Sub(owedAt)/time.Second) || num(line, "oldest_eligible_seconds") != int64(now.Sub(eligible)/time.Second) ||
				line["eligible_from"] != eligible.UTC().Format(time.RFC3339Nano) {
				t.Fatalf("the line of process %d is %v, want the debt aged %v from its first change and eligible %v from %s", i+1, line, now.Sub(owedAt), now.Sub(eligible), eligible)
			}
		}
	})
}

// A bucket deleted and made again under a running loop holds no publishing state, and a head writer
// that reads none decides as if the setting were off. The loop records its setting in the new bucket
// once its watch begins to read it, as its start does, in a new epoch with no eligibility boundary:
// the next change is stamped with the setting on in that epoch, its revision is published and
// activates the head in it, its acknowledgement sets the boundary, and the hourly line says on, in
// that epoch, from that boundary.
func TestABucketMadeAgainUnderARunningLoopHoldsItsSettingAgain(t *testing.T) {
	r := newRevisionRig(t, evidenceBucketConfig())
	r.makeStream(t, nil)
	durable := r.durable(t)
	a := r.startAccounted(t, r.store, RevisionLoopConfig{Revisions: r.js, Send: true})
	o := capturedRunAt(t, "queued")
	head := evidenceHead(o)
	observeEvidence(t, r.store, o)
	r.receive(t, durable, 1)
	r.awaitSnapshot(t, head, "the first revision marked", func(snap headSnapshot) bool { return len(snap.owed()) == 0 })
	// No send may be in flight when the bucket goes. Its write to the stream being deleted can go
	// unanswered, and this store's waits end only at the test's give-up (openStore), where a
	// listener's end at headPublishWait: that send would hold the head until the test ends.
	testwait.Until(t, "the loop idle", func() (bool, bool) {
		a.loop.mu.Lock()
		defer a.loop.mu.Unlock()
		return true, len(a.loop.sending) == 0 && len(a.loop.retries) == 0 && len(a.loop.queued) == 0
	})
	before := r.publishing(t)
	a.loop.mu.Lock()
	reads := a.loop.read
	a.loop.mu.Unlock()
	if err := r.js.DeleteKeyValue(testwait.Context(t), cievidence.EvidenceBucketName); err != nil {
		t.Fatalf("delete the evidence bucket: %v", err)
	}
	if _, err := r.js.CreateKeyValue(testwait.Context(t), evidenceBucketConfig()); err != nil {
		t.Fatalf("make the evidence bucket again: %v", err)
	}
	testwait.Until(t, "the loop's read of the bucket made again", func() (bool, bool) {
		recreated := a.loop.watcher.Epoch() > 0
		a.loop.mu.Lock()
		defer a.loop.mu.Unlock()
		return true, recreated && a.loop.read > reads && a.loop.acct.counting
	})
	state, err := r.store.readPublishing(testwait.Context(t))
	if err != nil || state.Setting != settingOn || state.Epoch <= before.Epoch || !state.EligibleFrom.IsZero() {
		t.Fatalf("the bucket made again holds the publishing state %+v (%v), want the setting on in an epoch above %d, with no eligibility boundary", state, err, before.Epoch)
	}
	// The lease went with the old bucket, and the loop marks no acknowledgement until its next
	// renewal takes the lease again.
	a.fake.AwaitArmedAt(t, "the lease's renewal", a.fake.Now().Add(revisionLeaseRenew))
	a.fake.Advance(revisionLeaseRenew)
	testwait.Until(t, "the lease taken again in the bucket made again", func() (bool, bool) {
		entry, err := r.evidence.Get(testwait.Context(t), revisionLeaseKey)
		var lease revisionLease
		return true, err == nil && json.Unmarshal(entry.Value(), &lease) == nil && lease.Holder == a.loop.holder
	})

	observeEvidence(t, r.store, capturedRunAt(t, "in_progress"))
	changed := r.snapshot(t, head)
	if l := changed.source.Ledger; l.Setting != settingOn || l.Epoch != state.Epoch || l.Changes != 1 {
		t.Fatalf("the first change in the bucket made again is stamped %+v, want the setting on in epoch %d", l, state.Epoch)
	}
	if got := r.receive(t, durable, 1)[0].revision; got.Seq != changed.source.Seq || got.LowestSeq != changed.source.Seq {
		t.Fatalf("the loop published %d to %d, want the change's own revision %d", got.LowestSeq, got.Seq, changed.source.Seq)
	}
	marked := r.awaitSnapshot(t, head, "the revision marked", func(snap headSnapshot) bool { return len(snap.owed()) == 0 })
	if !marked.activated() || marked.sent.Activated != state.Epoch {
		t.Fatalf("the marked revision left %+v, want the head activated in epoch %d", marked.sent, state.Epoch)
	}
	eligible := testwait.Until(t, "the eligibility boundary in the bucket made again", func() (publishingState, bool) {
		state := r.publishing(t)
		return state, !state.EligibleFrom.IsZero()
	})
	testwait.Until(t, "the accounting to apply that boundary", func() (bool, bool) {
		a.loop.mu.Lock()
		defer a.loop.mu.Unlock()
		return true, a.loop.acct.publishing.EligibleFrom.Equal(eligible.EligibleFrom)
	})
	line := a.endHour(t)[repoOf(o)]
	if line["setting"] != settingOn || num(line, "epoch") != int64(state.Epoch) || line["eligible_from"] != eligible.EligibleFrom.UTC().Format(time.RFC3339Nano) ||
		line["complete"] != true || num(line, "changes") != 1 || published(line) != 1 {
		t.Fatalf("the hour after the bucket was made again is %v, want the setting on in epoch %d, eligible from %s, complete, with the one change published", line, state.Epoch, eligible.EligibleFrom)
	}
}

// The revisions stream keeps a message only for a consumer with interest in it, so a stream that no
// consumer reads acknowledges a revision and drops it. A send counts its acknowledgement only where
// the one stream it read before the publish, with a consumer, is the stream it reads after it, still
// with one. A stream made again with no consumer, a consumer made only after the publish, and a
// stream made again between that first read and the publish each leave the revision owed, its send
// failed for no stream and the stream refusing revisions. The last send reached the stream, which
// keeps a dropped message's id for its duplicate window and would take a send again inside it as a
// duplicate and store nothing, so that send waits the window out. Once Dispatch's durable is
// there, the next probe sends every revision the head owes, the kept one and the current one, and
// the durable takes both.
func TestARevisionCountsOnlyInAStreamWithAConsumer(t *testing.T) {
	const window = 3 * time.Second
	for _, row := range []struct {
		name string
		// remake has the test make the stream again, with no consumer, before the head's change.
		remake bool
		// before and after run around the publish of the head's change, the loop's second.
		before, after func(r *revisionRig, t *testing.T)
		// wait is how long the failed send waits on the loop's clock, and, where the send reached
		// the stream, on the wall clock for the stream to forget its message id.
		wait time.Duration
	}{
		{name: "a stream made again with no consumer", remake: true, wait: revisionRetry.Wait(0)},
		{name: "a consumer made just after the publish", remake: true, after: (*revisionRig).makeDurable, wait: revisionRetry.Wait(0)},
		{name: "a stream made again between the read and the publish", wait: window,
			before: func(r *revisionRig, t *testing.T) { r.remakeStream(t, window) }, after: (*revisionRig).makeDurable},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := standingFake()
			r := newRevisionRig(t, evidenceBucketConfig())
			r.makeStream(t, func(c *jetstream.StreamConfig) { c.Duplicates = window })
			durable := r.durable(t)
			handle := &revisionsHandle{JetStream: r.js}
			hook := func(run func(*revisionRig, *testing.T)) func(context.Context, int) error {
				return func(_ context.Context, n int) error {
					if n == 2 && run != nil {
						run(r, t)
					}
					return nil
				}
			}
			handle.set(hook(row.before), hook(row.after))
			r.startLoop(t, r.store, RevisionLoopConfig{Revisions: handle, Send: true, Clock: fake})
			o := capturedRunAt(t, "queued")
			head := evidenceHead(o)
			observeEvidence(t, r.store, o)
			r.receive(t, durable, 1)
			r.awaitSnapshot(t, head, "the first revision marked", func(snap headSnapshot) bool { return len(snap.owed()) == 0 })
			if row.remake {
				r.remakeStream(t, window)
			}
			probe := fake.Now().Add(revisionProbeEvery)
			observeEvidence(t, r.store, capturedRunAt(t, "in_progress"))
			sent := r.awaitSnapshot(t, head, "the change's send to end", func(snap headSnapshot) bool { return snap.sent.Failures > 0 || len(snap.owed()) == 0 })
			if owed := sent.owed(); len(owed) != 1 || sent.sent.Failure != failNoStream || sent.acked() == owed[0].Seq {
				t.Fatalf("the send left %+v owing %+v, want its revision owed and its send failed for %q: no consumer took it", sent.sent, owed, failNoStream)
			}
			if state := r.publishing(t); state.RefusingSince.IsZero() {
				t.Fatalf("the publishing state is %+v, want it refusing revisions while no consumer reads the stream", state)
			}
			fake.AwaitArmedAt(t, "the failed send's wait", fake.Now().Add(row.wait))
			observeEvidence(t, r.store, capturedRunAt(t, "completed"))
			owes := r.awaitSnapshot(t, head, "the head owing its kept revision and the current one", func(snap headSnapshot) bool { return len(snap.owed()) == 2 })
			owing := owes.owed()
			durable = r.durable(t)
			testwait.Pause(2 * row.wait)
			fake.Advance(row.wait)
			fake.AwaitArmedAt(t, "the minute's probe", probe)
			fake.Set(probe)
			got := r.receive(t, durable, 2)
			if got[0].revision.Seq != owing[0].Seq || got[1].revision.Seq != owing[1].Seq {
				t.Fatalf("the durable took %d then %d, want the owed %d then %d", got[0].revision.Seq, got[1].revision.Seq, owing[0].Seq, owing[1].Seq)
			}
			r.awaitSnapshot(t, head, "every owed revision marked", func(snap headSnapshot) bool { return len(snap.owed()) == 0 })
		})
	}
}
