//go:build natslive

package catchup_test

import (
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	pastTheMail   = 73 * time.Hour
	waitsForOther = 10 * time.Minute
	betweenCalls  = 4 * time.Minute
)

func startLoss(t *testing.T, copies int) (h *mailHub, s *mailSession, places []native.SessionPlace) {
	t.Helper()
	h = startMailHub(t, lossSession)
	first := h.run(runsAs{})
	s = h.session(lossSession)
	s.signIn(ownTopic)
	h.fanoutReads(lossSession)
	if copies != 0 {
		places = h.fills(lossSession, copies)
	}
	require.NoError(t, first.stop(t))
	return h, s, places
}

func TestEachLossOfMailIsToldOnce(t *testing.T) {
	t.Parallel()
	t.Run("a copy that is damaged on every server", aCopyThatIsDamagedOnEveryServer)
	t.Run("a copy is gone though the store is young", aCopyIsGoneThoughTheStoreIsYoung)
	t.Run("a server without files leads the mailboxes for a moment", aServerWithoutFilesLeadsTheMailboxes)
	t.Run("copies end unread", copiesEndUnread)
	t.Run("one call finds a new store and copies that have ended", oneCallFindsANewStoreAndEndedCopies)
	t.Run("a project is taken away and given back", aProjectIsTakenAwayAndGivenBack)
	t.Run("a copy is lost right behind a gap of fan-out", aCopyIsLostRightBehindAGapOfFanout)
	t.Run("the gap of new records tells what fan-out had written, and no later loss", theGapOfNewRecordsTellsWhatFanoutHadWritten)
	t.Run("a copy ends after the gap behind it was confirmed", aCopyEndsAfterTheGapBehindItWasConfirmed)
	t.Run("copies end after the gap of a lost one behind them was confirmed", copiesEndAfterTheGapBehindThemWasConfirmed)
	t.Run("a full record meets a loss that only mail finds", aFullRecordMeetsALossThatOnlyMailFinds)
	t.Run("the mailboxes come back from below the place", theMailboxesComeBackFromBelowThePlace)
	t.Run("the records come back from below the place", theRecordsComeBackFromBelowThePlace)
}

func (p *program) hearsOnceOf(lost uint64) stores.StoredGap {
	t := p.h.t
	t.Helper()
	p.pause = betweenCalls
	p.connects()
	p.reads()
	gaps := p.h.gaps(p.id)
	at := slices.IndexFunc(gaps, func(gap stores.StoredGap) bool { return gap.LastLost == lost })
	require.GreaterOrEqual(t, at, 0, "no gap names %d: %+v", lost, gaps)
	require.Contains(t, p.told, gaps[at].ID, "a page has named the gap")
	got := p.got[p.id]
	p.hasSaved(p.hearsOfGaps(p.replicas...).Gaps, p.replicas...)
	p.connects()
	p.reads()
	require.Empty(t, p.h.gaps(p.id), "the loss is told once")
	require.Equal(t, got, p.got[p.id], "a gap takes no copy away")
	return gaps[at]
}

func (h *mailHub) damagesEverywhere(session string, seq, last uint64) {
	h.t.Helper()
	stored, err := h.stored.GetMsg(native.MailboxStream, seq)
	require.NoError(h.t, err)
	for _, server := range h.store.Servers {
		h.store.AwaitStreamStored(h.t, "$G", native.MailboxStream, len(h.store.Servers), last)
		server.FlipStored(h.t, native.MailboxStream, stored.Data)
		h.store.AwaitReady(h.t)
	}
	h.store.AwaitStreamStored(h.t, "$G", native.MailboxStream, len(h.store.Servers), last)
	h.members[0] = testnats.Connect(h.t, h.store.URLs()[0])
	h.staysOn(0)
	h.marksLost(session, seq)
}

func aCopyThatIsDamagedOnEveryServer(t *testing.T) {
	h, s, places := startLoss(t, 4)
	h.damagesEverywhere(lossSession, places[1].Seq, places[3].Seq)
	s = h.session(lossSession)
	r := h.run(runsAs{old: h.box})
	p := s.program(r)
	began := r.clock.Now()
	gap := p.hearsOnceOf(places[1].Seq)
	require.GreaterOrEqual(t, r.clock.Now().Sub(began), waitsForOther, "another server can still have the copy")
	require.Equal(t, seqsOf([]native.SessionPlace{places[0], places[2], places[3]}), p.got[lossSession], "the later mail goes on")
	require.False(t, gap.OpenStart)
	require.NotZero(t, r.metric(t, `envoy_catchup_cases_total{case="server_not_asked"}`))
	require.NotZero(t, r.metric(t, `envoy_catchup_cases_total{case="copy_damaged"}`))
}

