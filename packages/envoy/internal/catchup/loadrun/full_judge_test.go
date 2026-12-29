//go:build catchupload

package loadrun

import (
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"sort"
	"time"
)

// fullSeen is what the rows of every process say of one stretch of time.
type fullSeen struct {
	// kinds is the kind of each message of the driver that is no common one: of a burst or for a session
	// whose mailbox is empty.
	kinds     map[uint64]string
	publishes []fullPublished
	appends   []fullAppended
	found     []fullAppended
	places    []fullPlaced
	numbers   []plainTime
	received  []fullReceived
	lost      []fullLostText
}

type fullPublished struct {
	kind                string
	due, sent, answered time.Time
	message             uint64
}

type fullAppended struct {
	session                 int
	message, number, before uint64
	queued, sent, answered  time.Time
}

type fullPlaced struct {
	session int
	at      time.Time
	took    float64
}

type fullReceived struct {
	session                        int
	message, number                uint64
	logged, stored, got, confirmed time.Time
	how                            string
}

type fullLostText struct {
	session         int
	number, message uint64
	at              time.Time
}

// fullCopied is one message for one session.
type fullCopied struct {
	session int
	message uint64
}

// stored is every copy that a writer stored: those whose answer came, and those that it found stored since no
// answer had come. The second ones waited for longest where the mailbox stood still, so a time that is judged
// has to take both. The writer does not know the number of such a copy, which ledger has.
func (s *fullSeen) stored(ledger *fullLedger) []fullAppended {
	found := make(map[fullCopied]*fullAppended, len(s.found))
	all := slices.Concat(s.appends, s.found)
	for i := range all[len(s.appends):] {
		each := &all[len(s.appends)+i]
		each.sent = each.queued
		found[fullCopied{each.session, each.message}] = each
	}
	for session, got := range ledger.got {
		for _, copied := range got {
			if each := found[fullCopied{session, copied.message}]; each != nil {
				each.number, each.before = copied.number, copied.before
			}
		}
	}
	return all
}

// judgeKnown says that the run proves nothing where the mailbox holds a copy of which no writer says when it was
// stored: its wait would be in no bound.
func (r *fullRun) judgeKnown(phase string, seen *fullSeen, ledger *fullLedger) {
	known := map[uint64]bool{}
	for _, each := range seen.stored(ledger) {
		known[each.number] = true
	}
	without := 0
	for session, got := range ledger.got {
		for _, copied := range got {
			if !known[copied.number] {
				if without++; without <= 5 {
					r.event("%s: no writer says when it stored copy %d of %s", phase, copied.number, r.c.name(session))
				}
			}
		}
	}
	if without != 0 {
		r.lacks(true, "%s: of %d copies no writer says when it stored them", phase, without)
	}
}

// see reads the rows of what happened since from. The other processes write theirs once a second.
func (r *fullRun) see(from time.Time) *fullSeen {
	r.t.Helper()
	r.currentRows().flush()
	time.Sleep(1500 * time.Millisecond)
	seen := &fullSeen{kinds: map[uint64]string{}}
	index := func(row fullCells) int { return must(r.c.index(row.text("session"))) }
	each := func(table string, visit func(row fullCells)) {
		if err := fullEachRow(r.rowsDir, table, func(_ string, row fullCells) { visit(row) }); err != nil {
			r.t.Fatalf("read the rows: %v", err)
		}
	}
	each("publishes", func(row fullCells) {
		kind, due := row.text("kind"), row.time("due")
		if kind != "message" && kind != "state" {
			seen.kinds[row.number("message")] = kind
		}
		if !due.Before(from) {
			seen.publishes = append(seen.publishes, fullPublished{kind, due, row.time("sent"), row.time("answered"), row.number("message")})
		}
	})
	each("appends", func(row fullCells) {
		if queued := row.time("queued"); !queued.Before(from) {
			seen.appends = append(seen.appends, fullAppended{index(row), row.number("message"), row.number("number"), row.number("before"), queued, row.time("sent"), row.time("answered")})
		}
	})
	each("found", func(row fullCells) {
		if queued := row.time("queued"); !queued.Before(from) {
			seen.found = append(seen.found, fullAppended{session: index(row), message: row.number("message"), queued: queued, answered: row.time("found")})
		}
	})
	each("places", func(row fullCells) {
		took := float64(row.number("took_ns")) / 1e9
		if at := row.time("answered"); !at.Before(from) {
			seen.places = append(seen.places, fullPlaced{index(row), at.Add(-time.Duration(took * float64(time.Second))), took})
		}
	})
	each("numbers", func(row fullCells) {
		if sent := row.time("sent"); !sent.Before(from) {
			seen.numbers = append(seen.numbers, plainTime{sent, between(sent, row.time("answered"))})
		}
	})
	each("received", func(row fullCells) {
		if got := row.time("got"); !got.Before(from) {
			seen.received = append(seen.received, fullReceived{index(row), row.number("message"), row.number("number"), row.time("logged"), row.time("stored"), got, row.time("confirmed"), row.text("how")})
		}
	})
	each("lost", func(row fullCells) {
		if at := row.time("at"); !at.Before(from) {
			seen.lost = append(seen.lost, fullLostText{index(row), row.number("number"), row.number("message"), at})
		}
	})
	return seen
}

