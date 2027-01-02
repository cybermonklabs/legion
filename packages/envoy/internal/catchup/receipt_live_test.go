//go:build natslive

package catchup_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

func (h *mailHub) signsIn(l *login, copies int, sessions ...string) (signed []*mailSession, places [][]native.SessionPlace) {
	h.t.Helper()
	r := h.run(runsAs{old: h.box})
	for _, id := range sessions {
		s := l.of(id)
		s.signIn(ownTopic)
		h.fanoutReads(id)
		signed, places = append(signed, s), append(places, h.fills(id, copies))
	}
	require.NoError(h.t, r.stop(h.t))
	return signed, places
}

func counted(t *testing.T, what string, replicas ...*replica) (copies float64) {
	t.Helper()
	for _, r := range replicas {
		copies += r.metric(t, fmt.Sprintf("envoy_catchup_copies_total{what=%q}", what))
	}
	return copies
}

func TestAReceiptMovesThePlaceOnceAndForward(t *testing.T) {
	const answers = "test.answers"
	store := natsgrant.CatchupStore()
	store.Publish = append(store.Publish, answers)
	h := startMailHubWith(t, store, nil, everyone)
	l := h.login(everyone)
	written := func(id string) string { return recordsKey + "session." + id }

	for _, order := range []struct {
		name             string
		held, next, ends int
	}{
		{"the same receipt at two replicas", 3, 3, 3},
		{"the older one lands last", 1, 4, 4},
		{"the newer one lands last", 4, 1, 4},
	} {
		t.Run(order.name, func(t *testing.T) {
			signed, places := h.signsIn(l, 6, "ses_"+fmt.Sprint(order.held, "_", order.next))
			s, own := signed[0], places[0]
			var late func() placed
			first, held := h.standsStillBefore(written(s.id), func() { late = s.asksToConfirm(s.upTo(own[order.held])) })
			second := h.run(runsAs{old: h.box})
			require.Equal(t, own[order.next], s.confirms(s.upTo(own[order.next]))[s.id])
			held.Release()
			if got := late(); got.Refusal == nil {
				require.Equal(t, own[order.ends], got.Result.Places[s.id])
			}
			s.confirms(s.upTo(own[order.held]))
			require.Equal(t, own[order.ends].Seq, h.recordOf(s.id).Place.Seq, "the place never goes back")
			require.Equal(t, own[order.ends], s.confirms(s.upTo(own[order.next]))[s.id])
			require.Equal(t, seqsOf(own[order.ends+1:]), numbersOf(s.mail(nil)), "what is confirmed does not come again, and all else does")
			copies := counted(t, "confirmed", first, second)
			require.NoError(t, first.stop(t))
			require.NoError(t, second.stop(t))
			require.EqualValues(t, order.ends+1, copies, "each copy counts as confirmed once")
		})
	}

	t.Run("a write whose answer is lost", func(t *testing.T) {
		signed, places := h.signsIn(l, 6, "ses_unanswered")
		s, own := signed[0], places[0]
		network := testnats.StartProxy(t, h.store.URLs()[0])
		r := h.run(runsAs{url: network.URL(), old: h.box})
		info, err := h.stored.StreamInfo(recordsStream)
		require.NoError(t, err)
		lost := network.WithholdPublishAck(recordsStream, info.State.LastSeq+1)
		answer := s.asksToConfirm(s.upTo(own[2]))
		testwait.Receive(t, "the write to land without an answer", lost.Held())
		lost.Drop()
		if got := answer(); got.Refusal == nil {
			require.Equal(t, own[2], got.Result.Places[s.id])
		}
		require.Equal(t, own[2], s.confirms(s.upTo(own[2]))[s.id])
		require.Equal(t, own[2].Seq, h.recordOf(s.id).Place.Seq)
		require.NoError(t, r.stop(t))
	})

	t.Run("a write that lands and is refused", func(t *testing.T) {
		signed, places := h.signsIn(l, 6, "ses_refused")
		s, own := signed[0], places[0]
		_, err := h.admin.Subscribe(answers, func(msg *natsgo.Msg) {
			_, _ = h.admin.RequestMsg(&natsgo.Msg{Subject: written(s.id), Header: msg.Header, Data: msg.Data}, 5*time.Second)
			_ = msg.Respond([]byte(`{"error":{"code":400,"err_code":10071,"description":"wrong last sequence"}}`))
		})
		require.NoError(t, err)
		h.store.AwaitInterest(t, answers)
		relay := testnats.StartUnansweredRelayOn(t, h.store.URLs()[0], written(s.id))
		r := h.run(runsAs{url: relay.URL(), old: h.box})
		relay.Misdirect(0, 1, answers)
		if got := s.asksToConfirm(s.upTo(own[2]))(); got.Refusal == nil {
			require.Equal(t, own[2], got.Result.Places[s.id])
		}
		require.NotZero(t, relay.Sent())
		require.Equal(t, own[2].Seq, h.recordOf(s.id).Place.Seq)
		require.Equal(t, own[2], s.confirms(s.upTo(own[1]))[s.id])
		require.NoError(t, r.stop(t))
	})

	t.Run("what the host has handled goes forward too", func(t *testing.T) {
		signed, places := h.signsIn(l, 6, "ses_handled")
		s, own := signed[0], places[0]
		r := h.run(runsAs{old: h.box})
		handled := func(at int) *native.SessionHandled {
			return &native.SessionHandled{LogID: h.logName(), LogSeq: own[at].LogSeq, MessageID: fmt.Sprintf("%064d", at)}
		}
		confirms := func(place, to int) {
			t.Helper()
			request := s.upTo(own[place])
			request.Handled = handled(to)
			s.confirms(request)
		}
		confirms(1, 4)
		confirms(2, 3)
		require.Equal(t, handled(4), s.mail(nil).HostHandled)
		require.Equal(t, own[2].Seq, h.recordOf(s.id).Place.Seq)
		s.confirms(native.SessionReceiptRequest{Handled: handled(5)})
		require.Equal(t, handled(5), s.mail(nil).HostHandled)
		require.Nil(t, s.mail(map[string]uint64{s.id: 0}).HostHandled, "only the first page of a connection has it")
		require.NoError(t, r.stop(t))
	})

	t.Run("under rights that have changed since", func(t *testing.T) {
		signed, places := h.signsIn(l, 6, "ses_rights")
		s, own := signed[0], places[0]
		r := h.run(runsAs{old: h.box})
		s.confirms(s.upTo(own[1]))
		h.changeRecord(s.id, func(record *stores.Session) {
			gaps, err := stores.EncodeGaps([]stores.StoredGap{{ID: newRequestID(), Kind: native.SessionMailGapKindLost, Session: s.id, MailboxID: h.mailName(), Since: 1, Noted: true}})
			require.NoError(t, err)
			record.Gaps = gaps
		})
		told := h.gaps(s.id)[0]
		scope := fullScope
		scope.Projects = []string{"ALPHA", "BETA"}
		wider := s.with(scope)
		listed := h.lastEntry(s.id)
		wider.insists(native.SessionListStatusStored, startOn(&native.SessionListBase{LogID: h.logName(), ListSeq: listed.seq, Write: listed.Write}), r)
		h.fanoutReads(s.id)

		late := s.upTo(own[4])
		late.Handled = &native.SessionHandled{LogID: h.logName(), LogSeq: own[4].LogSeq, MessageID: fmt.Sprintf("%064d", 4)}
		late.Gaps = []native.SessionGapID{{Session: s.id, GapID: told.ID}}
		require.Equal(t, own[1], s.confirms(late)[s.id], "a receipt under older rights moves no place")
		require.Empty(t, h.gaps(s.id), "the rest of it counts")
		require.Equal(t, late.Handled, wider.mail(nil).HostHandled)
		require.Equal(t, own[4], wider.confirms(s.upTo(own[4]))[s.id])
		require.NoError(t, r.stop(t))
	})

	t.Run("a receipt that names no place of a replaced session", func(t *testing.T) {
		signed, places := h.signsIn(l, 3, "ses_heir", "ses_gone")
		heir, own, gone := signed[0], places[0], places[1]
		const id = "ses_gone"
		h.handsOver(id, heir.id)
		r := h.run(runsAs{old: h.box})
		p := heir.program(r)
		p.reads()
		require.Equal(t, seqsOf(gone), p.got[id])
		stands := heir.confirms(heir.upTo(own[2]))
		require.Equal(t, own[2], stands[heir.id])
		require.Contains(t, stands, id)
		require.Zero(t, stands[id].Seq)
		require.Empty(t, h.recordOf(id).OthersPlace, "a place that the receipt does not name does not begin")

		p.connects()
		p.reads()
		require.Equal(t, seqsOf(gone), p.got[id], "nobody has confirmed them")
		require.Empty(t, p.got[heir.id])
		both := heir.upTo(own[2])
		both.Places[id] = gone[1]
		require.Equal(t, gone[1], heir.confirms(both)[id])
		require.Equal(t, gone[1], heir.confirms(heir.upTo(own[2]))[id], "nor does it go back")
		require.Zero(t, h.recordOf(id).Place.Seq, "the place of the session itself stays")

		p.connects()
		p.reads()
		require.Equal(t, seqsOf(gone[2:]), p.got[id])
		require.NoError(t, r.stop(t))
	})
}

