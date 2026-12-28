//go:build catchupload

package loadrun

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// fullStill is what the part takeover did: the load began at loaded and was even again from level on, at armed the writer
// owner was still whole, at stood it stood still and at woken it went on. burst are the messages of the burst before that.
type fullStill struct {
	owner                                     string
	loaded, level, armed, stood, woken, until time.Time
	burst, waiting                            fullBurst
}

// gateLater gives every writer but owner what it keeps once it has taken over: as the one process that is left it has one
// gate for each stream, and its own distance between two groups.
func (r *fullRun) gateLater(owner *plainProcess) {
	r.t.Helper()
	if r.c.GateLater == 0 && r.c.Gates == 1 {
		return
	}
	for _, writer := range r.writers {
		if writer != owner {
			r.gate(writer, fullOrder{For: cmp.Or(r.c.GateLater, r.c.GateLeast), One: true})
		}
	}
}

// fullLookAhead is how long before the owner renews its mark the later writer looks at it. A look takes some milliseconds,
// and one that comes after the renewal has the later writer begin a whole look earlier.
const fullLookAhead = 50 * time.Millisecond

// lookBefore returns once owner renews its mark in the time before, and has the other writer look at the mark right before
// that renewal. The other writer is stopped for longer than it leaves between two looks, so the next one comes as soon as
// it goes on. The caller has to call done.
func (r *fullRun) lookBefore(owner *plainProcess, before time.Duration) (done func()) {
	r.t.Helper()
	said, err := r.tell(owner, fullOrder{Do: "say"})
	if err != nil {
		r.t.Fatal(err)
	}
	other := r.writers[slices.IndexFunc(r.writers, func(p *plainProcess) bool { return p != owner })]
	renewal := fullNextMark(said.Renewed, r.c.Renew, time.Now().Add(max(before, r.c.Lease/7+2*fullLookAhead)))
	other.signal(r.t, syscall.SIGSTOP)
	goesOn := time.AfterFunc(time.Until(renewal.Add(-fullLookAhead)), func() { _ = other.cmd.Process.Signal(syscall.SIGCONT) })
	time.Sleep(time.Until(renewal.Add(-before)))
	return func() {
		if goesOn.Stop() {
			r.wake(other)
		}
	}
}

// fullNextMark is the first renewal at the time after or later of a mark that was renewed at the time last.
func fullNextMark(last time.Time, every time.Duration, after time.Time) time.Time {
	if !last.Before(after) {
		return last
	}
	return last.Add((after.Sub(last) + every - 1) / every * every)
}

// judgeBegin says when the later writer began and what it did first, and has no result where it was to begin as late as it
// can and did not.
func (r *fullRun) judgeBegin(phase string, still fullStill) {
	r.t.Helper()
	question := r.question("5")
	age, began, owns := math.Inf(1), math.Inf(1), math.Inf(1)
	// A writer puts its rows on the disk between the row of its stand still and the stop itself.
	if err := fullEachRow(r.rowsDir, "stands", func(process string, row fullCells) {
		if process == still.owner {
			age = still.stood.Sub(row.time("marked")).Seconds()
		}
	}); err != nil {
		r.t.Fatal(err)
	}
	if err := fullEachRow(r.rowsDir, "takeovers", func(process string, row fullCells) {
		if at := row.time("at"); process != still.owner && at.After(still.stood) && row.text("step") == "owns every slice" && math.IsInf(owns, 1) {
			owns = must(strconv.ParseFloat(row.text("seconds"), 64))
			began = at.Sub(still.stood).Seconds() - owns
		}
	}); err != nil {
		r.t.Fatal(err)
	}
	r.report(question, phase+": age of the owner's mark when it stood still", age, "s")
	r.report(question, phase+": time from the stand still until another writer began to take over", began, "s")
	r.report(question, phase+": time that it then took to own every slice", owns, "s")
	look := (r.c.Lease / 7).Seconds()
	if latest := r.c.Lease.Seconds() + look; r.c.Latest && (age > look/4 || began+age < latest-look/4) {
		r.noResult("%s: the later writer was to begin %.1f s after a mark that was just renewed, and began %.2f s after one that was %.2f s old", phase, latest, began, age)
	}
}

