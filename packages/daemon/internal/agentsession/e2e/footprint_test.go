package e2e

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/e2e/internal/stepreport"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The footprint targets of c-footprint. A reading above a target is reported, and fails no test;
// the tests fail on growth, the fault each control builds.
const (
	driverIdleTarget    = 64 << 20
	driverPerTurnTarget = 4 << 20
	executorIdleTarget  = 32 << 20
)

// settleWindow is how long a reading of idle memory watches for its least value: over the Go
// runtime's two-minute forced collection, after which freed memory goes back to the kernel.
const settleWindow = 130 * time.Second

// TestDriverMemoryA10 checks that resuming a turn does not read its whole
// history. The two topologies use the same three checkpointed fixtures.
func TestDriverMemoryA10(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		r.startAll()
		driver := r.proc(r.driverRole())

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

// Separate top-level tests keep the memory cases independently selectable by
// Bazel's Go test inventory. None of these four calls t.Parallel: the
// full-history control can retain large requests.
func TestDriverMemoryTurnsRun(t *testing.T)   { turnsMemory(t, together) }
func TestDriverMemoryTurnsSplit(t *testing.T) { turnsMemory(t, apart) }

func TestDriverMemoryCheckpointHistoryRun(t *testing.T)   { checkpointHistoryMemory(t, together) }
func TestDriverMemoryCheckpointHistorySplit(t *testing.T) { checkpointHistoryMemory(t, apart) }

func turnsMemory(t *testing.T, m mode) {
	t.Helper()
	// Two 130-second settling windows plus preload and held turns take about six minutes.
	r := newRig(t, m, testwait.Span(7*time.Minute))
	r.startAll()
	r.sessionCountMemory(t, r.proc(r.driverRole()))
}

func checkpointHistoryMemory(t *testing.T, m mode) {
	const turns = 8
	type arrival struct {
		sid uuid.UUID
		ctx context.Context
	}
	type hold struct {
		mu        sync.Mutex
		duplicate uuid.UUID
		sessions  map[uuid.UUID]bool
		arrived   chan arrival
		release   chan struct{}
	}
	var current atomic.Pointer[hold]
	// Three 130-second settlements and the history fixtures take about eight and a half minutes.
	r := newRigWithModel(t, m, func(upstream string) string {
		target, err := url.Parse(upstream)
		if err != nil {
			t.Fatal(err)
		}
		proxy := httputil.NewSingleHostReverseProxy(target)
		proxy.ModifyResponse = func(resp *http.Response) error {
			if resp.StatusCode != http.StatusOK {
				return fmt.Errorf("history model replied %s", resp.Status)
			}
			sid, err := uuid.Parse(resp.Header.Get("X-Legion-Mock-History-Session"))
			h := current.Load()
			if err != nil || h == nil {
				return fmt.Errorf("model response has no session in this hold: %s", sid)
			}
			h.mu.Lock()
			claimed, known := h.sessions[sid]
			switch {
			case !known:
				h.mu.Unlock()
				return fmt.Errorf("model response names a session outside the hold: %s", sid)
			case claimed:
				h.duplicate = sid
				h.mu.Unlock()
				return fmt.Errorf("session %s reached the model twice in one hold", sid)
			default:
				h.sessions[sid] = true
				h.mu.Unlock()
			}
			ctx := resp.Request.Context()
			select {
			case h.arrived <- arrival{sid, ctx}:
			case <-h.release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
			select {
			case <-h.release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		server := httptest.NewServer(proxy)
		t.Cleanup(server.Close)
		return server.URL
	}, testwait.Span(10*time.Minute))
	r.startAll()
	driver := r.proc(r.driverRole())
	client := r.dial()
	var baseline [turns]int64
	var initialPerTurn int64
	var measuredBaseline bool
	for _, size := range []int{20, 50, 200} {
		label := fmt.Sprintf("%dMiB", size)
		var sessions [turns]uuid.UUID
		for i := range sessions {
			sessions[i], _ = r.fixture(size)
		}
		t.Run("resume_bytes/"+label, func(t *testing.T) {
			const tolerance = 64 << 10
			for i, sid := range sessions {
				snap, err := r.log.Load(r.ctx, sid)
				if err != nil {
					t.Error(err)
					continue
				}
				t.Logf("%s: %s resumed %d rows, %d bytes, earliest seq %d, checkpoint seq %d",
					m, sid, snap.Rows, snap.BytesRead, snap.MinSeq, snap.Head.CheckpointSeq)
				if snap.Rows == 0 || snap.Head.CheckpointSeq == 0 || snap.MinSeq == 0 {
					t.Errorf("%s: expected a checkpoint and at least one measured row", sid)
					continue
				}
				if snap.MinSeq < snap.Head.CheckpointSeq {
					t.Errorf("%s: resume read an event from before the newest checkpoint: %d < %d",
						sid, snap.MinSeq, snap.Head.CheckpointSeq)
				}
				if size == 20 {
					baseline[i] = snap.BytesRead
				} else if baseline[i] == 0 {
					t.Errorf("%s: cannot compare store bytes: there is no valid 20 MiB reading for fixture %d", label, i)
				} else if snap.BytesRead < baseline[i]-tolerance || snap.BytesRead > baseline[i]+tolerance {
					t.Errorf("%s: resume must read only from the newest checkpoint: session %s read %d bytes, 20 MiB baseline %d",
						label, sid, snap.BytesRead, baseline[i])
				}
			}
		})
		t.Run("memory/"+label, func(t *testing.T) {
			idle := r.idleMemory(driver, settleWindow)
			h := &hold{sessions: make(map[uuid.UUID]bool, turns), arrived: make(chan arrival, turns), release: make(chan struct{})}
			for _, sid := range sessions {
				h.sessions[sid] = false
			}
			release := sync.OnceFunc(func() { close(h.release) })
			defer release()
			current.Store(h)
			defer current.Store(nil)
			var pendingTurns [turns]*pending
			for i, sid := range sessions {
				pendingTurns[i] = client.prompt(sid, "e2e-resume: history-memory "+sid.String(), "")
			}
			deadline := time.NewTimer(5 * time.Minute)
			defer deadline.Stop()
			var observed [turns]arrival
			for i := range observed {
				select {
				case observed[i] = <-h.arrived:
				case <-deadline.C:
					t.Fatalf("only %d of %d turns reached a successful model response", i, turns)
				}
			}
			busy := r.sampleBusyMemory(driver)
			for _, request := range observed {
				if err := request.ctx.Err(); err != nil {
					t.Fatalf("session %s left the model hold during sampling: %v", request.sid, err)
				}
			}
			h.mu.Lock()
			duplicate := h.duplicate
			release()
			h.mu.Unlock()
			if duplicate != uuid.Nil {
				t.Fatalf("session %s reached the model twice in one hold", duplicate)
			}
			for _, turn := range pendingTurns {
				if end := turn.wait(t, 5*time.Minute); end.Code != string(event.CodeDone) {
					t.Fatalf("a held turn ended %s, want done", end.Code)
				}
			}
			perTurn := (busy - idle) / turns
			t.Logf("%s: 8 turns held on %d MiB of history: the driver holds %s, %s a turn over its idle %s (target %s)",
				m, size, mib(busy), mib(perTurn), mib(idle), mib(driverPerTurnTarget))
			if perTurn > driverPerTurnTarget {
				t.Logf("REPORT: over target: a held turn costs %s, above %s", mib(perTurn), mib(driverPerTurnTarget))
			}
			if size == 20 {
				initialPerTurn = perTurn
				measuredBaseline = true
			} else if !measuredBaseline {
				t.Error("cannot compare held-turn memory: there is no valid 20 MiB measurement")
			} else if perTurn-initialPerTurn > driverPerTurnTarget {
				t.Errorf("a held turn's memory must not grow with the history behind its checkpoint: %s versus %s at 20 MiB",
					mib(perTurn), mib(initialPerTurn))
			}
		})
	}
}

func (r *rig) sessionCountMemory(t *testing.T, driver *proc) {
	t.Helper()
	c := r.dial()
	held := make([]uuid.UUID, 8)
	for i := range held {
		held[i] = r.session(c)
	}
	r.idleSessions(50 - len(held))
	r.requireSessionCount(t, 50)
	at50 := r.idleMemory(driver, settleWindow)
	busy50 := r.memoryWithModelTurnsHeld(t, c, driver, held, 1)
	t.Logf("%s: measured the 50-session population; preloading the next 950 idle sessions", r.mode)
	r.idleSessions(950)
	r.requireSessionCount(t, 1000)
	t.Logf("%s: idle preload reached 1,000 sessions; sampling the driver", r.mode)
	at1000 := r.idleMemory(driver, settleWindow)
	busy1000 := r.memoryWithModelTurnsHeld(t, c, driver, held, 2)
	delta50, delta1000 := busy50-at50, busy1000-at1000
	t.Logf("%s: idle at 50: %s, idle at 1,000: %s (target %s); 8 held turns over idle: %s and %s",
		r.mode, mib(at50), mib(at1000), mib(driverIdleTarget), mib(delta50), mib(delta1000))
	if growth := delta1000 - delta50; growth > 4<<20 {
		t.Errorf("busy memory grew with the session count: %s at 50, %s at 1,000 (over idle)", mib(delta50), mib(delta1000))
	}
	if at1000 > driverIdleTarget {
		t.Logf("REPORT: over target: the idle driver holds %s, above %s", mib(at1000), mib(driverIdleTarget))
	}
	if grew := at1000 - at50; grew > 16<<20 {
		t.Errorf("the idle driver's memory grew by %s over 950 sessions it served and left; an idle session must cost it nothing", mib(grew))
	}

	busyTool := r.busyMemory(driver, len(held), busyHolds[0])
	for _, b := range []struct {
		name  string
		bytes int64
	}{{"on a tool", busyTool}, {"in a model call", busy1000}} {
		perTurn := (b.bytes - at1000) / int64(len(held))
		t.Logf("%s: with 8 turns held %s the driver held %s, %s a turn over its idle %s (target %s)",
			r.mode, b.name, mib(b.bytes), mib(perTurn), mib(at1000), mib(driverPerTurnTarget))
		if perTurn > driverPerTurnTarget {
			t.Logf("REPORT: over target: a turn held %s costs the driver %s, above %s", b.name, mib(perTurn), mib(driverPerTurnTarget))
		}
	}
	if r.mode == apart {
		exec := r.idleMemory(r.proc("executor"), 30*time.Second)
		t.Logf("%s: the idle executor holds %s anonymous (target %s)", r.mode, mib(exec), mib(executorIdleTarget))
		if exec > executorIdleTarget {
			t.Logf("REPORT: over target: the idle executor holds %s, above %s", mib(exec), mib(executorIdleTarget))
		}
	}
}

func (r *rig) requireSessionCount(t *testing.T, want int) {
	t.Helper()
	conn, err := pgxConnect(r.ctx, r.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(r.ctx)
	var count int
	if err := conn.QueryRow(r.ctx, `select count(*) from sessions`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != want {
		t.Fatalf("the memory fixture has %d sessions, want %d", count, want)
	}
}

func (r *rig) memoryWithModelTurnsHeld(t *testing.T, c *client, driver *proc, sids []uuid.UUID, turn int) int64 {
	t.Helper()
	held := func(sid uuid.UUID) bool {
		evs := r.events(sid)
		starts, replies := ofKind(evs, event.KindTurnStarted), ofKind(evs, event.KindModelReply)
		return len(starts) == turn && len(replies) == turn-1
	}
	pending := make([]*pending, 0, len(sids))
	for _, sid := range sids {
		pending = append(pending, c.prompt(sid, "e2e-busy-model: hold the model's answer for seconds.", ""))
	}
	for _, sid := range sids {
		testwait.Eventually(t, "a model turn to be held", func() bool { return held(sid) })
	}
	var most int64
	for range 5 {
		most = max(most, anonMemory(t, driver.pid()))
		time.Sleep(500 * time.Millisecond)
	}
	for _, sid := range sids {
		if !held(sid) {
			t.Fatalf("session %s left its model hold before the memory reading ended", sid)
		}
	}
	for _, p := range pending {
		if end := p.wait(t, time.Minute); end.Turn != turn || end.Code != string(event.CodeDone) {
			t.Fatalf("the held model turn ended %+v", end)
		}
	}
	return most
}

func TestStepClocksChargeTheRightIntervals(t *testing.T) {
	for _, m := range modes {
		t.Run(string(m), func(t *testing.T) {
			r := newRig(t, m)
			r.startAll()
			c := r.dial()
			stats := r.steps(c, r.session(c), "e2e-clock-delayed", "clock-delayed", 2)
			slow := stats.first
			modelDelay, toolDelay := stats.firstModelDelay, slow.ToolRun
			if modelDelay < 50*time.Millisecond || modelDelay > slow.Answered.Sub(slow.Received) || toolDelay < 80*time.Millisecond {
				t.Fatalf("did not observe both injected waits: model %s (request %s), tool %s",
					modelDelay, slow.Answered.Sub(slow.Received), toolDelay)
			}

			// Remove one interval at a time from the same step, holding the other costs fixed.
			noModel := slow
			noModel.Received = noModel.Received.Add(modelDelay)
			baseline := noModel
			baseline.NextRequest = baseline.NextRequest.Add(-toolDelay)
			baseline.ToolRun -= toolDelay
			fastHarness, fastInclusive := stepreport.Measure(baseline)
			toolHarness, toolInclusive := stepreport.Measure(noModel)
			bothHarness, bothInclusive := stepreport.Measure(slow)
			within := func(a, b time.Duration) bool {
				const tolerance = 5 * time.Millisecond
				return a-b <= tolerance && b-a <= tolerance
			}
			if !within(bothHarness, toolHarness) {
				t.Errorf("harness time includes model time: moved %s for a %s model wait", bothHarness-toolHarness, modelDelay)
			}
			if !within(toolHarness, fastHarness) {
				t.Errorf("harness time includes tool time: moved %s for a %s tool wait", toolHarness-fastHarness, toolDelay)
			}
			if !within(bothInclusive, toolInclusive) || !within(toolInclusive-fastInclusive, toolDelay) {
				t.Errorf("step time with tool moved %s on the model wait and %s on the tool wait; want zero and %s",
					bothInclusive-toolInclusive, toolInclusive-fastInclusive, toolDelay)
			}
		})
	}
}

func TestStepReportComparesHarnessTime(t *testing.T) {
	for _, tc := range []struct {
		harness, inclusive time.Duration
		verdict            string
	}{
		{12 * time.Millisecond, 25 * time.Millisecond, "target met"},
		{21 * time.Millisecond, 26 * time.Millisecond, "over target"},
	} {
		lines := strings.Split(stepreport.Report(10*time.Millisecond, tc.harness, 18*time.Millisecond, tc.inclusive), "\n")
		if len(lines) != 2 || !strings.Contains(lines[0], "harness time per step") ||
			!strings.Contains(lines[0], "p99 "+tc.harness.String()) || !strings.Contains(lines[0], tc.verdict) ||
			lines[1] != "step time with tool: p50 18ms, p99 "+tc.inclusive.String() {
			t.Errorf("the report compared step time with tool with the target: %q", lines)
		}
	}
}

// Bazel runs the independent read and deep workloads; steps-pair.sh runs
// all three workloads in order without restarting the rig between them.
func TestStepOverheadReadsRun(t *testing.T)   { stepOverheadReads(t, together) }
func TestStepOverheadReadsSplit(t *testing.T) { stepOverheadReads(t, apart) }

func TestStepOverheadDeepRun(t *testing.T)   { stepOverheadDeep(t, together) }
func TestStepOverheadDeepSplit(t *testing.T) { stepOverheadDeep(t, apart) }

func stepOverheadPaired(t *testing.T, m mode) {
	t.Helper()
	r := newRig(t, m)
	r.logStepDurability()
	r.startAll()
	c := r.dial()
	pairBarrier(t, "fresh")
	fresh := r.steps(c, r.session(c), "e2e-steps", "steps", 1000)
	t.Logf("%s: 1,000 steps on a new session: %s", m, fresh)
	if limit := 3*fresh.driverFirst + 10*time.Millisecond; fresh.driverLast > limit {
		t.Logf("REPORT: the driver's median grew from %s in the first tenth to %s in the last; limit %s", fresh.driverFirst, fresh.driverLast, limit)
	}
	r.measureReadSteps(c)
	pairBarrier(t, "fixture")
	long, _ := r.fixture(200)
	r.measureDeepSteps(c, long)
}

func stepOverheadReads(t *testing.T, m mode) {
	t.Helper()
	r := newRig(t, m)
	r.startAll()
	r.measureReadSteps(r.dial())
}

func (r *rig) measureReadSteps(c *client) {
	t := r.t
	t.Helper()
	r.file("work/e2e-file-steps.txt", "a line\n")
	pairBarrier(t, "read")
	reads := r.steps(c, r.session(c), "e2e-file-steps", "file-steps", 100)
	t.Logf("%s: 100 read steps: %s", r.mode, reads)
}

// c-footprint. Control: driver-reads-whole-log (controls.sh) fails both bounds.
func stepOverheadDeep(t *testing.T, m mode) {
	t.Helper()
	r := newRig(t, m)
	// Seed before the driver subscribes to avoid waking it for every fixture
	// commit. Compress only the history the checkpoint already covered.
	long, _ := r.fixture(200, "--compressible-prefix")
	r.startAll()
	r.measureDeepSteps(r.dial(), long)
}

func (r *rig) measureDeepSteps(c *client, long uuid.UUID) {
	t := r.t
	t.Helper()
	freshID := r.session(c)
	if loaded := c.load(t, long, r.workDir); !loaded.FromCheckpoint {
		t.Fatalf("session/load of the 200 MiB history did not start from its checkpoint: %+v", loaded)
	}
	pairBarrier(t, "deep")
	deep := r.steps(c, long, "e2e-short-steps", "short-steps", 50)
	t.Logf("%s: 50 steps on 200 MiB of history: %s", r.mode, deep)
	testwait.Eventually(t, "the deep session's lease to be released", func() bool { return r.heldLeases() == 0 })
	// Measure the fresh session next, on the same database and processes.
	// Overlapping the turns would mix their read counters.
	fresh := r.steps(c, freshID, "e2e-baseline-steps", "baseline-steps", 50)
	t.Logf("%s: 50 steps on a new session: %s", r.mode, fresh)
	if deep.bytesPerStep > 2*fresh.bytesPerStep+64<<10 {
		t.Errorf("a step on 200 MiB of history read %d bytes, against %d on a new session: a step must read no more as the history grows", deep.bytesPerStep, fresh.bytesPerStep)
	}
	if deep.stages[4].p50 > 2*fresh.stages[4].p50+10*time.Millisecond {
		t.Errorf("the driver's part of a step on 200 MiB of history took %s at p50, against %s on a new session: a step must cost no more as the history grows", deep.stages[4].p50, fresh.stages[4].p50)
	}
}

func (r *rig) logStepDurability() {
	t := r.t
	t.Helper()
	ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
	defer cancel()
	conn, err := pgxConnect(ctx, r.dsn)
	if err != nil {
		t.Logf("Postgres durability unknown: %v", err)
		return
	}
	defer conn.Close(r.ctx)
	var fsync, commit, pages string
	if err := conn.QueryRow(ctx, `SELECT current_setting('fsync'), current_setting('synchronous_commit'), current_setting('full_page_writes')`).Scan(&fsync, &commit, &pages); err != nil {
		t.Logf("Postgres durability unknown: %v", err)
		return
	}
	t.Logf("Postgres durability: fsync=%s, synchronous_commit=%s, full_page_writes=%s", fsync, commit, pages)
}

// Keep a faster side from starting a different workload while its peer is still measuring.
func pairBarrier(t *testing.T, workload string) {
	t.Helper()
	dir := os.Getenv("LEGION_HARNESS_E2E_PAIR_DIR")
	if dir == "" {
		return
	}
	side, other := os.Getenv("LEGION_HARNESS_E2E_PAIR_SIDE"), os.Getenv("LEGION_HARNESS_E2E_PAIR_OTHER")
	if !(side == "base" && other == "head" || side == "head" && other == "base") {
		t.Fatalf("invalid paired measurement sides: %q and %q", side, other)
	}
	if err := os.WriteFile(filepath.Join(dir, side+"."+workload), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Logf("pair: %s reached %s", workload, time.Now().UTC().Format(time.RFC3339Nano))
	peer := filepath.Join(dir, other+"."+workload)
	done := filepath.Join(dir, other+".done")
	exists := func(path string) bool {
		_, err := os.Stat(path)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return err == nil
	}
	testwait.Eventually(t, "the other side of the pair to reach "+workload, func() bool {
		if exists(peer) {
			return true
		}
		if exists(done) {
			// The peer could reach the barrier between the two checks.
			if !exists(peer) {
				t.Fatalf("the other side of the pair ended before %s", workload)
			}
			return true
		}
		return false
	})
	t.Logf("pair: %s both sides at %s", workload, time.Now().UTC().Format(time.RFC3339Nano))
}

// A log timestamp is taken at insert, so each stage includes the end of the previous
// transaction, including its commit.
var stageNames = [5]string{"answer→model_reply", "model_reply→tool_planned", "tool_planned→tool_started",
	"tool_started→tool_result", "tool_result→request"}

type stage struct{ p50, p99 time.Duration }

type stepStats struct {
	steps           int
	harness, total  stage
	stages          [5]stage
	first           stepreport.Sample
	firstModelDelay time.Duration
	// The first and last tenth show how the driver's cost changes as the request window grows.
	driverFirst, driverLast time.Duration
	bytesPerStep            int64
	// Raw observations let the worker combine the long-turn parts, not their percentiles.
	harnessSamples, totalSamples, driverSamples []time.Duration
}

func (s stepStats) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d steps\n%s", s.steps, stepreport.Report(s.harness.p50, s.harness.p99, s.total.p50, s.total.p99))
	for i, name := range stageNames {
		fmt.Fprintf(&b, "\n%s p50 %s p99 %s", name, s.stages[i].p50, s.stages[i].p99)
	}
	fmt.Fprintf(&b, "\nthe driver's part over the turn: first tenth %s, last tenth %s\n%d bytes read from Postgres a step",
		s.driverFirst, s.driverLast, s.bytesPerStep)
	return b.String()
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
	return r.measureSteps(sid, end.InputSeq, rule, 0, want, read)
}

func (r *rig) measureSteps(sid uuid.UUID, from int64, rule string, offset, want int, read int64) stepStats {
	t := r.t
	t.Helper()
	reqs := r.model.forRule(t, rule)
	if len(reqs) != want {
		t.Fatalf("the model got %d requests of %s, want %d", len(reqs), rule, want)
	}
	slices.SortFunc(reqs, func(a, b modelRequest) int { return a.Step - b.Step })
	for i, req := range reqs {
		if req.Step != offset+i {
			t.Fatalf("model request %d had step %d, want %d in the open turn", i, req.Step, offset+i)
		}
	}
	if offset != 0 {
		checkStepPrefix(t, reqs[0].Request, offset)
	}
	evs, err := r.log.Range(r.ctx, sid, from, math.MaxInt64)
	if err != nil {
		t.Fatal(err)
	}
	replies := ofKind(evs, event.KindModelReply)
	if len(replies) != want {
		t.Fatalf("the turn holds %d model replies, want %d", len(replies), want)
	}
	for _, ev := range replies {
		if reply := decode[event.ModelReply](t, ev); reply.Fault != nil {
			t.Fatalf("model reply at seq %d faulted: %+v", ev.Seq, reply.Fault)
		}
	}
	planned := ofKind(evs, event.KindToolPlanned)
	started := ofKind(evs, event.KindToolStarted)
	results := ofKind(evs, event.KindToolResult)
	n := want - 1
	if len(planned) != n || len(started) != n || len(results) != n {
		t.Fatalf("the turn holds %d plans, %d starts and %d results, want %d of each", len(planned), len(started), len(results), n)
	}
	harness, total := make([]time.Duration, 0, n), make([]time.Duration, 0, n)
	var first stepreport.Sample
	var samples [len(stageNames)][]time.Duration
	for i := range samples {
		samples[i] = make([]time.Duration, 0, n)
	}
	for k := range n {
		reply, plan, start, result := replies[k], planned[k], started[k], results[k]
		if !(reply.Seq < plan.Seq && plan.Seq < start.Seq && start.Seq < result.Seq && result.Seq < replies[k+1].Seq) {
			t.Fatalf("step %d: reply, plan, start, result and next reply out of sequence: %d, %d, %d, %d, %d",
				k, reply.Seq, plan.Seq, start.Seq, result.Seq, replies[k+1].Seq)
		}
		call := decode[event.ToolPlanned](t, plan).CallID
		startedCall := decode[event.ToolStarted](t, start).CallID
		res := decode[event.ToolResult](t, result)
		if call != startedCall || call != res.CallID {
			t.Fatalf("step %d: plan, start and result name different calls: %q, %q, %q", k, call, startedCall, res.CallID)
		}
		if res.Status != event.StatusOK || res.Result.IsError {
			t.Fatalf("step %d: call %q ended %s: %s", k, call, res.Status, resultText(res))
		}
		times := [...]time.Time{reqs[k].Answered, reply.At, plan.At, start.At, result.At, reqs[k+1].Received}
		for i := range samples {
			samples[i] = append(samples[i], times[i+1].Sub(times[i]))
		}
		sample := stepreport.Sample{Received: reqs[k].Received, Answered: reqs[k].Answered,
			NextRequest: reqs[k+1].Received, ToolRun: time.Duration(res.RunNS)}
		if sample.ToolRun <= 0 || sample.ToolRun > sample.NextRequest.Sub(sample.Answered) {
			t.Fatalf("step %d: executor reported invalid tool run time %s", k, sample.ToolRun)
		}
		if k == 0 {
			first = sample
		}
		h, all := stepreport.Measure(sample)
		harness, total = append(harness, h), append(total, all)
	}
	driver := samples[4]
	tenth := max(1, n/10)
	stats := stepStats{
		steps: n, first: first,
		harness:         stage{p50: percentile(harness, 50), p99: percentile(harness, 99)},
		firstModelDelay: reqs[0].Delay,
		total:           stage{p50: percentile(total, 50), p99: percentile(total, 99)},
		driverFirst:     percentile(driver[:tenth], 50), driverLast: percentile(driver[n-tenth:], 50),
		bytesPerStep:   read / int64(want),
		harnessSamples: harness, totalSamples: total, driverSamples: driver,
	}
	for i, durations := range samples {
		stats.stages[i] = stage{p50: percentile(durations, 50), p99: percentile(durations, 99)}
	}
	return stats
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
	most := r.sampleBusyMemory(p)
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

func (r *rig) sampleBusyMemory(p *proc) int64 {
	var most int64
	for range 5 {
		most = max(most, anonMemory(r.t, p.pid()))
		time.Sleep(500 * time.Millisecond)
	}
	return most
}

// fixture writes a session with size MiB of history with the historyfixture command, and answers
// its id and the bytes of history it wrote.
func (r *rig) fixture(size int, extra ...string) (uuid.UUID, int64) {
	t := r.t
	t.Helper()
	var stdout, stderr bytes.Buffer
	args := []string{"--dsn-file", r.dsnFile, "--mib", strconv.Itoa(size),
		"--owner", rigOwnerActor, "--executor-id", executorID, "--dir", r.workDir}
	cmd := exec.CommandContext(r.ctx, binary(t, "historyfixture"), append(args, extra...)...)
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
