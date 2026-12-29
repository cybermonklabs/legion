//go:build catchupload

package loadrun

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

const (
	// fullBusySession is the session that gets the bursts, and is judged in a row of its own.
	fullBusySession = 0

	fullStandsStill = "the mailbox stands still"

	// fullStandsFor is how long the search of part 6 is to take: the part asks for 5 seconds, and its bound on a
	// lost live text allows for 17.
	fullStandsFor   = 9 * time.Second
	fullStandsLeast = 5 * time.Second
	fullTrial       = 200

	// fullBacklog is how many copies one session waits for when another writer takes over: the most that one has at this
	// load. fullGoesOn is how long a stopped replica's work may wait.
	fullBacklog = 220
	fullGoesOn  = 15 * time.Second

	// fullBurstWithin is how long after the last message of a burst all its copies may be stored.
	fullBurstWithin = 15 * time.Second
)

// fullBurst is the messages of 1,000 copies for one session within 10 seconds.
type fullBurst map[uint64]bool

// begin restarts the servers with sync, and starts every other process anew with fault, on rows of its own.
func (r *fullRun) begin(label, sync, fault string, empties []int) {
	r.t.Helper()
	r.end()
	if !r.comeTogether() {
		r.t.Fatalf("%s: n1 does not hold the mailbox, and a restart would have it read all of it anew", label)
	}
	r.setPhase(label + " restart")
	r.label = label
	r.restart(sync)
	r.restarted = time.Now()
	r.openRows(label)
	r.outOfMemory(label+" restart", false)
	r.startWriters(fault)
	r.fault = fault
	r.startReaders()
	present := empties
	for session := range r.c.Present {
		present = append(present, session)
	}
	r.present = r.letIn(present)
	r.event("%s: %d sessions are connected, after %d refused connects", label, len(r.present), r.connectRetries.Swap(0))
}

// startReaders starts the replicas of the read service and the reader of old copies.
func (r *fullRun) startReaders() {
	r.t.Helper()
	for range r.c.Replicas {
		r.started++
		name := fmt.Sprintf("replica%02d", r.started)
		replica := startPlainProcess(r.t, name, "TestFullReplicaProcess", r.artifacts, append(r.environment(r.fault), "FULL_REPLICA="+name)...)
		r.replicasMu.Lock()
		r.replicas = append(r.replicas, replica)
		r.replicasMu.Unlock()
	}
	r.startReader()
}

func (r *fullRun) startReader() {
	r.t.Helper()
	r.started++
	name := fmt.Sprintf("reader%02d", r.started)
	ctx, stop := context.WithTimeout(r.ctx, 30*time.Second)
	_, err := r.streams[2].Publish(ctx, fullOldRightSubject, encodePlain(fullOldRight{Reader: name}))
	stop()
	if err != nil {
		r.t.Fatalf("give %s the right to read old copies: %v", name, err)
	}
	reader := startPlainProcess(r.t, name, "TestFullReaderProcess", r.artifacts, append(r.environment(r.fault), "FULL_READER="+name)...)
	r.missingMu.Lock()
	r.reader = reader
	r.missingMu.Unlock()
}

// killReader has the reader of old copies die while it reads: ten seconds after it has a consumer, or after a minute where
// it makes none. Another one starts at once and knows nobody.
func (r *fullRun) killReader(phase string) {
	for began, its := time.Now(), 0; its == 0 && time.Since(began) < time.Minute; fullSleep(r.ctx, time.Second) {
		its, _, _ = fullConsumersAt(r.ctx, r.streams[0])
	}
	fullSleep(r.ctx, 10*time.Second)
	r.missingMu.Lock()
	reader := r.reader
	r.missingMu.Unlock()
	if reader == nil || r.ctx.Err() != nil {
		return
	}
	if err := reader.send(syscall.SIGKILL); err != nil {
		r.event("%s: the reader of old copies is not killed: %v", phase, err)
		return
	}
	<-reader.ended
	r.event("%s: the reader of old copies is killed", phase)
	r.startReader()
	r.event("%s: another reader of old copies is there", phase)
}

// looksAtConsumers looks once a second which consumers the mailbox has, until the function that it answers is called.
func (r *fullRun) looksAtConsumers(question, phase string) (end func()) {
	ctx, stop := context.WithCancel(r.ctx)
	ofReader, filtered, looks := 0, 0, 0
	var looking sync.WaitGroup
	looking.Go(func() {
		for ctx.Err() == nil {
			if its, others, err := fullConsumersAt(ctx, r.streams[0]); err == nil {
				ofReader, filtered, looks = max(ofReader, its), max(filtered, others), looks+1
			}
			fullSleep(ctx, time.Second)
		}
	})
	return func() {
		stop()
		looking.Wait()
		r.event("%s: the consumers of the mailbox were looked at %d times", phase, looks)
		r.atMost(question, phase+": consumers of the mailbox that the reader of old copies had at one moment", float64(ofReader), 1, "consumers")
		r.atMost(question, phase+": consumers of the mailbox with a filter", float64(filtered), 0, "consumers")
	}
}

// stopReaders ends them with every read that they still have under way.
func (r *fullRun) stopReaders() {
	r.t.Helper()
	r.replicasMu.Lock()
	replicas := r.replicas
	r.replicas = nil
	r.replicasMu.Unlock()
	for _, replica := range replicas {
		replica.stop(r.t)
	}
	r.missingMu.Lock()
	reader := r.reader
	r.reader = nil
	r.missingMu.Unlock()
	if reader != nil {
		reader.stop(r.t)
	}
}

// end has every session go and every process but the servers stop.
func (r *fullRun) end() {
	r.t.Helper()
	letOut(r.present)
	r.present = nil
	r.stopReaders()
	r.missingMu.Lock()
	writers := r.writers
	r.writers = nil
	r.missingMu.Unlock()
	for _, writer := range writers {
		writer.stop(r.t)
	}
}

// beside runs the steady load until the function that it answers is called, which waits for its last
// answers.
func (r *fullRun) beside(phase string) (finish func() (from, until time.Time)) {
	ctx, stop := context.WithCancel(r.ctx)
	var load sync.WaitGroup
	var from, until time.Time
	load.Go(func() { from, until = r.offered(ctx, phase, 24*time.Hour, r.c.Copies, r.c.Messages) })
	return func() (time.Time, time.Time) {
		stop()
		load.Wait()
		return from, until
	}
}

// settled waits until the writer is through, and then as long as a heartbeat takes to find a copy whose live
// text was lost, and answers what the mailbox and the log hold since the last call of rebase.
func (r *fullRun) settled(part, phase string, heartbeat bool) *fullLedger {
	r.t.Helper()
	if !r.written(5 * time.Minute) {
		r.atMost(r.question(part), phase+": the writer came to the end of the log", 0, -1, "")
	}
	if heartbeat {
		time.Sleep(r.c.Heartbeat + 3*time.Second)
	}
	return r.ledgerOf(r.lead)
}

// mailboxInfo is what the mailbox says of itself. The server answers that only when no read of a copy is queued
// before it, so after many reads at once it takes as long as those do.
func (r *fullRun) mailboxInfo() *jetstream.StreamInfo {
	r.t.Helper()
	for began := time.Now(); ; time.Sleep(200 * time.Millisecond) {
		info, err := r.info(plainMail)
		if err == nil {
			if waited := time.Since(began); waited > 5*time.Second {
				r.event("the mailbox said after %s what it holds", waited.Round(time.Millisecond))
			}
			return info
		}
		if time.Since(began) > 10*time.Minute {
			r.t.Fatalf("the mailbox does not say what it holds: %v", err)
		}
	}
}

// ledgerOf reads the ledger from the files of server, and keeps these openings out of what the servers read.
func (r *fullRun) ledgerOf(server int) *fullLedger {
	r.t.Helper()
	info := r.mailboxInfo()
	r.files[server].setBlind(true)
	defer r.files[server].setBlind(false)
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(200 * time.Millisecond) {
		ledger, err := r.readLedger(server)
		if err == nil && ledger.last >= info.State.LastSeq {
			return ledger
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("read what %s stores up to copy %d: it ends at %v, %v", plainMember(server), info.State.LastSeq, ledger, err)
		}
	}
}

// rebase keeps what the ledger holds as rows, and has it begin behind the last copy and the last message that
// are stored now.
func (r *fullRun) rebase() {
	r.t.Helper()
	ledger := r.ledgerOf(r.lead)
	ledger.keep(r.currentRows(), plainMember(r.lead), true)
	for number := r.filled + 1; number <= ledger.last; number++ {
		r.sessionOf = append(r.sessionOf, ledger.sessionOf[number-r.filled-1])
	}
	for session, got := range ledger.got {
		if len(got) != 0 {
			r.newest[session] = got[len(got)-1].number
		}
	}
	r.filled, r.logFrom = ledger.last, ledger.lastMessage+1
}

