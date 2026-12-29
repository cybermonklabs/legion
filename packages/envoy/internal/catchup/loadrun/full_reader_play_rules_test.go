//go:build catchupload

package loadrun

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	fullPlayStep = 50 * time.Millisecond
	// What was measured of the servers: the copies a second by one consumer, and the time that a new one takes.
	fullPlayConsumer = 45_000
	fullPlayNew      = 73 * time.Millisecond
	fullPlayHour     = 868_000
	fullPlaySessions = 21_700
	fullPlayGiB      = 1 << 30 / 7567
	fullPlayBlock    = 2450

	fullPlayNever = time.Duration(math.MaxInt64)

	fullPlayWithin = 4 * time.Minute
)

// fullPlay is a return of many sessions, played through without a server. What is read next and what goes out is decided by
// the reader's own functions, and the time that the reads take is what was measured of the servers. Its first session loses
// every page that it gets, and must hold up no other.
type fullPlay struct {
	t      *testing.T
	c      fullConfig
	random *rand.Rand
	mail   *fullOldMail
	now    time.Duration

	// own is the session of each copy, and before the number that it names; the first copy has the number 1. numbers is the
	// copies of each session by its chain, the oldest first.
	own     []int32
	before  []uint64
	numbers [][]uint64
	first   uint64
	// The mailbox has no copy in holes, and one that cannot be read in unread. The leader never answers for one in mute.
	holes, unread, mute map[uint64]bool
	// once is how many of the consumers that come to a number leave it out.
	once map[uint64]int
	// late is how often the leader says that it has nothing under a number before it has the copy.
	late map[uint64]int
	// rows takes the place of what the row of a session names, the newest first, and rowed is when it was stored.
	rows  map[int][]uint64
	rowed map[int]time.Time
	// lossy is the share of the answers that do not arrive. The silent sessions ask once and never again, and nobody waits
	// for the stuck ones to have all.
	lossy         float64
	silent, stuck map[int]bool
	// longer is how long a session that was away for days may wait, and pages when it got one.
	longer map[int]time.Duration
	pages  map[int][]time.Duration
	// fits says that every row is right, so that nobody has a reason to distrust one.
	fits bool

	place  []uint64
	got    []int
	asksAt []time.Duration
	// came is when a session asked first, and done when it had all, or below 0.
	came, done []time.Duration
	open       []bool
	left       int
	lost       map[int][]uint64
	gaps       map[int]int
	notices    []fullPlayGap
	beside     map[int][]uint64
	waits      map[int]int
	said       []fullPlaySaid
	alerts     []string

	lacks    func() uint64
	lacking  uint64
	consumer fullConsumer
	// at is the number that the consumer brings next, and made counts how often it was brought to another one. starts is where
	// each way up began, and read counts the numbers that were read. loads is how often each block was read from the disk;
	// the server still has the recent ones.
	at     uint64
	made   int
	read   int
	starts []uint64
	loads  map[uint64]int
	recent []uint64
	up     time.Duration
	// reading, making and full are the time that the reader took to read, to bring the consumer to another number, and to
	// wait until there was memory again.
	reading, making, full time.Duration
	held                  int
	// meanwhile is called while the consumer reads.
	meanwhile func(work fullOldWork)
	// gets counts the questions to the leader, and asked is whose question it answers at answersAt.
	gets      int
	asked     *fullOldSession
	answersAt time.Duration
}

type fullPlaySaid struct {
	session int
	answer  fullOldAnswer
}

func newFullPlay(t *testing.T, most, sessions int) *fullPlay {
	p := &fullPlay{
		t: t, c: fullConfigOf(1, 1, 1), random: rand.New(rand.NewPCG(1, 2)), own: []int32{-1}, before: []uint64{0}, numbers: make([][]uint64, sessions), first: 1,
		holes: map[uint64]bool{}, unread: map[uint64]bool{}, once: map[uint64]int{}, mute: map[uint64]bool{}, late: map[uint64]int{},
		rows: map[int][]uint64{}, rowed: map[int]time.Time{}, silent: map[int]bool{}, stuck: map[int]bool{0: true}, longer: map[int]time.Duration{}, pages: map[int][]time.Duration{}, fits: true,
		place: make([]uint64, sessions), got: make([]int, sessions), asksAt: make([]time.Duration, sessions), came: make([]time.Duration, sessions), done: make([]time.Duration, sessions), open: make([]bool, sessions),
		lost: map[int][]uint64{}, gaps: map[int]int{}, beside: map[int][]uint64{}, waits: map[int]int{}, loads: map[uint64]int{},
	}
	p.mail = newFullOldMail(most, fullOldAhead, fullOldNear, func(sid, what string) { p.alerts = append(p.alerts, sid+": "+what) })
	p.lacks = func() uint64 { return 0 }
	p.consumer.bounds = func(context.Context) (uint64, uint64, error) { return p.first, uint64(len(p.own)) - 1, nil }
	return p
}

// store gives session a copy, or with beside one that stands beside its chain.
func (p *fullPlay) store(session int, beside bool) uint64 {
	number, before := uint64(len(p.own)), uint64(0)
	if all := p.numbers[session]; len(all) != 0 {
		before = all[len(all)-1]
	}
	p.own, p.before = append(p.own, int32(session)), append(p.before, before)
	if !beside {
		p.numbers[session] = append(p.numbers[session], number)
	}
	return number
}

// deal stores count copies, each for any one of the sessions from the one with the number from on.
func (p *fullPlay) deal(count, from int) {
	for range count {
		p.store(from+p.random.IntN(len(p.numbers)-from), false)
	}
}

// fill stores count copies that nobody lacks.
func (p *fullPlay) fill(count int) {
	for range count {
		p.own, p.before = append(p.own, -1), append(p.before, 0)
	}
}

