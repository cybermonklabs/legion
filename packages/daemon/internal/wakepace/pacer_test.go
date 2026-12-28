package wakepace

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type paceClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*paceTimer
	armed  int
}

type paceTimer struct {
	at    time.Time
	order int
	f     func()
	fired bool
}

func newPaceClock() *paceClock { return &paceClock{now: origin} }

func (c *paceClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *paceClock) At(at time.Time, f func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.armed++
	c.timers = append(c.timers, &paceTimer{at: at, order: c.armed, f: f})
}

func (c *paceClock) advance(d time.Duration) { c.move(d, false) }

func (c *paceClock) late(d time.Duration) { c.move(d, true) }

func (c *paceClock) move(d time.Duration, late bool) {
	c.mu.Lock()
	until := c.now.Add(d)
	if late {
		c.now = until
	}
	c.mu.Unlock()
	for {
		c.mu.Lock()
		var next *paceTimer
		for _, timer := range c.timers {
			if timer.fired || timer.at.After(until) {
				continue
			}
			if next == nil || timer.at.Before(next.at) || (timer.at.Equal(next.at) && timer.order < next.order) {
				next = timer
			}
		}
		if next == nil {
			c.now = until
			c.timers = slices.DeleteFunc(c.timers, func(t *paceTimer) bool { return t.fired })
			c.mu.Unlock()
			return
		}
		next.fired = true
		if next.at.After(c.now) {
			c.now = next.at
		}
		c.mu.Unlock()
		next.f()
	}
}

func (c *paceClock) waitingTimers() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, timer := range c.timers {
		if !timer.fired {
			n++
		}
	}
	return n
}

func newPacer(perMinute, burst int) (*Pacer, *paceClock) {
	clock := newPaceClock()
	return NewPacer(New(perMinute, burst, nil), clock.Now, clock.At), clock
}

func turnAt(k int) time.Time { return origin.Add(time.Duration(k) * interval) }

func message(i int) string { return fmt.Sprintf("message %d", i) }

func other(i int) string { return fmt.Sprintf("other %d", i) }

func queueOf(name string) Queue {
	if strings.HasPrefix(name, "message") {
		return First
	}
	return Second
}

type entry struct {
	name string
	let  Let
}

func out(name string, q Queue, k, turns int) entry {
	return entry{name, Let{At: turnAt(k), Queue: q, Turns: turns}}
}

func (e entry) String() string {
	return fmt.Sprintf("%s out of %s at +%s after %d turns", e.name, e.let.Queue, e.let.At.Sub(origin), e.let.Turns)
}

func sameLet(a, b Let) bool { return a.At.Equal(b.At) && a.Queue == b.Queue && a.Turns == b.Turns }

type letLog struct {
	mu  sync.Mutex
	out []entry
}

func (g *letLog) add(name string, let Let) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.out = append(g.out, entry{name, let})
}

func (g *letLog) join(p *Pacer, q Queue, name string) *Place {
	pl := p.Join(q)
	if let, ok := pl.Bind(func(let Let) { g.add(name, let) }); ok {
		g.add(name, let)
	}
	return pl
}

func (g *letLog) entries() []entry {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.out)
}

func (g *letLog) check(t *testing.T, want []entry) {
	t.Helper()
	got := g.entries()
	for i := range max(len(got), len(want)) {
		switch {
		case i >= len(got):
			t.Fatalf("let-out %d: none, want %s (%d let-outs, want %d)", i, want[i], len(got), len(want))
		case i >= len(want):
			t.Fatalf("let-out %d: %s, want none (%d let-outs, want %d)", i, got[i], len(got), len(want))
		case got[i].name != want[i].name || !sameLet(got[i].let, want[i].let):
			t.Fatalf("let-out %d: %s, want %s", i, got[i], want[i])
		}
	}
}

