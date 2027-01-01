//go:build natslive

package catchup_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestEachMissedCopyComesOnceAndInOrder(t *testing.T) {
	const session, other, third = "ses_a", "ses_b", "ses_c"
	const serves, damaged, whole = 1, 2, 0
	h := startMailHub(t, session, other, third)
	h.staysOn(serves)
	reads := h.startFaultyReads(h.url)
	network := testnats.StartProxy(t, reads.URL())
	first := h.run(runsAs{url: network.URL(), old: h.box})
	for _, each := range []string{session, other, third} {
		h.session(each).signIn(ownTopic)
	}
	h.fanoutReads(session, other, third)
	for i := range 200 {
		if i%10 == 3 {
			h.stores(other, posted{})
		}
		h.stores(session, posted{})
	}
	h.rowNamesAll(session)
	h.rowNamesAll(other)
	h.fanoutPassesAll()
	own := h.box.numbers(session)

	p := h.session(session).program(first)
	p.after = map[string]uint64{session: own[118]}
	p.reaches(own[199])
	require.Equal(t, own[119:], p.got[session], "one lost live text in the middle and the newest one")

	p.connects()
	for range 3 {
		reads.DropCarrying(fmt.Sprintf(`{"seq":%d}`, own[len(p.got[session])+19]), 1)
		page, answered := p.asksOnce(0)
		require.True(t, answered)
		require.True(t, page.More, "what stands before a lost answer goes out")
	}
	require.NotEmpty(t, p.got[session])
	at := len(p.got[session])
	require.Less(t, at+10, 100)
	reads.breaks(anErrorAnswer, own[at+10])
	page, answered := p.asksOnce(0)
	require.True(t, answered)
	require.True(t, page.More)
	require.Less(t, page.Through[session].Seq, own[at+10])
	page, answered = p.asksOnce(0)
	require.True(t, answered)
	require.NotZero(t, page.RetryAfterMs, "the leader answers the next read with an error")
	require.Zero(t, h.box.questions(), "no fault of a read is a word about the chain")
	reads.breaks(nothingThere, own[at+10])
	p.asksOnce(0)
	require.NotZero(t, h.box.questions())
	reads.breaks("")

	p.connects()
	page, answered = p.asksOnce(0)
	require.True(t, answered)
	require.Equal(t, own[:100], p.got[session])
	p.handles()
	held := network.Withhold(mailboxRead, "")
	p.asksForMail(native.SessionMailRequest{After: p.after})
	testwait.Receive(t, "the page to be read", held.Held())
	p.conn.Close()
	held.Release()
	p = h.session(session).program(first)
	held = network.Withhold(mailboxRead, "")
	unanswered := p.asksForMail(native.SessionMailRequest{})
	testwait.Receive(t, "the page of the new connection to be read", held.Held())
	second := h.run(runsAs{old: h.box})
	require.NoError(t, first.stop(t))
	held.Drop()
	if got := unanswered(); got.Refusal == nil {
		require.Empty(t, got.Result.Copies)
		require.NotZero(t, got.Result.RetryAfterMs, "a page without its copies says that more waits")
	}
	p.replicas = []*replica{second}
	p.reads()
	require.Equal(t, own[100:], p.got[session], "the new connection goes on behind what is handled, at another replica")
	p.handles()

	foreign := h.stores(third, posted{}).Seq
	h.rowNamesAll(third)
	for _, wrong := range []struct {
		what string
		row  func(before, added []uint64) []uint64
	}{
		{"lacks a number", func(before, added []uint64) []uint64 { return slices.Concat(before, added[:2], added[3:]) }},
		{"names a number too many", func(before, added []uint64) []uint64 {
			return slices.Concat(before, added[:2], []uint64{added[2] - 1}, added[2:])
		}},
		{"names the first copy of another session", func(before, added []uint64) []uint64 { return slices.Concat(before, []uint64{foreign}, added) }},
	} {
		before := h.box.numbers(session)
		if wrong.what == "names the first copy of another session" {
			foreign = h.stores("ses_d", posted{}).Seq
		}
		for i := range 5 {
			if i == 2 {
				h.stores(other, posted{})
			}
			h.stores(session, posted{})
		}
		added := h.box.numbers(session)[len(before):]
		h.rowNames(session, wrong.row(before, added)...)
		h.fanoutPassesAll()
		p.got = map[string][]uint64{}
		p.reads()
		require.Equal(t, added, p.got[session], "fan-out's row %s", wrong.what)
		p.handles()
	}

	more := h.fills(session, 40)
	last := h.stores(other, posted{}).Seq
	var bodies [][]byte
	for _, at := range []int{7, 20, 39} {
		stored, err := h.stored.GetMsg(native.MailboxStream, more[at].Seq)
		require.NoError(t, err)
		bodies = append(bodies, stored.Data)
	}
	h.store.MoveStreamLeader(t, native.MailboxStream, damaged)
	h.store.AwaitStreamStored(t, "$G", native.MailboxStream, 3, last)
	h.store.Servers[damaged].FlipStored(t, native.MailboxStream, bodies...)
	h.store.AwaitReady(t)
	h.store.AwaitStreamStored(t, "$G", native.MailboxStream, 3, last)
	h.store.MoveStreamLeader(t, native.MailboxStream, whole)
	asked := h.box.questions()
	p.got = map[string][]uint64{}
	p.reads()
	require.Equal(t, seqsOf(more), p.got[session], "the leader is another server than the damaged one")
	require.Equal(t, asked, h.box.questions())

	h.store.MoveStreamLeader(t, native.MailboxStream, damaged)
	h.box.saysNothing(true)
	p.connects()
	for {
		page, answered = p.asksOnce(0)
		require.True(t, answered)
		if page.RetryAfterMs != 0 {
			break
		}
		require.True(t, page.More, "the leader lacks a copy that stands")
	}
	require.Equal(t, seqsOf(more[:6]), p.got[session], "the last whole copy waits for the one that names it")
	h.box.saysNothing(false)
	p.reads()
	require.Equal(t, seqsOf(more), p.got[session])
}

