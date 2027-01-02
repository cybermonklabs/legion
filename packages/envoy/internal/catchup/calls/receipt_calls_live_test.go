//go:build natslive

package calls

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/chains"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	anotherGap = "44444444444444444444444444444444"
	unknownGap = "55555555555555555555555555555555"
)

var otherScope = func() native.CanonicalScope {
	scope := fullScope
	scope.BindingGeneration++
	return scope
}()

func (s *stocked) wakes(session string) {
	s.t.Helper()
	s.notes(session, stores.StoredGap{ID: gapID, Kind: native.SessionMailGapKindWentBack, Session: session, MailboxID: mailIdentity, Since: 1, Noted: true})
	list := s.handover(session, "", 0)
	list.Handover = nil
	s.plant(session, list)
}

func (s *stocked) receiptOf(p *replica, session string, scope native.CanonicalScope, request native.SessionReceiptRequest) (native.SessionPlaces, error) {
	s.t.Helper()
	if request.MailboxID == "" {
		request.MailboxID = mailIdentity
	}
	return p.calls.Receipt(s.context(), p.conn, callerOf(s.t, session, scope), request)
}

func (s *stocked) confirms(session string, request native.SessionReceiptRequest, want map[string]native.SessionPlace) {
	s.t.Helper()
	got, err := s.receiptOf(s.replica, session, fullScope, request)
	require.NoError(s.t, err)
	require.Equal(s.t, native.SessionPlaces{MailboxID: mailIdentity, LogID: logIdentity, Places: want}, got)
}

func only(session string, place native.SessionPlace) map[string]native.SessionPlace {
	return map[string]native.SessionPlace{session: place}
}

func beside(places map[string]native.SessionPlace, session string, place native.SessionPlace) map[string]native.SessionPlace {
	out := maps.Clone(places)
	out[session] = place
	return out
}

var noPlace = native.SessionPlace{LogID: logIdentity}

func handledAt(place native.SessionPlace) *native.SessionHandled {
	return &native.SessionHandled{LogID: place.LogID, LogSeq: place.LogSeq, MessageID: strings.Repeat("a", 64)}
}

func TestAReceiptGoesByTheLastFinishedEntry(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, replaced = "ses_a", "ses_b"
	list := s.signIn(session, ownTopic)
	s.replaces(session, replaced)
	inherited := s.holds(replaced, nil)
	for _, why := range []lists.Why{lists.Change, lists.Lost} {
		own := s.holds(session, nil)
		s.beginsToWrite(session, list, why)
		before := s.copy(session)
		s.confirms(session, native.SessionReceiptRequest{Places: only(session, own)}, beside(only(session, own), replaced, noPlace))
		require.Equal(t, before, s.copy(session), "%s: whoever writes the entry goes on alone", why)
		seq, _ := s.entry(session)
		require.Equal(t, list.ListSeq, seq, why)
		require.Equal(t, own.Seq, s.record(session).Place.Seq, why)
	}

	s.changeCopy(replaced, func(copied *stores.ListCopy) {
		copied.Writing = &stores.WritingList{
			LogID: logIdentity, Write: ownWrite, Count: 2, After: copied.Newest.Seq, WriteBefore: copied.Newest.Write, Why: string(lists.Renewal),
			Above: copied.Newest.Seq, Since: s.clock.Now().UnixMilli(), List: copied.Newest.List,
		}
	})
	got, err := s.receiptOf(s.replica, session, fullScope, native.SessionReceiptRequest{Places: only(replaced, inherited)})
	require.NoError(t, err)
	require.Contains(t, got.Places, session)
	require.JSONEq(t, fmt.Sprintf(`{"seq":%d,"log_seq":%d}`, inherited.Seq, inherited.LogSeq), string(s.record(replaced).OthersPlace))
}

