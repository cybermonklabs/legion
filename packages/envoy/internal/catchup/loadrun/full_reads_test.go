//go:build catchupload

package loadrun

import (
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

const (
	// fullReadsScale is a mailbox that holds several times the newest fullNear copies.
	fullReadsScale = 0.01
	// fullReadsOne is how many sessions come with one unread copy each, as after a lost live text, while the
	// many have their ways gone back.
	fullReadsOne   = 10
	fullReadsWait  = 60 * time.Second
	fullReadsLimit = 10 * time.Minute
)

// fullReadsCase is sessions that come back at once to copies which all lie among the newest fullNear, so that the
// replicas read them and not the reader of old copies.
type fullReadsCase struct {
	name                       string
	sessions, copies, replicas int
	// late is how much later each read of a copy is answered. The sessions then have no time to keep to, and
	// new copies come meanwhile.
	late time.Duration
	// requests is the most that the return may cost the servers, where it says anything: with several replicas
	// a session can have its way gone back on each.
	requests int
}

var fullReadsCases = []fullReadsCase{
	{"one session, 1 replica", 1, 1000, 1, 0, 2200},
	{"one session", 1, 1000, 2, 0, 0},
	{"200 sessions", 200, 500, 2, 0, 0},
	{"200 sessions, 12 replicas", 200, 500, 12, 0, 0},
	{"one session, a slow server", 1, 1000, 2, 20 * time.Millisecond, 0},
	{"200 sessions, a slow server", 200, 500, 2, 20 * time.Millisecond, 0},
}

// TestFullReads asks whether sessions with several hundred unread copies get all of them, however slow the
// servers are, since what a replica has found on the way back outlives the request that asked for it.
func TestFullReads(t *testing.T) {
	c := fullConfigOf(fullReadsScale, 1, 1)
	c.Near, c.Lose = fullNear+fullReadsOne, math.MaxInt
	r := startFullRun(t, c, artifactDir(t))
	defer r.writeReport()
	r.prepareStores()
	r.openRows("start")
	r.watchLinks()
	r.startWatching()
	r.catchStops()
	r.catchWriter()
	r.begin("reads", "always", "", nil)
	for _, each := range fullReadsCases {
		r.comeForMail(each)
	}
	r.end()
	r.requireBounds()
}

func (r *fullRun) comeForMail(each fullReadsCase) {
	r.t.Helper()
	const question = "reads"
	phase := each.name
	letOut(r.present)
	r.present = nil
	r.stopReaders()
	r.c.Replicas, r.c.AnswerLate = each.replicas, each.late
	r.setPhase(phase + ": mail")

	// The new copies are the only unread ones.
	r.rebase()
	present := make([]int, r.c.Present)
	for session := range present {
		present[session] = session
		r.placed[session] = r.newest[session]
	}
	r.setBack(present)
	places := r.placesOf()
	sessions, others := present[:each.sessions], present[each.sessions:]
	var ones []int
	if each.sessions > 1 {
		ones = others[:fullReadsOne]
	}
	owed := slices.Repeat(sessions, each.copies)
	for i := 0; len(owed) < fullNear; i++ {
		owed = append(owed, others[i%len(others)])
	}
	owed = append(owed, ones...)
	rand.Shuffle(len(owed), func(i, j int) { owed[i], owed[j] = owed[j], owed[i] })
	r.storeMail(owed)
	r.rebase()
	unread := r.unread(present, places)
	for _, session := range sessions {
		if all := unread[session]; len(all) != each.copies || all[0]+r.c.Near < r.filled {
			r.t.Fatalf("%s: %s has %d unread copies from %v on, and the mailbox ends at %d", phase, r.c.name(session), len(all), all[:min(1, len(all))], r.filled)
		}
	}

	r.startReaders()
	count := r.countRequests()
	r.setPhase(phase)
	timeouts := r.timeouts.Load()
	began := time.Now()
	r.event("%s: %d sessions come back at once to %d copies each, with %d replicas", phase, len(sessions), each.copies, each.replicas)
	back := r.letIn(sessions)
	everybody := slices.Concat(sessions, ones)
	through := make(chan struct{})
	var besides sync.WaitGroup
	if each.late != 0 {
		besides.Go(func() {
			for {
				select {
				case <-through:
					return
				case <-time.After(5 * time.Second):
					r.oneEach(everybody)
				}
			}
		})
	}
	time.Sleep(time.Second)
	oneAt := time.Now()
	backOnes := r.letIn(ones)
	longest, missing := r.awaited(phase, sessions, back, fullHad, began, fullReadsLimit, 0)
	requests := count()
	one, oneMissing := r.awaited(phase+", one copy each", ones, backOnes, fullHad, oneAt, fullReadsLimit, 0)
	close(through)
	besides.Wait()
	all := began.Add(time.Duration(longest * float64(time.Second)))
	if missing == 0 {
		for range 20 {
			r.oneEach(everybody)
			time.Sleep(time.Second)
		}
	}
	if !r.written(time.Minute) {
		r.t.Errorf("%s: the writer does not come to the end of the log", phase)
	}
	settled, unsettled := r.awaited(phase, sessions, back, fullCaught, began, fullReadsLimit, 0)
	time.Sleep(3 * time.Second)
	letOut(back)
	letOut(backOnes)
	r.stopReaders()

	what := fmt.Sprintf("%s: time until each of %d sessions has its %d copies", phase, len(sessions), each.copies)
	if each.late == 0 {
		r.atMost(question, what, longest, fullReadsWait.Seconds(), "s")
	} else {
		r.report(question, what, longest, "s")
	}
	r.atMost(question, phase+": sessions that never had all", float64(missing+oneMissing), 0, "sessions")
	r.report(question, phase+": time until each of these copies was confirmed as well", settled, "s")
	r.report(question, phase+": sessions that had not confirmed all of them by then", float64(unsettled), "sessions")
	what = phase + ": requests for copies, numbers and the mailbox's state until then"
	if each.requests != 0 {
		r.atMost(question, what, float64(requests), float64(each.requests), "requests")
	} else {
		r.report(question, what, float64(requests), "requests")
	}
	r.report(question, phase+": the same a second", float64(requests)/longest, "a second")
	if len(ones) != 0 {
		r.report(question, fmt.Sprintf("%s: longest time until one of %d sessions with one unread copy had it meanwhile", phase, len(ones)), one, "s")
	}
	r.report(question, phase+": requests of sessions that got no answer in time", float64(r.timeouts.Load()-timeouts), "requests")
	r.reportWays(question, phase, began)

	r.judgeFaults(question, phase, r.ledgerOf(r.lead))
	r.rebase()
	later := r.unread(everybody, places)
	seen := r.see(began)
	got := map[uint64]int{}
	live, longestLive := 0, 0.0
	for _, copied := range seen.received {
		got[copied.number]++
		if missing == 0 && copied.stored.After(all) {
			live++
			longestLive = max(longestLive, between(copied.stored, copied.got))
		}
	}
	wrong := 0
	for _, session := range everybody {
		for _, number := range later[session] {
			if got[number] != 1 {
				if wrong++; wrong <= 10 {
					r.event("%s: %s had copy %d %d times", phase, r.c.name(session), number, got[number])
				}
			}
		}
	}
	r.atMost(question, phase+": copies that a session never got, or got twice", float64(wrong), 0, "copies")
	r.atLeast(question, phase+": live copies after that", float64(live), float64(len(sessions)), "copies")
	r.atMost(question, phase+": longest way of one of them from the mailbox to its session", longestLive, 2, "s")
	r.judgeGaps(phase, began, map[int]int{})
	r.judgeOdd(question, phase)
	r.judgeAlerts(question, phase, began)
}

// oneEach stores one new copy for each of sessions.
func (r *fullRun) oneEach(sessions []int) {
	var sending sync.WaitGroup
	for some := range slices.Chunk(sessions, 25) {
		sending.Go(func() { r.publish("message", time.Now(), some) })
	}
	sending.Wait()
}

// countRequests counts what the servers are asked for the mailbox and for fan-out's records, on a connection of
// its own, until the function that it answers is called. The receipts ask another store.
func (r *fullRun) countRequests() (count func() int64) {
	r.t.Helper()
	nc, err := natsgo.Connect(r.cluster.urls(), plainOptions("count")...)
	if err != nil {
		r.t.Fatal(err)
	}
	var requests atomic.Int64
	for _, subject := range []string{"STREAM.MSG.GET." + plainMail, "STREAM.INFO." + plainMail, "STREAM.MSG.GET." + fullFanout} {
		if _, err := nc.Subscribe("$JS.API."+subject, func(*natsgo.Msg) { requests.Add(1) }); err != nil {
			r.t.Fatal(err)
		}
	}
	if err := nc.FlushTimeout(30 * time.Second); err != nil {
		r.t.Fatal(err)
	}
	return func() int64 {
		defer nc.Close()
		return requests.Load()
	}
}

// reportWays reports how the replicas went back since from, and what the sessions had to ask again for.
func (r *fullRun) reportWays(question, phase string, from time.Time) {
	r.t.Helper()
	time.Sleep(1500 * time.Millisecond)
	ways, steps, pages := 0, uint64(0), uint64(0)
	queued, going := 0.0, 0.0
	if err := fullEachRow(r.rowsDir, "ways", func(_ string, row fullCells) {
		if row.time("queued").Before(from) {
			return
		}
		ways++
		steps += row.number("steps")
		queued = max(queued, between(row.time("queued"), row.time("began")))
		going += between(row.time("began"), row.time("ended"))
	}); err != nil {
		r.t.Fatal(err)
	}
	notYet := map[string]int{}
	if err := fullEachRow(r.rowsDir, "reads", func(_ string, row fullCells) {
		if row.time("asked").Before(from) {
			return
		}
		pages += row.number("page_reads")
		if row.text("not_yet") == "true" {
			notYet[row.text("session")]++
		}
	}); err != nil {
		r.t.Fatal(err)
	}
	most, total := 0, 0
	for count := range maps.Values(notYet) {
		most, total = max(most, count), total+count
	}
	r.report(question, phase+": times that a replica went back for a session", float64(ways), "ways")
	r.report(question, phase+": longest that one of them waited for its place", queued, "s")
	r.report(question, phase+": copies read on the ways", float64(steps), "copies")
	r.report(question, phase+": mean time of each of these reads", going/float64(max(1, steps)), "s")
	r.report(question, phase+": copies read for pages", float64(pages), "copies")
	r.report(question, fmt.Sprintf("%s: answers that said not yet to %d sessions, to one up to %d", phase, len(notYet), most), float64(total), "answers")
}
