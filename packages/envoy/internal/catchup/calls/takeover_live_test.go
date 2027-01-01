//go:build natslive

package calls

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestEachNameGetsItsWord(t *testing.T) {
	s := startHandovers(t)
	const (
		session, gone, live, held, holder, first, second = "ses_n", "ses_gone", "ses_live", "ses_held", "ses_holder", "ses_first", "ses_second"
		foreign, old, moving, nobody, unread             = "ses_foreign", "ses_old", "ses_moving", "ses_nobody", "ses_unread"
		foreignHeld, foreignUnread, unsure               = "ses_foreign_held", "ses_foreign_unread", "ses_unsure"
	)
	tooLong := strings.Repeat("s", 201)
	s.starts(session, live, holder)
	s.startsAndLeaves(gone, held, first, second, old, moving, unread, unsure)
	s.handsOver(held, holder)
	s.handsOver(first, second)
	s.belongsToAnother(foreign)
	s.belongsToAnother(foreignHeld)
	s.handsOver(foreignHeld, holder)
	s.belongsToAnother(foreignUnread)
	s.spoilsTheMark(foreignUnread)
	s.moved(old, movedAway(7))
	s.moved(moving, openMove(7))
	s.moved(unsure, native.Transfer{State: native.TransferUnknown})
	s.put(recordsBucket+"list."+unread, []byte("{}"))

	got := s.ask(session, native.SessionListStatusStored, s.naming(session, gone, live, held, first, second, foreign, foreignHeld, foreignUnread, old, moving, nobody, unread, unsure, session, tooLong))
	require.NotNil(t, got.List)
	again := func(name string) native.SessionReplaced {
		t.Helper()
		require.NotZero(t, got.Replaced[name].RetryAfterMs, name)
		return native.SessionReplaced{Status: native.SessionReplacedStatusTryAgain, RetryAfterMs: got.Replaced[name].RetryAfterMs}
	}
	unknown, taken := native.SessionReplaced{Status: native.SessionReplacedStatusUnknown}, native.SessionReplaced{Status: native.SessionReplacedStatusTaken}
	require.Equal(t, map[string]native.SessionReplaced{
		gone: taken, first: taken, second: taken,
		live:    {Status: native.SessionReplacedStatusLater},
		held:    {Status: native.SessionReplacedStatusHeld, By: holder},
		unread:  again(unread),
		unsure:  again(unsure),
		foreign: unknown, foreignHeld: unknown, foreignUnread: unknown, old: unknown, moving: unknown, nobody: unknown, session: unknown, tooLong: unknown,
	}, got.Replaced)
	for _, name := range []string{gone, first, second} {
		require.Equal(t, session, s.leadsTo(name), name)
		require.Contains(t, s.record(session).Unfinished, name)
	}
	require.NotContains(t, s.record(session).Unfinished, session)
	require.NotContains(t, s.record(session).Unfinished, tooLong)
	s.isNotLookedFor(gone, first, second, held, foreign, foreignHeld, foreignUnread, old, moving, nobody, unread, unsure)
	s.isLookedFor(live, session)
	require.Nil(t, s.lastEntry(live).Handover)
	require.Nil(t, s.lastEntry(foreign).Handover)

	stood, _ := s.entry(gone)
	s.takes(session, gone, first)
	stands, _ := s.entry(gone)
	require.Equal(t, stood, stands, "a handover that stands is not written again")
	require.Nil(t, s.ask(session, native.SessionListStatusStored, native.SessionListRequest{Base: s.base(session)}).Replaced)
}

