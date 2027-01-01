package backlog

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"
)

func workMatchesScan(t *testing.T, m *Mail[fullText], now time.Time) Work[fullText] {
	t.Helper()
	former := newFullScanMail(m.most, m.ahead, m.within, func(string, string) {})
	former.mailbox, former.first, former.last, former.ways, former.held = m.mailbox, m.first, m.last, m.ways, m.held
	former.came, former.hadRoom = slices.Clone(m.came), m.hadRoom
	former.nears = sweep[fullText]{position: m.nears.position, since: m.nears.since}
	former.fars = sweep[fullText]{position: m.fars.position, since: m.fars.since}
	for id, w := range m.sessions {
		old := *w
		old.rides = w.rides || w.order.owner != nil && w.order.generation <= w.order.owner.generation
		old.order = sessionOrder[fullText]{}
		former.sessions[id] = &old
	}
	want := former.work(now)
	got := m.Work(now)
	if got.Mailbox != want.Mailbox || got.From != want.From || got.Until != want.Until || got.Reach != want.Reach || got.Count != want.Count || got.Count != 0 && (got.way == &m.nears) != (want.way == &former.nears) {
		t.Fatalf("at %s: work %+v, scan %+v", now, got, want)
	}
	if m.nears.position != former.nears.position || m.fars.position != former.fars.position || m.nears.since != former.nears.since || m.fars.since != former.fars.since || m.ways != former.ways || m.held != former.held {
		t.Fatalf("at %s: position %+v, held %d; scan position %+v, held %d", now, m.position, m.held, former.position, former.held)
	}
	for id, w := range m.sessions {
		old := former.sessions[id]
		rides := w.rides || w.order.owner != nil && w.order.generation <= w.order.owner.generation
		if w.needs() != 0 && rides != old.rides || !slices.Equal(w.page, old.page) {
			t.Fatalf("at %s: session %d rides %t, page %+v; scan rides %t, page %+v", now, id, rides, w.page, old.rides, old.page)
		}
	}
	return got
}

