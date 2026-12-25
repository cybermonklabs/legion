//go:build natslive

package catchup_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// ageOutRun is a replica that serves nothing, so it stores no witness of its own, and whose
// follower of the copies is held off its reads, so each walk of ENVOY_CONTROL's pass subject is the
// test's own read or witness attempt. It records each copy the replica applies, each witness it
// stores on its pinned connection and its log lines. ENVOY_CONTROL holds a copy, then the copy k
// naming it, and the replica's first read has applied k, which decides closingP private at revision
// 20.
type ageOutRun struct {
	*witnessRun
	logs *logLines
}

func newAgeOutRun(t *testing.T, config rigConfig) *ageOutRun {
	t.Helper()
	r := newRig(t, config)
	wc := &walkCase{t: t, r: r, passes: &passesApplied{}, identity: r.writer.ControlIdentity()}
	run := &ageOutRun{witnessRun: &witnessRun{wc: wc}, logs: &logLines{}}
	before := r.writer.PassCopy(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPublic, 10)}})
	wc.k = wc.copyNaming(before, 20)
	replica := wc.passes.config("a", run.logs)
	replica.step = &witnessStartStep{}
	parked := parkFollower(t, &replica.hooks)
	wc.a = r.launch("a", 0, replica)
	parked()
	pinned, err := catchup.PinnedForTest(wc.a.service)
	if err != nil {
		t.Fatal(err)
	}
	pinned.AnswerStoresForTest(func(write bus.StoredWrite, store func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		if witnessStore(write) {
			run.writes.add(write)
		}
		return store()
	})
	wc.read("the first read", wc.k, wc.k, wc.k, 20)
	return run
}

// ageOutControl shortens ENVOY_CONTROL's age limit until its message at through, and every message
// before it, has aged out, as its 48 hours remove them, then gives the stream back its limits. It
// fails t unless the stream then keeps its identity and its first sequence lies above through.
func ageOutControl(t *testing.T, r *rig, through uint64) {
	t.Helper()
	identity := r.writer.ControlIdentity()
	config := r.streamInfo(native.ControlStream).Config
	age, duplicates := config.MaxAge, config.Duplicates
	config.MaxAge, config.Duplicates = 150*time.Millisecond, 100*time.Millisecond
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, fmt.Sprintf("%s's messages through %d to age out", native.ControlStream, through), func() (error, bool) {
		_, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), native.ControlStream, through)
		return err, errors.Is(err, bus.ErrNoMessage)
	})
	config.MaxAge, config.Duplicates = age, duplicates
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	if first, now := r.streamInfo(native.ControlStream).State.FirstSeq, r.writer.ControlIdentity(); first <= through || now != identity {
		t.Fatalf("after the age-out %s's first sequence is %d under the identity %s, want above %d under %s", native.ControlStream, first, now, through, identity)
	}
}

// emptiedCopy stores a copy naming closingP private at revision while ENVOY_CONTROL's pass subject
// holds no message, so the copy names 0, as fan-out's next copy does once every copy aged out, and
// returns its sequence.
func (wc *walkCase) emptiedCopy(revision uint64) uint64 {
	wc.t.Helper()
	if last := wc.r.writer.LastCopy(); last != 0 {
		wc.t.Fatalf("%s still holds the message %d", native.ControlPassSubject, last)
	}
	seq := wc.copyNaming(0, revision)
	if _, record := passAt(wc.r, native.ControlStream, seq); record.PredecessorSeq != 0 {
		wc.t.Fatalf("the copy %d stored on the emptied subject names %d, want 0", seq, record.PredecessorSeq)
	}
	return seq
}

