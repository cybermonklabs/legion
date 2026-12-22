//go:build natslive

package catchup_test

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestResolveReadsItsEvidenceFromTheClusterForAFirstPair(t *testing.T) {
	resolveReadsItsEvidence(t, firstPairResolutionCases)
}

func TestResolveReadsItsEvidenceFromTheClusterForALaterPair(t *testing.T) {
	resolveReadsItsEvidence(t, laterPairResolutionCases)
}

func TestResolveReadsItsEvidenceFromTheClusterForAnUnavailableCase(t *testing.T) {
	resolveReadsItsEvidence(t, unavailableResolutionCases)
}

func TestResolveReadsItsEvidenceFromTheClusterForAnUnknownCase(t *testing.T) {
	resolveReadsItsEvidence(t, unknownResolutionCases)
}

// resolveReadsItsEvidence fails t unless the resolver, reading its evidence from the cluster on a
// replica's own connections, gives each resolution case of cases the outcome, row and pair its
// fixture names.
func resolveReadsItsEvidence(t *testing.T, cases []resolutionCase) {
	for _, row := range cases {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			state := row.build(t, r)
			a := r.start("resolver", 2, recoveryReplicaConfig())
			if row.name == "24h partial head-subject read" {
				held := a.pinned.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, `"next_by_subj"`)
				defer held.Release()
				done := make(chan asked[contextstate.Resolution], 1)
				go func() {
					v, err := catchup.ResolveForTest(testnats.Context(t), a.service, state.c.sid, state.c.ctx)
					done <- asked[contextstate.Resolution]{answer: v, err: err}
				}()
				testwait.Receive(t, "the head-subject scan to be withheld", held.Held())
				a.pinned.Cut()
				got := testwait.Receive(t, "the failed partial scan", done)
				if got.err != nil || !reflect.DeepEqual(got.answer.CatchupResolutionResult, state.want.CatchupResolutionResult) {
					t.Fatalf("partial scan = %+v, %v; want %+v", got.answer, got.err, state.want.CatchupResolutionResult)
				}
				return
			}
			if row.name == "24h restore across the reads" {
				scan := a.pinned.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, `"next_by_subj"`)
				defer scan.Release()
				done := make(chan asked[contextstate.Resolution], 1)
				go func() {
					v, err := catchup.ResolveForTest(testnats.Context(t), a.service, state.c.sid, state.c.ctx)
					done <- asked[contextstate.Resolution]{answer: v, err: err}
				}()
				testwait.Receive(t, "the scan before the second stream status", scan.Held())
				again := a.pinned.Withhold("$JS.API.STREAM.INFO."+bus.Stream, "")
				defer again.Release()
				scan.Release()
				testwait.Receive(t, "the second status read", again.Held())
				r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-across-reads", PreviousStreamID: r.writer.NotificationsIdentity(), StreamID: "across-reads", RestoredThrough: r.streamInfo(bus.Stream).State.LastSeq})
				again.Release()
				got := testwait.Receive(t, "the inconsistent resolution", done)
				if got.err != nil || !reflect.DeepEqual(got.answer.CatchupResolutionResult, state.want.CatchupResolutionResult) {
					t.Fatalf("restore across reads = %+v, %v; want %+v", got.answer, got.err, state.want.CatchupResolutionResult)
				}
				return
			}
			got, err := catchup.ResolveForTest(testnats.Context(t), a.service, state.c.sid, state.c.ctx)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.CatchupResolutionResult, state.want.CatchupResolutionResult) {
				t.Fatalf("cluster resolution = %+v (%s); want %+v", got.CatchupResolutionResult, got.Cause, state.want.CatchupResolutionResult)
			}
		})
	}
}

// Rows 1 and 2 decide a confirmed registration from its descriptor and the recovery records, so a
// follow under one classifies with no read of the head subject's records, however many it retains.
func TestAFollowUnderAConfirmedRegistrationClassifiesWithNoHeadSubjectScan(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("server", 0, replicaConfig{})
	c := r.contextOf(0, rigSession, 0)
	c.registered()
	for range 10 {
		c.followed(alphaTopic)
		c.unfollowed(alphaTopic)
	}
	c.followed(alphaTopic)
	h := r.writer.Head(c.sid, c.ctx).Value
	if h == nil || h.Change.Kind != listenerwire.CatchupChangeFollow || h.Registration.Witness == nil {
		t.Fatalf("the head after the follows is %+v, want a follow under a confirmed registration", h)
	}
	retained := len(c.records())
	a := r.start("classifier", 2, replicaConfig{})
	scan := a.pinned.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, `"next_by_subj":"`+c.contextSubject()+`"`)
	defer scan.Release()
	done := make(chan asked[catchup.Class], 1)
	go func() {
		v, err := catchup.ClassifyForTest(testnats.Context(t), a.service, c.sid, c.ctx)
		done <- asked[catchup.Class]{answer: v, err: err}
	}()
	select {
	case <-scan.Held():
		t.Fatalf("the classification read the head subject's records, of which it retains %d", retained)
	case got := <-done:
		if got.err != nil || got.answer.Kind != catchup.ClassRegistered || got.answer.Resolution.Row != 1 {
			t.Fatalf("class = %+v, %v; want registered by the witness (resolver row 1)", got.answer, got.err)
		}
		t.Logf("classified a follow over %d retained head-subject records with no read of them", retained)
	}
}