func TestWorkMatchesScanBoundaries(t *testing.T) {
	t.Parallel()
	at := time.Unix(1200, 0)
	for _, row := range []struct {
		name  string
		after time.Duration
		setup func(*Mail[fullText], time.Time)
		want  Work[fullText]
		far   bool
	}{
		{"empty_sweeps_are_cleared", 0, func(m *Mail[fullText], now time.Time) {}, Work[fullText]{}, false},
		{"near_minimum", 0, func(m *Mail[fullText], now time.Time) {
			m.sessions[1] = &session[fullText]{near: true, rides: true, came: now.Add(-time.Second), missing: []uint64{70, 30}}
			m.sessions[2] = &session[fullText]{near: true, rides: true, came: now.Add(-2 * time.Second), missing: []uint64{90, 20}}
		}, Work[fullText]{Mailbox: "first", From: 10, Until: 90, Reach: 90, Count: 81}, false},
		{"far_alone", 0, func(m *Mail[fullText], now time.Time) {
			m.sessions[1] = &session[fullText]{rides: true, came: now.Add(-time.Second), missing: []uint64{70, 30}}
		}, Work[fullText]{Mailbox: "first", From: 10, Until: 70, Reach: 70, Count: 61}, true},
		{"far_wait_before_boundary", 0, func(m *Mail[fullText], now time.Time) {
			m.sessions[1] = &session[fullText]{near: true, rides: true, came: now.Add(-time.Second), missing: []uint64{40}}
			m.sessions[2] = &session[fullText]{rides: true, came: now.Add(-FarWait + time.Nanosecond), missing: []uint64{30}}
		}, Work[fullText]{Mailbox: "first", From: 10, Until: 40, Reach: 40, Count: 31}, false},
		{"far_wait_at_boundary", 0, func(m *Mail[fullText], now time.Time) {
			m.sessions[1] = &session[fullText]{near: true, rides: true, came: now.Add(-time.Second), missing: []uint64{40}}
			m.sessions[2] = &session[fullText]{rides: true, came: now.Add(-FarWait), missing: []uint64{30}}
		}, Work[fullText]{Mailbox: "first", From: 10, Until: 30, Reach: 30, Count: 21}, true},
		{"far_share_last_nanosecond", FarShare - time.Nanosecond, func(m *Mail[fullText], now time.Time) {
			m.sessions[1] = &session[fullText]{near: true, rides: true, came: now.Add(-time.Second), missing: []uint64{40}}
			m.sessions[2] = &session[fullText]{rides: true, came: now.Add(-FarWait), missing: []uint64{30}}
		}, Work[fullText]{Mailbox: "first", From: 10, Until: 30, Reach: 30, Count: 21}, true},
		{"far_share_ends", FarShare, func(m *Mail[fullText], now time.Time) {
			m.sessions[1] = &session[fullText]{near: true, rides: true, came: now.Add(-time.Second), missing: []uint64{40}}
			m.sessions[2] = &session[fullText]{rides: true, came: now.Add(-FarWait), missing: []uint64{30}}
		}, Work[fullText]{Mailbox: "first", From: 10, Until: 40, Reach: 40, Count: 31}, false},
		{"nonrider_does_not_lower_work", 0, func(m *Mail[fullText], now time.Time) {
			m.sessions[1] = &session[fullText]{near: true, rides: true, came: now.Add(-time.Second), missing: []uint64{170}}
			m.sessions[2] = &session[fullText]{near: true, came: now.Add(-2 * time.Second), missing: []uint64{5}}
		}, Work[fullText]{Mailbox: "first", From: 170, Until: 170, Reach: 170, Count: 1}, false},
		{"restart_resets_rush_since", 0, func(m *Mail[fullText], now time.Time) {
			m.sessions[1] = &session[fullText]{near: true, came: now.Add(-time.Second / 2), missing: []uint64{70}}
			for range Rush {
				m.came = append(m.came, now.Add(-time.Second/2))
			}
		}, Work[fullText]{}, false},
		{"rush_ends_at_hold", 0, func(m *Mail[fullText], now time.Time) {
			m.nears.since = now.Add(-RushHold)
			m.sessions[1] = &session[fullText]{near: true, rides: true, came: now.Add(-RushHold), missing: []uint64{70}}
			for range Rush {
				m.came = append(m.came, now.Add(-time.Second/2))
			}
		}, Work[fullText]{Mailbox: "first", From: 10, Until: 70, Reach: 70, Count: 61}, false},
		{"lookup_does_not_keep_sweep_alive", 0, func(m *Mail[fullText], now time.Time) {
			m.sessions[1] = &session[fullText]{near: true, rides: true, asks: 70, came: now.Add(-time.Second), missing: []uint64{70}}
		}, Work[fullText]{}, false},
		{"wrong_row_does_not_keep_sweep_alive", 0, func(m *Mail[fullText], now time.Time) {
			m.sessions[1] = &session[fullText]{near: true, rides: true, wrong: 70, came: now.Add(-time.Second), missing: []uint64{70}}
		}, Work[fullText]{}, false},
		{"blind_session_reads_after_last", 0, func(m *Mail[fullText], now time.Time) {
			m.sessions[1] = &session[fullText]{near: true, rides: true, blind: true, came: now.Add(-time.Second), missing: []uint64{70}, ready: []heldCopy[fullText]{{Number: 55}}}
			m.held = 1
		}, Work[fullText]{Mailbox: "first", From: 10, Until: 70, Reach: 70, Count: 61}, false},
		{"jump_at_ahead_boundary", 0, func(m *Mail[fullText], now time.Time) {
			m.sessions[1] = &session[fullText]{near: true, rides: true, came: now.Add(-time.Second), missing: []uint64{110}}
		}, Work[fullText]{Mailbox: "first", From: 10, Until: 110, Reach: 110, Count: 101}, false},
		{"jump_past_ahead_boundary", 0, func(m *Mail[fullText], now time.Time) {
			m.sessions[1] = &session[fullText]{near: true, rides: true, came: now.Add(-time.Second), missing: []uint64{111}}
		}, Work[fullText]{Mailbox: "first", From: 111, Until: 111, Reach: 111, Count: 1}, false},
		{"full_without_pages", 0, func(m *Mail[fullText], now time.Time) {
			m.most, m.held, m.hadRoom = 2, 2, now
			m.sessions[1] = &session[fullText]{near: true, rides: true, came: now.Add(-time.Second), missing: []uint64{70}, ready: []heldCopy[fullText]{{Number: 20}, {Number: 30}}}
		}, Work[fullText]{}, false},
		{"sent_pages_release_room", 0, func(m *Mail[fullText], now time.Time) {
			m.most, m.held = 2, 2
			m.sessions[1] = &session[fullText]{session: 1, came: now.Add(-time.Second), pageAt: now, page: []heldCopy[fullText]{{Number: 20}}}
			m.sessions[2] = &session[fullText]{session: 2, came: now.Add(-time.Second), pageAt: now, page: []heldCopy[fullText]{{Number: 30}}}
			m.sessions[3] = &session[fullText]{session: 3, near: true, rides: true, came: now.Add(-time.Second), missing: []uint64{500}}
		}, Work[fullText]{Mailbox: "first", From: 500, Until: 500, Reach: 500, Count: 1}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			now := at.Add(row.after)
			m := New[fullText](0, 1, 100, 100, func() time.Duration { return RetryLeast }, func(string, string) {})
			m.SetMailbox("first")
			m.nears = sweep[fullText]{position: 10, since: now.Add(-20 * time.Second)}
			m.fars = sweep[fullText]{position: 10, since: now.Add(-20 * time.Second)}
			row.setup(m, now)
			for id, w := range m.sessions {
				w.session, w.dueIndex, w.pageIndex, w.asked = id, -1, -1, now
				m.ordered(now, w)
			}
			got := workMatchesScan(t, m, now)
			way := got.way
			got.way = nil
			if got != row.want || got.Count != 0 && (way == &m.fars) != row.far {
				t.Fatalf("work %+v, far %t; want %+v, far %t", got, way == &m.fars, row.want, row.far)
			}
		})
	}
}

