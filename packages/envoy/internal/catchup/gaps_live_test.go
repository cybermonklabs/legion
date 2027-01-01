//go:build natslive

package catchup_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const otherMail = "notifications.github.acme.web.push"

func (h *mailHub) toldOnce(s *mailSession, base *native.SessionListBase, replicas ...*replica) stores.StoredGap {
	t := h.t
	t.Helper()
	gaps := h.gaps(s.id)
	require.Len(t, gaps, 1, s.id)
	require.True(t, s.comesToStand(replicas...).Gaps, s.id)
	page := s.hearsOfGaps(replicas...)
	require.Len(t, page.Gaps, 1, s.id)
	require.Equal(t, native.SessionMailPageGap{
		GapID: gaps[0].ID, Kind: gaps[0].Kind, Session: s.id, MailboxID: gaps[0].MailboxID, LastLost: page.Gaps[0].LastLost, Since: uint64(gaps[0].Since), OpenStart: gaps[0].OpenStart,
	}, page.Gaps[0], "the page tells what the record holds")
	require.Equal(t, page.Gaps, s.hearsOfGaps(replicas...).Gaps, "a page that names a gap does not end it")
	s.hasSaved(page.Gaps, replicas...)
	require.Empty(t, h.gaps(s.id), s.id)
	require.Empty(t, s.hearsOfGaps(replicas...).Gaps, s.id)
	s.insists(native.SessionListStatusStored, startOn(base), replicas...)
	h.fanoutReads(s.id)
	require.False(t, s.comesToStand(replicas...).Gaps, s.id)
	require.Empty(t, h.gaps(s.id), "the loss is told once to %s", s.id)
	return gaps[0]
}

func (h *mailHub) comes(what string, r *replica, is func() bool) {
	h.t.Helper()
	h.comesInSteps(time.Second, what, r, is)
}

func (h *mailHub) comesInSteps(step time.Duration, what string, r *replica, is func() bool) {
	h.t.Helper()
	testwait.Until(h.t, what, func() (struct{}, bool) {
		if is() {
			return struct{}{}, true
		}
		r.clock.Advance(step)
		return struct{}{}, false
	})
}

func baseOf(list *native.SessionList) *native.SessionListBase { return &list.SessionListBase }

func (s *mailSession) comesBack(base *native.SessionListBase, replicas ...*replica) native.SessionListResult {
	s.h.t.Helper()
	got := s.rests(startOn(base), replicas...)
	if got.Status == native.SessionListStatusChanged {
		got = s.rests(startOn(baseOf(got.List)), replicas...)
	}
	require.Equal(s.h.t, native.SessionListStatusStored, got.Status)
	return got
}

func (h *mailHub) namesNoStoreWithoutItsGap(versions <-chan *natsgo.Msg) {
	h.t.Helper()
	require.NoError(h.t, h.admin.FlushWithContext(testnats.Context(h.t)))
	for len(versions) > 0 {
		version, err := stores.DecodeSession((<-versions).Data)
		require.NoError(h.t, err)
		if version.MailboxID != h.mailName() || version.LogID != h.logName() || version.RecordsID != h.ids[recordsStream] || version.FanoutID != h.ids[fanoutStream] {
			continue
		}
		gaps, err := stores.DecodeGaps(version.Gaps)
		require.NoError(h.t, err)
		require.NotEmpty(h.t, gaps, "a version of the record names the new store and no gap")
	}
}

