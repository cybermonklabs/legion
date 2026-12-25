package nativeclient_test

import (
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func TestAFirstWriteThatFindsAnotherIdentityAndPairDropsTheForeignWatermark(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	effects := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
	tail := one[nativeclient.SendTail](t, effects).Request.RequestID
	reg := one[nativeclient.SendRegistration](t, effects).Request
	first := one[nativeclient.WritePosition](t, r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: r.ctx, RequestID: reg.RequestID,
		Result: &listenerwire.CatchupRegisterResult{Commit: commitOf(reg, registrationSeq, 12, r.now), MailboxStreamID: streamA, AccountedSeq: 7, AccountedAt: r.now}}))
	none[nativeclient.SendCatchup](t, r.tailOK(tail, streamA, 24))
	if v := r.view(); v.Held != streamA || v.MailboxStreamID != streamA || v.AccountedSeq != 7 || !v.AccountedAt.Equal(t0) {
		t.Fatalf("before the first-write conflict, view %+v, want identity A with watermark 7 at t0", v)
	}

	found := *positionAt(r.ctx, 20, 24)
	found.MailboxStreamID, found.RegistrationSeq, found.Repeats = streamB, earlierPair, 9
	effects = r.step(nativeclient.PositionFound{Now: r.now, Context: r.ctx, Write: first.Write, Position: found})
	reset := one[nativeclient.WritePosition](t, effects)
	if p := reset.Position; p.MailboxStreamID != streamB || p.MailboxSubject != r.mailbox || p.RegistrationSeq != registrationSeq || p.RegistrationStream != registrationStream || p.MailboxSeq != 20 || p.ReadSeq != 0 || p.SourceStreamID != sourceStream || p.SourceSeq != 20 || p.Repeats != 9 || p.Activated || p.Outcome != native.OutcomeRegistered {
		t.Fatalf("reconciled write %+v, want pair 5 under B from read_seq 0 with the found own floor, source and repeats kept", p)
	}
	if p := reset.Position; p.AccountedSeq != 0 || !p.AccountedAt.IsZero() {
		t.Fatalf("reconciled write kept a foreign watermark: %+v, want accounted_seq 0 and no accounted_at under B", p)
	}
	if v := r.view(); v.Held != "" {
		t.Fatalf("after finding identity B, held %q, want no identity before its fresh tail check", v.Held)
	}
	check := one[nativeclient.SendTail](t, effects).Request.RequestID
	none[nativeclient.SendCatchup](t, effects)
	none[nativeclient.SendCatchup](t, r.tailOK(check, streamB, 24))
	read := one[nativeclient.SendCatchup](t, r.written(reset.Write)).Request
	if read.MailboxSeq != nil || read.ReadSeq == nil || *read.ReadSeq != 0 || read.MailboxStreamID != streamB {
		t.Fatalf("read %+v, want the merged view of B from read_seq 0", read)
	}
}

