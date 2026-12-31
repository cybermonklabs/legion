//go:build natslive

package calls

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (s *stocked) fillsWithGaps(session string) {
	s.t.Helper()
	gaps := make([]stores.StoredGap, native.SessionMailPageMaxGaps)
	for i := range gaps {
		gaps[i] = stores.StoredGap{ID: newID(), Kind: native.SessionMailGapKindWentBack, Session: session, MailboxID: mailIdentity, Since: 1, Noted: true}
	}
	s.notes(session, gaps...)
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