func TestAHandoverComesAfterAllThatKeepsIt(t *testing.T) {
	s := startHandovers(t)
	stops := []struct {
		name    string
		subject func(session, replaced string) string
		pass    int
		word    string
	}{
		{"before the look", func(_, replaced string) string { return recordsBucket + "look." + replaced }, 0, native.SessionReplacedStatusTryAgain},
		{"after the look", func(_, replaced string) string { return recordsBucket + "replaced." + replaced }, 0, native.SessionReplacedStatusLater},
		{"after the names are closed", func(session, _ string) string { return recordsBucket + "replaced." + session }, 1, native.SessionReplacedStatusLater},
		{"after the session has the names", func(_, replaced string) string { return recordsBucket + "list." + replaced }, 0, native.SessionReplacedStatusLater},
		{"before the log has the handover", func(_, replaced string) string { return native.SessionListPrefix + replaced }, 0, native.SessionReplacedStatusLater},
		{"after the log has the handover", func(_, replaced string) string { return recordsBucket + "list." + replaced }, 1, native.SessionReplacedStatusLater},
		{"after the handover", func(session, _ string) string { return recordsBucket + "session." + session }, 2, native.SessionReplacedStatusTryAgain},
		{"after the names are unfinished", func(_, replaced string) string { return recordsBucket + "look." + replaced }, 1, native.SessionReplacedStatusTaken},
	}
	type stopped struct {
		session, replaced, behind string
		copies                    map[string][]uint64
		word                      native.SessionReplaced
		err                       error
	}
	runs := make([]stopped, len(stops))
	var calls sync.WaitGroup
	for i, stop := range stops {
		run := &runs[i]
		run.session, run.replaced, run.behind = fmt.Sprintf("ses_c%d", i), fmt.Sprintf("ses_b%d", i), fmt.Sprintf("ses_a%d", i)
		s.starts(run.session)
		s.startsAndLeaves(run.replaced, run.behind)
		s.handsOver(run.behind, run.replaced)
		s.keepsNames(run.replaced, nil, run.behind)
		run.copies = map[string][]uint64{run.replaced: {s.holds(run.replaced, nil).Seq}, run.behind: {s.holds(run.behind, nil).Seq}}
		request, caller, ctx := s.naming(run.session, run.replaced), callerOf(t, run.session, fullScope), s.context()
		p := s.stopsAt(stop.subject(run.session, run.replaced), stop.pass)
		calls.Go(func() {
			var got native.SessionListResult
			got, run.err = p.calls.List(ctx, p.conn, caller, request, noPresence)
			run.word = got.Replaced[run.replaced]
		})
	}
	calls.Wait()
	for i, stop := range stops {
		assert.NoError(t, runs[i].err, stop.name)
	}
	require.False(t, t.Failed())
	s.advance(10 * time.Second)
	for i, stop := range stops {
		run := runs[i]
		require.Equal(t, stop.word, run.word.Status, stop.name)
		if i != 0 {
			s.isLookedFor(run.replaced, run.session)
		}
		require.Subset(t, s.record(run.session).Unfinished, []string{run.replaced}, stop.name)
	}
	s.fanoutPasses(s.lastNumber())
	for _, run := range runs {
		s.stands(run.session)
		s.isGoneThrough(run.replaced)
	}
	s.fanoutPasses(s.lastNumber())
	for i, stop := range stops {
		run := runs[i]
		require.Equal(t, run.session, s.leadsTo(run.replaced), stop.name)
		require.Equal(t, run.session, s.leadsTo(run.behind), stop.name)
		s.isNotLookedFor(run.replaced)
		require.Equal(t, []string{run.replaced, run.behind}, s.namesOf(run.session), stop.name)
		require.ElementsMatch(t, []string{run.replaced, run.behind}, s.record(run.session).Unfinished, stop.name)
		require.Equal(t, run.copies, seqsOf(s.mail(run.session, nil)), stop.name)
		handovers := 0
		for _, entry := range s.entries(run.replaced) {
			if entry.Handover != nil {
				handovers++
			}
		}
		require.Equal(t, 1, handovers, stop.name)
	}
}

