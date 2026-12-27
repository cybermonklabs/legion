//go:build catchupload

package loadrun

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// askedMailbox is the mailbox that -plain.streams asks for.
func askedMailbox(t *testing.T) plainMailbox {
	t.Helper()
	if *plainStreams < 1 {
		t.Fatalf("-plain.streams=%d: want 1 or more", *plainStreams)
	}
	return plainMailbox(*plainStreams)
}

// requireOneStream refuses question, which is asked of one mailbox stream alone, where -plain.streams asks
// for more.
func requireOneStream(t *testing.T, question string) {
	t.Helper()
	if askedMailbox(t) != 1 {
		t.Fatalf("-plain.streams=%d: the question %s takes one mailbox stream", *plainStreams, question)
	}
}

// TestPlainMail measures a mailbox in which a copy is unread until its own receipt deletes it, on an
// aged store: question 1, whether the store carries it, with question 2, whether a signal with a
// read is fast enough; question 3, whether a session gets its mail when a replica stops; question 4,
// whether every session comes back at once. A failed question 1 ends the run.
func TestPlainMail(t *testing.T) {
	config := plainConfig{
		aged: *plainAged, unread: *plainUnread, present: *plainPresent, away: *plainAway, replicas: *plainReplicas,
		steady: *plainSteady, busy: *plainBusy, after: *plainAfter, reference: *plainReference, passes: *plainPasses,
		copies: *plainCopies, outage: *plainOutage, copyBytes: *plainCopyBytes, messageBytes: *plainMessageBytes, messages: *plainStored, oldReceipts: *plainOldReceipts, state: 820, busyCopies: *plainBusyCopies, busyMessages: *plainBusyStored, receipt: *plainReceiptBy,
		hour: cmp.Or(*plainHour, int(*plainCopies*3600)), clears: *plainClears, ramp: plainRates(), rampTime: *plainRampTime, mail: askedMailbox(t),
	}
	if strings.Contains(*plainQuestions, "D2") {
		requireOneStream(t, "D2")
	}
	if strings.Contains(*plainQuestions, "positions") {
		requireOneStream(t, "positions")
		if *plainQuestions != "positions" {
			t.Fatalf("-plain.questions=%s: positions runs alone", *plainQuestions)
		}
		config.stored, config.agedPositions, config.oldReads = true, *plainAgedPositions, *plainOldReads
		if !explicitlySet("plain.aged") {
			config.aged = 0
		}
		if explicitlySet("plain.old-receipts") {
			t.Fatal("the question positions sends no receipt for an old copy, and takes no -plain.old-receipts")
		}
		settings := "always,2m"
		if explicitlySet("plain.sync") {
			settings = *plainSync
		}
		r := startPlainRun(t, config, artifactDir(t))
		defer r.writeAll()
		r.positionsHold(strings.Split(settings, ","))
		r.requireBounds()
		return
	}
	r := startPlainRun(t, config, artifactDir(t))
	defer r.writeAll()
	r.prepare()
	passed := true
	if *plainQuestions == "D2" {
		r.storeHour()
		for _, interval := range strings.Split(*plainSync, ",") {
			if passed = r.placeCarries(interval); passed {
				break
			}
		}
		r.requireBounds()
		if passed {
			r.writeAll()
			r.placeRates()
		}
		return
	}
	if strings.Contains(*plainQuestions, "1") {
		for _, interval := range strings.Split(*plainSync, ",") {
			if passed = r.storeCarries(interval); passed {
				break
			}
		}
	} else {
		r.begin(strings.Split(*plainSync, ",")[0])
	}
	if passed {
		if strings.Contains(*plainQuestions, "3") {
			r.replicaStops(true, 2000)
			r.replicaStops(false, 2000)
		}
		if strings.Contains(*plainQuestions, "4") {
			r.comeBack()
		}
		if strings.Contains(*plainQuestions, "away") {
			r.awayReturn("one away comes back", 1, 0)
			r.awayReturn("50 away come back", 50, time.Minute)
		}
	}
	r.requireBounds()
	if passed && strings.Contains(*plainQuestions, "rates") {
		r.writeAll()
		r.rates()
	}
}

