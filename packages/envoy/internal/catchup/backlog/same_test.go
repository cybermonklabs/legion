package backlog

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

type readerDecisionWorld struct {
	last, first uint64
	session     map[uint64]int
	before      map[uint64]uint64
	chain       map[int][]uint64
	hole        map[uint64]bool
	unread      map[uint64]bool
	omitted     map[uint64]bool
	silent      map[int]bool
	misfit      map[int]bool
}

func checkReaderOrder(m *Mail[fullText]) string {
	in := map[*session[fullText]]string{}
	var walk func(n *sessionOrder[fullText], way *sweep[fullText], tree string, low, high *sessionOrder[fullText]) (string, int)
	walk = func(n *sessionOrder[fullText], way *sweep[fullText], tree string, low, high *sessionOrder[fullText]) (string, int) {
		if n == nil {
			return "", 0
		}
		w := n.waiting
		switch {
		case in[w] != "":
			return fmt.Sprintf("session %d twice", w.session), 0
		case m.sessions[w.session] != w:
			return fmt.Sprintf("session %d is dropped and in the order", w.session), 0
		case n.owner != way || m.wayOf(w) != way:
			return fmt.Sprintf("session %d in the order of the wrong way", w.session), 0
		case (tree == "riding") != (n.generation <= way.generation):
			return fmt.Sprintf("session %d in %s with generation %d of %d", w.session, tree, n.generation, way.generation), 0
		case n.number != w.needs() || n.next != w.next() || n.highest != w.missing[0] || !n.first.Equal(w.came):
			return fmt.Sprintf("session %d has old numbers in the order", w.session), 0
		case low != nil && !orderLess(low, n), high != nil && !orderLess(n, high):
			return fmt.Sprintf("session %d in the wrong place", w.session), 0
		}
		in[w] = tree
		if s, _ := walk(n.left, way, tree, low, n); s != "" {
			return s, 0
		}
		if s, _ := walk(n.right, way, tree, n, high); s != "" {
			return s, 0
		}
		a, b, c, d := n.leastNext, n.most, n.came, n.unknown
		n.refresh()
		if a != n.leastNext || b != n.most || !c.Equal(n.came) || d != n.unknown {
			return fmt.Sprintf("session %d: the sums of its branch are old", w.session), 0
		}
		return "", 0
	}
	for _, way := range []*sweep[fullText]{&m.nears, &m.fars} {
		if s, _ := walk(way.riding, way, "riding", nil, nil); s != "" {
			return s
		}
		if s, _ := walk(way.waiting, way, "waiting", nil, nil); s != "" {
			return s
		}
	}
	pages := 0
	for _, w := range m.sessions {
		if (w.needs() != 0) != (in[w] != "") {
			return fmt.Sprintf("session %d needs %d and is in %q", w.session, w.needs(), in[w])
		}
		if w.dueIndex < 0 || w.dueIndex >= len(m.due.all) || m.due.all[w.dueIndex] != w {
			return fmt.Sprintf("session %d is not due", w.session)
		}
		if len(w.page) != 0 {
			if pages++; w.pageIndex < 0 || m.pages.all[w.pageIndex] != w {
				return fmt.Sprintf("the page of session %d is not in its order", w.session)
			}
		}
	}
	if len(m.due.all) != len(m.sessions) || len(m.pages.all) != pages {
		return fmt.Sprintf("%d due of %d sessions, %d pages of %d", len(m.due.all), len(m.sessions), len(m.pages.all), pages)
	}
	return ""
}

type fixedDecisions struct {
	name     string
	sessions int
	within   uint64
	world    readerDecisionWorld
	compared []string
}

func lookupFound(finding Finding) string { return fmt.Sprintf("found %d", finding) }

func TestFullReaderSameDecisions(t *testing.T) {
	runFullReaderSameDecisions(t, nil)
}