func TestAHeartbeatThatReadBeforeTheHandover(t *testing.T) {
	s := startHandovers(t)
	for i, way := range []struct {
		name  string
		looks func(p *replica, session string) error
	}{
		{"a heartbeat", func(p *replica, session string) error {
			_, read, err := p.calls.MailStands(s.context(), p.conn, session)
			if err != nil {
				return err
			}
			return p.calls.FollowUp(s.context(), p.conn, read)
		}},
		{"a receipt", func(p *replica, session string) error {
			_, err := s.receiptOf(p, session, fullScope, native.SessionReceiptRequest{})
			return err
		}},
	} {
		session, replaced, behind := fmt.Sprintf("ses_c%d", i), fmt.Sprintf("ses_b%d", i), fmt.Sprintf("ses_a%d", i)
		s.starts(session, replaced)
		s.startsAndLeaves(behind)
		s.handsOver(behind, replaced)
		s.keepsNames(replaced, nil, behind)
		s.hearsLater(session, replaced, behind)
		s.fanoutPasses(s.lastNumber())
		s.stands(session)
		s.namesStand(session, []int{0, 1}, replaced, behind)
		s.advance(time.Minute)

		network := testnats.StartProxy(t, s.cluster.URLs()[0])
		p := s.equips(s.startReplica(network.URL()))
		held := network.Withhold(recordsBucket+"session."+session, "")
		looked := make(chan error, 1)
		go func() { looked <- way.looks(p, session) }()
		testwait.Receive(t, way.name+" to stand still before its write", held.Held())
		s.leaves(replaced)
		s.isGoneThrough(replaced)
		require.Equal(t, session, s.leadsTo(replaced), way.name)
		held.Release()
		<-looked
		require.Subset(t, s.record(session).Unfinished, []string{replaced, behind}, way.name)
	}
}

func TestALookAtACopyFromBeforeTheHandoverTakesNothingOut(t *testing.T) {
	s := startHandovers(t)
	const session, replaced = "ses_n", "ses_s"
	s.starts(session)
	s.startsAndLeaves(replaced)
	s.holds(replaced, nil)
	before := s.copy(replaced)
	s.takes(session, replaced)
	s.fanoutPasses(s.lastNumber())
	present := s.copy(replaced)

	s.changeCopy(replaced, func(copied *stores.ListCopy) { *copied = before })
	s.stands(session)
	s.namesStand(session, []int{0}, replaced)
	s.changeCopy(replaced, func(copied *stores.ListCopy) { *copied = present })
	s.advance(time.Minute)
	s.stands(session)
	s.namesStand(session, nil, replaced)
	s.isGoneThrough(replaced)
	s.isNotLookedFor(replaced)
	require.Contains(t, s.record(session).Unfinished, replaced)
	require.Contains(t, seqsOf(s.mail(session, nil)), replaced)
}

func TestAnUnreadSessionCountsAsLive(t *testing.T) {
	s := startHandovers(t)
	const session, unseen = "ses_n", "ses_unseen"
	s.starts(session)
	s.startsAndLeaves(unseen)
	s.cannotBeSeen(unseen)
	s.hearsLater(session, unseen)
	s.isGoneThrough(unseen)
	s.isLookedFor(unseen, session)
	require.Nil(t, s.lastEntry(unseen).Handover)
	s.leaves(unseen)
	s.isGoneThrough(unseen)
	require.Equal(t, session, s.leadsTo(unseen))
}

func TestAChainIsTakenWhole(t *testing.T) {
	s := startHandovers(t)
	for i, names := range [][]string{{"ses_b0"}, {"ses_b1", "ses_a1"}} {
		session, replaced, behind := fmt.Sprintf("ses_c%d", i), fmt.Sprintf("ses_b%d", i), fmt.Sprintf("ses_a%d", i)
		s.startsAndLeaves(behind)
		s.starts(replaced)
		s.takes(replaced, behind)
		s.leaves(replaced)
		s.starts(session)
		s.takes(session, names...)
		require.Equal(t, []string{replaced, behind}, s.namesOf(session))
		require.ElementsMatch(t, []string{replaced, behind}, s.record(session).Unfinished)
		for _, name := range []string{replaced, behind} {
			require.Equal(t, session, s.leadsTo(name))
			s.isNotLookedFor(name)
		}
		require.Equal(t, replaced, s.lastEntry(behind).Handover.To, "the chain is followed, and not written anew")
	}
}

