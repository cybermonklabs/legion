//go:build catchupload

package loadrun

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

// fullShelf is a mailbox in memory for the tests of the ways, with the records that fan-out keeps beside it. It
// counts what is asked of it.
type fullShelf struct {
	t    *testing.T
	ways *fullWays

	mu          sync.Mutex
	copies      map[uint64]fullCopy
	first, last uint64
	newest      map[int]uint64
	mailbox     string
	// takes is how long the read of a copy takes, and slow that of single ones.
	takes time.Duration
	slow  map[uint64]time.Duration
	// fails is the copies whose next read ends with an error that says nothing about them, and loses those whose
	// next read gets no answer.
	fails, loses map[uint64]bool
	// losesEdges has the next question for the mailbox's first and last number get no answer.
	losesEdges bool
	// meanwhile is called while the copy with a number is being read, without the lock.
	meanwhile func(number uint64)

	asked          map[uint64]int
	copyReads      int
	otherRequests  int
	underWay, most int
}

const fullShelfSession, fullShelfOther = 7, 8

func newFullShelf(t *testing.T) *fullShelf {
	s := &fullShelf{t: t, copies: map[uint64]fullCopy{}, first: 1, newest: map[int]uint64{}, mailbox: "first", takes: time.Millisecond, slow: map[uint64]time.Duration{}, fails: map[uint64]bool{}, loses: map[uint64]bool{}, asked: map[uint64]int{}}
	rows := newFullRows(t.TempDir(), "rules")
	t.Cleanup(rows.close)
	s.ways = newFullWays(fullConfigOf(0.01, 1, 1), fullNear, &plainReplica{slots: make(chan struct{}, plainHandlers)}, rows)
	s.ways.copyAt = func(ctx context.Context, _ string, number uint64) (fullCopy, error) {
		found, damaged, err := fullKept(ctx, number, 50*time.Millisecond, func(ctx context.Context) (fullCopy, error) { return s.get(ctx, number) }, func(ctx context.Context) (uint64, uint64, error) { return s.ways.bounds(ctx) })
		if damaged {
			err = fmt.Errorf("%w: %w", errFullAbsent, err)
		}
		return found, err
	}
	s.ways.bounds = func(ctx context.Context) (uint64, uint64, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.otherRequests++
		if s.losesEdges {
			s.losesEdges = false
			s.mu.Unlock()
			<-ctx.Done()
			s.mu.Lock()
			return 0, 0, ctx.Err()
		}
		return s.first, s.last, nil
	}
	s.ways.newest = func(_ context.Context, request fullReadRequest) (uint64, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.otherRequests++
		return s.newest[must(s.ways.c.index(request.SID))], nil
	}
	s.ways.mailbox = func(context.Context, int) (string, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.otherRequests++
		return s.mailbox, nil
	}
	return s
}

