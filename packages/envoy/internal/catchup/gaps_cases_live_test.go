//go:build natslive

package catchup_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const lossSession = "ses_a"

func suspendedScope() native.CanonicalScope {
	scope := fullScope
	scope.Owner = marksOwner
	return scope
}

func (h *mailHub) renews(session string, r *replica, times int) {
	h.t.Helper()
	for range times {
		before := h.lastEntry(session).seq
		r.clock.Advance(6 * time.Hour)
		h.comes("the list of "+session+" to be renewed", r, func() bool {
			return h.lastEntry(session).seq > before && h.copyOf(session).Writing == nil
		})
	}
}

func (h *mailHub) losesBoth(log, records backup) {
	h.t.Helper()
	h.restores(log, "")
	h.restores(records, "")
}

func whatCameBackIsTold(t *testing.T) {
	one, many := []string{"ALPHA"}, make([]string, 17)
	for i := range many {
		many[i] = fmt.Sprintf("P%02d", i+1)
	}
	type then func(h *mailHub, r *replica, b *mailSession, list *native.SessionList)
	stays := func(*mailHub, *replica, *mailSession, *native.SessionList) {}
	for _, row := range []struct {
		name     string
		projects []string
		mailless bool
		then     then
		status   string
		lacks    native.SessionListLacks
	}{
		{"one project", one, false, stays, native.SessionListStatusChanged, native.SessionListLacks{Projects: one}},
		{"seventeen projects", many, false, stays, native.SessionListStatusChanged, native.SessionListLacks{Projects: many[:16], Others: true}},
		{"the right to any mail", one, true, stays, native.SessionListStatusChanged, native.SessionListLacks{Projects: one, Others: true}},
		{"one project, and an own end after it", one, false, func(h *mailHub, _ *replica, b *mailSession, _ *native.SessionList) {
			b.ask(native.SessionListStatusEnded, native.SessionListRequest{End: h.lastEntry(lossSession).List.ListID})
		}, native.SessionListStatusNoList, native.SessionListLacks{Projects: one}},
		{"one project, and a new log with the list at its number", one, false, func(h *mailHub, _ *replica, _ *mailSession, _ *native.SessionList) {
			h.restores(h.backup(bus.Stream), "log-b")
			h.fanoutReads(lossSession)
			h.compared()
		}, native.SessionListStatusChanged, native.SessionListLacks{Projects: one}},
		{"one project, and a new log with the list at a lower number", one, false, func(h *mailHub, r *replica, b *mailSession, list *native.SessionList) {
			h.anew(bus.Stream, "log-b")
			h.fanoutPassesAll()
			h.compared()
			require.Less(h.t, *b.comesToStand(r).ListSeq, list.ListSeq)
			h.fanoutReads(lossSession)
		}, native.SessionListStatusChanged, native.SessionListLacks{Projects: one}},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := startMailHub(t, lossSession)
			h.grows(5)
			r := h.run(runsAs{})
			wide := fullScope
			wide.Projects = row.projects
			narrow := wide
			if row.mailless {
				narrow.ReadOnly = true
			} else {
				narrow.Projects = []string{"OMEGA"}
			}
			a, b := h.session(lossSession).with(wide), h.session(lossSession).with(wide)
			base := baseOf(a.signIn(publicTopic))
			h.fanoutReads(lossSession)
			taken := b.with(narrow).ask(native.SessionListStatusStored, startOn(base)).List
			h.fanoutReads(lossSession)
			given := b.ask(native.SessionListStatusStored, startOn(baseOf(taken))).List
			h.fanoutReads(lossSession)
			row.then(h, r, b, given)
			got := a.insists(row.status, startOn(base), r)
			require.NotNil(t, got.Lacks, "the other program hears of what came back")
			require.Equal(t, row.lacks, *got.Lacks)
		})
	}
}

