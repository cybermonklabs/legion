//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsversion"
)

// sendingWitnessCase is a serving replica whose follower of the copies is parked, so each read of
// ENVOY_CONTROL's pass subject is a witness attempt's or the test's own, and its pinned client.
type sendingWitnessCase struct {
	r      *rig
	a      *replica
	pinned *bus.Client
}

func newSendingWitnessCase(t *testing.T) *sendingWitnessCase {
	t.Helper()
	r := newRig(t, rigConfig{})
	h := catchup.Hooks{}
	parked := parkFollower(t, &h)
	a := r.start("witness", 0, replicaConfig{hooks: h})
	parked()
	pinned, err := catchup.PinnedForTest(a.service)
	if err != nil {
		t.Fatal(err)
	}
	return &sendingWitnessCase{r: r, a: a, pinned: pinned}
}

func (w *sendingWitnessCase) attempt(t *testing.T) error {
	t.Helper()
	return catchup.WitnessSendingAttemptForTest(testnats.Context(t), w.a.service, id.New(), 1)
}

func witnessStore(write bus.StoredWrite) bool { return write.Subject == native.CatchupWitnessSubject }

// requireWitnessWrite fails t unless write is a witness stored into ENVOY_CONTROL that expects
// pass as the last sequence of ENVOY_CONTROL's pass subject, under a publication id, with no
// Nats-TTL. It may run on a replica's goroutine, so it does not stop the test.
func requireWitnessWrite(t *testing.T, write bus.StoredWrite, pass uint64) {
	t.Helper()
	if write.Stream != native.ControlStream || write.Subject != native.CatchupWitnessSubject ||
		!slices.Equal(write.Header[jetstream.ExpectedLastSubjSeqSubjHeader], []string{native.ControlPassSubject}) ||
		!slices.Equal(write.Header[jetstream.ExpectedLastSubjSeqHeader], []string{strconv.FormatUint(pass, 10)}) ||
		len(write.Header[jetstream.MsgIDHeader]) != 1 || write.Header[jetstream.MsgIDHeader][0] == "" {
		t.Errorf("witness write %+v, want one into %s expecting %d as the last sequence of %s under a publication id", write, native.ControlStream, pass, native.ControlPassSubject)
	}
	if _, ttl := write.Header[jetstream.MsgTTLHeader]; ttl {
		t.Errorf("witness write %+v carries %s", write, jetstream.MsgTTLHeader)
	}
}

// requireWitnessBlocked fails t if replica a has a usable sending connection, serves, holds a
// rate slot, or holds an endpoint subscription on the rig's first member.
func requireWitnessBlocked(t *testing.T, r *rig, a *replica) {
	t.Helper()
	if catchup.ServingForTest(a.service) || catchup.SendingClientForTest(a.service) != nil {
		t.Fatal("a sending connection became usable without a witness the stream acknowledged")
	}
	if got := counter(t, a.service, catchup.SlotsHeldSeries); got != 0 {
		t.Fatalf("before its first witness the replica holds %d rate slots", got)
	}
	if got := catchupSubscriptions(t, r.cluster, 0); len(got) != 0 {
		t.Fatalf("before its first witness the replica holds the endpoint subscriptions %v", got)
	}
}

// refusingHubGate is a hub seam that passes until refuse is set, and from then on refuses each gate
// it makes over the replica's connections; a sending dial's own gate passes.
func refusingHubGate(t *testing.T, refuse *atomic.Bool) bus.HubGateMaker {
	return func(service natsversion.Service, clients ...*bus.Client) *bus.HubGate {
		rule := natsversion.HubRule{}
		if refuse.Load() && len(clients) > 1 {
			rule = natsversion.HubRule{General: true, Patched: []natsversion.HubBuild{{Version: "0.0.0", GitCommit: "refused"}}}
		}
		return bus.NewHubGateForTest(t, service, rule, clients...)
	}
}

// awaitHubRefusal waits until a's readiness shows its hub check refusing, as it does once a
// connection event makes the check read again under a refusing seam.
func awaitHubRefusal(t *testing.T, a *replica) {
	t.Helper()
	testwait.Until(t, "the hub check to refuse once the answering connection reconnects", func() (int, bool) {
		recorder := httptest.NewRecorder()
		a.service.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		return recorder.Code, recorder.Code == http.StatusServiceUnavailable
	})
}