func TestTheAgentHearsHowManyWereLeftOut(t *testing.T) {
	s := startHandovers(t)
	const session, older, oldest = "ses_n", "ses_older", "ses_oldest"
	s.starts(session)
	s.startsAndLeaves("ses_x", "ses_y", older, oldest)
	s.handsOver(older, session)
	s.handsOver(oldest, session)
	names := make([]string, 0, 1000)
	for i := range 998 {
		names = append(names, fmt.Sprintf("ses_%03d", i))
	}
	s.keepsNames(session, nil, append(names, older, oldest)...)
	s.changeRecord(session, func(record *stores.Session) { record.Unfinished = []string{oldest} })
	got := s.ask(session, native.SessionListStatusStored, s.naming(session, "ses_x", "ses_y"))
	require.Equal(t, uint64(2), got.List.LeftOut)
	require.Equal(t, uint64(2), got.List.LeftOutSince)
	held := s.namesOf(session)
	require.Len(t, held, 1000)
	require.Equal(t, []string{"ses_x", "ses_y", "ses_000"}, held[:3])
	for _, name := range []string{older, oldest} {
		require.Equal(t, "session", s.lastEntry(name).Ended, name)
		require.Empty(t, s.leadsTo(name))
		require.NotContains(t, s.record(session).Unfinished, name, "else its mail would be asked for again")
	}
	again := s.ask(session, native.SessionListStatusStored, s.naming(session, "ses_x", "ses_y"))
	require.Equal(t, uint64(2), again.List.LeftOut)
}

func TestALeftOutSessionWhoseEndFailsIsStillRead(t *testing.T) {
	s := startHandovers(t)
	const session, next, oldest = "ses_n", "ses_x", "ses_oldest"
	s.starts(session)
	s.startsAndLeaves(next, oldest)
	s.handsOver(oldest, session)
	names := make([]string, 0, 1000)
	for i := range 999 {
		names = append(names, fmt.Sprintf("ses_%03d", i))
	}
	s.keepsNames(session, nil, append(names, oldest)...)
	s.changeRecord(session, func(record *stores.Session) { record.Unfinished = []string{oldest} })
	p := s.stopsAt(recordsBucket+"list."+oldest, 0)
	got := p.ask(session, native.SessionListStatusStored, s.naming(session, next))
	require.Equal(t, native.SessionReplacedStatusTaken, got.Replaced[next].Status)
	require.Equal(t, uint64(1), got.List.LeftOut)
	require.NotContains(t, s.namesOf(session), oldest)
	require.Equal(t, session, s.leadsTo(oldest))
	require.Contains(t, s.record(session).Unfinished, oldest)
	require.Contains(t, p.found, LeftOutStays)

	s.ask(session, native.SessionListStatusStored, native.SessionListRequest{Base: s.base(session)})
	require.Empty(t, s.leadsTo(oldest), "the next list ends it")
	require.NotContains(t, s.record(session).Unfinished, oldest)
	require.Contains(t, s.record(session).Unfinished, next)
}