// atOnce has the sessions ask within about 15 seconds, as they do when all connect at once.
func (p *fullPlay) atOnce() {
	for session := range p.asksAt {
		p.asksAt[session] = time.Duration(min(max(7.4+1.75*p.random.NormFloat64(), 0), 15) * float64(time.Second))
	}
}

// alone has the sessions from the one with the number from on not come back.
func (p *fullPlay) alone(from int) {
	for session := from; session < len(p.asksAt); session++ {
		p.asksAt[session] = fullPlayNever
	}
}

func (p *fullPlay) evenly(over time.Duration) {
	for session := range p.asksAt {
		p.asksAt[session] = time.Duration(p.random.Int64N(int64(over)))
	}
}

// rowOf is what fan-out's row names once the copies of session from the one with index from on have been listed.
func (p *fullPlay) rowOf(session, from int) []uint64 {
	all, target := p.numbers[session], &fullTarget{}
	for _, number := range all[from:] {
		target.lists(p.before[number], number)
	}
	return fullRowOf(fullNumber{Number: target.last()}, target.listed).names()
}

func (p *fullPlay) names(session int) []uint64 {
	if listed, ok := p.rows[session]; ok {
		return listed
	}
	all := p.numbers[session]
	return p.rowOf(session, max(0, len(all)-fullRowNames))
}

func (p *fullPlay) clock() time.Time { return time.Unix(1_000_000, 0).Add(p.now) }

// play goes on until every session has all of its copies, but the first one and those that are stuck or silent. It fails
// where one waits longer than within for that from its own return on, and answers how long the longest one waited of those
// that were not away for days.
func (p *fullPlay) play(within time.Duration) (longest time.Duration) {
	p.t.Helper()
	copy(p.came, p.asksAt)
	for session, all := range p.numbers {
		if p.done[session] = -1; len(all) != 0 && !p.stuck[session] && !p.silent[session] && p.asksAt[session] != fullPlayNever {
			p.left++
		}
	}
	for p.left > 0 {
		p.step()
		if p.now%time.Second != 0 {
			continue
		}
		for session, came := range p.came {
			if came < p.now-max(within, p.longer[session]) && p.done[session] < 0 && len(p.numbers[session]) != 0 && !p.stuck[session] && !p.silent[session] {
				p.t.Fatalf("%s has %d of %d copies %s after its return, and %d sessions do not have all; the reader holds %d copies and stands at %d of %d on its way up %d", p.c.name(session), p.got[session], len(p.numbers[session]), max(within, p.longer[session]), p.left, p.mail.held, p.mail.nears.position, len(p.own), p.mail.ways)
			}
		}
	}
	for session, done := range p.done {
		if done >= 0 && p.longer[session] == 0 {
			longest = max(longest, done-p.came[session])
		}
	}
	return longest
}

func (p *fullPlay) step() {
	for session, at := range p.asksAt {
		if at <= p.now && !p.open[session] {
			p.ask(session)
		}
	}
	if p.now%fullOldTick == 0 {
		p.mail.tick(p.clock())
	}
	p.hear()
	p.asksLeader()
	p.goesUp()
	p.mail.answering -= min(p.mail.answering, int(fullOldHandsOut*fullPlayStep.Seconds()))
	p.now += fullPlayStep
}

func (p *fullPlay) ask(session int) {
	above, whole := fullAbove(p.names(session), p.place[session])
	if len(above) == 0 {
		p.asksAt[session] = fullPlayNever
		return
	}
	request := fullOldRequest{SID: p.c.name(session), After: p.place[session], Listed: above, Whole: whole, Old: math.MaxUint64, Last: uint64(len(p.own)) - 1, Mailbox: "first"}
	if rowed := p.rowed[session]; !rowed.IsZero() {
		request.Rowed = rowed.UnixNano()
	}
	p.open[session] = true
	p.mail.ask(p.clock(), session, request, func(answer fullOldAnswer) { p.said = append(p.said, fullPlaySaid{session, answer}) })
}

// hear has the sessions get what the reader has said.
func (p *fullPlay) hear() {
	p.held = max(p.held, p.mail.held)
	for _, said := range p.said {
		session, answer := said.session, said.answer
		p.open[session] = false
		if len(answer.Texts) == 0 && answer.Gone == 0 && answer.RetryAfter == 0 {
			p.t.Fatalf("%s gets a page without a copy and without a loss", p.c.name(session))
		}
		if w := p.mail.sessions[session]; p.fits && w != nil && w.distrusts {
			p.t.Fatalf("%s rides from its place although its row is right", p.c.name(session))
		}
		switch {
		case p.silent[session]:
			p.asksAt[session] = fullPlayNever
			continue
		case answer.RetryAfter != 0:
			p.waits[session]++
			p.asksAt[session] = p.now + time.Duration(answer.RetryAfter)*time.Millisecond
			continue
		case session == 0 || p.random.Float64() < p.lossy:
			p.asksAt[session] = p.now + fullQuestionIn
			continue
		}
		p.asksAt[session] = p.now + 2*fullPlayStep
		if p.longer[session] != 0 {
			p.pages[session] = append(p.pages[session], p.now)
		}
		p.beside[session] = append(p.beside[session], answer.Beside...)
		all := p.numbers[session]
		for ; p.got[session] < len(all) && all[p.got[session]] <= answer.Gone; p.got[session]++ {
			p.lost[session] = append(p.lost[session], all[p.got[session]])
		}
		if answer.Gone != 0 {
			p.gaps[session]++
			p.notices = append(p.notices, fullPlayGap{session, fullGap{p.clock(), p.place[session], answer.Gone, answer.First}})
		}
		p.place[session] = max(p.place[session], answer.Gone)
		for _, text := range answer.Texts {
			if p.got[session] == len(all) || text.Number != all[p.got[session]] {
				p.t.Fatalf("%s gets copy %d behind %d, and lacks %v", p.c.name(session), text.Number, p.place[session], all[p.got[session]:min(len(all), p.got[session]+3)])
			}
			p.place[session] = text.Number
			p.got[session]++
		}
		if p.got[session] == len(all) && p.done[session] < 0 {
			p.done[session] = p.now
			if !p.stuck[session] {
				p.left--
			}
		}
	}
	p.said = p.said[:0]
}

