//go:build catchupload

package loadrun

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

// TestFullGate has writes come to a gate of 10 to 50 ms whose store answers after a time of the case, or never.
func TestFullGate(t *testing.T) {
	const ms = time.Millisecond
	const never = time.Hour
	type group struct {
		at     time.Duration
		writes int
		latest bool
	}
	for _, row := range []struct {
		name    string
		come    []time.Duration
		answers []time.Duration
		groups  []group
	}{
		{"a write on a quiet stream goes at once", []time.Duration{0, 200 * ms}, []time.Duration{ms, ms}, []group{{0, 1, false}, {200 * ms, 1, false}}},
		{"an answer comes before the least time is over", []time.Duration{0, 2 * ms, 3 * ms}, []time.Duration{ms, ms, ms}, []group{{0, 1, false}, {10 * ms, 2, false}}},
		{"an answer comes later", []time.Duration{0, 2 * ms, 12 * ms, 29 * ms}, []time.Duration{30 * ms, ms, ms, ms}, []group{{0, 1, false}, {30 * ms, 3, false}}},
		{"an answer never comes", []time.Duration{0, 2 * ms, 20 * ms, 70 * ms}, []time.Duration{never, ms, ms, ms}, []group{{0, 1, false}, {50 * ms, 2, true}, {100 * ms, 1, true}}},
		{"one of a group has no answer", []time.Duration{0, 2 * ms, 3 * ms, 25 * ms}, []time.Duration{ms, 5 * ms, 45 * ms, ms}, []group{{0, 1, false}, {10 * ms, 2, false}, {55 * ms, 1, false}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				var got []group
				gate := &fullGate{least: 10 * ms, most: 50 * ms}
				gate.left = func(writes int, _ time.Duration, latest bool) {
					got = append(got, group{time.Since(began), writes, latest})
				}
				var writes sync.WaitGroup
				for i, come := range row.come {
					writes.Go(func() {
						time.Sleep(come)
						answered := gate.enter()
						time.Sleep(row.answers[i])
						answered()
					})
				}
				writes.Wait()
				if !slices.Equal(got, row.groups) {
					t.Errorf("the groups are %+v, want %+v", got, row.groups)
				}
			})
		})
	}
}

// TestFullGateLag has one follower need 8 ms for each entry, while the other answers after 1 ms. No write waits long
// then, so nothing but the entries that the slow one lacks can show that it falls behind.
func TestFullGateLag(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const during, entry = 4 * time.Second, 8 * time.Millisecond
		began, groups := time.Now(), 0
		gate := &fullGate{least: 10 * time.Millisecond, most: 50 * time.Millisecond, left: func(int, time.Duration, bool) { groups++ }}
		var writers sync.WaitGroup
		for range 8 {
			writers.Go(func() {
				for time.Since(began) < during {
					answered := gate.enter()
					time.Sleep(time.Millisecond)
					answered()
				}
			})
		}
		writers.Wait()
		if groups < 300 {
			t.Errorf("%d groups went in %s", groups, during)
		}
		if lacks := groups - int(during/entry); lacks > 1 {
			t.Errorf("the slow follower lacks %d of %d entries after %s", lacks, groups, during)
		}
	})
}

// TestFullGateQueued has a write wait while a session comes to have more than one waiting, and another once it has not.
func TestFullGateQueued(t *testing.T) {
	const ms = time.Millisecond
	for _, row := range []struct {
		queued time.Duration
		went   []time.Duration
	}{
		{10 * ms, []time.Duration{0, 10 * ms, 30 * ms}},
		{0, []time.Duration{0, 20 * ms, 40 * ms}},
		{30 * ms, []time.Duration{0, 20 * ms, 40 * ms}},
	} {
		synctest.Test(t, func(t *testing.T) {
			began := time.Now()
			var went []time.Duration
			gate := &fullGate{least: 20 * ms, queued: row.queued, most: 50 * ms, left: func(int, time.Duration, bool) { went = append(went, time.Since(began)) }}
			for _, come := range []time.Duration{0, 2 * ms, 22 * ms} {
				time.AfterFunc(come, func() { gate.enter()() })
			}
			time.AfterFunc(5*ms, func() { gate.queue(true) })
			time.AfterFunc(21*ms, func() { gate.queue(false) })
			time.Sleep(time.Second)
			if !slices.Equal(went, row.went) {
				t.Errorf("with %s for a queue the groups went after %v, want %v", row.queued, went, row.went)
			}
		})
	}
}