func (s *fullShelf) get(ctx context.Context, number uint64) (fullCopy, error) {
	s.mu.Lock()
	s.asked[number]++
	s.copyReads++
	s.underWay++
	s.most = max(s.most, s.underWay)
	takes, meanwhile := s.takes, s.meanwhile
	if slow := s.slow[number]; slow != 0 {
		takes = slow
	}
	s.mu.Unlock()
	fullSleep(ctx, takes)
	if meanwhile != nil {
		meanwhile(number)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.underWay--
	if s.loses[number] {
		delete(s.loses, number)
		s.mu.Unlock()
		<-ctx.Done()
		s.mu.Lock()
	}
	if ctx.Err() != nil {
		return fullCopy{}, ctx.Err()
	}
	if s.fails[number] {
		delete(s.fails, number)
		return fullCopy{}, errors.New("the server is not there")
	}
	found, ok := s.copies[number]
	if !ok || number < s.first || number > s.last {
		return fullCopy{}, errPlainNoCopy
	}
	return found, nil
}

// store adds one copy for each of sessions, which names the session's last one, and answers their numbers.
func (s *fullShelf) store(rights string, sessions ...int) (numbers []uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, session := range sessions {
		s.last++
		s.copies[s.last] = fullCopy{fullStored{number: s.last, at: time.Now().UnixNano(), session: int32(session), message: s.last, before: s.newest[session], rights: rights}, fullBody(s.last, time.Now(), 100)}
		s.newest[session] = s.last
		numbers = append(numbers, s.last)
	}
	return numbers
}

// mail stores count copies for the session of the tests with one for another session after each.
func (s *fullShelf) mail(count int) (numbers []uint64) {
	for range count {
		numbers = append(numbers, s.store("a", fullShelfSession, fullShelfOther)[0])
	}
	return numbers
}

// counted is how many reads of copies and how many other requests there were, also while some are under way.
func (s *fullShelf) counted() (copyReads, otherRequests int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.copyReads, s.otherRequests
}

// oneMore has one copy more come while the copy last is read for the first time from now on.
func (s *fullShelf) oneMore(last uint64) (meanwhile func(number uint64)) {
	var once sync.Once
	return func(number uint64) {
		if number == last {
			once.Do(func() { s.mail(1) })
		}
	}
}

// restore has the mailbox end with the copy last again, and fan-out's numbers with it. Its identity stays,
// since nobody has seen the loss yet.
func (s *fullShelf) restore(last uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for number := last + 1; number <= s.last; number++ {
		delete(s.copies, number)
	}
	s.last = last
	clear(s.newest)
	for number := uint64(1); number <= last; number++ {
		s.newest[int(s.copies[number].session)] = number
	}
}

// behind is the numbers of the copies of the session of the tests behind place.
func (s *fullShelf) behind(place uint64) (numbers []uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for number := place + 1; number <= s.last; number++ {
		if found, ok := s.copies[number]; ok && found.session == fullShelfSession {
			numbers = append(numbers, number)
		}
	}
	return numbers
}

// ask is one request to the way alone, as a replica admits it.
func (s *fullShelf) ask(session int, place, reach uint64) (page fullWayPage, err error) {
	return s.request(session, place, reach, s.ways.page)
}

func (s *fullShelf) request(session int, place, reach uint64, serve func(ctx context.Context, request fullReadRequest, place, newest uint64) (fullWayPage, error)) (page fullWayPage, err error) {
	ctx, stop := context.WithTimeout(context.Background(), plainAskWait)
	defer stop()
	replica := s.ways.replica
	select {
	case replica.slots <- struct{}{}:
	case <-ctx.Done():
		return fullWayPage{notYet: true}, nil
	}
	replica.held.Add(1)
	defer func() {
		replica.held.Add(-1)
		<-replica.slots
	}()
	request := fullReadRequest{SID: s.ways.c.name(session), Have: place, Reach: reach}
	newest, err := s.ways.newest(ctx, request)
	if err != nil {
		return page, err
	}
	if page, err = serve(ctx, request, place, newest); err != nil {
		return page, err
	}
	// The reader of old copies can have nothing for a session yet but the loss of the oldest ones. A walk goes on until it has a copy.
	onlyLoss := page.read && page.gone != 0
	if page.notYet && (page.more || len(page.texts) != 0 || page.gone != 0) || !page.notYet && page.more && len(page.texts) == 0 && !onlyLoss || page.more && page.wait != 0 {
		s.t.Errorf("a page says %+v", page)
	}
	return page, nil
}

// drain asks as a session does until it has all, and answers what it got and the last copy that it was told
// has gone.
func (s *fullShelf) drain(session int, place uint64) (got []uint64, gone uint64) {
	for range 1000 {
		page, err := s.ask(session, place, 0)
		if err != nil {
			s.t.Errorf("the session gets %v after %d copies", err, len(got))
			return got, gone
		}
		if page.notYet {
			time.Sleep(fullRetryAfter)
			continue
		}
		if page.gone != 0 {
			gone, place = page.gone, page.gone
		}
		for _, text := range page.texts {
			got, place = append(got, text.Number), text.Number
		}
		if !page.more {
			return got, gone
		}
	}
	s.t.Error("the session does not come to its end")
	return got, gone
}

func (s *fullShelf) want(name string, got, want []uint64) {
	s.t.Helper()
	if !slices.Equal(got, want) {
		s.t.Errorf("%s: the session got %d copies, want %d: %v and not %v", name, len(got), len(want), got, want)
	}
}

// firstPage has the session of the tests take its first page of numbers, so that the way to the others is kept,
// and answers its place then.
func (s *fullShelf) firstPage(numbers []uint64) (place uint64) {
	s.t.Helper()
	return s.firstPageOf(fullShelfSession, numbers)
}

func (s *fullShelf) firstPageOf(session int, numbers []uint64) (place uint64) {
	s.t.Helper()
	for {
		page, err := s.ask(session, 0, 0)
		if err != nil {
			s.t.Fatal(err)
		}
		if page.notYet {
			time.Sleep(fullRetryAfter)
			continue
		}
		if len(page.texts) != plainPageMax || !page.more {
			s.t.Fatalf("the first page has %d copies, and says that there are more: %t", len(page.texts), page.more)
		}
		return numbers[plainPageMax-1]
	}
}

// TestFullWayChain has the mailbox restored between two pages, with other copies under the kept numbers and its
// old identity. The session gets the copies that the mailbox has then, each of them.
func TestFullWayChain(t *testing.T) {
	const own, other = fullShelfSession, fullShelfOther
	for _, row := range []struct {
		name string
		// keeps is how many copies behind the session's place the restored mailbox still has.
		keeps  uint64
		stores func(s *fullShelf)
	}{
		{"the kept numbers are those of another session", 0, func(s *fullShelf) {
			for range 50 {
				s.store("a", own, other)
			}
		}},
		{"a later one names a copy that is not kept", 10, func(s *fullShelf) {
			for range 90 {
				s.store("a", own)
			}
		}},
		{"the oldest one names a copy behind the session's place", 1, func(s *fullShelf) {
			for range 50 {
				s.store("a", own, other)
			}
		}},
	} {
		synctest.Test(t, func(t *testing.T) {
			s := newFullShelf(t)
			place := s.firstPage(s.mail(150))
			if row.keeps == 1 {
				// The copy after the place is the session's own then, and so are those under the kept numbers.
				s.restore(place)
				s.store("a", own)
			} else {
				s.restore(place + row.keeps)
			}
			row.stores(s)
			got, gone := s.drain(own, place)
			s.want(row.name, got, s.behind(place))
			if gone != 0 {
				t.Errorf("%s: the session is told that copy %d has gone", row.name, gone)
			}
		})
	}
	synctest.Test(t, func(t *testing.T) {
		s := newFullShelf(t)
		place := s.firstPage(s.mail(150))
		s.meanwhile = func(uint64) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.mailbox = "second"
		}
		if page, err := s.ask(own, place, 0); err != nil || len(page.texts) != 50 {
			t.Errorf("the mailbox is another one while a page is read: %+v, %v", page, err)
		}
		if kept := s.ways.of(s.ways.c.name(own)); kept.mailbox != "second" {
			t.Errorf("a page went out by the numbers of the mailbox %q, and its copies are of the second", kept.mailbox)
		}
	})
}

