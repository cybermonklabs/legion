//go:build catchupload

package loadrun

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

// fullDesk is a shelf with a reader of old copies beside it. All but the newest 50 copies are old.
type fullDesk struct {
	*fullShelf
	reader *fullReader
	stop   func()
	// questions counts those to the reader, and silent has it say nothing.
	questions int
	silent    bool
}

func fullDeskTest(t *testing.T, run func(t *testing.T, d *fullDesk)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		d := &fullDesk{fullShelf: newFullShelf(t)}
		d.ways.near = 50
		d.ways.reader = func(ctx context.Context, request fullOldRequest) (fullOldAnswer, error) {
			d.mu.Lock()
			d.questions++
			silent, reader := d.silent, d.reader
			d.mu.Unlock()
			if silent {
				<-ctx.Done()
				return fullOldAnswer{}, ctx.Err()
			}
			answer, _ := reader.answer(ctx, request)
			reader.answered(len(answer.Texts))
			return answer, nil
		}
		d.open()
		defer func() { d.stop() }()
		run(t, d)
	})
}

// open has a reader start that knows nobody.
func (d *fullDesk) open() {
	reader := newFullReader(d.ways.c, d.ways.rows)
	reader.stretch = 40
	reader.copyAt, reader.mailbox = d.ways.copyAt, d.ways.mailbox
	ctx, stop := context.WithCancel(context.Background())
	var serving sync.WaitGroup
	serving.Go(func() { reader.serve(ctx) })
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reader, d.stop = reader, func() {
		stop()
		serving.Wait()
	}
}

// next is one question to a replica that has not seen the session before.
func (d *fullDesk) next(session int, place uint64) fullWayPage {
	d.t.Helper()
	d.ways.mu.Lock()
	clear(d.ways.kept)
	d.ways.mu.Unlock()
	page, err := d.request(session, place, 0, d.ways.next)
	if err != nil {
		d.t.Errorf("the session at %d gets %v", place, err)
	}
	if page.wait != 0 && (page.wait > fullOldMost || len(page.texts) != 0) {
		d.t.Errorf("the session at %d is to wait %s, with %d texts", place, page.wait, len(page.texts))
	}
	// A page follows on what the session has, or on what it is told that it has lost.
	for i, text := range page.texts {
		before := max(place, page.gone)
		if i != 0 {
			before = page.texts[i-1].Number
		}
		if i == 0 && text.Before > before || i != 0 && text.Before != before {
			d.t.Errorf("the session at %d gets copy %d, which names %d as the one before it", before, text.Number, text.Before)
		}
	}
	return page
}

// all asks as a session does until it has all. It gives up after ten minutes.
func (d *fullDesk) all(session int, place uint64) (got []uint64, gone uint64, took time.Duration) {
	d.t.Helper()
	for began := time.Now(); time.Since(began) < 10*time.Minute; {
		page := d.next(session, place)
		if page.notYet {
			page.wait = fullRetryAfter
		}
		if page.gone != 0 {
			gone, place = page.gone, page.gone
		}
		for _, text := range page.texts {
			got, place = append(got, text.Number), text.Number
		}
		if page.wait == 0 && !page.more {
			return got, gone, time.Since(began)
		}
		time.Sleep(page.wait)
	}
	d.t.Errorf("the session at %d does not come to its end, after %d copies", place, len(got))
	return got, gone, 0
}

// fetched has the session ask with place until its first page is ready, and answers that.
func (d *fullDesk) fetched(place uint64) (page fullWayPage) {
	d.t.Helper()
	for range 20 {
		if page = d.next(fullShelfSession, place); page.wait == 0 {
			return page
		}
		time.Sleep(page.wait)
	}
	d.t.Fatalf("no page for the session at %d", place)
	return page
}

func (d *fullDesk) reads(number uint64) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.asked[number]
}