// TestFullQueue has a session get five copies at once: the last one has nothing behind it, so its group waits the whole
// time. A term that ends takes its queues with it.
func TestFullQueue(t *testing.T) {
	const least = 400 * time.Millisecond
	c := fullRulesConfig()
	c.GateLeast, c.GateQueued, c.GateMost = least, 10*time.Millisecond, 2*time.Second
	owing := newFullOwing(t, c)
	stored := func() uint64 {
		owing.term.mu.Lock()
		defer owing.term.mu.Unlock()
		return owing.target.newest.Message
	}
	owing.owe(10, 5)
	for until := time.Now().Add(10 * time.Second); stored() != 14 && time.Now().Before(until); time.Sleep(10 * time.Millisecond) {
	}
	owing.owe(20, 5)
	owing.term.stop()
	owing.term.work.Wait()
	gate := owing.w.gateOf(fullMailPrefix, 0)
	over := gate.queues
	owing.owe(30, 5)
	owing.w.rows.flush()
	var went []time.Time
	must(0, fullEachRow(owing.dir, "gates", func(_ string, row fullCells) {
		if row.text("stream") == plainMail {
			went = append(went, row.time("at"))
		}
	}))
	if len(went) < 5 {
		t.Fatalf("%d groups went, and copy %d is the last one stored", len(went), stored())
	}
	if queue, last := went[3].Sub(went[0]), went[4].Sub(went[3]); queue >= least || last < least {
		t.Errorf("four copies with others behind them went in %s, and the last one %s later", queue, last)
	}
	if over != 0 || gate.queues != 0 {
		t.Errorf("after the term the gate counts %d queues, and %d once it is owed more", over, gate.queues)
	}
}

func TestFullWave(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		var wave fullWave
		wave.wait(0)
		if took := time.Since(began); took != 0 {
			t.Errorf("without a time a write waits for %s", took)
		}
		var mu sync.Mutex
		went := map[time.Duration]time.Duration{}
		var writes sync.WaitGroup
		for _, come := range []time.Duration{0, 10, 49, 60} {
			writes.Go(func() {
				time.Sleep(come * time.Millisecond)
				wave.wait(50 * time.Millisecond)
				mu.Lock()
				went[come] = time.Since(began) / time.Millisecond
				mu.Unlock()
			})
		}
		writes.Wait()
		if want := "map[0s:50ns 10ns:50ns 49ns:50ns 60ns:110ns]"; fmt.Sprint(went) != want {
			t.Errorf("the writes went at %v, want %v", went, want)
		}
	})
}

// fullOwing is a writer's term on a real server that owes copies to one session.
type fullOwing struct {
	w      *fullWriter
	term   *fullTerm
	target *fullTarget
	dir    string
}

func newFullOwing(t *testing.T, c fullConfig) fullOwing {
	nc := fullRulesConn(t, fullRulesServer(t, true))
	fullRulesStreams(t, nc, c)
	dir := t.TempDir()
	w := fullRulesWriter(t, c, nc, dir, "writer01")
	ctx, stop := context.WithTimeout(t.Context(), 40*time.Second)
	term := &fullTerm{w: w, ctx: ctx, stop: stop, targets: make([]*fullTarget, c.sessions()), read: 9}
	fullEndsWith(t, term)
	slice := &fullSlice{floors: map[*fullTarget]uint64{}}
	target := &fullTarget{index: 3, name: c.name(3), slice: slice}
	term.targets[3], slice.members = target, []*fullTarget{target}
	return fullOwing{w, term, target, dir}
}

func (o fullOwing) owe(first, copies uint64) {
	for message := first; message < first+copies; message++ {
		o.term.owe(message, time.Now(), time.Now(), []fullRecipient{{session: o.target.index, rights: "rights"}})
	}
}