func TestEachLossIsToldOnce(t *testing.T) {
	t.Parallel()
	const lone = "ses_a"
	const record, copied, logged = recordsKey + "session." + lone, recordsKey + "list." + lone, native.SessionListPrefix + lone
	for _, lost := range []struct {
		stream, identity string
		writes           []string
	}{
		{bus.Stream, "log-b", []string{record, copied, logged}},
		{native.MailboxStream, "mail-b", []string{record}},
		{recordsStream, "records-b", []string{record, copied}},
		{fanoutStream, "fanout-b", []string{record}},
	} {
		for _, write := range lost.writes {
			t.Run(lost.stream+" is made anew, and the service stops before "+write, func(t *testing.T) {
				h := startMailHub(t, lone)
				first := h.run(runsAs{})
				program := h.session(lone)
				base := baseOf(program.signIn(ownTopic))
				h.fanoutReads(lone)
				require.NoError(t, first.stop(t))
				h.anew(lost.stream, lost.identity)
				if lost.stream == bus.Stream {
					h.fanoutPassesAll()
				} else {
					h.fanoutReads(lone)
				}
				versions := make(chan *natsgo.Msg, 256)
				_, err := h.admin.ChanSubscribe(record, versions)
				require.NoError(t, err)
				require.NoError(t, h.admin.FlushWithContext(testnats.Context(t)))
				network := testnats.StartProxy(t, h.store.URLs()[0])
				held := network.Withhold(write, "")
				stops := h.run(runsAs{url: network.URL(), duties: true})
				answer := program.send(startOn(base), fullScope)
				h.comes("the replica to stand still before its write", stops, func() bool {
					select {
					case <-held.Held():
						return true
					default:
						return false
					}
				})
				h.stopsBefore(held, stops, answer)

				r := h.run(runsAs{duties: true})
				r.clock.Advance(writerHas + time.Second)
				got := program.comesBack(base, r)
				h.namesNoStoreWithoutItsGap(versions)
				require.Equal(t, []string{ownTopic}, got.List.Topics)
				require.Equal(t, []string{ownTopic}, h.lastEntry(lone).List.Topics)
				h.fanoutReads(lone)
				h.toldOnce(program, baseOf(got.List), r)
			})
		}
	}

	t.Run("a new identity of the log, with the list still at its number", func(t *testing.T) {
		const session = "ses_a"
		h := startMailHub(t, session)
		first := h.run(runsAs{})
		program := h.session(session)
		base := baseOf(program.signIn(ownTopic))
		h.fanoutReads(session)
		require.NoError(t, first.stop(t))
		h.restores(h.backup(bus.Stream), "log-b")
		h.compared()
		h.fanoutReads(session)
		network := testnats.StartProxy(t, h.store.URLs()[0])
		stops := h.run(runsAs{url: network.URL()})
		held := network.Withhold(recordsKey+"list."+session, "")
		answer := program.sendsUntilHeld("the replica to stand still between the gap and the copy", held, startOn(base), stops)
		require.Len(t, h.gaps(session), 1)
		h.stopsBefore(held, stops, answer)
		r := h.run(runsAs{})
		require.Len(t, h.entries(session), 1, "nothing new stands in the log before the sign-in")
		got := program.insists(native.SessionListStatusStored, startOn(base), r)
		require.Len(t, h.entries(session), 2)
		h.fanoutReads(session)
		require.False(t, h.toldOnce(program, baseOf(got.List), r).OpenStart)
	})

	t.Run("a number that no loss explains", func(t *testing.T) {
		const starts, resumes, changes = "ses_a", "ses_b", "ses_c"
		h := startMailHub(t, starts, resumes, changes)
		r := h.run(runsAs{})
		tooHigh := func() float64 { return r.metric(t, `envoy_catchup_cases_total{case="list_number_too_high"}`) }
		far := func() *native.SessionListBase {
			return &native.SessionListBase{LogID: h.logName(), ListSeq: h.lastNumber() + 2_000_000, Write: newRequestID()}
		}
		a, b, c := h.session(starts), h.session(resumes), h.session(changes)
		a.signIn(ownTopic)
		b.signIn(ownTopic)
		stands := c.signIn(ownTopic)

		request := startOn(far())
		request.RequestID = newRequestID()
		changed := a.ask(native.SessionListStatusChanged, request)
		require.Nil(t, changed.Gap, "the page brings it")
		a.ask(native.SessionListStatusChanged, request)
		a.ask(native.SessionListStatusStored, startOn(baseOf(changed.List)))
		require.Len(t, h.gaps(starts), 1)
		require.Contains(t, r.logs.String(), starts, "the log names the session")

		b.ask(native.SessionListStatusEnded, native.SessionListRequest{End: h.lastEntry(resumes).List.ListID})
		base := far()
		none := b.ask(native.SessionListStatusNoList, startOn(base))
		whole := b.ask(native.SessionListStatusStored, wholeAfter(none, base, ownTopic))
		require.Equal(t, []string{ownTopic}, whole.List.Topics)
		require.Len(t, h.gaps(resumes), 1)

		before := tooHigh()
		got := c.ask(native.SessionListStatusChanged, follows(far(), otherTopic))
		require.Nil(t, got.Gap)
		require.Equal(t, stands.SessionListBase, got.List.SessionListBase)
		require.Empty(t, h.gaps(changes))
		require.Greater(t, tooHigh(), before, "a change on such a number raises the alarm too")
	})

	t.Run("who has lost nothing hears of nothing", func(t *testing.T) {
		const present, limited, unknown = "ses_a", "ses_b", "ses_c"
		h := startMailHub(t, present, limited, unknown)
		h.private("ALPHA")
		r := h.run(runsAs{})
		a, b, c := h.session(present), h.session(limited), h.session(unknown)
		base := baseOf(a.signIn(ownTopic))
		h.fanoutReads(present)
		require.False(t, a.stands().Gaps, "a new session")

		scope := fullScope
		scope.Projects = []string{"OTHER"}
		taken := b.signIn(ownTopic)
		narrow := b.with(scope).insists(native.SessionListStatusStored, startOn(baseOf(taken)), r)
		h.fanoutReads(limited)
		require.Equal(t, map[string][]string{native.SessionTopicReasonPrivateProject: {ownTopic}}, b.with(scope).comesToStand(r).TakenOff)
		h.fanoutReads(limited)
		h.says("notifications.dispatch.issue.ALPHA.7")
		h.fanoutPassesAll()
		wide := b.comesBack(baseOf(narrow.List), r)
		b.ask(native.SessionListStatusStored, follows(baseOf(wide.List), ownTopic))
		h.fanoutReads(limited)
		require.False(t, b.stands().Gaps, "a project that was taken away and given back is no loss")
		require.Empty(t, h.gaps(limited))

		none := c.ask(native.SessionListStatusNoList, startOn(nil))
		got := c.ask(native.SessionListStatusStored, wholeAfter(none, nil, ownTopic))
		h.fanoutReads(unknown)
		require.True(t, h.toldOnce(c, baseOf(got.List), r).OpenStart, "a session that was away without a trace")

		r.clock.Advance(4 * 24 * time.Hour)
		a.insists(native.SessionListStatusStored, startOn(base), r)
		require.Empty(t, h.gaps(present), "a session that was here for four days without mail")
	})

	t.Run("a record that is full of gaps", func(t *testing.T) {
		const session = "ses_a"
		h := startMailHub(t, session)
		h.run(runsAs{})
		program := h.session(session)
		first := program.signIn(ownTopic)
		h.fillsGaps(session)
		lost := startOn(&native.SessionListBase{LogID: h.logName(), ListSeq: first.ListSeq, Write: newRequestID()})
		loss := program.ask(native.SessionListStatusChanged, lost).Gap
		require.NotNil(t, loss)
		require.Len(t, h.gaps(session), 33, "a loss always finds room")
		require.Equal(t, first.ListSeq, h.lastEntry(session).seq)
		h.fanoutReads(session)
		page := program.hearsOfGaps()
		require.Len(t, page.Gaps, native.SessionMailPageMaxGaps)
		program.hasSaved(page.Gaps)
		page = program.hearsOfGaps()
		require.Len(t, page.Gaps, 1)
		require.Equal(t, loss.GapID, page.Gaps[0].GapID, "the loss comes once a page has room for it")
	})

	t.Run("what came back is told to the other program", whatCameBackIsTold)
	t.Run("two stores are new in one call", twoNewStoresGiveOneGap)
	t.Run("fan-out stands still for four days, and a session sends only heartbeats", fanoutStandsStillForFourDays)
	t.Run("an own end tells no gap, and the next start does", anEndTellsNoGapAndTheNextStartDoes)
	t.Run("a number below the log's first one", aNumberBelowTheLogsFirstOneIsNoLoss)
	t.Run("a full record takes the loss of a base", aFullRecordTakesTheLossEachWay)
}