func TestAReceiptUnderOlderRightsMovesNoPlace(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session = "ses_a"
	list := s.signIn(session, ownTopic)
	first, second := s.holds(session, nil), s.holds(session, nil)
	s.notes(session, stores.StoredGap{ID: gapID, Kind: native.SessionMailGapKindLost, Session: session, MailboxID: mailIdentity, Since: 1, Noted: true})
	got, err := s.receiptOf(s.replica, session, otherScope, native.SessionReceiptRequest{
		Places: only(session, native.SessionPlace{Seq: second.Seq + 100, LogID: logIdentity, LogSeq: second.LogSeq}), Handled: handledAt(first), Gaps: []native.SessionGapID{{Session: session, GapID: gapID}},
	})
	require.NoError(t, err, "a place that does not count is never too high")
	require.Equal(t, only(session, noPlace), got.Places)
	require.Empty(t, s.gaps(session))
	require.Contains(t, string(s.record(session).Handled), fmt.Sprintf(`"log_seq":%d`, first.LogSeq))

	s.notes(session, stores.StoredGap{ID: anotherGap, Kind: native.SessionMailGapKindLost, Session: session, MailboxID: mailIdentity, Since: 1, Noted: true})
	proxy := testnats.StartProxy(t, s.cluster.URLs()[0])
	behind := s.equips(s.startReplica(proxy.URL()))
	held := proxy.Withhold(recordsBucket+"session."+session, "")
	type answer struct {
		places native.SessionPlaces
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		places, err := s.receiptOf(behind, session, fullScope, native.SessionReceiptRequest{
			Places: only(session, first), Handled: handledAt(second), Gaps: []native.SessionGapID{{Session: session, GapID: anotherGap}},
		})
		answered <- answer{places, err}
	}()
	testwait.Receive(t, "the write of the receipt", held.Held())
	changed, err := s.calls.List(s.context(), s.conn, callerOf(t, session, otherScope), startOn(&list.SessionListBase), noPresence)
	require.NoError(t, err)
	require.Equal(t, native.SessionListStatusStored, changed.Status)
	require.Equal(t, callerOf(t, session, otherScope).ContextID, s.record(session).ContextID)
	held.Release()
	late := testwait.Receive(t, "the answer to the receipt", answered)
	require.NoError(t, late.err)
	require.Equal(t, only(session, noPlace), late.places.Places, "a copy that the new rights show would be passed unread")
	require.Zero(t, s.record(session).Place.Seq)
	require.Empty(t, s.gaps(session))
	require.Contains(t, string(s.record(session).Handled), fmt.Sprintf(`"log_seq":%d`, second.LogSeq))
}

func TestAReceiptEndsItsGapsBeforeItNotesNewOnes(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session = "ses_a"
	s.signIn(session, ownTopic)
	for range 5 {
		s.holds(session, nil)
	}
	present := strings.Repeat("f", 32)
	mailboxes := "mail-a." + present
	full := make([]stores.StoredGap, 32)
	for i := range full {
		full[i] = stores.StoredGap{ID: newID(), Kind: native.SessionMailGapKindLost, Session: session, MailboxID: fmt.Sprintf("mail-%d", i), Since: 1, Noted: true}
	}
	full[1].MailboxID = mailboxes
	s.notes(session, full...)
	s.changeRecord(session, func(record *stores.Session) { record.Place = stores.CopyPosition{Seq: 5, LogSeq: 1} })
	s.loses(native.FanoutLossStoreMailboxes, native.FanoutLoss{Value: present, Before: lossValue, Through: 3, At: 1, StreamID: "mail-a"})

	written := s.last(recordsStream)
	got, err := s.receiptOf(s.replica, session, fullScope, native.SessionReceiptRequest{
		MailboxID: mailboxes, Gaps: []native.SessionGapID{{Session: session, GapID: full[0].ID}},
	})
	require.NoError(t, err)
	require.Equal(t, uint64(3), got.Places[session].Seq)
	require.Equal(t, written+2, s.last(recordsStream), "the ended gap is one write, the cut with its gap another")
	record := s.record(session)
	require.Equal(t, mailboxes, record.MailboxID)
	require.Equal(t, uint64(3), record.Place.Seq)
	ids := s.gapIDs(session)
	require.Len(t, ids, 32, "with room again the new gap joins no other")
	require.NotContains(t, ids, full[0].ID)
	require.Contains(t, ids, full[1].ID)
	require.Equal(t, mailboxes, s.gaps(session)[31].MailboxID)
}