func TestWantedToBounds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		missing     []uint64
		blind       bool
		next, limit uint64
		want        uint64
		excluded    bool
		far         bool
	}{
		{name: "next_above_limit", missing: []uint64{20, 10}, next: 30, limit: 15, want: 30},
		{name: "next_equals_limit", missing: []uint64{20, 10}, next: 15, limit: 15, want: 15},
		{name: "low_equals_limit", missing: []uint64{20, 15}, next: 1, limit: 15, want: 15},
		{name: "known_above_limit", missing: []uint64{30, 20}, next: 1, limit: 15, want: 1},
		{name: "blind_above_limit", missing: []uint64{30, 20}, blind: true, next: 1, limit: 15, want: 15},
		{name: "high_below_limit", missing: []uint64{14, 10}, next: 1, limit: 15, want: 14},
		{name: "high_equals_limit", missing: []uint64{15, 10}, next: 1, limit: 15, want: 15},
		{name: "high_below_next", missing: []uint64{14, 10}, next: 16, limit: 25, want: 16},
		{name: "straddles_limit", missing: []uint64{30, 18, 14, 10}, next: 1, limit: 15, want: 14},
		{name: "blind_straddles_limit", missing: []uint64{30, 18, 14, 10}, blind: true, next: 1, limit: 15, want: 14},
		{name: "repeated_numbers", missing: []uint64{20, 15, 15, 10}, next: 1, limit: 15, want: 15},
		{name: "empty", next: 1, limit: 15, want: 1},
		{name: "nonrider", missing: []uint64{15}, next: 1, limit: 15, want: 1, excluded: true},
		{name: "opposite_way", missing: []uint64{15}, next: 1, limit: 15, want: 1, far: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			m := New[fullText](0, 1, 100, 100, func() time.Duration { return RetryLeast }, func(string, string) {})
			m.sessions[1] = &session[fullText]{near: !row.far, rides: !row.excluded, missing: row.missing, blind: row.blind}
			m.sessions[1].session, m.sessions[1].dueIndex, m.sessions[1].pageIndex = 1, -1, -1
			m.ordered(time.Unix(1200, 0), m.sessions[1])
			if got := m.wantedTo(&m.nears, row.next, row.limit); got != row.want {
				t.Fatalf("wanted through %d from %d: got %d, want %d", row.limit, row.next, got, row.want)
			}
		})
	}
}