// requireBounds fails the test for each bound that did not hold, but those in but.
func (r *plainRun) requireBounds(but ...string) {
	r.t.Helper()
	for _, check := range r.checks {
		if check.Judged && !check.Pass && !slices.ContainsFunc(but, func(want string) bool { return strings.Contains(check.What, want) }) {
			r.t.Errorf("question %s: %s: %.3f %s, bound %g", check.Question, check.What, check.Got, check.Unit, check.Limit)
		}
	}
}

// TestPlainMailSeesAFault runs every question on a small store: with a sound replica each count is
// right and each delete is quick, with one that loses a copy the count of the lost ones is not, and
// with one that is slow to delete the time of a delete is not. The three servers share one disk here,
// and a server syncs all files of a stream before it stores the next copy of it, so the time of a
// publish and of the whole way says nothing about the program and is printed alone.
func TestPlainMailSeesAFault(t *testing.T) {
	for _, row := range []struct {
		name, fault string
		fails       []string
		// may fail as well, by chance
		may []string
	}{
		{"sound", "", nil, nil},
		{"loses a copy", "lose:25", []string{"copies lost"}, []string{"unread copies missing", "whose signal was lost"}},
		{"slow to delete", "slow:20", []string{"answers to a delete"}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := startPlainRun(t, plainConfig{
				aged: 40_000, unread: 2_000, present: 300, away: 60, replicas: 8,
				steady: time.Minute, busy: 20 * time.Second, after: 20 * time.Second, reference: 20 * time.Second,
				copies: 40, outage: 26, copyBytes: 1670, messageBytes: 1670, messages: 20, oldReceipts: 1, state: 50, busyCopies: 100, busyMessages: 40, fault: row.fault, receipt: plainByPurge, small: true,
				ramp: []float64{150}, rampTime: 10 * time.Second, mail: askedMailbox(t),
			}, artifactDir(t)+"/"+strings.ReplaceAll(row.name, " ", "-"))
			defer r.writeAll()
			r.prepare()
			r.storeCarries("always")
			if row.fault == "" {
				r.config.receipt = plainByDelete
				r.storeCarries("2m")
				r.replicaStops(true, 100)
				r.replicaStops(false, 100)
				r.comeBack()
				r.awayReturn("one away comes back", 1, 0)
				r.awayReturn("10 away come back", 10, 10*time.Second)
				r.rates()
			}
			for _, want := range row.fails {
				if !slices.ContainsFunc(r.checks, func(c plainCheck) bool { return c.Judged && !c.Pass && strings.Contains(c.What, want) }) {
					t.Errorf("no bound on %q failed", want)
				}
			}
			r.requireBounds(slices.Concat([]string{"answers to a publish", "ways from the store"}, row.fails, row.may)...)
		})
	}
}