// holds fails the test unless the replica's own read of ENVOY_CONTROL's pass subject found the
// message at newest and resolved it to the copy at seq, 0 for none, while its applied copy stays the
// copy at held under ENVOY_CONTROL's identity.
func (wc *walkCase) holds(what string, newest, seq, held uint64) {
	wc.t.Helper()
	requireNewestPass(wc.t, wc.a, newest, seq)
	if got := catchup.AppliedForTest(wc.a.service); got.Identity != wc.identity || got.Seq != held {
		wc.t.Fatalf("%s: the replica's applied copy is %d of %s, want it held at %d of %s", what, got.Seq, got.Identity, held, wc.identity)
	}
}

// appliedOnly fails the test unless the replica applied the copies of want, in order and each once,
// under ENVOY_CONTROL's identity.
func (wc *walkCase) appliedOnly(want ...uint64) {
	wc.t.Helper()
	var applied []appliedPass
	for _, seq := range want {
		applied = append(applied, appliedPass{"a", wc.identity, seq})
	}
	if got := wc.passes.log.all(); !slices.Equal(got, applied) {
		wc.t.Errorf("the replica applied %+v, want %+v", got, applied)
	}
}

// refusedAt fails t unless one witness attempt answers an error after storing stored witnesses and
// leaves the copy at applied as the replica's applied copy, so the attempt makes no sender usable.
func (run *witnessRun) refusedAt(t *testing.T, what string, applied uint64, stored int) {
	t.Helper()
	before := len(run.writes.all())
	if err := catchup.WitnessSendingAttemptForTest(testnats.Context(t), run.wc.a.service, id.New(), 1); err == nil {
		t.Fatalf("%s: the witness attempt was acknowledged, want it refused", what)
	}
	if got := len(run.writes.all()) - before; got != stored {
		t.Fatalf("%s: the refused attempt stored %d witnesses, want %d", what, got, stored)
	}
	if got := catchup.AppliedForTest(run.wc.a.service); got.Seq != applied {
		t.Fatalf("%s: after the refused witness the applied copy is %d, want %d", what, got.Seq, applied)
	}
}

