package nativeclient_test

import (
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// Rule 1, frame acceptance: a live message the decoder refuses is dropped and counted with the
// FrameError's reason, and never reaches the host. The bug it catches is a client that takes any
// message on its live subject as a frame: an injected PubAck (a body with no header), a frame
// whose Nats-Stream is ENVOY_NOTIFICATIONS, a service frame that carries Nats-TTL, a frame that
// lacks Nats-Last-Sequence. Each case would be delivered without the rule, as its control shows,
// and a republished frame keeps the stored copy's Nats-TTL, which no service frame may carry.
func TestALiveMessageTheDecoderRefusesIsDroppedAndCountedWithItsReason(t *testing.T) {
	t.Parallel()
	alter := func(msg message, edit func(map[string][]string)) message {
		h := maps.Clone(msg.header)
		edit(h)
		return message{header: h, data: msg.data}
	}
	cases := []struct {
		name   string
		msg    func(r *rig, id string) message
		reason string
	}{
		{"an injected PubAck", func(*rig, string) message {
			return message{data: []byte(`{"stream":"ENVOY_MAILBOXES","seq":4}`)}
		}, native.RefusalMissingHeader},
		{"a frame naming ENVOY_NOTIFICATIONS", func(r *rig, _ string) message {
			return alter(r.liveCopy(4, 3), func(h map[string][]string) { h[native.HeaderNatsStream] = []string{"ENVOY_NOTIFICATIONS"} })
		}, native.RefusalInvalidHeader},
		{"a catch-up frame with Nats-TTL", func(r *rig, id string) message {
			return alter(r.catchCopy(id, r.mailbox, 4, 3), func(h map[string][]string) { h[native.HeaderNatsTTL] = []string{native.FanoutCopyTTL} })
		}, native.RefusalForbiddenHeader},
		{"a frame with no Nats-Last-Sequence", func(r *rig, _ string) message {
			return alter(r.liveCopy(4, 3), func(h map[string][]string) { delete(h, native.HeaderNatsLastSequence) })
		}, native.RefusalMissingHeader},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(3))
			read := r.connect(3)
			id := read.Request.RequestID
			effects := r.live(tc.msg(r, id))
			none[nativeclient.Deliver](t, effects)
			if c := one[nativeclient.Count](t, effects); c.Reason != nativeclient.CountFrameRefused || c.Detail != tc.reason {
				t.Fatalf("count %+v, want %s with %s", c, nativeclient.CountFrameRefused, tc.reason)
			}
			if v := r.view(); len(v.Live) != 0 || v.MailboxSeq != 3 {
				t.Fatalf("the refused frame changed the context: %+v", v)
			}
			// The control: the catch-up frame the cases alter is delivered as it is.
			one[nativeclient.Deliver](t, r.live(r.catchCopy(id, r.mailbox, 4, 3)))
		})
	}
	t.Run("the control: a republished frame with Nats-TTL", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		r.settle()
		msg := r.liveCopy(4, 3)
		if ttl := msg.header[native.HeaderNatsTTL]; len(ttl) != 1 || ttl[0] != native.FanoutCopyTTL {
			t.Fatalf("the republished frame carries Nats-TTL %q, want the copy's %s", ttl, native.FanoutCopyTTL)
		}
		one[nativeclient.Deliver](t, r.live(msg))
	})
}