// TestFullRowFollows stores a session's copies without a pass over its slice. With a gate the row comes behind the copy
// all the same, and names the newest one. Without a gate it waits for the pass. With two gates all of it goes through the
// one of the slice, so the session gets no more copies in a time than from one process.
func TestFullRowFollows(t *testing.T) {
	const least = 100 * time.Millisecond
	for _, row := range []struct {
		name  string
		most  time.Duration
		gates int
		gate  uint64
	}{
		{"without a gate", 0, 1, 0},
		{"one gate", 5 * least, 1, 0},
		{"two gates", 5 * least, 2, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			most := row.most
			c := fullRulesConfig()
			c.GateLeast, c.GateMost, c.Gates = most/5, most, row.gates
			owing := newFullOwing(t, c)
			w, term, target := owing.w, owing.term, owing.target
			if w.gateOf(fullSubject(c.name(3), "rights"), 1) == w.gateOf(fullNumberSubject(c.name(3)), 1) {
				t.Error("a copy and a row, which go to two streams, have one gate")
			}
			owing.owe(10, 5)
			var kept fullNumber
			for until := time.Now().Add(10 * time.Second); kept.Message != 14 && time.Now().Before(until); time.Sleep(50 * time.Millisecond) {
				if _, err := fullRecordOf(term.ctx, w.nc, fullFanout, fullNumberSubject(target.name), &kept); err != nil {
					t.Fatal(err)
				}
				term.mu.Lock()
				stored := target.newest.Message == 14
				term.mu.Unlock()
				if most == 0 && stored {
					break
				}
			}
			term.stop()
			term.work.Wait()
			w.rows.flush()
			if want := map[bool]uint64{true: 14}[most != 0]; kept.Message != want {
				t.Errorf("the row names message %d, want %d", kept.Message, want)
			}
			streams := map[string]int{}
			var went []time.Time
			must(0, fullEachRow(owing.dir, "gates", func(_ string, group fullCells) {
				streams[group.text("stream")]++
				if group.number("gate") != row.gate {
					t.Errorf("a group to %s goes through gate %d, want %d", group.text("stream"), group.number("gate"), row.gate)
				}
				if group.text("stream") == plainMail {
					went = append(went, group.time("at"))
				}
			}))
			if most != 0 && (streams[plainMail] != 5 || streams[fullFanout] == 0) || most == 0 && len(streams) != 0 {
				t.Errorf("the groups of each stream are %v", streams)
			}
			// The row has the time at which it is written, which is a little after the group left.
			if len(went) != 0 && went[len(went)-1].Sub(went[0]) < time.Duration(len(went)-1)*least-least/2 {
				t.Errorf("%d copies of one session went in %s", len(went), went[len(went)-1].Sub(went[0]))
			}
		})
	}
}

// fullSaying starts three monitors that say how many processors their server uses.
func fullSaying(t *testing.T, procs int) (ports []int) {
	for range 3 {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprintf(w, `{"version":"2.15.4","gomaxprocs":%d}`, procs)
		}))
		t.Cleanup(server.Close)
		ports = append(ports, must(strconv.Atoi(must(url.Parse(server.URL)).Port())))
	}
	return ports
}