func twoNewStoresGiveOneGap(t *testing.T) {
	h := startMailHub(t, lossSession)
	first := h.run(runsAs{})
	program := h.session(lossSession)
	base := baseOf(program.signIn(ownTopic))
	h.fanoutReads(lossSession)
	require.NoError(t, first.stop(t))
	h.restores(h.backup(bus.Stream), "log-b")
	h.restores(h.backup(native.MailboxStream), "mail-b")
	earlier := h.losses[native.FanoutLossStoreMailboxes]
	earlier.At -= uint64(time.Hour.Milliseconds())
	h.draws(native.FanoutLossStoreMailboxes, earlier)
	h.fanoutReads(lossSession)
	h.compared()
	r := h.run(runsAs{})
	got := program.comesBack(base, r)
	h.fanoutReads(lossSession)
	require.LessOrEqual(t, h.toldOnce(program, baseOf(got.List), r).Since, int64(earlier.At), "the earlier of the two times")
}

func fanoutStandsStillForFourDays(t *testing.T) {
	h := startMailHub(t, lossSession)
	h.suspends(lossSession)
	r := h.run(runsAs{duties: true})
	program := h.session(lossSession).with(suspendedScope())
	first := program.signIn(ownTopic)
	h.fanoutReads(lossSession)
	h.renews(lossSession, r, 16)
	last := h.lastEntry(lossSession)
	require.Equal(t, []string{ownTopic}, last.List.Topics)
	require.Equal(t, first.ListSeq, *last.List.FirstSeq, "it is the same list")
	message := h.says("notifications.dispatch.issue.ALPHA.7")
	require.Contains(t, h.delivers(lossSession), message)
	h.fanoutReads(lossSession)
	require.False(t, program.comesToStand(r).Gaps)
	program.insists(native.SessionListStatusStored, startOn(baseOf(first)), r)
	require.Empty(t, h.gaps(lossSession))
}

func anEndTellsNoGapAndTheNextStartDoes(t *testing.T) {
	h := startMailHub(t, lossSession)
	r := h.run(runsAs{})
	program := h.session(lossSession)
	base := baseOf(program.signIn(ownTopic))
	h.fanoutReads(lossSession)
	list := h.lastEntry(lossSession).List.ListID
	h.restores(h.backup(bus.Stream), "log-b")
	h.fanoutReads(lossSession)
	h.compared()
	require.Nil(t, program.insists(native.SessionListStatusEnded, native.SessionListRequest{End: list}, r).Gap)
	h.fanoutReads(lossSession)
	none := program.insists(native.SessionListStatusNoList, startOn(base), r)
	require.Len(t, h.gaps(lossSession), 1)
	stored := program.insists(native.SessionListStatusStored, wholeAfter(none, base, ownTopic), r)
	h.fanoutReads(lossSession)
	h.toldOnce(program, baseOf(stored.List), r)
}

func aNumberBelowTheLogsFirstOneIsNoLoss(t *testing.T) {
	h := startMailHub(t, lossSession)
	r := h.run(runsAs{})
	a, b := h.session(lossSession), h.session(lossSession)
	base := baseOf(a.signIn(ownTopic))
	h.fanoutReads(lossSession)
	newer := b.ask(native.SessionListStatusStored, follows(base, otherTopic)).List
	h.fanoutReads(lossSession)
	require.NoError(t, h.stored.PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: newer.ListSeq}))
	changed := a.insists(native.SessionListStatusChanged, startOn(base), r)
	require.Nil(t, changed.Gap)
	require.Equal(t, newer.SessionListBase, changed.List.SessionListBase)
	require.Empty(t, h.gaps(lossSession))
}