// Rule 1, frame acceptance: a frame is taken only from a mailbox the context may read, its own or
// another of its session; any other is dropped and counted, is not dead-lettered and moves no
// position. The bug it catches is a client that hands the host a frame of another session's
// mailbox, or of a role mailbox the session does not hold, because its headers decode, or that
// takes it as a permanent refusal, whose dead letter and position write record mail the context
// may not read.
func TestAFrameOfAMailboxTheContextMayNotReadIsDroppedAndCounted(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	read := r.connect(3)
	id := read.Request.RequestID

	otherSession, err := native.SessionMailboxSubject("s2", r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	effects := r.live(republished(t, copyHeader(t, otherSession, streamA, 4), otherSession, 4, 3, envelopeBody(t, 4)))
	none[nativeclient.Deliver](t, effects)
	none[nativeclient.SendDeadLetter](t, effects)
	none[nativeclient.WritePosition](t, effects)
	wantCounts(t, effects, nativeclient.CountWrongMailbox)

	role, err := native.RoleMailboxSubject("INFRA", "controller")
	if err != nil {
		t.Fatal(err)
	}
	roleCopy, err := native.BuildRoleCopyHeader(native.RoleCopy{
		OriginSubject: originTopic, Sender: "s9", PublicationID: native.MsgIDPublicationID("p"), OriginProject: "INFRA",
		MailboxSubject: role, MailboxStreamID: streamA, Predecessor: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	effects = r.live(serviceFrame(t, roleCopy.Map(), role, 4, streamA, id, 3, envelopeBody(t, 4)))
	none[nativeclient.Deliver](t, effects)
	none[nativeclient.SendDeadLetter](t, effects)
	none[nativeclient.WritePosition](t, effects)
	wantCounts(t, effects, nativeclient.CountWrongMailbox)

	// The control: a sibling context's mailbox of the same session is one the context may read.
	r2 := newRig(t, withPosition(3, 3))
	merged := r2.connect(3)
	if merged.Request.ReadSeq == nil {
		t.Fatalf("a context before its activation point reads its merged view, got %+v", merged.Request)
	}
	d := one[nativeclient.Deliver](t, r2.live(r2.catchCopy(merged.Request.RequestID, r2.siblingMailbox, 4, 3)))
	if d.Copy.MailboxSubject != r2.siblingMailbox {
		t.Fatalf("delivered %+v, want the sibling mailbox's copy", d.Copy)
	}
}

// Rule 1, frame acceptance: a copy whose body does not decode as an envelope never reaches the
// host and never counts as handled: it is a permanent refusal, counted and dead-lettered with the
// reason envelope_refused and its decoder's error, and the position waits for the dead letter. The
// bug it catches is a client that hands the host a copy whose body is not an envelope, which no
// host can show, or one that drops it in silence, so a catch-up read that meets it stalls for ever
// on a chain that never passes it.
func TestACopyWhoseBodyIsNoEnvelopeIsAPermanentRefusal(t *testing.T) {
	t.Parallel()
	for name, body := range map[string][]byte{
		"not JSON":             []byte("not json"),
		"an envelope invalid":  []byte(`{"event_id":"e"}`),
		"a body of no content": nil,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(3))
			r.settle()
			effects := r.live(republished(t, copyHeader(t, r.mailbox, streamA, 4), r.mailbox, 4, 3, body))
			none[nativeclient.Deliver](t, effects)
			none[nativeclient.WritePosition](t, effects)
			wantCounts(t, effects, nativeclient.CountEnvelopeRefused)
			dl := one[nativeclient.SendDeadLetter](t, effects).Request
			if dl.MailboxSeq != 4 || dl.Reason != nativeclient.CountEnvelopeRefused || dl.Detail == "" {
				t.Fatalf("dead letter %+v, want copy 4 refused as envelope_refused with its error", dl)
			}
		})
	}
}

// Rule 2, identity: until a tail answer to a request sent after the subscription holds the
// mailbox_stream_id, every frame waits in the live buffer: none is discarded by its sequence, none
// is taken by its predecessor, none reaches the host. The bug it catches is a client that trusts
// the stream identity its stored position names and drops frame 2 as a duplicate, or delivers
// frame 4, before it knows that identity is current.
func TestAFrameWaitsUntilATailAnswerAfterTheSubscriptionNamesItsIdentity(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	tail := r.subscribe()
	for _, msg := range []message{r.liveCopy(2, 1), r.liveCopy(4, 3)} {
		effects := r.live(msg)
		if len(effects) != 0 {
			t.Fatalf("a frame before the tail answer had effects: %s", show(effects))
		}
	}
	if v := r.view(); !slices.Equal(v.Live, []uint64{2, 4}) || v.Held != "" {
		t.Fatalf("view %+v, want both frames waiting and no identity held", v)
	}

	read := one[nativeclient.SendCatchup](t, r.tailOK(tail, streamA, 4))
	if got := read.Request.MailboxSeq; got == nil || *got != 3 {
		t.Fatalf("catch-up %+v, want its own mailbox from mailbox_seq 3", read.Request)
	}
	id := read.Request.RequestID
	_, effects := r.handled(r.live(r.catchCopy(id, r.mailbox, 4, 3)))
	effects = append(effects, r.readDone(id, 4, 4)...)
	// The read handled 4; both live frames are now behind the position.
	wantCounts(t, effects, nativeclient.CountDuplicate, nativeclient.CountDuplicate)
	if v := r.view(); len(v.Live) != 0 || v.MailboxSeq != 4 || v.Repeats != 2 {
		t.Fatalf("view %+v, want both live frames dropped as duplicates at mailbox_seq 4", v)
	}
}

