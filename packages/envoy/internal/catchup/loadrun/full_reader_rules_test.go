//go:build catchupload

package loadrun

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const fullDeskSession, fullDeskOther = 7, 8

// fullDesk is a mailbox in memory with fan-out's rows, and a replica and the reader of old copies in front of it. All but the
// newest 50 copies are old. It counts what is asked of it.
type fullDesk struct {
	t      *testing.T
	c      fullConfig
	rows   *fullRows
	pages  *fullPages
	reader *fullReader
	stop   func()

	mu          sync.Mutex
	copies      map[uint64]fullCopy
	first, last uint64
	targets     map[int]*fullTarget
	mailbox     string
	// takes is how long the leader takes for one copy, and mute until when it does not answer for some.
	takes time.Duration
	mute  map[uint64]time.Time
	// silent has the reader say nothing.
	silent bool
	alerts []string
	// says is what the consumer says to the next calls, and stops counts how often the reader was to stop.
	says  []error
	stops int

	// asked counts the questions to the leader for each copy, brought how often the consumer brought it, and questions those to
	// the reader.
	asked, brought map[uint64]int
	questions      int
	underWay, most int
}

func fullDeskTest(t *testing.T, run func(t *testing.T, d *fullDesk)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		d := &fullDesk{
			t: t, c: fullConfigOf(0.01, 1, 1), rows: newFullRows(t.TempDir(), "rules"), copies: map[uint64]fullCopy{}, first: 1, targets: map[int]*fullTarget{}, mailbox: "first",
			takes: time.Millisecond, mute: map[uint64]time.Time{}, asked: map[uint64]int{}, brought: map[uint64]int{},
		}
		defer d.rows.close()
		d.c.OldHeld = 0
		d.pages = newFullPages(d.c, 50, &plainReplica{slots: make(chan struct{}, plainHandlers)})
		bounds := func(context.Context) (uint64, uint64, error) {
			d.mu.Lock()
			defer d.mu.Unlock()
			return d.first, d.last, nil
		}
		d.pages.bounds = bounds
		d.pages.copyAt = func(ctx context.Context, _ string, number uint64) (fullCopy, error) {
			found, _, err := fullKept(ctx, number, 50*time.Millisecond, func(ctx context.Context) (fullCopy, error) { return d.get(ctx, number) }, bounds)
			return found, err
		}
		d.pages.row = func(_ context.Context, request fullReadRequest) (fullRowSays, error) {
			d.mu.Lock()
			defer d.mu.Unlock()
			target := d.target(must(d.c.index(request.SID)))
			return fullRowSays{fullRowOf(fullNumber{Number: target.last()}, target.listed).names(), time.Now().UnixNano()}, nil
		}
		d.pages.mailbox = func(context.Context, int) (string, error) {
			d.mu.Lock()
			defer d.mu.Unlock()
			return d.mailbox, nil
		}
		d.pages.alert = d.alert
		d.pages.reader = func(ctx context.Context, request fullOldRequest) (fullOldAnswer, error) {
			d.mu.Lock()
			d.questions++
			silent, reader := d.silent, d.reader
			d.mu.Unlock()
			if silent {
				<-ctx.Done()
				return fullOldAnswer{}, ctx.Err()
			}
			answer := reader.answer(ctx, request)
			reader.answered(len(answer.Texts))
			return answer, nil
		}
		d.open()
		defer func() { d.stop() }()
		run(t, d)
	})
}

func (d *fullDesk) alert(what string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.alerts = append(d.alerts, what)
}

// target is what fan-out knows of a session. The caller holds the lock.
func (d *fullDesk) target(session int) *fullTarget {
	if d.targets[session] == nil {
		d.targets[session] = &fullTarget{}
	}
	return d.targets[session]
}

// open has a reader start that knows nobody.
func (d *fullDesk) open() {
	reader := newFullReader(d.c, d.rows)
	reader.mail.alert = func(sid, what string) { d.alert(sid + ": " + what) }
	reader.copyAt, reader.bounds, reader.consumer = d.get, d.pages.bounds, fullDeskConsumer{d}
	ctx, stop := context.WithCancel(context.Background())
	reader.stops = func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.stops++
		stop()
	}
	var serving sync.WaitGroup
	serving.Go(func() { reader.serve(ctx) })
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reader, d.stop = reader, func() {
		stop()
		serving.Wait()
	}
}