func startShapes(t *testing.T) (h *mailHub, reads *faultyReads, r *replica, all *login) {
	t.Helper()
	h = startMailHub(t, everyone)
	reads = h.startFaultyReads(h.store.URLs()[0])
	return h, reads, h.run(runsAs{url: reads.URL(), old: h.box}), h.login(everyone)
}

func TestNothingWaitsIsSaidOnlyWhenNothingWaits(t *testing.T) {
	h, reads, r, all := startShapes(t)
	const other = "ses_other"
	all.of(other).signIn(ownTopic)
	h.fanoutReads(other)
	nobodys := h.stores(other, posted{}).Seq
	h.loses(other, nobodys)
	type shape struct {
		own, foreign []uint64
	}
	const (
		waitsForOld    = "for an old copy"
		waitsForRow    = "for the row"
		waitsForNewest = "for a copy at the row's newest number"
	)
	for name, each := range map[string]struct {
		row   func(s shape) []uint64
		reach bool
		waits string
		gets  int
	}{
		"whole":                     {row: func(s shape) []uint64 { return s.own }, gets: 5},
		"lacks_a_number":            {row: func(s shape) []uint64 { return slices.Delete(slices.Clone(s.own), 2, 3) }, waits: waitsForOld, gets: 1},
		"lacks_the_lowest_two":      {row: func(s shape) []uint64 { return s.own[2:] }, waits: waitsForOld},
		"names_a_number_of_nobody":  {row: func(s shape) []uint64 { return slices.Insert(slices.Clone(s.own), 0, nobodys) }, waits: waitsForOld},
		"names_a_number_of_another": {row: func(s shape) []uint64 { return slices.Insert(slices.Clone(s.own), 3, s.foreign[0]) }, waits: waitsForOld, gets: 2},
		"ends_with_that_of_another": {row: func(s shape) []uint64 { return append(slices.Clone(s.own), s.foreign[1]) }, waits: waitsForNewest, gets: 4},
		"names_the_newest_alone":    {row: func(s shape) []uint64 { return s.own[4:] }, waits: waitsForOld},
		"lacks_the_newest":          {row: func(s shape) []uint64 { return s.own[:4] }, reach: true, gets: 5},
		"lacks_the_newest_two":      {row: func(s shape) []uint64 { return s.own[:3] }, reach: true, waits: waitsForRow, gets: 3},
		"names_nothing":             {row: func(shape) []uint64 { return nil }, reach: true, waits: waitsForRow},
	} {
		t.Run(name, func(t *testing.T) {
			h, r, all := h, r, all
			if each.waits == waitsForRow {
				h, _, r, all = startShapes(t)
			}
			session := "ses_" + name
			s := all.of(session)
			s.signIn(ownTopic)
			h.fanoutReads(session)
			var s0 shape
			for i := range 5 {
				if i == 3 {
					s0.foreign = append(s0.foreign, h.stores(session+"_other", posted{}).Seq)
				}
				s0.own = append(s0.own, h.stores(session, posted{}).Seq)
			}
			s0.foreign = append(s0.foreign, h.stores(session+"_other", posted{}).Seq)
			if row := each.row(s0); len(row) != 0 {
				h.rowNames(session, row...)
			}
			h.fanoutPassesAll()
			var reach uint64
			if each.reach {
				reach = s0.own[4]
			}

			h.box.saysNothing(true)
			p := s.program(r)
			var page native.SessionMailPage
			for page.More = true; page.More; {
				var answered bool
				page, answered = p.asksOnce(reach)
				require.True(t, answered)
			}
			require.Equal(t, s0.own[:each.gets], append([]uint64{}, p.got[session]...))
			wait := time.Duration(page.RetryAfterMs) * time.Millisecond
			switch each.waits {
			case "":
				require.Zero(t, wait)
				return
			case waitsForRow:
				require.True(t, wait >= time.Second && wait <= 2*time.Second, "%s", wait)
				r.clock.Advance(3 * time.Second)
				page, answered := p.asksOnce(reach)
				require.True(t, answered)
				require.GreaterOrEqual(t, page.RetryAfterMs, uint64(5000), "a row that is behind for more than three seconds is wrong")
			default:
				require.True(t, wait >= 5*time.Second && wait <= 30*time.Second, "%s", wait)
			}
			h.box.saysNothing(false)
			if each.waits == waitsForNewest {
				page, answered := p.asksOnce(reach)
				require.True(t, answered)
				require.NotZero(t, page.RetryAfterMs, "the row's newest number is no copy of the session")
				h.rowNamesAll(session)
			}
			p.reaches(reach)
			require.Equal(t, s0.own, p.got[session])
		})
	}

	const session = "ses_reads"
	s := all.of(session)
	s.signIn(ownTopic)
	h.fanoutReads(session)
	own := seqsOf(h.fills(session, 101))
	p := s.program(r)
	page, answered := p.asksOnce(0)
	require.True(t, answered)
	require.True(t, page.More, "one copy more than a page holds")
	h.box.saysNothing(true)
	for _, answer := range []string{anErrorAnswer, nothingThere} {
		reads.breaks(answer, own[100])
		page, answered = p.asksOnce(0)
		require.True(t, answered)
		require.GreaterOrEqual(t, page.RetryAfterMs, uint64(5000))
	}
	reads.breaks("")
	page, answered = p.asksOnce(0)
	require.True(t, answered)
	require.Zero(t, page.RetryAfterMs)
	require.Equal(t, own, p.got[session])
}