// Case (s)'s walk, which its live run reaches only through the sending lease: the replica applied
// copy k, ENVOY_CONTROL's age limit then removed k and every message before it under the same
// identity, and fan-out stores again. The stream's first sequence, above both k and the sequence the
// new chain ends at, proves the stream holds nothing between them, so the replica applies the chain
// from k, oldest first, a witness of its newest copy lands, and each project keeps its highest
// revision. The chain ends at a copy naming 0, stored once the subject emptied; at the oldest of two
// copies the stream holds, which names 0; or at a validation record naming k, a copy after k that
// aged out with it, or 0. Each validation record is stored after the age-out, without the
// expectation fan-out's write of it carries, so the age-out leaves it standing: the stream then
// holds what it holds once a record fan-out stored before the age-out outlives the copy it names.
// Before the new copy, the emptied subject and the lone validation record each leave k applied and
// refuse a witness. A validation record naming 0 stored over a copy the stream still holds, as a
// write that a leader let land over a message it could not read stores it, is a race write that
// names nothing: the walk goes on to that copy, as the claim's scan reads it, and applies it before
// the new copy. Where the replica settled such a record as a race write from k while it held k,
// and k then aged out, the walk from the new copy proves k aged out and applies the new copy.
func TestTheWalkFollowsAnAppliedCopyThatAgedOut(t *testing.T) {
	t.Run("a copy naming 0", func(t *testing.T) {
		run := newAgeOutRun(t, rigConfig{})
		wc := run.wc
		ageOutControl(t, wc.r, wc.k)
		wc.holds("the read of the emptied subject", 0, 0, wc.k)
		run.refusedAt(t, "the witness of the emptied subject", wc.k, 0)
		c := wc.emptiedCopy(30)
		run.lands(t, "the witness of the copy naming 0", c, c)
		wc.read("the read after the witness", c, c, c, 30)
		wc.appliedOnly(wc.k, c)
	})
	t.Run("two copies the stream holds", func(t *testing.T) {
		run := newAgeOutRun(t, rigConfig{})
		wc := run.wc
		ageOutControl(t, wc.r, wc.k)
		oldest := wc.emptiedCopy(30)
		newest := wc.copyNaming(oldest, 25)
		run.lands(t, "the witness of the newest copy", newest, newest)
		requireNewestPass(t, wc.a, newest, newest)
		got := catchup.AppliedForTest(wc.a.service)
		if visibility, verdict := got.Visibility(closingP); got.Seq != newest || visibility != native.ProjectVisibilityUnknown || verdict != catchup.PassStale {
			t.Fatalf("the replica's applied copy is %d, deciding %s %q (%s), want %d, stale below the revision 30 of the copy %d before it", got.Seq, closingP, visibility, verdict, newest, oldest)
		}
		wc.appliedOnly(wc.k, oldest, newest)
	})
	for _, row := range []struct {
		name string
		// before stores what lies on the pass subject after k before the age-out, and answers the
		// message the age-out runs through and the sequence the validation record names.
		before func(wc *walkCase) (through, names uint64)
	}{
		{"a validation record naming the applied copy", func(wc *walkCase) (uint64, uint64) { return wc.k, wc.k }},
		{"a validation record naming a copy after the applied copy", func(wc *walkCase) (uint64, uint64) {
			after := wc.copyNaming(wc.k, 25)
			return after, after
		}},
		{"a validation record naming 0", func(wc *walkCase) (uint64, uint64) { return wc.k, 0 }},
	} {
		t.Run(row.name, func(t *testing.T) {
			run := newAgeOutRun(t, rigConfig{})
			wc := run.wc
			through, names := row.before(wc)
			ageOutControl(t, wc.r, through)
			validation := controlValidation(wc.r, names)
			wc.holds("the read of the lone validation record", validation, 0, wc.k)
			run.refusedAt(t, "the witness of the lone validation record", wc.k, 0)
			c := wc.copyNaming(validation, 30)
			run.lands(t, "the witness of the copy naming the validation record", c, c)
			wc.read("the read after the witness", c, c, c, 30)
			wc.appliedOnly(wc.k, c)
		})
	}
	t.Run("a validation record naming 0 over a copy the stream holds", func(t *testing.T) {
		run := newAgeOutRun(t, rigConfig{})
		wc := run.wc
		ageOutControl(t, wc.r, wc.k)
		stored := wc.emptiedCopy(25)
		c := wc.copyNaming(controlValidation(wc.r, 0), 30)
		run.lands(t, "the witness of the copy naming the race validation record", c, c)
		wc.read("the read after the witness", c, c, c, 30)
		wc.appliedOnly(wc.k, stored, c)
	})
	t.Run("a race write settled from the applied copy that aged out after", func(t *testing.T) {
		run := newAgeOutRun(t, rigConfig{})
		wc := run.wc
		ageOutControl(t, wc.r, wc.k)
		validation := controlValidation(wc.r, 0)
		catchup.KeepClaimForTest(wc.a.service, native.ControlStream, wc.identity, validation, catchup.ClaimResult{RaceFrom: wc.k})
		c := wc.copyNaming(validation, 30)
		run.lands(t, "the witness of the copy naming the race write", c, c)
		wc.read("the read after the witness", c, c, c, 30)
		wc.appliedOnly(wc.k, c)
	})
}