func TestAPlaceOnAnIdlePacerIsLetOutAtOnce(t *testing.T) {
	p, clock := newPacer(rate, 1)
	pl := p.Join(Second)
	want := Let{At: origin, Queue: Second}
	if let, ok := pl.Let(); !ok || !sameLet(let, want) {
		t.Fatalf("Let() of the first place on an idle pacer = %s, %t, want %s, true", entry{"it", let}, ok, entry{"it", want})
	}
	let, ok := pl.Bind(func(Let) { t.Error("the release of a place let out at its Join was called") })
	if !ok || !sameLet(let, want) {
		t.Fatalf("Bind of a place let out at its Join = %s, %t, want %s, true", entry{"it", let}, ok, entry{"it", want})
	}
	if at := pl.Estimate(); !at.Equal(origin) {
		t.Errorf("Estimate of a place let out at %s = %s", origin, at)
	}
	if n := clock.waitingTimers(); n != 0 {
		t.Fatalf("the pacer armed %d timers for a place it let out at once, want none", n)
	}

	next := p.Join(First)
	if let, ok := next.Let(); ok {
		t.Fatalf("the second place was let out at once (%s), want it to wait a turn", entry{"it", let})
	}
	clock.advance(interval)
	want = Let{At: turnAt(1), Queue: First, Turns: 1}
	if let, ok := next.Let(); !ok || !sameLet(let, want) {
		t.Fatalf("Let() of the second place = %s, %t, want %s, true", entry{"it", let}, ok, entry{"it", want})
	}
}

func TestAMessagePlaceGoesAheadOfTwentyWaitingOthers(t *testing.T) {
	p, clock := newPacer(rate, 1)
	var log letLog
	log.join(p, Second, "spent")
	for i := range 20 {
		log.join(p, Second, other(i))
	}
	log.join(p, First, message(0))
	clock.advance(21 * interval)

	want := []entry{out("spent", Second, 0, 0), out(message(0), First, 1, 1)}
	for i := range 20 {
		want = append(want, out(other(i), Second, i+2, i+2))
	}
	log.check(t, want)
}

func TestMessagePlacesKeepTheirOrderTheShareAndTheRate(t *testing.T) {
	p, clock := newPacer(rate, 1)
	var log letLog
	log.join(p, Second, "spent")
	for i := range 20 {
		log.join(p, Second, other(i))
	}
	for i := range 8 {
		log.join(p, First, message(i))
	}
	clock.advance(28 * interval)

	order := []string{
		message(0), message(1), message(2), other(0),
		message(3), message(4), message(5), other(1),
		message(6), message(7),
	}
	for i := 2; i < 20; i++ {
		order = append(order, other(i))
	}
	want := []entry{out("spent", Second, 0, 0)}
	for k, name := range order {
		want = append(want, out(name, queueOf(name), k+1, k+1))
	}
	log.check(t, want)

	got := log.entries()
	for i := 1; i < len(got); i++ {
		if gap := got[i].let.At.Sub(got[i-1].let.At); gap < interval {
			t.Errorf("%s came %s after the let-out before it, want at least %s", got[i], gap, interval)
		}
	}
	for _, e := range got {
		var k int
		if _, err := fmt.Sscanf(e.name, "message %d", &k); err != nil {
			continue
		}
		if bound := k + 2 + k/3; e.let.Turns > bound {
			t.Errorf("%s, want within %d turns", e, bound)
		}
	}
}

func TestAnOtherQueueThatFillsAfterAMessageRunGetsOneTurnNotARow(t *testing.T) {
	p, clock := newPacer(rate, 1)
	var log letLog
	for i := range 20 {
		log.join(p, First, message(i))
	}
	clock.advance(10 * interval)
	for i := range 4 {
		log.join(p, Second, other(i))
	}
	clock.advance(13 * interval)

	want := []entry{out(message(0), First, 0, 0)}
	for i := 1; i <= 10; i++ {
		want = append(want, out(message(i), First, i, i))
	}
	order := []string{
		other(0), message(11), message(12), message(13),
		other(1), message(14), message(15), message(16),
		other(2), message(17), message(18), message(19),
		other(3),
	}
	for k, name := range order {
		turn, turns := 11+k, 11+k
		if queueOf(name) == Second {
			turns -= 10
		}
		want = append(want, out(name, queueOf(name), turn, turns))
	}
	log.check(t, want)
}