func TestFullReaderFixedDecisions(t *testing.T) {
	rush := readerDecisionWorld{last: 10_000, first: 1, session: map[uint64]int{}, chain: map[int][]uint64{}}
	for id := 1; id <= Rush+1; id++ {
		rush.session[uint64(id)], rush.chain[id] = id, []uint64{uint64(id)}
	}
	for _, row := range []fixedDecisions{
		{
			name:     "newest_beyond_end",
			sessions: 1,
			within:   100,
			world:    readerDecisionWorld{last: 2, first: 1, chain: map[int][]uint64{1: {3}}},
			compared: []string{lookupFound(FoundBeyond)},
		},
		{
			name:     "all_findings",
			sessions: 6,
			within:   100,
			world: readerDecisionWorld{
				last:    60,
				first:   2,
				session: map[uint64]int{10: 1, 20: 2, 30: 3, 40: 4, 60: 7},
				chain:   map[int][]uint64{1: {10}, 2: {20}, 3: {30}, 4: {40}, 5: {1}, 6: {60}},
				hole:    map[uint64]bool{30: true},
				unread:  map[uint64]bool{40: true},
				omitted: map[uint64]bool{10: true, 20: true, 30: true, 40: true, 60: true},
				silent:  map[int]bool{1: true},
				misfit:  map[int]bool{5: true},
			},
			compared: []string{lookupFound(FoundNothing), lookupFound(FoundAbsent), lookupFound(FoundCopy), lookupFound(FoundUnread), lookupFound(FoundGone), lookupFound(FoundOther)},
		},
		{
			name:     "rush_and_far",
			sessions: Rush + 1,
			within:   1,
			world:    rush,
			compared: []string{"pauses", "far stretches"},
		},
	} {
		t.Run(row.name, func(t *testing.T) { runFullReaderSameDecisions(t, &row) })
	}
}

