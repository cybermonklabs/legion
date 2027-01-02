//go:build natslive

package calls

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/chains"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	secretTopic = "notifications.dispatch.issue.SECRET-1.comment.created"
	vaultTopic  = "notifications.dispatch.issue.VAULT-1.comment.created"
)

func (s *stocked) hides(session, topic string) native.SessionPlace {
	s.t.Helper()
	return s.holdsOf(session, topic, "", envelopeOn(topic, sentFrom), nil)
}

func (s *stocked) mailSeeing(session string, projects ...string) native.SessionMailPage {
	s.t.Helper()
	scope := fullScope
	scope.Projects = append([]string{"ALPHA"}, projects...)
	page, err := s.calls.Mail(s.context(), s.conn, callerOf(s.t, session, scope), native.SessionMailRequest{RequestID: gapID})
	require.NoError(s.t, err)
	return page
}

func (s *stocked) saves(session string, page native.SessionMailPage) {
	s.t.Helper()
	request := native.SessionReceiptRequest{Places: page.Through}
	for _, gap := range page.Gaps {
		request.Gaps = append(request.Gaps, native.SessionGapID{Session: gap.Session, GapID: gap.GapID})
	}
	for _, given := range page.GivenAgain {
		request.GivenAgain = append(request.GivenAgain, native.SessionGivenID{GivenAt: given.GivenAt, Session: given.Session, Seq: given.Seq})
	}
	_, err := s.receiptOf(s.replica, session, fullScope, request)
	require.NoError(s.t, err)
}

func (s *stocked) tellsOf(page native.SessionMailPage, replaced string, last uint64) {
	s.t.Helper()
	require.Len(s.t, page.Gaps, 1, "its reader hears once that mail may be missing")
	gap := page.Gaps[0]
	require.Equal(s.t, native.SessionMailGapKindLost, gap.Kind)
	require.Equal(s.t, replaced, gap.Session)
	require.Equal(s.t, last, gap.LastLost)
	require.True(s.t, gap.OpenStart)
}

func (s *stocked) leavesAfterTwoLooks(session string) {
	s.t.Helper()
	s.stands(session)
	s.advance(time.Minute)
	s.stands(session)
	require.Empty(s.t, s.record(session).Unfinished)
}

func passedAt(place native.SessionPlace) stores.CopyPosition {
	return stores.CopyPosition{Seq: place.Seq, LogSeq: place.LogSeq}
}

func TestTheUnseenCopyOfAHandledMailboxIsTold(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	for i, row := range []struct {
		name                   string
		waiting, others, noted bool
	}{
		{"one more copy waits", true, false, false},
		{"the session itself has handled all", false, false, false},
		{"one more copy waits behind another reader", true, true, false},
		{"another reader has handled all", false, true, false},
		{"a gap of another reader has named its number", false, true, true},
	} {
		t.Log(row.name)
		session, replaced := fmt.Sprintf("ses_reads_%d", i), fmt.Sprintf("ses_left_%d", i)
		s.signIn(session, ownTopic)
		s.replaces(session, replaced)
		first, second := s.holds(replaced, nil), s.holds(replaced, nil)
		if row.waiting {
			s.holds(replaced, nil)
		}
		s.changeRecord(replaced, func(record *stores.Session) {
			if row.noted {
				record.NotedLost = [][2]uint64{{first.Seq, first.Seq}}
			}
			if row.others {
				record.OthersPlace = json.RawMessage(fmt.Sprintf(`{"seq":%d,"log_seq":%d}`, second.Seq, second.LogSeq))
				record.OthersPassedUnseen = json.RawMessage(fmt.Sprintf(`{"seq":%d,"by":"ses_before"}`, first.Seq))
				return
			}
			record.Place, record.PassedUnseen = passedAt(second), json.RawMessage(fmt.Sprintf(`{"seq":%d}`, first.Seq))
		})
		page := s.mail(session, nil)
		s.tellsOf(page, replaced, first.Seq)
		require.Equal(t, []string{replaced}, s.led(session), "the page notes the way too")
		require.Equal(t, toldIn(page), toldIn(s.mail(session, nil)), "until a receipt names the gap")
		s.saves(session, page)
		require.Empty(t, s.mail(session, nil).Gaps)
		s.leavesAfterTwoLooks(session)
	}
}

