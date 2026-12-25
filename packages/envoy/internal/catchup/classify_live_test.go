//go:build natslive

package catchup_test

import (
	"context"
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

func TestResolveReadsItsEvidenceFromTheClusterForTheCase24a(t *testing.T) {
	resolveReadsItsEvidence(t, "24a")
}

func TestResolveReadsItsEvidenceFromTheClusterForTheCase24b(t *testing.T) {
	resolveReadsItsEvidence(t, "24b")
}

func TestResolveReadsItsEvidenceFromTheClusterForTheCase24cFirstRun(t *testing.T) {
	resolveReadsItsEvidence(t, "24c first run")
}

func TestResolveReadsItsEvidenceFromTheClusterForTheCase24cSecondRun(t *testing.T) {
	resolveReadsItsEvidence(t, "24c second run")
}

func TestResolveReadsItsEvidenceFromTheClusterForTheCase24d(t *testing.T) {
	resolveReadsItsEvidence(t, "24d")
}

func TestResolveReadsItsEvidenceFromTheClusterForTheCase24dSecondRun(t *testing.T) {
	resolveReadsItsEvidence(t, "24d second run")
}

func TestResolveReadsItsEvidenceFromTheClusterForTheCase24dWitnessAfterExpiry(t *testing.T) {
	resolveReadsItsEvidence(t, "24d witness after expiry")
}

func TestResolveReadsItsEvidenceFromTheClusterForTheCase24e1(t *testing.T) {
	resolveReadsItsEvidence(t, "24e1")
}

func TestResolveReadsItsEvidenceFromTheClusterForTheCase24e2Rt36(t *testing.T) {
	resolveReadsItsEvidence(t, "24e2 rt36")
}

func TestResolveReadsItsEvidenceFromTheClusterForTheCase24e2Rt33(t *testing.T) {
	resolveReadsItsEvidence(t, "24e2 rt33")
}

func TestResolveReadsItsEvidenceFromTheClusterForTheCase28FirstRecordYoungerThanTheBound(t *testing.T) {
	resolveReadsItsEvidence(t, "28 first record younger than the bound")
}

func TestResolveReadsItsEvidenceFromTheClusterForTheCase24hMissingIdentity(t *testing.T) {
	resolveReadsItsEvidence(t, "24h missing identity")
}

func TestResolveReadsItsEvidenceFromTheClusterForTheCase24hWitnessOfAnotherIdentity(t *testing.T) {
	resolveReadsItsEvidence(t, "24h witness of another identity")
}

func TestResolveReadsItsEvidenceFromTheClusterForTheCase24hWitnessAndBirthPairDiffer(t *testing.T) {
	resolveReadsItsEvidence(t, "24h witness and birth pair differ")
}

func TestResolveReadsItsEvidenceFromTheClusterForTheCase24hCorruptRecord(t *testing.T) {
	resolveReadsItsEvidence(t, "24h corrupt record")
}

func TestResolveReadsItsEvidenceFromTheClusterForTheCase24hFailedHistoryRead(t *testing.T) {
	resolveReadsItsEvidence(t, "24h failed history read")
}

func TestResolveReadsItsEvidenceFromTheClusterForTheCase24hPartialHeadSubjectRead(t *testing.T) {
	resolveReadsItsEvidence(t, "24h partial head-subject read")
}

func TestResolveReadsItsEvidenceFromTheClusterForTheCase24hBeforeTheRelandedRecord(t *testing.T) {
	resolveReadsItsEvidence(t, "24h before the re-landed record")
}

func TestResolveReadsItsEvidenceFromTheClusterForTheCase24hBeforeTheRelandedRecordUnconfirmed(t *testing.T) {
	resolveReadsItsEvidence(t, "24h before the re-landed record, unconfirmed")
}

func TestResolveReadsItsEvidenceFromTheClusterForTheCase24hRestoreAcrossTheReads(t *testing.T) {
	resolveReadsItsEvidence(t, "24h restore across the reads")
}

func TestResolveReadsItsEvidenceFromTheClusterForTheCase25iLostHeadWithAFailedHistoryRead(t *testing.T) {
	resolveReadsItsEvidence(t, "25i lost head with a failed history read")
}

func TestResolveReadsItsEvidenceFromTheClusterForTheCase28FirstRecordOlderThanTheBound(t *testing.T) {
	resolveReadsItsEvidence(t, "28 first record older than the bound")
}

func TestResolveReadsItsEvidenceFromTheClusterForTheCase28ScanEndsOnNoMessage(t *testing.T) {
	resolveReadsItsEvidence(t, "28 scan ends on no message")
}

func TestResolveReadsItsEvidenceFromTheClusterForTheCase28EmptySource(t *testing.T) {
	resolveReadsItsEvidence(t, "28 empty source")
}

func TestResolveReadsItsEvidenceFromTheClusterForTheCase24hUnknownExcludedConfirmation(t *testing.T) {
	resolveReadsItsEvidence(t, "24h unknown excluded confirmation")
}

func TestResolveReadsItsEvidenceFromTheClusterForTheCase24hUnknownUnreachedConfirmation(t *testing.T) {
	resolveReadsItsEvidence(t, "24h unknown unreached confirmation")
}

func TestResolveReadsItsEvidenceFromTheClusterForTheCase24hUnknownExpiredAbove33(t *testing.T) {
	resolveReadsItsEvidence(t, "24h unknown expired above 33")
}

func TestResolveReadsItsEvidenceFromTheClusterForTheCase24hUnknownArchiveOfAnEarlierIdentity(t *testing.T) {
	resolveReadsItsEvidence(t, "24h unknown archive of an earlier identity")
}

func TestResolveReadsItsEvidenceFromTheClusterForTheCase12FourthWay(t *testing.T) {
	resolveReadsItsEvidence(t, "12 fourth way")
}

func TestResolveReadsItsEvidenceFromTheClusterForTheCase28FirstSequenceAboveBPlus1(t *testing.T) {
	resolveReadsItsEvidence(t, "28 first sequence above B + 1")
}

func TestResolveReadsItsEvidenceFromTheClusterForTheCase28FourthWay(t *testing.T) {
	resolveReadsItsEvidence(t, "28 fourth way")
}

// resolveReadsItsEvidence fails t unless the resolver, reading its evidence from the cluster on a
// replica's own connections, gives the resolution case name the outcome, row and pair its fixture
// names, under the evidence hook and the read seam the fixture sets.
func resolveReadsItsEvidence(t *testing.T, name string) {
	r := newRig(t, rigConfig{})
	state := testWrittenResolution(t, r, name, alphaTopic)
	if name == "28 empty source" {
		emptySourceDecidesTheNextRead(t, r, state)
		return
	}
	config := recoveryReplicaConfig()
	config.hooks.EvidenceFirstRecord = state.firstRecord
	a := r.start("resolver", 2, config)
	if state.missed != nil {
		missed, _ := missPinnedReads(t, a, state.missed)
		defer func() {
			if missed.Load() == 0 {
				t.Errorf("no read of %s answered no message", name)
			}
		}()
	}
	if name == "24h partial head-subject read" {
		held := a.pinned.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, `"next_by_subj":"`+state.c.contextSubject()+`"`)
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
	if name == "24h restore across the reads" {
		scan := a.pinned.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, `"next_by_subj":"`+state.c.contextSubject()+`"`)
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
}

// emptySourceDecidesTheNextRead fails t unless, over a registration with neither a witness nor a
// birth pair whose records have all expired, so that the bucket's source holds no record, a
// classification as a tail check makes it finds no first current record of the source, meets a
// wildcard with no current-epoch record and answers unavailable by the classification's first row,
// with no resolution, while its replica's sync stores h.sync, and the next resolution, once that
// sync lands, finds it as the source's first current record and answers unknown by the fifth row's
// fourth way.
func emptySourceDecidesTheNextRead(t *testing.T, r *rig, state resolutionState) {
	t.Helper()
	found := make(chan uint64, 8)
	config := recoveryReplicaConfig()
	config.hooks.EvidenceSourceFirst = func(_ context.Context, revision uint64) (uint64, error) {
		found <- revision
		return revision, nil
	}
	a := r.start("resolver", 2, config)
	c := state.c
	before := syncPut(t, r)
	class, err := catchup.ClassifyForTest(testnats.Context(t), a.service, c.sid, c.ctx)
	if err != nil || class.Kind != catchup.ClassUnavailable || class.Row != 1 || class.Resolution.Outcome != "" {
		t.Fatalf("the classification over the empty source = %+v (%s), %v; want unavailable by the first row, with no resolution", class, class.Resolution.Cause, err)
	}
	if first := testwait.Receive(t, "the classification's read of the source", found); first != 0 {
		t.Fatalf("the classification found the source's first current record at %d, want none", first)
	}
	synced := syncPut(t, r)
	if synced <= before {
		t.Fatalf("the classification's tail-check sync stored no h.sync: its revision is %d, as before", synced)
	}
	awaitSyncLanded(t, r)
	got, err := catchup.ResolveForTest(testnats.Context(t), a.service, c.sid, c.ctx)
	if err != nil || !reflect.DeepEqual(got.CatchupResolutionResult, resolutionWant(5, listenerwire.CatchupResolutionUnknown, 0, "").CatchupResolutionResult) {
		t.Fatalf("the read after the sync = %+v (%s), %v; want unknown by the fifth row", got.CatchupResolutionResult, got.Cause, err)
	}
	if first := testwait.Receive(t, "the next read of the source", found); first != synced {
		t.Fatalf("the next read found the source's first current record at %d, want the sync at %d", first, synced)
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

func TestClassifyReadsEachRowFromTheClustersOwnStatePart1Of2(t *testing.T) {
	classifyReadsEachRow(t, 1, 2)
}

func TestClassifyReadsEachRowFromTheClustersOwnStatePart2Of2(t *testing.T) {
	classifyReadsEachRow(t, 2, 2)
}

func classifyReadsEachRow(t *testing.T, part, parts int) {
	for i, row := range []struct {
		name string
		kind catchup.ClassKind
		row  int
	}{{"failed history", catchup.ClassUnavailable, 1}, {"lost", catchup.ClassUnknown, 2}, {"creation", catchup.ClassUnknown, 3}, {"unreached registration", catchup.ClassUnknown, 4}, {"fourth-way retirement", catchup.ClassUnknown, 4}, {"expired retirement", catchup.ClassUnknown, 6}, {"retirement", catchup.ClassRetired, 7}, {"registration", catchup.ClassRegistered, 8}} {
		if i%parts != part-1 {
			continue
		}
		// The fourth-way retirement repeats a registration with neither a witness nor a birth pair,
		// whose records have expired before a later sync.
		fourthWay := row.name == "fourth-way retirement"
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			c := r.contextOf(1, rigSession, 0)
			_, revision, seq := unconfirmedRegistration(t, r, c)
			v := *r.writer.Head(c.sid, c.ctx).Value
			v.Registration.Identity.Revision, v.Change.Identity.Revision = new(revision), new(revision)
			v.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: seq, Stream: r.writer.RegistrationStream()}
			v.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: v.Registration.Identity, ContextRetirementPair: native.ContextRetirementPair{Seq: seq, Stream: v.Registration.Stream}}
			if row.row >= 6 && row.row <= 7 || fourthWay {
				v.Status = listenerwire.CatchupStatusRetired
				v.Change.Kind = listenerwire.CatchupChangeRetirement
				v.Change.ID = newChangeID()
				v.Change.Identity.Revision = nil
			}
			if row.row == 2 {
				v.Lost = "kept"
			}
			if row.row == 4 && !fourthWay {
				v.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: seq, Stream: resolutionStream(t, "archive")}
				v.Registration.Witness = nil
			}
			if fourthWay {
				v.Registration.ContextRetirementPair, v.Registration.Witness = nil, nil
			}
			if row.row == 3 {
				revision = r.writer.WriteHead(c.sid, c.ctx, listenerwire.CatchupContextCreation{Create: true}, revision)
			} else {
				revision = r.writer.WriteHead(c.sid, c.ctx, v, revision)
			}
			last := r.writer.Landed(c.sid, c.ctx, revision)
			if row.row == 4 || row.row == 6 {
				(resolutionState{c: c, expireThrough: last}).expireRecords(t, r)
				// The tail check proves a head whose records left only by a later sync's record,
				// which its replica's shared sync gives the tail check's retry.
				landSync(t, r)
			}
			if fourthWay {
				landSync(t, r)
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