// TestFullReaderAsked has a session with an old place get its copies from the reader page by page. It walks once, no
// page names a wait, and each copy is fetched once.
func TestFullReaderAsked(t *testing.T) {
	fullDeskTest(t, func(t *testing.T, d *fullDesk) {
		numbers := d.mail(250)
		first := d.next(fullShelfSession, 0)
		if first.wait < fullOldLeast || !first.read {
			t.Errorf("the first answer is %+v, want a wait of the reader", first)
		}
		time.Sleep(first.wait)
		got, gone, _ := d.all(fullShelfSession, 0)
		d.want("a session at the reader", got, numbers)
		if reads, _ := d.counted(); gone != 0 || reads != fullOldSteps+len(numbers) {
			t.Errorf("%d reads of copies for %d and a walk of %d, and the session is told that %d has gone", reads, len(numbers), fullOldSteps, gone)
		}
		if d.reader.held != 50 {
			t.Errorf("the reader holds %d copies, want the last page alone", d.reader.held)
		}
	})
	fullDeskTest(t, func(t *testing.T, d *fullDesk) {
		d.mail(250)
		page := d.fetched(0)
		again := d.next(fullShelfSession, 0)
		if len(page.texts) != plainPageMax || len(again.texts) != plainPageMax || page.texts[0].Number != again.texts[0].Number || !again.more {
			t.Errorf("a page that got lost comes again as %d texts, after %d", len(again.texts), len(page.texts))
		}
	})
}

// TestFullReaderLower has a program stop before its agent has handled a page, and the next one start again from the
// session's place, when the reader has dropped the copies between.
func TestFullReaderLower(t *testing.T) {
	fullDeskTest(t, func(t *testing.T, d *fullDesk) {
		numbers := d.mail(350)
		d.fetched(0)
		d.next(fullShelfSession, numbers[99])
		d.next(fullShelfSession, numbers[199])
		got, _, _ := d.all(fullShelfSession, numbers[49])
		d.want("a lower place", got, numbers[50:])
		if again, kept := d.reads(numbers[120]), d.reads(numbers[210]); again != 2 || kept != 1 {
			t.Errorf("a copy that the reader had dropped was read %d times, and one that it still held %d times", again, kept)
		}
	})
}

// TestFullReaderLate has a slow replica bring an old question after the session has gone on. The session's next page is
// there all the same.
func TestFullReaderLate(t *testing.T) {
	fullDeskTest(t, func(t *testing.T, d *fullDesk) {
		numbers := d.mail(350)
		d.fetched(0)
		d.next(fullShelfSession, numbers[99])
		d.next(fullShelfSession, 0)
		page := d.next(fullShelfSession, numbers[199])
		if page.wait != 0 || len(page.texts) != plainPageMax || page.texts[0].Number != numbers[200] {
			t.Errorf("after a late question the session has to wait %s, and gets %d texts", page.wait, len(page.texts))
		}
		got, _, _ := d.all(fullShelfSession, numbers[199])
		d.want("after a late question", got, numbers[200:])
		if reads := d.reads(numbers[300]); reads != 1 {
			t.Errorf("a copy that the reader held was read %d times", reads)
		}
	})
}

// TestFullReaderGone has the oldest copies of a session leave the mailbox. It is told so with its first page, and one
// whose newest copy has left with an answer of its own.
func TestFullReaderGone(t *testing.T) {
	fullDeskTest(t, func(t *testing.T, d *fullDesk) {
		numbers := d.mail(250)
		d.first = numbers[110]
		got, gone, took := d.all(fullShelfSession, 0)
		d.want("the oldest copies have left", got, numbers[110:])
		if gone != numbers[109] || took > time.Minute {
			t.Errorf("after %s the session is told that %d is the last copy that has gone, and it is %d", took, gone, numbers[109])
		}
	})
	fullDeskTest(t, func(t *testing.T, d *fullDesk) {
		numbers := d.mail(20)
		for range 100 {
			d.store("a", fullShelfOther)
		}
		d.first = d.last - 60
		got, gone, _ := d.all(fullShelfSession, 0)
		if len(got) != 0 || gone != numbers[19] {
			t.Errorf("every copy has left, and the session gets %d and is told of %d, want %d", len(got), gone, numbers[19])
		}
	})
}

