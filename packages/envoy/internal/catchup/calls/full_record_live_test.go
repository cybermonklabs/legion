//go:build natslive

package calls

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func (s *stocked) fillsWithGaps(session string, more ...stores.StoredGap) {
	s.t.Helper()
	gaps := make([]stores.StoredGap, native.SessionMailPageMaxGaps)
	for i := range gaps {
		gaps[i] = stores.StoredGap{ID: newID(), Kind: native.SessionMailGapKindWentBack, Session: session, MailboxID: mailIdentity, Since: 1, Noted: true}
	}
	s.notes(session, append(gaps, more...)...)
}

func (s *stocked) comesToItsMail(session string, between func()) {
	s.t.Helper()
	for range 4 {
		s.advance(time.Minute)
		page, err := s.mailOf(s.context(), s.replica, session, nil)
		if err == nil && len(page.Copies) != 0 {
			return
		}
		var request native.SessionReceiptRequest
		for _, gap := range page.Gaps {
			request.Gaps = append(request.Gaps, native.SessionGapID{Session: gap.Session, GapID: gap.GapID})
		}
		if len(request.Gaps) != 0 {
			_, err = s.receiptOf(s.replica, session, fullScope, request)
		}
		s.t.Logf("%s: a page of %d gaps, then %v", session, len(request.Gaps), err)
		between()
	}
	require.Fail(s.t, "the session never gets past the full records", session)
}

func TestFullRecordsGetRoomAfterALossOfTheMailboxes(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	for i, row := range []struct{ own, others bool }{{true, false}, {false, true}, {true, true}} {
		session, replaced := fmt.Sprintf("ses_reads_%d", i), fmt.Sprintf("ses_left_%d", i)
		s.signIn(session, ownTopic)
		s.replaces(session, replaced)
		s.holds(replaced, nil)
		for name, full := range map[string]bool{session: row.own, replaced: row.others} {
			if full {
				s.fillsWithGaps(name)
			}
			s.changeRecord(name, func(record *stores.Session) { record.MailboxID = "mail-before." + lossValue })
		}
		s.comesToItsMail(session, func() {})
	}
}

func TestAFullRecordGetsRoomAfterARestoreOfTheRecords(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	for i, full := range []bool{false, true} {
		session := fmt.Sprintf("ses_reads_%d", i)
		s.signIn(session, ownTopic)
		s.holds(session, nil)
		if full {
			s.fillsWithGaps(session)
		}
		s.fanoutPasses(s.lastNumber())
		s.changeRecord(session, func(record *stores.Session) { record.RecordsID = "records-before" })
		s.changeCopy(session, func(copied *stores.ListCopy) { copied.RecordsID = "records-before" })
		s.comesToItsMail(session, func() {
			_ = s.calls.settings.Keeper.Compare(s.context(), s.store, session)
		})
	}
}

func TestAFullRecordOnTheWayGetsRoomAfterARestoreOfTheRecords(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	for i, row := range []struct {
		name                     string
		full                     int
		wakes, sooner, mailboxes bool
	}{
		{"the first one is full", 0, false, false, false},
		{"the middle one is full", 1, false, false, false},
		{"the mailboxes are new too, and the lists are not compared yet", 0, false, true, true},
		{"the first one woke after the backup", 0, true, false, false},
	} {
		t.Log(row.name)
		session, names := fmt.Sprintf("ses_reads_%d", i), []string{fmt.Sprintf("ses_first_%d", i), fmt.Sprintf("ses_next_%d", i)}
		s.signIn(session, ownTopic)
		s.replaces(session, names[0])
		s.plant(names[0], s.handover(names[0], names[1], 0))
		s.plant(names[1], s.handover(names[1], session, 0))
		before := map[string]stores.ListCopy{names[0]: s.copy(names[0]), names[1]: s.copy(names[1])}
		if row.wakes {
			s.plant(names[0], s.leadsNowhere(names[0]))
		}
		own, left := s.holds(session, nil).Seq, s.holds(names[0], nil).Seq
		s.fillsWithGaps(names[row.full])
		stood := s.gapIDs(names[row.full])
		for _, name := range names {
			s.fanoutReads(name, s.rowOf(name))
			s.changeRecord(name, func(record *stores.Session) {
				record.RecordsID = "records-before"
				if row.mailboxes {
					record.MailboxID = "mail-before." + lossValue
				}
			})
			s.changeCopy(name, func(copied *stores.ListCopy) {
				*copied = before[name]
				copied.RecordsID = "records-before"
			})
		}
		s.fanoutPasses(s.lastNumber())
		if row.sooner {
			s.changeDuty(func(duty *stores.Duty) {
				var err error
				duty.DoneFor, err = stores.EncodeCompared(stores.Compared{LogID: logIdentity, RecordsID: "records-before"})
				require.NoError(t, err)
			})
		}

		var told []string
		given := map[string][]uint64{}
		for range 4 {
			page := s.mail(session, nil)
			told = append(told, toldIn(page)...)
			for name, seqs := range seqsOf(page) {
				given[name] = append(given[name], seqs...)
			}
			s.saves(session, page)
		}
		s.saysCompared()
		if row.wakes {
			require.Empty(t, told, "they are for the session that reads that mailbox now")
			require.Subset(t, s.gapIDs(names[0]), stood)
			require.Equal(t, map[string][]uint64{session: {own}}, given, row.name)
			continue
		}
		require.Equal(t, map[string][]uint64{names[0]: {left}, session: {own}}, given, row.name)
		if row.full == 0 {
			require.Subset(t, told, stood, row.name)
			require.Len(t, told, len(stood)+1, "the restore itself is a loss")
			continue
		}
		require.Len(t, told, 1, "the middle one's gaps are for another session")
		require.Len(t, s.gaps(names[1]), len(stood)+1, row.name)
	}
}