// TestPlainMailSeesAFaultInEachStream plants in each of the four streams of a small mailbox, one after
// another, what a judgement has to find: a copy that is gone with no receipt, one that is still there after
// the answer on its receipt, and a missing one of a session that is away. Each has to count once, in its
// own stream and in the sum.
func TestPlainMailSeesAFaultInEachStream(t *testing.T) {
	r := startPlainRun(t, plainConfig{
		aged: 4_000, unread: 400, present: 40, away: 60, copyBytes: 1670, receipt: plainByPurge, small: true, mail: 4,
	}, artifactDir(t)+"/each-stream")
	defer r.writeAll()
	r.setPhase("ageing")
	r.age()
	r.judgeHolding("1", "aged")
	r.requireBounds()
	mail := r.config.mail
	// in is the first n whose session lies in stream.
	in := func(stream string, session func(int) string) (n int) {
		for mail.of(session(n)) != stream {
			n++
		}
		return n
	}
	end := func(sid, id string, seq uint64) {
		ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
		defer cancel()
		if ended, err := plainEnd(ctx, r.conns[0], plainByPurge, mail.of(sid), mail.subject(sid, id), seq); err != nil || ended != 1 {
			t.Fatalf("plant the loss of %s of %s at %s: %d ended, %v", id, sid, mail.at(sid, seq), ended, err)
		}
	}
	for planted, stream := range mail.names() {
		sid := presentSession(in(stream, presentSession))
		r.writeCopy("planted", sid, time.Now(), false)
		r.writeCopy("planted", sid, time.Now(), false)
		copies := r.ledger.snapshot("planted")
		gone, kept := copies[len(copies)-2], copies[len(copies)-1]
		end(sid, gone.id, gone.seq)
		r.ledger.receiptSent(kept.id, time.Now(), false)
		r.ledger.receiptAnswered(kept.id, time.Now(), "none", 0, 1, 0, 1)
		away := in(stream, r.config.awaySession)
		end(r.config.awaySession(away), plainID(r.config.unreadPlace(away), 'u'), r.unread[away])

		label, before := "planted in "+stream, len(r.checks)
		r.judgeHolding("1", label)
		got := map[string]float64{}
		for _, check := range r.checks[before:] {
			got[check.What] = check.Got
		}
		want := func(what string, count int) {
			if found, ok := got[label+what]; !ok || found != float64(count) {
				t.Errorf("%s%s: %g, reported %t, want %d", label, what, found, ok, count)
			}
		}
		want(": copies lost, gone with no receipt of their own", planted+1)
		want(": copies still there after the answer on their receipt", planted+1)
		want(": unread copies missing of the sessions that are away", planted+1)
		want(": deleted copies of the ageing that are there", 0)
		for i, each := range mail.names() {
			count := 0
			if i <= planted {
				count = 1
			}
			want(": copies lost in "+each, count)
			want(": copies still there after their receipt in "+each, count)
			want(": unread copies missing in "+each, count)
			want(" "+each+": servers whose own count of the mailbox stream is not that of n1 a minute after the load", 0)
		}
	}
}

// TestPlainMailWithPlacesSeesAFault runs plan D2 on a small store: with a sound replica each count is
// right, and with one whose purge goes past the first unfinished copy the count of the lost ones is not.
func TestPlainMailWithPlacesSeesAFault(t *testing.T) {
	requireOneStream(t, "D2")
	for _, row := range []struct {
		name, fault string
		fails       []string
		// may fail as well: such a purge ends copies that no session has read yet, and removes more
		may []string
	}{
		{"sound", "", nil, nil},
		{"purges too far", "far:1", []string{"copies lost, gone though no purge reached them"}, []string{"no session read and confirmed", "whose signal was lost", "purges over a branch"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := startPlainRun(t, plainConfig{
				aged: 40_000, unread: 2_000, present: 300, away: 60, replicas: 8,
				steady: time.Minute, busy: 20 * time.Second, after: 20 * time.Second,
				copies: 40, outage: 26, copyBytes: 1670, messageBytes: 1670, messages: 20, oldReceipts: 1, state: 50, busyCopies: 100, busyMessages: 40, fault: row.fault, receipt: plainByPurge, small: true,
				hour: 8_000, clears: 6, ramp: []float64{150}, rampTime: 10 * time.Second, mail: 1,
			}, artifactDir(t)+"/places-"+strings.ReplaceAll(row.name, " ", "-"))
			defer r.writeAll()
			r.prepare()
			r.storeHour()
			r.placeCarries("always")
			if row.fault == "" {
				r.placeCarries("2m")
				r.placeRates()
			}
			for _, want := range row.fails {
				if !slices.ContainsFunc(r.checks, func(c plainCheck) bool { return c.Judged && !c.Pass && strings.Contains(c.What, want) }) {
					t.Errorf("no bound on %q failed", want)
				}
			}
			r.requireBounds(slices.Concat([]string{"answers to a publish", "ways from the store"}, row.fails, row.may)...)
		})
	}
}

func plainRates() []float64 {
	if *plainRampTime == 0 {
		return nil
	}
	return []float64{750, 1000, 1500}
}

func (r *plainRun) prepare() {
	r.t.Helper()
	r.startSampling()
	r.catchStops()
	r.setPhase("ageing")
	r.age()
	r.judgeHolding("1", "aged")
}

// begin restarts the servers with sync_interval interval and the replicas, and connects the sessions
// that are present.
func (r *plainRun) begin(interval string) {
	r.t.Helper()
	r.interval = interval
	r.setPhase(interval + " restart")
	r.disconnectPresent()
	r.replicasMu.Lock()
	replicas := r.replicas
	r.replicas = nil
	r.replicasMu.Unlock()
	for _, replica := range replicas {
		replica.stop(r.t)
	}
	r.restart(interval)
	r.startReplicas(r.config.replicas)
	r.connectPresent(false)
}

