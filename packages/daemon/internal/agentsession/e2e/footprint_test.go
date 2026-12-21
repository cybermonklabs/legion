package e2e

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"math"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The footprint targets of c-footprint. A reading above a target is reported, and fails no test;
// the tests fail on growth, the fault each control builds.
const (
	driverIdleTarget    = 64 << 20
	driverPerTurnTarget = 4 << 20
	executorIdleTarget  = 32 << 20
	stepP99Target       = 20 * time.Millisecond
)

// settleWindow is how long a reading of idle memory watches for its least value: over the Go
// runtime's two-minute forced collection, after which freed memory goes back to the kernel.
const settleWindow = 130 * time.Second

// TestDriverMemory (c-footprint): one driver serves 1,000 sessions, each left idle after a turn
// that leaves 64 KiB of tool output in its log, then 8 turns at once held on a tool and 8 held in
// a model call, then sessions with 20, 50 and 200 MiB of history behind the same checkpoint. It
// reports each reading against its target, and the bytes the driver reads from Postgres to resume
// each history.
//
// It fails when the idle driver's memory grows with the sessions it served (control: a driver
// that keeps a session's history after its turn), or when the bytes a resume reads grow with the
// history (control: a driver that reads the whole log at each step).
func TestDriverMemory(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		r.startAll()
		driver := r.proc(r.driverRole())

		r.idleSessions(50)
		at50 := r.idleMemory(driver, settleWindow)
		r.idleSessions(950)
		at1000 := r.idleMemory(driver, settleWindow)
		t.Logf("%s: the idle driver holds %s anonymous after 50 sessions and %s after 1,000 (target %s)", m, mib(at50), mib(at1000), mib(driverIdleTarget))
		if at1000 > driverIdleTarget {
			t.Logf("REPORT: over target: the idle driver holds %s, above %s", mib(at1000), mib(driverIdleTarget))
		}
		if grew := at1000 - at50; grew > 16<<20 {
			t.Errorf("the idle driver's memory grew by %s over 950 sessions it served and left; an idle session must cost it nothing", mib(grew))
		}

		for _, hold := range busyHolds {
			busy := r.busyMemory(driver, 8, hold)
			perTurn := (busy - at1000) / 8
			t.Logf("%s: with 8 turns held %s the driver held %s, %s a turn over its idle %s (target %s)", m, hold.name, mib(busy), mib(perTurn), mib(at1000), mib(driverPerTurnTarget))
			if perTurn > driverPerTurnTarget {
				t.Logf("REPORT: over target: a turn held %s costs the driver %s, above %s", hold.name, mib(perTurn), mib(driverPerTurnTarget))
			}
		}
		if m == apart {
			exec := r.idleMemory(r.proc("executor"), 30*time.Second)
			t.Logf("%s: the idle executor holds %s anonymous (target %s)", m, mib(exec), mib(executorIdleTarget))
			if exec > executorIdleTarget {
				t.Logf("REPORT: over target: the idle executor holds %s, above %s", mib(exec), mib(executorIdleTarget))
			}
		}

		c := r.dial()
		read := map[int]int64{}
		history := map[int]int64{}
		for _, size := range []int{20, 50, 200} {
			sid, bytes := r.fixture(size)
			history[size] = bytes
			if loaded := c.load(t, sid, r.workDir); !loaded.FromCheckpoint {
				t.Fatalf("session/load of the %d MiB history did not start from its checkpoint: %+v", size, loaded)
			}
			before := r.dbRead.Load()
			end := c.prompt(sid, "e2e-resume: answer at once.", "").wait(t, 5*time.Minute)
			read[size] = r.dbRead.Load() - before
			if end.Code != string(event.CodeDone) {
				t.Fatalf("the turn on the %d MiB history ended %s", size, end.Code)
			}
			after := r.idleMemory(driver, 10*time.Second)
			t.Logf("%s: a turn on %s of history read %s from Postgres; the idle driver then holds %s", m, mib(bytes), mib(read[size]), mib(after))
		}
		if read[200] > 2*read[20]+1<<20 || read[200]*20 > history[200] {
			t.Errorf("resuming 200 MiB of history read %s, against %s for 20 MiB: the bytes a resume reads must not grow with the history", mib(read[200]), mib(read[20]))
		}
	})
}