func (p *fullPlay) asksLeader() {
	if p.asked != nil {
		if p.now < p.answersAt {
			return
		}
		p.mail.answered(p.clock(), p.asked, fullFoundNothing, fullText{}, 0)
		p.asked = nil
	}
	for w := p.mail.asksNext(p.clock()); w != nil; w = p.mail.asksNext(p.clock()) {
		p.gets++
		if p.mute[w.asks] {
			p.asked, p.answersAt = w, p.now+fullAnswerWithin
			return
		}
		found, text := p.look(w.session, w.asks)
		p.mail.answered(p.clock(), w, found, text, p.first)
		p.hear()
	}
}

func (p *fullPlay) look(session int, number uint64) (fullOldFound, fullText) {
	switch {
	case number < p.first:
		return fullFoundGone, fullText{}
	case number >= uint64(len(p.own)):
		return fullFoundBeyond, fullText{}
	case p.late[number] > 0:
		p.late[number]--
		return fullFoundAbsent, fullText{}
	case p.holes[number]:
		return fullFoundAbsent, fullText{}
	case p.unread[number]:
		return fullFoundUnread, fullText{}
	case int(p.own[number]) != session:
		return fullFoundOther, fullText{}
	}
	return fullFoundCopy, fullText{Number: number, Before: p.before[number]}
}

func (p *fullPlay) load(number uint64) {
	block := number / fullPlayBlock
	if i := slices.Index(p.recent, block); i >= 0 {
		p.recent = slices.Delete(p.recent, i, i+1)
	} else {
		p.loads[block]++
	}
	if p.recent = append(p.recent, block); len(p.recent) > 4 {
		p.recent = p.recent[1:]
	}
}

func (p *fullPlay) goesUp() {
	for p.up += fullPlayStep; p.up > 0; {
		ways := p.mail.ways
		work := p.mail.work(p.clock())
		if work.count == 0 {
			if p.mail.most != 0 && p.mail.held >= p.mail.most {
				p.full += p.up
			}
			p.up = 0
			return
		}
		if p.mail.ways != ways {
			p.starts = append(p.starts, work.from)
		}
		if p.at != work.from {
			p.made++
			p.at, p.lacking = work.from, p.lacks()
			p.up -= fullPlayNew
			p.making += fullPlayNew
		}
		var reads []fullOldRead
		last, through, count := uint64(len(p.own))-1-p.lacking, work.from-1, 0
		for number := max(work.from, p.first); number <= last && count < work.count; number++ {
			through = number
			count++
			if number%fullPlayBlock == 0 || count == 1 {
				p.load(number)
			}
			switch {
			case p.once[number] > 0:
				p.once[number]--
			case !p.holes[number] && !p.unread[number] && p.own[number] >= 0:
				reads = append(reads, fullOldRead{int(p.own[number]), fullText{Number: number, Before: p.before[number]}})
			}
		}
		if p.at = through + 1; through < work.until && (through >= last || last < work.from) {
			var err error
			if through, err = p.consumer.ends(p.t.Context(), through, work.until); err != nil {
				p.at = 0
				p.up -= fullOldTick
				p.making += fullOldTick
			}
		} else {
			p.consumer.behind = 0
		}
		p.read += count
		if p.meanwhile != nil {
			p.meanwhile(work)
		}
		took := time.Millisecond + time.Duration(count)*time.Second/fullPlayConsumer
		p.up -= took
		p.reading += took
		p.mail.brought(p.clock(), work, reads, through, p.first)
		p.hear()
	}
}

// spent says for what the reader took its time.
func (p *fullPlay) spent() string {
	waits := 0
	for _, times := range p.waits {
		waits += times
	}
	return fmt.Sprintf("it read for %.0f s, %.0f copies a second in that time; %.0f s went to bringing the consumer to %d numbers, and %.0f s to waiting for memory; %d questions were told to wait", p.reading.Seconds(), float64(p.read)/max(p.reading.Seconds(), 0.001), p.making.Seconds(), p.made, p.full.Seconds(), waits)
}

// most is how often one block was read from the disk at most.
func (p *fullPlay) most() (most int) {
	for _, times := range p.loads {
		most = max(most, times)
	}
	return most
}