// plainPart is one part of a load that goes on without a break.
type plainPart struct {
	phase            string
	duration         time.Duration
	copies, messages float64
}

// measure runs parts one after another without a break, each of besides beside every part, and judges
// them once all are over.
func (r *plainRun) measure(question, way, interval string, besides []func(context.Context), parts ...plainPart) {
	r.t.Helper()
	type window struct{ from, until time.Time }
	windows := make([]window, len(parts))
	for i, part := range parts {
		ctx, stop := context.WithCancel(r.ctx)
		var running sync.WaitGroup
		for _, beside := range besides {
			running.Go(func() { beside(ctx) })
		}
		windows[i].from, windows[i].until = r.offer(r.ctx, interval+" "+part.phase, part.duration, part.copies, part.messages, r.config.state)
		stop()
		running.Wait()
	}
	r.settle()
	for i, part := range parts {
		phase, from, until := interval+" "+part.phase, windows[i].from, windows[i].until
		r.judgeTimes(question, way, phase, from, until)
		r.reportLate(question, phase, from, until)
		r.reportListings(question, phase, from, until)
		r.judgeClears(question, phase, from, until)
		r.judgeServers(question, phase, from, until, 0.7, time.Minute)
		r.reportDisks(question, phase, from, until)
		switch {
		case i != 0 || r.comparing:
		case r.config.stored:
			r.judgePositionFiles(question, phase, from, until)
		default:
			r.judgeFiles(question, phase, from, until)
		}
	}
}

// climb offers more and more copies a second, a step at a time, until the publishes or the writes of the
// receipts pass a second at p99 in some minute, and reports the last rate that held. It takes no step
// where those of the busiest minutes did already. It answers the phases that ran, once the receipts that
// the last rate left behind are done, so that they weigh on no later part. Nothing of it is judged.
func (r *plainRun) climb(question, interval, form string, besides []func(context.Context)) (phases []string) {
	r.t.Helper()
	comparing := r.comparing
	r.comparing = true
	defer func() { r.comparing = comparing }()
	what := interval + " rates" + form + ": highest rate whose publishes and whose receipts' writes stayed within 1 s at p99"
	highest := 0.0
	if ran, held := r.carried(interval+" busy"+form, r.config.busy); held {
		highest = r.config.busyCopies
	} else if ran {
		r.report(question, what, 0, "copies a second")
		return nil
	}
	for _, rate := range r.config.ramp {
		part := plainPart{fmt.Sprintf("rate %g%s", rate, form), r.config.rampTime, rate, r.config.busyMessages}
		phases = append(phases, interval+" "+part.phase)
		r.measure(question, question, interval, besides, part)
		if _, held := r.carried(phases[len(phases)-1], r.config.rampTime); !held {
			break
		}
		highest = rate
	}
	if len(phases) != 0 {
		r.settleWithin(20 * time.Minute)
		r.report(question, what, highest, "copies a second")
	}
	return phases
}

// carried reports whether phase ran, and whether its publishes and the writes of its receipts stayed
// within a second at p99 in each of its minutes.
func (r *plainRun) carried(phase string, during time.Duration) (ran, held bool) {
	var published, ended []plainTime
	var from time.Time
	for _, e := range r.ledger.snapshot(phase) {
		if from.IsZero() || e.due.Before(from) {
			from = e.due
		}
		took := math.Inf(1)
		if !e.confirmed.IsZero() {
			took = e.deleteTook.Seconds()
		}
		published, ended = append(published, plainTime{e.due, between(e.due, e.acked)}), append(ended, plainTime{e.due, took})
	}
	publish, _, _ := byMinute(published, from, from.Add(during))
	end, _, _ := byMinute(ended, from, from.Add(during))
	return len(published) != 0, len(published) != 0 && publish <= 1 && end <= 1
}