// partLoad is parts 1 and 2, with the busy session and the empty mailbox beside them.
func (r *fullRun) partLoad(empties []int) {
	r.t.Helper()
	began := time.Now()
	r.startPart(r.label+" load", false)
	r.event("the load waits %s for the servers' passes over their files", r.c.Passes)
	time.Sleep(r.c.Passes)
	now := time.Now()
	r.reportBefore(r.label+" load", now.Add(-min(fullBefore, now.Sub(r.restarted))), now)
	r.who.wide = r.c.Scale == 1
	ctx, stop := context.WithCancel(r.ctx)
	var besides sync.WaitGroup
	var bursts []fullBurst
	rest := func() {
		stop()
		besides.Wait()
		r.who.wide = false
	}
	defer rest()
	besides.Go(func() { bursts = r.bursts(ctx) })
	besides.Go(func() {
		fullSleep(ctx, r.c.Steady/4)
		for i, session := range empties {
			due := time.Now()
			besides.Go(func() { r.publish("empty", due, []int{session}) })
			if i%10 == 9 {
				fullSleep(ctx, time.Second)
			}
		}
	})
	type window struct {
		phase            string
		from, until      time.Time
		copies, messages float64
		during           time.Duration
	}
	windows := []*window{
		{phase: r.label + " steady", copies: r.c.Copies, messages: r.c.Messages, during: r.c.Steady},
		{phase: r.label + " peak", copies: r.c.BusyCopies, messages: r.c.BusyMessages, during: r.c.Busy},
		{phase: r.label + " after the peak", copies: r.c.Copies, messages: r.c.Messages, during: r.c.After},
	}
	for _, each := range windows {
		each.from, each.until = r.offered(r.ctx, each.phase, each.during, each.copies, each.messages)
	}
	rest()
	ledger := r.settled("1", r.label+" load", true)
	seen := r.see(began)
	whole := *windows[0]
	whole.phase, whole.until = r.label+" load", windows[2].until

	for _, each := range windows {
		r.judgePublishes("1", each.phase, seen, each.from, each.until)
		r.judgeAppends("1", each.phase, seen, each.from, each.until)
		var places []plainTime
		for _, place := range seen.places {
			if place.session != fullBusySession {
				places = append(places, plainTime{place.at, place.took})
			}
		}
		r.eachMinute("1", each.phase, "a place's write", places, each.from, each.until, 1, "s")
		r.eachMinute("1", each.phase, "a write of the newest numbers", seen.numbers, each.from, each.until, 1, "s")
		r.judgeWays(each.phase, seen, ledger.between(each.from, each.until), r.present, each.copies, each.from, each.until)
		r.judgeEveryServer("1", each.phase, each.from, each.until, 3.5, 0.7)
		r.judgeLost(each.phase, seen, each.from, each.until, r.c.Heartbeat+2*time.Second)
	}
	warm := min(3*time.Minute, r.c.Steady/3)
	// Right after a restart every block is read for the first time, which says nothing of the load.
	r.judgeCold(windows[0].phase, seen, ledger, windows[0].from.Add(warm), windows[0].until, 1.5, true)
	r.judgeCold(windows[1].phase, seen, ledger, windows[1].from, windows[1].until, 3, true)
	r.judgeGrowth(windows[0].phase, plainPosition, "places", windows[0].from, windows[0].until)
	r.judgeGrowth(windows[0].phase, fullFanout, "newest numbers", windows[0].from, windows[0].until)
	r.judgeSearches(whole.phase, began)
	r.judgeOdd("1", whole.phase)
	r.judgeNATSLast(whole.phase, began)
	r.judgeAlerts("1", whole.phase, began)
	r.judgeLoadShares(whole.phase, seen, ledger)
	r.judgeFaults("1", whole.phase, ledger)
	r.judgeKnown(whole.phase, seen, ledger)
	r.judgeBursts(whole.phase, seen, ledger, bursts)
	r.judgeEmpty(whole.phase, seen, ledger, empties)
	r.judgeGaps(whole.phase, began, map[int]int{})
}

func (r *fullRun) bursts(ctx context.Context) (bursts []fullBurst) {
	for n := 0; ; n++ {
		wait := r.c.BurstEvery
		if n == 0 {
			wait /= 2
		}
		fullSleep(ctx, wait)
		if ctx.Err() != nil {
			return bursts
		}
		bursts = append(bursts, r.burst("burst", r.c.Burst, r.c.BurstFor))
	}
}

// burst publishes count messages for the busy session, evenly over within.
func (r *fullRun) burst(kind string, count int, within time.Duration) fullBurst {
	burst := fullBurst{}
	var mu sync.Mutex
	var sending sync.WaitGroup
	from := time.Now()
	for i := range count {
		due := from.Add(within * time.Duration(i) / time.Duration(count))
		time.Sleep(time.Until(due))
		sending.Go(func() {
			if message := r.publish(kind, due, []int{fullBusySession}); message != 0 {
				mu.Lock()
				burst[message] = true
				mu.Unlock()
			}
		})
	}
	sending.Wait()
	return burst
}

func (r *fullRun) judgeBursts(phase string, seen *fullSeen, ledger *fullLedger, bursts []fullBurst) {
	longest := 0.0
	if len(bursts) == 0 {
		longest = math.Inf(1)
	}
	for _, burst := range bursts {
		var came, stored time.Time
		for _, each := range seen.received {
			if burst[each.message] && each.logged.After(came) {
				came = each.logged
			}
		}
		got := 0
		for _, copied := range ledger.got[fullBusySession] {
			if burst[copied.message] {
				got++
				if at := time.Unix(0, copied.at); at.After(stored) {
					stored = at
				}
			}
		}
		took := max(0, between(came, stored))
		if got != len(burst) || got == 0 {
			took = math.Inf(1)
		}
		r.event("%s: a burst of %d copies was stored %.3f s after its last one came", phase, got, took)
		longest = max(longest, took)
	}
	r.atMost(r.question("busy"), fmt.Sprintf("%s: longest time from the last of %d copies of a session until all are stored, of %d bursts", phase, r.c.Burst, len(bursts)), longest, fullBurstWithin.Seconds(), "s")
}

// judgeEmpty looks at the sessions whose copies had all left the mailbox: their new copy is stored at once
// and names the one before it, which only fan-out still knows.
func (r *fullRun) judgeEmpty(phase string, seen *fullSeen, ledger *fullLedger, empties []int) {
	question := r.question("empty")
	longest, wrong, stored := 0.0, 0, map[int]bool{}
	for _, each := range seen.stored(ledger) {
		if seen.kinds[each.message] != "empty" {
			continue
		}
		stored[each.session] = true
		longest = max(longest, between(each.queued, each.answered))
		if each.before != r.newest[each.session] || each.before == 0 {
			wrong++
		}
	}
	if len(empties) == 0 {
		return
	}
	r.atMost(question, fmt.Sprintf("%s: of %d sessions with an empty mailbox those without their new copy", phase, len(empties)), float64(len(empties)-len(stored)), 0, "sessions")
	r.atMost(question, phase+": longest write of such a copy", longest, 1, "s")
	r.atMost(question, phase+": such copies that do not name the one before them", float64(wrong), 0, "copies")
}

// judgeLoadShares counts the distances of the copies of the load in what is stored, without those of the
// bursts and of the empty mailboxes.
func (r *fullRun) judgeLoadShares(phase string, seen *fullSeen, ledger *fullLedger) {
	distances := fullDistances{c: r.c}
	for _, got := range ledger.got {
		for _, copied := range got {
			if seen.kinds[copied.message] != "" {
				continue
			}
			back := uint64(0)
			if copied.before != 0 {
				back = copied.number - copied.before
			}
			distances.add(back)
		}
	}
	r.judgeDistances(phase, distances)
}

func (r *fullRun) judgeFaults(part, phase string, ledger *fullLedger) {
	faults := ledger.faults()
	for _, text := range faults.Told {
		r.event("%s: %s", phase, text)
	}
	question := r.question(part)
	r.atMost(question, phase+": copies that stand twice", float64(faults.Twice), 0, "copies")
	r.atMost(question, phase+": copies out of order", float64(faults.Disordered), 0, "copies")
	r.atMost(question, phase+": messages without a copy", float64(faults.Missing), 0, "copies")
	r.atMost(question, phase+": copies that no message asked for", float64(faults.Strange), 0, "copies")
	r.atMost(question, phase+": copies that do not name the one before them", float64(faults.Unchained), 0, "copies")
}