func aCopyIsGoneThoughTheStoreIsYoung(t *testing.T) {
	h, s, places := startLoss(t, 3)
	h.endsMailUpTo(places[0].Seq)
	r := h.run(runsAs{old: h.box})
	p := s.program(r)
	began := r.clock.Now()
	require.True(t, p.hearsOnceOf(places[0].Seq).OpenStart)
	require.GreaterOrEqual(t, r.clock.Now().Sub(began), waitsForOther, "nothing shows how old it was")
	require.Equal(t, seqsOf(places[1:]), p.got[lossSession])
}

func aServerWithoutFilesLeadsTheMailboxes(t *testing.T) {
	h := startMailHubWith(t, storeWithOtherLeader(), nil, lossSession)
	h.box.saysNothing(true)
	leads := new(atomic.Bool)
	url := h.startOtherLeader(native.MailboxStream, leads, func(read, _ string, answer []byte) []byte {
		if strings.HasPrefix(read, valueRead) {
			return []byte(`{"error":{"code":404,"err_code":10037,"description":"no message found"}}`)
		}
		return changedAnswer(t, answer, func(said map[string]any) {
			said["state"] = map[string]any{"messages": 0, "bytes": 0, "first_seq": 0, "last_seq": 0, "first_ts": time.Time{}, "last_ts": time.Time{}, "consumer_count": 0}
		})
	})
	r := h.run(runsAs{url: url, old: h.box})
	s := h.session(lossSession)
	s.signIn(ownTopic)
	h.fanoutReads(lossSession)
	places := h.fills(lossSession, 4)
	p := s.program(r)
	p.reads()
	s.confirms(native.SessionReceiptRequest{Places: map[string]native.SessionPlace{lossSession: places[1]}})
	hearsOfNothing := func() {
		t.Helper()
		for range 2 {
			p.connects()
			page, answered := p.asksOnce(0)
			if answered {
				require.Empty(t, page.Copies)
				require.NotZero(t, page.RetryAfterMs, "a leader without files does not say that nothing waits")
				p.waitsFor(page.RetryAfterMs)
			}
			require.Empty(t, page.Gaps)
			require.Empty(t, h.gaps(lossSession))
		}
	}

	leads.Store(true)
	hearsOfNothing()
	require.NoError(t, r.stop(t))
	r = h.run(runsAs{url: url, old: h.box})
	p.replicas = []*replica{r}
	hearsOfNothing()

	leads.Store(false)
	p.connects()
	p.reads()
	require.Equal(t, seqsOf(places[2:]), p.got[lossSession])
	require.Empty(t, p.told)
	require.Empty(t, h.gaps(lossSession))
	require.False(t, s.stands().Gaps)
}

func copiesEndUnread(t *testing.T) {
	for name, stand := range map[string]int{"all of them": 0, "all but the newest": 1} {
		t.Run(name, func(t *testing.T) {
			h, s, places := startLoss(t, 3)
			r := h.run(runsAs{old: h.box})
			s.confirms(s.upTo(places[0]))
			require.NoError(t, r.stop(t))
			last := places[2-stand]
			h.endsMailUpTo(last.Seq)
			p := s.program(h.run(runsAs{old: h.box, ahead: 5 * 24 * time.Hour}))
			require.True(t, p.hearsOnceOf(last.Seq).OpenStart, "the host knows better since when")
			require.Equal(t, seqsOf(places[3-stand:]), p.got[lossSession])
		})
	}
}

func oneCallFindsANewStoreAndEndedCopies(t *testing.T) {
	h, s, places := startLoss(t, 4)
	h.restores(h.backup(native.MailboxStream), "mail-b")
	h.fanoutReads(lossSession)
	h.endsMailUpTo(places[1].Seq)
	p := s.program(h.run(runsAs{old: h.box, ahead: pastTheMail}))
	page, answered := p.asksOnce(0)
	require.True(t, answered)
	require.Len(t, page.Gaps, 1, "what one call finds at once for one mailbox is one gap")
	require.Equal(t, places[1].Seq, h.gaps(lossSession)[0].LastLost)
	require.True(t, page.Gaps[0].OpenStart)
}