// refuseHub has the hub check of a, whose gates refusingHubGate(t, refuse) makes, refuse, at a
// reconnect of its answering connection, and returns once it does.
func refuseHub(t *testing.T, a *replica, refuse *atomic.Bool) {
	t.Helper()
	a.requireProxies(t)
	refuse.Store(true)
	a.answer.Cut()
	a.answer.Restore()
	testwait.Until(t, "the hub check to refuse at the answering connection's reconnect", func() (bool, bool) {
		holds := catchup.HubCheckHoldsForTest(a.service)
		return holds, !holds
	})
}

// passHub has the hub check of a, which refuses (refuseHub), pass at another reconnect.
func passHub(t *testing.T, a *replica, refuse *atomic.Bool) {
	t.Helper()
	a.requireProxies(t)
	refuse.Store(false)
	a.answer.Cut()
	a.answer.Restore()
	testwait.Until(t, "the hub check to pass at the answering connection's next reconnect", func() (bool, bool) {
		holds := catchup.HubCheckHoldsForTest(a.service)
		return holds, holds
	})
}

// A witness attempt that runs while the replica's hub check refuses stores no witness: it asks the
// hub check, beside the record form, before its publish, so an attempt of a dial that the check
// passed before it came to refuse, a retry among them, stores nothing while it refuses. The hub
// seam refuses the replica's connections once the answering connection reconnects, and readiness
// shows the refusal before the attempt.
func TestAWitnessAttemptStoresNothingWhileTheHubCheckRefuses(t *testing.T) {
	var refuse atomic.Bool
	r := newRig(t, rigConfig{})
	h := catchup.Hooks{}
	parked := parkFollower(t, &h)
	a := r.start("witness", 0, replicaConfig{hooks: h, hubGate: refusingHubGate(t, &refuse)})
	parked()
	refuse.Store(true)
	a.answer.Cut()
	a.answer.Restore()
	awaitHubRefusal(t, a)
	witnesses := lastSequenceOn(t, r, native.CatchupWitnessSubject)
	if err := catchup.WitnessSendingAttemptForTest(testnats.Context(t), a.service, id.New(), 1); err == nil {
		t.Error("a witness attempt while the hub check refuses answered nil, as for a stored witness")
	}
	if after := lastSequenceOn(t, r, native.CatchupWitnessSubject); after != witnesses {
		t.Fatalf("a witness attempt while the hub check refuses stored a witness at %d, after the one at %d", after, witnesses)
	}
}

// A witness attempt whose hub check reads the replica's servers again, and whose replica meanwhile
// reads a confirmation record it cannot take, stores no witness: the record form is asked after the
// check, which can wait for a connection. The hub seam fails the form as the check makes its gate,
// and the gate then passes.
func TestAWitnessIsNotStoredWhereTheRecordFormFailsDuringItsHubCheck(t *testing.T) {
	var fails atomic.Bool
	var a *replica
	gate := func(service natsversion.Service, clients ...*bus.Client) *bus.HubGate {
		if fails.CompareAndSwap(true, false) {
			catchup.FailRecordFormForTest(a.service)
		}
		return bus.NewHubGateForTest(t, service, natsversion.HubRule{}, clients...)
	}
	r := newRig(t, rigConfig{})
	h := catchup.Hooks{}
	parked := parkFollower(t, &h)
	a = r.start("witness", 0, replicaConfig{hooks: h, hubGate: gate})
	parked()
	witnesses := lastSequenceOn(t, r, native.CatchupWitnessSubject)
	catchup.ForgetHubVerdictForTest(a.service)
	fails.Store(true)
	if err := catchup.WitnessSendingAttemptForTest(testnats.Context(t), a.service, id.New(), 1); err == nil {
		t.Error("a witness attempt whose record form failed during its hub check answered nil, as for a stored witness")
	}
	if fails.Load() {
		t.Fatal("the attempt's hub check made no gate, so the record form did not fail during it")
	}
	if after := lastSequenceOn(t, r, native.CatchupWitnessSubject); after != witnesses {
		t.Fatalf("a witness attempt whose record form failed during its hub check stored a witness at %d, after the one at %d", after, witnesses)
	}
}