// Without proof that the applied copy k aged out, the walk holds a new copy whose chain does not
// reach k, and the copy's witness lands but makes no sender usable. The copy names, or names a
// validation record naming, a sequence below ENVOY_CONTROL's first sequence while the stream still
// holds k, as a write that a leader let land over messages it could not read does; or it names a
// validation record naming k, which a get answers as missing, as a leader that lost its quorum
// does, while the stream holds k; or it names a race write settled from k, a get of which misses
// while the stream holds k; or, once k aged out, it names a validation record naming a message
// that does not decode, which proves nothing aged out. Each leaves k applied; the copy that the get
// missed applies once a get finds k.
func TestTheWalkHoldsACopyUntilTheAppliedCopyIsProvedAgedOut(t *testing.T) {
	const first = 100
	belowFirst := rigConfig{store: func(store *topology.Store) {
		if store.Stream != nil && store.Stream.Name == native.ControlStream {
			store.Stream.FirstSeq = first
		}
	}}
	t.Run("a copy naming below the first sequence", func(t *testing.T) {
		run := newAgeOutRun(t, belowFirst)
		wc := run.wc
		c := wc.r.writer.RaceCopy(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPrivate, 30)}}, first/2)
		wc.holds("the read of the copy naming below the first sequence", c, c, wc.k)
		run.refusedAt(t, "the witness of the copy naming below the first sequence", wc.k, 1)
		wc.appliedOnly(wc.k)
	})
	t.Run("a validation record naming below the first sequence", func(t *testing.T) {
		run := newAgeOutRun(t, belowFirst)
		wc := run.wc
		c := wc.copyNaming(controlValidation(wc.r, first/2), 30)
		wc.holds("the read of the copy naming the validation record", c, c, wc.k)
		run.refusedAt(t, "the witness of the copy naming the validation record", wc.k, 1)
		wc.appliedOnly(wc.k)
	})
	t.Run("a validation record whose named copy a get misses", func(t *testing.T) {
		run := newAgeOutRun(t, rigConfig{})
		wc := run.wc
		c := wc.copyNaming(wc.r.writer.ValidationRecord(native.ControlPassSubject, wc.k), 30)
		restore := catchup.AnswerStoreReadsForTest(wc.a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
			if read == (bus.StreamRead{Stream: native.ControlStream, Seq: wc.k}) {
				return bus.SubjectMessage{}, noMessage
			}
			return leader()
		})
		wc.holds("the read whose get of the applied copy answers no message", c, c, wc.k)
		restore()
		wc.read("the read once a get finds the applied copy", c, c, c, 30)
		wc.appliedOnly(wc.k, c)
	})
	t.Run("a race write settled from the applied copy whose get misses", func(t *testing.T) {
		run := newAgeOutRun(t, rigConfig{})
		wc := run.wc
		validation := controlValidation(wc.r, 0)
		catchup.KeepClaimForTest(wc.a.service, native.ControlStream, wc.identity, validation, catchup.ClaimResult{RaceFrom: wc.k})
		c := wc.copyNaming(validation, 30)
		restore := catchup.AnswerStoreReadsForTest(wc.a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
			if read == (bus.StreamRead{Stream: native.ControlStream, Seq: wc.k}) {
				return bus.SubjectMessage{}, noMessage
			}
			return leader()
		})
		wc.holds("the read whose get of the race write's copy answers no message", c, c, wc.k)
		restore()
		wc.read("the read once a get finds the applied copy", c, c, c, 30)
		wc.appliedOnly(wc.k, c)
	})
	t.Run("a validation record naming a message that does not decode", func(t *testing.T) {
		run := newAgeOutRun(t, rigConfig{})
		wc := run.wc
		ageOutControl(t, wc.r, wc.k)
		header := natsgo.Header{}
		header.Set(jetstream.ExpectedStreamHeader, native.ControlStream)
		ack, err := wc.r.js.PublishMsg(testnats.Context(t), &natsgo.Msg{Subject: native.ControlPassSubject, Header: header, Data: []byte("no pass record")})
		if err != nil {
			t.Fatalf("store a message that does not decode on %s: %v", native.ControlPassSubject, err)
		}
		c := wc.copyNaming(wc.r.writer.ValidationRecord(native.ControlPassSubject, ack.Sequence), 30)
		wc.holds("the read of the copy naming the validation record", c, c, wc.k)
		if !run.logs.undecodable(native.ControlPassSubject, ack.Sequence) {
			t.Errorf("the replica logged no line naming the message %d on %s as one that does not decode", ack.Sequence, native.ControlPassSubject)
		}
		run.refusedAt(t, "the witness of the copy naming the validation record", wc.k, 1)
		wc.appliedOnly(wc.k)
	})
}