// eachGap goes through what sessions were told of since from: up to which copy each has lost all behind its
// place.
func (r *fullRun) eachGap(from time.Time, visit func(session int, gone uint64)) {
	r.t.Helper()
	r.currentRows().flush()
	if err := fullEachRow(r.rowsDir, "gaps", func(_ string, row fullCells) {
		if !row.time("at").Before(from) {
			visit(must(r.c.index(row.text("session"))), row.number("gone"))
		}
	}); err != nil {
		r.t.Fatal(err)
	}
}

type fullGap struct {
	at                 time.Time
	place, gone, first uint64
}

func (r *fullRun) judgeGaps(phase string, from time.Time, lost map[int]int) {
	r.t.Helper()
	told := map[int][]fullGap{}
	r.currentRows().flush()
	if err := fullEachRow(r.rowsDir, "gaps", func(_ string, row fullCells) {
		if at := row.time("at"); !at.Before(from) {
			session := must(r.c.index(row.text("session")))
			told[session] = append(told[session], fullGap{at, row.number("place"), row.number("gone"), row.number("first")})
		}
	}); err != nil {
		r.t.Fatal(err)
	}
	repeated, split, second := 0, 0, 0
	without, silent := 0, 0
	for session, gaps := range told {
		slices.SortFunc(gaps, func(a, b fullGap) int { return a.at.Compare(b.at) })
		for i := 1; i < len(gaps); i++ {
			first, next := gaps[i-1], gaps[i]
			switch {
			case next.place < first.gone:
				repeated++
			case next.place == first.gone && r.sameEndedStretch(session, first, next):
				split++
			default:
				second++
			}
		}
		if lost[session] == 0 {
			if without++; without <= 10 {
				r.event("%s: %s was told of a gap and lost no copy", phase, r.c.name(session))
			}
		}
	}
	for session, count := range lost {
		if count != 0 && len(told[session]) == 0 {
			if silent++; silent <= 10 {
				r.event("%s: %s lost %d copies and was not told", phase, r.c.name(session), count)
			}
		}
	}
	question := r.question("ended")
	r.atMost(question, phase+": same loss twice", float64(repeated), 0, "notices")
	r.atMost(question, phase+": one ended stretch twice", float64(split), 0, "notices")
	r.report(question, phase+": true second losses", float64(second), "notices")
	r.atMost(question, phase+": sessions told of a gap that have none", float64(without), 0, "sessions")
	r.atMost(question, phase+": sessions that lost unread copies and were not told", float64(silent), 0, "sessions")
}

func (r *fullRun) sameEndedStretch(session int, first, next fullGap) bool {
	if first.first == 0 {
		r.t.Fatal("a gap page has no recorded lowest mailbox number")
	}
	if next.gone < first.first {
		return true
	}
	from := min(first.gone+1, uint64(len(r.sessionOf)))
	until := min(first.first, uint64(len(r.sessionOf)))
	return from < until && slices.Contains(r.sessionOf[from:until], int32(session))
}

// fullNumberAt is a number of a session as the store of fan-out had it from a moment on.
type fullNumberAt struct {
	at     time.Time
	number uint64
}

