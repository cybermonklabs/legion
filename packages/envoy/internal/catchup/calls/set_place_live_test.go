//go:build natslive

package calls

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/chains"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (s *stocked) placeSet(p *replica, session string) (PlaceSet, error) {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(s.context(), 4*time.Second)
	defer cancel()
	return p.calls.SetPlace(ctx, p.conn, session)
}

func (s *stocked) setsPlace(session string) PlaceSet {
	s.t.Helper()
	got, err := s.placeSet(s.replica, session)
	require.NoError(s.t, err)
	return got
}

func (s *stocked) mailboxesBeginAt(seq uint64) {
	s.t.Helper()
	require.NoError(s.t, s.js.PurgeStream(native.MailboxStream, &nats.StreamPurgeRequest{Sequence: seq}))
}

func (s *stocked) hasStretch(session string, to uint64) {
	s.t.Helper()
	s.changeRecord(session, func(record *stores.Session) {
		record.GivenAgain = json.RawMessage(fmt.Sprintf(`{"mailbox_id":%q,"next":1,"to":%d,"since":1,"given_at":77}`, record.MailboxID, to))
		record.LastGivenAgain = json.RawMessage(fmt.Sprintf(`{"request_id":%q,"result":{"status":"marked","given_at":77,"from":1,"to":%d,"ends_open":false}}`, oneWish, to))
	})
}

func TestAWrongPlaceIsSetBack(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, reader, replaced, quiet, works = "ses_a", "ses_b", "ses_c", "ses_d", "ses_e"
	for _, name := range []string{session, reader, quiet, works} {
		s.signIn(name, ownTopic)
	}
	s.isUnfinished(reader, replaced)
	ended := s.holds(quiet, nil)
	s.holds(session, nil)
	s.mailboxesBeginAt(ended.Seq + 2)
	first := ended.Seq + 2
	var stand []uint64
	var last native.SessionPlace
	for range 3 {
		last = s.holds(session, nil)
		stand = append(stand, last.Seq)
	}
	inherited, end := s.holds(replaced, nil), s.holds(replaced, nil)
	present := s.holds(works, nil)
	above := s.holds("ses_foreign", nil)
	s.fanoutPasses(s.lastNumber())
	log, err := s.js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	logFirst := log.State.FirstSeq
	s.hasHandled(session, above)
	for _, name := range []string{session, replaced} {
		s.hasStretch(name, above.Seq)
	}
	answered := Given{Status: "marked", GivenAt: 77, From: 1, To: above.Seq, EndsOpen: new(bool)}
	s.hasHandled(replaced, inherited)
	s.othersHave(replaced, above)
	s.hasHandled(works, present)
	s.hasHandled(quiet, ended)

	want := &ReportPlace{Seq: first - 1, LogSeq: logFirst - 1}
	written := s.last(recordsStream)
	require.Equal(t, PlaceSet{Status: "set", Place: want}, s.setsPlace(session))
	require.Equal(t, written+1, s.last(recordsStream), "the place and its gap are one write")
	numbers := s.numbersIn(session)
	require.Equal(t, first-1, numbers.Place.Seq)
	require.Nil(t, numbers.GivenAgain, "all that stands comes again anyway")
	gaps := s.gaps(session)
	require.Len(t, gaps, 1)
	require.Equal(t, []string{native.SessionMailGapKindLost, session, mailIdentity}, []string{gaps[0].Kind, gaps[0].Session, gaps[0].MailboxID})
	page := s.mail(session, nil)
	require.Equal(t, map[string][]uint64{session: stand}, seqsOf(page))
	require.Empty(t, page.GivenAgain)
	require.Equal(t, []string{gaps[0].ID}, toldIn(page))
	s.writesNothing("a repeat", func() {
		require.Equal(t, PlaceSet{Status: "right", Place: want}, s.setsPlace(session))
		require.Equal(t, answered, s.givesAgain(oneWish, session, ""), "the ended stretch has its answer")
	})
	s.confirms(session, native.SessionReceiptRequest{Places: only(session, last), Gaps: []native.SessionGapID{{Session: session, GapID: gaps[0].ID}}}, only(session, last))
	page = s.mail(session, nil)
	require.Empty(t, page.Copies)
	require.Empty(t, page.GivenAgain, "each copy came once")

	require.Equal(t, PlaceSet{Status: "set", Place: want}, s.setsPlace(replaced))
	numbers = s.numbersIn(replaced)
	require.Equal(t, []uint64{first - 1, first - 1}, []uint64{numbers.Place.Seq, numbers.OthersPlace.Seq})
	require.Nil(t, numbers.GivenAgain)
	gaps = s.gaps(replaced)
	require.Len(t, gaps, 1)
	s.advance(2 * time.Minute)
	page = s.mail(reader, nil)
	require.Equal(t, map[string][]uint64{replaced: {inherited.Seq, end.Seq}}, seqsOf(page))
	require.Empty(t, page.GivenAgain)
	_, err = s.receiptOf(s.replica, reader, fullScope, native.SessionReceiptRequest{Places: only(replaced, end), Gaps: []native.SessionGapID{{Session: replaced, GapID: gaps[0].ID}}})
	require.NoError(t, err)
	s.advance(time.Minute)
	s.stands(reader)
	s.namesStand(reader, nil)

	for name, place := range map[string]native.SessionPlace{works: present, quiet: ended} {
		s.hasStretch(name, place.Seq)
		s.writesNothing(name, func() {
			require.Equal(t, PlaceSet{Status: "right", Place: &ReportPlace{Seq: place.Seq, LogSeq: place.LogSeq}}, s.setsPlace(name), name)
		})
	}

	s.notes(quiet, fullOfGaps(quiet)...)
	s.hasHandled(quiet, above)
	require.Equal(t, PlaceSet{Status: "set", Place: want}, s.setsPlace(quiet))
	require.Len(t, s.gaps(quiet), native.SessionMailPageMaxGaps+1, "a loss always has room")

	s.hasHandled(works, native.SessionPlace{Seq: s.last(native.MailboxStream) + 900, LogSeq: above.LogSeq})
	require.Equal(t, PlaceSet{Status: "set", Place: want}, s.setsPlace(works), "no server has a number above the last one, whatever the reader of old mail says")
}