func TestAReceiptAboveTheNewestCopyIsRefused(t *testing.T) {
	h := startMailHub(t, everyone)
	l := h.login(everyone)
	signed, places := h.signsIn(l, 4, "ses_a", "ses_b")
	s, own, other := signed[0], places[0], places[1]
	r := h.run(runsAs{old: h.box})
	s.confirms(s.upTo(own[0]))
	before := h.value("session." + s.id)
	gap := stores.StoredGap{ID: newRequestID(), Kind: native.SessionMailGapKindLost, Session: s.id, MailboxID: h.mailName(), Since: 1, Noted: true}
	h.changeRecord(s.id, func(record *stores.Session) {
		gaps, err := stores.EncodeGaps([]stores.StoredGap{gap})
		require.NoError(t, err)
		record.Gaps = gaps
	})
	beyond := func(place native.SessionPlace) native.SessionReceiptRequest {
		request := s.upTo(place)
		request.Handled = &native.SessionHandled{LogID: h.logName(), LogSeq: own[3].LogSeq, MessageID: fmt.Sprintf("%064d", 3)}
		request.Gaps = []native.SessionGapID{{Session: s.id, GapID: gap.ID}}
		return request
	}
	tooHigh := func() float64 { return r.metric(t, calledWith(native.SessionCallVerbReceipt, "too_high")) }

	early := h.stores(s.id, posted{})
	for i, place := range []native.SessionPlace{
		{Seq: early.Seq + 1000, LogID: h.logName(), LogSeq: early.LogSeq + 1000}, {Seq: other[3].Seq, LogID: h.logName(), LogSeq: other[3].LogSeq}, early,
	} {
		requireTryAgain(h, s.asksToConfirm(beyond(place))())
		require.Equal(t, before, h.value("session."+s.id), "the gap ends, and nothing else of the receipt is written")
		require.EqualValues(t, i+1, tooHigh())
	}
	stranger := beyond(own[1])
	stranger.Places["ses_b"] = other[3]
	require.Equal(t, map[string]native.SessionPlace{s.id: own[1]}, s.confirms(stranger), "the place of a mailbox that is not read counts for nothing")
	require.Zero(t, h.recordOf("ses_b").Place.Seq)

	h.rowNamesAll(s.id)
	require.Equal(t, early, s.confirms(beyond(early))[s.id], "fan-out's row names the copy now")

	elsewhere := beyond(early)
	elsewhere.MailboxID = "mail-z." + lossValue
	got := s.asksToConfirm(elsewhere)()
	require.NotNil(t, got.Refusal)
	require.Equal(t, native.SessionCallRefusal{Code: native.SessionCallRefusalOtherMailbox, MailboxID: h.mailName()}, *got.Refusal)
}