// tells has the consumer say errs to the next calls, and answers how many it has not said before, and how often the reader was
// to stop.
func (d *fullDesk) tells(errs ...error) (unsaid, stops int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	unsaid, d.says = len(d.says), errs
	return unsaid, d.stops
}

// get is one question to the leader.
func (d *fullDesk) get(ctx context.Context, number uint64) (fullCopy, error) {
	d.mu.Lock()
	d.asked[number]++
	d.underWay++
	d.most = max(d.most, d.underWay)
	takes, mute := d.takes, time.Until(d.mute[number])
	d.mu.Unlock()
	if mute > 0 {
		<-ctx.Done()
	}
	fullSleep(ctx, takes)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.underWay--
	if ctx.Err() != nil {
		return fullCopy{}, ctx.Err()
	}
	found, ok := d.copies[number]
	if !ok || number < d.first || number > d.last {
		return fullCopy{}, errPlainNoCopy
	}
	return found, nil
}

// fullDeskConsumer takes the place of the reader's consumer.
type fullDeskConsumer struct{ *fullDesk }

func (d fullDeskConsumer) began() uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.first
}

func (d fullDeskConsumer) copies(ctx context.Context, from, until, reach uint64, count int) (copies []fullCopy, through uint64, err error) {
	fullSleep(ctx, 20*time.Millisecond)
	d.mu.Lock()
	defer d.mu.Unlock()
	through = from - 1
	if len(d.says) != 0 {
		err, d.says = d.says[0], d.says[1:]
		return nil, through, err
	}
	for number := max(from, d.first); number <= d.last && len(copies) < count; number++ {
		if found, ok := d.fullDesk.copies[number]; ok {
			copies = append(copies, found)
			d.brought[number]++
		}
		through = number
	}
	if through >= d.last || from > d.last {
		through = max(through, until)
	}
	return copies, through, ctx.Err()
}

// store adds a copy for each of sessions, which names the session's last one, and answers their numbers.
func (d *fullDesk) store(sessions ...int) (numbers []uint64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, session := range sessions {
		target := d.target(session)
		d.last++
		d.copies[d.last] = fullCopy{fullStored{number: d.last, at: time.Now().UnixNano(), session: int32(session), message: d.last, before: target.last()}, fullBody(d.last, time.Now(), 100)}
		target.lists(target.last(), d.last)
		numbers = append(numbers, d.last)
	}
	return numbers
}

// mail stores count copies for the session of the tests, each behind one of another session, and answers their numbers.
func (d *fullDesk) mail(count int) (numbers []uint64) {
	for range count {
		numbers = append(numbers, d.store(fullDeskOther, fullDeskSession)[1])
	}
	return numbers
}

// ages has all that is stored be old.
func (d *fullDesk) ages() {
	for range 51 {
		d.store(fullDeskOther)
	}
	// The replica knows the mailbox's last number for a second.
	time.Sleep(1100 * time.Millisecond)
}

// next is one question of a session to the replica, as this admits it.
func (d *fullDesk) next(session int, place uint64) fullPage {
	d.t.Helper()
	ctx, stop := context.WithTimeout(context.Background(), fullQuestionIn)
	defer stop()
	replica := d.pages.replica
	replica.slots <- struct{}{}
	replica.held.Add(1)
	defer func() {
		replica.held.Add(-1)
		<-replica.slots
	}()
	request := fullReadRequest{SID: d.c.name(session), Have: place}
	row, err := d.pages.row(ctx, request)
	if err != nil {
		d.t.Fatal(err)
	}
	page, err := d.pages.next(ctx, request, place, row)
	if err != nil {
		d.t.Errorf("the session at %d gets %v", place, err)
	}
	if page.wait != 0 && (page.wait > fullOldMost || len(page.texts) != 0 || page.more || page.why == "") {
		d.t.Errorf("the session at %d is to wait: %+v", place, page)
	}
	// A page follows on what the session has, or on what it is told that it has lost.
	for i, text := range page.texts {
		before := max(place, page.gone)
		if i != 0 {
			before = page.texts[i-1].Number
		}
		if text.Before != before {
			d.t.Errorf("the session at %d gets copy %d, which names %d as the one before it", before, text.Number, text.Before)
		}
	}
	return page
}

