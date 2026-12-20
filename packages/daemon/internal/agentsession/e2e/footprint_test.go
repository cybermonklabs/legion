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

// TestDriverMemory (c-footprint): one driver serves 1,000 sessions, each left idle after a turn
// that leaves 64 KiB of tool output in its log, then 8 turns at once, then sessions with 20, 50
// and 200 MiB of history behind the same checkpoint. It reports each reading against its target,
// and the bytes the driver reads from Postgres to resume each history.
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
		at50 := r.idleMemory(driver)
		r.idleSessions(950)
		at1000 := r.idleMemory(driver)
		t.Logf("%s: the idle driver holds %s anonymous after 50 sessions and %s after 1,000 (target %s)", m, mib(at50), mib(at1000), mib(driverIdleTarget))
		// The Go runtime gives freed memory back to the kernel over minutes, so the least idle
		// reading from here on is the one that tells what the 1,000 sessions left behind.
		settled := at1000

		busy := r.busyMemory(driver, 8)
		if m == apart {
			exec := anonMemory(t, r.proc("executor").pid())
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
			before := r.proxy.sent.Load()
			end := c.prompt(sid, "e2e-resume: answer at once.", "").wait(t, 5*time.Minute)
			read[size] = r.proxy.sent.Load() - before
			if end.Code != string(event.CodeDone) {
				t.Fatalf("the turn on the %d MiB history ended %s", size, end.Code)
			}
			after := r.idleMemory(driver)
			settled = min(settled, after)
			t.Logf("%s: a turn on %s of history read %s from Postgres; the idle driver then holds %s", m, mib(bytes), mib(read[size]), mib(after))
		}

		perTurn := (busy - settled) / 8
		t.Logf("%s: with 8 turns running the driver held %s, %s a turn over its settled idle %s (target %s)", m, mib(busy), mib(perTurn), mib(settled), mib(driverPerTurnTarget))
		if perTurn > driverPerTurnTarget {
			t.Logf("REPORT: over target: a running turn costs the driver %s, above %s", mib(perTurn), mib(driverPerTurnTarget))
		}
		if settled > driverIdleTarget {
			t.Logf("REPORT: over target: the idle driver holds %s, above %s", mib(settled), mib(driverIdleTarget))
		}
		if grew := settled - at50; grew > 16<<20 {
			t.Errorf("the idle driver's memory grew by %s over 950 sessions it served and left; an idle session must cost it nothing", mib(grew))
		}
		if read[200] > 2*read[20]+1<<20 || read[200]*20 > history[200] {
			t.Errorf("resuming 200 MiB of history read %s, against %s for 20 MiB: the bytes a resume reads must not grow with the history", mib(read[200]), mib(read[20]))
		}
	})
}

// TestStepOverhead (c-footprint), in the split mode as the check names it: 1,000 model steps of
// one turn against a mock model that answers at once, each step calling a tool that ends at once,
// then 200 steps on a session with 200 MiB of history. It reports the harness's time between the
// end of one model answer and the next model request at p50 and p99, how much of it starting the
// tool's process takes (tool_planned to tool_started), and the bytes the driver reads from
// Postgres per step.
//
// It fails when a step on the long history reads more or takes longer than one on a new session
// (control: a driver that reads the whole log at each step).
func TestStepOverhead(t *testing.T) {
	r := newRig(t, apart)
	r.startAll()
	c := r.dial()
	fresh := r.steps(c, r.session(c), "e2e-steps", "steps", 1000)
	t.Logf("1,000 steps on a new session: %s", fresh)
	long, _ := r.fixture(200)
	c.load(t, long, r.workDir)
	deep := r.steps(c, long, "e2e-short-steps", "short-steps", 200)
	t.Logf("200 steps on 200 MiB of history: %s", deep)
	for _, s := range []stepStats{fresh, deep} {
		if s.p99 > stepP99Target {
			t.Logf("REPORT: over target: p99 step overhead %s, above %s", s.p99, stepP99Target)
		}
	}
	if deep.bytesPerStep > 2*fresh.bytesPerStep+64<<10 {
		t.Errorf("a step on 200 MiB of history read %d bytes, against %d on a new session: a step must read no more as the history grows", deep.bytesPerStep, fresh.bytesPerStep)
	}
	if deep.p50 > 2*fresh.p50+10*time.Millisecond {
		t.Errorf("a step on 200 MiB of history took %s at p50, against %s on a new session: a step must cost no more as the history grows", deep.p50, fresh.p50)
	}
}