// watchNumbers notes every number that fan-out stores from now on, with the store's own time, until the
// function that it answers is called.
func (r *fullRun) watchNumbers() (stop func() map[int][]fullNumberAt) {
	r.t.Helper()
	info, err := r.info(fullFanout)
	if err != nil {
		r.t.Fatal(err)
	}
	numbers := map[int][]fullNumberAt{}
	add := func(msg jetstream.Msg, at time.Time) error {
		name, ok := strings.CutPrefix(msg.Subject(), "fan.s.")
		if !ok {
			return nil
		}
		session, err := r.c.index(name)
		if err != nil {
			return err
		}
		var kept fullNumber
		if err := json.Unmarshal(msg.Data(), &kept); err != nil {
			return err
		}
		numbers[session] = append(numbers[session], fullNumberAt{at, kept.Number})
		return nil
	}
	if err := r.eachLast(fullFanout, false, func(msg jetstream.Msg, sequence uint64) error {
		if sequence > info.State.LastSeq {
			return nil
		}
		return add(msg, time.Time{})
	}); err != nil {
		r.t.Fatal(err)
	}
	consumer, err := r.streams[2].OrderedConsumer(r.ctx, fullFanout, jetstream.OrderedConsumerConfig{DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: info.State.LastSeq + 1, FilterSubjects: []string{"fan.s.>"}})
	if err != nil {
		r.t.Fatal(err)
	}
	messages, err := consumer.Messages(jetstream.PullMaxMessages(2000))
	if err != nil {
		r.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(r.ctx)
	var watching sync.WaitGroup
	watching.Go(func() {
		for {
			msg, err := messages.Next(jetstream.NextContext(ctx))
			if err != nil {
				if ctx.Err() == nil {
					r.event("the watch over the numbers ended: %v", err)
				}
				return
			}
			meta, err := msg.Metadata()
			if err == nil {
				err = add(msg, meta.Timestamp)
			}
			if err != nil {
				r.event("the watch over the numbers: %v", err)
			}
		}
	})
	return sync.OnceValue(func() map[int][]fullNumberAt {
		time.Sleep(time.Second)
		cancel()
		watching.Wait()
		messages.Stop()
		return numbers
	})
}

// partTakeover is part 5: the writer stands still with copies stored whose numbers are not and others decided
// and not sent, one session gets fullBacklog messages, another writer takes over, and the first goes on.
func (r *fullRun) partTakeover() {
	r.t.Helper()
	phase := r.label + " takeover"
	r.startPart(phase, false)
	began := time.Now()
	stopNumbers := r.watchNumbers()
	defer stopNumbers()
	stopLooking := func() {}
	if len(r.c.Slowed) != 0 {
		stopLooking = r.watchRaft(fullLogs...)
	}
	defer stopLooking()
	loaded := time.Now()
	finish := r.beside(phase)
	defer finish()
	owner := r.owner()
	r.gateLater(owner)
	var burst fullBurst
	if r.c.BurstFirst {
		burst = r.burstFirst(owner)
	}
	level := time.Now()
	time.Sleep(10 * time.Second)
	late := max(10, min(100, int(100*r.c.Rate)))
	if r.c.Latest {
		// The writer comes to its copies at about the time of the renewal, as it comes to them without one.
		defer r.lookBefore(owner, time.Duration(float64(2*late)/r.c.Copies*float64(time.Second)))()
	}
	armed := time.Now()
	if _, err := r.tell(owner, fullOrder{Do: "arm", Stored: late, Decided: late, AfterMark: r.c.Latest}); err != nil {
		r.t.Fatal(err)
	}
	if !r.waitStanding(owner, time.Minute) {
		r.t.Fatalf("%s: %s does not come to %d copies stored without their numbers and %d decided", phase, owner.name, late, late)
	}
	stood := time.Now()
	r.event("%s: %s stands still", phase, owner.name)
	waiting := r.burst("waiting", fullBacklog, time.Second)
	time.Sleep(time.Until(stood.Add(r.c.Pause)))
	other := r.ownerBut(owner)
	woken := time.Now()
	r.wake(owner)
	r.event("%s: %s goes on after %s", phase, owner.name, time.Since(stood).Round(time.Millisecond))
	time.Sleep(time.Until(stood.Add(90 * time.Second)))
	from, until := finish()
	ledger := r.settled("5", phase, true)
	numbers := stopNumbers()
	seen := r.see(began)
	question := r.question("5")
	stored, decided := 0, 0
	if err := fullEachRow(r.rowsDir, "stands", func(_ string, row fullCells) {
		stored, decided = int(row.number("stored")), int(row.number("decided"))
	}); err != nil {
		r.t.Fatal(err)
	}
	r.atLeast(question, phase+": copies stored without their numbers when the writer stood still", float64(stored), float64(late), "copies")
	r.atLeast(question, phase+": copies decided and not sent then", float64(decided), float64(late), "copies")
	var steps []string
	if err := fullEachRow(r.rowsDir, "takeovers", func(process string, row fullCells) {
		if at := row.time("at"); !at.Before(stood) {
			steps = append(steps, fmt.Sprintf("%.2f s: %s %s (%s copies, %s numbers raised)", at.Sub(stood).Seconds(), process, row.text("step"), row.text("copies"), row.text("raised")))
		}
	}); err != nil {
		r.t.Fatal(err)
	}
	sort.Strings(steps)
	r.judgeTaken(phase, owner.name, other, woken)
	r.event("%s: since the writer stood still: %s", phase, strings.Join(steps, "; "))
	r.judgeWaiting(phase, seen, ledger, stood, waiting)
	r.reportWrites("5", phase, seen, stood, until)
	if len(r.c.Slowed) != 0 {
		stopLooking()
		r.judgeSlowTakeover(phase, seen, ledger, fullStill{owner.name, loaded, level, armed, stood, woken, until, burst, waiting})
	}
	r.judgeFaults("5", phase, ledger)
	r.judgeNumbersKept(phase, ledger, numbers, stood.Add(30*time.Second), until)
	r.judgeLost(phase, seen, from, until, r.c.Heartbeat+fullLostBehind)
	r.judgeSearches(phase, began)
	r.judgeAlerts("5", phase, began)
	r.judgeOdd("5", phase)
	r.judgeRefusals(phase, "5", began, time.Now())
	r.judgeGaps(phase, began, map[int]int{})
	comparing := r.comparing
	r.comparing = true
	r.judgePublishes("5", phase, seen, from, until)
	r.judgeAppends("5", phase, seen, from, until)
	r.comparing = comparing
}

// judgeWaiting looks at every session that waited for a copy when the new owner began to store: how long its first one
// took from the moment at which the writer stood still, or from its message's own where that came later. The session with
// the many messages gets them one after another, and the time of its last one has no limit.
func (r *fullRun) judgeWaiting(phase string, seen *fullSeen, ledger *fullLedger, stood time.Time, waiting fullBurst) {
	question := r.question("5")
	logged := map[uint64]time.Time{}
	for _, each := range seen.publishes {
		logged[each.message] = each.answered
	}
	// Before the lease is over nobody but the writer that stood still can have stored a copy.
	after := stood.Add(r.c.Lease / 2)
	var began time.Time
	first := map[int]fullStored{}
	var last fullStored
	got := 0
	for session, copies := range ledger.got {
		for _, copied := range copies {
			at := time.Unix(0, copied.at)
			if waiting[copied.message] {
				last = copied
				got++
			}
			if at.Before(after) {
				continue
			}
			if _, ok := first[session]; !ok {
				first[session] = copied
			}
			if began.IsZero() || at.Before(began) {
				began = at
			}
		}
	}
	sessions, longest := 0, 0.0
	for _, copied := range first {
		came := logged[copied.message]
		if came.IsZero() || came.After(began) {
			continue
		}
		sessions++
		if came.Before(stood) {
			came = stood
		}
		longest = max(longest, time.Unix(0, copied.at).Sub(came).Seconds())
	}
	if sessions == 0 {
		longest = math.Inf(1)
	}
	r.atMost(question, fmt.Sprintf("%s: of %d sessions that waited for a copy when another writer took over, longest wait until the first one was stored", phase, sessions), longest, fullGoesOn.Seconds(), "s")
	r.report(question, phase+": time from the stand still until the new owner stored its first copy", began.Sub(stood).Seconds(), "s")
	if got != fullBacklog {
		r.atLeast(question, phase+": copies of the many that one session waited for", float64(got), fullBacklog, "copies")
		return
	}
	r.report(question, fmt.Sprintf("%s: time from the stand still until the last of %d waiting copies of one session was stored", phase, fullBacklog), time.Unix(0, last.at).Sub(stood).Seconds(), "s")
	r.report(question, fmt.Sprintf("%s: time from the first copy of that session to the last of the %d", phase, fullBacklog), time.Unix(0, last.at).Sub(time.Unix(0, first[fullBusySession].at)).Seconds(), "s")
}

// reportWrites says how long each single write of fan-out took between from and until, by what it writes, and beside them
// a bare synced write of 4 KiB to the disk of each server and what that disk had to do, so that a slow disk and a slow
// writer can be told apart. A follower syncs each entry of the log alone, where the leader bundles what waits.
func (r *fullRun) reportWrites(part, phase string, seen *fullSeen, from, until time.Time) {
	r.t.Helper()
	times := map[string][]float64{}
	add := func(what string, sent, answered time.Time) {
		if !sent.Before(from) && !sent.After(until) && !answered.IsZero() {
			times[what] = append(times[what], answered.Sub(sent).Seconds())
		}
	}
	for _, each := range seen.appends {
		add("a copy, from its first try", each.sent, each.answered)
	}
	if err := fullEachRow(r.rowsDir, "kept", func(_ string, row fullCells) {
		add(map[string]string{"row": "a session's row", "place": "a slice's place"}[row.text("what")]+", from its first try", row.time("sent"), row.time("answered"))
	}); err != nil {
		r.t.Fatal(err)
	}
	for server, probes := range r.probesOf(from, until) {
		times["a bare synced write of 4 KiB on "+server] = probes
	}
	for _, what := range slices.Sorted(maps.Keys(times)) {
		each := slices.Sorted(slices.Values(times[what]))
		if len(each) == 0 {
			continue
		}
		at := func(share float64) float64 { return each[int(math.Ceil(float64(len(each))*share))-1] }
		r.event("%s: %s, %d of them: median %.4f s, p99 %.4f s, longest %.4f s", phase, what, len(each), at(0.5), at(0.99), each[len(each)-1])
		r.report(r.question(part), fmt.Sprintf("%s: %s, median", phase, what), at(0.5), "s")
		r.report(r.question(part), fmt.Sprintf("%s: %s, p99", phase, what), at(0.99), "s")
		r.report(r.question(part), fmt.Sprintf("%s: %s, longest", phase, what), each[len(each)-1], "s")
	}
	type look struct {
		at              time.Time
		writes, flushes uint64
	}
	looks := map[string][]look{}
	if err := fullEachRow(r.rowsDir, "disks", func(_ string, row fullCells) {
		if at := row.time("at"); !at.Before(from) && !at.After(until) {
			looks[row.text("server")] = append(looks[row.text("server")], look{at, row.number("writes"), row.number("flushes")})
		}
	}); err != nil {
		r.t.Fatal(err)
	}
	for _, server := range slices.Sorted(maps.Keys(looks)) {
		first, last := looks[server][0], looks[server][len(looks[server])-1]
		seconds := max(last.at.Sub(first.at).Seconds(), 1e-9)
		writes, syncs := float64(last.writes-first.writes)/seconds, float64(last.flushes-first.flushes)/seconds
		r.event("%s: the disk of %s completed %.0f writes and %.0f syncs a second", phase, server, writes, syncs)
		r.report(r.question(part), fmt.Sprintf("%s: writes that the disk of %s completed", phase, server), writes, "a second")
		r.report(r.question(part), fmt.Sprintf("%s: syncs that the disk of %s completed", phase, server), syncs, "a second")
	}
}

// ownerBut is the name of the writer beside but that says that it owns the slices, or nothing.
func (r *fullRun) ownerBut(but *plainProcess) string {
	for _, writer := range r.writers {
		if writer != but {
			if said, err := r.tell(writer, fullOrder{Do: "say"}); err == nil && said.Owner {
				return writer.name
			}
		}
	}
	return ""
}

// judgeTaken says that part 5 proves nothing where no other writer owned the slices when the first one went on,
// or where the store then refused none of the first one's writes for its condition: it had nothing late.
func (r *fullRun) judgeTaken(phase, first, other string, woken time.Time) {
	r.t.Helper()
	if other == "" {
		r.lacks(true, "%s: nobody had taken over when %s went on", phase, first)
	}
	refused := 0
	if err := fullEachRow(r.rowsDir, "refusals", func(process string, row fullCells) {
		if process == first && !row.time("at").Before(woken) && row.text("reason") == fullConditionFails {
			refused++
		}
	}); err != nil {
		r.t.Fatal(err)
	}
	r.report(r.question("5"), phase+": writes of the first writer that the store refused for their condition after it went on", float64(refused), "writes")
	if refused == 0 {
		r.lacks(true, "%s: the store refused no late write of %s for its condition", phase, first)
	}
}

// judgeNumbersKept says, from the moment since on, for each copy that was stored, whether the session's number
// had come up to it 2 seconds later. It takes both times from the stores.
func (r *fullRun) judgeNumbersKept(phase string, ledger *fullLedger, numbers map[int][]fullNumberAt, since, until time.Time) {
	question := r.question("5")
	below, back, looked := 0, 0, 0
	longest := 0.0
	for _, kept := range numbers {
		for i := 1; i < len(kept); i++ {
			if kept[i].number < kept[i-1].number {
				back++
			}
		}
	}
	for session, got := range ledger.got {
		kept := numbers[session]
		for _, copied := range got {
			at := time.Unix(0, copied.at)
			need := at.Add(2 * time.Second)
			if need.Before(since) {
				need = since
			}
			if need.After(until) {
				continue
			}
			looked++
			i := slices.IndexFunc(kept, func(k fullNumberAt) bool { return k.number >= copied.number })
			if i < 0 || kept[i].at.After(need) {
				if below++; below <= 10 {
					r.event("%s: the number of %s lies below copy %d, stored at %s, at %s", phase, r.c.name(session), copied.number, at.UTC().Format(time.RFC3339Nano), need.UTC().Format(time.RFC3339Nano))
				}
			}
			if i >= 0 && !at.Before(since) {
				longest = max(longest, kept[i].at.Sub(at).Seconds())
			}
		}
	}
	r.atMost(question, fmt.Sprintf("%s: of %d copies those above their session's number more than 2 s after they were stored, from 30 s after the pause began", phase, looked), float64(below), 0, "copies")
	r.atMost(question, phase+": numbers that went down", float64(back), 0, "numbers")
	r.report(question, phase+": longest time then from the store of a copy to that of its number", longest, "s")
	if looked == 0 {
		r.atMost(question, phase+": copies looked at", 0, -1, "copies")
	}
}

// judgeRefusals reports how often the store refused a write, by the reason.
func (r *fullRun) judgeRefusals(phase, part string, from, until time.Time) {
	r.t.Helper()
	reasons := map[string]int{}
	if err := fullEachRow(r.rowsDir, "refusals", func(process string, row fullCells) {
		if at := row.time("at"); !at.Before(from) && !at.After(until) {
			reason, _, _ := strings.Cut(row.text("reason"), ":")
			reasons[process+": "+reason]++
		}
	}); err != nil {
		r.t.Fatal(err)
	}
	names := make([]string, 0, len(reasons))
	for reason := range reasons {
		names = append(names, reason)
	}
	sort.Strings(names)
	for _, reason := range names {
		r.report(r.question(part), phase+": refused writes, "+reason, float64(reasons[reason]), "writes")
	}
	if len(names) == 0 {
		r.report(r.question(part), phase+": refused writes", 0, "writes")
	}
}

// fullStandBlocks is over how many blocks a search has to go to take fullStandsFor, after a trial over passed
// blocks of which the server opened some. The server knows for two minutes which subjects a block holds that it
// has read. So only an opened block says how long one takes, and the blocks of the trial, which the search
// passes again, take no time. With openings that the machine dropped one would seem to take too long.
func fullStandBlocks(passed int, took time.Duration, opened int, dropped bool) (int, error) {
	switch {
	case dropped:
		return 0, fmt.Errorf("the machine dropped openings during the trial over %d blocks, so the %d that it told are too few to say how long a search has to be", passed, opened)
	case opened == 0:
		return 0, fmt.Errorf("the server opened none of the %d blocks of the trial, so nothing says how long a search has to be", passed)
	}
	return passed + int(math.Ceil(fullStandsFor.Seconds()*float64(opened)/took.Seconds())), nil
}

// fullTooShort is why a pass of part 6 in which the mailbox stood still for stood seconds does not count, or nil
// where it does. trial is why its trial said nothing.
func fullTooShort(stood float64, trial error) error {
	switch {
	case stood >= fullStandsLeast.Seconds():
		return nil
	case trial != nil:
		return trial
	}
	return fmt.Errorf("the mailbox stood still for %.1f s, and part 6 asks for at least %g", stood, fullStandsLeast.Seconds())
}

// partStill is part 6. How long its search takes is up to the disk, which can be quicker than in the trial. So
// where the mailbox stood still for too short a time the whole part runs once more, and that pass has to do.
// All else is judged in both.
func (r *fullRun) partStill() {
	r.t.Helper()
	r.standsStill(r.standStill)
}

func (r *fullRun) standsStill(pass func(phase string, since time.Time) (searched time.Time, short error)) {
	r.t.Helper()
	phase := r.label + " stands still"
	searched, short := pass(phase, r.restarted)
	if short == nil {
		return
	}
	r.event("%s: %v, so the part runs once more", phase, short)
	phase += " again"
	if _, short = pass(phase, searched); short != nil {
		r.lacks(r.c.Scale == 1, "%s: %v", phase, short)
	}
}

// standStill is one pass of part 6: a search over many blocks has the mailbox alone stand still, since the server
// holds its lock while it reads one after the other. A block whose subjects it still knows takes no time, so the
// trial waits until it has forgotten those that it read before since. The answer is when the last search ended,
// and why the pass does not count.
func (r *fullRun) standStill(phase string, since time.Time) (searched time.Time, short error) {
	r.t.Helper()
	r.rebase()
	// The blocks that a search opens are counted at the server that leads here.
	r.place()
	r.startPart(phase, false)
	began := time.Now()
	finish := r.beside(phase)
	defer finish()
	time.Sleep(max(10*time.Second, fullForgets-time.Since(since)))
	perBlock := uint64(fullBlockBytes / fullCopySize(fullSubject(r.c.name(0), fullBeacon), 90, r.c.CopyBytes))
	search := func(blocks int) (asked, answered time.Time, passed int, err error) {
		start := r.beaconAt + 1
		if back := uint64(blocks) * perBlock; r.beaconEnd > back+start {
			start = r.beaconEnd - back
		}
		ctx, cancel := context.WithTimeout(r.ctx, 5*time.Minute)
		defer cancel()
		asked = time.Now()
		found, err := fullSearch(ctx, r.conns[4], r.c, r.currentRows(), fullStandsStill, map[string]any{"next_by_subj": fullMailPrefix + "*." + fullBeacon, "seq": start})
		answered = time.Now()
		if err != nil {
			return asked, answered, 0, fmt.Errorf("the search from %d failed: %w", start, err)
		}
		if found.number != r.beaconEnd {
			r.event("%s: the search from %d ended at %d, and not at %d", phase, start, found.number, r.beaconEnd)
		}
		return asked, answered, int((found.number - start) / perBlock), nil
	}
	opened := func(asked, answered time.Time) (count int, all bool) {
		loads, all := r.files[r.lead].loadsBetween(asked, answered)
		return len(loads), all
	}
	// Once the machine has dropped an opening, no later span counts as whole again.
	_, before := opened(began, began)
	asked, answered, passed, failed := search(min(fullTrial, int((r.beaconEnd-r.beaconAt)/perBlock)/3))
	time.Sleep(5 * time.Second)
	took := answered.Sub(asked)
	cold, all := opened(asked, answered)
	from, ended := asked, answered
	blocks, trial := fullStandBlocks(passed, took, cold, before && !all)
	if trial == nil && failed == nil {
		r.event("%s: a search over %d blocks took %s and opened %d, so one over %d is to take %s", phase, passed, took.Round(time.Millisecond), cold, blocks, fullStandsFor)
		from, ended, passed, failed = search(blocks)
	}
	time.Sleep(45 * time.Second)
	if trial == nil && failed == nil {
		cold, all = opened(from, ended)
		more := ""
		if !all {
			more = " or more, since the machine has dropped openings"
		}
		r.event("%s: a search over %d blocks took %s and opened %d%s", phase, passed, ended.Sub(from).Round(time.Millisecond), cold, more)
	}
	_, until := finish()
	ledger := r.settled("6", phase, true)
	seen := r.see(began)
	question := r.question("6")
	if len(r.c.Slowed) != 0 {
		r.judgeServers("6", phase, began, until)
	}
	stood := r.judgeStill(phase, seen, ledger, from, ended)
	r.judgeKnown(phase, seen, ledger)
	other := 0.0
	for _, each := range seen.publishes {
		if each.sent.After(from) && each.sent.Before(ended) {
			other = max(other, between(each.sent, each.answered))
		}
	}
	r.report(question, phase+": longest answer to a write beside the mailbox meanwhile", other, "s")
	r.judgeRefusals(phase, "6", from, ended.Add(30*time.Second))
	r.judgeFaults("6", phase, ledger)
	r.judgeOdd("6", phase)
	r.judgeAlerts("6", phase, began)
	r.judgeLostStill(phase, seen, began, until)
	r.judgeGaps(phase, began, map[int]int{})
	if failed != nil {
		return ended, failed
	}
	return ended, fullTooShort(stood, trial)
}

// judgeStill compares how long the copies that waited when the search ended took from then on until they were
// stored, and answers for how long the mailbox had confirmed none.
func (r *fullRun) judgeStill(phase string, seen *fullSeen, ledger *fullLedger, from, ended time.Time) (stood float64) {
	question := r.question("6")
	stored := seen.stored(ledger)
	// The leader gives a copy its time before it stores it, so the writer's answers say when it stood still.
	answers := make([]time.Time, 0, len(stored))
	longest, waited := 0.0, 0
	for _, each := range stored {
		if !each.answered.IsZero() {
			answers = append(answers, each.answered)
		}
		if each.queued.Before(ended) && (each.answered.IsZero() || each.answered.After(ended)) {
			waited++
			longest = max(longest, between(ended, each.answered))
		}
	}
	slices.SortFunc(answers, time.Time.Compare)
	for i := 1; i < len(answers); i++ {
		if answers[i].After(from) && answers[i-1].Before(ended.Add(time.Second)) {
			stood = max(stood, answers[i].Sub(answers[i-1]).Seconds())
		}
	}
	r.report(question, phase+": longest time in which the mailbox confirmed no copy", stood, "s")
	if stood >= fullStandsLeast.Seconds() {
		r.atLeast(question, phase+": copies that waited when the search ended", float64(waited), 1, "copies")
	}
	r.atMost(question, phase+": time from the end of the search until every copy that waited was stored", longest, 30, "s")
	return stood
}

// partStops is the first half of part 7, the clean stop, as often as the run asks for. A server that comes back can lose
// copies where it takes a snapshot of the leader in place of the log that the leader has cut, so a round without one
// proves nothing.
func (r *fullRun) partStops() {
	r.t.Helper()
	fetched := 0
	for round := 1; fetched < r.c.Stops && round < 2*r.c.Stops; round++ {
		phase := r.label + " server stops"
		if round != 1 {
			phase = fmt.Sprintf("%s, round %d", phase, round)
		}
		if r.partStop(phase, false) {
			fetched++
		}
		if r.c.Stops != 1 {
			r.askNames(phase, round == 1)
		}
		r.rebase()
	}
	what := r.label + " server stops: rounds in which n1 had to fetch copies behind a snapshot of the leader"
	if r.c.Stops == 1 {
		r.report(r.question("7"), what, float64(fetched), "rounds")
		return
	}
	r.atLeast(r.question("7"), what, float64(fetched), float64(r.c.Stops), "rounds")
}

// partStop is part 7: the server that leads the mailbox stops while the load goes on, cleanly or by a kill,
// and comes back on its store. Where it does not in time that is a miss, and the run goes on without it.
func (r *fullRun) partStop(phase string, kill bool) (fetched bool) {
	r.t.Helper()
	if !r.comeTogether() || r.lead != 0 {
		r.noResult("%s: n1 still lacks copies since the stop before, so it is not stopped again", phase)
		return false
	}
	r.place()
	r.startPart(phase, false)
	began := time.Now()
	finish := r.beside(phase)
	defer finish()
	time.Sleep(10 * time.Second)
	back := r.stopAndReturn(phase, kill)
	time.Sleep(20 * time.Second)
	from, until := finish()
	ledger := r.settled("7", phase, true)
	seen := r.see(began)
	question := r.question("7")
	r.judgeReturn(question, phase, back)
	longest := 0.0
	stored := seen.stored(ledger)
	for _, each := range stored {
		longest = max(longest, between(each.queued, each.answered))
	}
	r.judgeKnown(phase, seen, ledger)
	r.atMost(question, phase+": longest wait of a copy to be stored", longest, 120, "s")
	r.report(question, phase+": copies whose answer never came and that the writer found stored", float64(len(seen.found)), "copies")
	comparing := r.comparing
	r.comparing = comparing || !kill
	r.judgePublishes("7", phase, seen, from, until)
	r.comparing = comparing
	r.judgeFaults("7", phase, ledger)
	// Each copy that a writer had confirmed, by its number on every server that has come back.
	leads := ledger.byNumber(ledger.last)
	for server := range 3 {
		if server == 0 && !back.holds() {
			continue
		}
		holds := ledger
		if server != r.lead {
			holds = r.ledgerOf(server)
			holds.keep(r.currentRows(), plainMember(server), false)
		}
		at := holds.byNumber(ledger.last)
		unlike := fullUnlike(at, leads)
		for _, number := range unlike[:min(len(unlike), 5)] {
			r.event("%s: at %d %s holds %+v, and %s, which leads, %+v", phase, number, plainMember(server), at[number], plainMember(r.lead), leads[number])
		}
		r.atMost(question, fmt.Sprintf("%s: of %d copies from %d on those that %s does not hold as the leader does", phase, len(leads), r.filled+1, plainMember(server)), float64(len(unlike)), 0, "copies")
		missing := 0
		for _, each := range stored {
			if found, ok := at[each.number]; !ok || found.message != each.message || int(found.session) != each.session {
				if missing++; missing <= 5 {
					r.event("%s: %s holds %+v at %d, and message %d of %s was confirmed there", phase, plainMember(server), found, each.number, each.message, r.c.name(each.session))
				}
			}
		}
		r.atMost(question, fmt.Sprintf("%s: of %d confirmed copies those that %s does not hold at their number", phase, len(stored), plainMember(server)), float64(missing), 0, "copies")
	}
	r.judgeOdd("7", phase)
	r.judgeAlerts("7", phase, began)
	r.judgeRefusals(phase, "7", from, until)
	r.judgeGaps(phase, began, map[int]int{})
	r.judgeEveryServer("7", phase, from, until, 0, 1)
	if back.holds() {
		r.leadAgain(phase)
	}
	r.place()
	return !back.at[fullSaysCaughtUp].IsZero()
}

// byNumber is the copies of the ledger up to last, by their numbers.
func (l *fullLedger) byNumber(last uint64) map[uint64]fullStored {
	at := map[uint64]fullStored{}
	for _, got := range l.got {
		for _, copied := range got {
			if copied.number <= last {
				at[copied.number] = copied
			}
		}
	}
	return at
}

// placesOf is the stored place of each session.
func (r *fullRun) placesOf() map[int]uint64 {
	r.t.Helper()
	places := map[int]uint64{}
	if err := r.eachLast(plainPosition, false, func(msg jetstream.Msg, _ uint64) error {
		session, err := r.c.index(msg.Subject()[strings.LastIndex(msg.Subject(), ".")+1:])
		if err != nil {
			return err
		}
		var mark plainMark
		if err := json.Unmarshal(msg.Data(), &mark); err != nil {
			return err
		}
		places[session] = mark.Seq
		return nil
	}); err != nil {
		r.t.Fatalf("read the places: %v", err)
	}
	return places
}

// setBack gives sessions their mail again: it puts the place of each back to where the preparation left it,
// and makes sure that it stands there.
func (r *fullRun) setBack(sessions []int) {
	r.t.Helper()
	for _, session := range sessions {
		name := r.c.name(session)
		for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
			_, revision, err := plainMarkOf(ctx, r.conns[0], name)
			if err == nil {
				_, err = plainWriteMark(ctx, r.conns[0], plainMarkMessage(name, plainMark{Seq: r.placed[session], Place: r.placed[session]}, revision))
			}
			cancel()
			if err == nil {
				break
			}
			if time.Now().After(deadline) {
				r.t.Fatalf("set the place of %s back: %v", name, err)
			}
		}
	}
	places := r.placesOf()
	for _, session := range sessions {
		if places[session] != r.placed[session] {
			r.t.Fatalf("the place of %s stands at %d after it was set back to %d", r.c.name(session), places[session], r.placed[session])
		}
	}
	r.event("the places of %d sessions that are away stand where they did before their return", len(sessions))
}

