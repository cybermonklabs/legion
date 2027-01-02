//go:build natslive

package calls

import (
	"context"
	"encoding/base64"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

func placeAt(seq uint64) *native.LogPlace { return &native.LogPlace{LogID: logIdentity, LogSeq: seq} }

func (r *rig) standsLast(session string) *native.LogPlace {
	r.t.Helper()
	seq, _ := r.entry(session)
	return placeAt(seq)
}

func (p *replica) endsByMove(session string, request native.MoveEndRequest) native.MoveEndResult {
	p.rig.t.Helper()
	result, err := p.calls.EndByMove(p.rig.context(), p.conn, session, request)
	require.NoError(p.rig.t, err)
	return result
}

func TestAMoveEndsWhateverStandsLast(t *testing.T) {
	s := startHandovers(t)
	const atWork, ended, replaced, reader = "ses_a", "ses_b", "ses_c", "ses_r"
	s.starts(atWork, ended, reader)
	s.startsAndLeaves(replaced)
	s.ask(ended, native.SessionListStatusEnded, native.SessionListRequest{End: s.lastEntry(ended).ListID})
	s.takes(reader, replaced)
	for _, session := range []string{atWork, ended, replaced} {
		stood, before := s.entry(session)
		request := native.MoveEndRequest{Entry: placeAt(stood), Move: 7}
		got := s.endsByMove(session, request)
		seq, entry := s.entry(session)
		require.Greater(t, seq, stood, session)
		require.Equal(t, native.MoveEndStatusEnded, got.Status, session)
		require.Equal(t, placeAt(seq), got.End, session)
		require.Equal(t, "move", entry.List.Ended, session)
		require.Equal(t, uint64(7), *entry.List.LeftBy, session)
		require.Nil(t, entry.List.Handover, session)
		require.Equal(t, before.List.Topics, entry.List.Topics, session)
		require.Equal(t, seq, s.copy(session).Newest.Seq, session)

		again := s.endsByMove(session, request)
		require.Equal(t, got.End, again.End, session)
		require.Equal(t, got.WentTo, again.WentTo, session)
		require.Equal(t, placeAt(seq), s.standsLast(session), "a repeat writes nothing")
		require.Equal(t, session == replaced, got.WentTo != nil && got.WentTo.Session == reader, session)
	}
	none := native.MoveEndLeft{Known: true, Sessions: []string{}, Senders: []string{}}
	require.Equal(t, native.MoveEndResult{Status: native.MoveEndStatusEnded, Left: &none}, s.endsByMove("ses_never", native.MoveEndRequest{Move: 7}))
	require.False(t, s.hasEntry("ses_never"))
}

func TestAListThatCameMeanwhileIsNotEnded(t *testing.T) {
	s := startHandovers(t)
	const session = "ses_a"
	s.starts(session)
	read := s.standsLast(session)
	s.advance(7 * time.Hour)
	newer := placeAt(s.renews(session))
	require.NotEqual(t, read, newer)
	for _, request := range []native.MoveEndRequest{{Entry: read, Move: 7}, {Move: 7}, {Entry: read, CountOnly: true}} {
		require.Equal(t, native.MoveEndResult{Status: native.MoveEndStatusChanged, Newer: newer}, s.endsByMove(session, request))
	}
	back := s.leadsNowhere(session)
	back.CameBy = new(uint64(9))
	later := placeAt(s.plant(session, back))
	require.Equal(t, native.MoveEndResult{Status: native.MoveEndStatusLaterStay}, s.endsByMove(session, native.MoveEndRequest{Entry: later, Move: 7}))
	require.Equal(t, later, s.standsLast(session))
}

func TestTheReaderHearsOnceThatTheMailWentBack(t *testing.T) {
	s := startHandovers(t)
	const first, session, reader = "ses_a", "ses_s", "ses_r"
	s.starts(session, reader)
	s.startsAndLeaves(first)
	s.takes(session, first)
	s.leaves(session)
	s.takes(reader, session)
	request := native.MoveEndRequest{Entry: s.standsLast(session), Move: 7}
	s.endsByMove(session, native.MoveEndRequest{Entry: request.Entry, CountOnly: true})
	require.Empty(t, s.wayGaps(reader), "the tool has only counted")

	for _, subject := range []string{recordsBucket + "session." + reader, recordsBucket + "replaced." + reader, native.SessionListPrefix + session} {
		require.Equal(t, request.Entry, s.standsLast(session), "the end is written last")
		p := s.stopsAt(subject, 0)
		ctx, cancel := context.WithTimeout(s.context(), 4*time.Second)
		_, err := p.calls.EndByMove(ctx, p.conn, session, request)
		cancel()
		require.Error(t, err, subject)
		s.advance(time.Minute)
	}
	got := s.endsByMove(session, request)
	require.Equal(t, native.MoveEndStatusEnded, got.Status)
	require.Equal(t, s.standsLast(session), got.End)
	require.Equal(t, reader, got.WentTo.Session)

	told := s.wayGaps(reader)
	require.Len(t, told, 1)
	require.Equal(t, []string{native.SessionMailGapKindWentBack, session}, []string{told[0].Kind, told[0].Session})
	for range 2 {
		for _, name := range s.replacedBy(reader).Sessions {
			require.Equal(t, uint64(7), name.BackBy, name.Session)
		}
		s.isRenewed(reader)
		s.stands(reader)
		s.isNotLookedFor(first, session)
	}
	require.Equal(t, told, s.wayGaps(reader))
}

func TestTheToolHearsWhatStaysOnTheNewPath(t *testing.T) {
	s := startHandovers(t)
	const session, first = "ses_s", "ses_a"
	s.listsPrivate()
	s.starts(session)
	s.startsAndLeaves(first)
	s.takes(session, first)
	began := testwait.Now().UnixMilli()
	s.holds(first, nil)
	s.sentTo(session, first)
	s.holds(session, nil)
	s.holdsEvent(session, "SECRET")
	onTheOldSide := s.holds(session, nil)
	s.fanoutPasses(s.lastNumber())

	request := native.MoveEndRequest{Entry: s.standsLast(session), OldSideFrom: placeAt(onTheOldSide.LogSeq), CountOnly: true}
	counted := s.endsByMove(session, request)
	require.Equal(t, native.MoveEndStatusCounted, counted.Status)
	require.Equal(t, request.Entry, s.standsLast(session))
	require.GreaterOrEqual(t, counted.Left.OldestAt, uint64(began))
	want := native.MoveEndLeft{Known: true, Messages: 3, OldestAt: counted.Left.OldestAt, Sessions: []string{first}, Senders: []string{sentFrom}}
	require.Equal(t, want, *counted.Left, "the old side brings the last one, and the event is of a project that the session does not see")

	request.Move, request.CountOnly = 7, false
	require.Equal(t, native.MoveEndLeft{}, *s.endsByMove(session, request).Left, "fan-out can still bring mail from before the end")
	s.fanoutReads(session, s.rowOf(session))
	s.fanoutPasses(s.lastNumber())
	s.marks(session, 0)
	require.Equal(t, native.MoveEndLeft{}, *s.endsByMove(session, request).Left, "fan-out is behind")
	s.marks(session, 9)
	require.Equal(t, want, *s.endsByMove(session, request).Left)

	s.changeRecord(session, func(record *stores.Session) { record.Place = passedAt(onTheOldSide) })
	want.Messages, want.Senders = 1, []string{sentFrom}
	left := *s.endsByMove(session, request).Left
	require.Equal(t, want.Messages, left.Messages, "what the session has handled does not wait")
}

func (s *stocked) takesUntilTheNameIsGone(session, replaced string) {
	s.t.Helper()
	s.starts(session, replaced)
	s.hearsLater(session, replaced)
	s.leaves(replaced)
	s.isGoneThrough(replaced)
	s.isNotLookedFor(replaced)
	s.fanoutPasses(s.lastNumber())
	s.leavesAfterTwoLooks(session)
	require.Equal(s.t, []string{replaced}, s.led(session))
}

func (s *stocked) signsInOverItsHandover(session string) {
	s.t.Helper()
	s.runs(session)
	s.ask(session, native.SessionListStatusStored, startOn(s.base(session)))
	require.Empty(s.t, s.leadsTo(session))
}

func TestTheToolHearsOfMailForASubagentOfAReplacedSession(t *testing.T) {
	const session, first = "ses_s", "ses_a"
	subagentOf := func(owner string) string {
		return contracts.TaskSubagentPrefix + base64.RawURLEncoding.EncodeToString([]byte(owner)) + "~task"
	}
	takes := func(s *stocked) {
		s.starts(session)
		s.startsAndLeaves(first)
		s.takes(session, first)
	}
	takesLongAgo := func(s *stocked) { s.takesUntilTheNameIsGone(session, first) }
	for _, row := range []struct {
		name, to string
		takes    func(s *stocked)
		want     uint64
		of       []string
	}{
		{"the replaced session", first, takes, 1, []string{first}},
		{"a subagent of the replaced session", subagentOf(first), takes, 1, []string{first}},
		{"the replaced session, whose name has left the record", first, takesLongAgo, 1, []string{first}},
		{"a subagent of the session, which the command names by itself", subagentOf(session), takes, 0, []string{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := startHandovers(t)
			s.listsPrivate()
			row.takes(s)
			subject := contracts.LegacyAgentSubject(row.to)
			at := s.holdsOf(session, subject, "", envelopeOn(subject, sentFrom), nil)
			s.fanoutPasses(s.lastNumber())
			request := native.MoveEndRequest{Entry: s.standsLast(session), OldSideFrom: placeAt(at.LogSeq), CountOnly: true}
			left := s.endsByMove(session, request).Left
			require.True(t, left.Known)
			require.Equal(t, row.want, left.Messages)
			require.Equal(t, row.of, left.Sessions)
		})
	}
}

func TestTheCountIsNotKnownWhileATakeoverIsOpen(t *testing.T) {
	const session, first = "ses_s", "ses_a"
	asks := func(s *stocked) {
		s.starts(session, first)
		s.hearsLater(session, first)
		s.namesStand(session, nil, first)
	}
	leavesTheRecord := func(s *stocked) {
		asks(s)
		s.stands(session)
		s.namesStand(session, []int{0}, first)
		s.advance(time.Minute)
		s.stands(session)
		s.namesStand(session, nil)
	}
	isUnknown := func(s *stocked) {
		require.Equal(s.t, native.SessionReplaced{Status: native.SessionReplacedStatusUnknown}, s.asksFor(session, first)[first])
	}
	none := native.MoveEndLeft{Known: true, Sessions: []string{}, Senders: []string{}}
	for _, row := range []struct {
		name string
		set  func(s *stocked)
		want native.MoveEndLeft
	}{
		{"the earlier session is still there", asks, native.MoveEndLeft{}},
		{"its name has left the session's record after two looks", leavesTheRecord, native.MoveEndLeft{}},
		{"it has gone, and nobody has its mail yet", func(s *stocked) { asks(s); s.leaves(first) }, native.MoveEndLeft{}},
		{"a session before it is still there, and its request went over with it", func(s *stocked) {
			const before = "ses_0"
			s.starts(session, first, before)
			s.hearsLater(first, before)
			s.leaves(first)
			s.takes(session, first)
			s.changeRecord(session, func(record *stores.Session) { record.Unfinished = nil })
			s.isLookedFor(before, first)
		}, native.MoveEndLeft{}},
		{"it was resumed and closed again after its takeover was over", func(s *stocked) {
			s.takesUntilTheNameIsGone(session, first)
			s.signsInOverItsHandover(first)
			s.leaves(first)
		}, native.MoveEndLeft{}},
		{"it took the session over for a while and is still there, and its name has left the record", func(s *stocked) {
			s.takesUntilTheNameIsGone(session, first)
			s.leaves(session)
			s.signsInOverItsHandover(first)
			s.takes(first, session)
			s.signsInOverItsHandover(session)
			s.hearsLater(session, first)
			s.leavesAfterTwoLooks(session)
		}, native.MoveEndLeft{}},
		{"it is another person's", func(s *stocked) { s.starts(session); s.belongsToAnother(first); isUnknown(s) }, none},
		{"it was never on the new path", func(s *stocked) { s.starts(session); isUnknown(s) }, none},
		{"it went back itself", func(s *stocked) {
			asks(s)
			s.keepsNames(session, func(value *stores.Replaced) { value.Sessions[0].BackBy = 7 }, first)
		}, none},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := startHandovers(t)
			s.listsPrivate()
			row.set(s)
			s.holds(first, nil)
			s.fanoutPasses(s.lastNumber())
			request := native.MoveEndRequest{Entry: s.standsLast(session), CountOnly: true}
			require.Equal(t, row.want, *s.endsByMove(session, request).Left)
		})
	}
}