// minutes is the times of each minute since from. A last one of under 20 seconds counts with the one
// before it.
func fullMinutes(times []plainTime, from, until time.Time) [][]float64 {
	minutes := make([][]float64, max(1, int((until.Sub(from)+40*time.Second)/time.Minute)))
	for _, each := range times {
		if each.due.Before(from) || each.due.After(until) {
			continue
		}
		i := min(int(each.due.Sub(from)/time.Minute), len(minutes)-1)
		minutes[i] = append(minutes[i], each.took)
	}
	return minutes
}

// eachMinute compares the p99 of each minute and of the whole window with limit. A minute without a sample
// holds no bound.
func (r *fullRun) eachMinute(part, phase, what string, times []plainTime, from, until time.Time, limit float64, unit string) (worst float64) {
	question := r.question(part)
	worstAt, count, longest := 0, 0, 0.0
	var all []float64
	for i, minute := range fullMinutes(times, from, until) {
		p99, long := math.Inf(1), math.Inf(1)
		if len(minute) != 0 {
			long = slices.Max(minute)
			p99 = measure(slices.Clone(minute), 0, nil).P99Seconds
		}
		if p99 > worst {
			worst, worstAt = p99, i
		}
		count, longest = count+len(minute), max(longest, long)
		all = append(all, minute...)
		r.currentRows().row("minutes", question, phase, what, i, from.Add(time.Duration(i)*time.Minute), len(minute), fullNumberOf(p99), fullNumberOf(long), limit, p99 <= limit)
	}
	r.atMost(question, fmt.Sprintf("%s: %s: worst minute's p99 of %d, minute %d", phase, what, count, worstAt), worst, limit, unit)
	whole := math.Inf(1)
	if len(all) != 0 {
		whole = measure(all, 0, nil).P99Seconds
	}
	r.atMost(question, fmt.Sprintf("%s: %s: p99 of the whole", phase, what), whole, limit, unit)
	r.report(question, fmt.Sprintf("%s: %s: longest", phase, what), longest, unit)
	return worst
}

func fullNumberOf(value float64) string {
	if math.IsInf(value, 0) {
		return ""
	}
	return fmt.Sprintf("%.6f", value)
}

func (r *fullRun) question(part string) string { return r.control + part }

// judgePublishes compares the answers to the stored messages with a second, and reports what the driver
// itself was late.
func (r *fullRun) judgePublishes(part, phase string, seen *fullSeen, from, until time.Time) {
	var answers, delays []plainTime
	for _, each := range seen.publishes {
		if each.kind == "state" {
			continue
		}
		answers = append(answers, plainTime{each.sent, between(each.sent, each.answered)})
		delays = append(delays, plainTime{each.due, between(each.due, each.sent)})
	}
	worst := r.eachMinute(part, phase, "a publish", answers, from, until, 1, "s")
	if (part == "3" || part == "4") && worst > 0.38 && worst <= 1 {
		r.event("%s: a publish took %.3f s at p99 in its worst minute, above 0.38: production's disks read more slowly, so this is told to the tester before it is called a pass", phase, worst)
	}
	comparing := r.comparing
	r.comparing = true
	r.eachMinute(part, phase, "what the driver sent a message later than it was due", delays, from, until, 0.05, "s")
	r.comparing = comparing
}

