//go:build natslive

package calls

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func (s *stocked) isReplaced(replaced, session string, behind ...string) uint64 {
	s.t.Helper()
	s.startsAndLeaves(behind...)
	s.starts(replaced)
	if len(behind) != 0 {
		s.takes(replaced, behind...)
	}
	s.leaves(replaced)
	s.takes(session, replaced)
	number, _ := s.entry(replaced)
	return number
}

func TestAReplacedSessionWakes(t *testing.T) {
	s := startHandovers(t)
	const replaced, session, behind = "ses_s", "ses_e", "ses_a"
	s.starts(session)
	number := s.isReplaced(replaced, session, behind)
	since := s.lastEntry(replaced).Handover.Since
	s.changeRecord(replaced, func(record *stores.Session) { record.Unfinished = nil })
	arrived := s.holds(replaced, nil).Seq
	request := startOn(s.base(replaced))
	stopsAt := func(subject string, gap, look bool) {
		t.Helper()
		s.isStopped(s.stopsAt(subject, 0), replaced, request)
		require.Equal(t, gap, len(s.wayGaps(replaced)) == 1, subject)
		_, held := s.look(replaced)
		require.Equal(t, look, held != nil, subject)
		require.NotNil(t, s.lastEntry(replaced).Handover, subject)
	}
	stopsAt(recordsBucket+"session."+replaced, false, false)
	stopsAt(recordsBucket+"look."+replaced, true, false)
	stopsAt(recordsBucket+"list."+replaced, true, true)
	told := s.gapIDs(replaced)

	s.runs(replaced)
	s.ask(replaced, native.SessionListStatusStored, request)
	require.Empty(t, s.leadsTo(replaced))
	require.Nil(t, s.lastEntry(replaced).Handover)
	require.Equal(t, told, s.gapIDs(replaced), "the gap stands once")
	s.hearsWentTo(replaced, replaced, session)
	require.Equal(t, since, s.wayGaps(replaced)[0].Since)
	require.Equal(t, []string{behind}, s.record(replaced).Unfinished)
	require.Equal(t, replaced, s.leadsTo(behind))
	require.Nil(t, s.replacedBy(replaced).ClosedAt)
	look := s.isLookedFor(replaced, session)
	require.True(t, look.Former)
	require.Equal(t, &number, look.Over)
	s.fanoutPasses(s.lastNumber())
	require.Equal(t, map[string][]uint64{replaced: {arrived}}, seqsOf(s.mail(replaced, nil)))
	require.Empty(t, seqsOf(s.mail(session, nil)))
}

func TestAMarkThatComesWhileASessionWakesEndsWithItsList(t *testing.T) {
	s := startHandovers(t)
	const replaced, session = "ses_s", "ses_e"
	s.starts(session)
	s.isReplaced(replaced, session)
	s.othersHave(replaced, s.holds(replaced, nil))
	s.fanoutPasses(s.lastNumber())
	request := startOn(s.base(replaced))
	s.isStopped(s.stopsAt(recordsBucket+"list."+replaced, 0), replaced, request)
	require.Equal(t, "marked", s.givesAgain(oneWish, session, replaced).Status)
	require.NotNil(t, s.record(replaced).GivenAgain)
	s.runs(replaced)
	s.ask(replaced, native.SessionListStatusStored, request)
	require.Nil(t, s.record(replaced).GivenAgain, "it reads its own mail again")
}

func TestAHeartbeatOverAHandoverTakesNoNameOut(t *testing.T) {
	s := startHandovers(t)
	const replaced, session, behind = "ses_s", "ses_e", "ses_a"
	s.starts(session)
	s.isReplaced(replaced, session, behind)
	s.changeRecord(replaced, func(record *stores.Session) { record.Unfinished = []string{behind} })
	for range 2 {
		s.stands(replaced)
		s.advance(time.Minute)
		_, err := s.receiptOf(s.replica, replaced, fullScope, native.SessionReceiptRequest{})
		require.NoError(t, err)
		s.namesStand(replaced, nil, behind)
		s.advance(time.Minute)
	}
}