type stepStats struct {
	steps             int
	p50, p99          time.Duration
	startP50, toolP50 time.Duration
	bytesPerStep      int64
}

func (s stepStats) String() string {
	return fmt.Sprintf("%d steps, overhead p50 %s p99 %s (target p99 %s); starting the tool's process p50 %s, the tool's process p50 %s; %d bytes read from Postgres a step",
		s.steps, s.p50, s.p99, stepP99Target, s.startP50, s.toolP50, s.bytesPerStep)
}

// steps runs prompt's turn on sid, whose model steps the mock model's rule answers, and measures
// each step: from the end of one answer to the next request, the harness's own time, with the
// start of the tool's process (tool_planned to tool_started) and its run (tool_started to
// tool_result) apart. It reads only the turn's own events, from its input on.
func (r *rig) steps(c *client, sid uuid.UUID, prompt, rule string, want int) stepStats {
	t := r.t
	t.Helper()
	before := r.proxy.sent.Load()
	end := c.prompt(sid, prompt+": step until the scenario ends.", "").wait(t, time.Hour)
	read := r.proxy.sent.Load() - before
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
	var start, tool []time.Duration
	for _, ev := range ofKind(evs, event.KindToolStarted) {
		call := decode[event.ToolStarted](t, ev).CallID
		started[call] = ev.At
		if at, ok := planned[call]; ok {
			start = append(start, ev.At.Sub(at))
		}
	}
	for _, ev := range ofKind(evs, event.KindToolResult) {
		if at, ok := started[decode[event.ToolResult](t, ev).CallID]; ok {
			tool = append(tool, ev.At.Sub(at))
		}
	}
	var gaps []time.Duration
	for i := range len(reqs) - 1 {
		gaps = append(gaps, reqs[i+1].Received.Sub(reqs[i].Answered))
	}
	return stepStats{
		steps: len(reqs), p50: percentile(gaps, 50), p99: percentile(gaps, 99),
		startP50: percentile(start, 50), toolP50: percentile(tool, 50), bytesPerStep: read / int64(len(reqs)),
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

// idleMemory waits until the driver holds no lease, then reads its anonymous memory: the least of
// a few readings over two seconds, since the Go runtime hands freed memory back to the kernel in
// the background.
func (r *rig) idleMemory(p *proc) int64 {
	r.t.Helper()
	testwait.Eventually(r.t, "every lease to be released", func() bool { return r.heldLeases() == 0 })
	least := int64(-1)
	for range 5 {
		time.Sleep(500 * time.Millisecond)
		if n := anonMemory(r.t, p.pid()); least < 0 || n < least {
			least = n
		}
	}
	return least
}

// busyMemory starts n turns at once, each holding a tool for seconds, reads the driver's anonymous
// memory while every one of them runs (the most of a few readings over two seconds), and waits
// for them to end.
func (r *rig) busyMemory(p *proc, n int) int64 {
	t := r.t
	t.Helper()
	c := r.dial()
	var sids []uuid.UUID
	var turns []*pending
	for range n {
		sid := r.session(c)
		sids = append(sids, sid)
		turns = append(turns, c.prompt(sid, "e2e-busy: hold a tool for seconds.", ""))
	}
	for _, sid := range sids {
		r.waitEvent(sid, "a busy turn's tool to start", event.KindToolStarted, nil)
	}
	var most int64
	for range 5 {
		most = max(most, anonMemory(t, p.pid()))
		time.Sleep(500 * time.Millisecond)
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
		"--executor-id", executorID, "--dir", r.workDir)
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