func TestAnActivatedFoundRecordWaitsForItsAuthoritativeIdentityAndPair(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		identity string
		pair     native.ContextRetirementPair
	}{
		{"identity and pair agree", streamA, native.ContextRetirementPair{Seq: registrationSeq, Stream: registrationStream}},
		{"another registration sequence", streamA, native.ContextRetirementPair{Seq: 6, Stream: registrationStream}},
		{"another registration stream", streamA, native.ContextRetirementPair{Seq: registrationSeq, Stream: restoredStream}},
		{"another mailbox identity", streamB, native.ContextRetirementPair{Seq: registrationSeq, Stream: registrationStream}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, tail, first := startedWithNoRecord(t)
			none[nativeclient.SendCatchup](t, r.tailOK(tail, streamB, 13))
			found := *activatedPosition(r.ctx, 12)
			effects := r.step(nativeclient.PositionFound{Now: r.now, Context: r.ctx, Write: first.Write, Position: found})
			none[nativeclient.SendCatchup](t, effects)
			none[nativeclient.Deliver](t, effects)
			none[nativeclient.ReportGap](t, effects)
			if v := r.view(); v.Held != "" || v.MailboxStreamID != streamA || v.MailboxSeq != 12 || v.ReadSeq != 12 || v.SourceStreamID != sourceStream || v.SourceSeq != 12 {
				t.Fatalf("found record before the fresh tail: %+v, want identity A's confirmed floor and source with no held identity", v)
			}
			check := one[nativeclient.SendTail](t, effects).Request.RequestID

			registration := r.registrationOf(r.ctx)
			if tc.pair != registration.ContextRetirementPair {
				registration = tailRegistrationOf(tc.pair, streamB, r.now)
				registration.AccountedSeq, registration.AccountedAt = 9, r.now
			}
			effects = r.step(nativeclient.TailAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupTailAnswer{
				RequestID: check,
				Result:    &listenerwire.CatchupTailResult{MailboxStreamID: tc.identity, TailSeq: 13, TailAt: r.now, Registration: registration},
			}})
			if tc.identity != streamA {
				none[nativeclient.SendCatchup](t, effects)
				gap := one[nativeclient.ReportGap](t, effects)
				if gap.Gap.Kind != native.GapKindStreamReplaced || gap.Gap.MailboxStreamID != streamB {
					t.Fatalf("gap %+v, want replacement by the authoritative identity B", gap)
				}
				reset, next := r.handled(effects)
				if p := reset.Position; p.Activated || p.MailboxStreamID != streamB || p.MailboxSeq != 0 || p.ReadSeq != 0 || p.SourceStreamID != "" || p.SourceSeq != 0 || p.AccountedSeq != 0 || !p.AccountedAt.IsZero() {
					t.Fatalf("replacement write %+v, want B from zero without the found record's activation, source or watermark", p)
				}
				read := one[nativeclient.SendCatchup](t, next).Request
				if read.MailboxSeq != nil || read.ReadSeq == nil || *read.ReadSeq != 0 || read.MailboxStreamID != streamB {
					t.Fatalf("read %+v, want B's merged view from zero", read)
				}
				return
			}
			if tc.pair != (native.ContextRetirementPair{Seq: registrationSeq, Stream: registrationStream}) {
				none[nativeclient.SendCatchup](t, effects)
				reset := one[nativeclient.WritePosition](t, effects)
				if p := reset.Position; p.Activated || p.RegistrationSeq != tc.pair.Seq || p.RegistrationStream != tc.pair.Stream || p.ReadSeq != 0 || p.MailboxSeq != 12 || p.MailboxStreamID != streamA || p.SourceStreamID != sourceStream || p.SourceSeq != 12 || p.AccountedSeq != 0 || !p.AccountedAt.IsZero() || p.Outcome != native.OutcomeRegistered {
					t.Fatalf("authoritative-pair write %+v, want pair %+v under A from read_seq 0, own floor and source kept, foreign watermark void", p, tc.pair)
				}
				effects = r.written(reset.Write)
				read := one[nativeclient.SendCatchup](t, effects).Request
				if read.MailboxSeq != nil || read.ReadSeq == nil || *read.ReadSeq != 0 || read.MailboxStreamID != streamA {
					t.Fatalf("read %+v, want A's merged view from zero after authoritative pair disagreement", read)
				}
				if v := r.view(); v.Held != streamA || v.Activated || v.RegistrationSeq != tc.pair.Seq || v.RegistrationStream != tc.pair.Stream {
					t.Fatalf("view %+v, want the authoritative pair %+v held under A without activation", v, tc.pair)
				}
				return
			}
			read := one[nativeclient.SendCatchup](t, effects).Request
			if read.MailboxSeq == nil || *read.MailboxSeq != 12 || read.ReadSeq != nil {
				t.Fatalf("read %+v, want the found record's own-mailbox cursor 12 after identity and pair agreement", read)
			}
			if v := r.view(); v.Held != streamA || !v.Activated || v.MailboxStreamID != streamA || v.RegistrationSeq != registrationSeq || v.RegistrationStream != registrationStream || v.MailboxSeq != 12 || v.ReadSeq != 12 {
				t.Fatalf("view %+v, want the activated found record under the agreed identity and pair", v)
			}
		})
	}
	t.Run("the connect tail predates the found record", func(t *testing.T) {
		t.Parallel()
		r, old, first := startedWithNoRecord(t)
		found := *activatedPosition(r.ctx, 12)
		effects := r.step(nativeclient.PositionFound{Now: r.now, Context: r.ctx, Write: first.Write, Position: found})
		none[nativeclient.SendCatchup](t, effects)
		fresh := one[nativeclient.SendTail](t, effects).Request.RequestID
		if fresh == old {
			t.Fatalf("identity tail reused request %s, want one sent after the first write found identity A", fresh)
		}
		before := r.view()
		if before.Held != "" || before.MailboxStreamID != streamA || before.MailboxSeq != 12 || before.ReadSeq != 12 || !before.Activated || before.RegistrationSeq != registrationSeq || before.RegistrationStream != registrationStream {
			t.Fatalf("view before the fresh tail %+v, want A's confirmed activated record with no held identity", before)
		}
		effects = r.tailOK(old, streamB, 13)
		wantCounts(t, effects, nativeclient.CountStaleAnswer)
		none[nativeclient.SendTail](t, effects)
		none[nativeclient.SendCatchup](t, effects)
		none[nativeclient.WritePosition](t, effects)
		none[nativeclient.Deliver](t, effects)
		none[nativeclient.ReportGap](t, effects)
		if v := r.view(); v.Held != before.Held || v.MailboxStreamID != before.MailboxStreamID || v.MailboxSeq != before.MailboxSeq || v.ReadSeq != before.ReadSeq || v.Activated != before.Activated || v.RegistrationSeq != before.RegistrationSeq || v.RegistrationStream != before.RegistrationStream || v.SourceStreamID != before.SourceStreamID || v.SourceSeq != before.SourceSeq || v.AccountedSeq != before.AccountedSeq || !v.AccountedAt.Equal(before.AccountedAt) {
			t.Fatalf("late connect tail changed the confirmed record: before %+v, after %+v", before, v)
		}

		pair := native.ContextRetirementPair{Seq: 6, Stream: registrationStream}
		registration := tailRegistrationOf(pair, streamB, r.now)
		registration.AccountedSeq, registration.AccountedAt = 9, r.now
		effects = r.step(nativeclient.TailAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupTailAnswer{
			RequestID: fresh,
			Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamA, TailSeq: 13, TailAt: r.now, Registration: registration},
		}})
		none[nativeclient.SendCatchup](t, effects)
		reset := one[nativeclient.WritePosition](t, effects)
		if p := reset.Position; p.MailboxStreamID != streamA || p.MailboxSeq != 12 || p.ReadSeq != 0 || p.Activated || p.RegistrationSeq != pair.Seq || p.RegistrationStream != pair.Stream || p.SourceStreamID != sourceStream || p.SourceSeq != 12 || p.AccountedSeq != 0 || !p.AccountedAt.IsZero() || p.Outcome != native.OutcomeRegistered {
			t.Fatalf("fresh identity tail wrote %+v, want its authoritative pair 6 under A with own floor/source kept and foreign watermark void", p)
		}
		read := one[nativeclient.SendCatchup](t, r.written(reset.Write)).Request
		if read.MailboxSeq != nil || read.ReadSeq == nil || *read.ReadSeq != 0 || read.MailboxStreamID != streamA {
			t.Fatalf("read %+v, want A's merged view from zero after the fresh tail's pair reset", read)
		}
		if v := r.view(); v.Held != streamA || v.Activated || v.RegistrationSeq != pair.Seq || v.RegistrationStream != pair.Stream {
			t.Fatalf("view %+v, want only the fresh tail's authoritative pair held under A without activation", v)
		}
	})
}