// TestFullWayHole has nothing stand under a kept number: a session is told of a gap only where the mailbox
// begins behind it, and then its other numbers stay.
func TestFullWayHole(t *testing.T) {
	for _, waits := range []time.Duration{0, 2 * time.Second} {
		synctest.Test(t, func(t *testing.T) {
			s := newFullShelf(t)
			numbers := s.mail(150)
			place := s.firstPage(numbers)
			reads := s.copyReads
			s.first = numbers[110]
			time.Sleep(waits)
			got, gone := s.drain(fullShelfSession, place)
			s.want("the oldest copies have left", got, numbers[110:])
			if gone != numbers[109] {
				t.Errorf("the session is told that copy %d is the last one that has gone, and it is %d", gone, numbers[109])
			}
			if more := s.copyReads - reads; more > 50 {
				t.Errorf("%d reads of copies for the last 50 numbers, so the way began anew", more)
			}
		})
	}
	synctest.Test(t, func(t *testing.T) {
		s := newFullShelf(t)
		numbers := s.mail(150)
		s.first = numbers[110]
		got, gone := s.drain(fullShelfSession, 0)
		s.want("the way comes to copies that have left", got, numbers[110:])
		if gone != numbers[109] {
			t.Errorf("the session is told that copy %d is the last one that has gone, and it is %d", gone, numbers[109])
		}
	})
	synctest.Test(t, func(t *testing.T) {
		s := newFullShelf(t)
		numbers := s.mail(150)
		place := s.firstPage(numbers)
		s.first = s.last + 1
		later := s.mail(5)
		time.Sleep(2 * time.Second)
		got, gone := s.drain(fullShelfSession, place)
		s.want("every kept copy has left", got, later)
		if gone != numbers[149] {
			t.Errorf("the session is told that copy %d is the last one that has gone, and it is %d", gone, numbers[149])
		}
	})
	synctest.Test(t, func(t *testing.T) {
		s := newFullShelf(t)
		numbers := s.mail(150)
		place := s.firstPage(numbers)
		hole := s.copies[numbers[120]]
		delete(s.copies, numbers[120])
		told := 0
		for range 5 {
			page, err := s.ask(fullShelfSession, place, 0)
			if err == nil && !page.notYet || page.gone != 0 || err != nil && !errors.Is(err, errFullAbsent) {
				t.Errorf("a hole inside the mailbox: %+v, %v", page, err)
			}
			if err != nil {
				told++
			}
		}
		if told == 0 {
			t.Error("a hole inside the mailbox is no error for anybody")
		}
		s.copies[numbers[120]] = hole
		got, gone := s.drain(fullShelfSession, place)
		s.want("the hole is filled again", got, numbers[100:])
		if gone != 0 {
			t.Errorf("a hole inside the mailbox is told as a gap up to %d", gone)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		s := newFullShelf(t)
		numbers := s.mail(150)
		place := s.firstPage(numbers)
		last := s.last
		s.last = numbers[130]
		go func() {
			time.Sleep(4 * time.Second)
			s.mu.Lock()
			defer s.mu.Unlock()
			s.last = last
		}()
		got, gone := s.drain(fullShelfSession, place)
		s.want("a leader that is behind", got, numbers[100:])
		if gone != 0 {
			t.Errorf("a leader that is behind has a gap told up to %d", gone)
		}
	})
}

// TestFullWayRights has the session's rights change between its copies. The way keeps each of them.
func TestFullWayRights(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newFullShelf(t)
		var numbers []uint64
		for i := range 150 {
			numbers = append(numbers, s.store([]string{"a", "b", "a"}[i/50], fullShelfSession)...)
		}
		got, _ := s.drain(fullShelfSession, 0)
		s.want("the rights change twice", got, numbers)
	})
}

// TestFullWayNewer has new copies come between two pages and while the last kept one is read. None is passed
// over, and no page says that it is the last one.
func TestFullWayNewer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newFullShelf(t)
		numbers := s.mail(250)
		place := s.firstPage(numbers)
		numbers = append(numbers, s.mail(5)...)
		s.meanwhile = s.oneMore(numbers[249])
		got, _ := s.drain(fullShelfSession, place)
		numbers = s.behind(0)
		if len(numbers) != 256 {
			t.Fatalf("the mailbox holds %d copies, want 256", len(numbers))
		}
		s.want("copies come between two pages", got, numbers[100:])
		if s.copyReads > 2*len(numbers) {
			t.Errorf("%d reads for %d copies", s.copyReads, len(numbers))
		}
	})
	synctest.Test(t, func(t *testing.T) {
		s := newFullShelf(t)
		numbers := s.mail(150)
		place := s.firstPage(numbers)
		s.meanwhile = s.oneMore(numbers[149])
		page, err := s.ask(fullShelfSession, place, 0)
		if err != nil || len(page.texts) != 50 || !page.more {
			t.Errorf("a copy comes while the last kept page is read: %d texts, more %t, %v", len(page.texts), page.more, err)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		s := newFullShelf(t)
		numbers := s.mail(150)
		place := s.firstPage(numbers)
		kept := s.newest[fullShelfSession]
		numbers = append(numbers, s.mail(1)...)
		s.newest[fullShelfSession] = kept
		page, err := s.ask(fullShelfSession, place, numbers[150])
		if err != nil || len(page.texts) != 50 || !page.more {
			t.Errorf("the request names a newer copy than fan-out: %d texts, more %t, %v", len(page.texts), page.more, err)
		}
		if page, err = s.ask(fullShelfSession, numbers[149], numbers[150]); err != nil || len(page.texts) != 1 || page.more {
			t.Errorf("the copy that the request names: %d texts, more %t, %v", len(page.texts), page.more, err)
		}
	})
}