// rates raises the load past the busiest minute, first with a receipt that ends its copy and then with
// one that writes a position. It can leave the store far behind, so it runs once all is judged.
func (r *plainRun) rates() {
	r.t.Helper()
	const question = "rates"
	r.climb(question, r.interval, "", nil)
	r.position.Store(true)
	defer r.position.Store(false)
	r.sweep(r.climb(question, r.interval, " with positions", nil)...)
}

// placeCarries is plan D2 with sync_interval interval: a receipt writes the session's place, and beside
// the load a purge over the whole branch of one session after another ends what it has confirmed.
func (r *plainRun) placeCarries(interval string) bool {
	r.t.Helper()
	const question = "D2"
	failed := len(r.failed(question))
	r.places = true
	r.position.Store(true)
	r.begin(interval)
	r.event("the load waits %s for the server's passes over its files", r.config.passes)
	time.Sleep(r.config.passes)
	r.measure(question, question, interval, []func(context.Context){r.clearBranches},
		plainPart{"steady with places", r.config.steady, r.config.copies, r.config.messages},
		plainPart{"busy with places", r.config.busy, r.config.busyCopies, r.config.busyMessages},
		plainPart{"after the busiest with places", r.config.after, r.config.copies, r.config.messages})
	r.judgePlaces(question, interval+" places")
	return len(r.failed(question)) == failed
}

// placeRates is rates for plan D2.
func (r *plainRun) placeRates() {
	r.t.Helper()
	r.comparing = true
	defer func() { r.comparing = false }()
	r.climb("D2", r.interval, " with places", []func(context.Context){r.clearBranches})
	r.judgePlaces("D2", r.interval+" places after the rates")
}

// storeCarries is questions 1 and 2 with sync_interval interval, and reports whether question 1
// passed.
func (r *plainRun) storeCarries(interval string) bool {
	r.t.Helper()
	failed := len(r.failed("1"))
	r.begin(interval)
	name := func(phase string) string { return interval + " " + phase }
	r.event("the load waits %s for the server's passes over its files", r.config.passes)
	time.Sleep(r.config.passes)
	measured := func(parts ...plainPart) {
		r.measure("1", "2", interval, []func(context.Context){r.lateReceipts, r.listAll}, parts...)
	}
	from := time.Now()
	measured(
		plainPart{"steady", r.config.steady, r.config.copies, r.config.messages},
		plainPart{"busy", r.config.busy, r.config.busyCopies, r.config.busyMessages},
		plainPart{"after the busiest", r.config.after, r.config.copies, r.config.messages})
	if explicitlySet("plain.streams") || explicitlySet("plain.copies") {
		r.reportWhole("1", name("whole run"), from, name("steady"), name("busy"), name("after the busiest"))
	}
	r.judgeHolding("1", name("deletes"))
	r.readBehindAnOldCopy(name("old"))
	r.readAway(name("away"))

	r.comparing = true
	r.position.Store(true)
	measured(
		plainPart{"steady with positions", r.config.reference, r.config.copies, r.config.messages},
		plainPart{"busy with positions", r.config.busy, r.config.busyCopies, r.config.busyMessages},
		plainPart{"after the busiest with positions", r.config.after, r.config.copies, r.config.messages})
	r.sweep(name("steady with positions"), name("busy with positions"), name("after the busiest with positions"))
	r.position.Store(false)
	r.comparing = false

	r.serverStops(name("server stops"), false)
	r.judgeHolding("1", name("server stopped"))
	r.serverStops(name("server is killed"), true)
	r.judgeHolding("1", name("server killed"))
	return len(r.failed("1")) == failed
}

// readBehindAnOldCopy reads, for each session with one copy at the very start of the stream, that
// copy and one that was stored just now.
func (r *plainRun) readBehindAnOldCopy(phase string) {
	r.t.Helper()
	r.setPhase(phase)
	var took []float64
	for i := range plainOldSessions {
		sid := oldSession(i)
		r.writeCopy(phase, sid, time.Now(), false)
		began := time.Now()
		var answer plainReadAnswer
		msg, err := plainAsk(r.ctx, r.conns[0], plainRead, encodePlain(plainReadRequest{SID: sid}), time.Minute)
		if err == nil {
			err = json.Unmarshal(msg.Data, &answer)
		}
		if err != nil || answer.Error != "" || len(answer.Copies) < 2 {
			r.event("the read of %s behind an old copy answered %d copies, %q, %v", sid, len(answer.Copies), answer.Error, err)
			took = append(took, math.Inf(1))
			continue
		}
		took = append(took, time.Since(began).Seconds())
	}
	slices.Sort(took)
	r.report("1", phase+": median read of a session with one very old copy and one new one", took[len(took)/2], "s")
	r.report("1", phase+": longest read of a session with one very old copy and one new one", took[len(took)-1], "s")
}