// TestFullReaderMissed has a server not find a copy that is in the mailbox. The session is not told that it has gone,
// and the others get theirs meanwhile.
func TestFullReaderMissed(t *testing.T) {
	fullDeskTest(t, func(t *testing.T, d *fullDesk) {
		numbers := d.mail(250)
		d.mu.Lock()
		hole := d.copies[numbers[120]]
		delete(d.copies, numbers[120])
		d.mu.Unlock()
		d.next(fullShelfSession, 0)
		if got, _, took := d.all(fullShelfOther, 0); len(got) != 250 || took > time.Minute {
			t.Errorf("another session has %d copies after %s", len(got), took)
		}
		for range 3 {
			page := d.next(fullShelfSession, 0)
			if page.wait == 0 || page.gone != 0 {
				t.Errorf("a copy that is missed: %+v", page)
			}
			time.Sleep(page.wait)
		}
		d.mu.Lock()
		d.copies[numbers[120]] = hole
		d.mu.Unlock()
		got, gone, _ := d.all(fullShelfSession, 0)
		d.want("the copy is there again", got, numbers)
		if reads := d.reads(numbers[200]); gone != 0 || reads != 1 {
			t.Errorf("a missed copy is told as a loss up to %d, or what was fetched before it was read %d times", gone, reads)
		}
	})
}

// TestFullReaderRestored has the mailbox be another one before a page goes out, with other copies under its numbers.
func TestFullReaderRestored(t *testing.T) {
	fullDeskTest(t, func(t *testing.T, d *fullDesk) {
		numbers := d.mail(250)
		d.fetched(0)
		d.restore(numbers[149])
		for range 100 {
			d.store("a", fullShelfOther)
		}
		later := d.mail(5)
		d.mu.Lock()
		d.mailbox = "second"
		d.mu.Unlock()
		got, gone, _ := d.all(fullShelfSession, numbers[99])
		d.want("another mailbox", got, append(slices.Clone(numbers[100:150]), later...))
		if gone != 0 {
			t.Errorf("in another mailbox the session is told that %d has gone", gone)
		}
	})
}

// TestFullReaderForgets has a session not come back for its page. The reader has it for fullOldForgets, and then as if
// it had never asked.
func TestFullReaderForgets(t *testing.T) {
	for _, away := range []time.Duration{fullOldForgets - time.Second, fullOldForgets + 2*fullOldLeast} {
		fullDeskTest(t, func(t *testing.T, d *fullDesk) {
			numbers := d.mail(250)
			d.fetched(0)
			time.Sleep(away)
			d.reader.mu.Lock()
			held, known := d.reader.held, len(d.reader.waiting)
			d.reader.mu.Unlock()
			if stays := away < fullOldForgets; stays != (held == 250) || stays != (known == 1) {
				t.Errorf("%s after its last question the reader holds %d copies of %d sessions", away, held, known)
			}
			got, _, _ := d.all(fullShelfSession, 0)
			d.want("a session that was away", got, numbers)
		})
	}
}

// TestFullReaderSilent has no word come from the reader. A session with few copies gets them, and one with more is told
// to come back later, not at once.
func TestFullReaderSilent(t *testing.T) {
	fullDeskTest(t, func(t *testing.T, d *fullDesk) {
		d.silent = true
		numbers := d.mail(fullOldSteps)
		for range 60 {
			d.store("a", fullShelfOther)
		}
		d.ways.near = uint64(60 + 2*fullOldSteps - 1)
		began := time.Now()
		page := d.next(fullShelfSession, 0)
		if took := time.Since(began); len(page.texts) != len(numbers) || took > fullOldWord+100*time.Millisecond {
			t.Errorf("without the reader the session gets %d copies of %d after %s", len(page.texts), len(numbers), took)
		}
	})
	fullDeskTest(t, func(t *testing.T, d *fullDesk) {
		d.silent = true
		d.mail(100)
		waits := map[time.Duration]bool{}
		for range 20 {
			began := time.Now()
			page := d.next(fullShelfSession, 0)
			if page.wait < fullOldLeast || page.wait > fullOldMost || time.Since(began) > fullOldWord+100*time.Millisecond {
				t.Errorf("without the reader the session is to wait %s, said after %s", page.wait, time.Since(began))
			}
			waits[page.wait] = true
		}
		if len(waits) < 10 {
			t.Errorf("20 sessions come back at %d moments", len(waits))
		}
	})
}