// TestStepOverhead (c-footprint), in each mode, the modes one after the other so neither's timing
// carries the other's load: 1,000 model steps of one turn against a mock model that answers at
// once, each step calling a tool that ends at once, then 50 steps on a session with 200 MiB of
// history. It reports the harness's time between the end of one model answer and the next model
// request at p50 and p99, its parts, and the bytes the driver reads from Postgres per step.
//
// It fails when a step on the long history reads more than one on a new session, or when the
// driver's own part of a step costs more there (control: a driver that reads the whole log at
// each step).
func TestStepOverhead(t *testing.T) {
	for _, m := range modes {
		t.Run(string(m), func(t *testing.T) {
			r := newRig(t, m)
			r.startAll()
			c := r.dial()
			fresh := r.steps(c, r.session(c), "e2e-steps", "steps", 1000)
			t.Logf("%s: 1,000 steps on a new session: %s", m, fresh)
			long, _ := r.fixture(200)
			if loaded := c.load(t, long, r.workDir); !loaded.FromCheckpoint {
				t.Fatalf("session/load of the 200 MiB history did not start from its checkpoint: %+v", loaded)
			}
			deep := r.steps(c, long, "e2e-short-steps", "short-steps", 50)
			t.Logf("%s: 50 steps on 200 MiB of history: %s", m, deep)
			if fresh.p99 > stepP99Target {
				t.Logf("REPORT: over target: %s: p99 step overhead %s, above %s", m, fresh.p99, stepP99Target)
			}
			if deep.bytesPerStep > 2*fresh.bytesPerStep+64<<10 {
				t.Errorf("a step on 200 MiB of history read %d bytes, against %d on a new session: a step must read no more as the history grows", deep.bytesPerStep, fresh.bytesPerStep)
			}
			if deep.driverP50 > 2*fresh.driverP50+10*time.Millisecond {
				t.Errorf("the driver's part of a step on 200 MiB of history took %s at p50, against %s on a new session: a step must cost no more as the history grows", deep.driverP50, fresh.driverP50)
			}
		})
	}
}

// stepStats are the readings of a turn's steps. A step's overhead is from the end of one model
// answer to the next request; of it, start is tool_planned to tool_started (toolwrap's start and
// the fenced write), run is tool_started to tool_result (toolwrap's release, the record, the
// executor's follow and the result write; the tool itself takes about a millisecond), and driver
// is tool_result to the next request (the driver reading the result and building the request).
type stepStats struct {
	steps                       int
	p50, p99                    time.Duration
	startP50, runP50, driverP50 time.Duration
	bytesPerStep                int64
}

func (s stepStats) String() string {
	return fmt.Sprintf("%d steps, overhead p50 %s p99 %s (target p99 %s); of a step at p50: the tool's start %s, its run as the executor reports it %s, the driver's part %s; %d bytes read from Postgres a step",
		s.steps, s.p50, s.p99, stepP99Target, s.startP50, s.runP50, s.driverP50, s.bytesPerStep)
}

// steps runs prompt's turn on sid, whose model steps the mock model's rule answers, one tool call
// a step but the last, and measures each step as stepStats says, from the turn's own events. The
// log's times are the database's clock_timestamp() and the mock's its time.Now(), on one host.
func (r *rig) steps(c *client, sid uuid.UUID, prompt, rule string, want int) stepStats {
	t := r.t
	t.Helper()
	before := r.dbRead.Load()
	end := c.prompt(sid, prompt+": step until the scenario ends.", "").wait(t, time.Hour)
	read := r.dbRead.Load() - before
	if end.Code != string(event.CodeDone) {
		t.Fatalf("the steps' turn ended %s", end.Code)
	}
	reqs := r.model.forRule(t, rule)
	if len(reqs) != want {
		t.Fatalf("the model got %d requests of %s, want %d", len(reqs), rule, want)
	}
	slices.SortFunc(reqs, func(a, b modelRequest) int { return a.Step - b.Step })
	evs, err := r.log.Range(r.ctx, sid, end.InputSeq, math.MaxInt64)
	if err != nil {
		t.Fatal(err)
	}
	planned, started := map[string]time.Time{}, map[string]time.Time{}
	for _, ev := range ofKind(evs, event.KindToolPlanned) {
		planned[decode[event.ToolPlanned](t, ev).CallID] = ev.At
	}
	var start, run, driver []time.Duration
	for _, ev := range ofKind(evs, event.KindToolStarted) {
		call := decode[event.ToolStarted](t, ev).CallID
		started[call] = ev.At
		if at, ok := planned[call]; ok {
			start = append(start, ev.At.Sub(at))
		}
	}
	results := ofKind(evs, event.KindToolResult)
	if len(results) != want-1 {
		t.Fatalf("the turn holds %d tool results, want one for each of its %d steps but the last", len(results), want)
	}
	for k, ev := range results {
		if at, ok := started[decode[event.ToolResult](t, ev).CallID]; ok {
			run = append(run, ev.At.Sub(at))
		}
		driver = append(driver, reqs[k+1].Received.Sub(ev.At))
	}
	var gaps []time.Duration
	for i := range len(reqs) - 1 {
		gaps = append(gaps, reqs[i+1].Received.Sub(reqs[i].Answered))
	}
	return stepStats{
		steps: len(reqs), p50: percentile(gaps, 50), p99: percentile(gaps, 99),
		startP50: percentile(start, 50), runP50: percentile(run, 50), driverP50: percentile(driver, 50),
		bytesPerStep: read / int64(len(reqs)),
	}
}

func percentile(ds []time.Duration, p int) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	sorted := slices.Clone(ds)
	slices.Sort(sorted)
	return sorted[min(len(sorted)-1, len(sorted)*p/100)]
}

func mib(n int64) string { return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20)) }