func (r *fullRun) gate(writer *plainProcess, order fullOrder) {
	r.t.Helper()
	order.Do = "gate"
	if _, err := r.tell(writer, order); err != nil {
		r.t.Fatal(err)
	}
}

// burstFirst has one session get many copies at once. A session is served by one of the two processes that the writer
// stands for. With two gates its copies have the distance of one process anyway. A writer with one gate has the groups of
// both together, so during the burst it keeps the distance of one. The burst then has the time that it may take, so that
// nothing of it is left when the writer stands still.
func (r *fullRun) burstFirst(owner *plainProcess) fullBurst {
	r.t.Helper()
	apart := r.c.GateLater != 0 && r.c.Gates == 1
	if apart {
		r.gate(owner, fullOrder{For: r.c.GateLater})
	}
	burst := r.burst("burst", r.c.Burst, r.c.BurstFor)
	time.Sleep(fullBurstWithin)
	if apart {
		r.gate(owner, fullOrder{For: r.c.GateLeast})
	}
	return burst
}

// judgeSlowTakeover keeps two things apart: whether the servers could take the rate before the writer stood still, without
// which the times after it say nothing of the takeover, and how long the takeover and the waiting copies took.
func (r *fullRun) judgeSlowTakeover(phase string, seen *fullSeen, ledger *fullLedger, still fullStill) {
	r.t.Helper()
	question := r.question("5")
	r.event("%s: servers with a slow disk: %v, each synced write at least %s; a group of writes leaves %s to %s after the last one, for the later writer %s, and while a session has more than one copy waiting %s (0s: no difference); gates for each stream: %d, for the later writer 1; the key-value writes go every %s; a writer uses at most %d processors; the later writer begins as late as it can: %t; the owner keys go together: %t",
		phase, r.c.Slowed, r.c.Floor, r.c.GateLeast, r.c.GateMost, r.c.GateLater, r.c.GateQueued, r.c.Gates, r.c.StateEvery, r.c.WriterProcs, r.c.Latest, r.c.KeysTogether)
	r.judgeServers("5", phase, still.loaded, still.until)
	r.judgeLed(phase, plainMail, r.logLooks()[plainMail], still.loaded, still.until)
	if r.c.BurstFirst {
		r.judgeBursts(phase, seen, ledger, []fullBurst{still.burst})
		r.judgeRest(phase, ledger, still)
		r.reportSpan(phase+" during the burst", still.loaded, still.loaded.Add(r.c.BurstFor))
		r.reportRowWrites(phase+" from the burst until its time was over", still.loaded, still.level)
	}
	r.judgeBefore(phase, seen, still)

	took := math.Inf(1)
	if err := fullEachRow(r.rowsDir, "takeovers", func(process string, row fullCells) {
		if at := row.time("at"); process != still.owner && at.After(still.stood) && row.text("step") == "has the end of the mailbox" {
			took = min(took, at.Sub(still.stood).Seconds())
		}
	}); err != nil {
		r.t.Fatal(err)
	}
	r.judgeBegin(phase, still)
	r.report(question, phase+": time from the stand still until another writer had taken over", took, "s")
	r.judgeLate(phase, still.owner, ledger, still.woken)
	last := r.judgeDelivered(phase, seen, still.stood, still.waiting)
	r.report(question, fmt.Sprintf("%s: time from there until the last of the %d was in its session's hand", phase, fullBacklog), last-took, "s")
	r.reportReceipts("5", phase, seen, still.stood, still.until)
	r.reportSpan(phase+" before the stand still", still.level, still.armed)
	r.reportSpan(phase+" from the stand still on", still.stood, still.stood.Add(fullGoesOn))
	r.reportComing(phase+" from the stand still on", seen, still.stood, still.stood.Add(fullGoesOn))
}