// judgeAppends compares the time from the moment at which the writer had a message to the answer of the
// store to its copy with a second, or to the moment at which the writer found the copy stored without one. It
// leaves out the session of the bursts, which has a row of its own.
func (r *fullRun) judgeAppends(part, phase string, seen *fullSeen, from, until time.Time) {
	var times []plainTime
	for _, each := range slices.Concat(seen.appends, seen.found) {
		if each.session != fullBusySession {
			times = append(times, plainTime{each.queued, between(each.queued, each.answered)})
		}
	}
	r.eachMinute(part, phase, "a copy's write, from the message in the writer's hand", times, from, until, 1, "s")
	r.judgeStored(part, phase, seen, from, until)
}

// judgeStored compares the time from the log's answer to a message's sender until its last copy was stored with
// fullSlowWait. A writer that reads the log late shows only here: its copies wait in its hand for no longer than others.
func (r *fullRun) judgeStored(part, phase string, seen *fullSeen, from, until time.Time) {
	last := map[uint64]time.Time{}
	for _, copied := range slices.Concat(seen.appends, seen.found) {
		if copied.session != fullBusySession && copied.answered.After(last[copied.message]) {
			last[copied.message] = copied.answered
		}
	}
	var times []plainTime
	for _, each := range seen.publishes {
		if stored, ok := last[each.message]; ok {
			times = append(times, plainTime{each.sent, max(0, between(each.answered, stored))})
		}
	}
	r.eachMinute(part, phase, "a message's last copy, from the log's answer to the sender until it is stored", times, from, until, fullSlowWait, "s")
}

const (
	// fullWorks is less than any server needs under a load, in processors. A process that waits for its input needs none.
	fullWorks = 0.01
	// fullAtLimit is the share of its processors from which on a server counts as one at its limit. The times of such a
	// minute may be those of too few processors, and production has more.
	fullAtLimit = 0.9
)

// judgeEveryServer compares each server's processors and memory in each minute with what production gives it.
func (r *fullRun) judgeEveryServer(part, phase string, from, until time.Time, processorsMost, share float64) {
	question := r.question(part)
	r.reportDisks(question, phase, from, until)
	if len(r.c.Slowed) != 0 {
		r.judgeServers(part, phase, from, until)
	}
	// A server that has no more processors than the bound cannot miss it.
	if processorsMost >= float64(r.c.ServerProcs) {
		processorsMost = 0
	}
	samples := r.samplesOf(from, until)
	for server := range 3 {
		var used, resident []plainTime
		var atLimit []int
		for i := 1; i < len(samples); i++ {
			a, b := samples[i-1], samples[i]
			if a.cpu[server] == 0 || b.cpu[server] < a.cpu[server] {
				continue
			}
			used = append(used, plainTime{b.at, (b.cpu[server] - a.cpu[server]) / b.at.Sub(a.at).Seconds()})
			resident = append(resident, plainTime{b.at, float64(b.resident[server]) / (1 << 30)})
		}
		mean, most, worst := 0.0, 0.0, 0.0
		for i, minute := range fullMinutes(used, from, until) {
			sum := 0.0
			for _, each := range minute {
				sum += each
			}
			minuteMean := math.Inf(1)
			if len(minute) != 0 {
				minuteMean = sum / float64(len(minute))
			}
			worst = max(worst, minuteMean)
			if len(minute) != 0 && minuteMean >= fullAtLimit*float64(r.c.ServerProcs) {
				atLimit = append(atLimit, i)
			}
			r.currentRows().row("minutes", question, phase, "processors of "+plainMember(server), i, from.Add(time.Duration(i)*time.Minute), len(minute), fullNumberOf(minuteMean), "", processorsMost, processorsMost == 0 || minuteMean <= processorsMost)
		}
		for _, each := range used {
			mean += each.took / float64(len(used))
		}
		for _, each := range resident {
			most = max(most, each.took)
		}
		if len(resident) == 0 {
			most = math.Inf(1)
		}
		if processorsMost != 0 {
			r.atMost(question, fmt.Sprintf("%s: processors of %s in its worst minute", phase, plainMember(server)), worst, processorsMost, "CPUs")
		} else {
			r.report(question, fmt.Sprintf("%s: processors of %s in its worst minute", phase, plainMember(server)), worst, "CPUs")
		}
		r.report(question, fmt.Sprintf("%s: processors of %s, mean", phase, plainMember(server)), mean, "CPUs")
		if len(used) != 0 && mean < fullWorks {
			r.noResult("%s: %s used %.3f processors under a load, so the program has measured another process", phase, plainMember(server), mean)
		}
		r.report(question, fmt.Sprintf("%s: minutes in which %s used %.1f of its %d processors or more", phase, plainMember(server), fullAtLimit*float64(r.c.ServerProcs), r.c.ServerProcs), float64(len(atLimit)), "minutes")
		if len(atLimit) != 0 {
			r.event("%s: %s was at the limit of its processors in the minutes %v", phase, plainMember(server), atLimit)
		}
		r.atMost(question, fmt.Sprintf("%s: largest resident memory of %s", phase, plainMember(server)), most, share*plainServerMemory/(1<<30), "GiB")
	}
}