// idleSessions opens n sessions, 8 at a time, and runs one e2e-idle turn in each, each on a
// connection of its own that closes after its turn.
func (r *rig) idleSessions(n int) {
	t := r.t
	t.Helper()
	jobs := make(chan struct{})
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range jobs {
				if err := r.quickTurn("e2e-idle: print 64 KiB."); err != nil {
					errs <- err
				}
			}
		}()
	}
	for range n {
		jobs <- struct{}{}
	}
	close(jobs)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("an idle session's turn: %v", err)
	}
}

// quickTurn opens a session on a connection of its own, runs a turn of text, and closes.
func (r *rig) quickTurn(text string) error {
	ctx, cancel := context.WithTimeout(r.ctx, 2*time.Minute)
	defer cancel()
	c, err := r.connect(ctx)
	if err != nil {
		return err
	}
	defer c.close()
	sid, err := c.open(r.workDir)
	if err != nil {
		return err
	}
	end, err := c.prompt(sid, text, "").end(2 * time.Minute)
	if err != nil {
		return err
	}
	if end.Code != string(event.CodeDone) {
		return fmt.Errorf("the turn of %s ended %+v", sid, end)
	}
	return nil
}

// idleMemory waits until no session's lease is held, then reads p's anonymous memory once a second
// for window and answers the least reading, since the Go runtime hands freed memory back to the
// kernel in the background.
func (r *rig) idleMemory(p *proc, window time.Duration) int64 {
	r.t.Helper()
	testwait.Eventually(r.t, "every lease to be released", func() bool { return r.heldLeases() == 0 })
	least := anonMemory(r.t, p.pid())
	for end := time.Now().Add(window); time.Now().Before(end); {
		time.Sleep(time.Second)
		least = min(least, anonMemory(r.t, p.pid()))
	}
	return least
}

// A turn is busy one of two ways: held on a tool (the scenario's bash call sleeps 8 s), or held in
// a model call (the mock model holds its answer 10 s).
type busyHold struct {
	name, prompt string
	// held reports whether sid's turn is in its hold, from sid's log.
	held func(r *rig, sid uuid.UUID) bool
}

var busyHolds = []busyHold{
	{"on a tool", "e2e-busy: hold a tool for seconds.", func(r *rig, sid uuid.UUID) bool {
		evs := r.events(sid)
		return len(ofKind(evs, event.KindToolStarted)) == 1 && len(ofKind(evs, event.KindToolResult)) == 0
	}},
	{"in a model call", "e2e-busy-model: hold the model's answer for seconds.", func(r *rig, sid uuid.UUID) bool {
		evs := r.events(sid)
		return len(ofKind(evs, event.KindTurnStarted)) == 1 && len(ofKind(evs, event.KindModelReply)) == 0
	}},
}

// busyMemory starts n turns at once, each held the way hold says, reads the driver's anonymous
// memory while every one of them is in its hold (the most of five readings over two seconds),
// checks they all still were once the readings end, and waits for the turns to end.
func (r *rig) busyMemory(p *proc, n int, hold busyHold) int64 {
	t := r.t
	t.Helper()
	c := r.dial()
	var sids []uuid.UUID
	var turns []*pending
	for range n {
		sid := r.session(c)
		sids = append(sids, sid)
		turns = append(turns, c.prompt(sid, hold.prompt, ""))
	}
	for _, sid := range sids {
		testwait.Eventually(t, "a busy turn to be held "+hold.name, func() bool { return hold.held(r, sid) })
	}
	var most int64
	for range 5 {
		most = max(most, anonMemory(t, p.pid()))
		time.Sleep(500 * time.Millisecond)
	}
	for _, sid := range sids {
		if !hold.held(r, sid) {
			t.Fatalf("the turn of %s left its hold %s before the readings ended: they did not read %d turns held at once", sid, hold.name, n)
		}
	}
	for _, turn := range turns {
		turn.wait(t, 2*time.Minute)
	}
	return most
}

// fixture writes a session with size MiB of history with the historyfixture command, and answers
// its id and the bytes of history it wrote.
func (r *rig) fixture(size int) (uuid.UUID, int64) {
	t := r.t
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(r.ctx, binary(t, "historyfixture"), "--dsn-file", r.dsnFile, "--mib", strconv.Itoa(size),
		"--owner", rigOwnerActor, "--executor-id", executorID, "--dir", r.workDir)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("historyfixture --mib %d: %v\n%s", size, err, stderr.String())
	}
	sid, err := uuid.Parse(strings.TrimSpace(stdout.String()))
	if err != nil {
		t.Fatalf("historyfixture printed %q, not a session id", stdout.String())
	}
	said := stderr.String()
	var written int64
	scan := bufio.NewScanner(strings.NewReader(said))
	for scan.Scan() {
		if _, rest, ok := strings.Cut(scan.Text(), sid.String()+": "); ok {
			written, _ = strconv.ParseInt(strings.Fields(rest)[0], 10, 64)
		}
	}
	if written < int64(size)<<20 {
		t.Fatalf("historyfixture wrote %d bytes of history, want %d MiB: %s", written, size, said)
	}
	t.Logf("%s", strings.TrimSpace(said))
	return sid, written
}
