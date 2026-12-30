package backlog

import (
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

const (
	fullOldTick      = 100 * time.Millisecond
	fullOldAhead     = 3300
	fullOldNear      = 4_000_000
	fullRowNames     = 256
	fullOldPage      = PageMinimum
	fullOldHolds     = QuestionHold
	fullOldMost      = RetryMost
	fullOldHandsOut  = HandsOut
	fullAnswerWithin = 2 * time.Second
	fullQuestionIn   = 2 * time.Second
	fullFarWaits     = FarWait
)

type fullText struct{ Number, Before uint64 }

func (text fullText) BacklogNumber() uint64 { return text.Number }
func (text fullText) BacklogBefore() uint64 { return text.Before }

func playSID(session int) string { return fmt.Sprintf("present%06d", session) }

func playWait() time.Duration { return RetryLeast + rand.N(RetryMost-RetryLeast) }

func fullAbove(listed []uint64, after uint64) ([]uint64, bool) {
	for i, number := range listed {
		if number <= after {
			return slices.Clone(listed[:i]), true
		}
	}
	return slices.Clone(listed), false
}

const (
	fullPlayStep     = 50 * time.Millisecond
	fullPlayConsumer = 45_000
	fullPlayNew      = 73 * time.Millisecond
	fullPlayHour     = 868_000
	fullPlaySessions = 21_700
	fullPlayGiB      = 1 << 30 / 7567
	fullPlayBlock    = 2450

	fullPlayNever = time.Duration(math.MaxInt64)

	fullPlayWithin = 4 * time.Minute
)

type fullPlay struct {
	t                     *testing.T
	random                *rand.Rand
	mail                  *Mail[fullText]
	scan                  *fullScanMail
	now                   time.Duration
	own                   []int32
	before                []uint64
	numbers               [][]uint64
	first                 uint64
	holes, unread, mute   map[uint64]bool
	once                  map[uint64]int
	late                  map[uint64]int
	rows                  map[int][]uint64
	rowed                 map[int]time.Time
	lossy                 float64
	silent, stuck         map[int]bool
	longer                map[int]time.Duration
	pages                 map[int][]fullPlayPage
	fits                  bool
	place                 []uint64
	got                   []int
	asksAt                []time.Duration
	came, done            []time.Duration
	open                  []bool
	left                  int
	lost                  map[int][]uint64
	gaps                  map[int]int
	beside                map[int][]uint64
	waits                 map[int]int
	said                  []fullPlaySaid
	alerts                []string
	lacks                 func() uint64
	lacking               uint64
	behind                int
	at                    uint64
	made                  int
	read                  int
	starts                []uint64
	loads                 map[uint64]int
	recent                []uint64
	up                    time.Duration
	reading, making, full time.Duration
	held                  int
	meanwhile             func(work Work[fullText])
	gets                  int
	found                 map[uint64]int
	foundMost             int
	asked                 Lookup[fullText]
	waiting               bool
	answersAt             time.Duration
	judge                 func(session int, answer Answer[fullText])
	changeRequest         func(*Request)
}

type fullPlaySaid struct {
	session     int
	answer      Answer[fullText]
	nearWaiting bool
}

type fullPlayPage struct {
	at          time.Duration
	nearWaiting bool
}

func newFullPlay(t *testing.T, most, sessions int) *fullPlay {
	p := &fullPlay{
		t: t, random: rand.New(rand.NewPCG(1, 2)), own: []int32{-1}, before: []uint64{0}, numbers: make([][]uint64, sessions), first: 1,
		holes: map[uint64]bool{}, unread: map[uint64]bool{}, once: map[uint64]int{}, mute: map[uint64]bool{}, late: map[uint64]int{}, found: map[uint64]int{},
		rows: map[int][]uint64{}, rowed: map[int]time.Time{}, silent: map[int]bool{}, stuck: map[int]bool{0: true}, longer: map[int]time.Duration{}, pages: map[int][]fullPlayPage{}, fits: true,
		place: make([]uint64, sessions), got: make([]int, sessions), asksAt: make([]time.Duration, sessions), came: make([]time.Duration, sessions), done: make([]time.Duration, sessions), open: make([]bool, sessions),
		lost: map[int][]uint64{}, gaps: map[int]int{}, beside: map[int][]uint64{}, waits: map[int]int{}, loads: map[uint64]int{},
	}
	p.mail = New[fullText](most, fullOldAhead, fullOldNear, playWait, func(sid, what string) { p.alerts = append(p.alerts, sid+": "+what) })
	p.mail.SetMailbox("first")
	p.lacks = func() uint64 { return 0 }
	return p
}

func (p *fullPlay) useScan() {
	p.scan = newFullScanMail(p.mail.most, p.mail.ahead, p.mail.within, func(sid, what string) { p.alerts = append(p.alerts, sid+": "+what) })
	p.scan.retry = p.mail.retry
	p.scan.restarts("first")
}

func (p *fullPlay) stats() Stats {
	if p.scan != nil {
		return Stats{Ways: p.scan.ways, Held: p.scan.held, Waiting: len(p.scan.sessions), Answering: p.scan.answering, Position: p.scan.nears.position}
	}
	return p.mail.Stats()
}

func (p *fullPlay) tick() {
	if p.scan != nil {
		p.scan.tick(p.clock())
	} else {
		p.mail.Tick(p.clock())
	}
}

func (p *fullPlay) answered(copies int) {
	if p.scan != nil {
		p.scan.answering -= copies
	} else {
		p.mail.Answered(copies)
	}
}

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

func (p *fullPlay) deal(count, from int) {
	for range count {
		p.store(from+p.random.IntN(len(p.numbers)-from), false)
	}
}

func (p *fullPlay) fill(count int) {
	for range count {
		p.own, p.before = append(p.own, -1), append(p.before, 0)
	}
}

func (p *fullPlay) atOnce() {
	for session := range p.asksAt {
		p.asksAt[session] = time.Duration(min(max(7.4+1.75*p.random.NormFloat64(), 0), 15) * float64(time.Second))
	}
}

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

func (p *fullPlay) rowOf(session, from int) []uint64 {
	all := p.numbers[session][from:]
	listed := slices.Clone(all[max(0, len(all)-fullRowNames+1):])
	slices.Reverse(listed)
	if len(listed) != 0 {
		listed = append(listed, p.before[listed[len(listed)-1]])
	}
	return listed
}

func (p *fullPlay) names(session int) []uint64 {
	if listed, ok := p.rows[session]; ok {
		return listed
	}
	all := p.numbers[session]
	return p.rowOf(session, max(0, len(all)-fullRowNames))
}

func (p *fullPlay) clock() time.Time { return time.Unix(1_000_000, 0).Add(p.now) }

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
				state := p.stats()
				p.t.Fatalf("%s has %d of %d copies %s after its return, and %d sessions do not have all; the reader holds %d copies and stands at %d of %d on its way up %d", playSID(session), p.got[session], len(p.numbers[session]), max(within, p.longer[session]), p.left, state.Held, state.Position, len(p.own), state.Ways)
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
		p.tick()
	}
	p.hear()
	p.asksLeader()
	p.goesUp()
	p.answered(min(p.stats().Answering, int(fullOldHandsOut*fullPlayStep.Seconds())))
	p.now += fullPlayStep
}