func TestAGapIsEndedByItsNameAlone(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, replaced = "ses_a", "ses_b"
	s.signIn(session, ownTopic)
	s.replaces(session, replaced)
	s.holds(replaced, nil)
	alike := func(id string) stores.StoredGap {
		return stores.StoredGap{ID: id, Kind: native.SessionMailGapKindLost, Session: session, MailboxID: mailIdentity, Since: 1, Noted: true}
	}
	s.notes(session, alike(gapID), alike(anotherGap))
	s.notes(replaced, alike(firstWrite), alike(ownWrite))
	places := beside(only(session, noPlace), replaced, noPlace)
	s.confirms(session, native.SessionReceiptRequest{}, places)

	written := s.last(recordsStream)
	s.confirms(session, native.SessionReceiptRequest{Gaps: []native.SessionGapID{{Session: session, GapID: unknownGap}}}, places)
	require.Equal(t, written, s.last(recordsStream), "an unknown id ends nothing and is no error")

	s.confirms(session, native.SessionReceiptRequest{Gaps: []native.SessionGapID{{Session: replaced, GapID: gapID}, {Session: session, GapID: ownWrite}}}, places)
	require.Equal(t, []string{anotherGap}, s.gapIDs(session))
	require.Equal(t, []string{firstWrite}, s.gapIDs(replaced))
}

func TestAReceiptNamesEveryMailboxThatIsRead(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, waits, read, woken = "ses_a", "ses_waits", "ses_read", "ses_woken"
	s.signIn(session, ownTopic)
	s.replaces(session, waits, read, woken)
	first, own := s.holds(session, nil), s.holds(session, nil)
	s.holds(waits, nil)
	inherited := s.holds(read, nil)
	asleep := s.holds(woken, nil)
	s.wakes(woken)
	s.fanoutPasses(s.lastNumber())

	receipt := native.SessionReceiptRequest{Places: beside(beside(only(session, own), read, inherited), woken, asleep), Handled: handledAt(own)}
	want := beside(only(session, own), waits, noPlace)
	s.confirms(session, receipt, want)
	s.namesStand(session, []int{1}, waits, read, woken)
	require.Empty(t, s.record(woken).OthersPlace)
	require.Equal(t, 3, s.fate(Confirmed), "two own copies and the one that was inherited")

	written := s.last(recordsStream)
	s.confirms(session, receipt, want)
	s.confirms(session, native.SessionReceiptRequest{Places: only(session, first), Handled: handledAt(first)}, want)
	require.Equal(t, written, s.last(recordsStream), "a repeat and a lower place change nothing")
	require.Equal(t, 3, s.fate(Confirmed))
	s.advance(time.Minute)
	s.confirms(session, receipt, want)
	s.namesStand(session, nil, waits, woken)
	require.Equal(t, written+1, s.last(recordsStream))

	_, err := s.receiptOf(s.replica, session, fullScope, native.SessionReceiptRequest{MailboxID: "mail-x." + lossValue, Places: only(session, own)})
	var refused *Refused
	require.ErrorAs(t, err, &refused)
	require.Equal(t, Refused{Code: native.SessionCallRefusalOtherMailbox, MailboxID: mailIdentity}, *refused)
}