func TestLeaveGivesItsTurnToTheNextHead(t *testing.T) {
	p, clock := newPacer(rate, 1)
	var log letLog
	log.join(p, Second, "spent")
	a := log.join(p, Second, "a")
	b := log.join(p, Second, "b")
	c := log.join(p, Second, "c")
	log.join(p, Second, "d")
	a.Leave()
	c.Leave()
	clock.advance(2 * interval)
	log.check(t, []entry{out("spent", Second, 0, 0), out("b", Second, 1, 1), out("d", Second, 2, 2)})

	for name, pl := range map[string]*Place{"a": a, "c": c} {
		pl.Leave()
		if let, ok := pl.Let(); ok {
			t.Errorf("Let() of %s, which left, = %s, true", name, entry{name, let})
		}
		if _, ok := pl.Bind(func(Let) { t.Errorf("the release of %s, which left, was called", name) }); ok {
			t.Errorf("Bind of %s, which left, = true", name)
		}
		if pl.Mark() {
			t.Errorf("Mark of %s, which left, = true", name)
		}
		if at := pl.Estimate(); !at.IsZero() {
			t.Errorf("Estimate of %s, which left, = %s, want the zero time", name, at)
		}
	}
	b.Leave()
	if _, ok := b.Let(); !ok {
		t.Fatalf("a Leave of b, let out already, undid its let-out")
	}

	e := log.join(p, Second, "e")
	e.Leave()
	clock.advance(interval / 2)
	log.join(p, Second, "f")
	clock.advance(interval / 2)
	g := log.join(p, Second, "g")
	g.Leave()
	clock.advance(interval)
	log.join(p, Second, "h")
	clock.advance(interval)
	log.check(t, []entry{
		out("spent", Second, 0, 0), out("b", Second, 1, 1), out("d", Second, 2, 2),
		out("f", Second, 3, 1), out("h", Second, 5, 1),
	})
}

func TestALeaveCountsForEveryPlaceTheShareLetsOutAfterIt(t *testing.T) {
	p, _ := newPacer(rate, 1)
	p.Join(Second)
	s1 := p.Join(Second)
	a, b, c := p.Join(First), p.Join(First), p.Join(First)
	leaving := p.Join(First)
	f5 := p.Join(First)
	s2 := p.Join(Second)
	wantLeft := func(t *testing.T, want map[string]int, places map[string]*Place) {
		t.Helper()
		for name, pl := range places {
			if _, left := pl.Waited(); left != want[name] {
				t.Errorf("%s counts %d leaves ahead of it, want %d", name, left, want[name])
			}
		}
	}
	places := map[string]*Place{"a": a, "b": b, "c": c, "s1": s1, "f5": f5, "s2": s2}

	leaving.Leave()
	wantLeft(t, map[string]int{"f5": 1, "s2": 1}, places)
	s1.Leave()
	delete(places, "s1")
	wantLeft(t, map[string]int{"f5": 2, "s2": 2}, places)
}

func TestAJoinCountsAPassOnlyForThePlacesItNowGoesAheadOf(t *testing.T) {
	p, _ := newPacer(rate, 1)
	p.Join(Second)
	s1, s2 := p.Join(Second), p.Join(Second)
	p.Join(First)
	p.Join(First)
	p.Join(First)
	f4 := p.Join(First)
	if got := f4.Passes(); got != 1 {
		t.Errorf("f4 passes %d places, want 1: s1 still goes before it on the second queue's turn", got)
	}
	if passed, _ := s1.Waited(); passed != 3 {
		t.Errorf("s1 counts %d wakes passing it, want 3, f1 to f3", passed)
	}
	if passed, _ := s2.Waited(); passed != 4 {
		t.Errorf("s2 counts %d wakes passing it, want 4, f1 to f4", passed)
	}

	m := p.Join(Second)
	if got := m.Passes(); got != 0 {
		t.Errorf("m, joined at the back of the second queue after every message place, passes %d places, want 0", got)
	}
	if !m.Mark() {
		t.Fatal("Mark of m, waiting in the second queue, = false")
	}
	if got := m.Passes(); got != 1 {
		t.Errorf("m passes %d places after its mark, want 1, s2", got)
	}
	if passed, _ := s2.Waited(); passed != 5 {
		t.Errorf("s2 counts %d wakes passing it, want 5, f1 to f4 and m", passed)
	}
	if passed, _ := s1.Waited(); passed != 3 {
		t.Errorf("s1 counts %d wakes passing it, want 3: it is let out before m as before", passed)
	}
}