func aFullRecordStopsEachWay(t *testing.T) {
	for _, row := range []struct {
		name  string
		ended bool
	}{{"the newest entry is the session's own end", true}, {"the log has lost the newest list", false}} {
		t.Run(row.name, func(t *testing.T) {
			h := startMailHub(t, lossSession)
			r := h.run(runsAs{})
			program := h.session(lossSession)
			first := program.signIn(ownTopic)
			h.fanoutReads(lossSession)
			if row.ended {
				program.ask(native.SessionListStatusEnded, native.SessionListRequest{End: h.lastEntry(lossSession).List.ListID})
				h.fanoutReads(lossSession)
			} else {
				log := h.backup(bus.Stream)
				newest := program.ask(native.SessionListStatusStored, follows(baseOf(first), otherTopic)).List
				h.restores(log, "")
				h.grows(newest.ListSeq)
				h.fanoutPassesAll()
			}
			h.fillsGaps(lossSession)
			full := h.value("session." + lossSession)
			lost := startOn(&native.SessionListBase{LogID: h.logName(), ListSeq: first.ListSeq, Write: newRequestID()})
			h.comes("the answer to say that the record is full", r, func() bool {
				got := program.call(lost)
				require.NotNil(t, got.Refusal, "%+v", got.Result)
				return got.Refusal.GapsFull
			})
			require.Equal(t, full, h.value("session."+lossSession))
			h.confirms(lossSession)
			if row.ended {
				none := program.insists(native.SessionListStatusNoList, lost, r)
				require.Len(t, h.gaps(lossSession), 1, "the loss is noted once there is room")
				program.insists(native.SessionListStatusStored, wholeAfter(none, lost.Base, ownTopic), r)
				return
			}
			changed := program.insists(native.SessionListStatusChanged, lost, r)
			require.NotNil(t, changed.Gap)
			require.Equal(t, []string{ownTopic, otherTopic}, changed.List.Topics)
			require.Len(t, h.gaps(lossSession), 1)
		})
	}
}

func theLogIsNewTwiceWithoutTheList(t *testing.T) {
	h := startMailHub(t, lossSession)
	h.grows(3)
	r := h.run(runsAs{})
	a, b := h.session(lossSession), h.session(lossSession)
	log, records := h.backup(bus.Stream), h.backup(recordsStream)
	base := baseOf(a.signIn(ownTopic))
	h.fanoutReads(lossSession)
	for _, now := range []string{"b", "c"} {
		h.restores(log, "log-"+now)
		h.restores(records, "records-"+now)
		h.fanoutReads(lossSession)
		h.compared()
		none := b.insists(native.SessionListStatusNoList, startOn(nil), r)
		b.insists(native.SessionListStatusStored, wholeAfter(none, nil, ownTopic), r)
		h.fanoutReads(lossSession)
	}
	changed := a.insists(native.SessionListStatusChanged, startOn(base), r)
	require.NotNil(t, changed.Gap, "the same topics are no proof that nothing was missed")
	require.Equal(t, []string{ownTopic}, changed.List.Topics)
	require.NotEmpty(t, h.gaps(lossSession))
}

func theOlderListAsksFirstAfterARecovery(t *testing.T) {
	h := startMailHub(t, lossSession)
	r := h.run(runsAs{})
	a, b := h.session(lossSession), h.session(lossSession)
	base := baseOf(a.signIn(ownTopic))
	h.fanoutReads(lossSession)
	newer := b.ask(native.SessionListStatusStored, follows(base, otherTopic)).List
	h.fanoutReads(lossSession)
	h.restores(h.backup(bus.Stream), "log-b")
	h.fanoutReads(lossSession)
	h.compared()
	changed := a.insists(native.SessionListStatusChanged, startOn(base), r)
	require.Equal(t, []string{ownTopic, otherTopic}, changed.List.Topics)
	require.Equal(t, newer.ListSeq, changed.List.ListSeq)
	require.Len(t, h.entries(lossSession), 2, "no list is undone")
	gaps := h.gaps(lossSession)
	require.Len(t, gaps, 1)
	require.False(t, gaps[0].OpenStart, "none of the lists counts as lost")
}

