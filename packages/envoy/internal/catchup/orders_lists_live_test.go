//go:build natslive

package catchup_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const orderSession = "ses_a"

type order struct {
	*mailHub
	*mailSession
	t *testing.T
	r *replica
}

func startOrder(t *testing.T) *order {
	t.Helper()
	h := startMailHub(t, orderSession)
	return &order{mailHub: h, mailSession: h.session(orderSession), t: t, r: h.run(runsAs{})}
}

func (o *order) signsIn(topics ...string) *native.SessionList {
	o.t.Helper()
	list := o.signIn(topics...)
	o.fanoutReads(orderSession)
	return list
}

func (o *order) changes(request native.SessionListRequest) *native.SessionList {
	o.t.Helper()
	list := o.ask(native.SessionListStatusStored, request).List
	o.fanoutReads(orderSession)
	return list
}

func (o *order) goesOn(with runsAs) {
	o.t.Helper()
	require.NoError(o.t, o.r.stop(o.t))
	o.r = o.run(with)
}

func (o *order) goesOnBy(topics ...string) {
	o.t.Helper()
	o.goesOn(runsAs{mayFollow: topics})
}

func (o *order) oneGap(openStart bool) stores.StoredGap {
	o.t.Helper()
	gaps := o.gaps(orderSession)
	require.Len(o.t, gaps, 1)
	require.Equal(o.t, openStart, gaps[0].OpenStart)
	return gaps[0]
}

func lostThird(t *testing.T) (o *order, base, whole native.SessionListRequest) {
	t.Helper()
	o = startOrder(t)
	first := o.signsIn(ownTopic)
	log := o.backup(bus.Stream)
	second := o.changes(follows(&first.SessionListBase, otherTopic))
	records := o.backup(recordsStream)
	third := o.changes(follows(&second.SessionListBase, thirdTopic))
	require.EqualValues(t, 3, third.ListSeq)
	o.restores(log, "")
	o.restores(records, "")
	whole = wholeAfter(native.SessionListResult{}, &third.SessionListBase, ownTopic, otherTopic, thirdTopic)
	return o, startOn(&third.SessionListBase), whole
}

func answering(none native.SessionListResult, whole native.SessionListRequest) native.SessionListRequest {
	whole.LastWrite, whole.CameBy = none.LastWrite, none.CameBy
	return whole
}