func TestTheCountWaitsUntilFanoutHasPassedTheHandoverOfAReplacedSession(t *testing.T) {
	s := startHandovers(t)
	const session, replaced = "ses_s", "ses_a"
	s.listsPrivate()
	s.starts(session)
	s.startsAndLeaves(replaced)
	s.takes(session, replaced)
	s.holds(replaced, nil)
	handover, _ := s.entry(replaced)
	s.fanoutPasses(s.lastNumber())
	request := native.MoveEndRequest{Entry: s.standsLast(session), CountOnly: true}
	s.putPlace(topology.FanoutSliceOf(replaced), handover-1)
	require.Equal(t, native.MoveEndLeft{}, *s.endsByMove(session, request).Left, "fan-out can still bring mail of the replaced session")
	s.putPlace(topology.FanoutSliceOf(replaced), s.lastNumber())
	left := *s.endsByMove(session, request).Left
	require.True(t, left.Known)
	require.EqualValues(t, 1, left.Messages)
}

func TestTheCountGoesByTheListOfPrivateProjectsAfterItsReads(t *testing.T) {
	s := startHandovers(t)
	const session = "ses_a"
	s.listsPrivate()
	s.starts(session)
	s.holdsEvent(session, "ALPHA")
	s.fanoutPasses(s.lastNumber())
	request := native.MoveEndRequest{Entry: s.standsLast(session), CountOnly: true}
	require.EqualValues(t, 1, s.endsByMove(session, request).Left.Messages)

	relay := testnats.StartUnansweredRelayOn(t, s.cluster.URLs()[0], valueRead+native.MailboxStream)
	slow := s.equips(s.startReplica(relay.URL()))
	release, ctx := make(chan struct{}), s.context()
	relay.HoldNext(release)
	var counted native.MoveEndResult
	answered := make(chan error, 1)
	go func() {
		var err error
		counted, err = slow.calls.EndByMove(ctx, slow.conn, session, request)
		answered <- err
	}()
	testwait.Until(t, "the get of the copy", func() (int, bool) { return relay.Sent(), relay.Sent() != 0 })
	s.unfinishesList()
	close(release)
	require.NoError(t, testwait.Receive(t, "the count", answered))
	require.Equal(t, native.MoveEndStatusCounted, counted.Status)
	require.Equal(t, native.MoveEndLeft{}, *counted.Left, "nobody knows any more whether the project is private")
}

func TestASessionThatComesBackHasItsReplacedSessionsAgain(t *testing.T) {
	s := startHandovers(t)
	const session, first = "ses_s", "ses_a"
	s.starts(session)
	s.startsAndLeaves(first)
	s.takes(session, first)
	request := native.MoveEndRequest{Entry: s.standsLast(session), Move: 7}
	s.endsByMove(session, request)
	require.Empty(t, s.leadsTo(first))

	s.advance(71 * time.Hour)
	s.moved(session, movedHere(9, 0))
	none := s.ask(session, native.SessionListStatusNoList, startOn(nil))
	s.ask(session, native.SessionListStatusStored, wholeAfter(none, nil, ownTopic))
	require.Equal(t, session, s.leadsTo(first))
	require.Equal(t, native.MoveEndStatusLaterStay, s.endsByMove(session, request).Status, "a late repeat ends nothing")
	require.Empty(t, s.lastEntry(session).Ended)
}