// unread is the numbers of the copies of each of sessions behind its place, up to the last one that the
// ledger was set to.
func (r *fullRun) unread(sessions []int, places map[int]uint64) map[int][]uint64 {
	unread := make(map[int][]uint64, len(sessions))
	wanted := make([]bool, r.c.sessions())
	for _, session := range sessions {
		wanted[session] = true
	}
	for number := 1; number < len(r.sessionOf); number++ {
		if session := int(r.sessionOf[number]); wanted[session] && uint64(number) > places[session] {
			unread[session] = append(unread[session], uint64(number))
		}
	}
	return unread
}

// fullMoment is one for which awaited can wait, with the table that keeps it for each session.
type fullMoment struct {
	table string
	of    func(s *fullSession) chan time.Time
}

var (
	fullHad    = fullMoment{"complete", func(s *fullSession) chan time.Time { return s.had }}
	fullCaught = fullMoment{"returns", func(s *fullSession) chan time.Time { return s.caught }}
)

// awaited waits until each of sessions, let in at let, has come to moment, and answers how long the last one took
// and how many never did. It gives up after limit, and where look is not 0 also once that has passed and less than
// a quarter of them are through.
func (r *fullRun) awaited(phase string, sessions []int, back map[int]*fullSession, moment fullMoment, let time.Time, limit, look time.Duration) (longest, own float64, late int) {
	ends := time.After(time.Until(let.Add(limit)))
	var looks <-chan time.Time
	if look != 0 {
		looks = time.After(time.Until(let.Add(look)))
	}
	over, through := false, 0
	for i, session := range sessions {
		var caught time.Time
		for waits := !over; waits; {
			select {
			case caught = <-moment.of(back[session]):
				waits = false
			case <-ends:
				over, waits = true, false
			case <-r.ctx.Done():
				over, waits = true, false
			case <-looks:
				looks = nil
				now := through
				for _, other := range sessions[i:] {
					now += len(moment.of(back[other]))
				}
				over = 4*now < len(sessions)
				waits = !over
				r.event("%s: after %s %d of %d sessions have all of their copies; it stops here: %t", phase, look, now, len(sessions), over)
			}
		}
		if caught.IsZero() {
			select {
			case caught = <-moment.of(back[session]):
			default:
			}
		}
		took := between(let, caught)
		r.currentRows().row(moment.table, phase, r.c.name(session), let, caught)
		longest = max(longest, took)
		if math.IsInf(took, 1) {
			own = took
			late++
		} else {
			own = max(own, between(back[session].returned, caught))
			through++
		}
	}
	return longest, own, late
}