func theLogIsLostTwiceWithinTheHour(t *testing.T) {
	h := startMailHub(t, lossSession)
	r := h.run(runsAs{duties: true})
	program := h.session(lossSession)
	program.signIn(ownTopic)
	h.fanoutReads(lossSession)
	for _, identity := range []string{"log-b", "log-c"} {
		h.restores(h.backup(bus.Stream), identity)
		h.fanoutReads(lossSession)
		require.NoError(t, h.stored.PurgeStream(recordsStream, &natsgo.StreamPurgeRequest{Subject: recordsKey + "list." + lossSession}))
		began := r.clock.Now()
		program.rests(startOn(nil), r)
		require.Less(t, r.clock.Now().Sub(began), time.Minute, "a session without a copy is served again after %s", identity)
	}
}

func aLossIsToldOnceFanoutHasPassedIt(t *testing.T) {
	h := startMailHub(t, lossSession)
	r := h.run(runsAs{})
	program := h.session(lossSession)
	older := program.signIn(ownTopic)
	h.fanoutReads(lossSession)
	log := h.backup(bus.Stream)
	lost := program.ask(native.SessionListStatusStored, follows(baseOf(older), otherTopic)).List
	h.restores(log, "")
	require.Less(t, h.lastNumber(), lost.ListSeq)

	hearsNoLoss := func(when string) {
		t.Helper()
		got := program.insists(native.SessionListStatusChanged, startOn(nil), r)
		require.Equal(t, lost.SessionListBase, got.List.SessionListBase, when)
		require.Equal(t, []string{ownTopic, otherTopic}, got.List.Topics, when)
		require.Nil(t, got.Gap, when)
		require.False(t, program.comesToStand(r).Gaps, when)
		require.Empty(t, h.gaps(lossSession), when)
		require.Len(t, h.entries(lossSession), 1, when)
	}
	hearsNoLoss("the log ends below the lost number")
	h.grows(lost.ListSeq + 1)
	hearsNoLoss("the log has grown above the lost number, and fan-out has not passed it")

	h.fanoutPassesAll()
	require.True(t, program.comesToStand(r).Gaps, "fan-out has passed the lost number")
	entries := h.entries(lossSession)
	require.Len(t, entries, 2, "the list goes back once")
	require.Greater(t, entries[1].seq, lost.ListSeq+1)
	require.Equal(t, []string{ownTopic, otherTopic}, entries[1].List.Topics)
	h.fanoutReads(lossSession)
	again := program.insists(native.SessionListStatusChanged, startOn(nil), r)
	require.Equal(t, entries[1].seq, again.List.ListSeq)
	h.toldOnce(program, baseOf(again.List), r)
}

func theSameFollowComesFromAnotherProgram(t *testing.T) {
	stays := func(*mailHub, *mailSession, *native.SessionList) {}
	for _, row := range []struct {
		name   string
		then   func(h *mailHub, b *mailSession, list *native.SessionList)
		status string
		topics []string
	}{
		{"at exactly the lost number", stays, native.SessionListStatusChanged, []string{ownTopic, otherTopic}},
		{"and it ends the session", func(h *mailHub, b *mailSession, _ *native.SessionList) {
			b.ask(native.SessionListStatusEnded, native.SessionListRequest{End: h.lastEntry(lossSession).List.ListID})
			h.fanoutReads(lossSession)
		}, native.SessionListStatusNoList, nil},
		{"and it ends that topic", func(h *mailHub, b *mailSession, list *native.SessionList) {
			b.ask(native.SessionListStatusStored, leaves(baseOf(list), otherTopic))
			h.fanoutReads(lossSession)
		}, native.SessionListStatusChanged, []string{ownTopic}},
	} {
		t.Run("both stores lose a follow, another program makes the same one "+row.name, func(t *testing.T) {
			h := startMailHub(t, lossSession)
			r := h.run(runsAs{})
			a, b := h.session(lossSession), h.session(lossSession)
			older := baseOf(a.signIn(ownTopic))
			h.fanoutReads(lossSession)
			log, records := h.backup(bus.Stream), h.backup(recordsStream)
			lost := a.ask(native.SessionListStatusStored, follows(older, otherTopic)).List
			h.losesBoth(log, records)
			same := b.insists(native.SessionListStatusStored, follows(older, otherTopic), r).List
			require.Equal(t, lost.ListSeq, same.ListSeq)
			h.fanoutReads(lossSession)
			row.then(h, b, same)
			got := a.insists(row.status, startOn(baseOf(lost)), r)
			require.Len(t, h.gaps(lossSession), 1)
			if row.status == native.SessionListStatusChanged {
				require.NotNil(t, got.Gap, "the answer that gives the new number tells the gap")
				require.Equal(t, row.topics, got.List.Topics)
				return
			}
			whole := a.insists(native.SessionListStatusStored, wholeAfter(got, baseOf(lost), ownTopic, otherTopic), r)
			require.NotNil(t, whole.Gap)
		})
	}
}