func aProjectIsTakenAwayAndGivenBack(t *testing.T) {
	h, s, _ := startLoss(t, 0)
	r := h.run(runsAs{old: h.box})
	wide := fullScope
	wide.Projects = []string{"ALPHA", "BETA"}
	hidden, shown := h.keeps(lossSession, issueEvent("BETA", `{"title":"`+secret+`"}`)), h.holds(lossSession)
	p := s.program(r)
	p.hides(hidden.Seq)
	p.reads()
	require.Equal(t, shown, p.handles()[lossSession])
	entry := h.lastEntry(lossSession)
	given := s.with(wide)
	given.insists(native.SessionListStatusStored, startOn(&native.SessionListBase{LogID: h.logName(), ListSeq: entry.seq, Write: entry.Write}), r)
	h.fanoutReads(lossSession)
	page := given.program(r).reads()
	require.Empty(t, page.Copies)
	require.Empty(t, page.Gaps)
	require.Empty(t, h.gaps(lossSession), "nothing was lost")
}

func aCopyIsLostRightBehindAGapOfFanout(t *testing.T) {
	h, s, _ := startLoss(t, 1)
	told := h.fanoutTellsAGap(lossSession, native.FanoutGap{Reason: native.FanoutGapStoodStill, Since: uint64(time.Now().Add(-time.Hour).UnixMilli())}, 0)
	lost := h.holds(lossSession)
	h.holds(lossSession)
	stored, err := h.stored.GetMsg(native.MailboxStream, told)
	require.NoError(t, err)
	h.loses(lossSession, lost.Seq)
	gap := s.program(h.run(runsAs{old: h.box})).hearsOnceOf(lost.Seq)
	require.Equal(t, stored.Time.UnixMilli(), gap.Since, "since the entry before it")
	require.False(t, gap.OpenStart)
}

func theGapOfNewRecordsTellsWhatFanoutHadWritten(t *testing.T) {
	h, s, _ := startLoss(t, 0)
	standsStill := func(since time.Duration) uint64 {
		began := uint64(time.Now().Add(-since).UnixMilli())
		h.fanoutTellsAGap(lossSession, native.FanoutGap{Reason: native.FanoutGapStoodStill, Since: began}, 0)
		return began
	}
	standsStill(6 * 24 * time.Hour)
	h.anew(recordsStream, "records-b")
	h.fanoutReads(lossSession)
	r := h.run(runsAs{old: h.box, duties: true})
	h.comparesTheLists(r)
	p := s.program(r)
	hearsOnce := func() native.SessionMailPageGap {
		t.Helper()
		clear(p.told)
		p.connects()
		p.reads()
		gaps := slices.Collect(maps.Values(p.told))
		require.Len(t, gaps, 1, "%+v", gaps)
		s.hasSaved(gaps, r)
		return gaps[0]
	}

	first := hearsOnce()
	require.True(t, first.OpenStart)
	require.WithinDuration(t, r.clock.Now().Add(-72*time.Hour), time.UnixMilli(int64(first.Since)), time.Hour, "the service's own beginning")
	require.NotEmpty(t, h.recordOf(lossSession).CoveredUpTo, "the session has confirmed no place")
	began := standsStill(time.Hour)
	later := hearsOnce()
	require.NotEqual(t, first.GapID, later.GapID)
	require.Equal(t, began, later.Since)
}

func aCopyEndsAfterTheGapBehindItWasConfirmed(t *testing.T) {
	h, s, places := startLoss(t, 1)
	h.fanoutTellsAGap(lossSession, native.FanoutGap{Reason: native.FanoutGapStoodStill, Since: uint64(time.Now().Add(-time.Hour).UnixMilli())}, 0)
	r := h.run(runsAs{old: h.box})
	page := s.program(r).reads()
	require.Equal(t, seqsOf(places), numbersOf(page))
	require.Len(t, page.Gaps, 1)
	s.hasSaved(page.Gaps, r)
	require.Empty(t, h.gaps(lossSession))
	require.NoError(t, r.stop(t))
	h.endsMailUpTo(places[0].Seq)
	s.program(h.run(runsAs{old: h.box, ahead: pastTheMail})).hearsOnceOf(places[0].Seq)
}