func runFullReaderSameDecisions(t *testing.T, row *fixedDecisions) {
	coverage := map[string]int{}
	fixed := row != nil
	worlds, compared := 12, []string{"pauses", "far stretches"}
	if fixed {
		worlds, compared = 1, row.compared
	}
	for worldIndex := range worlds {
		random := rand.New(rand.NewPCG(uint64(worldIndex), 17))
		sessions := 5 + random.IntN(140)
		if worldIndex%2 == 1 {
			sessions = 110 + random.IntN(200)
		}
		w := &readerDecisionWorld{last: uint64(300 + random.IntN(2500)), first: 1, session: map[uint64]int{}, before: map[uint64]uint64{}, chain: map[int][]uint64{}, hole: map[uint64]bool{}}
		put := func(number uint64) {
			session := 1 + random.IntN(sessions)
			w.session[number] = session
			chain := w.chain[session]
			if len(chain) != 0 {
				w.before[number] = chain[len(chain)-1]
			}
			if len(chain) > 1 && random.IntN(150) == 0 {
				w.before[number] = chain[len(chain)-2]
			}
			if random.IntN(120) == 0 {
				w.hole[number] = true
			}
			w.chain[session] = append(chain, number)
		}
		for number := uint64(1); number <= w.last; number++ {
			put(number)
		}
		most := []int{0, 200, 700}[random.IntN(3)]
		ahead, within := uint64(1+random.IntN(400)), uint64(100+random.IntN(1500))
		if fixed {
			sessions, most, ahead, within, w = row.sessions, 0, 100, row.within, &row.world
		}
		var alerts, oldAlerts []string
		m := New[fullText](most, ahead, within, playWait, func(sid, what string) { alerts = append(alerts, sid+what) })
		scan := newFullScanMail(most, ahead, within, func(sid, what string) { oldAlerts = append(oldAlerts, sid+what) })
		got, want := map[int][]Answer[fullText]{}, map[int][]Answer[fullText]{}
		place := map[int]uint64{}
		say := func(all map[int][]Answer[fullText], session int) func(Answer[fullText]) {
			return func(page Answer[fullText]) {
				if page.RetryAfter != 0 {
					page.RetryAfter = 1
				}
				all[session] = append(all[session], page)
			}
		}
		mailbox := "first"
		now := time.Unix(1000, 0)
		ask := func(session int) {
			after := place[session]
			var listed []uint64
			chain := w.chain[session]
			for i := len(chain) - 1; i >= 0 && chain[i] > after; i-- {
				listed = append(listed, chain[i])
			}
			whole := true
			if cut := 1 + random.IntN(12); !fixed && len(listed) > cut {
				listed, whole = listed[:cut], false
			}
			misfit := w.misfit[session]
			if !fixed && len(listed) != 0 {
				switch random.IntN(60) {
				case 0:
					listed[0]++
				case 1:
					listed[0] = w.last + uint64(random.IntN(3))
				case 2:
					misfit = true
				case 3:
					if len(listed) > 2 {
						listed = slices.Delete(listed, 1, 2)
					}
				}
			}
			old := w.last + 1
			if fixed {
				old++
			}
			if !fixed && random.IntN(3) == 0 {
				old = w.last - min(w.last, uint64(random.IntN(100)))
			}
			request := Request{SID: playSID(session), After: after, Listed: listed, Whole: whole, Misfit: misfit, Old: old, Last: w.last, Mailbox: mailbox, Rowed: now.Add(-time.Duration(random.IntN(100)) * time.Second).UnixNano()}
			m.SetMailbox(request.Mailbox)
			m.Ask(now, session, request, say(got, session))
			scan.ask(now, session, request, say(want, session))
		}
		found := func(session int, number uint64, silent bool) (Finding, fullText, uint64) {
			switch {
			case silent || w.silent[session]:
				return FoundNothing, fullText{}, 0
			case number < w.first:
				return FoundGone, fullText{}, w.first
			case number > w.last:
				return FoundBeyond, fullText{}, w.first
			case w.hole[number]:
				return FoundAbsent, fullText{}, w.first
			case w.unread[number]:
				return FoundUnread, fullText{}, w.first
			case w.session[number] != session:
				return FoundOther, fullText{}, 0
			}
			return FoundCopy, fullText{Number: number, Before: w.before[number]}, 0
		}
		steps := 150 + random.IntN(400)
		if fixed {
			steps = 12
		}
		for step := range steps {
			if fixed {
				now = time.Unix(1000, 0).Add(time.Duration(step) * 100 * time.Millisecond)
				if step == 0 {
					for session := 1; session <= sessions; session++ {
						ask(session)
					}
				}
			} else {
				now = now.Add(time.Duration(1+random.IntN(40)) * []time.Duration{10 * time.Millisecond, 100 * time.Millisecond, 500 * time.Millisecond}[random.IntN(3)])
				for range random.IntN(12) {
					ask(1 + random.IntN(sessions))
				}
			}
			if !fixed && worldIndex%2 == 1 && random.IntN(25) == 0 {
				coverage["bursts"]++
				if random.IntN(3) == 0 {
					mailbox += "'"
				}
				for session := 1; session <= sessions; session++ {
					ask(session)
				}
			}
			if !fixed {
				switch random.IntN(400) {
				case 0:
					w.first = min(w.last, w.first+uint64(random.IntN(200)))
				case 1:
					if step > 50 {
						mailbox += "'"
					}
				}
				for range random.IntN(4) {
					w.last++
					put(w.last)
				}
			}
			full := !fixed && random.IntN(6) == 0
			if full {
				m.answering, scan.answering = int(HandsOut*AnswerIn.Seconds()), int(HandsOut*AnswerIn.Seconds())
			}
			m.Tick(now)
			scan.tick(now)
			work, former := m.Work(now), scan.work(now)
			if work.From != former.from || work.Until != former.until || work.Count != former.count || m.ways != scan.ways || (work.way == &m.nears) != (former.way == &scan.nears) {
				t.Fatalf("world %d step %d: indexed %+v, scanned %+v, ways %d/%d", worldIndex, step, work, former, m.ways, scan.ways)
			}
			if len(m.came) != len(scan.came) {
				t.Fatalf("world %d step %d: %d new sessions, scanned %d", worldIndex, step, len(m.came), len(scan.came))
			}
			if work.Count == 0 && len(m.came) >= Rush {
				coverage["pauses"]++
			}
			if work.Count != 0 {
				coverage["stretches"]++
				if work.way == &m.fars {
					coverage["far stretches"]++
				}
				if work.Reach < work.Until {
					t.Fatalf("world %d step %d: reach %d below until %d", worldIndex, step, work.Reach, work.Until)
				}
				room := 2 * Batch
				if scan.most != 0 {
					room = min(room, scan.most-scan.held)
				}
				if reach := scan.wantedTo(former.way, scan.wanted(former.way), former.from+uint64(room)-1); work.Reach != reach {
					t.Fatalf("world %d step %d: reach %d, scanned %d", worldIndex, step, work.Reach, reach)
				}
				through := work.From + uint64(work.Count) - 1
				if !fixed && random.IntN(8) == 0 {
					through = work.From - 1 + uint64(random.IntN(work.Count+1))
				}
				if !fixed {
					through = min(through, w.last)
				}
				var reads []Read[fullText]
				var oldReads []fullScanRead
				for number := work.From; number <= through; number++ {
					if session := w.session[number]; session != 0 && !w.hole[number] && !w.unread[number] && !w.omitted[number] && number >= w.first {
						text := fullText{Number: number, Before: w.before[number]}
						reads = append(reads, Read[fullText]{session, text})
						oldReads = append(oldReads, fullScanRead{session, text})
					}
				}
				m.Brought(now, work, reads, through, w.first)
				scan.brought(now, former, oldReads, through, w.first)
			}
			asks, oldAsks := map[int]uint64{}, map[int]uint64{}
			var next []*session[fullText]
			lookups := map[int]Lookup[fullText]{}
			for lookup, ok := m.NextLookup(now); ok; lookup, ok = m.NextLookup(now) {
				w := lookup.waiting
				asks[w.session], next = w.asks, append(next, w)
				lookups[w.session] = lookup
			}
			scanLookups := map[int]*fullScanSession{}
			for w := scan.asksNext(now); w != nil; w = scan.asksNext(now) {
				oldAsks[w.session], scanLookups[w.session] = w.asks, w
			}
			if fmt.Sprint(asks) != fmt.Sprint(oldAsks) {
				t.Fatalf("world %d step %d: asks %v, scanned %v", worldIndex, step, asks, oldAsks)
			}
			slices.SortFunc(next, func(a, b *session[fullText]) int { return a.session - b.session })
			for _, each := range next {
				is, text, first := found(each.session, each.asks, !fixed && random.IntN(10) == 0)
				coverage[lookupFound(is)]++
				m.LookedUp(now, lookups[each.session], is, text, first)
				scan.answered(now, scanLookups[each.session], is, text, first)
			}
			m.answering, scan.answering = 0, 0
			slices.Sort(alerts)
			slices.Sort(oldAlerts)
			if !slices.Equal(alerts, oldAlerts) {
				t.Fatalf("world %d step %d: alerts %q, scanned %q", worldIndex, step, alerts, oldAlerts)
			}
			coverage["alerts"] += len(alerts)
			alerts, oldAlerts = nil, nil
			if !full && fmt.Sprint(got) != fmt.Sprint(want) {
				t.Fatalf("world %d step %d: answers\n%v\nscanned\n%v", worldIndex, step, got, want)
			}
			if m.held != scan.held || len(m.sessions) != len(scan.sessions) {
				t.Fatalf("world %d step %d: held %d/%d sessions %d/%d", worldIndex, step, m.held, scan.held, len(m.sessions), len(scan.sessions))
			}
			if m.nears.position != scan.nears.position || m.fars.position != scan.fars.position || m.nears.since != scan.nears.since || m.fars.since != scan.fars.since {
				t.Fatalf("world %d step %d: position %+v, scanned %+v", worldIndex, step, m.position, scan.fullScanPosition)
			}
			for session, w := range m.sessions {
				o := scan.sessions[session]
				rides := w.rides || w.order.owner != nil && w.order.generation <= w.order.owner.generation
				if o == nil || !slices.Equal(w.missing, o.missing) || w.blind != o.blind || w.distrusts != o.distrusts || w.near != o.near || w.asks != o.asks || w.tries != o.tries || w.wrong != o.wrong || w.shown != o.shown || w.needs() != 0 && rides != o.rides || w.sent != o.sent || w.after != o.after || (w.question == nil) != (o.question == nil) || copiesOf(w.ready) != fmt.Sprint(o.ready) || copiesOf(w.page) != fmt.Sprint(o.page) || copiesOf(w.aside) != fmt.Sprint(o.aside) || fmt.Sprint(w.beside, w.hears) != fmt.Sprint(o.beside, o.hears) {
					t.Fatalf("world %d step %d: session %d differs: %+v\n%+v", worldIndex, step, session, w, o)
				}
				if !slices.Equal(w.unseen, o.unseen) || !slices.Equal(w.passed, o.passed) || !slices.Equal(w.damaged, o.damaged) || w.dependency != o.dependency || w.named() != o.named() {
					t.Fatalf("world %d step %d: session %d differs: %+v\n%+v", worldIndex, step, session, w, o)
				}
				if w.blind {
					coverage["blind"]++
				}
				if !w.near {
					coverage["far"]++
				}
			}
			if s := checkReaderOrder(m); s != "" {
				t.Fatalf("world %d step %d: %s", worldIndex, step, s)
			}
			for session, pages := range got {
				for _, page := range pages {
					if page.RetryAfter != 0 {
						coverage["waits "+page.Why]++
						continue
					}
					coverage["pages"]++
					if page.Gone != 0 {
						coverage["pages with a gap"]++
					}
					if random.IntN(12) != 0 {
						to := page.Gone
						if n := len(page.Texts); n != 0 {
							to = page.Texts[n-1].Number
						}
						place[session] = max(place[session], to)
					}
				}
			}
			clear(got)
			clear(want)
		}
	}
	for _, decision := range compared {
		if coverage[decision] == 0 {
			t.Errorf("%s was not compared", decision)
		}
	}
	t.Log(coverage)
}

func copiesOf(copies []heldCopy[fullText]) string {
	all := make([]fullScanCopy, len(copies))
	for i, each := range copies {
		all[i] = fullScanCopy{fullText: fullText{Number: each.Number, Before: each.Before}, at: each.at, lost: each.lost}
	}
	return fmt.Sprint(all)
}