// TestFullJudgeSlow gives the judge five minutes in which n2 comes to lack 1,000 entries and is level ten seconds later.
func TestFullJudgeSlow(t *testing.T) {
	const floor = 2600 * time.Microsecond
	for _, row := range []struct {
		name    string
		read    float64
		session int
		longest float64
		syncs   int
		broken  int
		missing int
	}{
		{"all is well", 0, 5, 1.9, 2600, 0, 0},
		{"one copy waits for long in the writer's hand", 0, 5, 2.1, 2600, 0, 0},
		{"the writer reads each message late", 2, 5, 1.9, 2600, 2, 0},
		{"a copy of the session with the chain waits long", 0, fullBusySession, 9, 2600, 0, 0},
		{"the disk of n2 was not slow", 0, 5, 1.9, 1400, 0, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := fullRulesRun(t)
			r.cluster = &plainCluster{logs: t.TempDir(), monitor: fullSaying(t, r.c.ServerProcs)}
			r.c.Slowed, r.c.Floor, r.c.GateLeast, r.c.GateMost, r.c.Gates = []int{1}, floor, 10*time.Millisecond, 50*time.Millisecond, 2
			from := time.Now().Add(-10 * time.Minute)
			busyUntil, until := from.Add(2*time.Minute), from.Add(5*time.Minute)
			seen := &fullSeen{}
			add := func(session int, at, took float64) {
				message := uint64(len(seen.appends) + 1)
				queued := fullSeconds(from, at)
				logged := fullSeconds(from, at-row.read)
				seen.publishes = append(seen.publishes, fullPublished{sent: logged, answered: logged, message: message})
				seen.appends = append(seen.appends, fullAppended{session: session, message: message, queued: queued, answered: fullSeconds(from, at+took)})
			}
			for i := range 3000 {
				add(5, float64(i)/10, 0.05)
				seen.places = append(seen.places, fullPlaced{5, fullSeconds(from, float64(i)/10), float64(i+1) / 1000})
			}
			add(row.session, 100, row.longest)
			for i := range 2*5*60 + 1 {
				at := float64(i) / 2
				entry := uint64(500 * min(at, 120))
				behind := uint64(1000 * min(at, 120) / 120)
				if at > 120 {
					entry += uint64(240 * (at - 120))
					behind = uint64(max(0, 1000-100*(at-120)))
				}
				for _, stream := range fullLogs {
					r.currentRows().row("raft", fullSeconds(from, at), stream, "n2", entry, behind)
					r.currentRows().row("raft", fullSeconds(from, at), stream, "n3", entry, 0)
				}
			}
			for i := range 100 {
				for _, stream := range []string{plainMail, fullFanout} {
					r.currentRows().row("gates", fullSeconds(from, float64(i)), stream, min(1, i%4), 4, uint64(i+1)*1_000_000, i >= 97)
				}
			}
			r.currentRows().flush()
			log := fmt.Sprintf("other\nTESTER syncs 500 disk_mean_us 1400 with_wait_mean_us %d at %d\n", row.syncs, from.Add(time.Minute).UnixMilli())
			must(0, os.WriteFile(filepath.Join(r.cluster.logs, "n2.log"), []byte(log), 0o644))

			r.judgeSlow("rules", seen, from, busyUntil, until)
			r.reportReceipts(fullSlow, "rules", seen, from, until)
			if broken := r.failed(fullSlow); len(broken) != row.broken || len(r.missing) != row.missing {
				t.Errorf("%d bounds do not hold, %+v, and without a result are %q", len(broken), broken, r.missing)
			}
			longest := row.longest
			if row.session == fullBusySession {
				longest = 0.05
			}
			for what, want := range map[string][2]float64{
				"in the writer's hand until it is stored: the longest of":               {longest, longest},
				"entries of PLAIN_MAIL that n2 lacks at the end":                        {1000, 1000},
				"entries of PLAIN_MAIL that n3 lacks at the end":                        {0, 0},
				"until n2 is level with the log of PLAIN_MAIL":                          {9.5, 10},
				"until n3 is level with the log of PLAIN_MAIL":                          {0, 0},
				"the gate of PLAIN_MAIL stayed shut for the first that waited, p99":     {0.099, 0.099},
				"the gate of PLAIN_MAIL stayed shut for the first that waited, longest": {0.1, 0.1},
				"groups to PLAIN_MAIL, of 100":                                          {3, 3},
				"entries of PLAIN_MESSAGES that n2 lacks at the end":                    {1000, 1000},
				"entries of KV_plain_position that n2 lacks at the end":                 {1000, 1000},
				"a receipt's wait for its answer, p99 of 3000":                          {2.97, 2.97},
				"a receipt's wait for its answer, longest of 3000":                      {3, 3},
				"processors that n3, version 2.15.4, uses at most":                      {plainServerProcs, plainServerProcs},
				"writes in a group to PLAIN_MAIL":                                       {4, 4},
				"groups of writes to PLAIN_MAIL":                                        {100. / 300, 100. / 300},
				"groups through gate 1 of PLAIN_MAIL":                                   {25. / 300, 25. / 300},
				"groups through gate 2 of PLAIN_MAIL":                                   {75. / 300, 75. / 300},
			} {
				found := 0
				for _, check := range r.checks {
					if strings.Contains(check.What, what) {
						found++
						if check.Got < want[0]-1e-6 || check.Got > want[1]+1e-6 {
							t.Errorf("%s: %g, want %v", check.What, check.Got, want)
						}
					}
				}
				if found != 1 {
					t.Errorf("%d numbers are called %q", found, what)
				}
			}
		})
	}
}