func TestTheLogLacksTheNewestList(t *testing.T) {
	t.Parallel()
	t.Run("what each session was stands again, though it sends nothing", func(t *testing.T) {
		const asks, movedBack, ended, replaced, quiet = "ses_a", "ses_b", "ses_c", "ses_d", "ses_e"
		h := startMailHub(t, asks, movedBack, ended, replaced, quiet)
		r := h.run(runsAs{duties: true})
		bases := map[string]*native.SessionListBase{}
		for _, session := range []string{asks, movedBack, ended, replaced, quiet} {
			bases[session] = baseOf(h.session(session).signIn(ownTopic))
		}
		h.fanoutReads(asks, movedBack, ended, replaced, quiet)
		older := h.backup(bus.Stream)
		below := h.lastNumber()

		a := h.session(asks)
		a.ask(native.SessionListStatusStored, follows(bases[asks], otherTopic))
		left := h.lastEntry(movedBack).List
		left.Topics, left.Ended, left.CameBy, left.LeftBy, left.ListID = []string{}, "move", new(uint64(7)), new(uint64(8)), newRequestID()
		h.plants(movedBack, left)
		h.session(ended).ask(native.SessionListStatusEnded, native.SessionListRequest{End: h.lastEntry(ended).List.ListID})
		handed := h.lastEntry(replaced).List
		handed.ListID, handed.Handover = newRequestID(), &listentry.HandoverTo{To: "ses_f", Since: 1, OfList: bases[replaced].ListSeq, OfWrite: bases[replaced].Write}
		h.plants(replaced, handed)
		r.clock.Advance(6 * time.Hour)
		h.comes("each list that is still followed to be renewed", r, func() bool {
			for _, session := range []string{asks, quiet} {
				if h.lastEntry(session).List.FirstSeq == nil || h.copyOf(session).Writing != nil {
					return false
				}
			}
			return true
		})
		h.session(quiet).beats(native.HeartbeatMailRequest{})
		require.NoError(t, r.stop(t))
		were := map[string]logged{}
		for session := range bases {
			were[session] = h.lastEntry(session)
		}
		top := h.lastNumber()

		h.restores(older, "")
		require.Equal(t, below, h.lastNumber())
		h.grows(top + 1)
		h.fanoutPassesAll()
		network := testnats.StartProxy(t, h.store.URLs()[0])
		sees := h.run(runsAs{url: network.URL()})
		held := network.Withhold(recordsKey+"list."+asks, "")
		answer := a.sendsUntilHeld("the replica to stand still right after it has seen the loss", held, startOn(nil), sees)
		h.stopsBefore(held, sees, answer)

		r = h.run(runsAs{duties: true})
		got := a.insists(native.SessionListStatusChanged, startOn(nil), r)
		require.Equal(t, []string{ownTopic, otherTopic}, got.List.Topics)
		for session, was := range were {
			testwait.Until(t, "the entry of "+session+" to stand in the log again", func() (string, bool) {
				last, copied := h.lastEntry(session), h.copyOf(session)
				if last.Kind() == was.Kind() && last.List.ListID == was.List.ListID && last.seq > top && copied.Writing == nil {
					return "", true
				}
				r.clock.Advance(time.Second)
				return fmt.Sprintf("the log has the list %s at %d, not %s above %d; the copy writes %+v; the duty %s; the clock %s",
					last.List.ListID, last.seq, was.List.ListID, top, copied.Writing, h.value("duty.lists"), r.clock.Now()), false
			})
			last := h.lastEntry(session)
			require.Equal(t, was.Kind(), last.Kind(), session)
			require.Equal(t, was.List.Topics, last.List.Topics, session)
			if session != asks && session != quiet {
				require.NotEqual(t, listentry.OwnList, last.Kind(), "%s follows no topic", session)
			}
			require.Len(t, h.gaps(session), 1, session)
		}
		require.Equal(t, were[replaced].List.Handover, h.lastEntry(replaced).List.Handover)
		require.Equal(t, []string{replaced}, h.recordOf(handed.Handover.To).Unfinished)
		from := h.lastNumber()
		h.says("notifications.dispatch.issue.ALPHA.7")
		for session := range bases {
			got := h.delivers(session)
			follows := session == asks || session == quiet
			require.Equal(t, follows, slices.Contains(got, from+1), session)
		}
		h.fanoutReads(asks, quiet)
		require.True(t, a.stands().ListRead)
	})

	t.Run("a program with an older list brings no topic back", func(t *testing.T) {
		const session = "ses_a"
		h := startMailHub(t, session)
		r := h.run(runsAs{})
		stale, other := h.session(session), h.session(session)
		older := stale.signIn(ownTopic, otherTopic)
		h.fanoutReads(session)
		log := h.backup(bus.Stream)
		newest := other.ask(native.SessionListStatusStored, leaves(baseOf(older), otherTopic)).List
		h.restores(log, "")
		h.grows(newest.ListSeq)
		h.fanoutPassesAll()
		changed := stale.insists(native.SessionListStatusChanged, startOn(baseOf(older)), r)
		require.Equal(t, []string{ownTopic}, changed.List.Topics)
		require.Greater(t, changed.List.ListSeq, newest.ListSeq)
		h.fanoutReads(session)
		own := stale.ask(native.SessionListStatusStored, follows(baseOf(changed.List), thirdTopic))
		require.Equal(t, []string{ownTopic, thirdTopic}, own.List.Topics)
		h.fanoutReads(session)
		h.toldOnce(stale, baseOf(own.List), r)
	})

	for _, at := range []struct {
		name  string
		above uint64
	}{{"at the number of the lost list", 0}, {"above the number of the lost list", 2}} {
		t.Run("an older change lands "+at.name, func(t *testing.T) {
			const session = "ses_a"
			h := startMailHub(t, session)
			network := testnats.StartProxy(t, h.store.URLs()[0])
			stands := h.run(runsAs{url: network.URL()})
			first, second := h.session(session), h.session(session)
			base := baseOf(first.signIn(ownTopic))
			h.fanoutReads(session)
			log := h.backup(bus.Stream)
			held := network.Withhold(native.SessionListPrefix+session, "")
			late := first.send(follows(base, otherTopic), fullScope)
			testwait.Receive(t, "the first replica to stand still before it sends its change", held.Held())
			require.NoError(t, stands.service.LeaveQueues())
			r := h.run(runsAs{})
			r.clock.Advance(writerHas + time.Second)
			finished := second.insists(native.SessionListStatusChanged, startOn(base), r)
			require.Equal(t, []string{ownTopic, otherTopic}, finished.List.Topics)
			newest := second.ask(native.SessionListStatusStored, leaves(baseOf(finished.List), ownTopic)).List

			h.restores(log, "")
			h.grows(newest.ListSeq - 1 + at.above)
			held.Release()
			late()
			lands := newest.ListSeq + at.above
			testwait.Until(t, "the older change to land", func() (uint64, bool) { last := h.lastNumber(); return last, last >= lands })
			require.Equal(t, lands, h.entries(session)[1].seq)
			require.Equal(t, []string{ownTopic, otherTopic}, h.entries(session)[1].List.Topics)
			h.fanoutReads(session)
			second.comesToStand(r)
			last := h.lastEntry(session)
			require.Equal(t, []string{otherTopic}, last.List.Topics, "the newer list stands again")
			require.Equal(t, newest.Write, last.Write)
			require.Len(t, h.gaps(session), 1)
			if at.above != 0 {
				require.NotZero(t, r.metric(t, `envoy_catchup_cases_total{case="list_foreign"}`))
			}
		})
	}

	t.Run("the log loses the last two lists", func(t *testing.T) {
		const session = "ses_a"
		h := startMailHub(t, session)
		begins := h.run(runsAs{})
		program := h.session(session)
		older := program.signIn(ownTopic)
		h.fanoutReads(session)
		log := h.backup(bus.Stream)
		middle := program.ask(native.SessionListStatusStored, follows(baseOf(older), otherTopic)).List
		newest := program.ask(native.SessionListStatusStored, follows(baseOf(middle), thirdTopic)).List
		h.fanoutPassesAll()
		h.restores(log, "")
		request := follows(baseOf(middle), publicTopic)
		program.waits(request)
		require.Len(t, h.gaps(session), 1)
		require.NoError(t, begins.stop(t))
		r := h.run(runsAs{})
		for range 10 {
			r.clock.Advance(writerHas + time.Second)
			program.waits(request)
			require.Len(t, h.entries(session), 1, "the log is shorter than before")
			require.Len(t, h.gaps(session), 1)
		}
		h.grows(newest.ListSeq)
		changed := program.insists(native.SessionListStatusChanged, request, r)
		require.Greater(t, changed.List.ListSeq, newest.ListSeq)
		require.Equal(t, []string{ownTopic, otherTopic, thirdTopic}, changed.List.Topics)
		require.Len(t, h.gaps(session), 1)
		for range 6 {
			r.clock.Advance(10 * time.Second)
			require.False(t, program.stands().ListRead, "fan-out stands still, and has not read the list")
		}
		require.Len(t, h.entries(session), 2, "the list goes back once")
		h.fanoutReads(session)
		require.True(t, program.stands().ListRead)
	})

	t.Run("the log is new twice, both times without the list", theLogIsNewTwiceWithoutTheList)
	t.Run("the program with the older list asks first after a recovery", theOlderListAsksFirstAfterARecovery)
	t.Run("the log is lost twice within the hour", theLogIsLostTwiceWithinTheHour)
	t.Run("a loss is told once fan-out has passed it", aLossIsToldOnceFanoutHasPassedIt)
}