func aSuspendedSessionGoesOnByItsOlderList(t *testing.T) {
	h := startMailHub(t, lossSession)
	h.suspends(lossSession)
	first := h.run(runsAs{})
	program := h.session(lossSession).with(suspendedScope())
	older := program.signIn(ownTopic)
	h.fanoutReads(lossSession)
	log, records := h.backup(bus.Stream), h.backup(recordsStream)
	lost := program.ask(native.SessionListStatusStored, follows(baseOf(older), otherTopic)).List
	h.fanoutReads(lossSession)
	require.NoError(t, first.stop(t))
	h.restores(log, "log-b")
	h.restores(records, "records-b")
	h.grows(lost.ListSeq)
	h.fanoutPassesAll()
	r := h.run(runsAs{duties: true})
	began := r.clock.Now()
	h.comes("the older list to stand above the lost number", r, func() bool { return h.lastEntry(lossSession).seq > lost.ListSeq })
	require.Less(t, r.clock.Now().Sub(began), 2*time.Minute)
	require.Equal(t, []string{ownTopic}, h.lastEntry(lossSession).List.Topics)
	require.Len(t, h.gaps(lossSession), 1)
	message := h.says("notifications.dispatch.issue.ALPHA.7")
	require.Contains(t, h.delivers(lossSession), message, "a fan-out that starts anew copies by it")
}

func aTopicClosesBeforeTheProgramAsks(t *testing.T) {
	h := startMailHub(t, lossSession)
	first := h.run(runsAs{})
	program := h.session(lossSession)
	older := program.signIn(ownTopic, otherTopic)
	h.fanoutReads(lossSession)
	log, records := h.backup(bus.Stream), h.backup(recordsStream)
	lost := program.ask(native.SessionListStatusStored, follows(baseOf(older), thirdTopic)).List
	h.fanoutReads(lossSession)
	require.NoError(t, first.stop(t))
	h.restores(log, "log-b")
	h.restores(records, "records-b")
	h.fanoutPassesAll()
	r := h.run(runsAs{mayFollow: []string{otherTopic, thirdTopic}, duties: true})
	h.comes("the service to write the list without the closed topic", r, func() bool {
		program.beats(native.HeartbeatMailRequest{})
		return !slices.Contains(h.lastEntry(lossSession).List.Topics, ownTopic)
	})
	require.Equal(t, []string{otherTopic}, h.lastEntry(lossSession).List.Topics)
	h.fanoutReads(lossSession)
	none := program.insists(native.SessionListStatusNoList, startOn(baseOf(lost)), r)
	stored := program.insists(native.SessionListStatusStored, wholeAfter(none, baseOf(lost), otherTopic, thirdTopic), r)
	require.Equal(t, []string{otherTopic, thirdTopic}, stored.List.Topics)
	require.Len(t, h.gaps(lossSession), 1)
}