func TestAHeartbeatKeepsAMailboxWhoseUnseenCopyIsNotTold(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, hid, showed, passed = "ses_a", "ses_b", "ses_c", "ses_d"
	s.signIn(session, ownTopic)
	s.replaces(session, hid, showed, passed)
	for _, name := range []string{hid, showed, passed} {
		first, second := s.holds(name, nil), s.holds(name, nil)
		s.changeRecord(name, func(record *stores.Session) {
			record.Place = passedAt(second)
			switch name {
			case hid:
				record.PassedUnseen = json.RawMessage(fmt.Sprintf(`{"seq":%d}`, first.Seq))
			case passed:
				record.OthersPlace = json.RawMessage(fmt.Sprintf(`{"seq":%d,"log_seq":%d}`, second.Seq, second.LogSeq))
				record.OthersPassedUnseen = json.RawMessage(fmt.Sprintf(`{"seq":%d,"by":%q}`, second.Seq, session))
			}
		})
	}
	s.stands(session)
	s.namesStand(session, []int{1, 2}, hid, showed, passed)
	s.advance(time.Minute)
	require.Contains(t, s.stands(session).Newest, hid)
	s.namesStand(session, nil, hid)
}

func (s *stocked) passesUnseen(session, replaced string) (unseen uint64, told func() bool) {
	s.t.Helper()
	s.signIn(session, ownTopic)
	s.replaces(session, replaced)
	first, second := s.holds(replaced, nil), s.holds(replaced, nil)
	s.changeRecord(replaced, func(record *stores.Session) {
		record.Place, record.PassedUnseen = passedAt(second), json.RawMessage(fmt.Sprintf(`{"seq":%d}`, first.Seq))
	})
	return first.Seq, func() bool { return s.numbersIn(replaced).PassedUnseen.Told }
}

func (s *stocked) keepsTheName(p *replica, session, replaced string) {
	s.t.Helper()
	for range 2 {
		p.stands(session)
		s.advance(time.Minute)
	}
	s.namesStand(session, nil, replaced)
}

func TestANameStaysUntilItsUnseenCopyIsToldAndItsWayIsNoted(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, replaced = "ses_a", "ses_p"
	unseen, told := s.passesUnseen(session, replaced)
	noWay := s.losing(recordsBucket + "replaced." + session)
	s.keepsTheName(noWay, session, replaced)
	require.False(t, told())

	page, err := s.mailOf(s.context(), noWay, session, nil)
	require.NoError(t, err)
	s.tellsOf(page, replaced, unseen)
	require.True(t, told(), "a page that cannot note the way tells the loss")
	_, err = s.receiptOf(noWay, session, fullScope, native.SessionReceiptRequest{
		Places: page.Through, Gaps: []native.SessionGapID{{Session: replaced, GapID: page.Gaps[0].GapID}},
	})
	require.NoError(t, err)
	require.Empty(t, s.gapIDs(replaced), "nor does the end of the loss wait for the way")
	s.keepsTheName(noWay, session, replaced)
	require.Empty(t, s.led(session))

	require.Empty(t, s.mail(session, nil).Gaps, "it is told once")
	s.leavesAfterTwoLooks(session)
	require.Equal(t, []string{replaced}, s.led(session))
}

func TestANotedWayTakesNoNameOutWhoseUnseenCopyIsNotTold(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, replaced = "ses_a", "ses_p"
	unseen, told := s.passesUnseen(session, replaced)
	s.givesNone(s.losing(recordsBucket+"session."+replaced), session, nil)
	require.False(t, told())
	require.Equal(t, []string{replaced}, s.led(session), "the way is noted first")
	s.keepsTheName(s.replica, session, replaced)

	page := s.mail(session, nil)
	s.tellsOf(page, replaced, unseen)
	require.True(t, told())
	require.Equal(t, toldIn(page), toldIn(s.mail(session, nil)), "one gap")
	s.saves(session, page)
	s.leavesAfterTwoLooks(session)
}