// A store waits for another store's hub check no longer than its own bound: while one check waits
// for a server's build, a second whose context ends answers the verdict in force at that end.
func TestAStoreWaitsForAnothersHubCheckOnlyWithinItsOwnBound(t *testing.T) {
	var holds atomic.Bool
	waits, release := make(chan struct{}), make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	gate := func(service natsversion.Service, clients ...*bus.Client) *bus.HubGate {
		if holds.CompareAndSwap(true, false) {
			close(waits)
			<-release
		}
		return bus.NewHubGateForTest(t, service, natsversion.HubRule{}, clients...)
	}
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{hubGate: gate})
	catchup.ForgetHubVerdictForTest(a.service)
	holds.Store(true)
	first := make(chan bool, 1)
	go func() { first <- catchup.MayStoreForTest(testnats.Context(t), a.service) }()
	testwait.Receive(t, "the first store's hub check to wait", waits)
	bounded, cancel := context.WithTimeout(testnats.Context(t), 100*time.Millisecond)
	defer cancel()
	second := make(chan bool, 1)
	go func() { second <- catchup.MayStoreForTest(bounded, a.service) }()
	select {
	case may := <-second:
		if !may {
			t.Error("a store whose bound ended while another's hub check waited was held, want the passing verdict in force")
		}
	case <-time.After(5 * time.Second):
		t.Error("a store bounded by 100 ms still waited after 5 s for another's hub check")
	}
	free()
	if !testwait.Receive(t, "the first store's hub check to end", first) {
		t.Error("the first store was held once its hub check passed")
	}
}

// staleWitnessCase is case (f)'s closing case: copies naming P public at revisions 1 and 2, then
// the closing copy naming P private at 3, and the message of the second copy, which a deposed
// leader or a stub answers in place of the newest.
type staleWitnessCase struct {
	*closingCase
	old, closing uint64
	stale        bus.SubjectMessage
	allow        atomic.Bool
	reads        atomic.Int64
}

func newStaleWitnessCase(t *testing.T) *staleWitnessCase {
	t.Helper()
	sc := &staleWitnessCase{closingCase: newClosingCase(t)}
	sc.pass(line(closingP, native.ProjectVisibilityPublic, 1))
	sc.old = sc.pass(line(closingP, native.ProjectVisibilityPublic, 2))
	stale, err := (&bus.Client{Conn: sc.r.operator}).MessageAt(testnats.Context(t), native.ControlStream, sc.old)
	if err != nil {
		t.Fatal(err)
	}
	sc.stale = stale
	sc.closing = sc.pass(line(closingP, native.ProjectVisibilityPrivate, 3))
	return sc
}

// answer answers each read of the newest message of ENVOY_CONTROL's pass subject with the stale
// copy until allow, and every other read from the leader.
func (sc *staleWitnessCase) answer(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
	if read.Stream == native.ControlStream && read.Subject == native.ControlPassSubject && read.Seq == 0 && !sc.allow.Load() {
		sc.reads.Add(1)
		return sc.stale, nil
	}
	return leader()
}

// Case (f)'s deposed-leader, unapplied and duplicate runs. In each run the replica's read of
// ENVOY_CONTROL's pass subject on its pinned connection is answered with copy p below the closing
// copy c. In the deposed-leader and the unapplied runs the replica has applied nothing above p: its
// witness expecting p is refused, the connection stays unusable, and the attempt reads again. In
// the duplicate run the store is answered as a duplicate, which counts for nothing. Once the leader
// answers, the witness lands at c and N's read sends nothing of P.
func TestAWitnessFromAStaleReadSendsNothing(t *testing.T) {
	for _, row := range []string{"deposed leader", "below an unapplied closing copy", "duplicate acknowledgement"} {
		t.Run(row, func(t *testing.T) {
			sc := newStaleWitnessCase(t)
			var writes atomic.Int64
			h := catchup.Hooks{}
			parkFollower(t, &h)
			h.ClientDialed = func(client *bus.Client) {
				if !strings.HasSuffix(client.Connection().Opts.Name, "-pinned") {
					return
				}
				client.AnswerStreamReadsForTest(sc.answer)
				client.AnswerStoresForTest(func(write bus.StoredWrite, store func() (bus.StoredAck, error)) (bus.StoredAck, error) {
					if witnessStore(write) && !sc.allow.Load() {
						writes.Add(1)
						requireWitnessWrite(t, write, sc.old)
						if row == "duplicate acknowledgement" {
							return bus.StoredAck{Sequence: sc.closing, Duplicate: true}, nil
						}
					}
					return store()
				})
			}
			a := sc.r.launch("stale", 0, replicaConfig{hooks: h})
			testwait.Until(t, "two witness attempts from the stale read, or a usable connection", func() (int64, bool) {
				n := sc.reads.Load()
				return n, n >= 2 || catchup.ServingForTest(a.service)
			})
			requireWitnessBlocked(t, sc.r, a)
			if writes.Load() == 0 {
				t.Fatal("the stale read made no witness attempt")
			}
			sc.allow.Store(true)
			awaitServing(t, sc.r, a)
			sc.completes("after the witness of the closing copy, N's read", sc.n, sc.a)
		})
	}
}