func TestListsFromABackup(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		reads bool
	}{{"fan-out's row still names the lost list", true}, {"only the program names the lost list", false}} {
		t.Run("both stores lose the newest list and "+row.name, func(t *testing.T) {
			const asks, quiet = "ses_a", "ses_b"
			h := startMailHub(t, asks, quiet)
			r := h.run(runsAs{})
			program := h.session(asks)
			older := program.signIn(ownTopic, otherTopic)
			h.session(quiet).signIn(ownTopic)
			h.fanoutReads(asks, quiet)
			log, records := h.backup(bus.Stream), h.backup(recordsStream)
			change := follows(baseOf(older), thirdTopic)
			change.Remove = []string{otherTopic}
			lost := program.ask(native.SessionListStatusStored, change).List
			h.session(quiet).ask(native.SessionListStatusStored, startOn(&native.SessionListBase{LogID: h.logName(), ListSeq: h.lastEntry(quiet).seq, Write: h.lastEntry(quiet).Write}))
			if row.reads {
				h.fanoutReads(asks, quiet)
			}
			top := h.lastNumber()
			h.restores(log, "")
			h.restores(records, "")
			h.compared()

			h.grows(top)
			none := program.insists(native.SessionListStatusNoList, startOn(baseOf(lost)), r)
			require.Len(t, h.gaps(asks), 1)
			require.Equal(t, []string{ownTopic, otherTopic}, h.lastEntry(asks).List.Topics, "the topics of the older list go on until the whole one is here")
			whole := wholeAfter(none, baseOf(lost), ownTopic, thirdTopic)
			stored := program.insists(native.SessionListStatusStored, whole, r)
			require.Greater(t, stored.List.ListSeq, lost.ListSeq)
			require.Equal(t, []string{ownTopic, thirdTopic}, stored.List.Topics)
			require.NotNil(t, stored.Gap)
			count := len(h.entries(asks))
			late := program.ask(native.SessionListStatusChanged, whole)
			require.Equal(t, stored.List.SessionListBase, late.List.SessionListBase)
			require.Len(t, h.entries(asks), count, "the whole list that comes late changes nothing")
			require.Equal(t, []string{ownTopic}, h.lastEntry(quiet).List.Topics, "a session that sends nothing goes on by the older list")
			h.fanoutReads(asks)
			h.toldOnce(program, baseOf(stored.List), r)
		})
	}

	for _, row := range []struct {
		name  string
		named bool
	}{{"above the lost number", true}, {"below the lost number", false}} {
		t.Run("another program stores its change first, "+row.name, func(t *testing.T) {
			const session = "ses_a"
			h := startMailHub(t, session)
			r := h.run(runsAs{})
			a, b := h.session(session), h.session(session)
			older := a.signIn(ownTopic)
			h.fanoutReads(session)
			log, records := h.backup(bus.Stream), h.backup(recordsStream)
			h.says(otherMail)
			h.says(otherMail)
			lost := a.ask(native.SessionListStatusStored, follows(baseOf(older), otherTopic)).List
			if row.named {
				h.fanoutReads(session)
			}
			h.restores(log, "")
			h.restores(records, "")
			if row.named {
				h.grows(lost.ListSeq)
				b.insists(native.SessionListStatusChanged, startOn(nil), r)
				h.fanoutReads(session)
			}
			stands := h.lastEntry(session)
			first := b.insists(native.SessionListStatusStored, follows(&native.SessionListBase{LogID: h.logName(), ListSeq: stands.seq, Write: stands.Write}, thirdTopic), r).List
			require.Equal(t, row.named, first.ListSeq > lost.ListSeq)
			h.fanoutReads(session)
			if row.named {
				changed := a.insists(native.SessionListStatusChanged, startOn(baseOf(lost)), r)
				require.NotNil(t, changed.Gap)
				require.Equal(t, []string{ownTopic, thirdTopic}, changed.List.Topics, "the change of the other program stands")
				return
			}
			h.grows(lost.ListSeq)
			none := a.insists(native.SessionListStatusNoList, startOn(baseOf(lost)), r)
			whole := a.insists(native.SessionListStatusStored, wholeAfter(none, baseOf(lost), ownTopic, otherTopic), r)
			require.Equal(t, []string{ownTopic, otherTopic}, whole.List.Topics)
			require.NotNil(t, whole.Gap)
			h.fanoutReads(session)
			hears := b.ask(native.SessionListStatusChanged, follows(baseOf(first), publicTopic))
			require.Equal(t, whole.List.Topics, hears.List.Topics, "the other program hears the difference")
		})
	}

	t.Run("a session that has ended itself starts again", func(t *testing.T) {
		const resumes, loses = "ses_a", "ses_b"
		h := startMailHub(t, resumes, loses)
		r := h.run(runsAs{})
		ends := func(s *mailSession) *native.SessionListBase {
			t.Helper()
			base := baseOf(s.signIn(ownTopic))
			s.ask(native.SessionListStatusEnded, native.SessionListRequest{End: h.lastEntry(s.id).List.ListID})
			h.fanoutReads(s.id)
			return base
		}
		a, b := h.session(resumes), h.session(loses)
		saved, other := ends(a), ends(b)
		none := a.ask(native.SessionListStatusNoList, startOn(saved))
		back := a.ask(native.SessionListStatusStored, wholeAfter(none, saved, ownTopic))
		require.Equal(t, []string{ownTopic}, back.List.Topics)
		require.Empty(t, h.gaps(resumes))
		h.fanoutReads(resumes)

		log, records := h.backup(bus.Stream), h.backup(recordsStream)
		none = b.ask(native.SessionListStatusNoList, startOn(other))
		lost := b.ask(native.SessionListStatusStored, wholeAfter(none, other, ownTopic)).List
		h.restores(log, "")
		h.restores(records, "")
		h.grows(lost.ListSeq)
		none = b.insists(native.SessionListStatusNoList, startOn(baseOf(lost)), r)
		require.Len(t, h.gaps(loses), 1, "it hears of the gap first")
		again := b.insists(native.SessionListStatusStored, wholeAfter(none, baseOf(lost), ownTopic), r)
		require.Equal(t, []string{ownTopic}, again.List.Topics)
	})

	t.Run("both stores come from one backup", func(t *testing.T) {
		const session = "ses_a"
		h := startMailHub(t, session)
		first := h.run(runsAs{})
		program := h.session(session)
		older := program.signIn(ownTopic)
		h.fanoutReads(session)
		log, records := h.backup(bus.Stream), h.backup(recordsStream)
		lost := program.ask(native.SessionListStatusStored, follows(baseOf(older), otherTopic)).List
		require.NoError(t, first.stop(t))
		h.restores(log, "log-b")
		h.restores(records, "records-b")
		h.fanoutReads(session)
		r := h.run(runsAs{duties: true})
		none := program.insists(native.SessionListStatusNoList, startOn(baseOf(lost)), r)
		require.Equal(t, []string{ownTopic}, h.lastEntry(session).List.Topics)
		whole := program.insists(native.SessionListStatusStored, wholeAfter(none, baseOf(lost), ownTopic, otherTopic), r)
		require.Equal(t, []string{ownTopic, otherTopic}, whole.List.Topics)
		require.Equal(t, h.logName(), whole.List.LogID)
		h.fanoutReads(session)
		h.toldOnce(program, baseOf(whole.List), r)
	})

	t.Run("the records alone come from a backup, and another replica is asked first", func(t *testing.T) {
		const changed, isNew = "ses_a", "ses_b"
		h := startMailHub(t, changed, isNew)
		first := h.run(runsAs{})
		a, b := h.session(changed), h.session(isNew)
		older := a.signIn(ownTopic, otherTopic)
		h.fanoutReads(changed)
		records := h.backup(recordsStream)
		newer := a.ask(native.SessionListStatusStored, leaves(baseOf(older), otherTopic)).List
		signed := b.signIn(ownTopic)
		h.fanoutReads(changed, isNew)
		require.NoError(t, first.stop(t))
		h.restores(records, "records-b")
		r := h.run(runsAs{duties: true})
		for session, list := range map[*mailSession]*native.SessionList{a: newer, b: signed} {
			mail := session.comesToStand(r)
			require.Equal(t, list.ListSeq, *mail.ListSeq, "no answer goes by a list from the backup that was changed later")
			require.Equal(t, list.Write, mail.ListWrite)
			require.Len(t, h.gaps(session.id), 1, session.id)
		}
		require.Equal(t, []string{ownTopic}, h.lastEntry(changed).List.Topics)
		for session, list := range map[*mailSession]*native.SessionList{a: newer, b: signed} {
			h.toldOnce(session, baseOf(list), r)
		}
	})

	theSameFollowComesFromAnotherProgram(t)
	t.Run("a session that is away goes on by its older list", aSessionThatIsAwayGoesOnByItsOlderList)
	t.Run("a topic closes before the program asks", aTopicClosesBeforeTheProgramAsks)
	t.Run("a replica stops after it has marked the whole list", aReplicaStopsWithTheWholeListMarked)
	t.Run("both stores lose the two newest lists", theTwoNewestListsAreLost)
}