// TestFullPlay has many sessions come back, in the cases for which the form of the reader was chosen. Every row is right, so
// each session has all of its copies by the consumer alone.
func TestFullPlay(t *testing.T) {
	for _, row := range []struct {
		name   string
		play   func(p *fullPlay)
		most   int
		within time.Duration
		judge  func(t *testing.T, p *fullPlay)
	}{
		{"an hour", func(p *fullPlay) {
			p.deal(fullPlayHour, 0)
			p.atOnce()
		}, 4 * fullPlayGiB, fullPlayWithin, nil},
		{"an hour, and a tenth comes later", func(p *fullPlay) {
			p.deal(fullPlayHour, 0)
			p.atOnce()
			for session := 1; session < fullPlaySessions; session += 10 {
				p.asksAt[session] += 15 * time.Second
			}
		}, 2 * fullPlayGiB, fullPlayWithin, nil},
		{"four hours", func(p *fullPlay) {
			p.deal(4*fullPlayHour, 0)
			p.atOnce()
		}, 4 * fullPlayGiB, fullPlayWithin, nil},
		{"four hours, and new sessions for a minute", func(p *fullPlay) {
			p.deal(4*fullPlayHour, 0)
			p.atOnce()
			for i := range 600 {
				p.asksAt[1+i*36] = 30*time.Second + time.Duration(i)*time.Minute/600
			}
		}, 4 * fullPlayGiB, fullPlayWithin, func(t *testing.T, p *fullPlay) {
			if most := p.most(); most > 3 {
				t.Errorf("one block was read %d times, want at most 3", most)
			}
		}},
		{"four hours, evenly over 200 s", func(p *fullPlay) {
			p.deal(4*fullPlayHour, 0)
			p.evenly(200 * time.Second)
		}, 4 * fullPlayGiB, fullPlayWithin, nil},
		// The program refuses so little memory, and all are slow with it. If the silent ones kept their copies, the way up would
		// never end.
		{"silent sessions keep no copies, 2,000 of them with 1 GiB and four hours", func(p *fullPlay) {
			p.deal(4*fullPlayHour, 0)
			p.atOnce()
			for i := range 2000 {
				p.silent[1+i*10] = true
			}
		}, fullPlayGiB, 10 * time.Minute, nil},
		{"four hours, and one answer in twenty is lost", func(p *fullPlay) {
			p.lossy = 0.05
			p.deal(4*fullPlayHour, 0)
			p.atOnce()
		}, 4 * fullPlayGiB, fullPlayWithin, func(t *testing.T, p *fullPlay) {
			// One time each is for those that come before the rush, in it and after it.
			if most := p.most(); most > 3 {
				t.Errorf("one block was read %d times, want at most 3", most)
			}
		}},
		{"four hours, all in one moment, and one answer in twenty is lost", func(p *fullPlay) {
			p.lossy = 0.05
			p.deal(4*fullPlayHour, 0)
		}, 4 * fullPlayGiB, fullPlayWithin, func(t *testing.T, p *fullPlay) {
			if most := p.most(); most > 2 {
				t.Errorf("one block was read %d times, want at most 2", most)
			}
		}},
		{"four hours, and every row was made anew", func(p *fullPlay) {
			p.deal(4*fullPlayHour, 0)
			p.atOnce()
			for session, all := range p.numbers {
				p.rows[session] = p.rowOf(session, len(all)-1)
			}
		}, 4 * fullPlayGiB, fullPlayWithin, func(t *testing.T, p *fullPlay) {
			if p.starts[0] != 1 {
				t.Errorf("the first way up begins at %d, and every session lacks its copies from the mailbox's first one on", p.starts[0])
			}
		}},
		{"one session with 22,000 copies", func(p *fullPlay) {
			for range 22_000 {
				p.store(1, false)
				p.deal(20, 0)
			}
			p.alone(2)
		}, 2000, fullPlayWithin, func(t *testing.T, p *fullPlay) {
			if p.held > 2000 {
				t.Errorf("the reader holds %d copies at most, want 2000", p.held)
			}
		}},
		{"five sessions with ten copies each", func(p *fullPlay) {
			for i := range fullPlayHour {
				if p.deal(1, 5); i%(fullPlayHour/50) == 0 {
					p.store(i/(fullPlayHour/50)%5, false)
				}
			}
			p.alone(5)
		}, 2 * fullPlayGiB, fullOldHolds + fullOldMost + 5*time.Second, func(t *testing.T, p *fullPlay) {
			if p.made != 50 || p.read > 51 {
				t.Errorf("the consumer was brought to %d numbers and read %d copies, want 50 for 50 copies that lie far from each other", p.made, p.read)
			}
		}},
		{"a dense stretch, and two copies far ahead", func(p *fullPlay) {
			for range 200 {
				p.store(1, false)
				p.deal(49, 2)
			}
			for range 2 {
				p.deal(100_000, 2)
				p.store(1, false)
				p.store(0, false)
			}
			p.alone(2)
			p.place[1] = p.numbers[1][99]
			p.numbers[1] = p.numbers[1][100:]
		}, 2 * fullPlayGiB, 10 * time.Second, func(t *testing.T, p *fullPlay) {
			if p.made != 3 || p.read > 5010 {
				t.Errorf("the consumer was brought to %d numbers and read %d copies, want 3 and the 5,000 of the stretch", p.made, p.read)
			}
		}},
		{"a new session with three copies", func(p *fullPlay) {
			p.deal(2*fullPlayHour, 2)
			p.store(1, false)
			p.store(0, false)
			p.deal(2*fullPlayHour, 2)
			p.store(1, false)
			p.store(1, false)
			p.alone(2)
		}, 2 * fullPlayGiB, 10 * time.Second, func(t *testing.T, p *fullPlay) {
			if first := uint64(2*fullPlayHour + 1); p.starts[0] != first {
				t.Errorf("the reader begins at %d, and the first copy of the session is %d", p.starts[0], first)
			}
		}},
		{"a row made anew, and only the newest copy is missing", func(p *fullPlay) {
			p.deal(fullPlayHour, 0)
			p.store(1, false)
			p.store(0, false)
			for session, all := range p.numbers[:2] {
				p.rows[session] = p.rowOf(session, len(all)-1)
				p.place[session], p.numbers[session] = all[len(all)-2], all[len(all)-1:]
			}
			p.alone(2)
		}, 2 * fullPlayGiB, 10 * time.Second, func(t *testing.T, p *fullPlay) {
			if p.starts[0] != p.numbers[1][0] {
				t.Errorf("the reader begins at %d, and the session lacks copy %d alone", p.starts[0], p.numbers[1][0])
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := newFullPlay(t, row.most, fullPlaySessions)
			row.play(p)
			longest := p.play(row.within)
			t.Logf("each session has its copies at most %.0f s after its return, the last one at %.0f s, in %d ways up; %d blocks were read, one up to %d times; %d copies were read, the consumer was brought to %d numbers, and the reader held %d copies at most", longest.Seconds(), slices.Max(p.done).Seconds(), p.mail.ways, len(p.loads), p.most(), p.read, p.made, p.held)
			t.Log(p.spent())
			if p.gets != 0 || len(p.lost) != 0 || len(p.alerts) != 0 {
				t.Errorf("the leader is asked for %d copies, %d sessions are told of a loss, and %d alerts are raised: %v", p.gets, len(p.lost), len(p.alerts), p.alerts[:min(3, len(p.alerts))])
			}
			if row.judge != nil {
				row.judge(t, p)
			}
		})
	}
}

// fullPlayMissing is the session of the tests below for which something is not as its row says.
const fullPlayMissing = 1

// fullPlayFew has ten sessions get each copies in turn. All of them have the first eleven already. Behind each copy lie apart
// others that nobody lacks: where these are many the consumer comes only to the numbers that a row names.
func fullPlayFew(t *testing.T, each, apart int) *fullPlay {
	p := newFullPlay(t, 0, 10)
	p.fits = false
	for range each + 11 {
		for session := range p.numbers {
			p.store(session, false)
			p.fill(apart)
		}
	}
	for session, all := range p.numbers {
		p.place[session], p.numbers[session] = all[10], all[11:]
	}
	return p
}

// TestFullPlayRow has a row that says something else than the mailbox, or a mailbox that lacks something. The session gets
// every copy that the mailbox has, once and in the order of its chain, and hears of those alone that it does not have.
func TestFullPlayRow(t *testing.T) {
	none := func(*fullPlay, []uint64) []uint64 { return nil }
	for _, row := range []struct {
		name string
		// change makes the row or the mailbox wrong for the session with the copies all, and answers the copies that are lost.
		change func(p *fullPlay, all []uint64) (lost []uint64)
		alerts int
	}{
		{"nothing is wrong", none, 0},
		{"the list lacks a number", func(p *fullPlay, _ []uint64) []uint64 {
			p.rows[fullPlayMissing] = slices.Delete(p.names(fullPlayMissing), 5, 6)
			return nil
		}, 0},
		{"the list has a number too many", func(p *fullPlay, _ []uint64) []uint64 {
			names := p.names(fullPlayMissing)
			p.rows[fullPlayMissing] = slices.Insert(names, 5, names[5]+3)
			return nil
		}, 0},
		{"the list has the number of another session's copy", func(p *fullPlay, _ []uint64) []uint64 {
			names := p.names(fullPlayMissing)
			names[5]++
			p.rows[fullPlayMissing] = names
			return nil
		}, 0},
		{"the row was made anew", func(p *fullPlay, all []uint64) []uint64 {
			p.rows[fullPlayMissing] = []uint64{all[len(all)-1], all[len(all)-2]}
			return nil
		}, 0},
		{"a copy is left out once", func(p *fullPlay, all []uint64) []uint64 {
			p.once[all[len(all)-6]] = 1
			return nil
		}, 0},
		{"a copy is left out twice, and the leader has it late", func(p *fullPlay, all []uint64) []uint64 {
			p.once[all[len(all)-6]], p.late[all[len(all)-6]] = 2, fullAsks-1
			return nil
		}, 0},
		{"the newest copy is left out once", func(p *fullPlay, all []uint64) []uint64 {
			p.once[all[len(all)-1]] = 1
			return nil
		}, 0},
		{"a copy is not there", func(p *fullPlay, all []uint64) []uint64 {
			p.holes[all[len(all)-6]] = true
			return all[len(all)-6 : len(all)-5]
		}, 1},
		{"a copy cannot be read", func(p *fullPlay, all []uint64) []uint64 {
			p.unread[all[len(all)-6]] = true
			return all[len(all)-6 : len(all)-5]
		}, 1},
		{"a copy is not there, and the list lacks the one before", func(p *fullPlay, all []uint64) []uint64 {
			p.holes[all[len(all)-6]] = true
			p.rows[fullPlayMissing] = slices.Delete(p.names(fullPlayMissing), 6, 7)
			return all[len(all)-6 : len(all)-5]
		}, 1},
		{"the newest copy is not there, and the list lacks the one before", func(p *fullPlay, all []uint64) []uint64 {
			p.holes[all[len(all)-1]] = true
			p.rows[fullPlayMissing] = slices.Delete(p.names(fullPlayMissing), 1, 2)
			return all[len(all)-1:]
		}, 1},
		{"the oldest copy is not there", func(p *fullPlay, all []uint64) []uint64 {
			p.holes[all[0]] = true
			return all[:1]
		}, 1},
		{"the oldest copies have ended", func(p *fullPlay, all []uint64) []uint64 {
			p.first = all[10] - 1
			p.alone(fullPlayMissing + 1)
			return all[:10]
		}, 0},
	} {
		for _, size := range []struct{ each, apart int }{{60, 0}, {2000, 0}, {30, fullOldAhead + 100}} {
			t.Run(fmt.Sprintf("%s, %d copies each, %d apart", row.name, size.each, size.apart), func(t *testing.T) {
				p := fullPlayFew(t, size.each, size.apart)
				lost := row.change(p, slices.Clone(p.numbers[fullPlayMissing]))
				p.play(fullPlayWithin)
				if !slices.Equal(p.lost[fullPlayMissing], lost) || len(p.lost) != min(1, len(lost)) {
					t.Errorf("the session is told that %v are lost, want %v, and %d sessions are told of a loss", p.lost[fullPlayMissing], lost, len(p.lost))
				}
				if len(p.alerts) != row.alerts || len(p.beside[fullPlayMissing]) != 0 {
					t.Errorf("%d alerts, want %d, and %v stand beside the chain: %v", len(p.alerts), row.alerts, p.beside[fullPlayMissing], p.alerts)
				}
			})
		}
	}
}

// TestFullPlayBeside has a copy stand beside the chain of its session: one that the row does not name, one that it names, and
// the last one before the newest. It is handed to nobody, its session's page names it, and an alert is raised.
func TestFullPlayBeside(t *testing.T) {
	for _, row := range []struct {
		name   string
		behind int
		listed bool
	}{
		{"not on the list", 20, false},
		{"on the list", 20, true},
		{"the last one before the newest", 1, true},
	} {
		// With 19 copies before it the one beside the chain would make a page full.
		for _, each := range []int{fullOldPage - 1, 60, 2000} {
			t.Run(fmt.Sprintf("%s, %d copies each", row.name, each), func(t *testing.T) {
				p := fullPlayFew(t, each, 0)
				stray := p.store(fullPlayMissing, true)
				for range row.behind {
					for session := range p.numbers {
						p.store(session, false)
					}
				}
				if row.listed {
					names := p.names(fullPlayMissing)
					p.rows[fullPlayMissing] = slices.Insert(names, row.behind, stray)
				}
				p.play(fullPlayWithin)
				if got := p.beside[fullPlayMissing]; !slices.Equal(got, []uint64{stray}) || len(p.alerts) != 1 || len(p.lost) != 0 {
					t.Errorf("the session is told of %v beside its chain, want %d, with one alert: %v; %d sessions are told of another loss", got, stray, p.alerts, len(p.lost))
				}
			})
		}
	}
}

func TestFullPlayCut(t *testing.T) {
	for _, cut := range []int{1, 2, 3, 7} {
		t.Run(fmt.Sprintf("%d copies", cut), func(t *testing.T) {
			p := newFullPlay(t, 0, 10)
			for range cut {
				p.store(fullPlayMissing, false)
			}
			p.deal(5000, 2)
			for range 30 {
				p.store(fullPlayMissing, false)
				p.deal(100, 2)
			}
			p.first = 2000
			lost := p.numbers[fullPlayMissing][:cut]
			p.alone(fullPlayMissing + 1)
			p.play(10 * time.Second)
			if !slices.Equal(p.lost[fullPlayMissing], lost) || p.gaps[fullPlayMissing] != 1 || p.got[fullPlayMissing] != cut+30 || len(p.alerts) != 0 {
				t.Errorf("the session is told %d times that %v are lost, want once and %v, and has %d copies: %v", p.gaps[fullPlayMissing], p.lost[fullPlayMissing], lost, p.got[fullPlayMissing], p.alerts)
			}
		})
	}
}

// TestFullPlayEnded has every copy of a session end before it comes. Its page has no copy and names the loss.
func TestFullPlayEnded(t *testing.T) {
	p := newFullPlay(t, 0, 10)
	for range 5 {
		p.store(fullPlayMissing, false)
	}
	p.deal(5000, 2)
	p.first = 2000
	p.alone(fullPlayMissing + 1)
	p.play(10 * time.Second)
	if want := p.numbers[fullPlayMissing]; !slices.Equal(p.lost[fullPlayMissing], want) || len(p.alerts) != 0 || p.waits[fullPlayMissing] > 1 {
		t.Errorf("the session is told that %v are lost, want %v, after %d waits: %v", p.lost[fullPlayMissing], want, p.waits[fullPlayMissing], p.alerts)
	}
	if p.gaps[fullPlayMissing] != 1 {
		t.Errorf("the session is told of its loss %d times, want once", p.gaps[fullPlayMissing])
	}
}

// TestFullPlayNewest has the newest number of two rows be wrong: one lies above the mailbox's last one, and under the other
// stands another session's copy. Both sessions get waits and hear of no loss, and the others have their copies.
func TestFullPlayNewest(t *testing.T) {
	const above, other = 1, 2
	p := fullPlayFew(t, 300, 0)
	last := uint64(len(p.own)) - 1
	p.rows[above] = append([]uint64{last + 1000}, p.names(above)...)
	p.rows[other] = append([]uint64{last}, p.names(other)...)
	p.rowed[above], p.rowed[other] = p.clock(), p.clock()
	p.stuck[above], p.stuck[other] = true, true
	for session := 5; session < 10; session++ {
		p.asksAt[session] = 20 * time.Second
	}
	if took := p.play(time.Minute); took > 20*time.Second {
		t.Errorf("the other sessions wait for %s", took)
	}
	told := func(session int) (count int) {
		for _, alert := range p.alerts {
			if strings.HasPrefix(alert, p.c.name(session)+":") {
				count++
			}
		}
		return count
	}
	for p.now < 50*time.Second {
		p.step()
	}
	if told(above) != 0 || told(other) != 1 {
		t.Errorf("before the row is a minute old there are %d alerts for a number above the last one and %d for another session's, want 0 and 1", told(above), told(other))
	}
	ways := p.mail.ways
	for p.now < 5*time.Minute {
		p.step()
	}
	for _, session := range []int{above, other} {
		if told(session) != 1 || len(p.lost[session]) != 0 || p.waits[session] < 8 || p.asksAt[session] == fullPlayNever {
			t.Errorf("%s has %d alerts, is told that %v are lost and gets %d waits", p.c.name(session), told(session), p.lost[session], p.waits[session])
		}
	}
	if p.mail.ways != ways {
		t.Errorf("the reader begins %d ways up for nobody but these two", p.mail.ways-ways)
	}
}

// TestFullPlayMute has a number that the way up does not find and for which no answer comes, a damaged copy of another
// session, and sessions that come behind. The first one waits, with an alert after two minutes, and all others go on.
func TestFullPlayMute(t *testing.T) {
	const mute, damaged = 1, 2
	// Behind the newest one no copy of the session follows that would show its number to be missing.
	for name, at := range map[string]int{"in the middle": 150, "the newest one": 299} {
		t.Run(name, func(t *testing.T) {
			p := fullPlayFew(t, 300, 0)
			never, hole := p.numbers[mute][at], p.numbers[damaged][150]
			p.holes[never], p.mute[never], p.holes[hole] = true, true, true
			p.stuck[mute] = true
			for session := 5; session < 10; session++ {
				p.asksAt[session] = 20 * time.Second
			}
			p.play(fullPlayWithin)
			for session := 5; session < 10; session++ {
				if took := p.done[session] - p.came[session]; took > 10*time.Second {
					t.Errorf("a session that comes later waits for %s", took)
				}
			}
			if want := []uint64{hole}; !slices.Equal(p.lost[damaged], want) || len(p.alerts) != 1 {
				t.Errorf("the session with a damaged copy is told that %v are lost, want %v, with one alert: %v", p.lost[damaged], want, p.alerts)
			}
			for p.now < 4*time.Minute {
				p.step()
			}
			if len(p.lost[mute]) != 0 || p.got[mute] != at-1 || len(p.alerts) != 2 || !strings.Contains(p.alerts[1], fmt.Sprintf("copy %d is asked for", never)) {
				t.Errorf("the session of the number without an answer has %d copies, want the %d whose place in the chain is known, and is told that %v are lost: %v", p.got[mute], at-1, p.lost[mute], p.alerts)
			}
		})
	}
}

// TestFullPlayAlone has one session come, and then many. The one waits for nothing. For the many the reader stops for as
// long as they come, 15 seconds at most from the first one of its way up on.
func TestFullPlayAlone(t *testing.T) {
	p := newFullPlay(t, 0, 5000)
	p.deal(200_000, 0)
	for session := range p.asksAt {
		p.asksAt[session] = 40*time.Second + time.Duration(session)*20*time.Second/5000
	}
	p.asksAt[1] = 0
	p.play(fullPlayWithin)
	if p.done[1] > 7*time.Second {
		t.Errorf("a session that comes alone has its copies after %s", p.done[1])
	}
	first := fullPlayNever
	for _, done := range p.done[2:] {
		first = min(first, done)
	}
	if first < 54*time.Second || first > 62*time.Second {
		t.Errorf("of the many that come from 40 s on the first one has its copies at %s", first)
	}
}

// TestFullPlayJoins has a session come while the consumer is brought to a number far ahead. Its copy lies between, so it waits
// for the next way up, and has it by its list.
func TestFullPlayJoins(t *testing.T) {
	p := newFullPlay(t, 0, 4)
	p.store(1, false)
	p.deal(50_000, 3)
	p.store(2, false)
	p.deal(50_000, 3)
	p.store(1, false)
	far := p.numbers[1][1]
	p.alone(2)
	p.asksAt[2] = time.Minute
	p.meanwhile = func(work fullOldWork) {
		if work.from == far {
			p.asksAt[2] = fullPlayNever
			p.ask(2)
		}
	}
	p.play(2 * time.Minute)
	if p.done[2] > time.Second || p.made != 3 || p.read != 3 || p.gets != 0 {
		t.Errorf("the session has its copy at %s; the consumer was brought to %d numbers and read %d copies, and the leader was asked for %d", p.done[2], p.made, p.read, p.gets)
	}
}

// TestFullPlayFar has a session come back that was away for 72 hours, with the others that lack four hours. It must not have
// them wait until all since then has been read, and neither must it wait itself for as long as others come.
func TestFullPlayFar(t *testing.T) {
	const far, copies = 1, 5000
	for _, row := range []struct {
		name string
		// come is for how long a near session comes every ten seconds.
		come time.Duration
	}{
		{"with all others", 0},
		{"while others keep coming", 30 * time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := newFullPlay(t, 4*fullPlayGiB, fullPlaySessions)
			before, own := 68*fullPlayHour, copies-4*fullPlayHour/fullPlaySessions
			p.own, p.before = slices.Grow(p.own, 72*fullPlayHour), slices.Grow(p.before, 72*fullPlayHour)
			for i := range before {
				if i%(before/own) == 0 {
					p.store(far, false)
				} else {
					p.fill(1)
				}
			}
			p.deal(4*fullPlayHour, 0)
			p.atOnce()
			for i := range int(row.come / (10 * time.Second)) {
				p.asksAt[far+1+i] = time.Duration(i+1) * 10 * time.Second
			}
			p.longer[far] = time.Hour
			longest := p.play(fullPlayWithin)
			t.Logf("each near session has its copies at most %.0f s after its return, and the far one %.0f s after its own; %d ways up", longest.Seconds(), (p.done[far] - p.came[far]).Seconds(), p.mail.ways)
			t.Log(p.spent())
			for last := p.came[far] + fullFarWaits; last < row.come; {
				next := row.come
				for _, at := range p.pages[far] {
					if at > last {
						next = min(next, at)
					}
				}
				if next-last > 2*time.Minute {
					t.Errorf("the far session gets no page from %s to %s, while near ones come", last, next)
				}
				last = next
			}
			if p.gets != 0 || len(p.lost) != 0 || len(p.alerts) != 0 {
				t.Errorf("the leader is asked for %d copies, %d sessions are told of a loss, and the alerts are %v", p.gets, len(p.lost), p.alerts)
			}
		})
	}
}