// judgeLost compares how long each session waited for a copy whose live text was lost on purpose with the
// bound, from the store of the copy. A minute in which none was lost holds no bound, but in a run so small
// that it has to be expected. The session of the bursts is only reported: each answer that is lost on purpose
// holds up its thousand copies for two seconds, so it falls behind without any fault. Where the control holds
// back numbers, the texts whose number it held back have a line of their own.
func (r *fullRun) judgeLost(phase string, seen *fullSeen, from, until time.Time, within time.Duration) {
	r.judgeLostSince(phase, seen, nil, from, until, within)
}

// fullLostBehind is what a new owner of the slices, or a mailbox that stands still, may add to the time of a
// heartbeat until a session has a copy whose live text was lost.
const fullLostBehind = 17 * time.Second

// judgeLostStill is judgeLost where the mailbox stood still. The leader gives a copy its time when it takes it
// from the queue, so a copy that waited there counts from the moment at which the writer had its message.
func (r *fullRun) judgeLostStill(phase string, seen *fullSeen, from, until time.Time) {
	since := map[fullCopied]time.Time{}
	for _, each := range slices.Concat(seen.appends, seen.found) {
		copied := fullCopied{each.session, each.message}
		if at, ok := since[copied]; !ok || each.queued.Before(at) {
			since[copied] = each.queued
		}
	}
	r.judgeLostSince(phase, seen, since, from, until, r.c.Heartbeat+fullLostBehind)
}

func (r *fullRun) judgeLostSince(phase string, seen *fullSeen, since map[fullCopied]time.Time, from, until time.Time, within time.Duration) {
	question := r.question("2")
	got := map[uint64]fullReceived{}
	for _, each := range seen.received {
		got[each.number] = each
	}
	longest, busiest, planted, by := 0.0, 0.0, 0.0, map[string]int{}
	var times []plainTime
	for _, each := range seen.lost {
		if each.at.Before(from) || each.at.After(until) {
			continue
		}
		took := math.Inf(1)
		if found, ok := got[each.number]; ok {
			begins := found.stored
			if at, ok := since[fullCopied{found.session, found.message}]; ok && at.Before(begins) {
				begins = at
			}
			took = between(begins, found.got)
			by[found.how]++
		}
		if each.session == fullBusySession {
			busiest = max(busiest, took)
			continue
		}
		if r.control == "control number: " && fullHeldBack(r.c.name(each.session), each.message, r.c.Lose) {
			planted = max(planted, took)
		}
		times = append(times, plainTime{each.at, took})
		if longest = max(longest, took); took > within.Seconds() {
			r.event("%s: %s waited %.1f s for copy %d, whose live text was lost", phase, r.c.name(each.session), took, each.number)
		}
	}
	r.report(question, fmt.Sprintf("%s: live texts lost on purpose, found %v with those of the session of the bursts", phase, by), float64(len(times)), "texts")
	r.report(r.question("busy"), phase+": longest wait of the session of the bursts for a copy whose live text was lost", busiest, "s")
	for i, minute := range fullMinutes(times, from, until) {
		long := math.Inf(1)
		if len(minute) != 0 {
			long = slices.Max(minute)
		}
		r.currentRows().row("minutes", question, phase, "the wait for a copy whose live text was lost, longest", i, from.Add(time.Duration(i)*time.Minute), len(minute), "", fullNumberOf(long), within.Seconds(), long <= within.Seconds())
		if len(minute) != 0 {
			continue
		}
		if r.c.Copies*60/float64(r.c.Lose) < 10 {
			r.lacks(false, "%s: no live text was lost in minute %d", phase, i)
			continue
		}
		longest = long
		r.event("%s: no live text was lost in minute %d, so part 2 has no sample there", phase, i)
	}
	// A quiet session finds such a copy at its next heartbeat, so the longest of many waits lies just below the time between
	// two of them.
	r.record(plainCheck{Question: question, What: phase + ": longest wait of a session for a copy whose live text was lost", Got: longest, Limit: within.Seconds(), Unit: "s",
		Judged: !r.comparing, Pass: longest <= within.Seconds(), Once: true})
	if r.control == "control number: " {
		r.atMost(question, phase+": longest wait for one whose number was held back on purpose", planted, within.Seconds(), "s")
	}
}