func TestARecordWithThirtyThreeGapsGivesThirtyTwoAndThenTheLast(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	for i, hasList := range []bool{true, false} {
		session := fmt.Sprintf("ses_reads_%d", i)
		list := s.signIn(session, ownTopic)
		own := s.holds(session, nil).Seq
		s.fanoutPasses(s.lastNumber())
		if !hasList {
			s.ask(session, native.SessionListStatusEnded, native.SessionListRequest{End: list.ListID})
		}
		s.fillsWithGaps(session, stores.StoredGap{
			ID: newID(), Kind: native.SessionMailGapKindLost, Session: session, MailboxID: mailIdentity, Since: 2, OpenStart: true, Noted: true,
		})
		stood := s.gapIDs(session)
		page := s.mail(session, nil)
		require.Equal(t, stood[:32], toldIn(page))
		require.Equal(t, !hasList, page.GapsFull)
		require.Empty(t, page.Copies)
		require.NotZero(t, page.RetryAfterMs)
		s.saves(session, page)
		require.Equal(t, stood[32:], s.gapIDs(session))
		if !hasList {
			var refused *Refused
			_, err := s.mailOf(s.context(), s.replica, session, nil)
			require.ErrorAs(t, err, &refused)
			require.Equal(t, native.SessionCallRefusalNoList, refused.Code)
			s.signIn(session, ownTopic)
		}
		page = s.mail(session, nil)
		require.Equal(t, s.gapIDs(session), toldIn(page))
		require.Contains(t, toldIn(page), stood[32])
		require.Equal(t, map[string][]uint64{session: {own}}, seqsOf(page))
	}
}

func TestAReceiptEndsItsGapsAlsoWhereNothingElseOfItCounts(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, replaced = "ses_a", "ses_b"
	s.signIn(session, ownTopic)
	s.replaces(session, replaced)
	place := s.holds(replaced, nil)
	for _, name := range []string{session, replaced} {
		s.fillsWithGaps(name)
	}
	ended := []native.SessionGapID{{Session: session, GapID: s.gapIDs(session)[0]}, {Session: session, GapID: s.gapIDs(replaced)[1]}}
	left := append(s.gapIDs(session)[1:], append(s.gapIDs(replaced)[:1:1], s.gapIDs(replaced)[2:]...)...)
	s.changeCopy(replaced, func(copied *stores.ListCopy) { copied.RecordsID = "records-before" })
	before := map[string]stores.Session{session: s.record(session), replaced: s.record(replaced)}
	stood := append(s.gapIDs(session), s.gapIDs(replaced)...)
	var refused *Refused
	_, err := s.receiptOf(s.replica, session, fullScope, native.SessionReceiptRequest{MailboxID: "mail-x." + lossValue, Gaps: ended})
	require.ErrorAs(t, err, &refused)
	require.Equal(t, stood, append(s.gapIDs(session), s.gapIDs(replaced)...), "it names other mailboxes")

	for range 2 {
		_, err := s.receiptOf(s.replica, session, fullScope, native.SessionReceiptRequest{Places: only(replaced, place), Gaps: ended})
		require.ErrorIs(t, err, lists.ErrBackup)
		require.Equal(t, left, append(s.gapIDs(session), s.gapIDs(replaced)...))
		for name, record := range before {
			stands := s.record(name)
			require.Equal(t, record.Place.Seq, stands.Place.Seq, name)
			require.Equal(t, record.OthersPlace, stands.OthersPlace, name)
			require.Equal(t, record.Unfinished, stands.Unfinished, name)
			require.Equal(t, record.NotedLost, stands.NotedLost, name)
		}
	}
}