// TestFullPlayNear has the mailbox grow while sessions wait: who was near stays so. When the row of a near one is wrong, it
// needs all since its last copy, and is a far one from then on.
func TestFullPlayNear(t *testing.T) {
	m := newFullOldMail(0, fullOldAhead, 100, func(sid, what string) { t.Errorf("%s: %s", sid, what) })
	now := time.Unix(1_000_000, 0)
	for _, row := range []struct {
		session int
		after   uint64
		listed  []uint64
		last    uint64
		near    bool
	}{
		{4, 0, []uint64{50, 0}, 99, true},
		{1, 890, []uint64{901, 890}, 1000, true},
		{2, 890, []uint64{900, 890}, 1000, false},
		{3, 890, []uint64{950, 901}, 1000, false},
		{1, 890, []uint64{901, 890}, 2000, true},
		{2, 890, []uint64{900, 890}, 2000, false},
	} {
		m.ask(now, row.session, fullOldRequest{SID: fmt.Sprint(row.session), After: row.after, Listed: row.listed[:1], Whole: row.listed[1] <= row.after, Old: math.MaxUint64, Last: row.last, Mailbox: "first"}, func(fullOldAnswer) {})
		if near := m.sessions[row.session].near; near != row.near {
			t.Errorf("session %d behind copy %d is near: %t, in a mailbox that ends with %d", row.session, row.after, near, row.last)
		}
	}
	m.distrusts(m.sessions[1])
	if m.sessions[1].near {
		t.Error("a session whose row is wrong is near, and it needs all from copy 891 on in a mailbox that ends with 2000")
	}
}