// Case (f)'s applied run: the replica's read of ENVOY_CONTROL's pass subject on its pinned
// connection is answered with copy p below the closing copy c, which the replica has applied, and
// the read below it stops the attempt with no witness write. Once the leader answers, the witness
// lands at c and N's read sends nothing of P.
func TestAStaleReadBelowTheAppliedClosingCopyWitnessesNothing(t *testing.T) {
	sc := newStaleWitnessCase(t)
	h := catchup.Hooks{}
	parked := parkFollower(t, &h)
	a := sc.r.start("applied", 0, replicaConfig{hooks: h})
	parked()
	requireApplied(t, a, sc.r.writer.ControlIdentity(), sc.closing)
	pinned, err := catchup.PinnedForTest(a.service)
	if err != nil {
		t.Fatal(err)
	}
	var writes atomic.Int64
	pinned.AnswerStreamReadsForTest(sc.answer)
	pinned.AnswerStoresForTest(func(write bus.StoredWrite, store func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		if witnessStore(write) && !sc.allow.Load() {
			writes.Add(1)
		}
		return store()
	})
	if err := catchup.WitnessSendingAttemptForTest(testnats.Context(t), a.service, id.New(), 1); err == nil {
		t.Fatal("a read below the applied closing copy witnessed")
	}
	if n := writes.Load(); n != 0 {
		t.Fatalf("a read below the applied closing copy stored %d witnesses, want none", n)
	}
	if got := catchup.AppliedForTest(a.service); got.Seq != sc.closing {
		t.Fatalf("after the stale read the applied copy is %d, want the closing copy %d", got.Seq, sc.closing)
	}
	sc.allow.Store(true)
	if err := catchup.WitnessSendingAttemptForTest(testnats.Context(t), a.service, id.New(), 2); err != nil {
		t.Fatalf("the witness once the leader answers: %v", err)
	}
	sc.completes("after the witness of the closing copy, N's read", sc.n, sc.a)
}

// Case (f)'s unacknowledged run: the replica's read of ENVOY_CONTROL's pass subject on its pinned
// connection is answered with copy p below the closing copy c, and the pinned connection's proxy
// holds the witness's publish, so no acknowledgement comes within the attempt's bound, and the
// lease outlives the run. Once the leader answers, the witness lands at c and N's read sends
// nothing of P.
func TestAnUnacknowledgedWitnessFromAStaleReadSendsNothing(t *testing.T) {
	const life = time.Minute
	sc := newStaleWitnessCase(t)
	sc.r.cluster.Callout().SetSendingLife(life)
	h := catchup.Hooks{SendingLife: life}
	parkFollower(t, &h)
	h.ClientDialed = func(client *bus.Client) {
		if strings.HasSuffix(client.Connection().Opts.Name, "-pinned") {
			client.AnswerStreamReadsForTest(sc.answer)
		}
	}
	a := sc.r.made("unacknowledged", 0, replicaConfig{hooks: h})
	withheld := a.pinned.Withhold(native.CatchupWitnessSubject, "")
	t.Cleanup(withheld.Release)
	if err := a.service.Start(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the witness's publish to be held at the pinned connection's proxy", withheld.Held())
	testwait.Until(t, "a fresh read after the unacknowledged witness, or a usable connection", func() (int64, bool) {
		n := sc.reads.Load()
		return n, n >= 2 || catchup.ServingForTest(a.service)
	})
	requireWitnessBlocked(t, sc.r, a)
	if n := counter(t, a.service, catchup.LeaseEventsSeries+`{event="witness_refused"}`); n == 0 {
		t.Error("the unacknowledged witness counted no witness_refused")
	}
	sc.allow.Store(true)
	withheld.Drop()
	awaitServing(t, sc.r, a)
	sc.completes("after the witness of the closing copy, N's read", sc.n, sc.a)
}

// witnessRun records each witness the replica of wc stores on its pinned connection.
type witnessRun struct {
	wc     *walkCase
	writes recorder[bus.StoredWrite]
}

type witnessStartStep struct{ on atomic.Bool }

func (s *witnessStartStep) StepOn(context.Context) (bool, string) {
	return s.on.Load(), "waiting to run the witness protocol directly"
}

func newWitnessRun(t *testing.T) *witnessRun {
	t.Helper()
	r := newRig(t, rigConfig{})
	r.writer.PassCopy(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPublic, 10)}})
	wc := &walkCase{t: t, r: r, identity: r.writer.ControlIdentity()}
	wc.k = r.writer.PassCopy(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPrivate, 20)}})
	hooks := catchup.Hooks{}
	parked := parkFollower(t, &hooks)
	wc.a = r.launch("race-witness", 0, replicaConfig{hooks: hooks, step: &witnessStartStep{}})
	parked()
	run := &witnessRun{wc: wc}
	pinned, err := catchup.PinnedForTest(run.wc.a.service)
	if err != nil {
		t.Fatal(err)
	}
	pinned.AnswerStoresForTest(func(write bus.StoredWrite, store func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		if witnessStore(write) {
			run.writes.add(write)
		}
		return store()
	})
	return run
}