// judgeSearches counts the requests that had a server look for a subject in the mailbox.
func (r *fullRun) judgeSearches(phase string, from time.Time) {
	r.t.Helper()
	r.currentRows().flush()
	found := map[string]int{}
	if err := fullEachRow(r.rowsDir, "searches", func(_ string, row fullCells) {
		if !row.time("at").Before(from) && row.text("why") != fullStandsStill {
			found[row.text("why")]++
		}
	}); err != nil {
		r.t.Fatal(err)
	}
	total := 0
	for _, count := range found {
		total += count
	}
	if total != 0 {
		r.event("%s: the mailbox was searched by subject, by the reason: %v", phase, found)
	}
	r.atMost(r.question("2"), phase+": requests that search the mailbox by subject", float64(total), 0, "requests")
}

// judgeWays compares the way of each copy, from the store of its message to the answer on its receipt, with
// a second. A copy in the mailbox that its session never got has no end. Where so few sessions share the
// copies, copies a second, that those lost on purpose alone reach the p99, the bound says nothing.
func (r *fullRun) judgeWays(phase string, seen *fullSeen, ledger *fullLedger, connected map[int]*fullSession, copies float64, from, until time.Time) {
	got, held, receipts := map[uint64]bool{}, r.heldUp(seen), fullReceiptOf(seen.received)
	var times []plainTime
	var free []float64
	for _, each := range seen.received {
		got[each.number] = true
		if each.session == fullBusySession {
			continue
		}
		receipt := receipts[each.number]
		took := between(each.logged, receipt.confirmed)
		times = append(times, plainTime{each.logged, took})
		if !held[each.number] && !held[receipt.number] && !each.logged.Before(from) && each.logged.Before(until) {
			free = append(free, took)
		}
	}
	never := 0
	for session := range connected {
		for _, copied := range ledger.got[session] {
			at := time.Unix(0, copied.at)
			if at.Before(from) || got[copied.number] {
				continue
			}
			never++
			if session != fullBusySession {
				times = append(times, plainTime{at, math.Inf(1)})
			}
			if never <= 10 {
				r.event("%s: %s never got copy %d, stored at %s", phase, r.c.name(session), copied.number, at.UTC().Format(time.RFC3339Nano))
			}
		}
	}
	comparing := r.comparing
	if late := r.who.plannedLate(copies); late > 0.008 {
		r.lacks(false, "%s: the way from the store of a message to the answer on its receipt: what is lost on purpose makes %.1f%% of the copies late", phase, 100*late)
		r.comparing = true
	}
	r.eachMinute("1", phase, "the way from the store of a message to the answer on its receipt", times, from, until, 1, "s")
	r.comparing = comparing
	if len(free) != 0 {
		r.report(r.question("1"), fmt.Sprintf("%s: the same way without the copies held up by what is lost on purpose: p99 of %d", phase, len(free)), measure(free, 0, nil).P99Seconds, "s")
	}
	r.atMost(r.question("1"), phase+": copies that a session that was present never got", float64(never), 0, "copies")
}