func TestAMarkCountsALeaveForEachPlaceThatNowGoesOutBeforeIt(t *testing.T) {
	p, _ := newPacer(rate, 1)
	p.Join(Second)
	s1, s2 := p.Join(Second), p.Join(Second)
	f1, f2, f3 := p.Join(First), p.Join(First), p.Join(First)

	if !s1.Mark() {
		t.Fatal("Mark of s1, waiting in the second queue, = false")
	}
	if !s2.Before(s1) {
		t.Fatal("s1's mark did not put s2 ahead of it")
	}
	type counts struct{ passes, passed, left int }
	for _, c := range []struct {
		name string
		pl   *Place
		want counts
	}{
		{"s1", s1, counts{passed: 3}},
		{"s2", s2, counts{passed: 3, left: 1}},
		{"f1", f1, counts{passes: 2}},
		{"f2", f2, counts{passes: 2}},
		{"f3", f3, counts{passes: 2}},
	} {
		passed, left := c.pl.Waited()
		if got := (counts{c.pl.Passes(), passed, left}); got != c.want {
			t.Errorf("%s counts %+v after s1's mark, want %+v", c.name, got, c.want)
		}
	}
}

func TestMarkMovesAnOtherPlaceToTheBackOfTheMessageQueue(t *testing.T) {
	p, clock := newPacer(rate, 1)
	var log letLog
	log.join(p, Second, "spent")
	log.join(p, Second, other(0))
	log.join(p, Second, other(1))
	marked := log.join(p, Second, other(2))
	first := log.join(p, First, message(0))
	log.join(p, First, message(1))

	if !marked.Mark() {
		t.Fatalf("Mark of %s, waiting in %s, = false", other(2), Second)
	}
	if q := marked.Queue(); q != First {
		t.Fatalf("the marked place waits in %s, want %s", q, First)
	}
	if marked.Mark() {
		t.Errorf("a second Mark of %s = true, want false", other(2))
	}
	if first.Mark() {
		t.Errorf("Mark of %s, waiting in %s, = true, want false", message(0), First)
	}
	clock.advance(5 * interval)
	log.check(t, []entry{
		out("spent", Second, 0, 0),
		out(message(0), First, 1, 1), out(message(1), First, 2, 2), out(other(2), First, 3, 3),
		out(other(0), Second, 4, 4), out(other(1), Second, 5, 5),
	})
	if marked.Mark() {
		t.Errorf("Mark of %s, let out, = true, want false", other(2))
	}
}

func TestEstimateIsTheMomentAWaitingPlaceIsLetOut(t *testing.T) {
	p, clock := newPacer(rate, 1)
	var log letLog
	log.join(p, First, "spent message")
	var names []string
	places := map[string]*Place{}
	messages, others := 0, 0
	for i := range 28 {
		name := other(others)
		if i%3 == 1 && messages < 8 {
			name, messages = message(messages), messages+1
		} else {
			others++
		}
		names = append(names, name)
		places[name] = log.join(p, queueOf(name), name)
	}

	estimates := map[string]time.Time{}
	for _, name := range names {
		estimates[name] = places[name].Estimate()
	}
	for _, a := range names {
		for _, b := range names {
			if got, want := places[a].Before(places[b]), estimates[a].Before(estimates[b]); got != want {
				t.Fatalf("%s.Before(%s) = %t, want %t from their estimates %s and %s",
					a, b, got, want, estimates[a].Sub(origin), estimates[b].Sub(origin))
			}
		}
	}

	clock.advance(5 * interval)
	for _, name := range names {
		pl := places[name]
		if _, ok := pl.Let(); ok {
			continue
		}
		if at := pl.Estimate(); !at.Equal(estimates[name]) {
			t.Errorf("halfway, Estimate of %s = +%s, want +%s as at the start", name, at.Sub(origin), estimates[name].Sub(origin))
		}
	}

	clock.advance(23 * interval)
	got := log.entries()
	if len(got) != 29 {
		t.Fatalf("%d let-outs, want 29", len(got))
	}
	for _, e := range got[1:] {
		if !e.let.At.Equal(estimates[e.name]) {
			t.Errorf("%s, estimated at +%s", e, estimates[e.name].Sub(origin))
		}
	}
}