func TestEachNextReaderHearsOfWhatTheOneBeforeCouldNotSee(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	s.listsPrivate("SECRET", "VAULT")
	const left, next, last = "ses_p", "ses_n", "ses_m"
	s.signIn(next, ownTopic)
	s.replaces(next, left)
	s.hides(left, secretTopic)
	s.holds(left, nil)
	higher := s.hides(left, vaultTopic)
	s.holds(left, nil)
	page := s.mail(next, nil)
	require.Len(t, page.Copies, 2)
	s.saves(next, page)
	require.Empty(t, s.mail(next, nil).Gaps, "it has passed them itself")

	s.signIn(last, ownTopic)
	s.replaces(last, next)
	s.changeRecord(last, func(record *stores.Session) { record.Unfinished = append(record.Unfinished, left) })
	page = s.mailSeeing(last, "SECRET")
	s.tellsOf(page, left, higher.Seq)
	s.saves(last, page)
	require.Empty(t, s.mailSeeing(last, "SECRET").Gaps)
	s.leavesAfterTwoLooks(last)
}

func TestAReaderPassesAHiddenCopyBelowAPartOfAPage(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	s.listsPrivate("SECRET")
	for i, above := range []bool{false, true} {
		t.Logf("another copy is hidden above: %v", above)
		session, replaced := fmt.Sprintf("ses_reads_%d", i), fmt.Sprintf("ses_left_%d", i)
		s.signIn(session, ownTopic)
		s.replaces(session, replaced)
		hidden, second, third := s.hides(replaced, secretTopic), s.holds(replaced, nil), s.holds(replaced, nil)
		if above {
			s.hides(replaced, secretTopic)
		}
		require.Equal(t, map[string][]uint64{replaced: {second.Seq, third.Seq}}, seqsOf(s.mail(session, nil)))
		_, err := s.receiptOf(s.replica, session, fullScope, native.SessionReceiptRequest{Places: only(replaced, second)})
		require.NoError(t, err)

		s.wakes(replaced)
		words := map[uint64]string{}
		for _, copied := range s.mailSeeing(replaced, "SECRET").Copies {
			words[copied.Seq] = copied.HandledElsewhere
		}
		require.Equal(t, native.SessionHandledElsewhereMaybe, words[hidden.Seq], "nobody has seen this one")
		require.Equal(t, native.SessionHandledElsewhereYes, words[second.Seq])
		require.Equal(t, native.SessionHandledElsewhereNo, words[third.Seq])
	}
}

func TestASessionPassesAHiddenCopyBelowAPartOfItsPage(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	s.listsPrivate("SECRET")
	for i, above := range []bool{false, true} {
		t.Logf("another copy is hidden above: %v", above)
		session, replaced := fmt.Sprintf("ses_reads_%d", i), fmt.Sprintf("ses_left_%d", i)
		s.signIn(replaced, ownTopic)
		hidden, second, third := s.hides(replaced, secretTopic), s.holds(replaced, nil), s.holds(replaced, nil)
		if above {
			s.hides(replaced, secretTopic)
		}
		require.Equal(t, map[string][]uint64{replaced: {second.Seq, third.Seq}}, seqsOf(s.mail(replaced, nil)))
		_, err := s.receiptOf(s.replica, replaced, fullScope, native.SessionReceiptRequest{Places: only(replaced, second)})
		require.NoError(t, err)

		s.signIn(session, ownTopic)
		s.replaces(session, replaced)
		page := s.mail(session, nil)
		require.Equal(t, map[string][]uint64{replaced: {third.Seq}}, seqsOf(page))
		s.tellsOf(page, replaced, hidden.Seq)
	}
}

func TestASessionThatWokeLeavesNoHiddenCopyUntold(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	s.listsPrivate("SECRET")
	for i, whole := range []bool{true, false} {
		t.Logf("it confirms the whole page from before its handover: %v", whole)
		left, next, last := fmt.Sprintf("ses_left_%d", i), fmt.Sprintf("ses_next_%d", i), fmt.Sprintf("ses_last_%d", i)
		s.signIn(left, ownTopic)
		first, hidden := s.holds(left, nil), s.hides(left, secretTopic)
		s.holds(left, nil)
		places := s.mail(left, nil).Through
		if !whole {
			places = only(left, first)
		}

		s.signIn(next, ownTopic)
		s.replaces(next, left)
		page := s.mail(next, nil)
		require.Empty(t, page.Gaps)
		s.saves(next, page)

		s.wakes(left)
		_, err := s.receiptOf(s.replica, left, fullScope, native.SessionReceiptRequest{Places: places, Gaps: []native.SessionGapID{{Session: left, GapID: gapID}}})
		require.NoError(t, err)
		s.signIn(last, ownTopic)
		s.replaces(last, left)
		page = s.mail(last, nil)
		require.Empty(t, page.Copies)
		s.tellsOf(page, left, hidden.Seq)
	}
}