func (h *mailHub) requireHeardOnce(seq uint64, form string, reason native.DeadLetterReason) {
	t := h.t
	t.Helper()
	var records, notices []letter
	for _, each := range h.letters(native.DeadLetterPrefix) {
		stored, err := native.DecodeDeadLetter(each.Data)
		require.NoError(t, err)
		if stored.Identity.MailboxSeq != seq {
			continue
		}
		require.Equal(t, form, stored.Form)
		require.Equal(t, reason, stored.Reason)
		records = append(records, each)
	}
	require.Len(t, records, 1, "one record of the refused copy %d for the operator", seq)
	for _, each := range h.letters(native.NoticePrefix) {
		require.Empty(t, copyrules.LaneMessageRefusal(each.Subject, each.HeaderBlock), "each reader of the lane takes the notice")
		var told contracts.Envelope
		require.NoError(t, json.Unmarshal(each.Data, &told))
		require.Equal(t, contracts.LegacyAgentSubject(sentFrom), told.Topic)
		if "refusal.catchup."+told.EventID == records[0].id {
			require.Equal(t, "notice.catchup."+told.EventID, each.id)
			notices = append(notices, each)
		}
	}
	require.Len(t, notices, 1, "the sender of copy %d hears once", seq)
}

func TestARefusalTellsTheSender(t *testing.T) {
	hostRefused := native.DeadLetterReason{Kind: native.RefuseKindHostRefused}
	h := startMailHub(t, everyone)
	l := h.login(everyone)
	letters := func(session string) string {
		subject, err := native.DeadLetterSubject(session, l.of(session).context)
		require.NoError(t, err)
		return subject
	}
	notice, err := native.NoticeSubject(contracts.NoProject, sentFrom)
	require.NoError(t, err)

	t.Run("the same refusal at two replicas", func(t *testing.T) {
		signed, places := h.signsIn(l, 3, "ses_twice")
		s, own := signed[0], places[0]
		var late func() rejected
		first, held := h.standsStillBefore(letters(s.id), func() { late = s.asksToRefuse(s.id, own[1].Seq, native.SessionRefuseReason{}) })
		second := h.run(runsAs{old: h.box})
		require.Equal(t, native.SessionRefuseStatusRefused, s.refuses(s.id, own[1].Seq))
		held.Release()
		if got := late(); got.Refusal == nil {
			require.Equal(t, native.SessionRefuseStatusRefused, got.Result.Status)
		}
		one, two := s.asksToRefuse(s.id, own[1].Seq, native.SessionRefuseReason{}), s.asksToRefuse(s.id, own[2].Seq, native.SessionRefuseReason{})
		require.Equal(t, native.SessionRefuseStatusRefused, one().Result.Status)
		require.Equal(t, native.SessionRefuseStatusRefused, two().Result.Status)
		h.requireHeardOnce(own[1].Seq, native.DeadLetterFormSession, hostRefused)
		h.requireHeardOnce(own[2].Seq, native.DeadLetterFormSession, hostRefused)
		p := s.program(second)
		p.hidden[own[1].Seq], p.hidden[own[2].Seq] = true, true
		p.reads()
		require.Equal(t, seqsOf(own[:1]), p.got[s.id], "a refused copy does not come again")
		require.Equal(t, own[2], p.handles()[s.id])
		require.EqualValues(t, 2, counted(t, "refused", first, second), "each copy counts as refused once")
		require.NoError(t, first.stop(t))
		require.NoError(t, second.stop(t))
	})

	t.Run("the refusals of two copies cross", func(t *testing.T) {
		signed, places := h.signsIn(l, 3, "ses_cross")
		s, own := signed[0], places[0]
		var late func() rejected
		first, held := h.standsStillBefore(letters(s.id), func() { late = s.asksToRefuse(s.id, own[1].Seq, native.SessionRefuseReason{}) })
		second := h.run(runsAs{old: h.box})
		require.Equal(t, native.SessionRefuseStatusRefused, s.refuses(s.id, own[2].Seq))
		held.Release()
		if got := late(); got.Refusal == nil {
			require.Equal(t, native.SessionRefuseStatusRefused, got.Result.Status)
		} else {
			requireTryAgain(h, got)
			require.Equal(t, native.SessionRefuseStatusRefused, s.refuses(s.id, own[1].Seq), "the library sends it again")
		}
		require.Equal(t, seqsOf(own[:1]), numbersOf(s.mail(nil)), "a refused copy does not come again, and every other does")
		h.requireHeardOnce(own[1].Seq, native.DeadLetterFormSession, hostRefused)
		h.requireHeardOnce(own[2].Seq, native.DeadLetterFormSession, hostRefused)
		require.EqualValues(t, 2, counted(t, "refused", first, second), "each copy counts as refused once")
		require.NoError(t, first.stop(t))
		require.NoError(t, second.stop(t))
	})

	for _, receipt := range []struct {
		name, answer string
		place, next  int
	}{
		{"a receipt below the refused copy crosses the refusal", native.SessionRefuseStatusRefused, 0, 2},
		{"a receipt past the refused copy crosses the refusal", native.SessionRefuseStatusNotHere, 2, 3},
	} {
		t.Run(receipt.name, func(t *testing.T) {
			signed, places := h.signsIn(l, 4, "ses_receipt_"+fmt.Sprint(receipt.place))
			s, own := signed[0], places[0]
			var late func() rejected
			first, held := h.standsStillBefore(letters(s.id), func() { late = s.asksToRefuse(s.id, own[1].Seq, native.SessionRefuseReason{}) })
			second := h.run(runsAs{old: h.box})
			require.Equal(t, own[receipt.place], s.confirms(s.upTo(own[receipt.place]))[s.id])
			held.Release()
			if got := late(); got.Refusal == nil {
				require.Equal(t, receipt.answer, got.Result.Status)
			} else {
				requireTryAgain(h, got)
				require.Equal(t, receipt.answer, s.refuses(s.id, own[1].Seq), "the library sends it again")
			}
			require.Equal(t, seqsOf(own[receipt.next:]), numbersOf(s.mail(nil)), "neither a confirmed nor a refused copy comes again, and every other does")
			require.NoError(t, first.stop(t))
			require.NoError(t, second.stop(t))
		})
	}

	t.Run("the service stops between the record and the notice", func(t *testing.T) {
		signed, places := h.signsIn(l, 2, "ses_stops")
		s, own := signed[0], places[0]
		network := testnats.StartProxy(t, h.store.URLs()[0])
		first := h.run(runsAs{url: network.URL(), old: h.box})
		held := network.Withhold(notice, "")
		answer := s.asksToRefuse(s.id, own[0].Seq, native.SessionRefuseReason{})
		testwait.Receive(t, "the replica to stand still between the record and the notice", held.Held())
		require.NoError(t, first.stop(t))
		held.Drop()
		requireTryAgain(h, answer())
		count := len(h.letters(native.DeadLetterPrefix))
		second := h.run(runsAs{old: h.box})
		require.Equal(t, seqsOf(own), numbersOf(s.mail(nil)), "until the sender hears of it the copy comes again")
		require.Equal(t, native.SessionRefuseStatusRefused, s.refuses(s.id, own[0].Seq))
		h.requireHeardOnce(own[0].Seq, native.DeadLetterFormSession, hostRefused)
		require.Len(t, h.letters(native.DeadLetterPrefix), count)
		require.NoError(t, second.stop(t))
	})

	t.Run("one replica", func(t *testing.T) {
		signed, places := h.signsIn(l, 3, "ses_c", "ses_d", "ses_e")
		s, own := signed[0], places[0]
		r := h.run(runsAs{old: h.box})
		s.confirms(s.upTo(own[1]))
		last := h.lastNumber()
		require.Equal(t, native.SessionRefuseStatusNotHere, s.refuses(s.id, own[0].Seq), "below the place")
		require.Equal(t, native.SessionRefuseStatusNotHere, s.refuses(s.id, own[1].Seq), "at the place")
		require.Equal(t, native.SessionRefuseStatusNotHere, s.refuses("ses_d", places[1][2].Seq), "in the mailbox of another session")
		between := h.stores("ses_d", posted{})
		early := h.stores(s.id, posted{})
		requireTryAgain(h, s.asksToRefuse(s.id, early.Seq, native.SessionRefuseReason{})())
		require.Equal(t, last+2, h.lastNumber(), "nobody hears of these")
		h.rowNamesAll(s.id)
		require.Equal(t, native.SessionRefuseStatusNotHere, s.refuses(s.id, between.Seq), "the number of another session's copy")
		require.Equal(t, native.SessionRefuseStatusRefused, s.refuses(s.id, early.Seq), "the row names the live copy now")
		h.requireHeardOnce(early.Seq, native.DeadLetterFormSession, hostRefused)

		later := h.keeps(s.id, posted{edit: func(message *natsgo.Msg) { message.Header.Set(native.HeaderKind, "later_kind") }})
		newer := native.SessionRefuseReason{DeadLetterReason: native.DeadLetterReason{Kind: native.RefuseKindNewerFormat}}
		require.Equal(t, native.SessionRefuseStatusRefused, s.asksToRefuse(s.id, later.Seq, newer)().Result.Status)
		h.requireHeardOnce(later.Seq, native.DeadLetterFormSession, newer.DeadLetterReason)

		h.private("HIDDEN")
		r.knowsList(t, visible.ListWhole, "HIDDEN")
		r.clock.Advance(2 * time.Minute)
		private := h.keeps(s.id, posted{project: "HIDDEN"})
		require.Equal(t, native.SessionRefuseStatusRefused, s.refuses(s.id, private.Seq), "a message to the session from a session of a private project")
		h.requireHeardOnce(private.Seq, native.DeadLetterFormSession, hostRefused)

		h.handsOver("ses_d", s.id)
		h.rowNamesAll("ses_d")
		inherited := places[1][0]
		require.Equal(t, native.SessionRefuseStatusRefused, s.refuses("ses_d", inherited.Seq))
		h.requireHeardOnce(inherited.Seq, native.DeadLetterFormInherited, hostRefused)
		h.handsOver(s.id, "ses_e")
		h.changeRecord("ses_e", func(record *stores.Session) { record.Unfinished = append(record.Unfinished, "ses_d") })
		next := l.of("ses_e").program(r)
		next.hidden[inherited.Seq], next.hidden[early.Seq], next.hidden[later.Seq], next.hidden[private.Seq] = true, true, true, true
		next.reads()
		require.NotEmpty(t, next.got["ses_d"])
		require.NotContains(t, next.got["ses_d"], inherited.Seq, "the next session in the chain does not get the refused copy")
		require.NoError(t, r.stop(t))
	})

	t.Run("the replaced session signs in before the refusal", func(t *testing.T) {
		signed, places := h.signsIn(l, 2, "ses_next", "ses_wakes")
		next, woken, own := signed[0], signed[1], places[1]
		r := h.run(runsAs{old: h.box})
		h.handsOver(woken.id, next.id)
		p := next.program(r)
		p.reads()
		require.Equal(t, seqsOf(own), p.got[woken.id])
		back := h.lastEntry(woken.id).List
		back.ListID, back.Handover = newRequestID(), nil
		h.plants(woken.id, back)
		h.fanoutReads(woken.id)
		last := h.lastNumber()
		require.Equal(t, native.SessionRefuseStatusNotHere, next.refuses(woken.id, own[0].Seq))
		require.Equal(t, last, h.lastNumber())
		again := woken.program(r)
		again.reads()
		require.Equal(t, seqsOf(own), again.got[woken.id], "the session that came back gets the copy")
		require.NoError(t, r.stop(t))
	})

	t.Run("a follow ends while three of its copies wait", func(t *testing.T) {
		const followed = "notifications.dispatch.issue.ALPHA.ALPHA-7.>"
		r := h.run(runsAs{old: h.box})
		s := l.of("ses_follows")
		list := s.signIn(followed, thirdTopic)
		h.fanoutReads(s.id)
		var waiting []uint64
		for range 3 {
			waiting = append(waiting, h.keeps(s.id, eventOf("ALPHA", "ALPHA-7", `{"title":"open"}`)).Seq)
		}
		s.ask(native.SessionListStatusStored, leaves(&list.SessionListBase, followed))
		h.fanoutReads(s.id)
		p := s.program(r)
		p.reads()
		require.Equal(t, waiting, p.got[s.id])
		require.NoError(t, r.stop(t))
	})

	t.Run("a thousand refusals of old copies", refusesOldCopies)
}