// TestFullWayLower has a session come back with a lower place than the one to which the way went.
func TestFullWayLower(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newFullShelf(t)
		numbers := s.mail(250)
		if page, err := s.ask(fullShelfSession, numbers[99], 0); err != nil || len(page.texts) != 100 {
			t.Fatalf("the first page: %+v, %v", page, err)
		}
		got, _ := s.drain(fullShelfSession, numbers[29])
		s.want("a lower place", got, numbers[30:])
		if s.asked[numbers[200]] != 2 || s.asked[numbers[40]] != 2 {
			t.Errorf("copies were read %d and %d times, want once for the way and once for a page", s.asked[numbers[200]], s.asked[numbers[40]])
		}
	})
}

// TestFullWayCut has requests end before the way does. It goes on without them, also where nobody asks again
// for a while, and reads no copy twice.
func TestFullWayCut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newFullShelf(t)
		s.takes = 20 * time.Millisecond
		numbers := s.mail(500)
		began := time.Now()
		if page, err := s.ask(fullShelfSession, 0, 0); err != nil || !page.notYet || time.Since(began) >= plainAskWait {
			t.Errorf("a way of 10 seconds: %+v, %v after %s", page, err, time.Since(began))
		}
		time.Sleep(10 * time.Second)
		if page, err := s.ask(fullShelfSession, 0, 0); err != nil || len(page.texts) != plainPageMax || page.steps != 0 {
			t.Errorf("a way that nobody waited for: %d texts after %d more steps, %v", len(page.texts), page.steps, err)
		}
		got, _ := s.drain(fullShelfSession, numbers[99])
		s.want("a slow server", got, numbers[100:])
		if s.copyReads != 2*len(numbers) {
			t.Errorf("%d reads for %d copies, want one for the way and one for a page each", s.copyReads, len(numbers))
		}
	})
	synctest.Test(t, func(t *testing.T) {
		s := newFullShelf(t)
		numbers := s.mail(150)
		s.fails[numbers[50]] = true
		if page, err := s.ask(fullShelfSession, 0, 0); err == nil {
			t.Errorf("a read on the way fails: %+v", page)
		}
		got, _ := s.drain(fullShelfSession, 0)
		s.want("a read on the way failed", got, numbers)
		if s.copyReads != 2*len(numbers)+1 {
			t.Errorf("%d reads for %d copies after one that failed, want one more than two each", s.copyReads, len(numbers))
		}
	})
	synctest.Test(t, func(t *testing.T) {
		s := newFullShelf(t)
		numbers := s.mail(1000)
		got, _ := s.drain(fullShelfSession, 0)
		s.want("1,000 copies", got, numbers)
		t.Logf("1,000 unread copies: %d reads of copies and %d other requests", s.copyReads, s.otherRequests)
		if all := s.copyReads + s.otherRequests; all > 2200 {
			t.Errorf("1,000 unread copies cost %d requests, want at most 2,200", all)
		}
	})
}

// TestFullWayPlaces has more sessions wait for ways than the replica has places. The ways run all the same, and
// a receipt finds a place.
func TestFullWayPlaces(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newFullShelf(t)
		s.takes = 20 * time.Millisecond
		const sessions = 200
		all := make([]int, sessions)
		for i := range all {
			all[i] = i
		}
		for range 50 {
			s.store("a", all...)
		}
		began := time.Now()
		var asking sync.WaitGroup
		for session := range sessions {
			asking.Go(func() {
				if got, _ := s.drain(session, 0); len(got) != 50 {
					t.Errorf("session %d got %d copies of 50", session, len(got))
				}
			})
		}
		// In the middle of a read, long before the first way of 50 reads ends.
		time.Sleep(510 * time.Millisecond)
		synctest.Wait()
		s.mu.Lock()
		underWay := s.underWay
		s.mu.Unlock()
		if underWay != fullWayPlaces {
			t.Errorf("after half a second %d reads of ways are under way, want %d", underWay, fullWayPlaces)
		}
		if taken := len(s.ways.replica.slots); taken != plainHandlers/2 {
			t.Errorf("the ways have %d of the %d places, want half", taken, plainHandlers)
		}
		asking.Wait()
		t.Logf("%d sessions with 50 copies each are through after %s; at most %d reads at once", sessions, time.Since(began), s.most)
		// Seven rounds of ways and their pages.
		if took := time.Since(began); took > 15*time.Second {
			t.Errorf("it took %s", took)
		}
		if s.most > plainHandlers {
			t.Errorf("%d reads at once, and the replica has %d places", s.most, plainHandlers)
		}
	})
}

