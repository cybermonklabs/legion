//go:build natslive

package catchup_test

import (
	"context"
	"log/slog"
	"reflect"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type inheritedMarkersCase struct {
	lr                         *linkRig
	lc                         *linkContext
	predecessor, low, mailbox  string
	identity, gapContext, loss string
	end                        time.Time
	seqs                       []uint64
	gaps                       map[uint64]native.FrameGap
	headers                    map[uint64]natsgo.Header
	positions                  map[string]positionEntry
}

func (f *inheritedMarkersCase) marker(mailbox, kind string, predecessor *native.MailboxPredecessor) uint64 {
	f.lr.t.Helper()
	subject := must(native.SessionMailboxSubject(f.predecessor, mailbox))
	item := native.FanoutMarker{Kind: kind, MailboxSubject: subject, MailboxStreamID: f.identity}
	switch kind {
	case native.GapKindContextUnknown:
		item.GapContext, item.GapLoss = f.gapContext, f.loss
	case native.MarkerRebuildComplete:
		item.RecoveryID = newRequestID()
	default:
		item.GapStreamID, item.GapFirstSeq = f.identity, f.lr.r.writer.MailboxTail()+1
	}
	header := natsgo.Header(must(native.BuildFanoutMarkerHeader(item)).Map())
	header.Del(native.HeaderNatsExpectedLastSubjectSequence)
	header.Del(native.HeaderNatsExpectedLastSubjectSequenceSubject)
	if predecessor != nil {
		header.Set(native.HeaderMailboxPredecessor, must(native.FormatMailboxPredecessor(*predecessor)))
	}
	ack, err := f.lr.r.js.PublishMsg(testnats.Context(f.lr.t), &natsgo.Msg{Subject: subject, Header: header})
	if err != nil {
		f.lr.t.Fatalf("store %s in %s: %v", kind, subject, err)
	}
	f.headers[ack.Sequence] = header
	return ack.Sequence
}

func newInheritedMarkersCase(t *testing.T, lr *linkRig, chains *catchuptest.Chains, successor, predecessor string) *inheritedMarkersCase {
	t.Helper()
	chains.Set(successor, chainRows(successor, catchup.PredecessorLive, time.Now().Add(time.Hour), predecessor)...)
	f := &inheritedMarkersCase{
		lr: lr, lc: lr.scopedContext(successor), predecessor: predecessor,
		low: newContext(), mailbox: newContext(), identity: lr.r.writer.MailboxIdentity(),
		gapContext: newContext(), loss: newContext(),
		headers: map[uint64]natsgo.Header{}, positions: map[string]positionEntry{},
	}
	floor := f.marker(f.low, native.GapKindRetention, nil)
	lr.r.writer.Position(predecessor, f.low, native.NativePosition{MailboxStreamID: f.identity, MailboxSeq: floor})
	lr.r.writer.Position(predecessor, f.mailbox, native.NativePosition{MailboxStreamID: f.identity})
	removed := lr.linkCopy(predecessor, f.mailbox, nil)
	first := f.marker(f.mailbox, native.GapKindRetention, lr.r.named(removed))
	registration := lr.r.writer.Marker(predecessor, f.mailbox, native.MarkerRegistration, "", "")
	replaced := f.marker(f.mailbox, native.GapKindStreamReplaced, lr.r.named(registration))
	rebuild := f.marker(f.mailbox, native.MarkerRebuildComplete, lr.r.named(replaced))
	withheld := f.marker(f.mailbox, native.GapKindRepositoryWithheld, lr.r.named(rebuild))
	term := lr.r.writer.TermMarker(predecessor, f.mailbox, *lr.r.named(withheld))
	unknown := f.marker(f.mailbox, native.GapKindContextUnknown, lr.r.named(term))
	last := f.marker(f.mailbox, native.GapKindRetention, lr.r.named(unknown))
	f.seqs = []uint64{first, replaced, withheld, unknown, last}
	f.gaps = map[uint64]native.FrameGap{
		first:    {Kind: native.GapKindRetention},
		replaced: {Kind: native.GapKindStreamReplaced},
		withheld: {Kind: native.GapKindRepositoryWithheld},
		unknown:  {Kind: native.GapKindContextUnknown, Context: f.gapContext, Loss: f.loss},
		last:     {Kind: native.GapKindRetention},
	}
	f.end = lr.r.storedAt(last).Add(-time.Nanosecond)
	if !lr.r.storedAt(unknown).Before(f.end) {
		t.Fatal("the link's effective end does not separate the fourth and fifth gap markers")
	}
	lr.remove(removed)
	for _, mailbox := range []string{f.low, f.mailbox} {
		f.positions[mailbox] = lr.r.positionOf(predecessor, mailbox)
	}
	return f
}

func (f *inheritedMarkersCase) checkFrames(t *testing.T, request string, frames []delivery) {
	t.Helper()
	var seqs []uint64
	mailboxes := map[uint64]copyMailbox{}
	for _, seq := range f.seqs {
		mailboxes[seq] = copyMailbox{f.predecessor, f.mailbox}
	}
	t.Run("mailboxes", func(t *testing.T) {
		requireMailboxes(t, frames, mailboxes)
	})
	last := uint64(0)
	for _, d := range frames {
		frame := d.frame
		seqs = append(seqs, frame.Sequence)
		gap, held := f.gaps[frame.Sequence]
		want := native.Frame{
			Kind: native.FrameKindCatchup, Mailbox: native.MailboxKindSession,
			Subject: must(native.SessionMailboxSubject(f.predecessor, f.mailbox)), MailboxSession: f.predecessor, MailboxContext: f.mailbox,
			Sequence: frame.Sequence, StoredAtNs: f.lr.r.storedAt(frame.Sequence).UnixNano(), LastSequence: last,
			MailboxStreamID: f.identity, CatchupRequestID: request,
			Item: native.FrameItem{Type: native.ItemTypeGap, Gap: &gap},
		}
		if !held || !reflect.DeepEqual(frame, want) || len(d.msg.Data) != 0 {
			t.Errorf("stored marker %d became frame %+v with body %q, want %+v with an empty body", frame.Sequence, frame, d.msg.Data, want)
		}
		for _, header := range []string{native.HeaderMarker, native.HeaderGapKind, native.HeaderGapSeq, native.HeaderGapFrom, native.HeaderGapThrough, native.HeaderGapContext, native.HeaderGapLoss} {
			if got, want := d.msg.Header.Values(header), f.headers[frame.Sequence].Values(header); !slices.Equal(got, want) {
				t.Errorf("stored marker %d changed %s to %q, want %q", frame.Sequence, header, got, want)
			}
		}
		if _, present := d.msg.Header[native.HeaderGapFirstSeq]; present {
			t.Errorf("stored marker %d carries %s", frame.Sequence, native.HeaderGapFirstSeq)
		}
		if ttl := d.msg.Header.Get(native.HeaderNatsTTL); ttl != "" {
			t.Errorf("stored marker %d carries Nats-TTL %q", frame.Sequence, ttl)
		}
		last = frame.Sequence
	}
	if !slices.Equal(seqs, f.seqs) {
		t.Errorf("the inherited read sent %v, want the five stored gap markers %v", seqs, f.seqs)
	}
}

func (f *inheritedMarkersCase) checkSent(t *testing.T, progress uint64) {
	t.Helper()
	last := f.seqs[len(f.seqs)-1]
	got := f.lr.r.predecessorProgress(f.lc.sid, f.lc.n, f.predecessor)
	if got.MailboxStreamID != f.identity || got.Progress != progress || got.SentThrough != last || len(got.Unsent) != 0 {
		t.Errorf("the successor's progress is %+v, want identity %s, progress %d, sent through %d and no unsent ranges", got, f.identity, progress, last)
	}
}

func TestAnInheritedReadPreservesStoredGapMarkers(t *testing.T) {
	t.Parallel()
	const (
		successor        = "ses_stored_gaps_successor"
		refusedSuccessor = "ses_stored_gaps_refused_successor"
		overlapSuccessor = "ses_stored_gaps_overlap_successor"
		ackedSuccessor   = "ses_stored_gaps_acked_successor"
	)
	chains := catchuptest.NewChains()
	log := &refusalLog{}
	ahead := func(_ context.Context, _ string, status bus.StreamStatus) (bus.StreamStatus, error) {
		status.ServerTime = time.Now().Add(80 * time.Hour)
		return status, nil
	}
	base := newLinkRig(t, replicaConfig{chain: chains, logger: slog.New(log), hooks: catchup.Hooks{EvidenceStatus: ahead}}, successor, refusedSuccessor, overlapSuccessor, ackedSuccessor)
	t.Run("marker_only_mailboxes", func(t *testing.T) {
		lr := base.on(t)
		f := newInheritedMarkersCase(t, lr, chains, successor, "ses_stored_gaps_predecessor")
		last := f.seqs[len(f.seqs)-1]
		before := lr.r.predecessorProgress(f.lc.sid, f.lc.n, f.predecessor)
		misses := mailboxMisses(t, lr.a.service)
		t.Run("live_tail", func(t *testing.T) {
			requirePredecessorMail(t, f.lc.c.tailProgress(native.ProgressReport{{Session: f.predecessor, LastSeq: last}}), false)
		})
		answer, frames := f.lc.c.inherit("", nil)
		t.Run("live_read", func(t *testing.T) {
			requireInherited(t, answer, frames)
		})
		if got := lr.r.predecessorProgress(f.lc.sid, f.lc.n, f.predecessor); !sameProgress(got, before) {
			t.Errorf("a live predecessor's progress changed from %+v to %+v", before, got)
		}
		chains.Set(successor, chainRows(successor, catchup.PredecessorUnresponsive, f.end, f.predecessor)...)
		t.Run("non_live_tail", func(t *testing.T) {
			requirePredecessorMail(t, f.lc.c.tailProgress(nil), true)
		})
		for _, name := range []string{"first_read", "read_before_progress"} {
			t.Run(name, func(t *testing.T) {
				answer, frames := f.lc.c.inherit("", nil)
				t.Run("answer_and_chain", func(t *testing.T) {
					requireInherited(t, answer, frames, f.seqs...)
				})
				f.checkFrames(t, answer.RequestID, frames)
				if answer.Result == nil || coveredThrough(native.InheritedReadAnswer(*answer.Result), f.predecessor) != last {
					t.Errorf("the inherited answer %+v does not cover the fifth marker %d of %s", answer, last, f.predecessor)
				}
				f.checkSent(t, 0)
			})
		}
		t.Run("reported_markers_are_no_longer_mail", func(t *testing.T) {
			requirePredecessorMail(t, f.lc.c.tailProgress(native.ProgressReport{{Session: f.predecessor, LastSeq: last}}), false)
		})
		f.checkSent(t, last)
		answer, frames = f.lc.c.inherit("", nil)
		t.Run("read_after_progress", func(t *testing.T) {
			requireInherited(t, answer, frames)
		})
		for mailbox, before := range f.positions {
			if got := lr.r.positionOf(f.predecessor, mailbox); got != before {
				t.Errorf("the predecessor's own position in %s changed from %+v to %+v", mailbox, before, got)
			}
		}
		requireMisses(t, "tail checks and inherited reads of stored markers", lr.a.service, misses, linkMisses{})
	})
	t.Run("an_unknown_gap_after_the_effective_end_stops_the_read", func(t *testing.T) {
		lr := base.on(t)
		f := newInheritedMarkersCase(t, lr, chains, refusedSuccessor, "ses_stored_gaps_refused_predecessor")
		chains.Set(refusedSuccessor, chainRows(refusedSuccessor, catchup.PredecessorGone, f.end, f.predecessor)...)
		skipped := lr.r.writer.Marker(f.predecessor, f.mailbox, unknownMarker, "", "")
		refused := lr.r.writer.Marker(f.predecessor, f.mailbox, native.MarkerGap, unknownMarker, "")
		following := f.marker(f.mailbox, native.GapKindRetention, lr.r.named(refused))
		misses := mailboxMisses(t, lr.a.service)
		answer, frames := f.lc.c.inherit("", nil)
		if refusal := answer.Refusal; answer.Result != nil || refusal == nil || refusal.Code != listenerwire.CatchupRefusalUnavailable || refusal.RetryAfterMs == nil || *refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
			t.Errorf("the read of the unknown gap at %d answered %+v, want unavailable with retry_after_ms %d", refused, answer, listenerwire.CatchupUnavailableRetryAfterMs)
		}
		f.checkFrames(t, answer.RequestID, frames)
		f.checkSent(t, 0)
		requireMisses(t, "the inherited read of the unknown gap after the effective end", lr.a.service, misses, linkMisses{persisting: 1})
		if !log.names(refused, native.HeaderGapKind, native.RefusalInvalidHeader) || !slices.Equal(log.headerValues(refused, native.HeaderGapKind), []string{unknownMarker}) {
			t.Errorf("the read logged no builder refusal naming %s at %d and %s %q", native.MailboxStream, refused, native.HeaderGapKind, unknownMarker)
		}
		if log.names(skipped, native.HeaderMarker, native.RefusalInvalidHeader) {
			t.Errorf("the read logged the non-gap marker at %d beyond the effective end", skipped)
		}
		for _, d := range frames {
			if d.frame.Sequence >= refused {
				t.Errorf("the read sent sequence %d at or beyond the refused gap %d, with a following marker at %d", d.frame.Sequence, refused, following)
			}
		}
	})
	for _, row := range []struct {
		name, successor string
		report          bool
	}{
		{"a_stored_marker_does_not_consume_a_waiting_chain_gap", overlapSuccessor, false},
		{"reporting_a_stored_marker_passes_the_missing_copy", ackedSuccessor, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			lr := base.on(t)
			predecessor, mailbox := row.successor+"_predecessor", newContext()
			chains.Set(row.successor, chainRows(row.successor, catchup.PredecessorGone, time.Now().Add(-time.Hour), predecessor)...)
			lc := lr.scopedContext(row.successor)
			f := &inheritedMarkersCase{lr: lr, predecessor: predecessor, identity: lr.r.writer.MailboxIdentity(), gapContext: newContext(), loss: newContext(), headers: map[uint64]natsgo.Header{}}
			removed := lr.linkCopy(predecessor, mailbox, nil)
			marker := f.marker(mailbox, native.GapKindContextUnknown, &native.MailboxPredecessor{Seq: removed, UnixMs: expiredMs()})
			lr.remove(removed)
			answer, frames := lc.c.inherit("", nil)
			t.Run("marker_before_the_next_copy", func(t *testing.T) {
				requireInherited(t, answer, frames, marker)
			})
			if row.report {
				t.Run("reporting_the_marker", func(t *testing.T) {
					requirePredecessorMail(t, lc.c.tailProgress(native.ProgressReport{{Session: predecessor, LastSeq: marker}}), false)
				})
			}
			later := lr.linkCopy(predecessor, mailbox, lr.r.named(marker))
			misses := mailboxMisses(t, lr.a.service)
			answer, frames = lc.c.inherit("", nil)
			if row.report {
				t.Run("the_missing_copy_is_below_progress", func(t *testing.T) {
					requireInherited(t, answer, frames)
				})
				requireMisses(t, "the read after reporting the marker", lr.a.service, misses, linkMisses{})
				return
			}
			t.Run("the_next_copy_tells_the_waiting_gap", func(t *testing.T) {
				requireInherited(t, answer, frames, marker, later)
			})
			for _, d := range frames {
				if d.frame.Sequence == marker && (d.frame.GapBefore != nil || d.msg.Header.Get(native.HeaderGapFirstSeq) != "") {
					t.Errorf("the original stored marker at %d carries the missing copy's gap", marker)
				}
				if d.frame.Sequence == later && (d.frame.Item.Type != native.ItemTypeGap || d.frame.Item.Gap == nil || *d.frame.Item.Gap != (native.FrameGap{Kind: native.GapKindRetention}) || d.frame.GapBefore != nil || len(d.msg.Data) != 0) {
					t.Errorf("the next copy at %d became %+v with body %q, want a retention gap item with an empty body", later, d.frame, d.msg.Data)
				}
			}
			requireMisses(t, "the next copy after an unreported stored marker", lr.a.service, misses, linkMisses{told: 1})
		})
	}
}