// fullReceiptOf is the copy whose receipt confirmed each of received, by its number: itself, or the next one of its
// session that has a receipt, since that moves the place past every copy before it.
func fullReceiptOf(received []fullReceived) map[uint64]fullReceived {
	newestFirst := slices.Clone(received)
	sort.SliceStable(newestFirst, func(i, j int) bool { return newestFirst[i].number > newestFirst[j].number })
	of, next := make(map[uint64]fullReceived, len(received)), map[int]fullReceived{}
	for _, each := range newestFirst {
		if !each.confirmed.IsZero() {
			next[each.session] = each
		}
		of[each.number] = next[each.session]
	}
	return of
}

// heldUp is the copies whose way is longer because the test loses something on purpose: those whose live text or whose
// receipt's answer was lost, and those that came to a session while it had such an answer missing, or while its receipts
// from that time were still going out. A session sends one receipt after another.
func (r *fullRun) heldUp(seen *fullSeen) map[uint64]bool {
	held := map[uint64]bool{}
	for _, each := range seen.lost {
		held[each.number] = true
	}
	of := map[int][]fullReceived{}
	for _, each := range seen.received {
		if !each.confirmed.IsZero() {
			of[each.session] = append(of[each.session], each)
		}
	}
	for session, all := range of {
		slices.SortFunc(all, func(a, b fullReceived) int { return a.confirmed.Compare(b.confirmed) })
		var until time.Time
		for _, each := range all {
			lost, _ := fullLot("receipt", r.c.name(session), each.number, r.c.Lose)
			behind := each.got.Before(until)
			if lost || behind && each.confirmed.Sub(until) <= time.Second {
				until = each.confirmed
			}
			if lost || behind {
				held[each.number] = true
			}
		}
	}
	return held
}

// judgeOdd reports what a session saw that no sound store or service shows.
func (r *fullRun) judgeOdd(part, phase string) {
	question := r.question(part)
	r.atMost(question, phase+": copies that a session had to take behind another than the one that they name", float64(r.odd.unchained.Swap(0)), 0, "copies")
	r.atMost(question, phase+": sessions without a number of their newest copy", float64(r.odd.unknown.Swap(0)), 0, "answers")
	r.report(question, phase+": copies that came again in a page", float64(r.odd.repeated.Swap(0)), "copies")
	r.report(question, phase+": live texts that a session's own buffer had no room for", float64(r.odd.overrun.Swap(0)), "texts")
}

// judgeAlerts counts the alerts that a sound store gives none for.
func (r *fullRun) judgeAlerts(part, phase string, from time.Time) {
	r.t.Helper()
	count := 0
	if err := fullEachRow(r.rowsDir, "alerts", func(process string, row fullCells) {
		if !row.time("at").Before(from) {
			if count++; count <= 10 {
				r.event("%s: %s raised an alert for %q: %s", phase, process, row.text("session"), row.text("what"))
			}
		}
	}); err != nil {
		r.t.Fatal(err)
	}
	r.atMost(r.question(part), phase+": alerts", float64(count), 0, "alerts")
	r.judgeLower(part, phase, from)
}

// judgeLower tells apart why the store named an older copy than the session's newest one. A lag is over once the store
// is asked again, and the bounds of the times judge it. A wrong search and shifted numbers are a miss each, and nobody
// planted them.
func (r *fullRun) judgeLower(part, phase string, from time.Time) {
	r.t.Helper()
	count, longest, told := map[string]int{}, 0.0, 0
	each := func(table string, visit func(process string, row fullCells)) {
		if err := fullEachRow(r.rowsDir, table, func(process string, row fullCells) {
			if !row.time("at").Before(from) {
				visit(process, row)
			}
		}); err != nil {
			r.t.Fatal(err)
		}
	}
	each("lower", func(process string, row fullCells) {
		finding := row.text("finding")
		if finding == fullEnded {
			return
		}
		count[finding]++
		lasted := between(row.time("at"), row.time("ended"))
		if finding == fullLag {
			longest = max(longest, lasted)
		}
		if told++; told <= 10 {
			r.event("%s: %s: %s, copy %d of %s: the store named %d as the last one %d times, for %.3f s", phase, process, finding, row.number("number"), row.text("session"), row.number("named"), row.number("times"), lasted)
		}
	})
	each("searched", func(process string, row fullCells) {
		r.event("%s: %s asked for copy %d of %s, %s: %s at %s says %s, after %.3f s", phase, process, row.number("number"), row.text("session"), row.text("question"), row.text("how"), row.text("server"), row.text("answer"), float64(row.number("took_ns"))/1e9)
	})
	question := r.question(part)
	r.report(question, phase+": newest copies that the store did not name and that a read by the number found", float64(count[fullLag]), "copies")
	r.report(question, phase+": longest time until it took the next copy behind such a one", longest, "s")
	r.atMost(question, fmt.Sprintf("%s: newest copies that the store did not name %d times in a row although it had none behind them, so its search is wrong", phase, fullLowerTries), float64(count[fullSearchWrong]), 0, "copies")
	r.atMost(question, phase+": newest copies that did not stand at their number any more, so the numbers have shifted", float64(count[fullShifted]), 0, "copies")
}