// readAway reads every copy of some of the sessions that are away, page after page, and confirms
// none.
func (r *plainRun) readAway(phase string) {
	r.t.Helper()
	r.setPhase(phase)
	var took []float64
	copies := 0
	for i := range plainOldSessions {
		request := plainReadRequest{SID: r.config.awaySession(i)}
		began := time.Now()
		for more := true; more; {
			var answer plainReadAnswer
			msg, err := plainAsk(r.ctx, r.conns[0], plainRead, encodePlain(request), time.Minute)
			if err == nil {
				err = json.Unmarshal(msg.Data, &answer)
			}
			if err != nil || answer.Error != "" {
				r.t.Fatalf("the read of all copies of %s answered %q, %v", request.SID, answer.Error, err)
			}
			for _, read := range answer.Copies {
				request.Held = append(request.Held, read.ID)
			}
			more = answer.More
		}
		took = append(took, time.Since(began).Seconds())
		copies += len(request.Held)
	}
	slices.Sort(took)
	r.report("1", phase+": copies of a session that was away, mean", float64(copies)/plainOldSessions, "copies")
	r.report("1", phase+": median time until a session that was away has read all its copies", took[len(took)/2], "s")
	r.report("1", phase+": longest time until a session that was away has read all its copies", took[len(took)-1], "s")
}

// sweep deletes the copies of phases, whose receipts wrote a position and deleted nothing.
func (r *plainRun) sweep(phases ...string) {
	r.t.Helper()
	began := time.Now()
	r.setPhase("sweep")
	left := make(chan plainEntry)
	var wg sync.WaitGroup
	for range 256 {
		wg.Go(func() {
			for e := range left {
				for try := 0; ; try++ {
					ctx, cancel := context.WithTimeout(r.ctx, 20*time.Second)
					_, err := plainEnd(ctx, r.conns[int(e.seq)%len(r.conns)], r.config.receipt, r.config.mail.of(e.sid), r.config.mail.subject(e.sid, e.id), e.seq)
					cancel()
					if err == nil {
						r.ledger.change(e.id, func(e *plainEntry) { e.swept = true })
						break
					}
					if try == 20 {
						r.event("could not sweep %s at %s: %v", e.id, r.config.mail.at(e.sid, e.seq), err)
						break
					}
					time.Sleep(100 * time.Millisecond)
				}
			}
		})
	}
	n := 0
	for _, phase := range phases {
		for _, e := range r.ledger.snapshot(phase) {
			if e.position && e.seq != 0 {
				left <- e
				n++
			}
		}
	}
	close(left)
	wg.Wait()
	r.event("%d copies whose receipt wrote a position are deleted after %s", n, time.Since(began).Round(time.Millisecond))
}

// serverStops stops the server that leads the mailbox stream, or all of them, with kill as a crash does,
// and starts it again on its aged store while the load goes on.
func (r *plainRun) serverStops(phase string, kill bool) {
	r.t.Helper()
	ctx, stop := context.WithCancel(r.ctx)
	defer stop()
	var load sync.WaitGroup
	load.Go(func() {
		r.offer(ctx, phase, time.Hour, r.config.copies, r.config.messages, r.config.state)
	})
	time.Sleep(10 * time.Second)
	stopped, started, current := r.stopServer(kill)
	time.Sleep(20 * time.Second)
	stop()
	load.Wait()
	r.settle()
	longest := 0.0
	for _, e := range r.ledger.snapshot(phase) {
		longest = max(longest, between(e.due, e.acked))
	}
	r.atMost("1", phase+": longest wait of a publish while the leading server stops and comes back", longest, 120, "s")
	r.reportStreams("1", phase)
	r.report("1", phase+": time from the stop of the server to its start", started.Sub(stopped).Seconds(), "s")
	r.report("1", phase+": time from its start until every copy of "+r.config.mail.or("the", "every")+" stream is current", current.Sub(started).Seconds(), "s")
	r.place()
}