func TestAQuestionStandsUntilItsCopyHasComeOrEnded(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, came, spoiled = "ses_a", "ses_b", "ses_c"
	s.signIn(session, ownTopic)
	s.replaces(session, came, spoiled)
	first, second := s.holds(came, nil), s.holds(came, nil)
	s.changeRecord(came, func(record *stores.Session) {
		record.MustAsk = json.RawMessage(fmt.Sprintf(`[{"seq":%d,"since":%d}]`, first.Seq, r.clock.Now().UnixMilli()))
	})
	gone, behind := map[string]uint64{}, map[string][]uint64{}
	for _, name := range []string{session, spoiled} {
		gone[name] = s.holds(name, damaged).Seq
		behind[name] = []uint64{s.holds(name, nil).Seq, s.holds(name, nil).Seq}
		s.oldSays(name, chains.Lost{Gone: gone[name], First: 1}, behind[name]...)
	}
	page := s.mail(session, nil)
	require.Equal(t, map[string][]uint64{came: {first.Seq, second.Seq}}, seqsOf(page))
	require.Zero(t, s.fate(ReadLater))
	s.advance(waitsAtMost)
	page = s.mail(session, nil)
	require.Equal(t, map[string][]uint64{came: {first.Seq, second.Seq}, spoiled: behind[spoiled]}, seqsOf(page))
	s.tellsOf(page, spoiled, gone[spoiled])
	require.Positive(t, s.fate(ReadLater))
	require.Len(t, s.numbersIn(came).MustAsk, 1)
	s.saves(session, page)
	require.Empty(t, s.numbersIn(came).MustAsk, "it came in order")

	s.advance(waitsAtMost)
	page = s.mail(session, nil)
	require.Equal(t, map[string][]uint64{session: behind[session]}, seqsOf(page), "the own mail waits for no copy that was told as missing")
	s.tellsOf(page, session, gone[session])
	s.saves(session, page)
	for name, number := range gone {
		asked := s.numbersIn(name).MustAsk
		require.Len(t, asked, 1, "a server that comes back can still have the copy of %s", name)
		require.Equal(t, number, asked[0].Seq)
	}
	s.stands(session)
	s.advance(time.Minute)
	require.Equal(t, map[string]uint64{session: behind[session][1], spoiled: behind[spoiled][1]}, s.stands(session).Newest)
	require.Equal(t, []string{spoiled}, s.record(session).Unfinished)

	s.fanoutReads(session, s.rowOf(session))
	s.advance(72 * time.Hour)
	s.mail(session, nil)
	require.Empty(t, s.numbersIn(session).MustAsk)
	s.leavesAfterTwoLooks(session)
}

func (s *stocked) comesLate(session string, places ...native.SessionPlace) (givenAt []uint64) {
	s.t.Helper()
	now := s.clock.Now().UnixMilli()
	s.changeRecord(session, func(record *stores.Session) {
		require.NoError(s.t, changeNumbers(session, record, func(numbers *mailrules.MailboxNumbers) {
			for i, place := range places {
				numbers.MustAsk = slices.DeleteFunc(numbers.MustAsk, func(asked mailrules.CopyQuestion) bool { return asked.Seq == place.Seq })
				numbers.Late = append(numbers.Late, mailrules.LateCopy{Position: mailrules.Position(place), GivenAt: now + int64(i)})
				givenAt = append(givenAt, uint64(now+int64(i)))
			}
		}))
	})
	return givenAt
}

func (s *stocked) tellsNothing(session string) {
	s.t.Helper()
	page := s.mail(session, nil)
	require.Empty(s.t, page.Copies)
	require.Empty(s.t, page.Gaps)
	require.Empty(s.t, page.GivenAgain)
}

