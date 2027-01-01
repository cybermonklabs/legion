//go:build natslive

package catchup_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func (o *order) mailIsRestored() {
	o.t.Helper()
	o.restores(o.backup(native.MailboxStream), "mail-b")
	o.fanoutReads(orderSession)
}

func (o *order) confirmsAlone(gaps []native.SessionMailPageGap) {
	o.t.Helper()
	o.hasSaved(gaps, o.r)
	require.Zero(o.t, o.recordOf(orderSession).Place.Seq, "a receipt with gaps alone moves no place")
}

func (o *order) readsWithBox() *program {
	o.t.Helper()
	o.goesOn(runsAs{old: o.box})
	return o.program(o.r)
}

func TestTheOrdersOfMailThatTheLibraryKnows(t *testing.T) {
	t.Parallel()
	t.Run("a copy lost after a confirmed restore gap has a gap of its own", func(t *testing.T) {
		o := startOrder(t)
		o.signsIn(ownTopic)
		p := o.readsWithBox()
		o.mailIsRestored()
		restored := o.hearsOfGaps(o.r).Gaps
		require.Len(t, restored, 1)
		require.Equal(t, o.mailName(), restored[0].MailboxID)
		require.Zero(t, restored[0].LastLost)
		require.False(t, restored[0].OpenStart)
		o.confirmsAlone(restored)
		place := o.holds(orderSession)
		o.loses(orderSession, place.Seq)
		p.connects()
		page := p.reads()
		require.Empty(t, page.Copies)
		require.Equal(t, map[string]native.SessionPlace{orderSession: place}, page.Through)
		gap := o.oneGap(true)
		require.Equal(t, place.Seq, gap.LastLost)
		require.Equal(t, o.mailName(), gap.MailboxID)
		require.NotEqual(t, restored[0].GapID, gap.ID)
	})
	t.Run("a copy lost after a restore and before the next call is named in the gap of that call", func(t *testing.T) {
		o := startOrder(t)
		o.signsIn(ownTopic)
		p := o.readsWithBox()
		o.mailIsRestored()
		place := o.holds(orderSession)
		o.loses(orderSession, place.Seq)
		first, answered := p.asksOnce(0)
		require.True(t, answered)
		require.Len(t, first.Gaps, 1)
		require.NotZero(t, first.RetryAfterMs, "another server can still have the copy")
		restored := o.oneGap(false)
		require.Zero(t, restored.LastLost)
		p.pause = time.Minute
		page := p.reads()
		require.Empty(t, page.Copies)
		require.Equal(t, map[string]native.SessionPlace{orderSession: place}, page.Through)
		gaps := o.gaps(orderSession)
		require.Len(t, gaps, 2, "each call that finds a loss tells it")
		require.Equal(t, restored.ID, gaps[0].ID)
		require.Equal(t, place.Seq, gaps[1].LastLost)
		require.True(t, gaps[1].OpenStart)
		for _, gap := range gaps {
			require.Equal(t, o.mailName(), gap.MailboxID)
		}
		o.hasSaved(page.Gaps, o.r)
		require.Empty(t, o.hearsOfGaps(o.r).Gaps)
	})
	t.Run("open gaps keep distinct names when the newest two are joined", func(t *testing.T) {
		o := startOrder(t)
		o.signsIn(ownTopic)
		p := o.readsWithBox()
		planted := make([]stores.StoredGap, native.SessionMailPageMaxGaps-1)
		for i := range planted {
			planted[i] = stores.StoredGap{ID: newRequestID(), Kind: native.SessionMailGapKindLost, Session: orderSession, MailboxID: o.mailName(), Since: int64(i + 1), Noted: true}
		}
		kept := planted[len(planted)-1]
		text, err := stores.EncodeGaps(planted)
		require.NoError(t, err)
		o.changeRecord(orderSession, func(record *stores.Session) { record.Gaps = text })
		places := o.fills(orderSession, 3)
		names := func() map[string]bool {
			t.Helper()
			open := map[string]bool{}
			for _, gap := range o.gaps(orderSession) {
				open[gap.ID] = true
			}
			require.Len(t, open, len(o.gaps(orderSession)), "each open gap has a name of its own")
			return open
		}
		o.loses(orderSession, places[0].Seq)
		p.reads()
		full := o.gaps(orderSession)
		require.Len(t, full, native.SessionMailPageMaxGaps)
		newest := full[len(full)-1]
		require.Equal(t, places[0].Seq, newest.LastLost)
		o.loses(orderSession, places[1].Seq)
		p.connects()
		p.reads()
		joined := names()
		require.Len(t, joined, native.SessionMailPageMaxGaps)
		require.NotContains(t, joined, newest.ID, "the joined gap has a new name")
		require.Contains(t, joined, kept.ID)
		named := func(id string) []native.SessionMailPageGap {
			return []native.SessionMailPageGap{{Session: orderSession, GapID: id}}
		}
		o.confirmsAlone(named(newest.ID))
		require.Equal(t, joined, names(), "a name from before the joining ends nothing")
		o.confirmsAlone(named(kept.ID))
		require.Len(t, names(), native.SessionMailPageMaxGaps-1)
	})
	t.Run("a recovery that cannot write its gap keeps the proof that the record is missing", func(t *testing.T) {
		o := startOrder(t)
		records := o.backup(recordsStream)
		o.signsIn(ownTopic)
		require.NoError(t, o.r.stop(t))
		network := testnats.StartProxy(t, o.store.URLs()[0])
		o.restores(records, "records-b")
		noGaps := network.Withhold(recordsKey+"session."+orderSession, "")
		o.r = o.run(runsAs{url: network.URL(), duties: true})
		o.r.ticksWhile(t, func() {
			testwait.Until(t, "the gap to be on its way into the record", func() (struct{}, bool) {
				mail := o.beats(native.HeartbeatMailRequest{})
				require.Equal(t, native.HeartbeatMailStateUnknown, mail.State)
				require.NotZero(t, mail.RetryAfterMs)
				return struct{}{}, noGaps.Requests() != 0
			})
		})
		noGaps.Drop()
		var mail native.HeartbeatMail
		o.r.ticksWhile(t, func() { mail = o.comesToStand() })
		require.True(t, mail.Gaps)
		require.True(t, mail.ReplacesWanted)
		require.Zero(t, o.oneGap(true).LastLost)
	})
	t.Run("a hidden later-kind copy has no live body, but its reduced name still comes on the page", func(t *testing.T) {
		o := startOrder(t)
		o.signsIn(ownTopic)
		p := o.program(o.r)
		place := o.keeps(orderSession, posted{project: "OTHER", payload: secret, edit: func(message *natsgo.Msg) { message.Header.Set(native.HeaderKind, "a_later_kind") }})
		page := p.reads()
		require.Len(t, page.Copies, 1)
		require.Equal(t, "a_later_kind", page.Copies[0].Kind)
		require.Equal(t, strings.Repeat("a", 64), page.Copies[0].MessageID)
		require.Empty(t, page.Copies[0].Body)
		p.requireNoSecret(page)
		require.Equal(t, map[string]native.SessionPlace{orderSession: place}, page.Through)
	})
	t.Run("a gap entry without a log number keeps the log id of the number that it inherits", func(t *testing.T) {
		o := startOrder(t)
		o.signsIn(ownTopic)
		place := o.holds(orderSession)
		o.restores(o.backup(bus.Stream), "log-b")
		o.fanoutReads(orderSession)
		o.compared()
		o.comesToStand(o.r)
		require.NotEqual(t, place.LogID, o.logName())
		seq := o.fanoutTellsAGap(orderSession, native.FanoutGap{Reason: native.FanoutGapStoodStill, Since: uint64(time.Now().Add(-time.Hour).UnixMilli())}, 0)
		page := o.program(o.r).reads()
		require.Equal(t, map[string]native.SessionPlace{orderSession: {Seq: seq, LogID: place.LogID, LogSeq: place.LogSeq}}, page.Through)
	})
	t.Run("a change that names more than 64,000 bytes of topics in one field is refused whatever becomes of them", func(t *testing.T) {
		const limit = 64_000
		o := startOrder(t)
		base := o.signsIn(ownTopic)
		o.goesOnBy(ownTopic)
		names := make([]string, 70)
		for i := range names {
			names[i] = fmt.Sprintf("notifications.dispatch.issue.BETA.%d-%s", i, strings.Repeat("x", 1000))
		}
		some := names[:40]
		require.Greater(t, len(strings.Join(names, "")), limit)
		require.Less(t, len(strings.Join(some, `","`))+4, limit)
		copied := o.value("list." + orderSession)
		got := o.call(follows(&base.SessionListBase, names...))
		require.Nil(t, got.Result)
		require.Equal(t, &native.SessionCallRefusal{Code: native.SessionCallRefusalListTooLarge}, got.Refusal)
		require.Equal(t, copied, o.value("list."+orderSession))
		three := follows(&base.SessionListBase, some...)
		three.Remove, three.Saved = some, some
		stored := o.ask(native.SessionListStatusStored, three)
		require.Equal(t, []string{ownTopic}, stored.List.Topics)
		require.Greater(t, stored.List.ListSeq, base.ListSeq)
		require.Len(t, stored.Refused, len(some))
	})
	t.Run("every list that is written says what its own topics leave out", func(t *testing.T) {
		const others = "notifications.dispatch.issue.BETA.>"
		o := startOrder(t)
		first := o.signsIn(others)
		require.Equal(t, []native.SessionTopicGap{{Topic: others, What: []string{"no_project"}}}, first.LeavesOut)
		o.private("BETA")
		o.r.knowsList(t, visible.ListWhole, "BETA")
		require.Equal(t, map[string][]string{native.SessionTopicReasonPrivateProject: {others}}, o.comesToStand(o.r).TakenOff)
		last := o.ask(native.SessionListStatusChanged, startOn(nil)).List
		require.Empty(t, last.Topics)
		require.Empty(t, last.LeavesOut)
	})
	t.Run("a topic that is refused again is not followed", func(t *testing.T) {
		o := startOrder(t)
		base := o.signsIn(ownTopic, otherTopic)
		o.goesOnBy(ownTopic)
		stored := o.insists(native.SessionListStatusStored, follows(&base.SessionListBase, otherTopic), o.r)
		require.Equal(t, []string{ownTopic}, stored.List.Topics)
		require.Equal(t, []native.SessionTopicRefusal{{Topic: otherTopic, Reason: native.SessionTopicReasonNoRight}}, stored.Refused)
	})
	t.Run("a stored origin and publisher reach the session in a page", func(t *testing.T) {
		o := startOrder(t)
		o.signsIn(ownTopic)
		origin := "notifications.legion.alpha.input.v1." + orderSession + ".instruction"
		o.keeps(orderSession, posted{subject: origin, publisher: native.CopyPublisherLegionDaemon})
		page := o.program(o.r).reads()
		require.Len(t, page.Copies, 1)
		require.Equal(t, origin, page.Copies[0].OriginSubject)
		require.Equal(t, native.CopyPublisherLegionDaemon, page.Copies[0].Publisher)
	})
	t.Run("a copy found between two losses gets no second gap", func(t *testing.T) {
		o := startOrder(t)
		o.signsIn(ownTopic)
		p := o.readsWithBox()
		place := o.holds(orderSession)
		stood := o.backup(native.MailboxStream)
		o.loses(orderSession, place.Seq)
		p.reads()
		require.Equal(t, place.Seq, o.oneGap(true).LastLost)
		o.confirmsAlone(o.hearsOfGaps(o.r).Gaps)
		require.Empty(t, o.gaps(orderSession))
		o.finds(stood, orderSession, place.Seq)
		p.connects()
		p.reads()
		require.Equal(t, []uint64{place.Seq}, p.got[orderSession])
		o.loses(orderSession, place.Seq)
		p.connects()
		page := p.reads()
		require.Equal(t, map[string]native.SessionPlace{orderSession: place}, page.Through)
		require.Empty(t, o.gaps(orderSession), "its number has been told already")
	})
	t.Run("an implausible start base notes one lost gap before answering changed", func(t *testing.T) {
		o := startOrder(t)
		list := o.signsIn(ownTopic)
		far := startOn(&native.SessionListBase{LogID: o.logName(), ListSeq: o.lastNumber() + 1_000_001, Write: newRequestID()})
		says := func() {
			t.Helper()
			got := o.ask(native.SessionListStatusChanged, far)
			require.Equal(t, list.SessionListBase, got.List.SessionListBase)
			require.Nil(t, got.Gap)
		}
		says()
		first := o.oneGap(true)
		says()
		require.Equal(t, first, o.oneGap(true), "the repeated start notes no second loss")
		o.hasSaved(o.hearsOfGaps(o.r).Gaps, o.r)
		require.Empty(t, o.gaps(orderSession))
		o.r.clock.Advance(time.Second)
		says()
		later := o.oneGap(true)
		require.NotEqual(t, first.ID, later.ID)
		require.Greater(t, later.Since, first.Since)
	})
	t.Run("noting another gap cannot restate a session after its records were lost", func(t *testing.T) {
		o := startOrder(t)
		records := o.backup(recordsStream)
		base := o.signsIn(ownTopic)
		o.restores(records, "records-b")
		place := o.holds(orderSession)
		o.loses(orderSession, place.Seq)
		o.goesOn(runsAs{old: o.box, duties: true})
		o.program(o.r).reads()
		mail := o.comesToStand(o.r)
		require.True(t, mail.Gaps)
		require.True(t, mail.ReplacesWanted)
		names := startOn(&base.SessionListBase)
		names.Replaces = []string{}
		stored := o.insists(native.SessionListStatusStored, names, o.r)
		require.Equal(t, []string{ownTopic}, stored.List.Topics)
		o.fanoutReads(orderSession)
		require.False(t, o.comesToStand(o.r).ReplacesWanted)
	})
}