// replicaStops is question 3: a replica stops while sessions wait for its answers, with kill by the
// loss of its process, else frozen with its connections open.
func (r *plainRun) replicaStops(kill bool, rush int) {
	r.t.Helper()
	phase := "a replica freezes"
	if kill {
		phase = "a replica is killed"
	}
	var load sync.WaitGroup
	load.Go(func() { r.offer(r.ctx, phase, time.Minute, r.config.copies, r.config.messages, r.config.state) })
	time.Sleep(10 * time.Second)
	victim, stopped := r.stopReplica(phase, rush, kill)
	load.Wait()
	r.settle()
	if !kill {
		victim.signal(r.t, syscall.SIGCONT)
		r.event("%s goes on where it was", victim.name)
		time.Sleep(10 * time.Second)
		victim.stop(r.t)
	}
	var waits, mail, unsignalled []float64
	r.rowsMu.Lock()
	for _, w := range r.waits {
		if w.phase == phase && !w.answered.Before(stopped) {
			waits = append(waits, between(w.first, w.answered))
		}
	}
	r.rowsMu.Unlock()
	twice := 0
	for _, e := range r.ledger.snapshot(phase) {
		if e.reads > 1 {
			twice++
		}
		if e.signal == "sent" {
			mail = append(mail, between(e.stored, e.read))
		} else {
			unsignalled = append(unsignalled, between(e.stored, e.read))
		}
	}
	r.atLeast("3", phase+": reads that the stopped replica left without an answer", float64(len(waits)), 1, "reads")
	r.atMost("3", fmt.Sprintf("%s: longest wait of a session for a read, asked again elsewhere", phase), longestOf(waits), 15, "s")
	r.atMost("3", fmt.Sprintf("%s: longest wait of %d copies from their store until read", phase, len(mail)), longestOf(mail), 15, "s")
	r.atMost("3", fmt.Sprintf("%s: longest wait of %d copies whose signal was lost", phase, len(unsignalled)), longestOf(unsignalled), plainLostSignal, "s")
	r.report("3", phase+": copies that a session read twice", float64(twice), "copies")
	r.judgeHolding("3", phase)
	r.startReplicas(1)
}

func longestOf(times []float64) float64 {
	if len(times) == 0 {
		return 0
	}
	return slices.Max(times)
}