func aFullRecordMeetsALossThatOnlyMailFinds(t *testing.T) {
	h, s, places := startLoss(t, 3)
	h.fillsGaps(lossSession)
	h.loses(lossSession, places[1].Seq)
	r := h.run(runsAs{old: h.box})
	p := s.program(r)
	p.pause = betweenCalls
	full := testwait.Until(t, "the page of a full record", func() (native.SessionMailPage, bool) {
		page, answered := p.asksOnce(0)
		p.waitsFor(page.RetryAfterMs)
		return page, answered && page.GapsFull
	})
	require.Len(t, full.Gaps, native.SessionMailPageMaxGaps)
	require.Empty(t, full.Copies)
	p.hasSaved(full.Gaps, r)
	p.hearsOnceOf(places[1].Seq)
	require.Equal(t, seqsOf([]native.SessionPlace{places[0], places[2]}), p.got[lossSession])
}

func copiesEndAfterTheGapBehindThemWasConfirmed(t *testing.T) {
	h, s, places := startLoss(t, 4)
	h.loses(lossSession, places[2].Seq)
	r := h.run(runsAs{old: h.box})
	p := s.program(r)
	p.pause = betweenCalls
	p.reads()
	require.Equal(t, seqsOf([]native.SessionPlace{places[0], places[1], places[3]}), p.got[lossSession])
	page := p.hearsOfGaps(r)
	require.Len(t, page.Gaps, 1)
	p.hasSaved(page.Gaps, r)
	require.Empty(t, h.gaps(lossSession))
	require.NoError(t, r.stop(t))
	h.endsMailUpTo(places[1].Seq)
	p = s.program(h.run(runsAs{old: h.box, ahead: pastTheMail}))
	p.hearsOnceOf(places[2].Seq)
	require.Equal(t, seqsOf(places[3:]), p.got[lossSession])
}

func theMailboxesComeBackFromBelowThePlace(t *testing.T) {
	const away = "ses_away"
	const mailbox = native.FanoutLossStoreMailboxes
	for _, way := range []struct {
		name  string
		comes func(h *mailHub, through uint64, fanoutWrites, asks func())
	}{
		{"under a new identity", func(h *mailHub, _ uint64, fanoutWrites, _ func()) {
			h.names(native.MailboxStream, "mail-b", true)
			fanoutWrites()
		}},
		{"fan-out draws its value later", func(h *mailHub, _ uint64, fanoutWrites, asks func()) {
			_, loss := h.renames(native.MailboxStream, "mail-b", true)
			fanoutWrites()
			asks()
			h.draws(mailbox, loss)
		}},
		{"a loss that no server reported", func(h *mailHub, through uint64, fanoutWrites, _ func()) {
			fanoutWrites()
			before := h.losses[mailbox]
			h.draws(mailbox, native.FanoutLoss{
				Value: newRequestID(), Before: before.Value, Through: through, At: uint64(time.Now().Add(-time.Minute).UnixMilli()), StreamID: before.StreamID,
			})
		}},
	} {
		t.Run(way.name, func(t *testing.T) {
			h := startMailHub(t, everyone)
			r := h.run(runsAs{old: h.box})
			l := h.login(everyone)
			s, other := l.of(lossSession), l.of(away)
			s.signIn(ownTopic)
			other.signIn(ownTopic)
			h.fanoutReads(lossSession, away)
			h.fills(lossSession, 2)
			stands := h.fills(away, 1)
			end := stands[0].Seq
			older := h.backup(native.MailboxStream)
			h.fills(away, 1)
			handled := h.fills(lossSession, 2)[1]
			p := s.program(r)
			p.reads()
			require.Equal(t, handled, p.handles()[lossSession])

			h.restores(older, "")
			h.box.endsAt(end)
			var fresh []native.SessionPlace
			way.comes(h, end, func() {
				fresh = h.fills(lossSession, 3)
				require.Equal(t, end+1, fresh[0].Seq, "the new copies take the lost numbers")
				stands = append(stands, h.fills(away, 1)...)
			}, func() {
				p.connects()
				_, answered := p.asksOnce(0)
				require.False(t, answered, "no page comes from mailboxes whose loss fan-out has not named")
				require.Empty(t, h.gaps(lossSession))
			})
			h.rowNamesAll(lossSession)
			h.rowNamesAll(away)
			h.fanoutReads(lossSession, away)

			hears := func(p *program, r *replica, stands []native.SessionPlace) {
				t.Helper()
				page := p.hearsOfGaps(r)
				require.Len(t, page.Gaps, 1)
				require.False(t, page.Gaps[0].OpenStart)
				require.EqualValues(t, h.losses[mailbox].At, h.gaps(p.id)[0].Since)
				p.connects()
				p.reads()
				require.Equal(t, seqsOf(stands), p.got[p.id])
				require.Len(t, h.gaps(p.id), 1)
				p.hasSaved(page.Gaps, r)
				p.connects()
				p.reads()
				require.Empty(t, h.gaps(p.id), "the loss is told once")
			}
			hears(p, r, fresh)
			require.NoError(t, r.stop(t))
			r = h.run(runsAs{old: h.box, ahead: 48 * time.Hour})
			hears(other.program(r), r, stands)
		})
	}
}