// TestFullReaderAnew has the reader die in the middle and one start that knows nobody.
func TestFullReaderAnew(t *testing.T) {
	fullDeskTest(t, func(t *testing.T, d *fullDesk) {
		const sessions = 20
		all := make([]int, sessions)
		for i := range all {
			all[i] = i
		}
		for range 150 {
			d.store("a", all...)
		}
		var asking sync.WaitGroup
		for session := range sessions {
			asking.Go(func() {
				got, gone, took := d.all(session, 0)
				if len(got) != 150 || gone != 0 || took > 3*fullOldMost {
					t.Errorf("session %d has %d copies of 150 after %s", session, len(got), took)
				}
			})
		}
		time.Sleep(3 * time.Second)
		d.stop()
		d.open()
		asking.Wait()
	})
}

// TestFullReaderTurn has more sessions ask at once for pages that are ready than the servers can take in time. Each is
// answered at once, and each later one is told a later moment.
func TestFullReaderTurn(t *testing.T) {
	fullDeskTest(t, func(t *testing.T, d *fullDesk) {
		inTime := int(fullOldHandsOut * fullOldInTime.Seconds())
		r, last := d.reader, time.Duration(0)
		for i := range 3 * inTime / plainPageMax {
			wait := r.turn(plainPageMax)
			if taken := i < inTime/plainPageMax; taken != (wait == 0) || !taken && wait <= last || wait > fullOldMost {
				t.Errorf("question %d for a page is to wait %s, the one before it %s", i, wait, last)
			}
			last = wait
		}
		if most := fullOldInTime + 2*fullOldInTime; last > most {
			t.Errorf("the last one is to wait %s, want at most %s", last, most)
		}
	})
	fullDeskTest(t, func(t *testing.T, d *fullDesk) {
		numbers := d.mail(250)
		d.fetched(0)
		d.reader.mu.Lock()
		d.reader.answering += int(fullOldHandsOut * fullOldInTime.Seconds())
		d.reader.mu.Unlock()
		page := d.next(fullShelfSession, numbers[99])
		if page.wait != fullOldInTime || page.gone != 0 {
			t.Errorf("behind a full line the session gets %+v", page)
		}
		d.reader.answered(int(fullOldHandsOut * fullOldInTime.Seconds()))
		got, _, _ := d.all(fullShelfSession, numbers[99])
		d.want("after its turn", got, numbers[100:])
	})
}

// TestFullReaderLimit has three sessions need more copies than the reader may hold. The one with the longest way is
// forgotten for the others, and has its copies before these are forgotten themselves.
func TestFullReaderLimit(t *testing.T) {
	fullDeskTest(t, func(t *testing.T, d *fullDesk) {
		d.reader.c.OldHeld = 150
		var numbers [3][]uint64
		for range 100 {
			for session, number := range d.store("a", 0, 1, 2) {
				numbers[session] = append(numbers[session], number)
			}
		}
		var asking sync.WaitGroup
		for session, has := range []int{0, 30, 60} {
			asking.Go(func() {
				place := uint64(0)
				if has != 0 {
					place = numbers[session][has-1]
				}
				got, gone, took := d.all(session, place)
				d.want("a session at the memory limit", got, numbers[session][has:])
				if gone != 0 || took >= fullOldForgets {
					t.Errorf("session %d has its copies after %s, and is told that %d has gone", session, took, gone)
				}
			})
		}
		asking.Wait()
		for session, want := range []int{2, 1, 1} {
			if reads := d.reads(numbers[session][80]); reads != want {
				t.Errorf("a copy of session %d was fetched %d times, want %d", session, reads, want)
			}
		}
	})
}

// TestFullReaderWaits has the wait follow how far the reader still has to go.
func TestFullReaderWaits(t *testing.T) {
	r := newFullReader(fullConfigOf(1, 1, 1), nil)
	r.took = 250 * time.Millisecond
	for _, row := range []struct {
		position, next, have, gone uint64
		blocks                     uint64
		want                       time.Duration
	}{
		{0, 1000, 900, 0, 0, fullOldLeast},
		{0, 0, 0, 0, 40, 41 * 250 * time.Millisecond},
		{0, 0, 0, 0, 4000, fullOldMost},
	} {
		w := &fullWaiting{next: max(row.next, row.blocks*r.stretch), have: row.have, gone: row.gone}
		r.pass.position = row.position
		if wait := r.fetches(w); wait != row.want {
			t.Errorf("%d blocks before the end of its way the session is to wait %s, want %s", row.blocks, wait, row.want)
		}
	}
}