func TestAReplacedSessionThatWakesKeepsItsCopies(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, confirmed, turnedDown = "ses_a", "ses_b", "ses_c"
	s.signIn(session, ownTopic)
	s.replaces(session, confirmed, turnedDown)
	own, first, second := s.holds(session, nil), s.holds(confirmed, nil), s.holds(turnedDown, nil)
	proxy := testnats.StartProxy(t, s.cluster.URLs()[0])
	behind := s.equips(s.startReplica(proxy.URL()))

	held := proxy.Withhold(recordsBucket+"session."+confirmed, "")
	receipts := make(chan map[string]native.SessionPlace, 1)
	go func() {
		got, err := s.receiptOf(behind, session, fullScope, native.SessionReceiptRequest{Places: beside(only(session, own), confirmed, first)})
		if err != nil {
			t.Errorf("the receipt was not taken: %v", err)
		}
		receipts <- got.Places
	}()
	testwait.Receive(t, "the write into the record of the first replaced session", held.Held())
	s.wakes(confirmed)
	held.Release()
	places := testwait.Receive(t, "the answer to the receipt", receipts)
	require.Equal(t, beside(only(session, own), turnedDown, noPlace), places)
	require.Empty(t, s.record(confirmed).OthersPlace)
	require.Equal(t, []string{gapID}, s.gapIDs(confirmed))

	held = proxy.Withhold(recordsBucket+"session."+turnedDown, "")
	statuses := make(chan string, 1)
	go func() {
		got, err := s.refusalOf(behind, session, fullScope, turnedDown, second.Seq)
		if err != nil {
			t.Errorf("the refusal has no answer: %v", err)
		}
		statuses <- got
	}()
	testwait.Receive(t, "the write into the record of the second replaced session", held.Held())
	s.wakes(turnedDown)
	held.Release()
	require.Equal(t, native.SessionRefuseStatusNotHere, testwait.Receive(t, "the answer to the refusal", statuses))
	require.Empty(t, s.record(turnedDown).Refused)
	require.Empty(t, s.letters(), "nobody is told of a copy that its own session can still take")
}

func TestARecordWhosePlaceLiesAboveEachCopyIsCounted(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	const session, replaced = "ses_a", "ses_b"
	s.signIn(session, ownTopic)
	s.replaces(session, replaced)
	older, own := s.holds(session, nil), s.holds(session, nil)
	inherited := s.holds(replaced, nil)
	wrong := func() int {
		s.replica.mu.Lock()
		defer s.replica.mu.Unlock()
		return len(slices.DeleteFunc(slices.Clone(s.found), func(found lists.Case) bool { return found != PlaceWrong }))
	}

	early := native.SessionPlace{Seq: inherited.Seq, LogID: logIdentity, LogSeq: inherited.LogSeq}
	written := s.last(recordsStream)
	_, err := s.receiptOf(s.replica, session, fullScope, native.SessionReceiptRequest{Places: only(session, early), Handled: handledAt(own), Gaps: []native.SessionGapID{{Session: session, GapID: gapID}}})
	require.ErrorIs(t, err, ErrPlaceTooHigh)
	var again *lists.TryAgain
	require.ErrorAs(t, err, &again)
	require.Equal(t, written, s.last(recordsStream), "nothing of it is written")
	require.Zero(t, wrong(), "fan-out's row can be a moment behind")

	s.changeRecord(session, func(record *stores.Session) { record.Place = stores.CopyPosition{Seq: own.Seq, LogSeq: own.LogSeq} })
	s.putRow(session, copied(older.Seq, 0))
	s.confirms(session, native.SessionReceiptRequest{Places: only(session, older)}, beside(only(session, own), replaced, noPlace))
	require.Zero(t, wrong(), "the copy stands, so the row has lost its number")

	s.changeRecord(session, func(record *stores.Session) { record.Place = stores.CopyPosition{Seq: 900, LogSeq: 1} })
	s.serversSay(900, chains.Single{Found: chains.Nowhere})
	stands := beside(only(session, native.SessionPlace{Seq: 900, LogID: logIdentity, LogSeq: 1}), replaced, noPlace)
	s.confirms(session, native.SessionReceiptRequest{Places: only(session, older)}, stands)
	require.Equal(t, 1, wrong())

	s.changeRecord(session, func(record *stores.Session) { record.Place = stores.CopyPosition{} })
	s.changeRecord(replaced, func(record *stores.Session) { record.OthersPlace = json.RawMessage(`{"seq":900,"log_seq":1}`) })
	_, err = s.receiptOf(s.replica, session, fullScope, native.SessionReceiptRequest{})
	require.NoError(t, err)
	require.Equal(t, 2, wrong(), "the record of the replaced session is wrong")
}