func TestTheOrdersOfListsThatTheLibraryKnows(t *testing.T) {
	t.Parallel()
	two := []string{ownTopic, otherTopic}
	t.Run("a repair above a lost base does not turn that loss into a changed list", func(t *testing.T) {
		o, base, whole := lostThird(t)
		o.grows(3)
		none := o.insists(native.SessionListStatusNoList, base)
		told := o.oneGap(true)
		require.EqualValues(t, 3, o.lastNumber())
		whole = answering(none, whole)
		changed := o.insists(native.SessionListStatusChanged, whole, o.r)
		require.LessOrEqual(t, o.oneGap(true).Since, told.Since)
		require.EqualValues(t, 4, changed.List.ListSeq)
		require.Equal(t, two, changed.List.Topics)
		require.NotNil(t, changed.Gap)
		require.Equal(t, two, o.lastEntry(orderSession).List.Topics)
		o.oneGap(true)
	})
	t.Run("a base that names a lost list holds every repair write until the log has reached it", func(t *testing.T) {
		o, base, _ := lostThird(t)
		o.goesOn(runsAs{duties: true})
		o.r.keepsItsLogins(t)
		o.grows(2)
		base.Start, base.PathChange = false, nil
		o.insists(native.SessionListStatusNoList, base)
		o.oneGap(true)
		for _, passes := range []time.Duration{time.Minute, time.Second} {
			o.r.clock.Advance(passes)
			mail := o.comesToStand()
			require.EqualValues(t, 2, *mail.ListSeq)
			require.False(t, mail.ListRead)
			o.oneGap(true)
		}
		require.EqualValues(t, 2, o.lastNumber())
		o.grows(3)
		o.r.clock.Advance(5 * time.Minute)
		testwait.Eventually(t, "the next pass of the renewal to write the older list above the lost number", func() bool { return o.lastEntry(orderSession).seq == 4 })
		require.EqualValues(t, 4, *o.comesToStand().ListSeq)
		o.fanoutReads(orderSession)
		require.True(t, o.comesToStand().ListRead)
		o.oneGap(true)
	})
	t.Run("a base that met a short log holds a heartbeat's repair until that log reaches it", func(t *testing.T) {
		o, base, whole := lostThird(t)
		o.grows(2)
		whole = answering(o.insists(native.SessionListStatusNoList, base), whole)
		o.r.clock.Advance(time.Second)
		mail := o.stands()
		require.EqualValues(t, 2, *mail.ListSeq)
		require.False(t, mail.ListRead)
		require.True(t, mail.Gaps)
		o.waits(whole)
		o.oneGap(true)
		require.EqualValues(t, 2, o.lastNumber())
		o.grows(3)
		require.EqualValues(t, 2, *o.stands().ListSeq)
		require.EqualValues(t, 3, o.lastNumber(), "the whole list is still awaited")
		changed := o.insists(native.SessionListStatusChanged, whole, o.r)
		require.EqualValues(t, 4, changed.List.ListSeq)
		require.Equal(t, two, changed.List.Topics)
		o.oneGap(true)
	})
	t.Run("a list that the log lacks goes back in by itself once the whole one has not come within a minute", func(t *testing.T) {
		o, base, _ := lostThird(t)
		log := o.backup(bus.Stream)
		o.grows(3)
		o.insists(native.SessionListStatusNoList, base)
		o.r.clock.Advance(50 * time.Second)
		mail := o.stands()
		require.EqualValues(t, 2, *mail.ListSeq)
		require.False(t, mail.ListRead)
		require.EqualValues(t, 3, o.lastNumber())
		o.r.clock.Advance(11 * time.Second)
		testwait.Eventually(t, "the older list to go back", func() bool { return o.lastEntry(orderSession).seq == 4 })
		require.EqualValues(t, 4, *o.comesToStand(o.r).ListSeq)
		o.fanoutReads(orderSession)
		require.True(t, o.stands().ListRead)
		require.NotNil(t, o.insists(native.SessionListStatusChanged, base, o.r).Gap)

		o.restores(log, "")
		o.grows(6)
		o.insists(native.SessionListStatusNoList, startOn(&native.SessionListBase{LogID: o.logName(), ListSeq: 6, Write: newRequestID()}), o.r)
		require.EqualValues(t, 6, o.lastNumber())
	})
	t.Run("a closed topic is taken off only on a list that the log holds", func(t *testing.T) {
		o, base, _ := lostThird(t)
		o.grows(3)
		o.insists(native.SessionListStatusNoList, base)
		o.goesOnBy(otherTopic, thirdTopic)
		o.r.clock.Advance(time.Minute + time.Second)
		mail := o.comesToStand(o.r)
		require.EqualValues(t, 5, *mail.ListSeq)
		require.Equal(t, map[string][]string{native.SessionTopicReasonNoRight: {ownTopic}}, mail.TakenOff)
		entries := o.entries(orderSession)
		back := entries[len(entries)-2]
		require.EqualValues(t, 4, back.seq)
		require.Equal(t, two, back.List.Topics)
	})
	t.Run("an own end is written only on a list that the log holds", func(t *testing.T) {
		o, base, _ := lostThird(t)
		o.grows(3)
		o.insists(native.SessionListStatusNoList, base)
		require.NoError(t, o.r.stop(t))
		network := testnats.StartProxy(t, o.store.URLs()[0])
		o.r = o.run(runsAs{url: network.URL()})
		noGaps := network.Withhold(recordsKey+"session."+orderSession, "")
		stands, err := listentry.DecodeList(o.copyOf(orderSession).Newest.List)
		require.NoError(t, err)
		ends := native.SessionListRequest{End: stands.ListID}
		o.waits(ends)
		require.EqualValues(t, 3, o.lastNumber())
		noGaps.Drop()
		o.insists(native.SessionListStatusEnded, ends, o.r)
		entries := o.entries(orderSession)
		require.Len(t, entries, 3)
		require.EqualValues(t, 4, entries[1].seq)
		require.Equal(t, two, entries[1].List.Topics)
		require.Equal(t, "session", entries[2].List.Ended)
	})
	t.Run("the number of a list that both stores lost holds every later write above it", func(t *testing.T) {
		o := startOrder(t)
		first := o.signsIn(ownTopic)
		log, records := o.backup(bus.Stream), o.backup(recordsStream)
		lost := o.changes(follows(&first.SessionListBase, otherTopic))
		o.restores(log, "")
		o.restores(records, "")
		o.grows(2)
		none := o.insists(native.SessionListStatusNoList, startOn(&lost.SessionListBase))
		o.restores(log, "")
		o.goesOnBy(otherTopic, thirdTopic)
		require.Equal(t, native.HeartbeatMailStateUnknown, o.beats(native.HeartbeatMailRequest{}).State, "a topic is closed, and no list goes in yet")
		require.EqualValues(t, 1, o.lastNumber())
		o.grows(2)
		require.EqualValues(t, 3, *o.comesToStand(o.r).ListSeq)
		changed := o.insists(native.SessionListStatusChanged, wholeAfter(none, &lost.SessionListBase, otherTopic), o.r)
		require.EqualValues(t, 3, changed.List.ListSeq)
		require.Empty(t, changed.List.Topics)
		require.Equal(t, map[string][]string{native.SessionTopicReasonNoRight: {ownTopic}}, changed.List.TakenOff)
		require.NotNil(t, changed.Gap)
	})
	t.Run("a topic that the service took off is told through a restore of both stores", func(t *testing.T) {
		o := startOrder(t)
		base := o.signsIn(otherTopic)
		o.changes(native.SessionListRequest{Start: true, Base: &base.SessionListBase, PathChange: new(uint64(0)), Add: []string{ownTopic}})
		o.goesOnBy(otherTopic, thirdTopic)
		takenOff := map[string][]string{native.SessionTopicReasonNoRight: {ownTopic}}
		require.Equal(t, takenOff, o.stands().TakenOff, "the program does not get this answer")
		o.fanoutReads(orderSession)
		o.restores(o.backup(bus.Stream), "log-b")
		o.restores(o.backup(recordsStream), "records-b")
		o.fanoutReads(orderSession)
		o.compared()
		changed := o.insists(native.SessionListStatusChanged, startOn(&base.SessionListBase), o.r)
		require.Equal(t, o.logName(), changed.List.LogID)
		require.Equal(t, []string{otherTopic}, changed.List.Topics)
		require.Equal(t, takenOff, changed.List.TakenOff)
		whole := wholeAfter(native.SessionListResult{LastWrite: o.lastEntry(orderSession).Write}, &base.SessionListBase, otherTopic)
		require.Equal(t, changed.List, o.insists(native.SessionListStatusChanged, whole, o.r).List)
		saved := follows(&changed.List.SessionListBase)
		saved.Saved = []string{ownTopic}
		require.Empty(t, o.insists(native.SessionListStatusStored, saved, o.r).List.TakenOff)
	})
	t.Run("after a loss of the records alone the newer list of the log stands before any call", func(t *testing.T) {
		o := startOrder(t)
		first := o.signsIn(ownTopic)
		records := o.backup(recordsStream)
		wide := fullScope
		wide.Projects = []string{"ALPHA", "OTHER"}
		wider := o.mailSession.with(wide)
		second := wider.ask(native.SessionListStatusStored, startOn(&first.SessionListBase)).List
		o.fanoutReads(orderSession)
		o.restores(records, "")
		mail := o.comesToStand(o.r)
		require.Equal(t, second.ListSeq, *mail.ListSeq)
		require.Equal(t, second.Write, mail.ListWrite)
		require.True(t, mail.ListRead)
		require.Len(t, o.entries(orderSession), 2)
		require.Equal(t, wider.context, o.lastEntry(orderSession).List.ContextID, "fan-out copies by the wider rights")
	})
	t.Run("a log restored to before the list, under a new id, gets the finished copy written back", func(t *testing.T) {
		o := startOrder(t)
		first := o.signsIn(ownTopic)
		log := o.backup(bus.Stream)
		o.changes(follows(&first.SessionListBase, otherTopic))
		o.restores(log, "log-b")
		o.fanoutReads(orderSession)
		o.compared()
		mail := o.comesToStand(o.r)
		require.Equal(t, o.logName(), mail.LogID)
		require.EqualValues(t, 2, *mail.ListSeq)
		last := o.lastEntry(orderSession)
		require.EqualValues(t, 2, last.seq)
		require.Equal(t, two, last.List.Topics)
		o.oneGap(false)
	})
	t.Run("both stores from before the session's record still ask for the whole list", func(t *testing.T) {
		o := startOrder(t)
		records := o.backup(recordsStream)
		first := o.signsIn(ownTopic)
		log := o.backup(bus.Stream)
		o.changes(follows(&first.SessionListBase, otherTopic))
		o.restores(log, "log-b")
		o.restores(records, "records-b")
		o.fanoutReads(orderSession)
		o.goesOn(runsAs{duties: true})
		o.insists(native.SessionListStatusNoList, startOn(nil), o.r)
		require.Zero(t, o.oneGap(true).LastLost)
		require.Equal(t, []string{ownTopic}, o.lastEntry(orderSession).List.Topics, "fan-out goes on by the restored list")
	})
	t.Run("at the same running number the finished copy of the records counts, not the entry in the log", func(t *testing.T) {
		o := startOrder(t)
		first := o.signsIn(ownTopic)
		log, before := o.backup(bus.Stream), o.backup(recordsStream)
		o.changes(follows(&first.SessionListBase, otherTopic))
		after := o.backup(recordsStream)
		o.restores(log, "")
		o.restores(before, "")
		require.NoError(t, o.r.stop(t))
		o.anew(fanoutStream, "fanout-b")
		o.fanoutReads(orderSession)
		o.r = o.run(runsAs{})
		o.insists(native.SessionListStatusStored, follows(&first.SessionListBase, thirdTopic), o.r)
		o.fanoutReads(orderSession)
		o.restores(after, "")
		o.comesToStand(o.r)
		require.Equal(t, two, o.lastEntry(orderSession).List.Topics)
	})
	t.Run("a log restored with the same entry adopts its new identity without another write", func(t *testing.T) {
		o := startOrder(t)
		o.signsIn(ownTopic)
		o.restores(o.backup(bus.Stream), "log-b")
		o.fanoutReads(orderSession)
		o.compared()
		mail := o.comesToStand(o.r)
		require.Equal(t, o.logName(), mail.LogID)
		require.EqualValues(t, 1, *mail.ListSeq)
		changed := o.ask(native.SessionListStatusChanged, startOn(nil))
		require.Equal(t, o.logName(), changed.List.LogID)
		require.EqualValues(t, 1, changed.List.ListSeq)
		require.Equal(t, []string{ownTopic}, changed.List.Topics)
		require.EqualValues(t, 2, o.ask(native.SessionListStatusStored, startOn(&changed.List.SessionListBase)).List.ListSeq)
		o.oneGap(false)
	})
}