// comeBack is question 4: every session was away for an hour of mail, whose copies lie in the stream
// in the order of their arrival, and all come back at once.
func (r *plainRun) comeBack() {
	r.t.Helper()
	const outage, phase = "outage", "all come back"
	r.disconnectPresent()
	r.setPhase(outage)
	began := time.Now()
	js := must(jetstream.New(r.conns[0], jetstream.WithPublishAsyncMaxPending(1000)))
	type sent struct {
		id     string
		future jetstream.PubAckFuture
	}
	pending := make(chan sent, 1000)
	var acks sync.WaitGroup
	acks.Go(func() {
		for s := range pending {
			select {
			case ack := <-s.future.Ok():
				r.ledger.change(s.id, func(e *plainEntry) { e.acked, e.seq, e.signal = time.Now(), ack.Sequence, "none" })
			case err := <-s.future.Err():
				r.t.Errorf("store %s of the outage: %v", s.id, err)
			}
		}
	})
	copies := rand.Perm(r.config.present * r.config.outage)
	for _, n := range copies {
		entry := &plainEntry{id: plainID(r.ids.Add(1), 'c'), sid: presentSession(n % r.config.present), phase: outage, due: time.Now()}
		r.ledger.add(entry)
		future, err := js.PublishMsgAsync(r.message(entry.sid, entry.id), jetstream.WithStallWait(time.Minute))
		if err != nil {
			r.t.Fatalf("store %s of the outage: %v", entry.id, err)
		}
		pending <- sent{entry.id, future}
	}
	close(pending)
	acks.Wait()
	if r.t.Failed() {
		return
	}
	r.event("%d copies of the outage are stored after %s", len(copies), time.Since(began).Round(time.Millisecond))

	ctx, stop := context.WithCancel(r.ctx)
	defer stop()
	from := time.Now()
	var until time.Time
	var load sync.WaitGroup
	load.Go(func() {
		_, until = r.offer(ctx, phase, time.Hour, r.config.copies, r.config.messages, r.config.state)
	})
	r.connectPresent(true)
	r.report("4", phase+": time until every session is connected", time.Since(from).Seconds(), "s")
	for r.ledger.unconfirmed(outage) != 0 && time.Since(from) < 15*time.Minute {
		time.Sleep(time.Second)
	}
	if rest := time.Minute - time.Since(from); rest > 0 {
		time.Sleep(rest)
	}
	stop()
	load.Wait()
	r.settle()
	longest := 0.0
	for _, e := range r.ledger.snapshot(outage) {
		longest = max(longest, between(from, e.confirmed))
	}
	r.atMost("4", phase+": time until every session has read and confirmed its copies of the outage", longest, 300, "s")
	var publishes []plainTime
	for _, e := range r.ledger.snapshot(phase) {
		publishes = append(publishes, plainTime{e.due, between(e.due, e.acked)})
	}
	worst, slowest, count := byMinute(publishes, from, until)
	r.atMost("4", fmt.Sprintf("%s: worst minute's p99 of %d answers to a publish", phase, count), worst, 1, "s")
	r.report("4", phase+": longest of the answers to a publish", slowest, "s")
	r.reportStreams("4", phase)
	r.judgeOthers("4", phase, from, until)
	r.judgeServers("4", phase, from, until, 0.85, time.Minute)
	r.reportDisks("4", phase, from, until)
	r.judgeHolding("4", phase)
}

// awayReturn connects sessions that were away for days, one after another within over, while the load
// goes on, and reports how long each takes until it has read and confirmed every copy of its own, and
// how long a publish waits meanwhile. Nothing of it is judged.
func (r *plainRun) awayReturn(phase string, sessions int, over time.Duration) {
	r.t.Helper()
	r.comparing = true
	defer func() { r.comparing = false }()
	ctx, stop := context.WithCancel(r.ctx)
	defer stop()
	var from, until time.Time
	var load, returns sync.WaitGroup
	load.Go(func() {
		from, until = r.offer(ctx, phase, time.Hour, r.config.copies, r.config.messages, r.config.state)
	})
	time.Sleep(10 * time.Second)
	r.rowsMu.Lock()
	next := len(r.back)
	r.rowsMu.Unlock()
	for i := range sessions {
		returns.Go(func() {
			time.Sleep(over * time.Duration(i) / time.Duration(sessions))
			back := plainReturn{phase: phase, sid: r.config.awaySession(r.config.away - plainOldSessions - 1 - next - i), connected: time.Now()}
			s, err := r.connectSession(back.sid)
			if err != nil {
				r.event("%s did not connect: %v", back.sid, err)
				return
			}
			s.signal()
			select {
			case back.caught = <-s.caught:
			case <-time.After(15 * time.Minute):
			}
			s.close()
			r.rowsMu.Lock()
			r.back = append(r.back, back)
			r.rowsMu.Unlock()
		})
	}
	returns.Wait()
	time.Sleep(10 * time.Second)
	stop()
	load.Wait()
	r.settle()
	var took []float64
	r.rowsMu.Lock()
	for _, back := range r.back {
		if back.phase == phase {
			took = append(took, between(back.connected, back.caught))
		}
	}
	r.rowsMu.Unlock()
	if len(took) != sessions {
		r.t.Fatalf("%s: %d of %d sessions came back", phase, len(took), sessions)
	}
	slices.Sort(took)
	r.report("away", fmt.Sprintf("%s: median time until each of %d sessions has read and confirmed every copy", phase, len(took)), took[len(took)/2], "s")
	r.report("away", phase+": longest time until a session has read and confirmed every copy", longestOf(took), "s")
	r.judgeTimes("away", "away", phase, from, until)
	r.judgeServers("away", phase, from, until, 0.85, time.Minute)
	r.reportDisks("away", phase, from, until)
	r.judgeHolding("away", phase)
}