func TestALeftOutSessionEndsWithItsOwnRenewal(t *testing.T) {
	s := startHandovers(t)
	const session, next, oldest = "ses_n", "ses_x", "ses_oldest"
	s.starts(session)
	s.startsAndLeaves(next, oldest)
	s.handsOver(oldest, session)
	names := make([]string, 0, 1001)
	for i := range 999 {
		names = append(names, fmt.Sprintf("ses_%03d", i))
	}
	s.changeRecord(session, func(record *stores.Session) { record.Unfinished = []string{oldest} })
	stays := func(why string, names ...string) {
		t.Helper()
		s.keepsNames(session, nil, names...)
		s.isRenewed(oldest)
		require.Equal(t, session, s.leadsTo(oldest), why)
		require.Contains(t, s.record(session).Unfinished, oldest, why)
	}
	stays("999 names leave room", names...)
	stays("it is one of the 1,000", append(names, oldest)...)

	p := s.stopsAt(recordsBucket+"list."+oldest, 0)
	got := p.ask(session, native.SessionListStatusStored, s.naming(session, next))
	require.Equal(t, uint64(1), got.List.LeftOut)
	require.Contains(t, p.found, LeftOutStays)
	require.Equal(t, session, s.leadsTo(oldest))
	s.isRenewed(oldest)
	require.Empty(t, s.leadsTo(oldest))
	require.NotContains(t, s.record(session).Unfinished, oldest)
	require.Contains(t, s.record(session).Unfinished, next)
}

func TestAHandoverStandsWhileItsWayIsBeingTurned(t *testing.T) {
	s := startHandovers(t)
	const first, woken, reader = "ses_first", "ses_woken", "ses_reader"
	s.starts(first, woken, reader)
	names := make([]string, 1000)
	for i := range names {
		names[i] = fmt.Sprintf("ses_%03d", i)
	}
	s.keepsNames(reader, nil, names...)
	s.handsOver(woken, reader)
	s.handsOver(first, woken)
	s.handsOver(woken, reader)
	require.Equal(t, reader, s.leadsTo(first))
	s.beginsToLead(woken, s.leadsNowhere(woken), true)

	err := s.calls.NamesStand(s.context(), s.store, first)
	var again *lists.TryAgain
	require.ErrorAs(t, err, &again)
	require.ErrorIs(t, err, lists.ErrChanged)
	require.Equal(t, woken, s.lastEntry(first).Handover.To, "the reader of a finished way has left it out, and that way has just ended")
}

func TestANameThatFellOutInALostRaceIsEnded(t *testing.T) {
	s := startHandovers(t)
	const session, next, oldest = "ses_n", "ses_x", "ses_oldest"
	s.starts(session)
	s.startsAndLeaves(next, oldest)
	s.handsOver(oldest, session)
	names := make([]string, 0, 1000)
	for i := range 999 {
		names = append(names, fmt.Sprintf("ses_%03d", i))
	}
	s.keepsNames(session, nil, append(names, oldest)...)
	request := s.naming(session, next)
	network := testnats.StartProxy(t, s.cluster.URLs()[0])
	p := s.equips(s.startReplica(network.URL()))
	record := network.Withhold(recordsBucket+"session."+session, "")
	answer := make(chan error, 1)
	go func() {
		_, err := p.try(session, request)
		answer <- err
	}()
	testwait.Receive(t, "the names to stand before the record", record.Held())
	require.NotContains(t, s.namesOf(session), oldest)
	s.changeRecord(session, func(record *stores.Session) { record.ContextID = "of another writer" })
	record.Release()
	require.NoError(t, testwait.Receive(t, "the answer", answer))
	require.Equal(t, session, s.leadsTo(next))
	require.Empty(t, s.leadsTo(oldest))
}