// fullDeskGot is what a session got until it had all, or was told to have lost.
type fullDeskGot struct {
	numbers, beside []uint64
	gone            uint64
	questions       int
	took            time.Duration
}

// all asks as a session does until it has all. It gives up after ten minutes.
func (d *fullDesk) all(session int, place uint64) (got fullDeskGot) {
	d.t.Helper()
	for began := time.Now(); time.Since(began) < 10*time.Minute; {
		page := d.next(session, place)
		got.questions++
		got.beside = append(got.beside, page.beside...)
		if page.gone != 0 {
			got.gone, place = page.gone, page.gone
		}
		for _, text := range page.texts {
			got.numbers, place = append(got.numbers, text.Number), text.Number
		}
		if page.wait == 0 && !page.more {
			got.took = time.Since(began)
			return got
		}
		time.Sleep(page.wait + time.Millisecond)
	}
	d.t.Errorf("the session at %d does not come to its end, after %d copies", place, len(got.numbers))
	return got
}

// fetched has the session ask with place until a page comes, and answers that.
func (d *fullDesk) fetched(place uint64) (page fullPage) {
	d.t.Helper()
	for range 20 {
		if page = d.next(fullDeskSession, place); page.wait == 0 {
			return page
		}
		time.Sleep(page.wait)
	}
	d.t.Fatalf("no page for the session at %d", place)
	return page
}

func (d *fullDesk) want(name string, got, want []uint64) {
	d.t.Helper()
	if !slices.Equal(got, want) {
		d.t.Errorf("%s: the session got %d copies, want %d: %v and not %v", name, len(got), len(want), got, want)
	}
}

func (d *fullDesk) raised() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.alerts)
}

func (d *fullDesk) quiet() {
	d.t.Helper()
	if alerts := d.raised(); len(alerts) != 0 {
		d.t.Errorf("there are alerts: %v", alerts)
	}
}

func TestFullReaderAsked(t *testing.T) {
	for _, row := range []struct {
		name   string
		after  uint64
		border uint64
		reader bool
	}{
		{"reader overlaps routing border", 0, 475, true},
		{"replica starts in overlap", 448, 450, false},
		{"reader starts below routing border", 446, 475, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			fullDeskTest(t, func(t *testing.T, d *fullDesk) {
				numbers := d.mail(250)
				first := sort.Search(len(numbers), func(i int) bool { return numbers[i] > row.after })
				place, count := row.after, first
				for page := d.fetched(place); ; page = d.fetched(place) {
					if len(page.texts) == 0 {
						t.Fatalf("page after %d contains no copies", place)
					}
					again := d.next(fullDeskSession, place)
					if again.read != page.read || len(again.texts) != len(page.texts) || !slices.EqualFunc(again.texts, page.texts, func(a, b fullText) bool {
						return a.Number == b.Number && a.Before == b.Before
					}) {
						t.Fatalf("page after %d was not resent unchanged", place)
					}
					for _, text := range page.texts {
						if count >= len(numbers) || text.Number != numbers[count] {
							t.Fatalf("copy %d at index %d does not match the complete sequence", text.Number, count)
						}
						if wantReader := text.Number < row.border; wantReader != page.read {
							t.Errorf("copy %d comes from reader %t, want %t at border %d", text.Number, page.read, wantReader, row.border)
						}
						place, count = text.Number, count+1
					}
					if !page.more {
						break
					}
				}
				if count != len(numbers) {
					t.Errorf("the session has %d copies of %d", count-first, len(numbers)-first)
				}
				for _, number := range numbers[first:] {
					if reader := number < row.border; reader && (d.brought[number] != 1 || d.asked[number] != 0) || !reader && d.asked[number] == 0 {
						t.Errorf("copy %d was brought %d times and asked for %d times", number, d.brought[number], d.asked[number])
					}
				}
				if (d.questions != 0) != row.reader {
					t.Errorf("reader questions %d, want reader used %t", d.questions, row.reader)
				}
				d.quiet()
			})
		})
	}
}