// lands fails t unless one witness attempt stores one witness expecting newest and leaves the
// copy at applied as the replica's applied copy.
func (run *witnessRun) lands(t *testing.T, what string, newest, applied uint64) {
	t.Helper()
	before := len(run.writes.all())
	if err := catchup.WitnessSendingAttemptForTest(testnats.Context(t), run.wc.a.service, id.New(), 1); err != nil {
		t.Fatalf("%s: the witness attempt answered %v, want it acknowledged", what, err)
	}
	writes := run.writes.all()[before:]
	if len(writes) != 1 {
		t.Fatalf("%s: the attempt stored %d witnesses, want one", what, len(writes))
	}
	requireWitnessWrite(t, writes[0], newest)
	if got := catchup.AppliedForTest(run.wc.a.service); got.Seq != applied {
		t.Fatalf("%s: after the witness the applied copy is %d, want %d", what, got.Seq, applied)
	}
}

// Case (r)'s witness half, on the two runs of TestTheWalkOfTheCopiesPassesOverARaceWrite. A
// witness after each read expects the newest message of the pass subject, a validation record's
// sequence while one is the newest, and lands, and the copy it resolves to is applied.
func TestTheWitnessLandsAcrossARaceWrite(t *testing.T) {
	t.Run("a deposed contender's validation record between two copies", func(t *testing.T) {
		run := newWitnessRun(t)
		wc := run.wc
		next := wc.copyNaming(wc.k, 30)
		run.lands(t, "the witness after the read before the validation record lands", next, next)
		validation := wc.r.writer.ValidationRecord(native.ControlPassSubject, next)
		run.lands(t, "the witness after the read after the validation record lands", validation, next)
		after := wc.copyNaming(next, 40)
		run.lands(t, "the witness after the read after copy k+2", after, after)
	})
	t.Run("a fork before the owner's first copy of a term", func(t *testing.T) {
		run := newWitnessRun(t)
		wc := run.wc
		run.lands(t, "the witness after the read before the term", wc.k, wc.k)
		term := wc.r.writer.ValidationRecord(native.ControlPassSubject, wc.k)
		run.lands(t, "the witness after the owner's validation record", term, wc.k)
		deposed := wc.r.writer.ValidationRecord(native.ControlPassSubject, term)
		run.lands(t, "the witness after the deposed contender's validation record", deposed, wc.k)
		first := wc.copyNaming(term, 30)
		run.lands(t, "the witness after the owner's first copy of the term", first, first)
	})
}

// Case (j)'s copy whose chain fields name ENVOY_NOTIFICATIONS's sequences, as the newest message of
// ENVOY_CONTROL's pass subject: the walk resolves it to no copy, so every attempt stops and no
// witness is stored.
func TestNoWitnessLandsOnACopyThatTheWalkRefuses(t *testing.T) {
	w := newSendingWitnessCase(t)
	body, _ := notificationsChainedCopy(t)
	if _, err := w.r.js.Publish(testnats.Context(t), native.ControlPassSubject, body); err != nil {
		t.Fatal(err)
	}
	var writes atomic.Int64
	w.pinned.AnswerStoresForTest(func(write bus.StoredWrite, store func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		if witnessStore(write) {
			writes.Add(1)
		}
		return store()
	})
	for attempt := uint64(1); attempt <= 2; attempt++ {
		if err := catchup.WitnessSendingAttemptForTest(testnats.Context(t), w.a.service, id.New(), attempt); err == nil {
			t.Fatalf("attempt %d witnessed a copy that does not decode", attempt)
		}
	}
	if n := writes.Load(); n != 0 {
		t.Fatalf("the attempts stored %d witnesses over a copy the walk refuses, want none", n)
	}
}