func (h *mailHub) comparesTheLists(r *replica) {
	h.t.Helper()
	h.comes("the comparison of all lists to end", r, func() bool {
		body := h.value("duty.lists")
		if len(body) == 0 {
			return false
		}
		duty, err := stores.DecodeDuty(body)
		require.NoError(h.t, err)
		done, err := stores.DecodeCompared(duty.DoneFor)
		require.NoError(h.t, err)
		return done.SameStores(stores.Compared{LogID: h.logName(), RecordsID: h.ids[recordsStream]})
	})
}

// TestTheOldMailOfAReplacedSessionComesWithItsName has records from before the handover. The reading session signs in
// and names nobody after the comparison has begun and before it gives the name back.
func TestTheOldMailOfAReplacedSessionComesWithItsName(t *testing.T) {
	const replaced, reader = "ses_old", "ses_new"
	h := startMailHub(t, replaced, reader)
	r := h.run(runsAs{old: h.box})
	h.session(replaced).signIn(ownTopic)
	s := h.session(reader)
	again := startOn(baseOf(s.signIn(ownTopic)))
	again.Replaces = []string{}
	h.fanoutReads(replaced, reader)
	unread := h.holds(replaced)
	older := h.backup(recordsStream)
	h.handsOver(replaced, reader)
	require.NoError(t, r.stop(t))
	h.restores(older, "records-b")
	h.fanoutReads(replaced, reader)
	begun, err := stores.DecodeDuty(h.value("duty.lists"))
	require.NoError(t, err)
	begun.FirstSeen, err = stores.EncodeCompared(stores.Compared{LogID: h.logName(), RecordsID: h.ids[recordsStream]})
	require.NoError(t, err)
	body, err := stores.EncodeDuty(begun)
	require.NoError(t, err)
	h.put(t, recordsKey+"duty.lists", body)

	r = h.run(runsAs{old: h.box})
	s.insists(native.SessionListStatusStored, again, r)
	h.fanoutReads(reader)
	require.NoError(t, r.stop(t))
	r = h.run(runsAs{old: h.box, duties: true})
	h.comparesTheLists(r)
	h.comes("the name to come back", r, func() bool { return len(h.openLists()) == 0 })
	p := s.program(r)
	p.reads()
	require.Equal(t, []uint64{unread.Seq}, p.got[replaced])
}

func theRecordsComeBackFromBelowThePlace(t *testing.T) {
	for name, named := range map[string]bool{"a receipt names it again": true, "no receipt names it": false} {
		t.Run(name, func(t *testing.T) {
			h, s, places := startLoss(t, 40)
			newest := places[39]
			r := h.run(runsAs{old: h.box})
			s.confirms(s.upTo(places[9]))
			older := h.backup(recordsStream)
			require.Equal(t, newest, s.confirms(s.upTo(newest))[lossSession])
			require.NoError(t, r.stop(t))
			h.restores(older, "records-b")
			r = h.run(runsAs{old: h.box, duties: true})
			h.comparesTheLists(r)
			page := s.hearsOfGaps(r)
			require.Len(t, page.Gaps, 1, "nobody knows what the older record lacks")
			if named {
				require.Equal(t, newest, s.confirms(s.upTo(newest))[lossSession])
			}
			s.hasSaved(page.Gaps, r)
			require.Empty(t, h.gaps(lossSession))
			require.NoError(t, r.stop(t))

			h.endsMailUpTo(newest.Seq)
			p := s.program(h.run(runsAs{old: h.box, ahead: pastTheMail}))
			if !named {
				p.hearsOnceOf(newest.Seq)
				return
			}
			p.reads()
			require.Empty(t, p.told, "all that has ended was handled")
			require.Empty(t, h.gaps(lossSession))
		})
	}
}