// TestFullPageWhole has a new session with three new copies get all of them from a replica, and the reader is never asked,
// also where the row does not say that the oldest one is the first. Where another one lies between, the reader has it.
func TestFullPageWhole(t *testing.T) {
	for _, row := range []struct {
		name string
		cuts int
		asks bool
	}{
		{"the row is whole", 0, false},
		{"the row does not say what is before the oldest one", 1, false},
		{"the row lacks the oldest one", 2, true},
	} {
		fullDeskTest(t, func(t *testing.T, d *fullDesk) {
			for range 10 {
				d.store(fullDeskOther)
			}
			numbers := d.mail(3)
			target := d.targets[fullDeskSession]
			target.listed = target.listed[row.cuts:]
			got := d.all(fullDeskSession, 0)
			d.want(row.name, got.numbers, numbers)
			if asked := d.questions != 0; asked != row.asks || got.gone != 0 {
				t.Errorf("%s: the reader is asked %d times, and the session is told that %d has gone", row.name, d.questions, got.gone)
			}
			d.quiet()
		})
	}
}

// TestFullPageGuard has the oldest copy of a page draw no answer for 20 seconds, and nothing is old. Nobody says more in a
// page without a copy, so the session asks once in five seconds at most, and then has every copy.
func TestFullPageGuard(t *testing.T) {
	for _, cuts := range []int{0, 1} {
		fullDeskTest(t, func(t *testing.T, d *fullDesk) {
			numbers := d.mail(3)
			d.targets[fullDeskSession].listed = d.targets[fullDeskSession].listed[cuts:]
			d.mute[numbers[0]] = time.Now().Add(20 * time.Second)
			got := d.all(fullDeskSession, 0)
			d.want("no answer for a while", got.numbers, numbers)
			if most := int(got.took/fullOldLeast) + 2; got.questions > most || got.took > 20*time.Second+2*fullOldMost {
				t.Errorf("the session asks %d times in %s, want at most %d times", got.questions, got.took, most)
			}
			if cuts != 0 && d.questions != 0 {
				t.Errorf("the reader is asked %d times for copies of which none is old", d.questions)
			}
			d.quiet()
		})
	}
}

// TestFullPageHole has a new copy be damaged, one that the row names wrongly, and one that stands beside the chain, all of
// them near. The replica hands the session to the reader, whose page names the loss.
func TestFullPageHole(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(d *fullDesk, numbers []uint64)
		// lost is the index of the lost copy, or below 0, and beside that of the one beside the chain.
		lost, beside, alerts int
	}{
		{"a damaged copy", func(d *fullDesk, numbers []uint64) { delete(d.copies, numbers[4]) }, 4, -1, 1},
		{"the oldest one is damaged", func(d *fullDesk, numbers []uint64) { delete(d.copies, numbers[0]) }, 0, -1, 1},
		{"a wrong number in the row", func(d *fullDesk, numbers []uint64) { d.targets[fullDeskSession].listed[5]-- }, -1, -1, 0},
		{"a copy beside the chain", func(d *fullDesk, numbers []uint64) {
			next := d.copies[numbers[5]]
			next.before = numbers[3]
			d.copies[numbers[5]] = next
		}, -1, 4, 1},
	} {
		fullDeskTest(t, func(t *testing.T, d *fullDesk) {
			numbers := d.mail(10)
			row.change(d, numbers)
			got := d.all(fullDeskSession, 0)
			want, gone := slices.Clone(numbers), uint64(0)
			var beside []uint64
			if row.lost >= 0 {
				gone, want = numbers[row.lost], slices.Delete(want, row.lost, row.lost+1)
			}
			if row.beside >= 0 {
				beside, want = []uint64{numbers[row.beside]}, slices.Delete(want, row.beside, row.beside+1)
			}
			d.want(row.name, got.numbers, want)
			if got.gone != gone || !slices.Equal(got.beside, beside) || len(d.raised()) != row.alerts {
				t.Errorf("%s: the session is told that %d has gone, want %d, and that %v stand beside its chain, want %v; alerts: %v", row.name, got.gone, gone, got.beside, beside, d.raised())
			}
		})
	}
}