// Rule 2, identity: a frame that names an identity the context does not hold waits and starts at
// most one tail read; a frame that arrived before that request was sent is decided by its answer,
// and one that arrived after it waits for a tail read of its own. Each frame an answer decides is
// dropped and counted with no use of its sequence, and the frames behind it go on. The bug it
// catches is a client that drops a wrongly stamped frame by its sequence, sends a tail read for
// every such frame, or takes a later frame as decided by an answer sent before it arrived.
func TestAFrameOfAnotherIdentityStartsOneTailReadAndTheAnswerDecidesIt(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	r.settle()

	first := one[nativeclient.SendTail](t, r.live(r.liveCopyOf("forged", 10, 9)))
	second := r.live(r.liveCopyOf("forged", 11, 10))
	none[nativeclient.SendTail](t, second)
	held := r.live(r.liveCopy(4, 3))
	if len(second) != 0 || len(held) != 0 {
		t.Fatalf("frames behind an undecided frame had effects: %s%s", show(second), show(held))
	}

	// The answer decides the frame that started it; the second arrived after the request was sent,
	// so it starts the one tail read of its own.
	effects := r.tailOK(first.Request.RequestID, streamA, 11)
	wantCounts(t, effects, nativeclient.CountWrongIdentity)
	next := one[nativeclient.SendTail](t, effects)
	none[nativeclient.Deliver](t, effects)

	effects = r.tailOK(next.Request.RequestID, streamA, 11)
	wantCounts(t, effects, nativeclient.CountWrongIdentity)
	d := one[nativeclient.Deliver](t, effects)
	if d.Copy.MailboxSeq != 4 {
		t.Fatalf("delivered %+v, want the held identity's frame 4", d.Copy)
	}
}

// Rule 2, identity: a tail answer naming a new identity takes the stream_replaced path before any
// frame's sequence is used: the host is shown a stream_replaced gap, the watermark and the source
// pair are void, and the view starts again from the new stream's first copy, mailbox_seq and
// read_seq 0 under the new identity. The bugs it catches are a client that applies the old
// stream's sequence space to the new one and drops the new stream's copy 3 as a duplicate of the
// old copy 3, and one that keeps the old stream's source pair, which skips the new stream's copies
// by an old sequence.
func TestANewIdentityTakesTheStreamReplacedPathBeforeAnySequenceIsUsed(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(7))
	tail := r.subscribe()
	if effects := r.live(r.liveCopyOf(streamB, 3, 2)); len(effects) != 0 {
		t.Fatalf("a frame before the tail answer had effects: %s", show(effects))
	}

	effects := r.tailOK(tail, streamB, 9)
	gap := one[nativeclient.ReportGap](t, effects)
	if gap.Gap.Kind != native.GapKindStreamReplaced || gap.Gap.MailboxStreamID != streamB {
		t.Fatalf("gap %+v, want stream_replaced under %s", gap.Gap, streamB)
	}
	none[nativeclient.SendCatchup](t, effects)
	none[nativeclient.Deliver](t, effects)
	wantCounts(t, effects)

	w := one[nativeclient.WritePosition](t, r.host(gap.Ticket, nativeclient.HostApplied))
	p := w.Position
	if p.MailboxStreamID != streamB || p.MailboxSeq != 0 || p.ReadSeq != 0 || p.AccountedSeq != 0 || !p.AccountedAt.IsZero() || p.Outcome != native.OutcomeGap {
		t.Fatalf("position %+v, want the view restarted at 0 under %s with a void watermark", p, streamB)
	}
	if p.SourceStreamID != "" || p.SourceSeq != 0 {
		t.Fatalf("position %+v, want the old stream's source pair void under %s", p, streamB)
	}
	read := one[nativeclient.SendCatchup](t, r.written(w.Write))
	if read.Request.MailboxStreamID != streamB || read.Request.ReadSeq == nil || *read.Request.ReadSeq != 0 {
		t.Fatalf("catch-up %+v, want the merged view of %s from 0 until the rebuild_complete marker", read.Request, streamB)
	}
	if v := r.view(); !slices.Equal(v.Live, []uint64{3}) {
		t.Fatalf("view %+v, want frame 3 still waiting, never dropped by the old sequence", v)
	}
}