func TestEachAnswerCountsTheNamesBehindATakenSession(t *testing.T) {
	s := startHandovers(t)
	const session, replaced, oldest = "ses_n", "ses_x", "ses_oldest"
	s.starts(session)
	s.startsAndLeaves(replaced, oldest)
	s.handsOver(oldest, replaced)
	names := make([]string, 0, 1000)
	for i := range 999 {
		names = append(names, fmt.Sprintf("ses_%03d", i))
	}
	names = append(names, oldest)
	s.keepsNames(replaced, func(value *stores.Replaced) { value.LeftOut, value.LeftOutSince = 3, new(int64(1)) }, names...)
	counts := func(when string, got *native.SessionList) {
		t.Helper()
		require.Equal(t, uint64(4), got.LeftOut, when)
		require.Equal(t, uint64(1), got.LeftOutSince, when)
	}
	counts("the takeover", s.ask(session, native.SessionListStatusStored, s.naming(session, replaced)).List)
	require.Zero(t, s.lastEntry(session).LeftOut, "the entry was written before the takeover")
	require.Equal(t, session, s.leadsTo(replaced))
	require.Empty(t, s.leadsTo(oldest), "it has fallen out behind the taken one")
	require.NotContains(t, s.record(session).Unfinished, oldest)
	counts("a list that has changed", s.ask(session, native.SessionListStatusChanged, startOn(nil)).List)
	plain := func() *native.SessionList {
		return s.ask(session, native.SessionListStatusStored, native.SessionListRequest{Base: s.base(session)}).List
	}
	counts("a list without names", plain())
	require.Equal(t, uint64(4), s.lastEntry(session).LeftOut)
	s.put(recordsBucket+"replaced."+session, []byte("{}"))
	counts("a list whose names cannot be read", plain())
}

func TestAnOpenedValueCountsTheNamesThatCameMeanwhile(t *testing.T) {
	s := startHandovers(t)
	for i, held := range []int{1000, 999} {
		session, late := fmt.Sprintf("ses_n%d", i), fmt.Sprintf("ses_late%d", i)
		s.starts(session)
		s.startsAndLeaves(late)
		s.handsOver(late, session)
		names := make([]string, 0, held)
		for i := range held {
			names = append(names, fmt.Sprintf("ses_%03d", i))
		}
		number, _ := s.entry(session)
		s.keepsNames(session, func(value *stores.Replaced) { value.ClosedAt = &number }, names...)
		s.changeRecord(session, func(record *stores.Session) { record.Unfinished = []string{late} })
		for range 2 {
			got := s.ask(session, native.SessionListStatusStored, startOn(s.base(session)))
			require.Nil(t, s.replacedBy(session).ClosedAt)
			stands := s.namesOf(session)
			require.Len(t, stands, 1000)
			if held == 1000 {
				require.Equal(t, uint64(1), got.List.LeftOut)
				require.Equal(t, uint64(1), got.List.LeftOutSince)
				require.NotContains(t, stands, late)
				require.NotContains(t, s.record(session).Unfinished, late)
				require.Equal(t, "session", s.lastEntry(late).Ended)
				continue
			}
			require.Zero(t, got.List.LeftOut)
			require.Equal(t, late, stands[held], "it stands as the oldest")
			require.Contains(t, s.record(session).Unfinished, late)
			require.Equal(t, session, s.leadsTo(late))
		}
	}
}

func TestAClosedValueTakesNoNames(t *testing.T) {
	s := startHandovers(t)
	for i, way := range []struct {
		name, key string
		closed    bool
	}{
		{"it is closed while the session adds a name", "replaced.", false},
		{"the session adds a name to the closed value", "list.", true},
	} {
		session, replaced, behind := fmt.Sprintf("ses_c%d", i), fmt.Sprintf("ses_b%d", i), fmt.Sprintf("ses_x%d", i)
		s.starts(session)
		s.startsAndLeaves(replaced, behind)
		request, awake := s.naming(session, replaced), startOn(s.base(replaced))
		awake.Replaces = []string{behind}
		network := testnats.StartProxy(t, s.cluster.URLs()[0])
		p := s.equips(s.startReplica(network.URL()))
		held := network.Withhold(recordsBucket+way.key+replaced, "")
		caller, ctx := callerOf(t, session, fullScope), s.context()
		words := make(chan native.SessionReplaced, 1)
		go func() {
			got, _ := p.calls.List(ctx, p.conn, caller, request, noPresence)
			words <- got.Replaced[replaced]
		}()
		testwait.Receive(t, "the takeover to stand still", held.Held())
		require.Equal(t, way.closed, s.replacedBy(replaced).ClosedAt != nil, way.name)
		s.runs(replaced)
		got := s.ask(replaced, native.SessionListStatusStored, awake)
		require.Equal(t, native.SessionReplacedStatusTaken, got.Replaced[behind].Status, way.name)
		held.Release()
		require.Equal(t, native.SessionReplaced{Status: native.SessionReplacedStatusLater}, testwait.Receive(t, "the answer", words), way.name)
		require.Nil(t, s.lastEntry(replaced).Handover, way.name)
		require.Equal(t, replaced, s.leadsTo(behind), way.name)
		require.Equal(t, []string{behind}, s.namesOf(replaced), way.name)
		require.Nil(t, s.replacedBy(replaced).ClosedAt, way.name)
		s.isLookedFor(replaced, session)
	}
}