func TestFullJudgeChain(t *testing.T) {
	for _, stored := range []int{fullBacklog, fullBacklog - 1} {
		r := fullRulesRun(t)
		ledger := newFullLedger(r.c, "log", r.newest)
		chain := fullBurst{}
		from := time.Now()
		for i := range fullBacklog {
			chain[uint64(i+1)] = true
			if i < stored {
				ledger.got[fullBusySession] = append(ledger.got[fullBusySession], fullStored{message: uint64(i + 1), at: fullSeconds(from, float64(i)/100).UnixNano()})
			}
		}
		r.judgeChain("rules", ledger, chain)
		last := r.checks[len(r.checks)-1]
		if stored == fullBacklog && (len(r.failed(fullSlow)) != 0 || last.Got < 2.189 || last.Got > 2.191) {
			t.Errorf("the chain took %+v, and %+v do not hold", last, r.failed(fullSlow))
		}
		if stored != fullBacklog && len(r.failed(fullSlow)) != 1 {
			t.Errorf("a copy is missing, and %+v do not hold", r.failed(fullSlow))
		}
	}
}

// TestFullLogLook asks three real servers how far they are with the mailbox's log while copies come one by one.
func TestFullLogLook(t *testing.T) {
	c := fullConfigOf(0.004, 1, 1)
	r := startFullRun(t, c, t.TempDir())
	r.openRows("raft")
	logs := map[string]fullLog{}
	level := func() fullLogLook {
		t.Helper()
		for until := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			look, err := r.lookAtLog(plainMail, logs)
			if err == nil && len(look.behind) == 2 && look.behind["n2"] == 0 && look.behind["n3"] == 0 {
				return look
			}
			if time.Now().After(until) {
				t.Fatalf("the servers are at %+v, %v", look, err)
			}
		}
	}
	before := level()
	const copies = 20
	for range copies {
		if _, err := r.streams[0].Publish(t.Context(), fullSubject(c.name(3), "rights"), []byte("copy")); err != nil {
			t.Fatal(err)
		}
	}
	if after := level(); after.entry < before.entry+copies {
		t.Errorf("%d copies took the log from entry %d to %d", copies, before.entry, after.entry)
	}
	back := r.leadLog()
	if look, err := r.lookAtLog(plainMessages, logs); err != nil || len(look.behind) != 2 || look.behind["n1"] != 0 {
		t.Errorf("the log of messages is at %+v, %v", look, err)
	} else if _, follows := look.behind["n1"]; follows {
		t.Errorf("n1 follows in the log of messages: %+v", look)
	}
	if back(); r.config.leaders[plainMessages] != "n2" {
		t.Errorf("after the part %s is to lead the log of messages", r.config.leaders[plainMessages])
	}
	if entries, err := r.ownEntries(plainMail); err != nil || len(entries) != 3 || min(entries["n1"], entries["n2"], entries["n3"]) < before.entry+copies {
		t.Errorf("the servers have the mailbox's log up to %v, %v, and it stood at %d before %d copies", entries, err, before.entry, copies)
	}
	r.judgeServers("5", "rules", time.Now(), time.Now())
	if len(r.missing) != 0 {
		t.Errorf("the servers have not the processors that they were given: %q", r.missing)
	}
}

func TestFullJudgeLed(t *testing.T) {
	from := time.Now()
	for _, row := range []struct {
		name    string
		at      float64
		follows string
		slowed  []int
		missing int
	}{
		{"n1 leads all the time", 60, "n3", []int{1, 2}, 0},
		{"n1 follows for a moment", 60, "n1", []int{1, 2}, 1},
		{"n1 follows and is as slow as the others", 60, "n1", []int{0, 1, 2}, 0},
		{"n1 follows before the load", -1, "n1", []int{1, 2}, 0},
		{"n1 follows after it", 301, "n1", []int{1, 2}, 0},
	} {
		r := fullRulesRun(t)
		r.c.Slowed = row.slowed
		looks := []fullLogLook{{fullSeconds(from, 1), 5, map[string]uint64{"n2": 0, "n3": 0}}, {fullSeconds(from, row.at), 9, map[string]uint64{"n2": 0, row.follows: 0}}}
		if r.judgeLed("rules", plainMail, looks, from, fullSeconds(from, 300)); len(r.missing) != row.missing {
			t.Errorf("%s: without a result are %q", row.name, r.missing)
		}
	}
}