// replacedReport is the one stream_replaced report among effects of lane mailbox: a role mailbox's
// subject, or "" for the context's own.
func replacedReport(t *testing.T, effects []nativeclient.Effect, mailbox string) nativeclient.ReportGap {
	t.Helper()
	reports := slices.DeleteFunc(all[nativeclient.ReportGap](effects), func(g nativeclient.ReportGap) bool {
		return g.Gap.Kind != native.GapKindStreamReplaced || g.Gap.MailboxSubject != mailbox
	})
	if len(reports) != 1 {
		t.Fatalf("%d stream_replaced reports of mailbox %q, want one, among %s", len(reports), mailbox, show(effects))
	}
	return reports[0]
}

// The host's success for one identity's stream_replaced gap moves a lane to that identity alone.
// The host holds the report of streamB, which the heartbeat's tail check named, when a later check
// names streamC, after a reconnect or after a live frame of streamC. Its success for streamB then
// moves no position and starts no read: the lane reports streamC first, and is bound to streamC
// only once the host holds that report too.
// Where the tail names streamB again before the host answers, that answer binds the lane to streamB
// with no second report. Each run answers one lane, the context's own mailbox or a role mailbox.
// Catches: a machine that takes the host's answer as the answer for whichever identity is owed by
// then, so the position names a stream whose replacement the host never took and no report of it
// goes out, and one that drops the answer for an identity that is owed again.
func TestTheHostsAnswerForOneIdentityBindsNoLaneToALaterOne(t *testing.T) {
	t.Parallel()
	const streamC = "mbx-c"
	reconnected := func(r *roleRig, stream string) {
		r.t.Helper()
		_, tail := r.reconnect()
		none[nativeclient.ReportGap](r.t, r.tailOK(tail, stream, 1))
	}
	for _, tc := range []struct {
		name  string
		later func(r *roleRig)
		owed  string
	}{
		{"a tail check after a reconnect names another", func(r *roleRig) { reconnected(r, streamC) }, streamC},
		{"a tail check after a live frame names another", func(r *roleRig) {
			tail := one[nativeclient.SendTail](r.t, r.live(r.liveCopyOf(streamC, 1, 0))).Request.RequestID
			none[nativeclient.ReportGap](r.t, r.tailOK(tail, streamC, 1))
		}, streamC},
		{"a later tail check names the first again", func(r *roleRig) { reconnected(r, streamC); reconnected(r, streamB) }, streamB},
	} {
		for _, lane := range []string{"the context's own mailbox", "a role mailbox"} {
			t.Run(tc.name+"/"+lane, func(t *testing.T) {
				t.Parallel()
				r := newRoleRig(t, 10)
				r.connect()
				mailbox, bound := "", func() string { return r.view().MailboxStreamID }
				if lane == "a role mailbox" {
					mailbox, bound = r.subject, func() string { return r.roleView().MailboxStreamID }
				}
				beat := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat))).Request.RequestID
				report := replacedReport(t, r.tailOK(beat, streamB, 1), mailbox)
				if report.Gap.MailboxStreamID != streamB {
					t.Fatalf("precondition: report %+v, want streamB's", report.Gap)
				}
				tc.later(r)
				effects := r.host(report.Ticket, nativeclient.HostApplied)
				if tc.owed == streamC {
					if got := bound(); got != streamA {
						t.Fatalf("the host's answer for %s bound the lane to %q, want %s until the host holds the report of %s", streamB, got, streamA, streamC)
					}
					none[nativeclient.WritePosition](t, effects)
					none[nativeclient.SendCatchup](t, effects)
					none[nativeclient.SendRoleCatchup](t, effects)
					if report = replacedReport(t, effects, mailbox); report.Gap.MailboxStreamID != streamC {
						t.Fatalf("report %+v after the answer for %s, want the one of %s", report.Gap, streamB, streamC)
					}
					effects = r.host(report.Ticket, nativeclient.HostApplied)
				}
				none[nativeclient.ReportGap](t, effects)
				if got := bound(); got != tc.owed {
					t.Fatalf("the lane is bound to %q, want %s, whose report the host holds", got, tc.owed)
				}
				if mailbox != "" {
					if read := one[nativeclient.SendRoleCatchup](t, effects); read.Request.Position != 10 {
						t.Fatalf("role read %+v, want the mailbox from its committed position 10", read.Request)
					}
					return
				}
				w := one[nativeclient.WritePosition](t, effects)
				if w.Position.MailboxStreamID != tc.owed || w.Position.MailboxSeq != 0 {
					t.Fatalf("position %+v, want the view restarted at 0 under %s", w.Position, tc.owed)
				}
				one[nativeclient.SendCatchup](t, r.written(w.Write))
			})
		}
	}
}