// judgeUnread compares the unread copies of the session that has the fewest with what the part has each come
// back for, 40 after an hour away and 116 for those that were away for long, less a tenth. It compares also
// what of them the mailbox still holds, less a fifth: while the run goes on 5 of the 116 end on average before
// the second setting, and for some session of the 1,400 up to 15.
func (r *fullRun) judgeUnread(part, phase string, sessions []int, unread map[int][]uint64, oldest uint64) {
	question := r.question(part)
	fewest, fewestHeld, most := math.MaxInt, math.MaxInt, 0
	for _, session := range sessions {
		all := unread[session]
		held := len(all) - sort.Search(len(all), func(i int) bool { return all[i] >= oldest })
		fewest, fewestHeld, most = min(fewest, len(all)), min(fewestHeld, held), max(most, len(all))
	}
	least, leastHeld := 0.9*fullAwayUnread, 0.8*fullAwayUnread
	if part == "3" {
		least, leastHeld = float64(r.c.Outage), float64(r.c.Outage)
	}
	r.atLeast(question, phase+": fewest unread copies of one of these sessions", float64(fewest), least, "copies")
	what := phase + ": fewest of them that the mailbox still holds"
	if float64(fewestHeld) < leastHeld && !r.c.whole() {
		r.report(question, what, float64(fewestHeld), "copies")
		r.lacks(false, "%s: the mailbox is so small that a session has only %d unread copies left in it, and the part asks for %g", phase, fewestHeld, leastHeld)
	} else {
		r.atLeast(question, what, float64(fewestHeld), leastHeld, "copies")
	}
	r.report(question, phase+": most unread copies of one of these sessions", float64(most), "copies")
}