// TestFullWaySlowPage has a page run out of time. It hands out what it has in a row, and waits for its first
// copy as long as the request lasts.
func TestFullWaySlowPage(t *testing.T) {
	for _, row := range []struct {
		name          string
		takes, oldest time.Duration
		least, most   int
	}{
		{"each read takes 300 ms", 300 * time.Millisecond, 0, 30, 45},
		{"the oldest one takes longer than the page has", time.Millisecond, 1700 * time.Millisecond, 100, 100},
		{"the oldest one does not come", time.Millisecond, 3 * time.Second, 0, 0},
	} {
		synctest.Test(t, func(t *testing.T) {
			s := newFullShelf(t)
			numbers := s.mail(250)
			place := s.firstPage(numbers)
			s.takes, s.slow[numbers[100]] = row.takes, row.oldest
			page, err := s.ask(fullShelfSession, place, 0)
			if err != nil || len(page.texts) < row.least || len(page.texts) > row.most || page.notYet != (row.least == 0) || page.more == page.notYet {
				t.Errorf("%s: %d texts, more %t, not yet %t, %v", row.name, len(page.texts), page.more, page.notYet, err)
			}
			delete(s.slow, numbers[100])
			got, _ := s.drain(fullShelfSession, place)
			s.want(row.name, got, numbers[100:])
		})
	}
}

// TestFullWayKept has the numbers stay for a minute after their last use, by a read or by a receipt that has set the
// session's place, and no longer. A receipt takes those with it that the session needs no more.
func TestFullWayKept(t *testing.T) {
	stored := plainReceiptAnswer{BeforeRevision: 5, Revision: 6}
	for _, row := range []struct {
		name     string
		session  int
		receipts []uint64
		answer   plainReceiptAnswer
		pause    time.Duration
		// kept is how many numbers are left after the pauses, and reads what the last 50 copies then cost.
		kept, reads int
	}{
		{"just short of a minute", fullShelfSession, nil, stored, fullWayKept - time.Second, 150, 50},
		{"just past a minute", fullShelfSession, nil, stored, fullWayKept + time.Second, 150, 100},
		{"a host that is slow with its page", fullShelfSession, []uint64{20, 60, 99}, stored, 50 * time.Second, 50, 50},
		{"receipts that were refused", fullShelfSession, []uint64{20, 60, 99}, plainReceiptAnswer{Error: "no answer", BeforeRevision: 5}, 50 * time.Second, 150, 100},
		{"receipts that came again", fullShelfSession, []uint64{20, 60, 99}, plainReceiptAnswer{BeforeRevision: 6, Revision: 6}, 50 * time.Second, 150, 100},
		{"receipts of another session", fullShelfOther, []uint64{20, 60, 99}, stored, 50 * time.Second, 150, 100},
	} {
		synctest.Test(t, func(t *testing.T) {
			s := newFullShelf(t)
			numbers := s.mail(150)
			place := s.firstPage(numbers)
			reads := s.copyReads
			for _, i := range row.receipts {
				time.Sleep(row.pause)
				s.ways.confirmed(s.ways.c.name(row.session), numbers[i], row.answer)
			}
			if len(row.receipts) == 0 {
				time.Sleep(row.pause)
			}
			if kept := s.ways.numbers.Load(); kept != int64(row.kept) || len(s.ways.kept) != 1 {
				t.Errorf("%s: %d numbers of %d sessions are kept, want %d of one", row.name, kept, len(s.ways.kept), row.kept)
			}
			got, _ := s.drain(fullShelfSession, place)
			s.want(row.name, got, numbers[100:])
			if more := s.copyReads - reads; more != row.reads {
				t.Errorf("%s: %d reads, want %d", row.name, more, row.reads)
			}
			if kept := s.ways.numbers.Load(); row.reads == 100 && kept != 50 {
				t.Errorf("%s: %d numbers count as kept after a new way of 50", row.name, kept)
			}
		})
	}
	// A receipt names no mailbox. Another one has taken the place of the first, and it ends before the kept numbers do.
	synctest.Test(t, func(t *testing.T) {
		s := newFullShelf(t)
		numbers := s.mail(150)
		place := s.firstPage(numbers)
		s.restore(numbers[120])
		s.mailbox = "second"
		s.ways.confirmed(s.ways.c.name(fullShelfSession), place, stored)
		reads := s.copyReads
		got, _ := s.drain(fullShelfSession, place)
		s.want("another mailbox behind numbers that a receipt has renewed", got, numbers[100:121])
		if reads = s.copyReads - reads; reads != 2*21 {
			t.Errorf("another mailbox behind numbers that a receipt has renewed: %d reads for 21 copies, want two each and none for the old numbers", reads)
		}
	})
	// The session comes back with a lower place than the one that its receipt has set.
	synctest.Test(t, func(t *testing.T) {
		s := newFullShelf(t)
		numbers := s.mail(150)
		s.ways.confirmed(s.ways.c.name(fullShelfSession), s.firstPage(numbers), stored)
		reads := s.copyReads
		got, _ := s.drain(fullShelfSession, numbers[9])
		s.want("a lower place than the confirmed one", got, numbers[10:])
		if reads = s.copyReads - reads; reads != 90+140 {
			t.Errorf("a lower place than the confirmed one: %d reads, want 90 for the way on from there and 140 for the pages", reads)
		}
	})
	// A receipt comes while the way goes on below the place that it sets.
	synctest.Test(t, func(t *testing.T) {
		s := newFullShelf(t)
		s.takes = 20 * time.Millisecond
		numbers := s.mail(300)
		if page, err := s.ask(fullShelfSession, 0, 0); err != nil || !page.notYet {
			t.Fatalf("a way of 6 seconds: %+v, %v", page, err)
		}
		time.Sleep(3 * time.Second)
		s.ways.confirmed(s.ways.c.name(fullShelfSession), numbers[199], stored)
		time.Sleep(time.Second)
		reads, _ := s.counted()
		if kept := s.ways.numbers.Load(); kept != 100 || reads > 250 {
			t.Errorf("%d numbers are kept after %d reads, want the 100 behind the place, and the way to end there", kept, reads)
		}
		got, _ := s.drain(fullShelfSession, numbers[199])
		s.want("a receipt while the way goes on", got, numbers[200:])
	})
}