func TestFullChangeServers(t *testing.T) {
	for _, slowed := range []int{1, 2} {
		r := fullRulesRun(t)
		r.cluster = &plainCluster{logs: t.TempDir()}
		r.c.ServerProcs, r.c.Slowed, r.c.Floor, r.c.ReadFloor, r.c.DiskOnly = 2, []int{slowed}, 3900*time.Microsecond, 5200*time.Microsecond, true
		r.changeServers()
		for server := range 3 {
			// A process that gets a name twice keeps the last value.
			has := map[string]string{}
			for _, each := range r.cluster.environment(server) {
				name, value, _ := strings.Cut(each, "=")
				has[name] = value
			}
			_, slow := has["PLAIN_SERVER_BINARY"]
			want := map[bool][3]string{true: {"3900", "5200", "1"}}[server == slowed]
			if got := [3]string{has["TESTER_SYNC_FLOOR_US"], has["TESTER_READ_US_PER_MIB"], has["TESTER_READ_DISK_ONLY"]}; has["GOMAXPROCS"] != "2" || slow != (server == slowed) || got != want {
				t.Errorf("with %s slow %s starts with %v", plainMember(slowed), plainMember(server), has)
			}
		}
	}
}

// TestFullOrderGate gives a writer with two gates another distance, which leaves it both, and then the order for the one
// that takes over.
func TestFullOrderGate(t *testing.T) {
	w := &fullWriter{c: fullConfig{Gates: 2}}
	w.openGates()
	for i, one := range []bool{false, true} {
		least := time.Duration(i+1) * 10 * time.Millisecond
		if said := w.order(encodePlain(fullOrder{Do: "gate", For: least, One: one})); said.Error != "" {
			t.Error(said.Error)
		}
		for _, subject := range []string{fullSubject("present000001", "rights"), fullNumberSubject("present000001")} {
			even, odd := w.gateOf(subject, 0), w.gateOf(subject, 1)
			if even.least != least || odd.least != least {
				t.Errorf("after the order the gates of %s wait for %s and %s, want %s", subject, even.least, odd.least, least)
			}
			if (even == odd) != one || w.gateOf(subject, 2) != even {
				t.Errorf("with one gate %t the slices 0 and 1 share the gate of %s: %t, and 0 and 2: %t", one, subject, even == odd, w.gateOf(subject, 2) == even)
			}
		}
	}
}

// TestFullGateLater has two writers note the orders that they get before the first one stands still.
func TestFullGateLater(t *testing.T) {
	for _, row := range []struct {
		gates int
		later time.Duration
		want  string
	}{
		{1, 0, "[]"},
		{1, 20 * time.Millisecond, "[writer02 20ms true]"},
		{2, 0, "[writer02 10ms true]"},
		{2, 20 * time.Millisecond, "[writer02 20ms true]"},
	} {
		r := fullRulesRun(t)
		nc := fullRulesConn(t, fullRulesServer(t, false))
		r.conns = []*natsgo.Conn{nil, nil, nc}
		r.c.GateLeast, r.c.GateLater, r.c.Gates = 10*time.Millisecond, row.later, row.gates
		r.writers = []*plainProcess{{name: "writer01"}, {name: "writer02"}}
		orders := make(chan string, len(r.writers))
		must(nc.Subscribe(fullControl+"*", func(msg *natsgo.Msg) {
			var order fullOrder
			must(0, json.Unmarshal(msg.Data, &order))
			orders <- fmt.Sprint(strings.TrimPrefix(msg.Subject, fullControl), " ", order.For, " ", order.One)
			_ = msg.Respond(encodePlain(fullStanding{}))
		}))
		r.gateLater(r.writers[0])
		got := []string{}
		for range len(orders) {
			got = append(got, <-orders)
		}
		if fmt.Sprint(got) != row.want {
			t.Errorf("with %d gates and %s for the later writer the orders are %v, want %s", row.gates, row.later, got, row.want)
		}
	}
}

func TestFullJudgeDelivered(t *testing.T) {
	for _, row := range []struct {
		name string
		// last is when the session has the last of the many, and again when it gets that one a second time.
		last, again float64
		copies      int
		broken      int
	}{
		{"all within the limit", 14.9, 0, fullBacklog, 0},
		{"the last one too late", 15.1, 0, fullBacklog, 1},
		{"the last one comes twice, and the first time counts", 14.9, 40, fullBacklog, 0},
		{"one never comes", 14.9, 0, fullBacklog - 1, 1},
	} {
		r := fullRulesRun(t)
		stood := time.Now()
		seen, waiting := &fullSeen{}, fullBurst{}
		get := func(session int, message uint64, at float64) {
			seen.received = append(seen.received, fullReceived{session: session, message: message, got: fullSeconds(stood, at)})
		}
		for i := range fullBacklog {
			message := uint64(i + 1)
			waiting[message] = true
			if i >= fullBacklog-row.copies {
				get(fullBusySession, message, row.last-float64(fullBacklog-1-i)/100)
			}
			// Another session has a copy of the same message much later.
			get(5, message, 60)
		}
		if row.again != 0 {
			get(fullBusySession, fullBacklog, row.again)
		}
		if last := r.judgeDelivered("rules", seen, stood, waiting); len(r.failed("5")) != row.broken || row.broken == 0 && last != row.last {
			t.Errorf("%s: the last one after %g s, and %+v do not hold", row.name, last, r.failed("5"))
		}
	}
}