func TestNamesThatWereLeftClosedOpen(t *testing.T) {
	s := startHandovers(t)
	const session, reader, replaced = "ses_c", "ses_b", "ses_y"
	s.starts(session, replaced)
	s.startsAndLeaves(reader)
	request, awake := s.naming(session, reader), startOn(s.base(reader))
	awake.Replaces = []string{replaced}
	network := testnats.StartProxy(t, s.cluster.URLs()[0])
	p := s.equips(s.startReplica(network.URL()))
	held := network.Withhold(recordsBucket+"look."+reader, "")
	caller, ctx := callerOf(t, session, fullScope), s.context()
	words := make(chan native.SessionReplaced, 1)
	go func() {
		got, _ := p.calls.List(ctx, p.conn, caller, request, noPresence)
		words <- got.Replaced[reader]
	}()
	testwait.Receive(t, "the takeover to have judged the session gone", held.Held())
	s.runs(reader)
	later := native.SessionReplaced{Status: native.SessionReplacedStatusLater}
	require.Equal(t, later, s.ask(reader, native.SessionListStatusStored, awake).Replaced[replaced])
	held.Release()
	require.Equal(t, later, testwait.Receive(t, "the answer", words))
	require.Nil(t, s.lastEntry(reader).Handover)
	require.NotNil(t, s.replacedBy(reader).ClosedAt)

	s.leaves(replaced)
	s.isGoneThrough(replaced)
	require.Nil(t, s.lastEntry(replaced).Handover, "the takeover can still run")
	s.isLookedFor(replaced, reader)
	s.advance(time.Minute)
	s.isGoneThrough(replaced)
	require.Equal(t, reader, s.leadsTo(replaced))
	require.Nil(t, s.replacedBy(reader).ClosedAt)
	require.Equal(t, []string{replaced}, s.namesOf(reader))
	require.Contains(t, s.record(reader).Unfinished, replaced)
	s.isNotLookedFor(replaced)
}

func TestNamesThatAreClosedAgainDoNotOpen(t *testing.T) {
	s := startHandovers(t)
	const session, reader, replaced = "ses_c", "ses_b", "ses_y"
	s.starts(session, reader, replaced)
	s.hearsLater(reader, replaced)
	number, _ := s.entry(reader)
	s.keepsNames(reader, func(value *stores.Replaced) { value.ClosedAt = &number }, replaced)
	s.leaves(replaced)
	s.advance(time.Minute)
	network := testnats.StartProxy(t, s.cluster.URLs()[0])
	p := s.equips(s.startReplica(network.URL()))
	held := network.Withhold(recordsBucket+"replaced."+reader, "")
	looked := make(chan error, 1)
	go func() { looked <- p.goesThrough(replaced) }()
	testwait.Receive(t, "the names to stand still before they open", held.Held())
	s.leaves(reader)
	s.takes(session, reader)
	held.Release()
	<-looked
	require.NotNil(t, s.replacedBy(reader).ClosedAt)
	require.Nil(t, s.lastEntry(replaced).Handover, "its name would be missing where the mail goes")
	s.isGoneThrough(replaced)
	require.Equal(t, session, s.leadsTo(replaced))
	require.ElementsMatch(t, []string{reader, replaced}, s.namesOf(session))
}