// TestFullReceiptCounts has the replica itself answer a receipt, which then counts for the numbers that it keeps.
func TestFullReceiptCounts(t *testing.T) {
	nc := fullRulesConn(t, fullRulesServer(t, false))
	place := plainMark{Seq: 3}
	must(nc.Subscribe("$JS.API.STREAM.MSG.GET."+plainPosition, func(msg *natsgo.Msg) {
		_ = msg.Respond(encodePlain(map[string]any{"message": map[string]any{"seq": 5, "data": encodePlain(place)}}))
	}))
	s := newFullShelf(t)
	sid := s.ways.c.name(fullShelfSession)
	must(nc.Subscribe(plainMarkSubject(sid), func(msg *natsgo.Msg) { _ = msg.Respond(encodePlain(map[string]any{"seq": 6})) }))
	r := &fullReplica{plainReplica: plainReplica{name: "rules", nc: nc}, c: s.ways.c, ways: s.ways, rows: s.ways.rows}
	w := s.ways.of(sid)
	w.keep([]uint64{40, 30, 20, 10})
	w.used = time.Now().Add(-fullWayKept / 2)
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	answer := r.receipt(ctx, &natsgo.Msg{Data: encodePlain(fullReceiptRequest{SID: sid, Number: 20})})
	if !slices.Equal(w.numbers, []uint64{40, 30}) || w.next != 20 || time.Since(w.used) > fullWayKept/4 {
		t.Errorf("after a receipt for copy 20 the numbers %v are kept, behind them %d, last used %s ago; the answer is %+v", w.numbers, w.next, time.Since(w.used), answer)
	}
}

// TestFullWayLimit has more sessions come than the numbers of a replica have room for.
func TestFullWayLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newFullShelf(t)
		s.ways.limit = 300
		numbers := map[int][]uint64{}
		for range 150 {
			for i, number := range s.store("a", 0, 1, 2) {
				numbers[i] = append(numbers[i], number)
			}
		}
		places := map[int]uint64{}
		for session := range 3 {
			places[session] = s.firstPageOf(session, numbers[session])
			time.Sleep(time.Second)
		}
		if kept := s.ways.numbers.Load(); kept != 300 {
			t.Errorf("%d numbers are kept, want 300", kept)
		}
		// The first session had to make room for the third. Once the second one has read on, the third one's numbers
		// are the ones used longest ago, and they make room for the first one's new way.
		for _, row := range []struct{ session, reads int }{{1, 50}, {0, 100}, {2, 100}} {
			reads := s.copyReads
			got, _ := s.drain(row.session, places[row.session])
			s.want(fmt.Sprintf("session %d of three at the limit", row.session), got, numbers[row.session][100:])
			if more := s.copyReads - reads; more != row.reads {
				t.Errorf("session %d: %d reads for its last 50 copies, want %d", row.session, more, row.reads)
			}
			time.Sleep(time.Second)
		}
	})
	// The way of one session alone needs more room than there is, and so do those of ten at once.
	for _, sessions := range []int{1, 10} {
		synctest.Test(t, func(t *testing.T) {
			s := newFullShelf(t)
			s.ways.limit = 100
			all := make([]int, sessions)
			for i := range all {
				all[i] = i
			}
			for range 150 {
				s.store("a", all...)
			}
			var asking sync.WaitGroup
			for session := range sessions {
				asking.Go(func() {
					if got, _ := s.drain(session, 0); len(got) != 150 {
						t.Errorf("session %d of %d got %d copies of 150", session, sessions, len(got))
					}
				})
			}
			asking.Wait()
			if sessions == 1 && s.copyReads != 300 {
				t.Errorf("%d reads for 150 copies, want one for the way and one for a page each", s.copyReads)
			}
		})
	}
}

// TestFullWayHeldBack has a request of a session that was silent for almost a minute wait for the mailbox's identity,
// while another session's request sweeps after that minute. The request goes on with the way that is kept, so the
// next one finds it, and only the numbers of kept ways are counted.
func TestFullWayHeldBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newFullShelf(t)
		s.mail(150)
		s.store("a", 1)
		if _, err := s.ask(fullShelfSession, 0, 0); err != nil {
			t.Fatal(err)
		}
		time.Sleep(fullWayKept - 500*time.Millisecond)
		mailbox := s.ways.mailbox
		var held atomic.Bool
		s.ways.mailbox = func(ctx context.Context, session int) (string, error) {
			if session == fullShelfSession && !held.Swap(true) {
				time.Sleep(1300 * time.Millisecond)
			}
			return mailbox(ctx, session)
		}
		var asking sync.WaitGroup
		asking.Go(func() {
			if page, err := s.ask(fullShelfSession, 0, 0); err != nil || len(page.texts) != plainPageMax {
				t.Errorf("the request that was held back gets %d copies, %v", len(page.texts), err)
			}
		})
		time.Sleep(1100 * time.Millisecond)
		if _, err := s.ask(1, 0, 0); err != nil {
			t.Fatal(err)
		}
		asking.Wait()
		reads := s.copyReads
		if _, err := s.ask(fullShelfSession, 0, 0); err != nil {
			t.Fatal(err)
		}
		if reads = s.copyReads - reads; reads != plainPageMax {
			t.Errorf("the next request takes %d reads for its %d copies: it has a way of its own", reads, plainPageMax)
		}
		kept := 0
		for _, w := range s.ways.kept {
			kept += len(w.numbers)
		}
		if counted := s.ways.numbers.Load(); counted != int64(kept) || kept != 151 {
			t.Errorf("%d numbers are counted and %d are kept, want 151", counted, kept)
		}
	})
}