// Case (h)'s reuse run on ENVOY_CONTROL: between the replica's read of copy p and its witness, an
// in-place restore of ENVOY_CONTROL from a snapshot taken before p, with its recovery record, and a
// new copy that reuses p's sequence. The witness commits under the new identity, the identity read
// after its acknowledgement differs, and the attempt applies nothing; the next attempt reads again
// and applies the new identity's copy.
func TestARestoreBetweenTheReadAndTheWitnessStartsTheAttemptAgain(t *testing.T) {
	w := newSendingWitnessCase(t)
	archive := controlArchive(t, w.r)
	w.r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPublic, 1)}})
	oldIdentity := w.r.writer.ControlIdentity()
	reused := w.r.writer.LastCopy()
	const restored = "witness-restored"
	var restore atomic.Bool
	restore.Store(true)
	var committed atomic.Bool
	w.pinned.AnswerStoresForTest(func(write bus.StoredWrite, store func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		if !witnessStore(write) || !restore.CompareAndSwap(true, false) {
			return store()
		}
		restoreStreamFrom(t, w.r, native.ControlStream, archive)
		w.r.writer.RestoreControl(listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-witness-restore", PreviousStreamID: oldIdentity, StreamID: restored, RestoredThrough: w.r.streamInfo(native.ControlStream).State.LastSeq})
		w.r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPrivate, 2)}})
		if got := w.r.writer.LastCopy(); got != reused {
			t.Errorf("the restored stream stored its copy at %d, want the reused sequence %d", got, reused)
		}
		ack, err := store()
		committed.Store(err == nil && !ack.Duplicate)
		return ack, err
	})
	if err := w.attempt(t); err == nil {
		t.Fatal("the witness acknowledged under the restored identity was taken")
	}
	if !committed.Load() {
		t.Fatal("the witness did not commit in the restored stream, so the run tests no reuse")
	}
	if got := catchup.AppliedForTest(w.a.service); got.Identity == restored || got.Seq == reused {
		t.Fatalf("the refused attempt applied %+v", got)
	}
	if err := w.attempt(t); err != nil {
		t.Fatalf("the attempt after the restore: %v", err)
	}
	if got := catchup.AppliedForTest(w.a.service); got.Identity != restored || got.Seq != reused {
		t.Fatalf("after the fresh read the applied copy is %d of %s, want %d of %s", got.Seq, got.Identity, reused, restored)
	}
}

// Case (i)'s lease events: envoy_catchup_lease_events_total counts witness_mismatch,
// witness_refused (a lost acknowledgement and a duplicate), store_refused, expiry_refused and
// renewal, and catch-up logs each with its connection.
func TestEachLeaseEventIsCountedAndLogged(t *testing.T) {
	r := newRig(t, rigConfig{})
	logs := &logLines{}
	a := r.start("events", 0, replicaConfig{logger: slog.New(slog.NewJSONHandler(logs, nil))})
	pinned, err := catchup.PinnedForTest(a.service)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		event     string
		err       error
		duplicate bool
	}{
		{"witness_mismatch", bus.ErrWrongLastSequence, false},
		{"witness_refused", bus.ErrUnacknowledged, false},
		{"witness_refused", nil, true},
		{"store_refused", bus.ErrBucketFull, false},
	} {
		series := catchup.LeaseEventsSeries + `{event="` + row.event + `"}`
		before := counter(t, a.service, series)
		put := pinned.AnswerStoresForTest(func(write bus.StoredWrite, store func() (bus.StoredAck, error)) (bus.StoredAck, error) {
			if witnessStore(write) {
				return bus.StoredAck{Sequence: 1, Duplicate: row.duplicate}, row.err
			}
			return store()
		})
		connection := id.New()
		err := catchup.WitnessSendingAttemptForTest(testnats.Context(t), a.service, connection, 1)
		put()
		if err == nil {
			t.Fatalf("a witness answered %v (duplicate %t) was taken", row.err, row.duplicate)
		}
		if got := counter(t, a.service, series); got != before+1 {
			t.Errorf("%s counted %d after one attempt, want %d", series, got, before+1)
		}
		if !leaseEventLogged(logs, row.event, connection) {
			t.Errorf("no line logs %s with the connection %s", row.event, connection)
		}
	}

	const life = 6 * time.Second
	r.cluster.Callout().SetSendingLife(life)
	renewingLogs := &logLines{}
	b := r.start("renewing", 0, replicaConfig{hooks: catchup.Hooks{SendingLife: life}, logger: slog.New(slog.NewJSONHandler(renewingLogs, nil))})
	testwait.Until(t, "a renewal at L/2", func() (int64, bool) {
		n := counter(t, b.service, catchup.LeaseEventsSeries+`{event="renewal"}`)
		return n, n > 0
	})
	if !leaseEventLogged(renewingLogs, "renewal", "") {
		t.Error("no line logs renewal with its connection")
	}
	r.cluster.Callout().SetSendingMode(testnats.AnswerNoExpiry)
	testwait.Until(t, "a renewal whose user has no expiry to be refused", func() (int64, bool) {
		n := counter(t, b.service, catchup.LeaseEventsSeries+`{event="expiry_refused"}`)
		return n, n > 0
	})
	if !leaseEventLogged(renewingLogs, "expiry_refused", "") {
		t.Error("no line logs expiry_refused with its connection")
	}
}