// TestFullJudgeLate has the first writer note an answer after it went on. Only the store's time says whether it is a late one.
func TestFullJudgeLate(t *testing.T) {
	for _, row := range []struct {
		name   string
		writer string
		at     float64
		broken int
	}{
		{"stored before the stand still and noted after it", "writer01", -20, 0},
		{"stored after the first writer went on", "writer01", 1, 1},
		{"stored then by the other writer", "writer02", 1, 0},
	} {
		r := fullRulesRun(t)
		woken := time.Now()
		ledger := newFullLedger(r.c, "log", r.newest)
		ledger.got[3] = []fullStored{{number: 7, message: 70, at: fullSeconds(woken, row.at).UnixNano()}}
		rows := newFullRows(r.rowsDir, row.writer)
		rows.row("appends", r.c.name(3), 70, 7, 0, fullSeconds(woken, -21), fullSeconds(woken, -21), fullSeconds(woken, 2), 1)
		rows.close()
		if r.judgeLate("rules", "writer01", ledger, woken); len(r.failed("5")) != row.broken {
			t.Errorf("%s: %+v do not hold", row.name, r.failed("5"))
		}
	}
}

// TestFullJudgeBefore loads the servers for ten seconds. The log of messages falls behind by 14 entries a second in every
// case, which is no overload of the copies.
func TestFullJudgeBefore(t *testing.T) {
	for _, row := range []struct {
		name string
		// slower is by how much a copy waits longer for each second that the load has run.
		slower  float64
		missing int
	}{
		{"the copies keep up", 0, 0},
		{"the copies fall behind", 0.06, 1},
	} {
		r := fullRulesRun(t)
		loaded := time.Now()
		seen := &fullSeen{}
		for i := range 2400 {
			at := float64(i) / 240
			seen.appends = append(seen.appends, fullAppended{queued: fullSeconds(loaded, at), answered: fullSeconds(loaded, at+0.05+row.slower*at)})
			seen.publishes = append(seen.publishes, fullPublished{kind: "message", sent: fullSeconds(loaded, at), answered: fullSeconds(loaded, at+0.01)},
				fullPublished{kind: "state", sent: fullSeconds(loaded, at), answered: fullSeconds(loaded, at+3)})
		}
		for i := range 21 {
			at := float64(i) / 2
			r.currentRows().row("raft", fullSeconds(loaded, at), plainMail, "n2", uint64(240*at), 3)
			r.currentRows().row("raft", fullSeconds(loaded, at), plainMessages, "n3", uint64(270*at), uint64(14*at))
		}
		r.currentRows().flush()
		r.judgeBefore("rules", seen, fullStill{loaded: fullSeconds(loaded, -25), level: loaded, armed: fullSeconds(loaded, 10)})
		if len(r.missing) != row.missing || len(r.failed("5")) != 0 {
			t.Errorf("%s: without a result are %q, and %+v do not hold", row.name, r.missing, r.failed("5"))
		}
		for what, want := range map[string][2]float64{
			"that the load had run":                                {35, 35},
			"n3 lacked of the log of PLAIN_MESSAGES":               {140, 140},
			"n3 needed for these entries of PLAIN_MESSAGES":        {0.54, 0.55},
			"n3 fell behind with the log of PLAIN_MESSAGES":        {14, 14},
			"n2 fell behind with the log of PLAIN_MAIL":            {0, 0},
			"before the stand still: new copies that came":         {239, 241},
			"before the stand still: messages that the log took":   {239, 241},
			"before the stand still: a message's wait for the log": {0.0099, 0.0101},
		} {
			found := 0
			for _, check := range r.checks {
				if strings.Contains(check.What, what) {
					found++
					if check.Got < want[0]-1e-6 || check.Got > want[1]+1e-6 {
						t.Errorf("%s: %s: %g, want %v", row.name, check.What, check.Got, want)
					}
				}
			}
			if found == 0 {
				t.Errorf("%s: no number is called %q", row.name, what)
			}
		}
	}
}