func TestALostCopyThatAServerBringsBackComesLateAndMarked(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session = "ses_a"
	s.signIn(session, ownTopic)
	s.holds(session, nil)
	s.saves(session, s.mail(session, nil))
	lost, next := s.holds(session, nil), s.holds(session, nil).Seq
	entry := s.entryAt(lost.Seq)
	require.NoError(t, s.js.PurgeStream(native.MailboxStream, &nats.StreamPurgeRequest{Sequence: next}))
	s.oldSays(session, chains.Lost{Gone: lost.Seq, First: next}, next)
	require.NotZero(t, s.mail(session, nil).RetryAfterMs)
	s.advance(waitsAtMost)
	page := s.mail(session, nil)
	require.Equal(t, map[string][]uint64{session: {next}}, seqsOf(page))
	s.tellsOf(page, session, lost.Seq)
	s.saves(session, page)

	spoiled, last := s.holds(session, damaged).Seq, s.holds(session, nil).Seq
	s.oldSays(session, chains.Lost{Gone: spoiled, First: next}, last)
	require.NotZero(t, s.mail(session, nil).RetryAfterMs)
	s.advance(waitsAtMost)
	page = s.mail(session, nil)
	require.Equal(t, map[string][]uint64{session: {last}}, seqsOf(page))
	require.Len(t, page.Gaps, 1)
	require.Equal(t, spoiled, page.Gaps[0].LastLost)
	s.saves(session, page)
	numbers := s.numbersIn(session)
	require.True(t, numbers.Noted(lost.Seq))
	require.Len(t, numbers.MustAsk, 2)
	require.Equal(t, lost.Seq, numbers.MustAsk[0].Seq, "its server can still come back")

	s.serversSay(lost.Seq, chains.Single{Entry: entry, Found: chains.Here})
	s.advance(lateEvery)
	s.tellsNothing(session)
	numbers = s.numbersIn(session)
	require.Equal(t, []uint64{lost.Seq}, lateIn(numbers))
	require.Len(t, numbers.MustAsk, 1)
	for range 2 {
		page = s.mail(session, nil)
		require.Empty(t, page.Copies)
		require.Empty(t, page.Gaps)
		require.Len(t, page.GivenAgain, 1, "until a receipt names it")
		require.Equal(t, lost.Seq, page.GivenAgain[0].Seq)
		require.EqualValues(t, numbers.Late[0].GivenAt, page.GivenAgain[0].GivenAt)
	}
	s.saves(session, page)
	require.Empty(t, s.numbersIn(session).Late)
	s.tellsNothing(session)
}

func TestALateCopyThatNoServerHasLeavesWithoutAWord(t *testing.T) {
	for name, empty := range map[string]bool{"the_mailboxes_hold_newer_mail": false, "the_mailboxes_are_empty": true} {
		t.Run(name, func(t *testing.T) {
			r := startRig(t)
			s := stock(r)
			const session, replaced = "ses_a", "ses_b"
			s.signIn(session, ownTopic)
			s.replaces(session, replaced)
			s.holds(session, nil)
			gone, unanswered, newer := s.holds(replaced, nil), s.holds(replaced, nil), s.holds(replaced, nil)
			for range 2 {
				s.saves(session, s.mail(session, nil))
			}
			purge := &nats.StreamPurgeRequest{Sequence: newer.Seq}
			if empty {
				purge = &nats.StreamPurgeRequest{}
			}
			require.NoError(t, s.js.PurgeStream(native.MailboxStream, purge))
			s.fanoutReads(session, s.rowOf(session))

			s.comesLate(replaced, gone, unanswered)
			s.tellsNothing(session)
			require.Equal(t, []uint64{gone.Seq, unanswered.Seq}, lateIn(s.numbersIn(replaced)), "nobody has said yet that they have ended")
			s.serversSay(gone.Seq, chains.Single{Found: chains.Nowhere})
			s.tellsNothing(session)
			require.Equal(t, []uint64{unanswered.Seq}, lateIn(s.numbersIn(replaced)))

			s.advance(71 * time.Hour)
			s.tellsNothing(session)
			require.Equal(t, []uint64{unanswered.Seq}, lateIn(s.numbersIn(replaced)), "the server that is silent can still have it")
			require.Equal(t, []string{replaced}, s.record(session).Unfinished)
			s.advance(time.Hour)
			s.tellsNothing(session)
			require.Empty(t, s.numbersIn(replaced).Late)
			s.leavesAfterTwoLooks(session)
		})
	}
}