// A tail check that names streamB costs a lane bound to streamA no copy when a later one names
// streamA again before the host has answered, with no reconnect: a live frame of streamB starts the
// first check, and a role frame of streamA that its mailbox passed before starts the second. In the
// first run streamB cuts the lane's read, drops the live copy that waits for it, and has its report
// with the host, whose late answer then moves the lane nowhere and writes nothing; the lane reads
// again from its position. In the second it drops the copy that waits behind the one with the host,
// and the lane reads past that one once the host has answered it. In each run the host gets both
// copies, once each and in stored order, with no later frame of them. Each run goes on the context's
// own mailbox and on a role mailbox. Catches: a machine that ends a lane's read or drops its frames
// for an identity that never takes effect and starts no read when the held identity is named again,
// so a stored copy waits for a reconnect or a later frame; one that restores only a read it cut;
// and one that takes the late answer as the lane's move to streamB.
func TestAnIdentityThatDoesNotLastCostsNoLaneACopy(t *testing.T) {
	t.Parallel()
	// shortLived has the tail name streamB and then streamA, and returns what streamB called for.
	shortLived := func(r *roleRig) []nativeclient.Effect {
		r.t.Helper()
		effects := r.tailOK(one[nativeclient.SendTail](r.t, r.live(r.liveCopyOf(streamB, 1, 0))).Request.RequestID, streamB, 1)
		r.tailOK(one[nativeclient.SendTail](r.t, r.live(r.liveRole(roleCopy(10, 5)))).Request.RequestID, streamA, 16)
		return effects
	}
	for _, role := range []bool{false, true} {
		// start is a connected rig with the lane's two live copies, each stored after the last.
		start := func(t *testing.T) (r *roleRig, first, second message, mailbox string) {
			t.Helper()
			r = newRoleRig(t, 10)
			r.connect()
			r.holdReads = true
			if !role {
				return r, r.liveCopy(4, 3), r.liveCopy(5, 4), ""
			}
			r.items = []stored{roleCopy(15, 10), roleCopy(16, 15)}
			return r, r.liveRole(r.items[0]), r.liveRole(r.items[1]), r.subject
		}
		// wantBoth carries out effects, serves the read of the lane they send, and requires that the
		// host was shown both copies.
		wantBoth := func(r *roleRig, effects []nativeclient.Effect) {
			r.t.Helper()
			want := []string{"copy 15", "copy 16"}
			r.holdReads = !role
			effects = r.run(effects)
			if !role {
				want = []string{"session copy 4", "session copy 5"}
				read := one[nativeclient.SendCatchup](r.t, effects).Request
				for seq := cursorOf(read) + 1; seq <= 5; seq++ {
					r.run(r.live(r.catchCopy(read.RequestID, r.mailbox, seq, seq-1)))
				}
				r.run(r.readDone(read.RequestID, 5, 5))
			}
			if !slices.Equal(r.rec.shown, want) {
				r.t.Fatalf("the host was shown %q, want %q", r.rec.shown, want)
			}
		}
		lane := map[bool]string{false: "the context's own mailbox", true: "a role mailbox"}[role]
		t.Run("a copy that waits for a read/"+lane, func(t *testing.T) {
			t.Parallel()
			r, _, second, mailbox := start(t)
			none[nativeclient.Deliver](t, r.live(second))
			report := replacedReport(t, shortLived(r), mailbox)
			late := r.host(report.Ticket, nativeclient.HostApplied)
			none[nativeclient.WritePosition](t, late)
			none[nativeclient.ReportGap](t, late)
			if v, rv := r.view(), r.roleView(); v.MailboxStreamID != streamA || v.MailboxSeq != 3 || rv.MailboxStreamID != streamA || rv.Passed != 10 {
				t.Fatalf("after the late answer for %s the view is %+v and the role view %+v, want both lanes under %s at 3 and 10", streamB, v, rv, streamA)
			}
			wantBoth(r, late)
		})
		t.Run("a copy behind the one with the host/"+lane, func(t *testing.T) {
			t.Parallel()
			r, first, second, _ := start(t)
			d := one[nativeclient.Deliver](t, r.live(first))
			none[nativeclient.Deliver](t, r.live(second))
			shortLived(r)
			wantBoth(r, r.host(d.Ticket, r.handle(d.Copy)))
		})
	}
}