// TestFullPageRights has a project turn private while its copies wait, at the reader and at a replica.
func TestFullPageRights(t *testing.T) {
	for _, old := range []bool{true, false} {
		fullDeskTest(t, func(t *testing.T, d *fullDesk) {
			numbers := d.mail(20)
			if old {
				d.ages()
			}
			private := false
			d.pages.withheld = func(_ string, text fullText) bool { return private && text.Number == numbers[10] }
			before := d.fetched(0)
			private = true
			page := d.next(fullDeskSession, 0)
			if len(before.texts) != 20 || len(page.texts) != 20 || page.read != old {
				t.Fatalf("the pages have %d and %d copies, and come from the reader: %t", len(before.texts), len(page.texts), page.read)
			}
			for i, text := range page.texts {
				if text.Number != numbers[i] || (text.Body == nil) != (i == 10) || before.texts[i].Body == nil {
					t.Errorf("copy %d goes out as %d with %d bytes, and with %d before", numbers[i], text.Number, len(text.Body), len(before.texts[i].Body))
				}
			}
		})
	}
}

// TestFullPagePlaces has more sessions ask than the replica has places for their copies. It reads no more at once than it
// has places, whoever finds none within a second is told to wait, and all have their copies.
func TestFullPagePlaces(t *testing.T) {
	fullDeskTest(t, func(t *testing.T, d *fullDesk) {
		const sessions = 150
		d.takes = 1100 * time.Millisecond
		d.pages.near = math.MaxUint64
		all := make([]int, sessions)
		for i := range all {
			all[i] = i
		}
		for range 3 {
			d.store(all...)
		}
		waits := 0
		var mu sync.Mutex
		var asking sync.WaitGroup
		for session := range sessions {
			asking.Go(func() {
				if page := d.next(session, 0); page.wait != 0 {
					mu.Lock()
					defer mu.Unlock()
					if waits++; page.why != fullWaitsForPlace || page.wait < fullOldLeast {
						t.Errorf("session %d gets %+v", session, page)
					}
				}
			})
		}
		asking.Wait()
		if waits == 0 || d.most > fullPlaces {
			t.Errorf("%d sessions are told to wait, and %d copies were read at once, want at most %d", waits, d.most, fullPlaces)
		}
		for session := range sessions {
			asking.Go(func() {
				if got := d.all(session, 0); len(got.numbers) != 3 {
					t.Errorf("session %d got %d copies of 3", session, len(got.numbers))
				}
			})
		}
		asking.Wait()
	})
}

// TestFullPageEdges has one question for the mailbox's first and last number get no answer for a while. The others go on
// with those that are known.
func TestFullPageEdges(t *testing.T) {
	fullDeskTest(t, func(t *testing.T, d *fullDesk) {
		d.mail(1)
		var asked atomic.Int32
		bounds := d.pages.bounds
		d.pages.bounds = func(ctx context.Context) (uint64, uint64, error) {
			if asked.Add(1) == 2 {
				<-ctx.Done()
				return 0, 0, ctx.Err()
			}
			return bounds(ctx)
		}
		must(d.pages.edges(t.Context()))
		time.Sleep(1500 * time.Millisecond)
		var asking sync.WaitGroup
		asking.Go(func() { must(d.pages.edges(t.Context())) })
		synctest.Wait()
		for range 50 {
			must(d.pages.edges(t.Context()))
		}
		if asked := asked.Load(); asked != 2 {
			t.Errorf("%d requests ask for the mailbox's numbers while one answer is awaited", asked-1)
		}
		asking.Wait()
	})
}