func TestAClosedValueOpensOnlyOnTheSessionsOwnList(t *testing.T) {
	s := startHandovers(t)
	const session, replaced = "ses_b", "ses_x"
	s.starts(session)
	s.startsAndLeaves(replaced)
	number, _ := s.entry(session)
	s.keepsNames(session, func(value *stores.Replaced) { value.ClosedAt = &number })
	isClosed := func(why string) {
		t.Helper()
		require.Equal(t, &number, s.replacedBy(session).ClosedAt, why)
		require.Empty(t, s.namesOf(session), why)
	}
	request := func() native.SessionListRequest {
		sign := startOn(s.base(session))
		sign.Replaces = []string{replaced}
		return sign
	}

	s.isStopped(s.stopsAt(recordsBucket+"list."+session, 0), session, request())
	isClosed("its list was not written")
	s.stands(session)
	s.isRenewed(session)
	s.isGoneThrough(replaced)
	isClosed("no list of the session has come since")
	require.Nil(t, s.lastEntry(replaced).Handover)

	stopped := s.stopsAt(recordsBucket+"replaced."+session, 0)
	got := stopped.ask(session, native.SessionListStatusStored, request())
	require.Equal(t, native.SessionReplacedStatusTryAgain, got.Replaced[replaced].Status)
	isClosed("it stopped between the list and the value")

	got = s.ask(session, native.SessionListStatusStored, s.naming(session, replaced))
	require.Equal(t, native.SessionReplacedStatusTaken, got.Replaced[replaced].Status)
	require.Nil(t, s.replacedBy(session).ClosedAt)
	require.Equal(t, []string{replaced}, s.namesOf(session))
	require.Equal(t, session, s.leadsTo(replaced))
}

func TestASignInBringsEveryNameBack(t *testing.T) {
	s := startHandovers(t)
	const session = "ses_n"
	s.starts(session)
	s.keepsNames(session, nil, "ses_b", "ses_a")
	s.changeRecord(session, func(record *stores.Session) { record.Unfinished = nil })
	s.ask(session, native.SessionListStatusStored, native.SessionListRequest{Base: s.base(session)})
	require.Empty(t, s.record(session).Unfinished, "a change is no sign-in")
	s.ask(session, native.SessionListStatusStored, startOn(s.base(session)))
	require.Equal(t, []string{"ses_b", "ses_a"}, s.record(session).Unfinished)
}

func TestAnEntryThatCameMeanwhileIsJudgedAnew(t *testing.T) {
	s := startHandovers(t)
	const session, replaced = "ses_n", "ses_s"
	s.starts(session)
	s.startsAndLeaves(replaced)
	request, awake := s.naming(session, replaced), startOn(s.base(replaced))
	network := testnats.StartProxy(t, s.cluster.URLs()[0])
	p := s.equips(s.startReplica(network.URL()))
	held := network.Withhold(recordsBucket+"list."+replaced, "")
	caller, ctx := callerOf(t, session, fullScope), s.context()
	words := make(chan native.SessionReplaced, 1)
	go func() {
		got, _ := p.calls.List(ctx, p.conn, caller, request, noPresence)
		words <- got.Replaced[replaced]
	}()
	testwait.Receive(t, "the takeover to stand still", held.Held())
	s.ask(replaced, native.SessionListStatusStored, awake)
	held.Release()
	require.Equal(t, native.SessionReplaced{Status: native.SessionReplacedStatusTaken}, testwait.Receive(t, "the answer", words))
	require.Equal(t, session, s.leadsTo(replaced))
	require.Contains(t, s.record(session).Unfinished, replaced)
	s.isNotLookedFor(replaced)
}