func TestFullJudgeRest(t *testing.T) {
	stood := time.Now()
	for _, row := range []struct {
		name    string
		session int
		message uint64
		at      float64
		missing int
	}{
		{"all is stored before", fullBusySession, 3, -1, 0},
		{"one is stored later", fullBusySession, 3, 1, 1},
		{"another copy of the session is stored later", fullBusySession, 9, 1, 0},
	} {
		r := fullRulesRun(t)
		ledger := newFullLedger(r.c, "log", r.newest)
		ledger.got[row.session] = []fullStored{{message: 2, at: fullSeconds(stood, -2).UnixNano()}, {message: row.message, at: fullSeconds(stood, row.at).UnixNano()}}
		r.judgeRest("rules", ledger, fullStill{stood: stood, burst: fullBurst{2: true, 3: true}})
		if len(r.missing) != row.missing {
			t.Errorf("%s: without a result are %q", row.name, r.missing)
		}
	}
}

// TestFullReportFollowers has n2 make a thousand synced writes of 3.9 ms in the ten seconds that count.
func TestFullReportFollowers(t *testing.T) {
	r := fullRulesRun(t)
	r.cluster = &plainCluster{logs: t.TempDir()}
	r.c.Slowed = []int{1}
	from := time.Now()
	log := ""
	for _, at := range []float64{-1, 3, 7, 11} {
		log += fmt.Sprintf("TESTER syncs 500 disk_mean_us 1400 with_wait_mean_us 3900 at %d\n", fullSeconds(from, at).UnixMilli())
		r.currentRows().row("raft", fullSeconds(from, at), plainMail, "n2", 100, uint64(20-at))
		r.currentRows().row("raft", fullSeconds(from, at), plainMessages, "n2", 100, 90)
	}
	r.currentRows().flush()
	must(0, os.WriteFile(filepath.Join(r.cluster.logs, "n2.log"), []byte(log), 0o644))
	r.reportFollowers("5", "rules", from, fullSeconds(from, 10))
	var got []float64
	for _, check := range r.checks {
		got = append(got, math.Round(check.Got*1000)/1000)
	}
	if want := []float64{0.39, 17}; !slices.Equal(got, want) {
		t.Errorf("the numbers are %v, want %v: %+v", got, want, r.checks)
	}
}

func TestFullReportLogged(t *testing.T) {
	r := fullRulesRun(t)
	from := time.Now()
	seen := &fullSeen{}
	for _, each := range []struct {
		kind     string
		at, took float64
	}{{"message", -1, 50}, {"message", 1, 0.5}, {"message", 5, 1}, {"message", 9, 20}, {"state", 5, 60}, {"message", 11, 70}} {
		seen.publishes = append(seen.publishes, fullPublished{kind: each.kind, sent: fullSeconds(from, each.at), answered: fullSeconds(from, each.at+each.took)})
	}
	r.reportLogged("rules", seen, from, fullSeconds(from, 10))
	var got []float64
	for _, check := range r.checks {
		got = append(got, math.Round(check.Got*1000)/1000)
	}
	if want := []float64{1, 20, 20}; !slices.Equal(got, want) {
		t.Errorf("the median, the p99 and the longest are %v, want %v", got, want)
	}
}

func TestFullReportLed(t *testing.T) {
	r := fullRulesRun(t)
	from := time.Now()
	var looks []fullLogLook
	for _, each := range []struct {
		at      float64
		follows string
	}{{-1, "n1"}, {1, "n2"}, {2, "n1"}, {3, "n1"}, {4, "n2"}, {11, "n1"}} {
		looks = append(looks, fullLogLook{fullSeconds(from, each.at), 9, map[string]uint64{each.follows: 0, "n3": 0}})
	}
	r.reportLed("rules", looks, from, fullSeconds(from, 10))
	if last := r.checks[len(r.checks)-1]; last.Got != 2 || !strings.Contains(last.What, "of 4,") || len(r.missing) != 0 {
		t.Errorf("n1 followed in 2 of 4 looks, and the report says %+v; without a result are %q", last, r.missing)
	}
}