// TestFullReaderRestored has the mailbox be another one while a page waits, with other copies under its numbers.
func TestFullReaderRestored(t *testing.T) {
	fullDeskTest(t, func(t *testing.T, d *fullDesk) {
		numbers := d.mail(250)
		d.ages()
		place := numbers[len(d.fetched(0).texts)-1]
		d.next(fullDeskSession, place)
		d.mu.Lock()
		// The mailbox ends with the session's copy 150 again, and the session has its later mail anew.
		for number := numbers[149] + 1; number <= d.last; number++ {
			delete(d.copies, number)
		}
		d.last, d.mailbox = numbers[149], "second"
		for _, session := range []int{fullDeskSession, fullDeskOther} {
			target := d.targets[session]
			target.listed = slices.DeleteFunc(target.listed, func(number uint64) bool { return number > d.last })
		}
		d.mu.Unlock()
		for range 100 {
			d.store(fullDeskOther)
		}
		later := d.mail(5)
		d.ages()
		got := d.all(fullDeskSession, place)
		had := slices.Index(numbers, place) + 1
		d.want("another mailbox", got.numbers, append(slices.Clone(numbers[had:150]), later...))
		if got.gone != 0 {
			t.Errorf("in another mailbox the session is told that %d has gone", got.gone)
		}
		d.quiet()
	})
}

// TestFullReaderSilent has no word come from the reader for five minutes. Each session is told to wait, at different moments,
// the replica raises one alert after two minutes, and then all have their copies.
func TestFullReaderSilent(t *testing.T) {
	fullDeskTest(t, func(t *testing.T, d *fullDesk) {
		d.silent = true
		numbers := d.mail(100)
		d.ages()
		waits := map[time.Duration]bool{}
		for began := time.Now(); time.Since(began) < 5*time.Minute; {
			asked := time.Now()
			page := d.next(fullDeskSession, 0)
			if page.wait < fullOldLeast || page.wait > fullOldMost || page.why != fullWaitsForReader || time.Since(asked) > fullOldWord+100*time.Millisecond {
				t.Errorf("without the reader the session gets %+v after %s", page, time.Since(asked))
			}
			if alerts := d.raised(); time.Since(began) < fullReaderSilent && len(alerts) != 0 || time.Since(began) > fullReaderSilent+2*fullOldMost && len(alerts) != 1 {
				t.Errorf("after %s there are %d alerts: %v", time.Since(began), len(alerts), alerts)
			}
			waits[page.wait] = true
			time.Sleep(page.wait)
		}
		if len(waits) < 5 {
			t.Errorf("the session is told to wait for %d different times", len(waits))
		}
		d.silent = false
		got := d.all(fullDeskSession, 0)
		d.want("the reader is there again", got.numbers, numbers)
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
			d.store(all...)
		}
		var asking sync.WaitGroup
		for session := range sessions {
			asking.Go(func() {
				if got := d.all(session, 0); len(got.numbers) != 150 || got.gone != 0 || got.took > 3*fullOldMost {
					t.Errorf("session %d has %d copies of 150 after %s", session, len(got.numbers), got.took)
				}
			})
		}
		time.Sleep(30 * time.Millisecond)
		d.stop()
		d.open()
		asking.Wait()
		d.quiet()
	})
}

// TestFullReaderStays has the reader's consumer be deleted, not be found and bring nothing, and then has another reader get
// the right to read. It goes on until then, and stops.
func TestFullReaderStays(t *testing.T) {
	fullDeskTest(t, func(t *testing.T, d *fullDesk) {
		numbers := d.mail(250)
		d.ages()
		d.tells(jetstream.ErrConsumerDeleted, jetstream.ErrConsumerNotFound, errors.New("the consumer brings nothing"))
		got := d.all(fullDeskSession, 0)
		d.want("the consumer is gone three times", got.numbers, numbers)
		if unsaid, stops := d.tells(errFullNoRight); stops != 0 || unsaid != 0 {
			t.Errorf("the reader stops %d times, and %d errors were never said", stops, unsaid)
		}
		d.next(fullDeskSession, 0)
		if _, stops := d.tells(); stops != 1 {
			t.Errorf("without the right to read the reader stops %d times, want 1", stops)
		}
		d.quiet()
	})
}