func TestBindAfterTheLetOutReturnsTheLet(t *testing.T) {
	p, clock := newPacer(rate, 1)
	p.Join(Second)
	pl := p.Join(Second)
	clock.advance(interval)

	want := Let{At: turnAt(1), Queue: Second, Turns: 1}
	let, ok := pl.Bind(func(Let) { t.Error("the release of a place bound after its let-out was called") })
	if !ok || !sameLet(let, want) {
		t.Fatalf("Bind after the let-out = %s, %t, want %s, true", entry{"it", let}, ok, entry{"it", want})
	}
	if let, ok := pl.Let(); !ok || !sameLet(let, want) {
		t.Fatalf("Let() after the let-out = %s, %t, want %s, true", entry{"it", let}, ok, entry{"it", want})
	}
}

func TestBindAgainReplacesTheRelease(t *testing.T) {
	p, clock := newPacer(rate, 1)
	p.Join(Second)
	pl := p.Join(Second)
	if _, ok := pl.Bind(func(Let) { t.Error("the release a second Bind replaced was called") }); ok {
		t.Fatalf("the first Bind of a waiting place = true")
	}
	var got []Let
	if _, ok := pl.Bind(func(let Let) { got = append(got, let) }); ok {
		t.Fatalf("the second Bind of a waiting place = true")
	}
	clock.advance(interval)
	want := Let{At: turnAt(1), Queue: Second, Turns: 1}
	if len(got) != 1 || !sameLet(got[0], want) {
		t.Fatalf("the second release was called with %v, want once with %s", got, entry{"it", want})
	}

	left := p.Join(Second)
	left.Leave()
	if _, ok := left.Bind(func(Let) { t.Error("the release bound after a Leave was called") }); ok {
		t.Fatalf("Bind after a Leave = true")
	}
	clock.advance(interval)
}

func TestABurstOfTwoLetsTwoOutAtOnceAndThenPaces(t *testing.T) {
	p, clock := newPacer(rate, 2)
	var log letLog
	for i := range 5 {
		log.join(p, Second, other(i))
	}
	clock.advance(3 * interval)
	log.check(t, []entry{
		out(other(0), Second, 0, 0), out(other(1), Second, 0, 0),
		out(other(2), Second, 1, 1), out(other(3), Second, 2, 2), out(other(4), Second, 3, 3),
	})
}

func TestALateTurnLetsOutOnePlaceForEachTokenTheBucketRefilled(t *testing.T) {
	p, clock := newPacer(rate, 2)
	var log letLog
	for i := range 6 {
		log.join(p, Second, other(i))
	}
	clock.late(5 * interval)
	clock.advance(interval)
	log.check(t, []entry{
		out(other(0), Second, 0, 0), out(other(1), Second, 0, 0),
		out(other(2), Second, 5, 1), out(other(3), Second, 5, 2), out(other(4), Second, 5, 3),
		out(other(5), Second, 6, 4),
	})
}

func TestALateTurnReleasesEachPlaceOnATimerOfItsOwn(t *testing.T) {
	var mu sync.Mutex
	now := origin
	var armed []func()
	at := func(at time.Time, f func()) {
		mu.Lock()
		defer mu.Unlock()
		if at.After(now) {
			armed = append(armed, f)
			return
		}
		go f()
	}
	p := NewPacer(New(rate, 1, nil), func() time.Time { mu.Lock(); defer mu.Unlock(); return now }, at)
	p.Join(Second)
	a, b := p.Join(Second), p.Join(Second)
	bReleased, aReleased := make(chan struct{}), make(chan struct{})
	if _, out := a.Bind(func(Let) { <-bReleased; close(aReleased) }); out {
		t.Fatal("a was let out at its join, want it waiting behind the burst's place")
	}
	if _, out := b.Bind(func(Let) { close(bReleased) }); out {
		t.Fatal("b was let out at its join, want it waiting behind a")
	}

	mu.Lock()
	now = origin.Add(3 * interval)
	turns := armed
	armed = nil
	mu.Unlock()
	if len(turns) != 1 {
		t.Fatalf("%d turns armed while a and b wait, want the one pending turn", len(turns))
	}
	go turns[0]()
	select {
	case <-aReleased:
	case <-time.After(10 * time.Second):
		t.Fatal("a's release still waited for b's after 10s: the late turn released its places one after another on one goroutine")
	}
}

func TestPacingOffLetsEveryPlaceOutAtOnce(t *testing.T) {
	p, clock := newPacer(0, 1)
	var log letLog
	var want []entry
	for i := range 40 {
		name := other(i)
		if i%3 == 0 {
			name = message(i)
		}
		log.join(p, queueOf(name), name)
		want = append(want, out(name, queueOf(name), 0, 0))
	}
	log.check(t, want)
	if n := clock.waitingTimers(); n != 0 {
		t.Fatalf("the pacing off armed %d timers, want none", n)
	}
}