// returned lets sessions in at once while the load goes on, and judges how long it takes until each has all.
func (r *fullRun) returned(part, phase string, sessions []int, within time.Duration) {
	r.t.Helper()
	r.rebase()
	places := r.placesOf()
	question := r.question(part)
	unread := r.unread(sessions, places)
	oldest, _, err := r.bounds()
	if err != nil {
		r.t.Fatal(err)
	}
	r.judgeUnread(part, phase, sessions, unread, oldest)
	if r.c.CutOldest {
		_, last, err := r.bounds()
		if err != nil {
			r.t.Fatal(err)
		}
		hour := uint64(r.c.Present * r.c.Outage)
		cut := last - hour + hour/50
		if err := plainAPI(r.ctx, r.conns[2], "STREAM.PURGE."+plainMail, map[string]any{"seq": cut}, &struct{}{}); err != nil {
			r.t.Fatal(err)
		}
		r.event("%s: the mailbox begins with copy %d and no longer with %d", phase, cut, oldest)
	}
	r.startPart(phase, true)
	began := time.Now()
	finish := r.beside(phase)
	defer finish()
	dropping, drop := context.WithCancel(r.ctx)
	defer drop()
	go r.keepOutOfMemory(dropping)
	time.Sleep(2 * time.Second)
	let := time.Now()
	if r.even != 0 {
		r.event("%s: %d sessions begin asking evenly over %s", phase, len(sessions), r.even)
	} else {
		r.event("%s: %d sessions come back at once", phase, len(sessions))
	}
	if r.quiet != 0 {
		r.askAt = let.Add(r.quiet)
	}
	if r.even != 0 {
		r.askAt = let
	}
	if r.c.KillReader {
		go r.killReader(phase)
	}
	comes := func() {}
	if r.c.ServerLate {
		comes = r.comesLate(phase)
	}
	looks := r.looksAtConsumers(question, phase)
	back := r.letIn(sessions)
	r.askAt = time.Time{}
	defer letOut(back)
	r.event("%s: they are connected after %s, and ask %s after the first one connected", phase, time.Since(let).Round(time.Millisecond), r.quiet)
	far := 0
	if part == "3" && r.c.FarAway {
		far = fullFar
	}
	longest, own, late := r.awaited(phase, sessions[far:], back, fullCaught, let, within+5*time.Minute, r.stopAfter)
	_, _, farLate := r.awaited(phase, sessions[:far], back, fullCaught, let, within+25*time.Minute, 0)
	late += farLate
	r.event("%s: every session is through after %.1f s, but %d", phase, longest, late)
	looks()
	comes()
	if far != 0 {
		_, farHad, _ := r.awaited(phase, sessions[:far], back, fullHad, let, 0, 0)
		r.report(question, fmt.Sprintf("%s: longest time from its own return on until one of %d sessions that were away for longer had all of its copies; with %d older ones each it shows the rule and not the time that days of mail take", phase, far, fullFarCopies), farHad, "s")
	}
	had, ownHad, _ := r.awaited(phase, sessions[far:], back, fullHad, let, 0, 0)
	r.report(question, phase+": longest time until a session had all of its copies, confirmed or not", had, "s")
	r.report(question, phase+": the same from its own return on", ownHad, "s")
	if rest := time.Minute - time.Since(began); rest > 0 {
		time.Sleep(rest)
	}
	drop()
	from, until := finish()
	if late != 0 {
		// Hundreds of reads can still be under way, and each request to the mailbox waits behind them.
		letOut(back)
		r.stopReaders()
	}
	r.judgeFaults(part, phase, r.settled(part, phase, false))
	if late == 0 {
		letOut(back)
	} else {
		r.startReaders()
	}
	r.report(question, phase+": the same from the first one's return on", longest, "s")

	// What came to these sessions while they were connected counts as well, so the ledger ends here.
	r.rebase()
	seen := r.see(began)
	r.judgePublishes(part, phase, seen, from, until)
	r.judgeAppends(part, phase, seen, from, until)
	r.judgeEveryServer(part, phase, from, until, 0, 0.85)
	first, _, err := r.bounds()
	if err != nil {
		r.t.Fatal(err)
	}
	got := map[uint64]int{}
	old, read, live := 0, 0, 0
	for _, each := range seen.received {
		got[each.number]++
		switch each.how {
		case "old":
			old++
		case "read":
			read++
		default:
			live++
		}
	}
	had, never, total, ended := 0, 0, 0, map[int]int{}
	wrong := func(session int, number uint64) {
		if never++; never <= 10 {
			r.event("%s: %s had copy %d %d times", phase, r.c.name(session), number, got[number])
		}
	}
	// Each session was told up to which copy it has lost all. A later one that it never got is no ended one,
	// although the mailbox can have dropped it since.
	gone := map[int]uint64{}
	r.eachGap(began, func(session int, up uint64) { gone[session] = max(gone[session], up) })
	later := r.unread(sessions, places)
	for _, session := range sessions {
		for i, number := range later[session] {
			switch {
			case got[number] == 1:
				had++
			case got[number] == 0 && i >= len(unread[session]) && number > back[session].have:
				// It came when the session had gone again, and is unread.
			case got[number] == 0 && number < first && (gone[session] == 0 || number <= gone[session]):
				ended[session]++
				total++
			default:
				wrong(session, number)
			}
		}
	}
	r.report(question, phase+": copies that these sessions got", float64(had), "copies")
	r.report(question, fmt.Sprintf("%s: of all copies got meanwhile %d came live, %d by a replica and by the reader", phase, live, read), float64(old), "copies")
	r.atMost(question, phase+": copies that a session never got and that had not ended, or got twice", float64(never), 0, "copies")
	r.report(r.question("ended"), fmt.Sprintf("%s: copies that ended before %d of the sessions had read them", phase, len(ended)), float64(total), "copies")
	r.judgeGaps(phase, began, ended)
	r.judgeOdd(part, phase)
	r.judgeAlerts(part, phase, began)
	r.judgeRefusals(phase, part, from, until)
	r.report(question, phase+": largest resident memory of the reader of old copies", float64(r.peak(began, until, "reader"))/(1<<30), "GiB")
	r.report(question, phase+": largest resident memory of a replica", float64(r.peak(began, until, "replica"))/(1<<30), "GiB")
	r.judgeReader(question, phase, began)
	if r.c.ServerLate {
		r.judgeLargeLate(question, phase, began)
	}
	what := fmt.Sprintf("%s: time until each of %d sessions has all of its copies, from its own return on", phase, len(sessions)-far)
	if r.c.ServerLate && r.lateJudge.verdict.verdict() == "not judged" {
		r.report(question, what+" (NOT JUDGED)", own, "s")
	} else {
		r.atMost(question, what, own, within.Seconds(), "s")
	}
	r.atMost(question, phase+": sessions whose stored place lies before the last copy that they confirmed", float64(fullBehind(r.placesOf(), back)), 0, "sessions")
}