// reportSpan reports what the writer's groups were in a time, and what they cost the followers.
func (r *fullRun) reportSpan(phase string, from, until time.Time) {
	r.t.Helper()
	if r.c.GateMost != 0 {
		r.reportGates("5", phase, from, until)
	}
	r.reportFollowers("5", phase, from, until)
	r.reportRowWrites(phase, from, until)
}

// reportRowWrites says how long the disk took for the rows of each writer in a time. A writer that stands still meanwhile
// waits for the test and not for the servers.
func (r *fullRun) reportRowWrites(phase string, from, until time.Time) {
	r.t.Helper()
	took := map[string][]float64{}
	if err := fullEachRow(r.rowsDir, "rows-written", func(process string, row fullCells) {
		if at := row.time("at"); strings.HasPrefix(process, "writer") && !at.Before(from) && at.Before(until) {
			took[process] = append(took[process], float64(row.number("took_ns"))/1e9)
		}
	}); err != nil {
		r.t.Fatal(err)
	}
	for _, process := range slices.Sorted(maps.Keys(took)) {
		sum := 0.0
		for _, each := range took[process] {
			sum += each
		}
		r.report(r.question("5"), fmt.Sprintf("%s: longest of %d writes of the rows of %s to the disk of the test", phase, len(took[process]), process), slices.Max(took[process]), "s")
		r.report(r.question("5"), fmt.Sprintf("%s: all writes of the rows of %s to the disk of the test", phase, process), sum, "s")
	}
}

// judgeRest has no result where a part of the burst was stored only once the writer stood still: the session then waited
// for more than its many copies.
func (r *fullRun) judgeRest(phase string, ledger *fullLedger, still fullStill) {
	r.t.Helper()
	late := 0
	for _, copied := range ledger.got[fullBusySession] {
		if still.burst[copied.message] && copied.at >= still.stood.UnixNano() {
			late++
		}
	}
	if late != 0 {
		r.noResult("%s: %d copies of the burst were not stored before the writer stood still", phase, late)
	}
}

// judgeLate holds that the store took no copy from the first writer once it went on. The store's own time says when it
// took one: the writer notes an answer from before the stand still only afterwards.
func (r *fullRun) judgeLate(phase, first string, ledger *fullLedger, woken time.Time) {
	r.t.Helper()
	stored := map[uint64]int64{}
	for _, copies := range ledger.got {
		for _, copied := range copies {
			stored[copied.number] = copied.at
		}
	}
	taken := 0
	if err := fullEachRow(r.rowsDir, "appends", func(process string, row fullCells) {
		if process == first && stored[row.number("number")] > woken.UnixNano() {
			taken++
		}
	}); err != nil {
		r.t.Fatal(err)
	}
	r.atMost(r.question("5"), phase+": copies that the store took from the first writer after it went on", float64(taken), 0, "copies")
}

// judgeDelivered holds each of the many copies that one session waits for to the limit, from the stand still on. The
// session gets a copy as a live text or reads it, and the first of these counts.
func (r *fullRun) judgeDelivered(phase string, seen *fullSeen, stood time.Time, waiting fullBurst) (last float64) {
	r.t.Helper()
	got := map[uint64]float64{}
	for _, each := range seen.received {
		if each.session != fullBusySession || !waiting[each.message] {
			continue
		}
		at := between(stood, each.got)
		if before, ok := got[each.message]; !ok || at < before {
			got[each.message] = at
		}
	}
	for message := range waiting {
		at, ok := got[message]
		if !ok {
			at = math.Inf(1)
		}
		last = max(last, at)
	}
	if len(waiting) != fullBacklog {
		last = math.Inf(1)
	}
	r.atMost(r.question("5"), fmt.Sprintf("%s: time from the stand still until each of the %d waiting copies of one session was in its hand, the longest", phase, fullBacklog), last, fullGoesOn.Seconds(), "s")
	return last
}