func TestAReleaseMayJoinAndLeave(t *testing.T) {
	p, clock := newPacer(rate, 1)
	var log letLog
	log.join(p, Second, "spent")
	a := p.Join(Second)
	log.join(p, Second, "b")
	c := log.join(p, Second, "c")
	a.Bind(func(let Let) {
		log.add("a", let)
		log.join(p, First, "a's follow-up")
		c.Leave()
	})

	done := make(chan struct{})
	go func() {
		defer close(done)
		clock.advance(3 * interval)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the turns had not ended after 10s: a release that calls back into the pacer deadlocked it")
	}
	log.check(t, []entry{
		out("spent", Second, 0, 0), out("a", Second, 1, 1),
		out("a's follow-up", First, 2, 1), out("b", Second, 3, 3),
	})
}

func TestConcurrentPlacesShareOneSchedule(t *testing.T) {
	const goroutines, each = 10, 5
	p, clock := newPacer(rate, 1)
	var log letLog
	places := make([]*Place, goroutines*each)
	var wg sync.WaitGroup
	for g := range goroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range each {
				pl := log.join(p, Queue(i%2), fmt.Sprintf("%d.%d", g, i))
				places[g*each+i] = pl
				if i%4 == 0 {
					pl.Mark()
				}
				pl.Estimate()
			}
		}()
	}
	testwait.Returns(t, "the 10 joining goroutines to end", wg.Wait)

	stop := make(chan struct{})
	var readers sync.WaitGroup
	for range 2 {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				for _, pl := range places {
					pl.Estimate()
					pl.Before(places[0])
					pl.Queue()
					pl.Let()
				}
			}
		}()
	}
	clock.advance(goroutines * each * interval)
	close(stop)
	testwait.Returns(t, "the 2 readers to end", readers.Wait)

	got := log.entries()
	if len(got) != goroutines*each {
		t.Fatalf("%d let-outs, want %d", len(got), goroutines*each)
	}
	seen := map[string]bool{}
	for k, e := range got {
		if seen[e.name] {
			t.Fatalf("%s was let out twice", e.name)
		}
		seen[e.name] = true
		if !e.let.At.Equal(turnAt(k)) {
			t.Fatalf("let-out %d: %s, want it at +%s", k, e, turnAt(k).Sub(origin))
		}
	}
}

func TestJoinedIsHowAPlaceStoodAtItsJoin(t *testing.T) {
	const late = interval / 2
	var now time.Time
	inline := false
	at := func(moment time.Time, f func()) {
		if inline {
			now = moment.Add(late)
			f()
		}
	}
	clock := func() time.Time { return now }
	wantJoined := func(what string, got Joined, ahead int, due time.Time) {
		t.Helper()
		if !got.Waited || got.Ahead != ahead || !got.Due.Equal(due) {
			t.Fatalf("%s joined as %+v, want it waiting %d turns ahead and due at %s", what, got, ahead, due)
		}
	}

	now = origin
	p := NewPacer(New(rate, 1, nil), clock, at)
	if burst := p.Join(Second).Joined(); burst != (Joined{}) {
		t.Fatalf("the place the burst let out at once joined as %+v, want it not waiting", burst)
	}
	head, behind := p.Join(Second), p.Join(Second)
	wantJoined("the head of the queue", head.Joined(), 0, origin.Add(interval))
	wantJoined("the place behind it", behind.Joined(), 1, origin.Add(2*interval))

	now, inline = origin, true
	p = NewPacer(New(rate, 1, nil), clock, at)
	p.Join(Second)
	early := p.Join(Second)
	let, out := early.Let()
	if !out || !let.At.Equal(origin.Add(interval+late)) || let.Turns != 1 {
		t.Fatalf("the place whose turn ran inside its Join is let out %t at %+v, want it let out a turn after its join, at +%s", out, let, interval+late)
	}
	wantJoined("the place let out before its Join returned", early.Joined(), 0, origin.Add(interval))
	if est := early.Estimate(); est.Equal(early.Joined().Due) {
		t.Fatalf("the let-out place estimates %s, its join's due time: the case reads nothing a later Estimate would not", est)
	}
}