// TestFullWayLost has one answer of a server get lost on a way.
func TestFullWayLost(t *testing.T) {
	for _, what := range []string{"a copy", "the mailbox's numbers"} {
		synctest.Test(t, func(t *testing.T) {
			s := newFullShelf(t)
			numbers := s.mail(5)
			if what == "a copy" {
				s.loses[numbers[2]] = true
			} else {
				s.losesEdges = true
			}
			began := time.Now()
			got, _ := s.drain(fullShelfSession, 0)
			s.want("the answer for "+what+" is lost", got, numbers)
			if took := time.Since(began); took > 2*fullAnswerWithin {
				t.Errorf("the answer for %s is lost, and the session has its copies after %s", what, took)
			}
		})
	}
	// In real time, since a goroutine that waits for a mutex stops the clock of synctest.
	s := newFullShelf(t)
	s.takes = 20 * time.Millisecond
	numbers := s.mail(300)
	var asking sync.WaitGroup
	asking.Go(func() { _, _ = s.ask(fullShelfOther, 0, 0) })
	time.Sleep(1700 * time.Millisecond)
	s.mu.Lock()
	s.losesEdges = true
	s.mu.Unlock()
	time.Sleep(700 * time.Millisecond)
	s.mu.Lock()
	if s.losesEdges {
		t.Error("nobody has asked for the mailbox's numbers")
	}
	s.mu.Unlock()
	began := time.Now()
	got, _ := s.drain(fullShelfSession, numbers[295])
	s.want("another session meanwhile", got, numbers[296:])
	if took := time.Since(began); took > time.Second {
		t.Errorf("one lost answer keeps another session waiting for %s", took)
	}
	asking.Wait()

	synctest.Test(t, func(t *testing.T) {
		s := newFullShelf(t)
		s.mail(1)
		must(s.ways.edges(t.Context(), false))
		time.Sleep(1500 * time.Millisecond)
		s.losesEdges = true
		_, before := s.counted()
		var asking sync.WaitGroup
		asking.Go(func() { must(s.ways.edges(t.Context(), false)) })
		synctest.Wait()
		for range 50 {
			must(s.ways.edges(t.Context(), false))
		}
		if _, asked := s.counted(); asked != before+1 {
			t.Errorf("%d requests ask for the mailbox's numbers while one answer is awaited", asked-before)
		}
		asking.Wait()
	})
}

// TestFullWayRound has every known copy leave before a new one comes during the same request. A later round must use
// the new target and its own answer, whether it finds a copy, needs the paced reader, or gets an error.
func TestFullWayRound(t *testing.T) {
	for _, kind := range []string{"new copy", "old copy", "error"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newFullShelf(t)
				s.mail(10)
				s.first = 21
				if kind == "old copy" {
					s.ways.near = 1
				}
				newest, asks := s.ways.newest, 0
				s.ways.newest = func(ctx context.Context, request fullReadRequest) (uint64, error) {
					asks++
					time.Sleep(time.Millisecond)
					return newest(ctx, request)
				}
				bounds := s.ways.bounds
				var once sync.Once
				s.ways.bounds = func(ctx context.Context) (uint64, uint64, error) {
					once.Do(func() {
						s.mail(1)
						if kind == "old copy" {
							for range 5 {
								s.store("a", fullShelfOther)
							}
						}
					})
					return bounds(ctx)
				}
				failure := errors.New("the mailbox's identity cannot be read")
				mailbox, identities := s.ways.mailbox, 0
				s.ways.mailbox = func(ctx context.Context, session int) (string, error) {
					identities++
					time.Sleep(time.Millisecond)
					if kind == "error" && identities >= 3 {
						return "", failure
					}
					return mailbox(ctx, session)
				}
				began := time.Now()
				page, err := s.ask(fullShelfSession, 0, 0)
				if page.notYet || page.more || page.gone != 19 {
					t.Errorf("the page is %+v, %v; want the gap through 19 and no unfinished read", page, err)
				}
				switch kind {
				case "new copy":
					if err != nil || len(page.texts) != 1 || page.texts[0].Number != 21 || page.old != 0 {
						t.Errorf("the page is %+v, %v; want copy 21", page, err)
					}
				case "old copy":
					if err != nil || page.old != 21 || len(page.texts) != 0 {
						t.Errorf("the page is %+v, %v; want the paced reader from copy 21", page, err)
					}
				case "error":
					if !errors.Is(err, failure) || len(page.texts) != 0 {
						t.Errorf("the page is %+v, %v; want the mailbox's error", page, err)
					}
				}
				if asks > 3 || identities > 5 {
					t.Errorf("one request asked %d times for the newest number and %d times for the mailbox's identity; want at most 3 and 5", asks, identities)
				}
				t.Logf("one request asked %d times for the newest number and %d times for the mailbox's identity, and returned after %s", asks, identities, time.Since(began))
			})
		})
	}
}

