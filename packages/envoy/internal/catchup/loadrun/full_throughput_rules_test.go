//go:build catchupload

package loadrun

import (
	"context"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

func TestFullReaderBorder(t *testing.T) {
	c := fullConfigOf(1, 1, 1)
	pages := newFullPages(c, 100_000, &plainReplica{slots: make(chan struct{}, 1)})
	pages.bounds = func(context.Context) (uint64, uint64, error) { return 1, 200_000, nil }
	pages.mailbox = func(context.Context, int) (string, error) { return "first", nil }
	pages.reader = func(_ context.Context, request fullOldRequest) (fullOldAnswer, error) {
		if request.Old != 150_000 {
			t.Errorf("reader border %d, want 150000", request.Old)
		}
		return fullOldAnswer{RetryAfter: 5000}, nil
	}
	pages.replica.slots <- struct{}{}
	pages.replica.held.Add(1)
	if _, err := pages.page(t.Context(), fullReadRequest{SID: c.name(1)}, 0, fullRowSays{numbers: []uint64{140_000, 90_000, 0}}); err != nil {
		t.Fatal(err)
	}
	if got := (fullEdges{last: 200_000, near: 100_000}).old(); got != 100_000 {
		t.Errorf("routing border %d, want 100000", got)
	}
}

func TestFullReaderServedRush(t *testing.T) {
	at := time.Unix(1000, 0)
	m := newFullOldMail(0, 3300, 4_000_000, func(string, string) {})
	request := fullOldRequest{SID: "present000001", Listed: []uint64{10}, Whole: true, Old: 20, Last: 100, Mailbox: "first"}
	m.ask(at, 1, request, func(fullOldAnswer) {})
	w := m.sessions[1]
	w.page = []fullOldCopy{{fullText: fullText{Number: 10}}}
	m.answersPage(at, w)
	m.came = nil
	m.drop(w)
	m.ask(at.Add(59*time.Second), 1, request, func(fullOldAnswer) {})
	if len(m.came) != 0 {
		t.Fatal("a session served within a minute counts as new")
	}
	m.drop(m.sessions[1])
	m.ask(at.Add(time.Minute), 1, request, func(fullOldAnswer) {})
	if len(m.came) != 1 {
		t.Fatal("a session not served for a minute does not count as new")
	}
}

func TestFullReaderOrderedSessions(t *testing.T) {
	at := time.Unix(1000, 0)
	m := newFullOldMail(0, 3300, 4_000_000, func(string, string) {})
	for session := 1; session <= 217; session++ {
		m.ask(at, session, fullOldRequest{SID: mSID(session), Listed: []uint64{uint64(session * 10)}, Whole: true, Old: 10_000, Last: 10_000, Mailbox: "first"}, func(fullOldAnswer) {})
	}
	work := m.work(at.Add(16 * time.Second))
	if work.from != 10 || work.until != 1000 || work.count != 991 {
		t.Fatalf("first work %+v, want 10 through 1000", work)
	}
	m.brought(at.Add(16*time.Second), work, []fullOldRead{{session: 1, text: fullText{Number: 10}}}, 10, 1)
	if next := m.wanted(work.way); next != 20 {
		t.Fatalf("next number %d, want 20", next)
	}
	m.tick(at.Add(46 * time.Second))
	if len(m.sessions) != 0 || len(m.due.all) != 0 || m.nears.riding != nil || m.nears.waiting != nil {
		t.Fatalf("expired sessions remain: %d, %d", len(m.sessions), len(m.due.all))
	}
}

func mSID(session int) string { return fullConfigOf(1, 1, 1).name(session) }

func TestFullReaderOrderUpdates(t *testing.T) {
	random := rand.New(rand.NewPCG(4, 2))
	var root *fullOldOrder
	nodes := make([]fullOldOrder, 300)
	for i := range nodes {
		nodes[i] = fullOldOrder{waiting: &fullOldSession{session: i + 1, missing: []uint64{uint64(i + 1)}}, number: uint64(i + 1), next: uint64(i + 1), highest: uint64(i + 1), first: time.Unix(int64(i+1), 0)}
		root = fullOrderPut(root, &nodes[i])
	}
	for _, i := range random.Perm(len(nodes)) {
		if first := fullOrderFirst(root); first == nil {
			t.Fatal("ordered sessions disappeared before their removal")
		}
		root = fullOrderTake(root, &nodes[i])
		for limit := uint64(1); limit <= 300; limit += 37 {
			want := uint64(0)
			for j := range nodes {
				if nodes[j].waiting != nil && j != i && nodes[j].number <= limit {
					want = max(want, nodes[j].number)
				}
			}
			if got := fullOrderThrough(root, limit); got != want {
				t.Fatalf("after removing %d through %d: %d, want %d", i+1, limit, got, want)
			}
		}
		nodes[i].waiting = nil
	}
	if root != nil {
		t.Fatal("the final ordered session remains")
	}
}

func TestFullReaderSameDecisions(t *testing.T) {
	at := time.Unix(1000, 0)
	m := newFullOldMail(700, 50, 1000, func(string, string) {})
	scan := newFullScanMail(700, 50, 1000, func(string, string) {})
	got, want := map[int][]fullOldAnswer{}, map[int][]fullOldAnswer{}
	answer := func(all map[int][]fullOldAnswer, session int) func(fullOldAnswer) {
		return func(page fullOldAnswer) {
			if page.RetryAfter != 0 {
				page.RetryAfter = 1
			}
			all[session] = append(all[session], page)
		}
	}
	ask := func(now time.Time, session int) {
		after := uint64(0)
		if w := m.sessions[session]; w != nil {
			after = max(w.after, w.sent)
		}
		var listed []uint64
		for number := uint64(session + 9*240); number > after; number -= 240 {
			listed = append(listed, number)
			if number <= 240 {
				break
			}
		}
		request := fullOldRequest{SID: mSID(session), After: after, Listed: listed, Whole: true, Old: 2401, Last: 2400, Mailbox: "first"}
		m.ask(now, session, request, answer(got, session))
		scan.ask(now, session, request, answer(want, session))
	}
	for session := 1; session <= 180; session++ {
		ask(at, session)
	}
	random := rand.New(rand.NewPCG(8, 5))
	for step := range 700 {
		now := at.Add(time.Duration(step) * 100 * time.Millisecond)
		if step < 600 {
			ask(now, 1+random.IntN(240))
		}
		m.tick(now)
		scan.tick(now)
		work, former := m.work(now), scan.work(now)
		if work.from != former.from || work.until != former.until || work.count != former.count || m.ways != scan.ways {
			t.Fatalf("step %d: indexed %+v, original %+v, ways %d/%d", step, work, former, m.ways, scan.ways)
		}
		if work.count != 0 {
			through := min(uint64(2400), work.from+uint64(work.count)-1)
			var reads []fullOldRead
			var oldReads []fullScanRead
			for number := work.from; number <= through; number++ {
				session := int((number-1)%240) + 1
				text := fullText{Number: number, Before: number - min(number, 240)}
				reads = append(reads, fullOldRead{session, text})
				oldReads = append(oldReads, fullScanRead{session, text})
			}
			m.brought(now, work, reads, through, 1)
			scan.brought(now, former, oldReads, through, 1)
		}
		m.answering, scan.answering = 0, 0
		if m.held != scan.held || len(m.sessions) != len(scan.sessions) || !reflect.DeepEqual(got, want) {
			t.Fatalf("step %d: held %d/%d, sessions %d/%d, answers equal %t", step, m.held, scan.held, len(m.sessions), len(scan.sessions), reflect.DeepEqual(got, want))
		}
		for session, w := range m.sessions {
			old := scan.sessions[session]
			rides := w.rides || w.order.owner != nil && w.order.generation <= w.order.owner.generation
			if old == nil || !slices.Equal(w.missing, old.missing) || w.needs() != old.needs() || w.needs() != 0 && rides != old.rides || w.sent != old.sent || w.after != old.after || fmt.Sprint(w.ready, w.page, w.aside) != fmt.Sprint(old.ready, old.page, old.aside) {
				t.Fatalf("step %d: session %d differs", step, session)
			}
		}
		clear(got)
		clear(want)
	}
}

func TestFullReaderPageRetry(t *testing.T) {
	at := time.Unix(1000, 0)
	m := newFullOldMail(0, 3300, 4_000_000, func(string, string) {})
	pages := 0
	m.ask(at, 1, fullOldRequest{SID: mSID(1), Listed: []uint64{10}, Whole: true, Old: 20, Last: 100, Mailbox: "first"}, func(page fullOldAnswer) {
		if len(page.Texts) != 0 {
			pages++
		}
	})
	w := m.sessions[1]
	w.missing = nil
	w.ready = []fullOldCopy{{fullText: fullText{Number: 10}, at: at}}
	m.held = 1
	m.answering = int(fullOldHandsOut * fullOldInTime.Seconds())
	m.ordered(at, w)
	m.tick(at.Add(fullOldTick))
	m.answering = 0
	m.tick(at.Add(2 * fullOldTick))
	if pages != 1 {
		t.Fatalf("pages after the server has room: %d, want 1", pages)
	}
}

func TestFullConsumerTwoPulls(t *testing.T) {
	nc := fullRulesConn(t, fullRulesServer(t, true))
	c := fullConfigOf(0.004, 1, 1)
	js := fullRulesStreams(t, nc, c)
	fullChainOf(t, js, c, 3100)
	rows := newFullRows(t.TempDir(), "rules")
	defer rows.close()
	var right atomic.Bool
	right.Store(true)
	f := fullConsumerOf(nc, c, rows, &right)
	defer f.pulls.stop()
	for from := uint64(1); from <= 3000; from += 1000 {
		copies, through, err := f.copies(t.Context(), from, from+999, min(uint64(3100), from+1999), 1000)
		if err != nil || len(copies) != 1000 || through != from+999 {
			t.Fatalf("from %d: %d copies through %d: %v", from, len(copies), through, err)
		}
		for i, copy := range copies {
			if copy.number != from+uint64(i) {
				t.Fatalf("copy %d from %d has number %d", i, from, copy.number)
			}
		}
		if f.pulls.pending != min(1000, int(3100-through)) {
			t.Fatalf("from %d: %d requested copies remain", from, f.pulls.pending)
		}
	}
	if copies, through, err := f.copies(t.Context(), 101, 110, 110, 10); err != nil || len(copies) != 10 || through != 110 {
		t.Fatalf("after moving backward: %d copies through %d: %v", len(copies), through, err)
	}
	if f.pulls.pending != 0 {
		t.Fatalf("%d old requests remain after moving backward", f.pulls.pending)
	}
	if err := js.DeleteConsumer(t.Context(), plainMail, fullOldConsumer); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.copies(t.Context(), 111, 120, 120, 10); err == nil {
		t.Fatalf("deleted consumer: %v", err)
	}
}

func TestFullReaderEvenReturn(t *testing.T) {
	at := time.Unix(1000, 0)
	var early, late int
	for range 21_700 {
		asked := fullReturnAsk(at, 200*time.Second)
		if asked.Before(at) || !asked.Before(at.Add(200*time.Second)) {
			t.Fatalf("a session asks at %s, outside the 200-second return", asked)
		}
		if asked.Before(at.Add(100 * time.Second)) {
			early++
		} else {
			late++
		}
	}
	if early < 10_000 || late < 10_000 {
		t.Fatalf("return has %d sessions before 100 s and %d after it", early, late)
	}
	if got := fullReturnAsk(at, 0); !got.Equal(at) {
		t.Fatalf("unspread return at %s, want %s", got, at)
	}
	if got := fullReturnAsk(time.Time{}, 200*time.Second); !got.IsZero() {
		t.Fatalf("an ordinary connection has a scheduled return at %s", got)
	}
}