func TestAFormerReaderGetsTheMailBack(t *testing.T) {
	s := startHandovers(t)
	const former, another = "ses_e", "ses_x"
	s.starts(former)
	wakes := func(replaced string) {
		t.Helper()
		s.isReplaced(replaced, former)
		s.runs(replaced)
		s.ask(replaced, native.SessionListStatusStored, startOn(s.base(replaced)))
		s.isGoneThrough(replaced)
		s.leaves(replaced)
		s.isGoneThrough(replaced)
		require.Empty(t, s.leadsTo(replaced))
		s.isLookedFor(replaced, former)
	}
	wakes("ses_s0")
	s.advance(5 * time.Minute)
	s.isGoneThrough("ses_s0")
	require.Equal(t, former, s.leadsTo("ses_s0"))
	require.Contains(t, s.record(former).Unfinished, "ses_s0")
	s.isNotLookedFor("ses_s0")
	require.Empty(t, s.wayGaps(former))

	wakes("ses_s1")
	s.starts(another)
	s.takes(another, "ses_s1")
	s.isGoneThrough("ses_s1")
	s.isNotLookedFor("ses_s1")
	require.Equal(t, another, s.leadsTo("ses_s1"))
	s.hearsWentTo(former, "ses_s1", another)
	require.Empty(t, s.wayGaps(another))
}

func TestASessionThatWakesDuringItsTakeoverKeepsItsFormerReader(t *testing.T) {
	s := startHandovers(t)
	const replaced, former, another = "ses_s", "ses_e", "ses_x"
	s.starts(replaced, former, another)
	s.hearsLater(former, replaced)
	s.leaves(replaced)
	awake := startOn(s.base(replaced))
	network := testnats.StartProxy(t, s.cluster.URLs()[0])
	p := s.equips(s.startReplica(network.URL()))
	held := network.Withhold(recordsBucket+"session."+former, "")
	ended := make(chan error, 1)
	go func() { ended <- p.goesThrough(replaced) }()
	testwait.Receive(t, "the takeover to stand still before it ends the look", held.Held())
	require.Equal(t, former, s.leadsTo(replaced))
	s.runs(replaced)
	s.ask(replaced, native.SessionListStatusStored, awake)
	require.True(t, s.isLookedFor(replaced, former).Former)
	held.Release()
	require.NoError(t, testwait.Receive(t, "the takeover", ended))

	s.leaves(replaced)
	s.takes(another, replaced)
	s.isGoneThrough(replaced)
	s.isNotLookedFor(replaced)
	require.Equal(t, another, s.leadsTo(replaced))
	s.hearsWentTo(former, replaced, another)
}

func TestASignInThatStopsBeforeItsList(t *testing.T) {
	s := startHandovers(t)
	const session = "ses_e"
	s.starts(session)
	for _, stop := range []struct {
		replaced, key string
		look          bool
	}{{"ses_s0", "look.", false}, {"ses_s1", "list.", true}} {
		replaced := stop.replaced
		s.isReplaced(replaced, session)
		request := startOn(s.base(replaced))
		s.isStopped(s.stopsAt(recordsBucket+stop.key+replaced, 0), replaced, request)
		s.leaves(replaced)
		s.isGoneThrough(replaced)
		_, look := s.look(replaced)
		require.Equal(t, stop.look, look != nil, "the sign-in can still go on")
		s.advance(5 * time.Minute)
		s.isGoneThrough(replaced)
		s.isNotLookedFor(replaced)
		for range 2 {
			s.stands(session)
			s.isRenewed(session)
			s.isNotLookedFor(replaced)
			s.advance(time.Minute)
		}
		require.Equal(t, session, s.leadsTo(replaced))
		require.Contains(t, s.record(session).Unfinished, replaced)
	}
}

func TestARequestWithoutStartWritesNothingOverAHandover(t *testing.T) {
	s := startHandovers(t)
	const replaced, session = "ses_s", "ses_e"
	base := s.signIn(replaced, ownTopic).SessionListBase
	s.leaves(replaced)
	s.starts(session)
	s.takes(session, replaced)
	number, _ := s.entry(replaced)
	s.runs(replaced)
	s.refuses(replaced, native.SessionListRequest{Base: &base, Add: []string{otherTopic}})
	s.changeCopy(replaced, func(copied *stores.ListCopy) {
		copied.WholeWanted = &stores.WholeWanted{Every: true, Since: s.clock.Now().UnixMilli()}
	})
	whole := wholeAfter(s.ask(replaced, native.SessionListStatusNoList, startOn(nil)), nil, otherTopic)
	whole.Start, whole.PathChange = false, nil
	s.refuses(replaced, whole)
	after, _ := s.entry(replaced)
	require.Equal(t, number, after)
	s.isNotLookedFor(replaced)
	require.Empty(t, s.gaps(replaced))
}
