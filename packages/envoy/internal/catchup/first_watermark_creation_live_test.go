//go:build natslive

package catchup_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestAFirstWatermarkIncludesAnUnlandedCreationSiblingsPosition(t *testing.T) {
	for _, position := range []string{"usable_position", "missing_position", "undated_position"} {
		t.Run(position, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			e, b := r.contextOf(1, rigSession, 0), r.contextOf(1, rigSession, 1)
			clock := &testClock{}
			var armed atomic.Bool
			var indexed atomic.Int64
			held, resume := make(chan struct{}, 1), make(chan struct{})
			release := sync.OnceFunc(func() { close(resume) })
			defer release()
			hold := heldEnumeration(&armed, held, resume)
			r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{
				HeadsListing: func(ctx context.Context, sid string, list func() (bus.StreamStatus, error)) (bus.StreamStatus, error) {
					hold(ctx, sid)
					return list()
				},
				EvidenceStatus: func(_ context.Context, subject string, status bus.StreamStatus) (bus.StreamStatus, error) {
					if subject == e.contextSubject() {
						indexed.Add(1)
					}
					return status, nil
				},
			}})
			olderSeq := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: e.sid, ContextID: e.ctx})
			capturedSeq := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: b.sid, ContextID: b.ctx})
			request := b.registerRequest(alphaTopic)
			request = acknowledging(request, challenged(t, "the target's first registration", b.registerWith(request)).Challenge)
			armed.Store(true)
			pending := askContextAsync[listenerwire.CatchupRegisterResult](b, listenerwire.CatchupVerbRegister, encode(t, request))
			testwait.Receive(t, "the committed target registration before its first-watermark listing", held)
			head := landedHead(t, r, b)
			if head.Value == nil || head.Value.Registration.ID != request.Change || head.Value.Registration.ContextRetirementPair == nil {
				t.Fatalf("the target reached its first-watermark listing with head %+v, want its confirmed registration", head)
			}
			registration := head.Value.Registration
			captured := registration.Watermark
			pair := registration.ContextRetirementPair
			if captured.Seq != capturedSeq || olderSeq == 0 || olderSeq >= captured.Seq || captured.At.IsZero() {
				t.Fatalf("the target captured %+v after sibling copy %d and target copy %d, want the target copy strictly above a nonzero sibling copy", captured, olderSeq, capturedSeq)
			}
			original := native.ContextCommitAnswer{
				Change: request.Change, Seq: pair.Seq, RegistrationSeq: pair.Seq,
				RegistrationStream: pair.Stream, Watermark: captured.ContextWatermark,
			}
			pauseHeadSource(t, r, 1)
			creation := r.writer.WriteHead(e.sid, e.ctx, listenerwire.CatchupContextCreation{Create: true}, 0)
			assertHeld := func(what string) {
				t.Helper()
				awaitHeadSourcePaused(t, r, 1, true)
				if h := r.writer.Head(e.sid, e.ctx); h.Revision != creation || h.Creation == nil || !h.Creation.Create || h.Value != nil {
					t.Fatalf("%s found sibling head %+v, want the held creation at %d", what, h, creation)
				}
				if records := r.writer.Records(e.sid, e.ctx); len(records) != 0 {
					t.Fatalf("%s found sourced sibling records %+v while the creation is held", what, records)
				}
			}
			assertHeld("the fixture before the registration answer")
			olderAt := captured.At.Add(-time.Hour)
			wantSeq, wantAt := uint64(0), time.Time{}
			if position != "missing_position" {
				seq, at := olderSeq, olderAt
				if position == "undated_position" {
					seq, at = 0, time.Time{}
				}
				r.writer.Position(e.sid, e.ctx, native.NativePosition{MailboxStreamID: captured.MailboxStreamID, AccountedSeq: seq, AccountedAt: at})
				if position == "usable_position" {
					wantSeq, wantAt = olderSeq, olderAt
				}
			}
			checkWatermark := func(what string, seq uint64, at time.Time) {
				t.Helper()
				if indexed.Swap(0) == 0 {
					t.Errorf("%s did not reach the held sibling's empty source index", what)
				}
				if seq != wantSeq || !at.Equal(wantAt) {
					t.Errorf("%s answered first watermark %d at %s, want %d at %s", what, seq, at, wantSeq, wantAt)
				}
				assertHeld(what)
			}
			release()
			got := testwait.Receive(t, "the first registration answer beside the held sibling creation", pending)
			if got.err != nil {
				t.Fatal(got.err)
			}
			first := admitted(t, "the first registration answer beside the held sibling creation", got.answer)
			if !sameCommit(first.Commit, original) || first.MailboxStreamID != captured.MailboxStreamID {
				t.Errorf("the first answer changed the committed registration: %+v, want %+v under %s", first, original, captured.MailboxStreamID)
			}
			checkWatermark("the first registration answer", first.AccountedSeq, first.AccountedAt)
			if later := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: b.sid, ContextID: b.ctx}); later <= captured.Seq {
				t.Fatalf("the later mailbox copy is at %d, want past captured tail %d", later, captured.Seq)
			}
			clock.set(captured.At.Add(time.Minute))
			revision, before := r.writer.Head(b.sid, b.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			retry := admitted(t, "the retry beside the held sibling creation", b.registerWith(retryOf(request)))
			if !sameCommit(retry.Commit, original) || retry.MailboxStreamID != captured.MailboxStreamID {
				t.Errorf("the retry changed the committed registration: %+v, want %+v under %s", retry, original, captured.MailboxStreamID)
			}
			checkWatermark("the registration retry", retry.AccountedSeq, retry.AccountedAt)
			committedNothing(t, r, b, "the registration retry beside the held sibling creation", revision, before)
			tail := registeredTail(t, "the tail check beside the held sibling creation", b.tailCheck()).Registration
			if tail.Change != original.Change || tail.Seq != original.RegistrationSeq || tail.Stream != original.RegistrationStream ||
				tail.Watermark.MailboxStreamID != captured.MailboxStreamID || tail.Watermark.Seq != captured.Seq || !tail.Watermark.At.Equal(captured.At) {
				t.Errorf("the tail check changed the committed registration: %+v, want %+v under %s", tail, original, captured.MailboxStreamID)
			}
			checkWatermark("the tail check", tail.AccountedSeq, tail.AccountedAt)
		})
	}
}