// TestFullReaderStays has the mailbox's leader refuse a read of the reader. The session's copies come all the same, and
// each once.
func TestFullReaderStays(t *testing.T) {
	fullDeskTest(t, func(t *testing.T, d *fullDesk) {
		numbers := d.mail(250)
		d.fails[numbers[100]] = true
		got, _, _ := d.all(fullShelfSession, 0)
		d.want("a read failed", got, numbers)
	})
	fullDeskTest(t, func(t *testing.T, d *fullDesk) {
		d.mail(100)
		mailbox := d.reader.mailbox
		d.reader.mailbox = func(context.Context, int) (string, error) { return "", errors.New("no identity") }
		if page := d.next(fullShelfSession, 0); page.wait != fullOldLeast {
			t.Errorf("without the mailbox's identity the session gets %+v", page)
		}
		d.reader.mailbox = mailbox
		if got, _, _ := d.all(fullShelfSession, 0); len(got) != 100 {
			t.Errorf("the session has %d copies of 100", len(got))
		}
	})
}

// TestFullPause has more live texts come during a wait than the session's buffer holds. It takes note of them and
// waits as long as it was told.
func TestFullPause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &fullSession{live: make(chan fullText, 2)}
		lost := 0
		go func() {
			for number := range uint64(10) {
				time.Sleep(time.Second)
				select {
				case s.live <- fullText{Number: number + 1}:
				default:
					lost++
				}
			}
		}()
		began := time.Now()
		s.pause(t.Context(), 20*time.Second)
		if took := time.Since(began); took != 20*time.Second || lost != 0 || s.reach != 10 {
			t.Errorf("the session waited %s, lost %d live texts and knows of copy %d", took, lost, s.reach)
		}
	})
}

// TestFullReadsOld has the answers of a replica name a wait, then a page that more follow, then the last one. The
// session waits once, and asks for the later page at once.
func TestFullReadsOld(t *testing.T) {
	nc := fullRulesConn(t, fullRulesServer(t, false))
	r := fullRulesRun(t)
	r.askWait, r.c.Lose = 5*time.Second, math.MaxInt
	const wait = 400 * time.Millisecond
	answers := []fullReadAnswer{
		{Place: 0, RetryAfter: wait.Milliseconds(), Old: true},
		{Place: 0, Texts: []fullText{{Number: 5}}, More: true, Old: true},
		{Place: 5, Texts: []fullText{{Number: 9, Before: 5}}, Old: true},
	}
	var asked []fullReadRequest
	var at []time.Time
	must(nc.Subscribe(fullReadSubject, func(msg *natsgo.Msg) {
		var request fullReadRequest
		if err := json.Unmarshal(msg.Data, &request); err != nil || len(asked) == len(answers) {
			t.Errorf("question %d: %v", len(asked)+1, err)
			return
		}
		asked, at = append(asked, request), append(at, time.Now())
		_ = msg.Respond(encodePlain(answers[len(asked)-1]))
	}))
	must(nc.Subscribe(fullReceiptSubject, func(msg *natsgo.Msg) {
		var request fullReceiptRequest
		if err := json.Unmarshal(msg.Data, &request); err != nil {
			t.Error(err)
		}
		_ = msg.Respond(encodePlain(plainReceiptAnswer{After: plainMark{Seq: request.Number}}))
	}))
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	s := &fullSession{run: r, name: r.c.name(7), nc: nc, had: make(chan time.Time, 1), caught: make(chan time.Time, 1)}
	finish := s.confirming(ctx)
	s.read(ctx, "connect")
	finish()
	if len(asked) != 3 || len(s.had) != 1 || s.confirmed != 9 || r.odd.unchained.Load() != 0 {
		t.Fatalf("after %d questions the session has all: %t, and copy %d is confirmed", len(asked), len(s.had) == 1, s.confirmed)
	}
	if first, second := at[1].Sub(at[0]), at[2].Sub(at[1]); first < wait || second >= wait {
		t.Errorf("the session asks again after %s and then after %s", first, second)
	}
	if asked[1].Have != 0 || asked[2].Have != 5 || asked[0].Question == asked[1].Question || asked[1].Question == asked[2].Question {
		t.Errorf("the questions are %+v", asked)
	}
}