// leaseEventLogged reports whether logs hold a lease event line of event naming a connection:
// connection itself where it is not empty.
func leaseEventLogged(logs *logLines, event, connection string) bool {
	logs.mu.Lock()
	defer logs.mu.Unlock()
	for text := range strings.Lines(logs.buf.String()) {
		var fields map[string]any
		if json.Unmarshal([]byte(text), &fields) != nil || fields["event"] != event {
			continue
		}
		if got, ok := fields["connection"].(string); ok && got != "" && (connection == "" || got == connection) {
			return true
		}
	}
	return false
}

// A witness store that ENVOY_CONTROL refuses at its byte limit is store_refused and never admits
// its connection; once the stream has room the next attempt's witness lands.
func TestAWitnessRefusedByAFullControlStreamNeverAdmitsItsConnection(t *testing.T) {
	w := newSendingWitnessCase(t)
	stream, err := w.r.js.Stream(testnats.Context(t), native.ControlStream)
	if err != nil {
		t.Fatal(err)
	}
	info, err := stream.Info(testnats.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	full := info.Config
	full.MaxBytes, full.Discard = int64(info.State.Bytes), jetstream.DiscardNew
	if _, err := w.r.js.UpdateStream(testnats.Context(t), full); err != nil {
		t.Fatalf("hold %s full: %v", native.ControlStream, err)
	}
	before := counter(t, w.a.service, catchup.LeaseEventsSeries+`{event="store_refused"}`)
	if err := w.attempt(t); !errors.Is(err, bus.ErrBucketFull) && !errors.Is(err, bus.ErrStreamRefused) {
		t.Fatalf("the witness into a full %s answered %v, want its refusal at the byte limit", native.ControlStream, err)
	}
	if got := counter(t, w.a.service, catchup.LeaseEventsSeries+`{event="store_refused"}`); got != before+1 {
		t.Errorf("store_refused counted %d, want %d", got, before+1)
	}
	if _, err := w.r.js.UpdateStream(testnats.Context(t), info.Config); err != nil {
		t.Fatalf("give %s room: %v", native.ControlStream, err)
	}
	if err := w.attempt(t); err != nil {
		t.Fatalf("the witness once %s has room: %v", native.ControlStream, err)
	}
}

// servingSendConn turns true only at the first witness's acknowledgement: until then the replica
// serves nothing, holds no endpoint subscription and writes no rate slot. A replica that stopped
// once its last sending connection closed resumes only once a new witness is stored.
func TestServingWaitsForAWitnessAcknowledgement(t *testing.T) {
	r := newRig(t, rigConfig{})
	var acknowledged, refuse atomic.Bool
	var acks atomic.Int64
	var earlySlots atomic.Int64
	arrived, release := make(chan struct{}, 1), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	h := catchup.Hooks{ClientDialed: func(client *bus.Client) {
		if !strings.HasSuffix(client.Connection().Opts.Name, "-pinned") {
			return
		}
		client.AnswerStoresForTest(func(write bus.StoredWrite, store func() (bus.StoredAck, error)) (bus.StoredAck, error) {
			if !witnessStore(write) {
				return store()
			}
			if refuse.Load() {
				return bus.StoredAck{}, bus.ErrBucketFull
			}
			ack, err := store()
			if err == nil && !ack.Duplicate {
				select {
				case arrived <- struct{}{}:
				default:
				}
				<-release
				acknowledged.Store(true)
				acks.Add(1)
			}
			return ack, err
		})
	}}
	a := r.launch("first", 0, replicaConfig{hooks: h, slots: catchup.SlotHooks{Written: func(int, string, string) {
		if !acknowledged.Load() {
			earlySlots.Add(1)
		}
	}}})
	testwait.Receive(t, "the first witness the stream stores", arrived)
	requireWitnessBlocked(t, r, a)
	once.Do(func() { close(release) })
	awaitServing(t, r, a)
	r.cover(a)
	if n := earlySlots.Load(); n != 0 {
		t.Fatalf("%d rate slot writes came before the first witness's acknowledgement", n)
	}

	refuse.Store(true)
	before := counter(t, a.service, catchup.LeaseEventsSeries+`{event="store_refused"}`)
	acked := acks.Load()
	closed := catchup.SendingClientForTest(a.service)
	if closed != nil {
		closed.Close()
	}
	testwait.Until(t, "two refused witness attempts while the store refuses, or a new sending connection", func() (int64, bool) {
		n := counter(t, a.service, catchup.LeaseEventsSeries+`{event="store_refused"}`)
		current := catchup.SendingClientForTest(a.service)
		return n - before, n >= before+2 || current != nil && current != closed
	})
	if n := counter(t, a.service, catchup.LeaseEventsSeries+`{event="store_refused"}`); n < before+2 {
		t.Fatalf("the stopped replica made %d refused witness attempts, want at least two", n-before)
	}
	if catchup.ServingForTest(a.service) || catchup.SendingClientForTest(a.service) != nil {
		t.Fatal("the replica serves again with no new witness")
	}
	refuse.Store(false)
	recovered := time.Now()
	testwait.Until(t, "the replica to serve again once the store answers", func() (bool, bool) {
		serving := catchup.ServingForTest(a.service)
		return serving, serving
	})
	// One retry interval, a dial's five-second bound and the witness's five-second bound
	// must suffice once the store answers, with one second for fixture routing.
	if since := time.Since(recovered); since > 12*time.Second {
		t.Fatalf("the replica resumed %s after the store recovered, later than one sending retry, dial and witness bound", since)
	}
	awaitServing(t, r, a)
	if acks.Load() <= acked {
		t.Fatal("the replica serves again with no new witness acknowledged")
	}
}

// A replica whose start check passes within its start serves within half of storeRetryWait of its
// Start's return: its sending loop dials once the start wait ends, with no pause of its own.
func TestAReplicaServesOnceItsStartWaitEnds(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.made("a", 0, replicaConfig{})
	if err := a.service.Start(testnats.Context(t)); err != nil {
		t.Fatalf("start the replica: %v", err)
	}
	returned := time.Now()
	testwait.Until(t, "the replica to serve", func() (bool, bool) {
		serving := catchup.ServingForTest(a.service)
		return serving, serving
	})
	if took := time.Since(returned); took >= catchup.RegistrationRetryWait/2 {
		t.Fatalf("the replica served %s after its Start returned with its start check passed, want under %s", took, catchup.RegistrationRetryWait/2)
	}
}

// A replica whose first read of the confirmation record comes after its start check passes serves
// within half of storeRetryWait of that read: the served marker waits for the record's form, its
// store follows the read at once, and the sending loop dials once that store ends the start wait.
// The writer's turns are held until the start check has passed.
func TestAReplicaServesOnceItsFirstConfirmationReadFollowsItsStartWait(t *testing.T) {
	var parked atomic.Bool
	parked.Store(true)
	release := make(chan struct{})
	var once sync.Once
	let := func() { once.Do(func() { close(release) }) }
	t.Cleanup(let)
	r := newRig(t, rigConfig{})
	a := r.made("a", 0, replicaConfig{hooks: catchup.Hooks{WriterTurn: func(ctx context.Context) {
		if parked.Load() {
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
	}}})
	if err := a.service.Start(testnats.Context(t)); err != nil {
		t.Fatalf("start the replica: %v", err)
	}
	if n := counter(t, a.service, catchup.StartWaitingSeries); n != 0 {
		t.Fatalf("once its start returned the replica exports %s %d, want its start check passed", catchup.StartWaitingSeries, n)
	}
	if catchup.ServingForTest(a.service) {
		t.Fatal("the replica serves before its first read of the confirmation record")
	}
	parked.Store(false)
	released := time.Now()
	let()
	testwait.Until(t, "the replica to serve", func() (bool, bool) {
		serving := catchup.ServingForTest(a.service)
		return serving, serving
	})
	if took := time.Since(released); took >= catchup.RegistrationRetryWait/2 {
		t.Fatalf("the replica served %s after its writer's first read of the confirmation record, which came after its start wait, want under %s", took, catchup.RegistrationRetryWait/2)
	}
}