func TestAnActivatedFoundRecordKeepsTheReplacementRestoreBoundAcrossAPairReset(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	effects := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
	tail := one[nativeclient.SendTail](t, effects).Request.RequestID
	reg := one[nativeclient.SendRegistration](t, effects).Request
	first := one[nativeclient.WritePosition](t, r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: r.ctx, RequestID: reg.RequestID,
		Result: &listenerwire.CatchupRegisterResult{Commit: commitOf(reg, registrationSeq, 4, r.now), MailboxStreamID: streamA}}))
	through := uint64(10)
	none[nativeclient.ReportGap](t, r.tailRestored(tail, streamB, 12, &through))
	if v := r.view(); v.Held != streamB || v.MailboxStreamID != streamA || v.Activated {
		t.Fatalf("before the first-write conflict, view %+v, want the old position under A with restored B held", v)
	}

	found := *activatedPosition(r.ctx, 7)
	effects = r.step(nativeclient.PositionFound{Now: r.now, Context: r.ctx, Write: first.Write, Position: found})
	none[nativeclient.SendTail](t, effects)
	none[nativeclient.SendCatchup](t, effects)
	gap := one[nativeclient.ReportGap](t, effects)
	if gap.Gap.Kind != native.GapKindStreamReplaced || gap.Gap.MailboxStreamID != streamB {
		t.Fatalf("gap %+v, want replacement of the found activated A record by B", gap)
	}
	reset, effects := r.handled(effects)
	if p := reset.Position; p.MailboxStreamID != streamB || p.MailboxSeq != 0 || p.ReadSeq != 0 || p.Activated || p.SourceStreamID != "" || p.SourceSeq != 0 || p.AccountedSeq != 0 || !p.AccountedAt.IsZero() {
		t.Fatalf("replacement write %+v, want B from zero without A's activation, source or watermark", p)
	}
	read := one[nativeclient.SendCatchup](t, effects).Request
	if read.MailboxSeq != nil || read.ReadSeq == nil || *read.ReadSeq != 0 || read.MailboxStreamID != streamB {
		t.Fatalf("read %+v, want B's merged view from zero", read)
	}

	pair := native.ContextRetirementPair{Seq: 6, Stream: registrationStream}
	effects = r.live(serviceFrame(t, registrationMarkerHeader(streamB, pair.Seq), r.mailbox, 8, streamB, read.RequestID, 0, nil))
	effects = r.inForce(effects, pair, 0, t0)
	none[nativeclient.SendCatchup](t, effects)
	changed := one[nativeclient.WritePosition](t, effects)
	if p := changed.Position; p.MailboxStreamID != streamB || p.RegistrationSeq != pair.Seq || p.RegistrationStream != pair.Stream || p.MailboxSeq != 0 || p.ReadSeq != 0 || p.Activated || p.SourceStreamID != "" || p.SourceSeq != 0 || p.AccountedSeq != 0 || !p.AccountedAt.IsZero() || p.Outcome != native.OutcomeRegistered {
		t.Fatalf("pair-reset write %+v, want B's authoritative pair 6 from zero with no foreign source or watermark", p)
	}
	reread := one[nativeclient.SendCatchup](t, r.written(changed.Write)).Request
	if reread.MailboxSeq != nil || reread.ReadSeq == nil || *reread.ReadSeq != 0 || reread.MailboxStreamID != streamB {
		t.Fatalf("read %+v, want B's merged view from zero after the pair reset", reread)
	}
	r.restoredMarker(reread.RequestID, registrationMarkerHeader(streamB, pair.Seq), 8, 0, false)
	r.restoredSibling(reread.RequestID, 9, 8)
	if v := r.view(); v.MailboxSeq != 0 || v.ReadSeq != 9 || v.SourceStreamID != sourceStream || v.SourceSeq != 9 || v.Activated {
		t.Fatalf("view after sibling delivery %+v, want read_seq 9 and source 9 with own floor zero and no activation", v)
	}
	r.restoredMarker(reread.RequestID, registrationMarkerHeader(streamB, pair.Seq), 11, 9, true)
	if point, known := r.activation(); !known || point != 11 {
		t.Fatalf("activation %d, %t, want the new marker at 11 above restored_through 10", point, known)
	}
}