func refusesOldCopies(t *testing.T) {
	t.Parallel()
	const old, newer, refusals, writes = 20, 100_001, 1000, 100
	h := mailHubOn(t, startHubOnDisk(t, mailUsers(natsgrant.CatchupStore(), nil, everyone)))
	signed, places := h.signsIn(h.login(everyone), old, "ses_old")
	s, own := signed[0], places[0]
	filler, err := native.SessionMailboxSubject("ses_filler", s.context)
	require.NoError(t, err)
	for i := range newer {
		require.NoError(t, h.admin.Publish(filler, nil))
		if i%2000 == 1999 {
			_, err = h.stored.Publish(filler, nil)
			require.NoError(t, err)
		}
	}
	require.NoError(t, h.admin.FlushWithContext(testnats.Context(t)))
	testwait.Until(t, "the newer entries to be stored", func() (uint64, bool) {
		info, err := h.stored.StreamInfo(native.MailboxStream)
		require.NoError(t, err)
		return info.State.LastSeq, info.State.LastSeq > own[old-1].Seq+100_000
	})
	r := h.run(runsAs{})
	gets := make(chan *natsgo.Msg, 4096)
	sub, err := h.admin.ChanSubscribe(mailboxRead, gets)
	require.NoError(t, err)
	require.NoError(t, h.admin.FlushWithContext(testnats.Context(t)))

	asked := make([]func() rejected, refusals)
	for i := range asked {
		asked[i] = s.asksToRefuse(s.id, own[i%old].Seq, native.SessionRefuseReason{})
	}
	page := s.asksForMail(native.SessionMailRequest{After: map[string]uint64{s.id: 0}})
	var slow int
	for range writes {
		began := time.Now()
		_, err := h.stored.Publish(filler, nil)
		require.NoError(t, err)
		if time.Since(began) > time.Second {
			slow++
		}
	}
	require.LessOrEqual(t, slow, 1, "99 of 100 writes to the mailboxes end within a second")
	for _, answer := range asked {
		requireTryAgain(h, answer())
	}
	if got := page(); got.Refusal == nil {
		require.Empty(t, got.Result.Copies)
		require.NotZero(t, got.Result.RetryAfterMs, "old copies wait for their reader")
	}
	require.NoError(t, h.admin.FlushWithContext(testnats.Context(t)))
	require.NoError(t, sub.Unsubscribe())
	require.Empty(t, gets, "no old copy is read singly")
	require.Empty(t, h.recordOf(s.id).Refused)
	require.NoError(t, r.stop(t))
}

func numbersOf(page native.SessionMailPage) (numbers []uint64) {
	for _, copied := range page.Copies {
		numbers = append(numbers, copied.Seq)
	}
	return numbers
}