// judgeAllAlerts counts the alerts of every setting, so that one between two parts counts as well.
func (r *fullRun) judgeAllAlerts() {
	r.t.Helper()
	names, err := filepath.Glob(filepath.Join(r.artifacts, "rows", "*"))
	if err != nil {
		r.t.Fatal(err)
	}
	r.currentRows().flush()
	count := 0
	for _, name := range names {
		if err := fullEachRow(name, "alerts", func(process string, row fullCells) {
			if count++; count <= 10 {
				r.event("%s in %s raised an alert for %q at %s: %s", process, filepath.Base(name), row.text("session"), row.time("at").UTC().Format(time.RFC3339Nano), row.text("what"))
			}
		}); err != nil {
			r.t.Fatal(err)
		}
	}
	r.atMost("store", "alerts of the whole run", float64(count), 0, "alerts")
}

// judgeNATSLast reports the live texts for which NATS's own number of the copy before it is not the one in
// the copy: after the rights changed, for a session whose copies had all ended, and any other.
func (r *fullRun) judgeNATSLast(phase string, from time.Time) {
	r.t.Helper()
	changed, empty, others := 0, 0, 0
	if err := fullEachRow(r.rowsDir, "nats-last", func(_ string, row fullCells) {
		switch last := row.text("nats_last"); {
		case row.text("rights_changed") == "true":
			changed++
		case last == "0":
			empty++
		default:
			if others++; others <= 10 {
				r.event("%s: NATS says that the copy before %d of %s is %s, and the copy says %d", phase, row.number("number"), row.text("session"), last, row.number("before"))
			}
		}
	}); err != nil {
		r.t.Fatal(err)
	}
	r.report(r.question("1"), phase+": live texts with another number of the copy before by NATS, since the rights changed", float64(changed), "texts")
	r.report(r.question("1"), phase+": the same, for a name that had no copy left or never one", float64(empty), "texts")
	r.report(r.question("1"), phase+": the same, for no known reason", float64(others), "texts")
}