// judgeBefore says how far the servers were behind just before the writer stood still, and whether that grew. The log of
// messages may grow behind. Where the copies do, the servers cannot take the rate.
func (r *fullRun) judgeBefore(phase string, seen *fullSeen, still fullStill) {
	r.t.Helper()
	question := r.question("5")
	// In the first second the load begins.
	armed, from := still.armed, still.level.Add(time.Second)
	seconds := armed.Sub(from).Seconds()
	r.report(question, phase+": time that the load had run before the writer stood still", armed.Sub(still.loaded).Seconds(), "s")
	looks := r.logLooks()
	for _, stream := range []string{plainMail, plainMessages} {
		first, ok := fullLookAt(looks[stream], from)
		last, also := fullLookAt(looks[stream], armed)
		if !ok || !also || !last.at.After(first.at) {
			r.noResult("%s: nobody knows how far the servers were with the log of %s before the writer stood still", phase, stream)
			continue
		}
		for _, server := range []string{"n1", "n2", "n3"} {
			lacks, follows := last.behind[server]
			lacked, followed := first.behind[server]
			if !follows || !followed {
				continue
			}
			during := last.at.Sub(first.at).Seconds()
			rate := float64((last.entry-lacks)-(first.entry-lacked)) / during
			what := fmt.Sprintf("%s: before the stand still %s", phase, server)
			r.report(question, fmt.Sprintf("%s lacked of the log of %s", what, stream), float64(lacks), "entries")
			r.report(question, fmt.Sprintf("%s needed for these entries of %s at its rate", what, stream), float64(lacks)/rate, "s")
			r.report(question, fmt.Sprintf("%s fell behind with the log of %s", what, stream), (float64(lacks)-float64(lacked))/during, "entries a second")
		}
	}
	// A copy that nobody has stored yet lies in the writer's hand or is on its way.
	open := func(at time.Time) (copies float64) {
		for _, each := range seen.appends {
			if !each.queued.After(at) && each.answered.After(at) {
				copies++
			}
		}
		return copies
	}
	mean := func(end time.Time) (copies float64) {
		const looks = 20
		for i := range looks {
			copies += open(end.Add(-time.Duration(i)*100*time.Millisecond)) / looks
		}
		return copies
	}
	early, late := mean(from.Add(2*time.Second)), mean(armed)
	r.report(question, phase+": copies that no server had stored just before the stand still", late, "copies")
	r.report(question, phase+": how fast these grew", (late-early)/(seconds-2), "copies a second")
	if late-early > fullLevel {
		r.noResult("%s: THE SERVERS CANNOT TAKE THIS RATE: before the writer stood still the copies that no server had stored grew from %.0f to %.0f, so the times after it say nothing of the takeover", phase, early, late)
	}
	r.reportComing(phase+" before the stand still", seen, from, armed)
}

// reportComing reports what really came in: senders whose log is slow send less, which makes a run easier.
func (r *fullRun) reportComing(phase string, seen *fullSeen, from, until time.Time) {
	seconds := until.Sub(from).Seconds()
	in := func(at time.Time) bool { return !at.Before(from) && at.Before(until) }
	copies, messages := 0, 0
	for _, each := range seen.appends {
		if in(each.queued) {
			copies++
		}
	}
	var waits []float64
	for _, each := range seen.publishes {
		if each.kind == "state" || !in(each.answered) {
			continue
		}
		messages++
		waits = append(waits, between(each.sent, each.answered))
	}
	r.report(r.question("5"), strings.TrimSpace(phase)+": new copies that came to the writer", float64(copies)/seconds, "a second")
	r.report(r.question("5"), strings.TrimSpace(phase)+": messages that the log took", float64(messages)/seconds, "a second")
	r.reportTimes("5", phase+": a message's wait for the log's answer", waits)
}