func TestFullPlayChanges(t *testing.T) {
	const quiet, away, near = 1, 2, 3
	for _, row := range []struct {
		name string

		copies, holes int
	}{
		{"the list lacks a copy", 30, 0},
		{"the list lacks a copy, and the next one is not there", 30, 1},
		{"the list lacks a copy, and the two behind it, the newest ones, are not there", 3, 2},
	} {
		for _, under := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, a far way is under way %t", row.name, under), func(t *testing.T) {
				p := newFullPlay(t, 0, 5)
				p.fits, p.mail.within = false, 20_000
				p.store(away, false)
				for i := range 600 {
					if i == 400 {
						p.store(quiet, false)
					}
					p.store(away, false)
					p.fill(1500)
				}
				for i := range 30 {
					if i < row.copies {
						p.store(quiet, false)
					}
					p.store(near, false)
				}
				p.place[quiet], p.numbers[quiet] = p.numbers[quiet][0], p.numbers[quiet][1:]
				copies := p.numbers[quiet]
				lost := slices.Clone(copies[1 : 1+row.holes])
				for _, number := range lost {
					p.holes[number] = true
				}
				p.rows[quiet] = slices.DeleteFunc(p.names(quiet), func(number uint64) bool { return number == copies[0] })
				p.alone(near + 1)
				p.asksAt[quiet], p.asksAt[near] = 10*time.Second, 10*time.Second
				p.longer[away] = 10 * time.Minute
				if !under {
					p.asksAt[away] = fullPlayNever
				}
				p.play(fullPlayWithin)
				if !slices.Equal(p.lost[quiet], lost) || len(p.lost) != min(1, len(lost)) || len(p.alerts) != min(1, len(lost)) {
					t.Errorf("the session is told that %v are lost, want %v: %v", p.lost[quiet], lost, p.alerts)
				}
				if row.holes == 0 && p.mail.ways != 2 {
					t.Errorf("the reader begins %d ways up, want one for the near ones and one for the far ones", p.mail.ways)
				}
			})
		}
	}
}