func aReplicaStopsWithTheWholeListMarked(t *testing.T) {
	h := startMailHub(t, lossSession)
	first := h.run(runsAs{})
	program := h.session(lossSession)
	older := program.signIn(ownTopic)
	h.fanoutReads(lossSession)
	log, records := h.backup(bus.Stream), h.backup(recordsStream)
	lost := program.ask(native.SessionListStatusStored, follows(baseOf(older), otherTopic)).List
	h.fanoutReads(lossSession)
	require.NoError(t, first.stop(t))
	h.losesBoth(log, records)
	h.grows(lost.ListSeq)
	network := testnats.StartProxy(t, h.store.URLs()[0])
	stops := h.run(runsAs{url: network.URL()})
	none := program.insists(native.SessionListStatusNoList, startOn(baseOf(lost)), stops)
	whole := wholeAfter(none, baseOf(lost), ownTopic, otherTopic)
	held := network.Withhold(native.SessionListPrefix+lossSession, "")
	answer := program.sendsUntilHeld("the replica to stand still after it has marked the list", held, whole, stops)
	h.stopsBefore(held, stops, answer)
	r := h.run(runsAs{})
	r.clock.Advance(writerHas + time.Second)
	require.Equal(t, native.HeartbeatMailStateKnown, h.session(lossSession).comesToStand(r).State)
	h.fanoutReads(lossSession)
	changed := program.insists(native.SessionListStatusChanged, whole, r)
	require.NotNil(t, changed.Gap)
	require.Equal(t, []string{ownTopic, otherTopic}, changed.List.Topics)
	require.Len(t, h.gaps(lossSession), 1)
}

func theOlderListIsRenewedForFiveDays(t *testing.T) {
	h := startMailHub(t, lossSession)
	h.suspends(lossSession)
	first := h.run(runsAs{})
	program := h.session(lossSession).with(suspendedScope())
	older := program.signIn(ownTopic)
	h.fanoutReads(lossSession)
	log, records := h.backup(bus.Stream), h.backup(recordsStream)
	lost := program.ask(native.SessionListStatusStored, follows(baseOf(older), otherTopic)).List
	require.NoError(t, first.stop(t))
	h.losesBoth(log, records)
	r := h.run(runsAs{duties: true})
	h.renews(lossSession, r, 20)
	require.Greater(t, h.lastEntry(lossSession).seq, lost.ListSeq, "the older list stands above the lost number")
	require.Equal(t, []string{ownTopic}, h.lastEntry(lossSession).List.Topics)
	h.fanoutReads(lossSession)
	none := program.insists(native.SessionListStatusNoList, startOn(baseOf(lost)), r)
	gaps := h.gaps(lossSession)
	require.Len(t, gaps, 1)
	require.True(t, gaps[0].OpenStart)
	stored := program.insists(native.SessionListStatusStored, wholeAfter(none, baseOf(lost), ownTopic, otherTopic), r)
	require.Equal(t, []string{ownTopic, otherTopic}, stored.List.Topics)
	require.NotNil(t, stored.Gap)
}

func theTwoNewestListsAreLost(t *testing.T) {
	h := startMailHub(t, lossSession)
	r := h.run(runsAs{})
	a, b := h.session(lossSession), h.session(lossSession)
	older := a.signIn(ownTopic)
	h.fanoutReads(lossSession)
	log, records := h.backup(bus.Stream), h.backup(recordsStream)
	began := time.Now().UnixMilli()
	middle := a.ask(native.SessionListStatusStored, follows(baseOf(older), otherTopic)).List
	newest := a.ask(native.SessionListStatusStored, follows(baseOf(middle), thirdTopic)).List
	h.losesBoth(log, records)
	stands := b.insists(native.SessionListStatusStored, follows(baseOf(older), publicTopic), r).List
	require.Equal(t, middle.ListSeq, stands.ListSeq)
	h.fanoutReads(lossSession)
	h.grows(newest.ListSeq)
	none := a.insists(native.SessionListStatusNoList, startOn(baseOf(newest)), r)
	gaps := h.gaps(lossSession)
	require.Len(t, gaps, 1)
	require.Less(t, gaps[0].Since, began, "the time lies before the newest of the lost lists")
	require.NotNil(t, a.insists(native.SessionListStatusStored, wholeAfter(none, baseOf(newest), ownTopic, otherTopic, thirdTopic), r).Gap)
}