func TestLookupAndWrongRowLeaveReadingHorizon(t *testing.T) {
	t.Parallel()
	for _, finding := range []Finding{FoundCopy, FoundOther, FoundBeyond} {
		t.Run(fmt.Sprint(finding), func(t *testing.T) {
			at := time.Unix(1000, 0)
			m := New[fullText](0, 1, 100, 100, playWait, func(string, string) {})
			m.SetMailbox("first")
			scan := newFullScanMail(0, 100, 100, func(string, string) {})
			var got, want []Answer[fullText]
			request := Request{SID: "one", Listed: []uint64{15}, Whole: true, Old: 16, Last: 15, Mailbox: "first"}
			m.Ask(at, 1, request, func(page Answer[fullText]) { got = append(got, page) })
			scan.SetMailbox("first")
			scan.Ask(at, 1, request, func(page Answer[fullText]) { want = append(want, page) })
			work, former := m.Work(at), scan.work(at)
			m.Brought(at, work, nil, 15, 1)
			scan.brought(at, former, nil, 15, 1)
			lookup, ok := m.NextLookup(at)
			old, asks := scan.NextLookup(at)
			if !ok || !asks || lookup.Number != 15 || old.Number != 15 {
				t.Fatalf("missing newest copy has lookup %+v, %t; scan %+v, %t", lookup, ok, old, asks)
			}
			if next, original := m.Work(at), scan.work(at); next.Count != 0 || original.Count != 0 {
				t.Fatalf("pending lookup schedules %+v, scan %+v", next, original)
			}
			m.LookedUp(at, lookup, finding, fullText{Number: 15}, 1)
			scan.LookedUp(at, old, finding, fullText{Number: 15}, 1)
			if next, original := m.Work(at), scan.work(at); next.Count != 0 || original.Count != 0 {
				t.Fatalf("leader answer schedules %+v, scan %+v", next, original)
			}
			m.Tick(at.Add(QuestionHold))
			scan.tick(at.Add(QuestionHold))
			for _, answers := range [][]Answer[fullText]{got, want} {
				for i := range answers {
					if answers[i].RetryAfter != 0 {
						answers[i].RetryAfter = 1
					}
				}
			}
			if fmt.Sprint(got) != fmt.Sprint(want) || len(got) != 1 || got[0].Gone != 0 {
				t.Fatalf("leader result %d gives %v, scan %v", finding, got, want)
			}
			if finding == FoundCopy {
				if len(got[0].Texts) != 1 || got[0].Texts[0].Number != 15 {
					t.Fatalf("leader copy gives %+v", got[0])
				}
			} else if got[0].Why != WrongRow || got[0].RetryAfter == 0 || len(got[0].Texts) != 0 {
				t.Fatalf("wrong newest number gives %+v", got[0])
			}
		})
	}
}

type wayPlay struct {
	mail  *Mail[fullText]
	at    time.Time
	pages map[int][]uint64
}

func newWayPlay(within uint64) *wayPlay {
	p := &wayPlay{mail: New[fullText](0, 1, 100, within, playWait, func(string, string) {}), at: time.Unix(1000, 0), pages: map[int][]uint64{}}
	p.mail.SetMailbox("first")
	return p
}