func TestFullPlayBehind(t *testing.T) {
	const missed = fullPlayHour / 2
	for _, row := range []struct {
		name  string
		store func(p *fullPlay)
	}{
		{"four hours", func(p *fullPlay) { p.deal(4*fullPlayHour, 0) }},
		{"an hour, and one session in twenty was quiet for long before", fullPlayQuiet},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := newFullPlay(t, 4*fullPlayGiB, fullPlaySessions)
			row.store(p)
			p.atOnce()
			server := rand.New(rand.NewPCG(1, 7))
			p.lacks = func() uint64 {
				if server.IntN(3) == 0 {
					return missed
				}
				return 0
			}
			longest := p.play(fullPlayWithin)
			t.Logf("each session has its copies at most %.0f s after its return; %d ways up", longest.Seconds(), p.mail.ways)
			t.Log(p.spent())
			if p.gets != 0 || len(p.lost) != 0 || len(p.alerts) != 0 {
				t.Errorf("the leader is asked for %d copies, %d sessions are told of a loss, and the alerts are %v", p.gets, len(p.lost), p.alerts)
			}
		})
	}
}

func fullPlayQuiet(p *fullPlay) {
	quiet := func(session int) bool { return session%20 == 7 }
	for session := range p.numbers {
		if quiet(session) {
			p.store(session, false)
		}
	}
	p.fill(17_000_000)
	for session := range p.numbers {
		if !quiet(session) {
			p.store(session, false)
		}
	}
	for i := range fullPlayHour {
		session := p.random.IntN(fullPlaySessions)
		for quiet(session) {
			session = p.random.IntN(fullPlaySessions)
		}
		p.store(session, false)
		if late := 7 + 20*((i/200)%(fullPlaySessions/20)); i > fullPlayHour*2/5 && i%200 == 0 && len(p.numbers[late]) < 3 {
			p.store(late, false)
		}
	}
	for session, all := range p.numbers {
		if quiet(session) && len(all) < 2 {
			p.store(session, false)
			all = p.numbers[session]
		}
		p.place[session], p.numbers[session] = all[0], all[1:]
	}
}

// TestFullPlayRoom has pages of many sessions go out that together are more than the reader may hold. The copies of each
// session lie together, so that its page is full at once. Those that went out make room for the others at once.
func TestFullPlayRoom(t *testing.T) {
	const most = 300
	p := newFullPlay(t, most, 50)
	for session := range p.numbers {
		for range fullOldPage {
			p.store(session, false)
		}
	}
	if took := p.play(time.Minute); took > 10*time.Second || p.held > most {
		t.Errorf("the last session waits for %s, and the reader holds %d copies, want at most %d", took, p.held, most)
	}
}