// fullBehind counts the sessions whose stored place lies before the last copy that they confirmed.
func fullBehind(places map[int]uint64, back map[int]*fullSession) (behind int) {
	for session, s := range back {
		if places[session] < s.confirmed {
			behind++
		}
	}
	return behind
}

func (r *fullRun) bounds() (first, last uint64, err error) {
	ctx, cancel := context.WithTimeout(r.ctx, 30*time.Second)
	defer cancel()
	return fullFirst(ctx, r.conns[2])
}

// judgeReader reports the blocks that the leader read for anybody, how the reader of old copies went through the mailbox, and
// what the sessions asked for meanwhile.
func (r *fullRun) judgeReader(question, phase string, from time.Time) {
	loads, _ := r.files[r.lead].loadsBetween(from, time.Now())
	reads := make([]float64, len(loads))
	times := map[string]int{}
	for i, load := range loads {
		times[load.block]++
		reads[i] = load.closed.Sub(load.opened).Seconds()
		r.currentRows().row("block-loads", plainMember(r.lead), load.block, load.first, load.opened, load.closed, "")
	}
	r.report(question, fmt.Sprintf("%s: p99 of the time that the mailbox's leader took to read each of %d blocks", phase, len(reads)), measure(slices.Clone(reads), 0, nil).P99Seconds, "s")
	r.report(question, phase+": longest of them", longestOf(reads), "s")
	again, most := 0, 0
	for _, count := range times {
		if most = max(most, count); count > 1 {
			again++
		}
	}
	r.report(question, fmt.Sprintf("%s: of %d different blocks those that it read more than once, one up to %d times", phase, len(times), most), float64(again), "blocks")
	r.reportQuestions(question, phase, from)
	var took []float64
	copies, held, ways := uint64(0), uint64(0), uint64(0)
	var first, last time.Time
	if err := fullEachRow(r.rowsDir, "stretches", func(_ string, row fullCells) {
		asked, answered := row.time("asked"), row.time("answered")
		if asked.Before(from) {
			return
		}
		if first.IsZero() {
			first = asked
		}
		last = answered
		took = append(took, answered.Sub(asked).Seconds())
		copies += row.number("copies")
		held, ways = max(held, row.number("copies_held")), max(ways, row.number("way"))
	}); err != nil {
		r.t.Fatal(err)
	}
	for _, count := range []struct{ rows, at, what, unit string }{
		{"old-gets", "asked", "copies that the reader of old copies asked the leader for one by one", "copies"},
		{"consumers", "at", "times that it had its consumer read from another number on", "times"},
		{"consumer-errors", "at", "times that its consumer brought nothing", "times"},
	} {
		all := 0
		if err := fullEachRow(r.rowsDir, count.rows, func(_ string, row fullCells) {
			if !row.time(count.at).Before(from) {
				all++
			}
		}); err != nil {
			r.t.Fatal(err)
		}
		r.report(question, phase+": "+count.what, float64(all), count.unit)
	}
	if len(took) == 0 {
		r.report(question, phase+": stretches that the reader of old copies went through", 0, "stretches")
		return
	}
	r.report(question, fmt.Sprintf("%s: stretches that the reader of old copies went through a second, %d with %d copies", phase, len(took), copies), float64(len(took))/max(last.Sub(first).Seconds(), 0.001), "a second")
	r.report(question, phase+": p99 of the time for one", measure(slices.Clone(took), 0, nil).P99Seconds, "s")
	r.report(question, phase+": most copies that the reader held at once", float64(held), "copies")
	r.report(question, phase+": ways up that the reader began", float64(ways), "ways")
}

// reportQuestions reports how often the sessions asked for copies since from, how many of these the replicas read, and what
// the sessions were told to wait for.
func (r *fullRun) reportQuestions(question, phase string, from time.Time) {
	r.t.Helper()
	seconds, reads := map[int64]int{}, uint64(0)
	waits := map[string]int{}
	first, last := time.Time{}, time.Time{}
	if err := fullEachRow(r.rowsDir, "reads", func(_ string, row fullCells) {
		asked := row.time("asked")
		if asked.Before(from) {
			return
		}
		if first.IsZero() || asked.Before(first) {
			first = asked
		}
		if asked.After(last) {
			last = asked
		}
		seconds[asked.Unix()]++
		reads += row.number("page_reads")
		if what := row.text("waits_for"); what != "" {
			waits[what]++
		}
	}); err != nil {
		r.t.Fatal(err)
	}
	all, most := 0, 0
	for _, count := range seconds {
		all, most = all+count, max(most, count)
	}
	r.report(question, fmt.Sprintf("%s: questions for copies a second, %d in all and at most %d in one second", phase, all, most), float64(all)/max(last.Sub(first).Seconds(), 1), "a second")
	r.report(question, phase+": copies that the replicas read for pages", float64(reads), "copies")
	for _, what := range slices.Sorted(maps.Keys(waits)) {
		r.report(question, fmt.Sprintf("%s: questions that were told to wait: %s", phase, what), float64(waits[what]), "questions")
	}
}

// partAway is part 4: the sessions that were away for long come back.
func (r *fullRun) partAway(sessions []int) {
	r.t.Helper()
	r.returned("4", r.label+" the long absent come back", sessions, r.c.AwayFor)
}

// partBack is part 3: every session was away for an hour, and all come back at once. The hour is stored by the
// writer as fast as it can, each session's copies in between those of all others.
func (r *fullRun) partBack() {
	r.t.Helper()
	phase := r.label + " all come back"
	letOut(r.present)
	r.present = nil
	r.setPhase(r.label + " an hour of mail")
	began := time.Now()
	if r.c.FarAway {
		var older []int
		for range fullFarCopies {
			for session := range fullFar {
				older = append(older, session)
			}
		}
		r.storeMail(older)
	}
	owed := rand.Perm(r.c.Present * r.c.Outage)
	for i := range owed {
		owed[i] %= r.c.Present
	}
	if r.c.StopEarly {
		for range 200 {
			for session := range fullStopping {
				owed = append(owed, session)
			}
		}
		rand.Shuffle(len(owed), func(i, j int) { owed[i], owed[j] = owed[j], owed[i] })
	}
	if r.c.ServerLate {
		if r.lateJudge.short {
			rest := fullLateRemainder(r.lateJudge.speeds, r.c.Near, len(owed))
			r.storeMail(owed[:len(owed)-rest])
			owed = owed[len(owed)-rest:]
			if !r.waitLargeLate(phase) {
				return
			}
			r.event("LARGE_LATE_SHORT remaining=%d speeds=%v", rest, r.lateJudge.speeds)
		}
		r.goesAway(phase)
	}
	r.storeMail(owed)
	r.event("%s: an hour of mail, %d copies, is stored after %s", phase, len(owed), time.Since(began).Round(time.Second))
	sessions := make([]int, r.c.Present)
	for i := range sessions {
		sessions[i] = i
	}
	r.returned("3", phase, sessions, 240*time.Second)
}

// storeMail has the writer store a copy for each of owed, which names a session as often as it gets one, as fast
// as it can and about in that order.
func (r *fullRun) storeMail(owed []int) {
	r.t.Helper()
	const recipients = 25
	slots := make(chan struct{}, 64)
	var sending sync.WaitGroup
	for len(owed) != 0 {
		var sessions []int
		for i := 0; i < len(owed) && len(sessions) < recipients; {
			session := owed[i]
			if slices.Contains(sessions, session) {
				i++
				continue
			}
			sessions = append(sessions, session)
			owed[i] = owed[len(owed)-1]
			owed = owed[:len(owed)-1]
		}
		slots <- struct{}{}
		sending.Go(func() {
			defer func() { <-slots }()
			r.publish("outage", time.Now(), sessions)
		})
		// The writer has to keep up, or its queue would hold all of it.
		if len(owed)%(recipients*400) < recipients {
			sending.Wait()
			r.written(10 * time.Minute)
		}
	}
	sending.Wait()
	if !r.written(20 * time.Minute) {
		r.t.Fatal("the mail is not stored")
	}
}