func (p *wayPlay) ask(session int, after uint64, misfit bool, listed ...uint64) {
	p.mail.Ask(p.at, session, Request{SID: playSID(session), After: after, Listed: listed, Whole: true, Misfit: misfit, Old: 1001, Last: 1000, Mailbox: "first"}, func(page Answer[fullText]) {
		for _, text := range page.Texts {
			p.pages[session] = append(p.pages[session], text.Number)
		}
	})
}

func (p *wayPlay) reads(t *testing.T, from, through uint64, reads ...Read[fullText]) {
	t.Helper()
	work := p.mail.Work(p.at)
	if work.From != from {
		t.Fatalf("the reader goes on at %d, want %d: %+v", work.From, from, work)
	}
	p.mail.Brought(p.at, work, reads, through, 1)
}

func (p *wayPlay) leads(t *testing.T, copied fullText) {
	t.Helper()
	lookup, ok := p.mail.NextLookup(p.at)
	if !ok || lookup.Number != copied.Number {
		t.Fatalf("leader lookup %+v, %t; want %d", lookup, ok, copied.Number)
	}
	p.mail.LookedUp(p.at, lookup, FoundCopy, copied, 1)
}

func (p *wayPlay) requireOneWay(t *testing.T, want map[int][]uint64) {
	t.Helper()
	if ways := p.mail.Stats().Ways; ways != 1 || !maps.EqualFunc(p.pages, want, slices.Equal) {
		t.Fatalf("%d ways bring %v, want one that brings %v", ways, p.pages, want)
	}
}

func TestSessionJoinsTheWayAtItsPosition(t *testing.T) {
	t.Parallel()
	p := newWayPlay(1000)
	p.ask(1, 0, false, 5, 1)
	p.reads(t, 1, 2, Read[fullText]{1, fullText{1, 0}})
	p.ask(2, 0, false, 3)
	p.reads(t, 3, 5, Read[fullText]{2, fullText{3, 0}}, Read[fullText]{1, fullText{5, 1}})
	p.requireOneWay(t, map[int][]uint64{1: {1, 5}, 2: {3}})
}

func TestSessionJoinsTheWayAfterItsLookup(t *testing.T) {
	t.Parallel()
	p := newWayPlay(1000)
	p.ask(1, 0, false, 9, 1)
	p.reads(t, 1, 4, Read[fullText]{1, fullText{1, 0}})
	p.ask(2, 4, true, 7)
	p.leads(t, fullText{7, 6})
	p.reads(t, 5, 9, Read[fullText]{2, fullText{6, 4}}, Read[fullText]{2, fullText{7, 6}}, Read[fullText]{1, fullText{9, 1}})
	p.requireOneWay(t, map[int][]uint64{1: {1, 9}, 2: {6, 7}})
}

func TestSessionComesNearAfterItsLookup(t *testing.T) {
	t.Parallel()
	p := newWayPlay(100)
	p.ask(1, 0, false, 990)
	p.ask(2, 940, true, 960)
	p.leads(t, fullText{960, 950})
	p.reads(t, 941, 990, Read[fullText]{2, fullText{950, 940}}, Read[fullText]{2, fullText{960, 950}}, Read[fullText]{1, fullText{990, 0}})
	p.requireOneWay(t, map[int][]uint64{1: {990}, 2: {950, 960}})
}

func TestSessionComesNearWithItsQuestion(t *testing.T) {
	t.Parallel()
	p := newWayPlay(100)
	p.ask(1, 0, false, 950, 10)
	p.reads(t, 10, 10, Read[fullText]{1, fullText{10, 0}})
	p.ask(2, 0, false, 990)
	p.ask(1, 0, false, 950, 10)
	p.reads(t, 950, 990, Read[fullText]{1, fullText{950, 10}}, Read[fullText]{2, fullText{990, 0}})
	if want := (map[int][]uint64{1: {10, 950}, 2: {990}}); !maps.EqualFunc(p.pages, want, slices.Equal) {
		t.Fatalf("pages %v, want %v", p.pages, want)
	}
}