func TestSetPlaceLeavesWhatItCannotJudge(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	young := func(session string, change func(row *native.FanoutRow)) {
		row := s.rowOf(session)
		row.StoredAt = testwait.Now().UnixNano()
		change(&row)
		s.fanoutReads(session, row)
	}
	above := s.holds("ses_foreign", nil)
	for _, row := range []struct {
		name   string
		stands func(session string)
		status string
	}{
		{"nobody knows it", func(string) {}, "not_known_here"},
		{"the row names a young copy that is gone", func(session string) {
			s.signIn(session, ownTopic)
			lost := s.holds(session, nil).Seq
			require.NoError(t, s.js.DeleteMsg(native.MailboxStream, lost))
			s.serversSay(lost, chains.Single{Found: chains.Nowhere})
			young(session, func(*native.FanoutRow) {})
			s.hasHandled(session, s.holds("ses_foreign", nil))
		}, "not_there"},
		{"the mailboxes have lost their beginning, and with it a young copy that the row names", func(session string) {
			s.signIn(session, ownTopic)
			s.holds(session, nil)
			young(session, func(*native.FanoutRow) {})
			s.mailboxesBeginAt(s.holds("ses_foreign", nil).Seq)
		}, "not_there"},
		{"the row names a number above the last one", func(session string) {
			s.signIn(session, ownTopic)
			s.holds(session, nil)
			young(session, func(row *native.FanoutRow) { row.Copy = above.Seq + 900 })
		}, "not_there"},
		{"it is on the old path", func(session string) {
			s.signIn(session, ownTopic)
			s.moved(session, movedAway(7))
		}, "right"},
		{"its record counts in the mailboxes from before", func(session string) {
			s.signIn(session, ownTopic)
			s.holds(session, nil)
			s.fanoutPasses(s.lastNumber())
			s.changeRecord(session, func(record *stores.Session) {
				record.MailboxID, record.Place = "mail-before."+lossValue, stores.CopyPosition{Seq: 9000, LogSeq: 1}
			})
		}, "right"},
		{"nobody could read its move", func(session string) {
			s.signIn(session, ownTopic)
			s.spoilsTheMove(session)
		}, ""},
		{"nobody knows its move", func(session string) {
			s.signIn(session, ownTopic)
			s.moved(session, native.Transfer{State: native.TransferUnknown})
		}, ""},
		{"nobody could read its presence", func(session string) { s.cannotBeSeen(session) }, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			session := "ses_" + newID()
			row.stands(session)
			if row.status != "not_known_here" && s.record(session).MailboxID != "" {
				s.hasStretch(session, above.Seq)
			}
			s.writesNothing(row.name, func() {
				got, err := s.placeSet(s.replica, session)
				var again *lists.TryAgain
				require.Equal(t, row.status == "", errors.As(err, &again), "%v", err)
				require.Equal(t, row.status, got.Status)
			})
		})
	}
}

func TestACopyForWhichNoServerAnswersIsNamedSo(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const named, passed = "ses_a", "ses_b"
	s.signIn(named, ownTopic)
	s.signIn(passed, ownTopic)
	s.holds(passed, nil)
	silent := s.holds(named, nil)
	require.NoError(t, s.js.DeleteMsg(native.MailboxStream, silent.Seq))
	s.serversSay(silent.Seq, chains.Single{Found: chains.NoAnswer})
	s.hasHandled(passed, silent)
	_, err := s.refusalOf(s.replica, named, fullScope, named, silent.Seq)
	require.ErrorIs(t, err, ErrCopyUnanswered)
	for _, session := range []string{named, passed} {
		_, err = s.placeSet(s.replica, session)
		require.ErrorIs(t, err, ErrCopyUnanswered, session)
	}
}