func TestFullReaderPauses(t *testing.T) {
	fullDeskTest(t, func(t *testing.T, d *fullDesk) {
		const calls = 1000
		numbers := d.mail(20)
		d.ages()
		d.tells(slices.Repeat([]error{errors.New("no consumer can be made")}, calls)...)
		began := time.Now()
		d.next(fullDeskSession, 0)
		for range 1000 {
			d.reader.wake()
			time.Sleep(5 * time.Millisecond)
		}
		unsaid, _ := d.tells()
		if most := int(time.Since(began)/fullOldTick) + 1; calls-unsaid > most {
			t.Errorf("in %s the reader calls a consumer that fails %d times, want at most %d", time.Since(began), calls-unsaid, most)
		}
		got := d.all(fullDeskSession, 0)
		d.want("the consumer brings copies again", got.numbers, numbers)
	})
}

// TestFullReaderLower has a program stop before its agent has handled a page, and the next one start again from the
// session's place, when the reader has dropped the copies between.
func TestFullReaderLower(t *testing.T) {
	fullDeskTest(t, func(t *testing.T, d *fullDesk) {
		numbers := d.mail(200)
		place := uint64(0)
		for range 3 {
			texts := d.fetched(place).texts
			place = texts[len(texts)-1].Number
		}
		got := d.all(fullDeskSession, numbers[9])
		d.want("a lower place", got.numbers, numbers[10:])
		d.quiet()
	})
}

// TestFullReaderTurn has more sessions ask at once for pages that are ready than the servers can take in time. Those for
// which there is no room are told to wait.
func TestFullReaderTurn(t *testing.T) {
	fullDeskTest(t, func(t *testing.T, d *fullDesk) {
		numbers := d.mail(250)
		d.ages()
		place := numbers[len(d.fetched(0).texts)-1]
		room := int(fullOldHandsOut * fullOldInTime.Seconds())
		d.reader.answered(-room)
		if page := d.next(fullDeskSession, place); page.wait < fullOldLeast || page.why != fullOldReading && page.why != fullOldBusy {
			t.Errorf("where there is no room the session gets %+v", page)
		}
		d.reader.answered(room)
		got := d.all(fullDeskSession, place)
		d.want("when there is room again", got.numbers, numbers[slices.Index(numbers, place)+1:])
	})
}

// TestFullReaderLeft has a replica wait no longer when its page is ready. The reader does not count these copies as on their way.
func TestFullReaderLeft(t *testing.T) {
	fullDeskTest(t, func(t *testing.T, d *fullDesk) {
		numbers := d.mail(20)
		d.ages()
		ctx, stop := context.WithTimeout(t.Context(), 10*time.Millisecond)
		defer stop()
		listed := slices.Clone(numbers)
		slices.Reverse(listed)
		answer := d.reader.answer(ctx, fullOldRequest{SID: d.c.name(fullDeskSession), Listed: listed, Whole: true, Old: math.MaxUint64, Mailbox: "first"})
		time.Sleep(time.Second)
		d.reader.mu.Lock()
		answering, sent := d.reader.mail.answering, len(d.reader.mail.sessions[fullDeskSession].page)
		d.reader.mu.Unlock()
		if answer.RetryAfter == 0 || answering != 0 || sent != len(numbers) {
			t.Errorf("the replica hears %+v; %d copies are on their way, and the page has %d", answer, answering, sent)
		}
		got := d.all(fullDeskSession, 0)
		d.want("a page that nobody waited for", got.numbers, numbers)
	})
}

// TestFullReaderWaits has many sessions be told to wait at one moment.
func TestFullReaderWaits(t *testing.T) {
	waits := map[time.Duration]bool{}
	for range 1000 {
		wait := fullOldWait()
		if wait < fullOldLeast || wait > fullOldMost {
			t.Fatalf("a session is to wait %s", wait)
		}
		waits[wait.Round(time.Second)] = true
	}
	if len(waits) < 20 {
		t.Errorf("1000 sessions come back within %d seconds", len(waits))
	}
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
