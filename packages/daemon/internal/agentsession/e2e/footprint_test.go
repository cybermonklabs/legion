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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/e2e/internal/stepreport"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	driverIdleTarget    = 64 << 20
	driverPerTurnTarget = 4 << 20
	executorIdleTarget  = 32 << 20
)

// TestDriverMemoryA10 checks that resuming a turn does not read its whole
// history. The two topologies use the same three checkpointed fixtures, written
// before the driver starts, as in the checkpoint-history and deep tests:
// fixture writes are not work the measured process needs to handle between
// samples. With the driver started first, the turn after the 50 MiB write took
// 7.6 s in both modes on a CI node (12a7), against 0.3-0.5 s for the other two.
// The three turns are one measured span. Each turn's idle reading waits for the
// harness's own idle report, which came 10 s apart in a run on the dev pod, so the turns get most
// of the rig's time and the fixtures are written as in the deep test: random
// bytes only after the newest checkpoint (--compressible-prefix), stored with
// COPY (--copy; historyfixture/sink_test.go holds them to the log's own rows).
// With random bytes throughout, COPY of the 200 MiB history took over 30 s on
// the dev pod, slower than the log's own writes (21.7 s).
func TestDriverMemoryA10(t *testing.T) {
	sizes := []int{20, 50, 200}
	fixtureShare := map[int]float64{20: 0.02, 50: 0.03, 200: 0.1}
	forEachMode(t, func(t *testing.T, m mode) {
		r := newConfiguredRig(t, m, rigOptions{memoryTest: true})
		sids := map[int]uuid.UUID{}
		history := map[int]int64{}
		for _, size := range sizes {
			sids[size], history[size] = r.fixture(size, fixtureShare[size], "--compressible-prefix", "--copy")
		}
		r.startAll()
		driver := r.proc(r.driverRole())
		c := r.dial()
		read := map[int]int64{}
		s := r.measure("a turn on each history", 0.7)
		for _, size := range sizes {
			if loaded := c.load(t, sids[size], r.workDir); !loaded.FromCheckpoint {
				t.Fatalf("session/load of the %d MiB history did not start from its checkpoint: %+v", size, loaded)
			}
			before := r.dbRead.Load()
			end := c.prompt(sids[size], "e2e-resume: answer at once.", "").wait(t, 5*time.Minute)
			read[size] = r.dbRead.Load() - before
			if end.Code != string(event.CodeDone) {
				t.Fatalf("the turn on the %d MiB history ended %s", size, end.Code)
			}
			after := r.idleMemory(driver)
			t.Logf("%s: a turn on %s of history read %s from Postgres; the idle driver then holds %s", m, mib(history[size]), mib(read[size]), mib(after))
		}
		s.end()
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
	r := newConfiguredRig(t, m, rigOptions{memoryTest: true})
	r.startAll()
	r.sessionCountMemory(t, r.proc(r.driverRole()))
}

func TestDriverMemoryIdleReleaseRun(t *testing.T)   { idleReleaseMemory(t, together) }
func TestDriverMemoryIdleReleaseSplit(t *testing.T) { idleReleaseMemory(t, apart) }

func idleReleaseMemory(t *testing.T, m mode) {
	t.Helper()
	r := newConfiguredRig(t, m, rigOptions{memoryTest: true, idlePressure: true})
	r.startAll()
	driver := r.proc(r.driverRole())
	r.idleSessions(42, "e2e-resume: answer at once.", 0.03)
	r.idleSessions(8, idlePreloadPrompt, 0.03)
	s := r.measure("the driver idle at 50 sessions", 0.06)
	r.requireSessionCount(t, 50)
	at50 := r.idleMemory(driver)
	s.end()
	prof50 := diagProfile(t, r, driver)
	r.idleSessions(950, idlePreloadPrompt, 0.72)
	s = r.measure("the driver idle at 1,000 sessions", 0.06)
	r.requireSessionCount(t, 1000)
	at1000 := r.idleMemory(driver)
	s.end()
	diagCompare(t, prof50, diagProfile(t, r, driver))
	t.Logf("%s: idle release at 50: %s; at 1,000: %s", m, mib(at50), mib(at1000))
	if growth := at1000 - at50; growth > 16<<20 {
		t.Errorf("idle memory grew beyond 16 MiB: %s over 950 completed sessions", mib(growth))
	} else {
		t.Errorf("DIAGNOSTIC ONLY: forced failure so the log prints; idle memory grew %s over 950 completed sessions, within 16 MiB", mib(growth))
	}
}

func checkpointHistoryMemory(t *testing.T, m mode) {
	const turns = 8
	type arrival struct {
		sid uuid.UUID
		ctx context.Context
	}
	type hold struct {
		mu       sync.Mutex
		sessions map[uuid.UUID]bool
		arrived  chan arrival
		rejected chan error
		release  chan struct{}
	}
	var current atomic.Pointer[hold]
	wrapModel := func(upstream string) string {
		target, err := url.Parse(upstream)
		if err != nil {
			t.Fatal(err)
		}
		proxy := httputil.NewSingleHostReverseProxy(target)
		proxy.ModifyResponse = func(resp *http.Response) error {
			h := current.Load()
			if h == nil {
				return fmt.Errorf("history model responded when no hold was active")
			}
			reject := func(err error) error {
				select {
				case h.rejected <- err:
				default:
				}
				return err
			}
			if resp.StatusCode != http.StatusOK {
				return reject(fmt.Errorf("history model replied %s", resp.Status))
			}
			marker := resp.Header.Get("X-Legion-Mock-History-Session")
			sid, err := uuid.Parse(marker)
			if err != nil {
				return reject(fmt.Errorf("history model response has no valid session marker: %q", marker))
			}
			h.mu.Lock()
			claimed, known := h.sessions[sid]
			var refusal error
			switch {
			case !known:
				refusal = reject(fmt.Errorf("history model response names a session outside the hold: %s", sid))
			case claimed:
				refusal = reject(fmt.Errorf("session %s reached the history model twice in one hold", sid))
			default:
				h.sessions[sid] = true
			}
			h.mu.Unlock()
			if refusal != nil {
				return refusal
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
	}
	r := newConfiguredRig(t, m, rigOptions{memoryTest: true, memorySpan: 10 * time.Minute, wrapModel: wrapModel})
	r.prepareHistoryStorage()
	// Compare both sizes with 20 MiB. Measuring 200 MiB next lets its longer replay
	// use the driver's interval between idle heap releases before the 50 MiB measurement.
	sizes := [...]int{20, 200, 50}
	var histories [len(sizes)][turns]uuid.UUID
	fixtureShares, cloneShares := [len(sizes)]float64{0.06, 0.08, 0.22}, [len(sizes)]float64{0.03, 0.03, 0.05}
	for i, size := range sizes {
		histories[i][0], _ = r.fixture(size, fixtureShares[i], "--compressible-prefix")
		r.cloneHistory(histories[i][0], histories[i][1:], int64(size)<<20, cloneShares[i])
	}
	r.startAll()
	driver := r.proc(r.driverRole())
	client := r.dial()
	measured := r.measure("resumes and held turns on each history", 0.43)
	defer measured.end()
	var baseline [turns]int64
	var initialPerTurn int64
	var measuredBaseline bool
	for i, size := range sizes {
		label := fmt.Sprintf("%dMiB", size)
		sessions := histories[i]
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
				stored, err := r.log.Range(r.ctx, sid, snap.Head.CheckpointSeq, snap.Head.CheckpointSeq)
				if err != nil || len(stored) != 1 {
					t.Errorf("%s: read the newest checkpoint %d: %d events, %v", sid, snap.Head.CheckpointSeq, len(stored), err)
					continue
				}
				cp, err := event.Decode[event.Checkpoint](stored[0].Body)
				if err != nil {
					t.Error(err)
					continue
				}
				if snap.MinSeq <= cp.CoversToSeq {
					t.Errorf("%s: resume read an event from before the newest checkpoint: seq %d, which checkpoint %d covers (to %d)",
						sid, snap.MinSeq, snap.Head.CheckpointSeq, cp.CoversToSeq)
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
			idle := r.idleMemory(driver)
			h := &hold{
				sessions: make(map[uuid.UUID]bool, turns), arrived: make(chan arrival, turns),
				rejected: make(chan error, 1), release: make(chan struct{}),
			}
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
			deadline := time.NewTimer(testwait.Bounded(t, 5*time.Minute, rigTeardown))
			defer deadline.Stop()
			var observed [turns]arrival
			for i := range observed {
				select {
				case observed[i] = <-h.arrived:
				case err := <-h.rejected:
					t.Fatalf("cannot hold eight history model responses: %v", err)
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
			var rejection error
			select {
			case rejection = <-h.rejected:
			default:
			}
			release()
			h.mu.Unlock()
			if rejection != nil {
				t.Fatalf("history model refused a response while sampling: %v", rejection)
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
	r.idleSessions(50-len(held), idlePreloadPrompt, 0.04)
	s := r.measure("the driver at 50 sessions, idle and with eight model turns held", 0.08)
	r.requireSessionCount(t, 50)
	at50 := r.idleMemory(driver)
	busy50 := r.memoryWithModelTurnsHeld(t, c, driver, held, 1)
	s.end()
	t.Logf("%s: measured the 50-session population; preloading the next 950 idle sessions", r.mode)
	r.idleSessions(950, idlePreloadPrompt, 0.48)
	s = r.measure("the driver at 1,000 sessions, idle and with eight turns held", 0.3)
	defer s.end()
	r.requireSessionCount(t, 1000)
	at1000 := r.idleMemory(driver)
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

	busyTool := r.memoryWithToolsHeld(driver, len(held))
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
		exec := r.idleMemory(r.proc("executor"))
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
	h := r.holdModelTurns(t, c, sids, turn)
	most := r.sampleBusyMemory(driver)
	h.stillHeld(t)
	h.end(t)
	return most
}

type modelHolds struct {
	r       *rig
	dir     string
	turn    int
	phase   string
	sids    []uuid.UUID
	pending []*pending
}

func (r *rig) holdModelTurns(t *testing.T, c *client, sids []uuid.UUID, turn int) *modelHolds {
	t.Helper()
	h := &modelHolds{r: r, dir: r.mkdir("model-holds"), turn: turn, phase: strconv.Itoa(turn), sids: sids}
	for _, sid := range sids {
		h.pending = append(h.pending, c.prompt(sid, "e2e-busy-model: "+h.phase+"/"+sid.String(), ""))
	}
	for _, sid := range sids {
		waitForMemoryCondition(t, "a model turn to be held", func() bool { return h.held(t, sid) })
	}
	return h
}

func (h *modelHolds) held(t *testing.T, sid uuid.UUID) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(h.dir, "ready-"+h.phase+"-"+sid.String()))
	if os.IsNotExist(err) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	evs := h.r.events(sid)
	return len(ofKind(evs, event.KindTurnStarted)) == h.turn && len(ofKind(evs, event.KindModelReply)) == h.turn-1
}

func (h *modelHolds) stillHeld(t *testing.T) {
	t.Helper()
	for _, sid := range h.sids {
		if !h.held(t, sid) {
			t.Fatalf("session %s left its model hold before the memory reading ended", sid)
		}
	}
}

func (h *modelHolds) end(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(h.dir, "release-"+h.phase), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range h.pending {
		if end := p.wait(t, time.Minute); end.Turn != h.turn || end.Code != string(event.CodeDone) {
			t.Fatalf("the held model turn ended %+v", end)
		}
	}
}

func TestDriverMemoryBusyReleaseRun(t *testing.T)   { busyReleaseMemory(t, together) }
func TestDriverMemoryBusyReleaseSplit(t *testing.T) { busyReleaseMemory(t, apart) }

const busyChurn = 450

func busyReleaseMemory(t *testing.T, m mode) {
	t.Helper()
	r := newConfiguredRig(t, m, rigOptions{memoryTest: true, idlePressure: true})
	r.startAll()
	driver := r.proc(r.driverRole())
	c := r.dial()
	held := make([]uuid.UUID, 8)
	for i := range held {
		held[i] = r.session(c)
	}
	r.idleSessions(50-len(held), idlePreloadPrompt, 0.08)
	s := r.measure("the driver idle at 50 sessions, then eight model turns held", 0.08)
	r.requireSessionCount(t, 50)
	at50 := r.idleMemory(driver)
	h := r.holdModelTurns(t, c, held, 1)
	s.end()
	r.idleSessions(busyChurn, idlePreloadPrompt, 0.5)
	s = r.measure("the driver after a release while busy", 0.15)
	r.requireSessionCount(t, 50+busyChurn)
	busy := r.busyMemory(driver)
	h.stillHeld(t)
	h.end(t)
	s.end()
	t.Logf("%s: the driver idle at 50 sessions: %s; with eight turns held throughout %d more, after a release while busy: %s", m, mib(at50), busyChurn, mib(busy))
	if growth := busy - at50; growth > 16<<20 {
		t.Errorf("busy memory grew beyond 16 MiB: %s over %d completed sessions while eight turns stayed held", mib(growth), busyChurn)
	}
}

func TestStepClocksChargeTheRightIntervals(t *testing.T) {
	for _, m := range modes {
		t.Run(string(m), func(t *testing.T) {
			r := newRig(t, m)
			r.startAll()
			c := r.dial()
			sid := r.session(c)
			stats := r.steps(c, sid, "e2e-clock-delayed", "clock-delayed", 2)
			slow := stats.first
			modelDelay, toolDelay := stats.firstModelDelay, slow.ToolRun
			if modelDelay < 50*time.Millisecond || modelDelay > slow.Answered.Sub(slow.Received) || toolDelay < 80*time.Millisecond {
				t.Fatalf("did not observe both injected waits: model %s (request %s), tool %s",
					modelDelay, slow.Answered.Sub(slow.Received), toolDelay)
			}
			events := r.events(sid)
			started, results := ofKind(events, event.KindToolStarted), ofKind(events, event.KindToolResult)
			if len(started) != 1 || len(results) != 1 {
				t.Fatalf("the clock fixture holds %d starts and %d results, want one of each", len(started), len(results))
			}
			wantExecutor := results[0].At.Sub(started[0].At) - toolDelay
			if got := stats.executorCosts()[1].p50; got != wantExecutor {
				t.Errorf("executor overhead includes tool time: got %s; want %s after excluding %s of tool runtime", got, wantExecutor, toolDelay)
			}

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
	long, history := r.fixture(200, 0.15)
	r.measureDeepSteps(c, long, history)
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

func stepOverheadDeep(t *testing.T, m mode) {
	t.Helper()
	r := newConfiguredRig(t, m, rigOptions{untilTeardown: true})
	long, history := r.fixture(200, 0.3, "--compressible-prefix", "--copy")
	r.startAll()
	s := r.measure("50 steps on the 200 MiB history and 50 on a new session", 0.6)
	r.measureDeepSteps(r.dial(), long, history)
	s.end()
}

func (r *rig) measureDeepSteps(c *client, long uuid.UUID, history int64) {
	t := r.t
	t.Helper()
	freshID := r.session(c)
	if loaded := c.load(t, long, r.workDir); !loaded.FromCheckpoint {
		t.Fatalf("session/load of the 200 MiB history did not start from its checkpoint: %+v", loaded)
	}
	pairBarrier(t, "deep")
	deep := r.stepsReadingAtMost(c, long, "e2e-short-steps", "short-steps", 50, history/10)
	t.Logf("%s: 50 steps on 200 MiB of history: %s", r.mode, deep)
	testwait.WithinPolling(t, testwait.Bounded(t, testwait.DefaultSpan, rigTeardown), testwait.Poll, "the deep session's lease to be released", func() bool { return r.heldLeases() == 0 })
	fresh := r.steps(c, freshID, "e2e-baseline-steps", "baseline-steps", 50)
	t.Logf("%s: 50 steps on a new session: %s", r.mode, fresh)
	if deep.bytesPerStep > 2*fresh.bytesPerStep+64<<10 {
		t.Errorf("a step on 200 MiB of history read %d bytes, against %d on a new session: a step must read no more as the history grows", deep.bytesPerStep, fresh.bytesPerStep)
	}
	if deep.stages[4].p50 > 2*fresh.stages[4].p50+10*time.Millisecond {
		t.Errorf("the driver's part of a step on 200 MiB of history took %s at p50, against %s on a new session: a step must cost no more as the history grows", deep.stages[4].p50, fresh.stages[4].p50)
	}
	deepExecutor, freshExecutor := deep.executorCosts(), fresh.executorCosts()
	for i := range deepExecutor {
		if deepExecutor[i].p50 > 2*freshExecutor[i].p50+10*time.Millisecond {
			name := stageNames[i+2]
			if i == 1 {
				name += " minus tool runtime"
			}
			t.Errorf("the executor's part of a step (%s) on 200 MiB of history took %s at p50, against %s on a new session: a step's executor cost must not grow with the history", name, deepExecutor[i].p50, freshExecutor[i].p50)
		}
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
			if !exists(peer) {
				t.Fatalf("the other side of the pair ended before %s", workload)
			}
			return true
		}
		return false
	})
	t.Logf("pair: %s both sides at %s", workload, time.Now().UTC().Format(time.RFC3339Nano))
}

var stageNames = [5]string{"answer→model_reply", "model_reply→tool_planned", "tool_planned→tool_started",
	"tool_started→tool_result", "tool_result→request"}

type stage struct{ p50, p99 time.Duration }

type stepStats struct {
	steps                                       int
	harness, total                              stage
	stages                                      [5]stage
	executorCompletion                          stage
	first                                       stepreport.Sample
	firstModelDelay                             time.Duration
	driverFirst, driverLast                     time.Duration
	bytesPerStep                                int64
	harnessSamples, totalSamples, driverSamples []time.Duration
}

func (s stepStats) executorCosts() [2]stage {
	return [2]stage{s.stages[2], s.executorCompletion}
}

func (s stepStats) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d steps\n%s", s.steps, stepreport.Report(s.harness.p50, s.harness.p99, s.total.p50, s.total.p99))
	for i, name := range stageNames {
		fmt.Fprintf(&b, "\n%s p50 %s p99 %s", name, s.stages[i].p50, s.stages[i].p99)
	}
	fmt.Fprintf(&b, "\nexecutor completion overhead (tool runtime excluded) p50 %s p99 %s", s.executorCompletion.p50, s.executorCompletion.p99)
	fmt.Fprintf(&b, "\nthe driver's part over the turn: first tenth %s, last tenth %s\n%d bytes read from Postgres a step",
		s.driverFirst, s.driverLast, s.bytesPerStep)
	return b.String()
}

func (r *rig) steps(c *client, sid uuid.UUID, prompt, rule string, want int) stepStats {
	return r.stepsReadingAtMost(c, sid, prompt, rule, want, 0)
}

func (r *rig) stepsReadingAtMost(c *client, sid uuid.UUID, prompt, rule string, want int, limit int64) stepStats {
	t := r.t
	t.Helper()
	before := r.dbRead.Load()
	p := c.prompt(sid, prompt+": step until the scenario ends.", "")
	if limit > 0 {
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
	watch:
		for {
			select {
			case <-p.done:
				break watch
			case <-tick.C:
				if read := r.dbRead.Load() - before; read > limit {
					t.Fatalf("the %s turn read %d bytes from Postgres before it ended, more than %d: a step must read no more as the history grows", rule, read, limit)
				}
			}
		}
	}
	end := p.wait(t, time.Hour)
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
	completion := make([]time.Duration, 0, n)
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
		if res.OutputRef == nil || res.OutputRef.To < 1 {
			t.Fatalf("step %d: call %q stored no output chunk; a measured step's tool must print", k, call)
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
		executorWork := result.At.Sub(start.At) - sample.ToolRun
		if executorWork < 0 {
			t.Fatalf("step %d: tool runtime %s exceeds its start-to-result interval %s", k, sample.ToolRun, result.At.Sub(start.At))
		}
		completion = append(completion, executorWork)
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
		harness:            stage{p50: percentile(harness, 50), p99: percentile(harness, 99)},
		firstModelDelay:    reqs[0].Delay,
		total:              stage{p50: percentile(total, 50), p99: percentile(total, 99)},
		executorCompletion: stage{p50: percentile(completion, 50), p99: percentile(completion, 99)},
		driverFirst:        percentile(driver[:tenth], 50), driverLast: percentile(driver[n-tenth:], 50),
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

const idlePreloadPrompt = "e2e-idle: print 64 KiB."

func (r *rig) idleSessions(n int, prompt string, share float64) {
	r.t.Helper()
	s := r.setup(fmt.Sprintf("open %d idle sessions", n), share)
	const workers = 8
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() {
			for j := i; j < n; j += workers {
				if err := r.quickTurn(s.ctx, prompt); err != nil {
					errs <- fmt.Errorf("preload session %d of %d: %w", j+1, n, err)
					return
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		s.fatalf("an idle session's turn: %v", err)
	}
	s.end()
}

func (r *rig) quickTurn(ctx context.Context, prompt string) error {
	c, err := r.connect(ctx)
	if err != nil {
		return err
	}
	defer c.close()
	sid, err := c.open(r.workDir)
	if err != nil {
		return err
	}
	end, err := c.prompt(sid, prompt, "").end(2 * time.Minute)
	if err != nil {
		return err
	}
	if end.Code != string(event.CodeDone) {
		return fmt.Errorf("the turn of %s ended %+v", sid, end)
	}
	return nil
}

func (r *rig) idleMemory(p *proc) int64 {
	return r.memoryAfterRelease(p, `msg="legion-harness: idle"`, " idle_since_us=")
}

func (r *rig) busyMemory(p *proc) int64 {
	return r.memoryAfterRelease(p, `msg="legion-harness: released"`, " at_us=")
}

func (r *rig) memoryAfterRelease(p *proc, msg, key string) int64 {
	t := r.t
	t.Helper()
	conn, err := pgxConnect(r.ctx, r.dsn)
	if err != nil {
		t.Fatal(err)
	}
	var last time.Time
	query := `select max(at) from events`
	if p.role == "executor" {
		query = `select max(at) from events where author = 'executor'`
	}
	err = conn.QueryRow(r.ctx, query).Scan(&last)
	_ = conn.Close(r.ctx)
	if err != nil {
		t.Fatalf("read the last committed event time: %v", err)
	}
	waitForMemoryCondition(t, p.role+" to log "+msg+" after its workload", func() bool {
		data, err := os.ReadFile(p.log)
		if err != nil {
			t.Fatal(err)
		}
		for line := range bytes.Lines(data) {
			if bytes.Contains(line, []byte(msg)) {
				_, stamp, _ := bytes.Cut(bytes.TrimSpace(line), []byte(key))
				at, err := strconv.ParseInt(string(stamp), 10, 64)
				if err == nil && at >= last.UnixMicro() {
					return true
				}
			}
		}
		return false
	})
	return anonMemory(t, p.pid())
}

func waitForMemoryCondition(t *testing.T, what string, ready func() bool) {
	t.Helper()
	testwait.WithinPolling(t, testwait.Bounded(t, time.Minute, rigTeardown), testwait.Poll, what, ready)
}

func (r *rig) memoryWithToolsHeld(p *proc, n int) int64 {
	t := r.t
	t.Helper()
	c := r.dial()
	sids := make([]uuid.UUID, n)
	turns := make([]*pending, n)
	for i := range sids {
		sids[i] = r.session(c)
		turns[i] = c.prompt(sids[i], "e2e-busy: hold a tool until released.", "")
	}
	held := func(sid uuid.UUID) bool {
		evs := r.events(sid)
		return len(ofKind(evs, event.KindToolStarted)) == 1 && len(ofKind(evs, event.KindToolResult)) == 0
	}
	for _, sid := range sids {
		waitForMemoryCondition(t, "a busy turn to be held on a tool", func() bool { return held(sid) })
	}
	most := r.sampleBusyMemory(p)
	for _, sid := range sids {
		if !held(sid) {
			t.Fatalf("the tool in session %s left its hold before the readings ended: did not read %d turns held at once", sid, n)
		}
	}
	if err := os.WriteFile(filepath.Join(r.workDir, "e2e-release-busy-tools"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, turn := range turns {
		if end := turn.wait(t, 2*time.Minute); end.Code != string(event.CodeDone) {
			t.Fatalf("a held tool turn ended %s, want done", end.Code)
		}
	}
	return most
}

func (r *rig) sampleBusyMemory(p *proc) int64 {
	r.t.Helper()
	most := anonMemory(r.t, p.pid())
	ticks := time.NewTicker(500 * time.Millisecond)
	defer ticks.Stop()
	for range 4 {
		testwait.Receive(r.t, "the next busy memory sample", ticks.C)
		most = max(most, anonMemory(r.t, p.pid()))
	}
	return most
}

func (r *rig) fixture(size int, share float64, extra ...string) (uuid.UUID, int64) {
	t := r.t
	t.Helper()
	var stdout, stderr bytes.Buffer
	args := []string{"--dsn-file", r.dsnFile, "--mib", strconv.Itoa(size),
		"--owner", rigOwnerActor, "--executor-id", executorID, "--dir", r.workDir}
	path := binary(t, "historyfixture")
	what := fmt.Sprintf("write the %d MiB history", size)
	if len(extra) > 0 {
		what += " (" + strings.Join(extra, " ") + ")"
	}
	s := r.setup(what, share)
	cmd := exec.CommandContext(s.ctx, path, append(args, extra...)...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		s.fatalf("historyfixture --mib %d: %v\n%s", size, err, stderr.String())
	}
	s.end()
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

func (r *rig) prepareHistoryStorage() {
	t := r.t
	t.Helper()
	conn, err := pgxConnect(r.ctx, r.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(r.ctx)
	if _, err := conn.Exec(r.ctx, `alter table events set unlogged;
		alter table output_chunks set unlogged`); err != nil {
		t.Fatalf("set storage for history fixtures: %v", err)
	}
}

func (r *rig) cloneHistory(source uuid.UUID, copies []uuid.UUID, minBytes int64, share float64) {
	t := r.t
	t.Helper()
	s := r.setup(fmt.Sprintf("copy the %d MiB history %d times", minBytes>>20, len(copies)), share)
	for i := range copies {
		copies[i] = uuid.New()
	}
	conn, err := pgxConnect(s.ctx, r.dsn)
	if err != nil {
		s.fatalf("connect: %v", err)
	}
	defer conn.Close(r.ctx)
	tx, err := conn.Begin(s.ctx)
	if err != nil {
		s.fatalf("begin: %v", err)
	}
	defer tx.Rollback(r.ctx)
	var events, chunks, logicalBytes int64
	if err := tx.QueryRow(s.ctx, `select event_rows, chunk_rows, event_bytes + chunk_bytes
		from (select count(*) as event_rows, coalesce(sum(octet_length(body::text) + coalesce(octet_length(raw), 0)), 0) as event_bytes
			from events where session_id = $1) as events,
			(select count(*) as chunk_rows, coalesce(sum(octet_length(bytes)), 0) as chunk_bytes
			from output_chunks where session_id = $1) as chunks`, source).Scan(&events, &chunks, &logicalBytes); err != nil {
		s.fatalf("measure history fixture %s: %v", source, err)
	}
	if events == 0 || chunks == 0 || logicalBytes < minBytes {
		t.Fatalf("history fixture %s is incomplete: %d events, %d output chunks, %d logical bytes (want at least %d)", source, events, chunks, logicalBytes, minBytes)
	}
	var id, dir, incarnation string
	if err := tx.QueryRow(s.ctx, `select body ->> 'executor_id', body ->> 'workspace_dir', body ->> 'executor_incarnation'
		from events where session_id = $1 and kind = 'tool_started' and author = 'executor' order by seq limit 1`,
		source).Scan(&id, &dir, &incarnation); err != nil {
		s.fatalf("read seed registration from %s: %v", source, err)
	}
	removeSeed := seedHistoricalExecutor(t, r, tx, id, incarnation)
	if _, err := tx.Exec(s.ctx, `alter table events disable trigger events_start_reaper`); err != nil {
		s.fatalf("disable the reaper trigger for the copies: %v", err)
	}
	for _, copy := range []struct {
		table, sql string
		args       []any
		rows       int64
	}{
		{"sessions", `insert into sessions
			(id, root_id, depth, agent, agent_digest, workspace, tools, env, lease_epoch,
			 head_seq, checkpoint_seq, owner, ancestors, definition_origin, definition_digest)
			select id_copy, id_copy, depth, agent, agent_digest, jsonb_build_object('executor_id', $3::text, 'dir', $4::text), tools, env, lease_epoch,
			 head_seq, checkpoint_seq, owner, ancestors, definition_origin, definition_digest
			from sessions cross join unnest($2::uuid[]) as copy(id_copy)
			where id = $1 and parent_id is null and not unfinished and lease_owner is null and cardinality(stop_pending) = 0`,
			[]any{source, copies, id, dir}, 1},
		{"events", `insert into events (session_id, seq, kind, at, author, epoch, body, raw, actor, actor_via)
			select id_copy, seq, kind, at, author, epoch, body, raw, actor, actor_via
			from events cross join unnest($2::uuid[]) as copy(id_copy) where session_id = $1`, []any{source, copies}, events},
		{"output_chunks", `insert into output_chunks (session_id, call_id, n, bytes)
			select id_copy, call_id, n, bytes
			from output_chunks cross join unnest($2::uuid[]) as copy(id_copy) where session_id = $1`, []any{source, copies}, chunks},
		{"sessions (workspace and reapers)", `update sessions as copied set workspace = src.workspace, reapers = src.reapers from sessions as src
			where src.id = $1 and copied.id = any($2::uuid[])`, []any{source, copies}, 1},
	} {
		result, err := tx.Exec(s.ctx, copy.sql, copy.args...)
		if err != nil {
			s.fatalf("copy history fixture %s: %v", copy.table, err)
		}
		if want := copy.rows * int64(len(copies)); result.RowsAffected() != want {
			t.Fatalf("copied %d history fixture rows into %s, want %d", result.RowsAffected(), copy.table, want)
		}
	}
	if _, err := tx.Exec(s.ctx, `alter table events enable trigger events_start_reaper`); err != nil {
		s.fatalf("enable the reaper trigger after the copies: %v", err)
	}
	removeSeed()
	if err := tx.Commit(s.ctx); err != nil {
		s.fatalf("commit the copies: %v", err)
	}
	s.end()
	t.Logf("cloned %s into %d distinct histories (%d event rows, %d output chunks, %d logical bytes each)",
		source, len(copies), events, chunks, logicalBytes)
}

type diagProf struct {
	heap       map[string]float64
	goroutines map[string]float64
	stacks     map[string]string
	stats      map[string]float64
}

var diagRecord = regexp.MustCompile(`^(\d+): (\d+) \[(\d+): (\d+)\] @`)
var diagGoroutine = regexp.MustCompile(`^(\d+) @`)
var diagStat = regexp.MustCompile(`^# (\w+) = (\d+)`)

// diagProcCounts counts the process's open descriptors, its unix sockets among them, and its
// live child processes, summed over every thread's children list.
func diagProcCounts(pid int, stats map[string]float64) {
	fds, _ := os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid))
	stats["proc fds"] = float64(len(fds))
	for _, fd := range fds {
		target, err := os.Readlink(fmt.Sprintf("/proc/%d/fd/%s", pid, fd.Name()))
		if err != nil {
			continue
		}
		switch {
		case strings.HasPrefix(target, "socket:"):
			stats["proc socket fds"]++
		case strings.Contains(target, "pidfd"):
			stats["proc pidfds"]++
		case strings.HasPrefix(target, "pipe:"):
			stats["proc pipe fds"]++
		}
	}
	tasks, _ := os.ReadDir(fmt.Sprintf("/proc/%d/task", pid))
	for _, task := range tasks {
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/task/%s/children", pid, task.Name()))
		if err != nil {
			continue
		}
		stats["proc children"] += float64(len(strings.Fields(string(raw))))
	}
	stats["proc threads"] = float64(len(tasks))
	if raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid)); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			name, value, ok := strings.Cut(line, ":")
			if !ok || !strings.HasPrefix(name, "Rss") && name != "VmRSS" {
				continue
			}
			fields := strings.Fields(value)
			if len(fields) > 0 {
				v, _ := strconv.ParseFloat(fields[0], 64)
				stats["status "+name] = v * 1024
			}
		}
	}
}

func diagProfile(t *testing.T, r *rig, p *proc) diagProf {
	t.Helper()
	dir := filepath.Join(r.dir, "profiles")
	before, _ := filepath.Glob(filepath.Join(dir, "*.done"))
	if err := syscall.Kill(p.pid(), syscall.SIGUSR2); err != nil {
		t.Fatal(err)
	}
	var done string
	testwait.WithinPolling(t, time.Minute, testwait.Poll, "a profile", func() bool {
		after, _ := filepath.Glob(filepath.Join(dir, "*.done"))
		for _, a := range after {
			if !slices.Contains(before, a) {
				done = a
				return true
			}
		}
		return false
	})
	base := strings.TrimSuffix(done, ".done")
	out := diagProf{heap: map[string]float64{}, goroutines: map[string]float64{}, stacks: map[string]string{}, stats: map[string]float64{}}
	diagProcCounts(p.pid(), out.stats)
	parse := func(path string, heap bool) {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		var value float64
		var frames []string
		var full []string
		flush := func() {
			if value == 0 || len(frames) == 0 {
				value, frames, full = 0, nil, nil
				return
			}
			key := strings.Join(frames[:min(len(frames), 6)], " < ")
			if heap {
				out.heap[key] += value
			} else {
				out.goroutines[key] += value
			}
			if _, ok := out.stacks[key]; !ok {
				out.stacks[key] = strings.Join(full[:min(len(full), 14)], "\n\t\t")
			}
			value, frames, full = 0, nil, nil
		}
		for sc.Scan() {
			line := sc.Text()
			if heap {
				if m := diagStat.FindStringSubmatch(line); m != nil {
					v, _ := strconv.ParseFloat(m[2], 64)
					out.stats["memstats "+m[1]] = v
					continue
				}
				if m := diagRecord.FindStringSubmatch(line); m != nil {
					flush()
					objects, _ := strconv.ParseFloat(m[1], 64)
					size, _ := strconv.ParseFloat(m[2], 64)
					if objects > 0 {
						avg := size / objects
						value = size / (1 - math.Exp(-avg/float64(16<<10)))
					}
					continue
				}
			} else if m := diagGoroutine.FindStringSubmatch(line); m != nil {
				flush()
				value, _ = strconv.ParseFloat(m[1], 64)
				continue
			}
			if rest, ok := strings.CutPrefix(line, "#\t"); ok {
				fields := strings.Fields(rest)
				if len(fields) >= 3 {
					fn := fields[1]
					if i := strings.LastIndex(fn, "+0x"); i > 0 {
						fn = fn[:i]
					}
					frames = append(frames, fn)
					full = append(full, fn+" "+fields[2])
				}
				continue
			}
			if strings.TrimSpace(line) == "" {
				flush()
			}
		}
		flush()
	}
	parse(base+"-heap.txt", true)
	parse(base+"-goroutine.txt", false)
	return out
}

func diagCompare(t *testing.T, a, b diagProf) {
	t.Helper()
	type row struct {
		key  string
		diff float64
	}
	report := func(name string, x, y map[string]float64, unit float64, floor float64) {
		var rows []row
		var total, totalA float64
		for k, v := range y {
			total += v
			if d := v - x[k]; d != 0 {
				rows = append(rows, row{k, d})
			}
		}
		for k, v := range x {
			totalA += v
			if _, ok := y[k]; !ok {
				rows = append(rows, row{k, -v})
			}
		}
		slices.SortFunc(rows, func(p, q row) int { return int(math.Copysign(1, math.Abs(q.diff)-math.Abs(p.diff))) })
		t.Logf("DIAG %s: total at 50 %.1f, at 1000 %.1f (unit %.0f)", name, totalA/unit, total/unit, unit)
		for i, rw := range rows {
			if i >= 25 || math.Abs(rw.diff) < floor {
				break
			}
			t.Logf("DIAG %s diff %+.1f: %s\n\t\t%s", name, rw.diff/unit, rw.key, b.stacks[rw.key]+a.stacks[rw.key])
		}
	}
	report("heap KiB", a.heap, b.heap, 1024, 64*1024)
	report("goroutines", a.goroutines, b.goroutines, 1, 20)
	var names []string
	for k := range b.stats {
		names = append(names, k)
	}
	for k := range a.stats {
		if _, ok := b.stats[k]; !ok {
			names = append(names, k)
		}
	}
	slices.Sort(names)
	for _, k := range names {
		d := b.stats[k] - a.stats[k]
		t.Logf("DIAG stat %s: at 50 %.0f, at 1000 %.0f, diff %+.0f (%+.1f KiB, %+.1f per session)", k, a.stats[k], b.stats[k], d, d/1024, d/950)
	}
}