func (p *fullPlay) ask(session int) {
	above, whole := fullAbove(p.names(session), p.place[session])
	if len(above) == 0 {
		p.asksAt[session] = fullPlayNever
		return
	}
	request := Request{SID: playSID(session), After: p.place[session], Listed: above, Whole: whole, Old: math.MaxUint64, Last: uint64(len(p.own)) - 1, Mailbox: "first"}
	if rowed := p.rowed[session]; !rowed.IsZero() {
		request.Rowed = rowed.UnixNano()
	}
	if p.changeRequest != nil {
		p.changeRequest(&request)
	}
	p.open[session] = true
	maps.DeleteFunc(p.found, func(number uint64, _ int) bool { return int(p.own[number]) == session })
	if p.scan != nil {
		p.scan.ask(p.clock(), session, request, func(answer Answer[fullText]) {
			p.said = append(p.said, fullPlaySaid{session: session, answer: answer})
		})
		return
	}
	p.mail.Ask(p.clock(), session, request, func(answer Answer[fullText]) {
		p.said = append(p.said, fullPlaySaid{session, answer, p.mail.nears.riding != nil || p.mail.nears.waiting != nil})
	})
}

func (p *fullPlay) hear() {
	p.held = max(p.held, p.stats().Held)
	for _, said := range p.said {
		session, answer := said.session, said.answer
		p.open[session] = false
		if len(answer.Texts) == 0 && answer.Gone == 0 && answer.RetryAfter == 0 {
			p.t.Fatalf("%s gets a page without a copy and without a loss", playSID(session))
		}
		if w := p.mail.sessions[session]; p.fits && w != nil && w.distrusts {
			p.t.Fatalf("%s rides from its place although its row is right", playSID(session))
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
			p.pages[session] = append(p.pages[session], fullPlayPage{p.now, said.nearWaiting})
		}
		p.beside[session] = append(p.beside[session], answer.Beside...)
		if p.judge != nil {
			p.judge(session, answer)
			continue
		}
		all := p.numbers[session]
		for ; p.got[session] < len(all) && all[p.got[session]] <= answer.Gone; p.got[session]++ {
			p.lost[session] = append(p.lost[session], all[p.got[session]])
		}
		if answer.Gone != 0 {
			p.gaps[session]++
		}
		p.place[session] = max(p.place[session], answer.Gone)
		for _, text := range answer.Texts {
			if p.got[session] == len(all) || text.Number != all[p.got[session]] {
				p.t.Fatalf("%s gets copy %d behind %d, and lacks %v", playSID(session), text.Number, p.place[session], all[p.got[session]:min(len(all), p.got[session]+3)])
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
	if p.scan != nil {
		for w := p.scan.asksNext(p.clock()); w != nil; w = p.scan.asksNext(p.clock()) {
			p.gets++
			found, text := p.look(w.session, w.asks)
			p.scan.answered(p.clock(), w, found, text, p.first)
			p.hear()
		}
		return
	}
	if p.waiting {
		if p.now < p.answersAt {
			return
		}
		p.mail.LookedUp(p.clock(), p.asked, FoundNothing, fullText{}, 0)
		p.waiting = false
	}
	for {
		lookup, ok := p.mail.NextLookup(p.clock())
		if !ok {
			return
		}
		p.gets++
		if p.mute[lookup.Number] {
			p.asked, p.waiting, p.answersAt = lookup, true, p.now+fullAnswerWithin
			return
		}
		found, text := p.look(lookup.Session, lookup.Number)
		p.mail.LookedUp(p.clock(), lookup, found, text, p.first)
		p.hear()
	}
}

func (p *fullPlay) look(session int, number uint64) (Finding, fullText) {
	switch {
	case number < p.first:
		return FoundGone, fullText{}
	case number >= uint64(len(p.own)):
		return FoundBeyond, fullText{}
	case p.late[number] > 0:
		p.late[number]--
		return FoundAbsent, fullText{}
	case p.holes[number]:
		return FoundAbsent, fullText{}
	case p.unread[number]:
		return FoundUnread, fullText{}
	case int(p.own[number]) != session:
		return FoundOther, fullText{}
	}
	p.found[number]++
	p.foundMost = max(p.foundMost, p.found[number])
	return FoundCopy, fullText{Number: number, Before: p.before[number]}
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
		state := p.stats()
		var work Work[fullText]
		var scanWork fullScanWork
		if p.scan != nil {
			scanWork = p.scan.work(p.clock())
			work = Work[fullText]{From: scanWork.from, Until: scanWork.until, Count: scanWork.count}
		} else {
			work = p.mail.Work(p.clock())
		}
		if work.Count == 0 {
			if state.Held >= p.mail.most && p.mail.most != 0 {
				p.full += p.up
			}
			p.up = 0
			return
		}
		if p.stats().Ways != state.Ways {
			p.starts = append(p.starts, work.From)
		}
		if p.at != work.From {
			p.made++
			p.at, p.lacking = work.From, p.lacks()
			p.up -= fullPlayNew
			p.making += fullPlayNew
		}
		var reads []Read[fullText]
		last, through, count := uint64(len(p.own))-1-p.lacking, work.From-1, 0
		for number := max(work.From, p.first); number <= last && count < work.Count; number++ {
			through = number
			count++
			if number%fullPlayBlock == 0 || count == 1 {
				p.load(number)
			}
			switch {
			case p.once[number] > 0:
				p.once[number]--
			case !p.holes[number] && !p.unread[number] && p.own[number] >= 0:
				reads = append(reads, Read[fullText]{Session: int(p.own[number]), Text: fullText{Number: number, Before: p.before[number]}})
			}
		}
		if p.at = through + 1; through < work.Until && (through >= last || last < work.From) {
			p.behind++
			if uint64(len(p.own))-1 > through && p.behind <= 5 {
				p.at = 0
				p.up -= fullOldTick
				p.making += fullOldTick
			} else {
				through, p.behind = work.Until, 0
			}
		} else {
			p.behind = 0
		}
		p.read += count
		if p.meanwhile != nil {
			p.meanwhile(work)
		}
		took := time.Millisecond + time.Duration(count)*time.Second/fullPlayConsumer
		p.up -= took
		p.reading += took
		if p.scan != nil {
			var oldReads []fullScanRead
			for _, read := range reads {
				oldReads = append(oldReads, fullScanRead{session: read.Session, text: read.Text})
			}
			p.scan.brought(p.clock(), scanWork, oldReads, through, p.first)
		} else {
			p.mail.Brought(p.clock(), work, reads, through, p.first)
		}
		p.hear()
	}
}

func (p *fullPlay) spent() string {
	waits := 0
	for _, times := range p.waits {
		waits += times
	}
	return fmt.Sprintf("it read for %.0f s, %.0f copies a second in that time; %.0f s went to bringing the consumer to %d numbers, and %.0f s to waiting for memory; %d questions were told to wait", p.reading.Seconds(), float64(p.read)/max(p.reading.Seconds(), 0.001), p.making.Seconds(), p.made, p.full.Seconds(), waits)
}

func (p *fullPlay) most() (most int) {
	for _, times := range p.loads {
		most = max(most, times)
	}
	return most
}
