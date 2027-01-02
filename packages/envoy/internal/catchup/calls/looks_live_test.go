//go:build natslive

package calls

import (
	"cmp"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestANameThatLeadsNowhereLeavesAtTheSecondLook(t *testing.T) {
	s := startHandovers(t)
	const session, wentBack, asked, foreign, live = "ses_n", "ses_back", "ses_asked", "ses_foreign", "ses_live"
	s.starts(session, wentBack, asked, live)
	s.belongsToAnother(foreign)
	s.hearsLater(session, asked)
	s.keepsNames(session, func(value *stores.Replaced) { value.Sessions[0].BackBy = 7 }, wentBack, asked, foreign, live)
	names := []string{asked, wentBack, foreign, live}
	s.changeRecord(session, func(record *stores.Session) { record.Unfinished = names })
	s.stands(session)
	s.namesStand(session, []int{0, 1, 2, 3}, names...)
	s.isLookedFor(live, session)
	s.isNotLookedFor(wentBack, foreign)

	s.advance(time.Minute / 2)
	for range 10 {
		_, err := s.receiptOf(s.replica, session, fullScope, native.SessionReceiptRequest{})
		require.NoError(t, err)
	}
	s.namesStand(session, []int{0, 1, 2, 3}, names...)
	s.advance(time.Minute / 2)
	_, err := s.receiptOf(s.replica, session, fullScope, native.SessionReceiptRequest{})
	require.NoError(t, err)
	s.namesStand(session, []int{0, 1, 2, 3}, names...)
	s.stands(session)
	s.namesStand(session, nil)
}

func TestALookStaysWhileItsNameLeadsNowhere(t *testing.T) {
	s := startHandovers(t)
	const older, replaced, session = "ses_a", "ses_c", "ses_d"
	s.starts(replaced, session)
	s.startsAndLeaves(older)
	request, caller, ctx := s.naming(replaced, older), callerOf(t, replaced, fullScope), s.context()
	network := testnats.StartProxy(t, s.cluster.URLs()[0])
	p := s.equips(s.startReplica(network.URL()))
	held := network.Withhold(native.SessionListPrefix+older, "")
	words := make(chan native.SessionReplaced, 1)
	go func() {
		got, _ := p.calls.List(ctx, p.conn, caller, request, noPresence)
		words <- got.Replaced[older]
	}()
	testwait.Receive(t, "the older handover to stand still", held.Held())
	s.leaves(replaced)
	s.takes(session, replaced)
	held.Release()
	require.Equal(t, native.SessionReplaced{Status: native.SessionReplacedStatusLater}, testwait.Receive(t, "the answer", words))
	require.Equal(t, replaced, s.lastEntry(older).Handover.To)
	require.Empty(t, s.leadsTo(older), "it stands above the handover to the next session")
	s.isLookedFor(older, replaced)

	s.advance(10 * time.Second)
	s.isGoneThrough(older)
	require.Equal(t, session, s.leadsTo(older))
	require.Contains(t, s.record(session).Unfinished, older)
	require.ElementsMatch(t, []string{replaced, older}, s.namesOf(session))
	s.isGoneThrough(older)
	s.isNotLookedFor(older)
}

func TestALookEndsOnlyOnceTheReaderHasTheNames(t *testing.T) {
	s := startHandovers(t)
	for _, names := range []struct {
		older, replaced, reader, next string
		closed, left                  bool
	}{
		{"ses_a0", "ses_s0", "ses_w0", "ses_v0", false, false},
		{"ses_a1", "ses_s1", "ses_w1", "ses_v1", true, false},
		{"ses_a2", "ses_s2", "ses_w2", "ses_v2", true, true},
	} {
		s.starts(names.replaced, names.reader, names.next)
		s.startsAndLeaves(names.older)
		s.takes(names.replaced, names.older)
		s.hearsLater(names.reader, names.replaced)
		s.leaves(names.replaced)
		s.handsOver(names.replaced, names.reader)
		number, _ := s.entry(names.reader)
		s.keepsNames(names.reader, func(value *stores.Replaced) {
			if names.closed {
				value.ClosedAt = &number
			}
		})
		s.changeRecord(names.reader, func(record *stores.Session) { record.Unfinished = nil })
		if names.left {
			s.advance(time.Minute)
		}

		s.isGoneThrough(names.replaced)
		if names.closed && !names.left {
			s.isLookedFor(names.replaced, names.reader)
			require.Empty(t, s.namesOf(names.reader))
		} else {
			s.isNotLookedFor(names.replaced)
			require.Equal(t, []string{names.replaced, names.older}, s.namesOf(names.reader))
			require.ElementsMatch(t, []string{names.replaced, names.older}, s.record(names.reader).Unfinished)
		}
		s.leaves(names.reader)
		s.takes(names.next, names.reader)
		s.isGoneThrough(names.replaced)
		s.isNotLookedFor(names.replaced)
		for _, name := range []string{names.reader, names.replaced, names.older} {
			require.Equal(t, names.next, s.leadsTo(name))
			require.Contains(t, s.namesOf(names.next), name)
			require.Contains(t, s.record(names.next).Unfinished, name)
		}
	}
}

func TestASessionOfARestoredRecordNamesItsSessionsAgain(t *testing.T) {
	s := startHandovers(t)
	const older, woken, reader = "ses_a", "ses_b", "ses_d"
	s.starts(older, woken, reader)
	arrived := s.holds(older, nil).Seq
	s.hearsLater(woken, older)
	s.leaves(older, woken)
	s.handsOver(older, woken)
	s.keepsNames(woken, nil)
	s.changeRecord(woken, func(record *stores.Session) { record.Unfinished, record.StatedRecordsID = nil, "records-before" })
	s.takes(reader, woken)
	require.Equal(t, reader, s.leadsTo(older))
	require.Equal(t, []string{woken}, s.namesOf(reader))

	network := testnats.StartProxy(t, s.cluster.URLs()[0])
	p := s.equips(s.startReplica(network.URL()))
	held := network.Withhold(recordsBucket+"replaced."+reader, "")
	ended := make(chan error, 1)
	go func() { ended <- p.goesThrough(older) }()
	testwait.Receive(t, "the end of the look to stand still before it writes the name", held.Held())
	s.runs(woken)
	again := startOn(s.base(woken))
	if s.stands(woken).ReplacesWanted {
		again.Replaces = []string{older}
	}
	s.ask(woken, native.SessionListStatusStored, again)
	require.Equal(t, woken, s.leadsTo(older))
	held.Release()
	require.NoError(t, testwait.Receive(t, "the end of the look", ended))
	s.isNotLookedFor(older)
	require.Equal(t, []string{woken, older}, s.namesOf(reader), "the look has ended by what it had read")

	s.fanoutPasses(s.lastNumber())
	require.Equal(t, map[string][]uint64{older: {arrived}}, seqsOf(s.mail(woken, nil)))
	require.Empty(t, seqsOf(s.mail(reader, nil)))
	for range 2 {
		s.stands(woken)
		s.advance(time.Minute)
	}
	require.Contains(t, s.record(woken).Unfinished, older)
}

func TestANameWithoutAnAnswerStaysUnfinished(t *testing.T) {
	s := startHandovers(t)
	const session, replaced = "ses_n", "ses_s"
	s.starts(session)
	s.startsAndLeaves(replaced)
	arrived := s.holds(replaced, nil).Seq
	stood := s.copy(replaced)
	request := s.naming(session, replaced)
	s.put(recordsBucket+"list."+replaced, []byte("{}"))
	require.Equal(t, native.SessionReplacedStatusTryAgain, s.ask(session, native.SessionListStatusStored, request).Replaced[replaced].Status)
	_, _, err := s.calls.MailStands(s.context(), s.conn, session)
	var again *lists.TryAgain
	require.ErrorAs(t, err, &again)
	s.namesStand(session, nil, replaced)
	body, err := stores.EncodeListCopy(stood)
	require.NoError(t, err)
	s.put(recordsBucket+"list."+replaced, body)

	s.stands(session)
	s.isLookedFor(replaced, session)
	s.isGoneThrough(replaced)
	require.Equal(t, session, s.leadsTo(replaced))
	s.fanoutPasses(s.lastNumber())
	require.Equal(t, map[string][]uint64{replaced: {arrived}}, seqsOf(s.mail(session, nil)))
	s.advance(time.Minute)
	s.stands(session)
	s.namesStand(session, nil, replaced)
}

func TestAStoredNameIsNoProof(t *testing.T) {
	s := startHandovers(t)
	const session, foreign = "ses_n", "ses_x"
	s.starts(session)
	s.belongsToAnother(foreign)
	s.holds(foreign, nil)
	s.fanoutPasses(s.lastNumber())
	s.keepsNames(session, nil, foreign)
	s.changeRecord(session, func(record *stores.Session) { record.Unfinished = []string{foreign} })
	s.stands(session)
	s.isRenewed(session)
	s.isGoneThrough(foreign)
	s.isNotLookedFor(foreign)
	require.Nil(t, s.lastEntry(foreign).Handover)
	require.Empty(t, seqsOf(s.mail(session, nil)))

	look, err := stores.EncodeLook(stores.Look{For: session, Since: 1})
	require.NoError(t, err)
	s.put(recordsBucket+"look."+foreign, look)
	s.isGoneThrough(foreign)
	require.Nil(t, s.lastEntry(foreign).Handover, "a look is no proof either")
}

func TestALookWaitsForWhoeverAsked(t *testing.T) {
	s := startHandovers(t)
	asks := func(name string, sessions ...string) (replaced string) {
		replaced = "ses_s_" + name
		s.starts(append(sessions, replaced)...)
		for _, session := range sessions {
			s.hearsLater(session, replaced)
		}
		s.isLookedFor(replaced, sessions...)
		return replaced
	}
	waits := func(replaced string) {
		t.Helper()
		s.isGoneThrough(replaced)
		require.Nil(t, s.lastEntry(replaced).Handover)
		_, look := s.look(replaced)
		require.NotNil(t, look)
	}
	comes := func(replaced, session string) {
		t.Helper()
		s.isGoneThrough(replaced)
		require.Equal(t, session, s.leadsTo(replaced))
		require.Contains(t, s.record(session).Unfinished, replaced)
		s.isNotLookedFor(replaced)
	}

	alone := asks("alone", "ses_alone")
	waits(alone)
	s.leaves("ses_alone", alone)
	waits(alone)
	stood, _ := s.look(alone)
	s.advance(7 * time.Hour)
	waits(alone)
	again, _ := s.look(alone)
	require.Greater(t, again, stood, "it would end by its age")
	s.runs("ses_alone")
	comes(alone, "ses_alone")

	second := asks("second", "ses_first", "ses_second")
	s.leaves("ses_first", second)
	comes(second, "ses_second")
	s.hearsWentTo("ses_first", second, "ses_second")

	moved := asks("moved", "ses_moved")
	s.leaves("ses_moved")
	s.starts("ses_after")
	s.takes("ses_after", "ses_moved")
	s.leaves(moved)
	comes(moved, "ses_after")
	require.Empty(t, s.wayGaps("ses_moved"))
	require.Empty(t, s.wayGaps("ses_after"))
}

func TestALookNeverNamesAnotherPersonsSession(t *testing.T) {
	s := startHandovers(t)
	const session, moves, next = "ses_n", "ses_moves", "ses_w"
	s.starts(session, moves, next)
	s.belongsToAnother(next)
	for _, replaced := range []string{"ses_s", moves} {
		if replaced != moves {
			s.starts(replaced)
		}
		s.hearsLater(session, replaced)
		look := s.isLookedFor(replaced, session)
		s.changeRecord(session, func(record *stores.Session) { record.Gaps = nil })
		s.belongsToAnother(replaced)
		s.keepsNames(session, nil, replaced)
		if replaced == moves {
			s.moved(replaced, movedAway(12))
		} else {
			s.handsOver(replaced, next)
		}
		s.isGoneThrough(replaced)
		s.isNotLookedFor(replaced)
		require.Empty(t, s.wayGaps(session), replaced)
		gaps := s.gaps(session)
		require.Len(t, gaps, 1, replaced)
		require.Equal(t, native.SessionMailGapKindLost, gaps[0].Kind)
		require.Equal(t, session, gaps[0].Session)
		require.Equal(t, look.Since, gaps[0].Since)
		require.Empty(t, gaps[0].To)
	}
	require.Equal(t, uint64(12), s.replacedBy(session).Sessions[0].BackBy, "a name that a move led back is not judged again")

	for i, row := range []struct {
		name          string
		spoils, mends func(reader string)
	}{
		{"a read of the reader fails", s.spoilsTheMark, func(reader string) { s.marks(reader, 0) }},
		{"nobody can read the reader's rights", func(reader string) {
			list := s.leadsNowhere(reader)
			list.Scope = []byte(`{"on_behalf_of":7}`)
			s.plant(reader, list)
		}, nil},
	} {
		asker, reader, replaced := fmt.Sprintf("ses_a%d", i), fmt.Sprintf("ses_r%d", i), fmt.Sprintf("ses_s%d", i)
		s.starts(asker, reader, replaced)
		s.hearsLater(asker, replaced)
		s.leaves(asker)
		s.takes(reader, asker)
		look := s.isLookedFor(replaced, asker)
		s.changeRecord(reader, func(record *stores.Session) { record.Gaps = nil })
		s.belongsToAnother(replaced)
		s.handsOver(replaced, next)
		row.spoils(reader)
		if row.mends != nil {
			s.isGoneThrough(replaced)
			s.isLookedFor(replaced, asker)
			require.Empty(t, s.gaps(reader), row.name)
			row.mends(reader)
		}
		s.isGoneThrough(replaced)
		s.isNotLookedFor(replaced)
		gaps := s.gaps(reader)
		require.Len(t, gaps, 1, row.name)
		require.Equal(t, []string{native.SessionMailGapKindLost, reader, ""}, []string{gaps[0].Kind, gaps[0].Session, gaps[0].To}, row.name)
		require.Equal(t, look.Since, gaps[0].Since, row.name)
	}

	const asker, reader, replaced = "ses_a", "ses_r", "ses_t"
	s.starts(asker, reader, replaced)
	s.hearsLater(asker, replaced)
	look := s.isLookedFor(replaced, asker)
	s.handsOver(replaced, reader)
	s.changeRecord(asker, func(record *stores.Session) { record.Gaps = nil })
	network := testnats.StartProxy(t, s.cluster.URLs()[0])
	p := s.equips(s.startReplica(network.URL()))
	held := network.Withhold(recordsBucket+"replaced."+reader, "")
	ended := make(chan error, 1)
	go func() { ended <- p.goesThrough(replaced) }()
	testwait.Receive(t, "the end of the look to have compared the persons", held.Held())
	s.belongsToAnother(asker)
	held.Release()
	require.NoError(t, testwait.Receive(t, "the end of the look", ended))
	s.isNotLookedFor(replaced)
	gaps := s.gaps(asker)
	require.Len(t, gaps, 1)
	require.Equal(t, []string{native.SessionMailGapKindLost, asker, ""}, []string{gaps[0].Kind, gaps[0].Session, gaps[0].To})
	require.Equal(t, look.Since, gaps[0].Since)
}

func TestASessionThatWentBackIsToldOnce(t *testing.T) {
	s := startHandovers(t)
	const session, replaced = "ses_n", "ses_s"
	s.starts(session, replaced)
	s.hearsLater(session, replaced)
	s.keepsNames(session, nil, replaced)
	s.changeRecord(session, func(record *stores.Session) { record.Unfinished = []string{replaced} })
	s.handsOver(replaced, session)
	s.holds(replaced, nil)
	s.fanoutPasses(s.lastNumber())
	require.Contains(t, s.mail(session, nil).Through, replaced)
	s.moved(replaced, movedAway(12))
	var id string
	told := func(gaps int) {
		t.Helper()
		page := s.mail(session, nil)
		require.Equal(t, gaps == 0, slices.Contains(keysOf(page.Through), replaced), "its mailbox is read until the gap stands")
		require.Len(t, page.Gaps, gaps)
		if gaps == 1 {
			id = cmp.Or(id, page.Gaps[0].GapID)
			require.Equal(t, id, page.Gaps[0].GapID, "the reader hears it once")
		}
		found := s.wayGaps(session)
		require.Len(t, found, gaps)
		for _, gap := range found {
			require.Equal(t, native.SessionMailGapKindWentBack, gap.Kind)
			require.Equal(t, replaced, gap.Session)
		}
	}
	for _, stop := range []struct {
		key  string
		gaps int
	}{{"session." + session, 0}, {"replaced." + session, 1}, {"look." + replaced, 1}} {
		p := s.stopsAt(recordsBucket+stop.key, 0)
		require.Error(t, p.goesThrough(replaced), stop.key)
		s.isLookedFor(replaced, session)
		told(stop.gaps)
		s.stands(session)
		told(stop.gaps)
	}
	relay := testnats.StartUnansweredRelayOn(t, s.cluster.URLs()[0], recordsBucket+"look."+replaced)
	refused := s.equips(s.startReplica(relay.URL()))
	relay.Misdirect(0, 5, recordsBucket+"look.ses_none")
	require.Error(t, refused.goesThrough(replaced))
	require.Equal(t, 4, relay.Sent(), "one write and three more")
	s.isLookedFor(replaced, session)
	relay.Misdirect(0, 1, recordsBucket+"look.ses_none")
	require.NoError(t, refused.goesThrough(replaced), "the server refused the number once, and the look still stood")
	s.isNotLookedFor(replaced)
	told(1)
	require.Equal(t, uint64(12), s.replacedBy(session).Sessions[0].BackBy)
	for range 2 {
		s.isRenewed(session)
		s.stands(session)
		s.isNotLookedFor(replaced)
	}
	told(1)
}

func TestAHandoverThatBothStoresLost(t *testing.T) {
	s := startHandovers(t)
	const session, heard, renewed = "ses_n", "ses_heard", "ses_renewed"
	s.starts(session)
	s.startsAndLeaves(heard, renewed)
	s.keepsNames(session, nil, heard, renewed)
	s.changeRecord(session, func(record *stores.Session) { record.Unfinished = []string{heard} })
	s.stands(session)
	s.isLookedFor(heard, session)
	s.isNotLookedFor(renewed)
	s.isRenewed(session)
	s.isLookedFor(renewed, session)
	s.isGoneThrough(heard, renewed)
	for _, name := range []string{heard, renewed} {
		require.Equal(t, session, s.leadsTo(name))
		require.Contains(t, s.record(session).Unfinished, name)
	}
}

func TestAnEndedSessionLooksAtNoName(t *testing.T) {
	s := startHandovers(t)
	const session, replaced = "ses_n", "ses_s"
	s.starts(session)
	s.startsAndLeaves(replaced)
	s.keepsNames(session, nil, replaced)
	s.put(recordsBucket+"list."+replaced, []byte("{}"))
	require.Error(t, s.calls.NamesStand(s.context(), s.store, session), "a list whose names are read")
	s.ask(session, native.SessionListStatusEnded, native.SessionListRequest{End: s.lastEntry(session).ListID})
	s.isRenewed(session)
}