// TestFullWayHandsOver has a session whose place lies among the old copies. The reader goes for all that it lacks, so
// that nothing is left to become old meanwhile.
func TestFullWayHandsOver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newFullShelf(t)
		s.ways.near = 50
		numbers := s.mail(100)
		for _, row := range []struct {
			name  string
			comes int
			lags  bool
		}{
			{name: "its first request"},
			{name: "a copy has come since", comes: 1},
			{name: "fan-out does not know the newest copy yet", comes: 1, lags: true},
		} {
			kept := s.newest[fullShelfSession]
			numbers = append(numbers, s.mail(row.comes)...)
			newest := numbers[len(numbers)-1]
			if row.lags {
				s.newest[fullShelfSession] = kept
			}
			page, err := s.ask(fullShelfSession, 0, newest)
			if err != nil || page.old != newest || len(page.texts) != 0 {
				t.Errorf("%s: the reader is to begin at %d, want the newest copy %d: %+v, %v", row.name, page.old, newest, page, err)
			}
		}
	})
}

// TestFullWayOldPlace has a session whose place lies among the old copies walk no more than fullOldSteps, and hand over
// inside the same request where that is not enough.
func TestFullWayOldPlace(t *testing.T) {
	for _, row := range []struct {
		name       string
		mails      int
		takes      time.Duration
		reads, got int
		handed     bool
	}{
		{name: "as many copies as there are steps", mails: fullOldSteps, takes: time.Millisecond, reads: 2 * fullOldSteps, got: fullOldSteps},
		{name: "one more", mails: fullOldSteps + 1, takes: time.Millisecond, reads: fullOldSteps, handed: true},
		{name: "a server that is slow", mails: fullOldSteps, takes: 700 * time.Millisecond, reads: 2, handed: true},
	} {
		synctest.Test(t, func(t *testing.T) {
			s := newFullShelf(t)
			s.takes = row.takes
			for range 60 {
				s.store("a", fullShelfOther)
			}
			place := s.last
			for range 60 {
				s.store("a", fullShelfOther)
			}
			s.ways.near = 50
			numbers := s.mail(row.mails)
			page, err := s.ask(fullShelfSession, place, 0)
			reads, _ := s.counted()
			if err != nil || page.notYet || len(page.texts) != row.got || (page.old != 0) != row.handed || row.handed && page.old != numbers[len(numbers)-1] {
				t.Errorf("%s: %d texts, not yet %t, the reader from %d on, %v", row.name, len(page.texts), page.notYet, page.old, err)
			}
			if reads < row.reads || reads > row.reads+1 {
				t.Errorf("%s: %d reads of copies, want %d", row.name, reads, row.reads)
			}
			// The walk of a slow server goes on behind the request, and no further than it may.
			time.Sleep(10 * time.Second)
			if _, err := s.ask(fullShelfSession, place, 0); err != nil {
				t.Error(err)
			}
			if again, _ := s.counted(); row.handed && row.mails > fullOldSteps && again != reads {
				t.Errorf("%s: the next request walks %d steps more", row.name, again-reads)
			}
		})
	}
	synctest.Test(t, func(t *testing.T) {
		s := newFullShelf(t)
		s.ways.near = 50
		numbers := s.mail(100)
		for range fullWayPlaces {
			s.ways.walking <- struct{}{}
		}
		began := time.Now()
		page, err := s.ask(fullShelfSession, 0, 0)
		if took := time.Since(began); err != nil || page.old != numbers[99] || took < fullOldLine || took > fullOldLine+100*time.Millisecond {
			t.Errorf("no place is free: the reader from %d on after %s, %v", page.old, took, err)
		}
		for range fullWayPlaces {
			<-s.ways.walking
		}
		time.Sleep(time.Second)
		if reads, _ := s.counted(); reads != 0 {
			t.Errorf("the walk stayed in the line, and read %d copies later", reads)
		}
	})
}

// TestFullWayRestored has a mailbox restored to a state from before the number at which a way stands, under its old
// identity. The way waits for that number as for a leader that lags, and once a step's time is over the session
// has the copies that are left.
func TestFullWayRestored(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newFullShelf(t)
		numbers := s.mail(150)
		s.fails[numbers[146]] = true
		if _, err := s.ask(fullShelfSession, 0, 0); err == nil {
			t.Fatal("the way does not stop where the server is not there")
		}
		s.restore(numbers[99])
		for began := time.Now(); ; time.Sleep(fullRetryAfter) {
			page, err := s.ask(fullShelfSession, 0, 0)
			if err == nil && !page.notYet {
				var got []uint64
				for _, text := range page.texts {
					got = append(got, text.Number)
				}
				s.want("a restored mailbox", got, numbers[:100])
				return
			}
			if time.Since(began) > 32*time.Second {
				t.Fatalf("the session has nothing after %s: %+v, %v", time.Since(began), page, err)
			}
		}
	})
}

// TestFullWaySlowStep has a server owe one copy of a way for longer than a step lasts. The next request goes on from
// that copy and reads none a second time.
func TestFullWaySlowStep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newFullShelf(t)
		numbers := s.mail(150)
		s.slow[numbers[60]] = time.Hour
		if page, err := s.ask(fullShelfSession, 0, 0); err != nil || !page.notYet {
			t.Fatalf("a way that stands still has the page %+v, %v", page, err)
		}
		time.Sleep(31 * time.Second)
		s.mu.Lock()
		clear(s.slow)
		s.mu.Unlock()
		before, _ := s.counted()
		got, _ := s.drain(fullShelfSession, 0)
		s.want("a server that was slow for a whole step", got, numbers)
		if reads, _ := s.counted(); reads-before != 61+150 {
			t.Errorf("%d reads, want 61 for the rest of the way and 150 for the pages", reads-before)
		}
	})
}