// judgeCold joins what the leader read from its files with the copies that the writer was storing then,
// and compares how many blocks it opened for them with the least that a run needs to be one.
func (r *fullRun) judgeCold(phase string, seen *fullSeen, ledger *fullLedger, from, until time.Time, least float64, judged bool) {
	question := r.question("1")
	loads, all := r.files[r.lead].loadsBetween(from, until)
	if !all {
		r.lacks(true, "%s: the machine dropped some of the openings of the mailbox's blocks, so the cold ones cannot be counted", phase)
	}
	firsts := make([]uint64, 0, len(r.blocks))
	for _, block := range r.blocks {
		firsts = append(firsts, block.first)
	}
	for _, load := range loads {
		firsts = append(firsts, load.first)
	}
	slices.Sort(firsts)
	firsts = slices.Compact(firsts)
	blockOf := func(number uint64) uint64 {
		i := sort.Search(len(firsts), func(i int) bool { return firsts[i] > number })
		if i == 0 {
			return 0
		}
		return firsts[i-1]
	}
	behind := map[uint64][]fullAppended{}
	for _, each := range seen.stored(ledger) {
		if each.before != 0 {
			block := blockOf(each.before)
			behind[block] = append(behind[block], each)
		}
	}
	cold := 0
	var reads, times []float64
	for _, load := range loads {
		took := load.closed.Sub(load.opened)
		reads = append(reads, took.Seconds())
		var first *fullAppended
		for i := range behind[load.first] {
			each := &behind[load.first][i]
			// The server opens the block between the moments at which the copy was sent and confirmed.
			if !load.opened.Before(each.sent.Add(-2*time.Millisecond)) && !load.opened.After(each.answered) {
				first = each
				break
			}
		}
		r.currentRows().row("block-loads", plainMember(r.lead), load.block, load.first, load.opened, load.closed, first != nil)
		if first != nil {
			cold++
			times = append(times, between(first.queued, first.answered))
			r.currentRows().row("cold-appends", r.c.name(first.session), first.number, first.before, first.queued, first.sent, first.answered, load.block, int64(took))
		}
	}
	seconds := until.Sub(from).Seconds()
	rate := float64(cold) / seconds
	r.report(question, fmt.Sprintf("%s: blocks that the mailbox's leader read a second for a copy (least %g)", phase, least), rate, "a second")
	r.report(question, phase+": blocks that it read a second for anything", float64(len(loads))/seconds, "a second")
	r.report(question, fmt.Sprintf("%s: p99 of the time that %d blocks took to read", phase, len(reads)), measure(slices.Clone(reads), 0, nil).P99Seconds, "s")
	r.report(question, fmt.Sprintf("%s: longest of them", phase), longestOf(reads), "s")
	r.report(question, fmt.Sprintf("%s: p99 of the write of %d copies behind such a block", phase, len(times)), measure(slices.Clone(times), 0, nil).P99Seconds, "s")
	r.report(question, fmt.Sprintf("%s: longest of them", phase), longestOf(times), "s")
	if judged && rate < least {
		r.lacks(r.c.Scale == 1 && r.c.Rate == 1, "%s: the mailbox's leader opened %.2f cold blocks a second for copies, and a run needs at least %g", phase, rate, least)
	}
}

// judgeGrowth compares how much a store of one record for each session grew from the middle third of the
// window to the last with a quarter of what was written to it in the last third, and 4 MB.
func (r *fullRun) judgeGrowth(phase, stream, what string, from, until time.Time) {
	third := until.Sub(from) / 3
	var middle, last [3]float64
	var first, end fullStoreLook
	r.samplesMu.Lock()
	for _, look := range r.storeLooks {
		switch {
		case look.stream != stream || look.at.Before(from.Add(third)) || look.at.After(until):
		case look.at.Before(from.Add(2 * third)):
			for i, size := range look.bytes {
				middle[i] = max(middle[i], float64(size))
			}
		default:
			for i, size := range look.bytes {
				last[i] = max(last[i], float64(size))
			}
			if look.last != 0 {
				if first.at.IsZero() {
					first = look
				}
				end = look
			}
		}
	}
	r.samplesMu.Unlock()
	written := 0.0
	if end.messages != 0 {
		written = float64(end.last-first.last) * float64(end.held) / float64(end.messages)
	}
	for i := range 3 {
		grown := math.Inf(1)
		if middle[i] != 0 && last[i] != 0 {
			grown = last[i] - middle[i]
		}
		what := fmt.Sprintf("%s: growth of the files of the %s of %s from the middle third to the last, with %.1f MB written there", phase, what, plainMember(i), written/1e6)
		if r.c.Time == 1 {
			r.atMost(r.question("1"), what, grown/1e6, (written/4+4e6)/1e6, "MB")
		} else {
			r.report(r.question("1"), what, grown/1e6, "MB")
			r.lacks(false, "%s: so short a run says nothing of the growth of the %s of %s", phase, stream, plainMember(i))
		}
	}
}

// peak is the largest resident memory of each process whose name begins with one of prefixes.
func (r *fullRun) peak(from, until time.Time, prefix string) (most uint64) {
	r.currentRows().flush()
	if err := fullEachRow(r.rowsDir, "processes", func(_ string, row fullCells) {
		name := row.text("process")
		if at := row.time("at"); !at.Before(from) && !at.After(until) && len(name) >= len(prefix) && name[:len(prefix)] == prefix {
			most = max(most, row.number("resident_bytes"))
		}
	}); err != nil {
		r.t.Fatal(err)
	}
	return most
}