// Rule 3, the live buffer: the buffer is bounded; the frame that would pass its bound discards
// every buffered frame, each counted, and the context reads again from its durable position. The
// bug it catches is a buffer with no bound, or one that drops the overflow in silence and never
// reads those copies back.
func TestAFullLiveBufferDiscardsItsFramesAndReadsAgainFromThePosition(t *testing.T) {
	t.Parallel()
	t.Run("frames", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3), func(cfg *nativeclient.Config) { cfg.BufferFrames = 2 })
		r.settle()
		// The host holds copy 4, so the frames behind it wait in the buffer.
		d := one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
		r.live(r.liveCopy(5, 4))
		r.live(r.liveCopy(6, 5))
		effects := r.live(r.liveCopy(7, 6))
		wantCounts(t, effects, nativeclient.CountBufferOverflow, nativeclient.CountBufferOverflow, nativeclient.CountBufferOverflow)
		if v := r.view(); len(v.Live) != 0 || !v.Reading {
			t.Fatalf("view %+v, want an empty buffer and a read wanted", v)
		}
		// The read starts from the position once the host's copy is durable.
		w := one[nativeclient.WritePosition](t, r.host(d.Ticket, nativeclient.HostApplied))
		read := one[nativeclient.SendCatchup](t, r.written(w.Write))
		if got := read.Request.MailboxSeq; got == nil || *got != 4 {
			t.Fatalf("catch-up %+v, want its own mailbox from the durable mailbox_seq 4", read.Request)
		}
	})
	t.Run("bytes", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, nil)
		big := r.liveCopy(4, 3)
		size := len(big.data)
		for name, values := range big.header {
			for _, v := range values {
				size += len(name) + len(v)
			}
		}
		r = newRig(t, activatedAt(3), func(cfg *nativeclient.Config) { cfg.BufferBytes = size - 1 })
		r.subscribe()
		wantCounts(t, r.live(r.liveCopy(4, 3)), nativeclient.CountBufferOverflow)
		if v := r.view(); len(v.Live) != 0 || !v.Reading {
			t.Fatalf("view %+v, want an empty buffer and a read wanted", v)
		}
	})
}