func TestClassifyReadsEachRowFromTheClustersOwnState(t *testing.T) {
	for _, row := range []struct {
		name string
		kind catchup.ClassKind
		row  int
	}{{"failed history", catchup.ClassUnavailable, 1}, {"lost", catchup.ClassUnknown, 2}, {"creation", catchup.ClassUnknown, 3}, {"unreached registration", catchup.ClassUnknown, 4}, {"fallback retirement", catchup.ClassUnknown, 5}, {"expired retirement", catchup.ClassUnknown, 6}, {"retirement", catchup.ClassRetired, 7}, {"registration", catchup.ClassRegistered, 8}} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			c := r.contextOf(1, rigSession, 0)
			_, revision, seq := unconfirmedRegistration(t, r, c)
			v := *r.writer.Head(c.sid, c.ctx).Value
			v.Registration.Identity.Revision, v.Change.Identity.Revision = new(revision), new(revision)
			v.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: seq, Stream: r.writer.RegistrationStream()}
			v.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: v.Registration.Identity, ContextRetirementPair: native.ContextRetirementPair{Seq: seq, Stream: v.Registration.Stream}}
			if row.row >= 5 && row.row <= 7 {
				v.Status = listenerwire.CatchupStatusRetired
				v.Change.Kind = listenerwire.CatchupChangeRetirement
				v.Change.ID = newChangeID()
				v.Change.Identity.Revision = nil
			}
			if row.row == 2 {
				v.Lost = "kept"
			}
			if row.row == 4 {
				v.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: seq, Stream: resolutionStream(t, "archive")}
				v.Registration.Witness = nil
			}
			if row.row == 5 {
				v.Registration.ContextRetirementPair, v.Registration.Witness = nil, nil
			}
			if row.row == 3 {
				revision = r.writer.WriteHead(c.sid, c.ctx, listenerwire.CatchupContextCreation{Create: true}, revision)
			} else {
				revision = r.writer.WriteHead(c.sid, c.ctx, v, revision)
			}
			last := r.writer.Landed(c.sid, c.ctx, revision)
			if row.row == 4 || row.row == 5 || row.row == 6 {
				(resolutionState{c: c, expireThrough: last}).expireRecords(t, r)
			}
			if row.row == 1 {
				config := r.streamInfo(bus.Stream).Config
				config.Metadata[listenerwire.CatchupRecoveryMetadataPrefix+"invalid"] = "{}"
				if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
					t.Fatal(err)
				}
			}
			a := r.start("classifier", 2, replicaConfig{})
			before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			got, err := catchup.ClassifyForTest(testnats.Context(t), a.service, c.sid, c.ctx)
			if err != nil || got.Kind != row.kind || got.Row != row.row || got.Confirms() {
				t.Fatalf("cluster class = %+v (confirms %v), %v; want %v row %d and no confirmation", got, got.Confirms(), err, row.kind, row.row)
			}
			if row.row == 7 && got.Pair != (native.ContextRetirementPair{Seq: last, Stream: r.writer.RegistrationStream()}) {
				t.Fatalf("retired class pair = %+v, want the retirement record %d", got.Pair, last)
			}
			if row.row == 8 && got.Pair != (native.ContextRetirementPair{Seq: seq, Stream: r.writer.RegistrationStream()}) {
				t.Fatalf("registered class pair = %+v, want the witness %d", got.Pair, seq)
			}
			after := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			for n := before + 1; n <= after; n++ {
				msg, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), catchuptest.ContextRecordsStream, n)
				if err != nil || msg.Subject != native.ContextSyncKeySubject {
					t.Fatalf("classification wrote something other than landing sync: %+v, %v", msg, err)
				}
			}
		})
	}
}
