package driver

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	imagepng "image/png"
	"log/slog"
	"math"
	"math/rand/v2"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A driver whose memory budget holds one turn takes no second busy session while the first runs:
// the second waits in the log, unleased, and its turn runs once the first session lets go.
func TestADriverTakesNoSessionItsMemoryBudgetCannotHold(t *testing.T) {
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.", "fake/m1")
	first := r.session(sessionlog.SessionSpec{Agent: "coder"})
	second := r.session(sessionlog.SessionSpec{Agent: "coder"})
	called, release := make(chan string, 2), make(chan struct{})
	r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
		called <- req.lastUser()
		select {
		case <-release:
			return say("done"), nil
		case <-ctx.Done():
			return agentloop.CallResult{}, ctx.Err()
		}
	}
	const window = 10_000
	d, _ := r.start("driver", func(c *Config) {
		p := c.Deployment.Providers["fake"]
		p.Models = map[string]agentdef.ModelEntry{"m1": {ContextWindow: window}}
		c.Deployment.Providers["fake"] = p
		c.MemoryBudget = idleMemory + turnMemory(window)
	})
	r.send(first, "first", "first")
	if got := testwait.Receive(t, "the first session's model call", called); got != "first" {
		t.Fatalf("the first model call was sent %q", got)
	}
	r.send(second, "second", "second")
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the second session to wait for room", func() bool {
		_, _, waiting := d.Admission()
		return waiting == 1
	})
	if owner := r.head(second).LeaseOwner; owner != "" || len(called) != 0 {
		t.Fatalf("with one turn's room taken, the second session is leased to %q and %d more model calls started", owner, len(called))
	}
	close(release)
	if got := testwait.Receive(t, "the second session's model call", called); got != "second" {
		t.Fatalf("the second model call was sent %q", got)
	}
	r.await(first, "the first turn to end", turnEnded(1))
	r.await(second, "the second turn to end", turnEnded(1))
	r.awaitRelease(first)
	r.awaitRelease(second)
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the reservations to end", func() bool {
		reserved, _, waiting := d.Admission()
		return reserved == 0 && waiting == 0
	})
}

// The soft memory limit comes back to the idle allowance however a turn ends: after a turn whose
// model call failed, and after a turn the driver stopped in the middle of its model call. While a
// turn runs, it is the idle allowance and the turn's reservation.
func TestTheSoftLimitComesBackWhenAFailedOrStoppedTurnEnds(t *testing.T) {
	t.Setenv("GOMEMLIMIT", "")
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.", "fake/m1")
	failing := r.session(sessionlog.SessionSpec{Agent: "coder"})
	held := r.session(sessionlog.SessionSpec{Agent: "coder"})
	called := make(chan string, 2)
	r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
		called <- req.lastUser()
		if req.lastUser() == "fail" {
			return failed("the provider broke"), nil
		}
		<-ctx.Done()
		return agentloop.CallResult{}, ctx.Err()
	}
	const window = 10_000
	var rec limitRecord
	d, stop := r.start("driver", func(c *Config) {
		p := c.Deployment.Providers["fake"]
		p.Models = map[string]agentdef.ModelEntry{"m1": {ContextWindow: window}}
		c.Deployment.Providers["fake"] = p
		c.MemoryBudget, c.MemoryLimit = idleMemory+2*turnMemory(window), rec.limit
	})
	followed := func(what string, idle bool) {
		t.Helper()
		testwait.WithinPolling(t, 10*time.Second, testwait.Poll, what, func() bool {
			reserved, _, _ := d.Admission()
			limit, _ := rec.last()
			return limit == idleMemory+reserved && (reserved == 0) == idle
		})
	}
	followed("the idle allowance before any turn", true)
	r.send(failing, "fail", "fail")
	testwait.Receive(t, "the failing model call", called)
	r.await(failing, "the failed turn to end", turnEnded(1))
	r.awaitRelease(failing)
	followed("the idle allowance after the failed turn", true)
	r.send(held, "hold", "hold")
	testwait.Receive(t, "the held model call", called)
	followed("the idle allowance and the held turn's reservation", false)
	stop()
	followed("the idle allowance after the driver stopped the held turn", true)
}

// Room goes to waiting sessions oldest first, a newcomer never passes them, a repeated notice keeps
// a waiting session's place, and a smaller reservation lets more sessions in.
func TestAdmissionKeepsTheWaitingOrder(t *testing.T) {
	const turn = 10 << 20
	a := memoryAdmission{budget: idleMemory + 2*turn}
	ids := make([]uuid.UUID, 5)
	for i := range ids {
		ids[i] = uuid.New()
	}
	for i, want := range []struct{ admitted, queued bool }{{true, false}, {true, false}, {false, true}, {false, true}} {
		if admitted, queued := a.admit(ids[i], turn); admitted != want.admitted || queued != want.queued {
			t.Fatalf("session %d: admitted %v, queued %v; want %v, %v", i, admitted, queued, want.admitted, want.queued)
		}
	}
	if admitted, queued := a.admit(ids[2], turn); admitted || queued {
		t.Fatal("a repeated notice moved a waiting session")
	}
	a.resize(turn, turn/2)
	if got := a.take(turn); len(got) != 0 {
		t.Fatalf("%v started with half a turn's room", got)
	}
	a.resize(turn/2, 0)
	if admitted, _ := a.admit(ids[4], turn/4); admitted {
		t.Fatal("a newcomer passed the waiting sessions")
	}
	if got := a.take(turn); !slices.Equal(got, ids[2:3]) || a.reserved != 2*turn {
		t.Fatalf("room for one turn started %v with %d reserved; want the oldest waiting session and two turns", got, a.reserved)
	}
	a.resize(turn, 0)
	a.resize(turn, 0)
	if got := a.take(turn / 4); !slices.Equal(got, []uuid.UUID{ids[3], ids[4]}) || len(a.waiting) != 0 {
		t.Fatalf("freed room started %v, leaving %v waiting", got, a.waiting)
	}
}

// limitRecord records each soft memory limit set, as debug.SetMemoryLimit takes it.
type limitRecord struct {
	mu  sync.Mutex
	set []int64
}

func (r *limitRecord) limit(v int64) int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.set = append(r.set, v)
	return 0
}

// last is the limit set last and how many were set, -1 where none was.
func (r *limitRecord) last() (int64, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.set) == 0 {
		return -1, 0
	}
	return r.set[len(r.set)-1], len(r.set)
}

// The soft memory limit follows every change of a reservation, to the process's idle allowance
// (the driver's and, beside it, the rest of the process's) and every reservation: a session
// admitted, one that waits or that another driver takes (no change), a reservation that shrinks
// to the routes' window or grows with the window, a loop's end that starts a waiting session, and
// the last loop's end, which leaves the idle allowance alone.
func TestTheSoftLimitFollowsEveryReservation(t *testing.T) {
	t.Setenv("GOMEMLIMIT", "")
	const turn, beside = 10 << 20, 4 << 20
	var rec limitRecord
	a := newMemoryAdmission(Config{MemoryBudget: idleMemory + beside + 2*turn, MemoryBeside: beside, MemoryLimit: rec.limit}, slog.Default())
	ids := make([]uuid.UUID, 4)
	for i := range ids {
		ids[i] = uuid.New()
	}
	for _, step := range []struct {
		name     string
		do       func()
		reserved int64
	}{
		{"no turn yet", func() {}, 0},
		{"the first is admitted", func() { a.admit(ids[0], turn) }, turn},
		{"the second is admitted", func() { a.admit(ids[1], turn) }, 2 * turn},
		{"the third waits", func() { a.admit(ids[2], turn) }, 2 * turn},
		{"another driver takes the third", func() { a.forget(ids[2]) }, 2 * turn},
		{"the fourth waits", func() { a.admit(ids[3], turn) }, 2 * turn},
		{"the first's routes need less", func() { a.resize(turn, turn/2) }, turn + turn/2},
		{"the first's window grows", func() { a.resize(turn/2, turn/2+1<<20) }, turn + turn/2 + 1<<20},
		{"the second's loop ends and the fourth starts", func() { a.resize(turn, 0); a.take(turn) }, turn + turn/2 + 1<<20},
		{"the first's loop ends", func() { a.resize(turn/2+1<<20, 0) }, turn},
		{"the fourth's loop ends", func() { a.resize(turn, 0) }, 0},
	} {
		step.do()
		limit, _ := rec.last()
		if a.reserved != step.reserved || limit != idleMemory+beside+step.reserved {
			t.Fatalf("%s: %d reserved and a limit of %d; want %d and %d", step.name, a.reserved, limit, step.reserved, idleMemory+beside+step.reserved)
		}
	}
}

// With no budget the driver lifts the soft memory limit and moves it no more; with GOMEMLIMIT in
// the environment it sets none at all, budget or not, and says so once.
func TestTheSoftLimitIsLiftedWithNoBudgetAndLeftToGOMEMLIMIT(t *testing.T) {
	exercise := func(a *memoryAdmission) {
		sid := uuid.New()
		a.admit(sid, 10<<20)
		a.resize(10<<20, 0)
		a.take(10 << 20)
	}
	t.Setenv("GOMEMLIMIT", "")
	var lifted limitRecord
	a := newMemoryAdmission(Config{MemoryLimit: lifted.limit}, slog.Default())
	exercise(&a)
	if limit, n := lifted.last(); limit != math.MaxInt64 || n != 1 {
		t.Fatalf("with no budget the limits set end at %d after %d; want math.MaxInt64, once", limit, n)
	}
	t.Setenv("GOMEMLIMIT", "300MiB")
	for _, budget := range []int64{0, 1 << 30} {
		var rec limitRecord
		var logged bytes.Buffer
		a := newMemoryAdmission(Config{MemoryBudget: budget, MemoryLimit: rec.limit}, slog.New(slog.NewTextHandler(&logged, nil)))
		exercise(&a)
		if _, n := rec.last(); n != 0 {
			t.Fatalf("budget %d: with GOMEMLIMIT set the driver set %d limits", budget, n)
		}
		if n := strings.Count(logged.String(), "GOMEMLIMIT is set"); n != 1 {
			t.Fatalf("budget %d: the driver said %d times that GOMEMLIMIT is set:\n%s", budget, n, logged.String())
		}
	}
}

// A live heap past the soft limit, as where turns hold more than their reservations, does not
// stall the process: the runtime keeps the collector to at most about half the CPU, and the work
// finishes in a small multiple of its time with no limit. The test reads the work's time and the
// collector's share of the CPU with no limit and with one at a quarter of the live heap. Not
// parallel: it sets the process's limit.
func TestALiveHeapPastTheSoftLimitKeepsWorking(t *testing.T) {
	live := make([][]byte, 64)
	for i := range live {
		live[i] = bytes.Repeat([]byte{byte(i)}, 1<<20)
	}
	work := func(limit int64) (time.Duration, float64) {
		old := debug.SetMemoryLimit(limit)
		defer debug.SetMemoryLimit(old)
		runtime.GC()
		samples := []metrics.Sample{{Name: "/cpu/classes/gc/total:cpu-seconds"}, {Name: "/cpu/classes/total:cpu-seconds"}}
		metrics.Read(samples)
		gc0, all0 := samples[0].Value.Float64(), samples[1].Value.Float64()
		start := time.Now()
		var sink [][]byte
		for i := range 16 << 10 {
			// 512 MiB in all, the last 4 MiB of it held at a time, as a turn's stream would.
			sink = append(sink, make([]byte, 32<<10))
			if i%128 == 127 {
				sink = sink[:0]
			}
		}
		took := time.Since(start)
		metrics.Read(samples)
		runtime.KeepAlive(sink)
		return took, (samples[0].Value.Float64() - gc0) / max(samples[1].Value.Float64()-all0, 1e-9)
	}
	free, freeGC := work(math.MaxInt64)
	over, overGC := work(16 << 20)
	runtime.KeepAlive(live)
	t.Logf("512 MiB of work beside a 64 MiB live heap: %v with no limit (collector %.0f%% of the CPU), %v with a 16 MiB limit (%.0f%%)",
		free, 100*freeGC, over, 100*overGC)
	if over > 5*free+500*time.Millisecond || overGC > 0.75 {
		t.Fatalf("past the limit the work took %v with the collector at %.0f%% of the CPU, against %v with none", over, 100*overGC, free)
	}
}

// A model whose catalog gives no context window is reserved for unknownWindow, also beside a
// smaller known one; a deployment that lists no model at all is too.
func TestTheLargestWindowCountsModelsWithNone(t *testing.T) {
	for _, tc := range []struct {
		windows []int
		want    int
	}{{nil, unknownWindow}, {[]int{32_000}, 32_000}, {[]int{1_000_000, 32_000}, 1_000_000}, {[]int{32_000, 0}, unknownWindow}} {
		models := map[string]agentdef.ModelEntry{}
		for i, w := range tc.windows {
			models[string(rune('a'+i))] = agentdef.ModelEntry{ContextWindow: w}
		}
		d := agentdef.Deployment{Providers: map[string]agentdef.Provider{"p": {Models: models}}}
		if got := deploymentWindow(d); got != tc.want {
			t.Errorf("windows %v: reserved for %d tokens, want %d", tc.windows, got, tc.want)
		}
	}
}

// gatedModel answers each session's call when that session's text is released.
type gatedModel struct {
	mu      sync.Mutex
	gates   map[string]chan struct{}
	called  chan string
	byOwner map[string]int
}

func newGatedModel(texts ...string) *gatedModel {
	g := &gatedModel{gates: map[string]chan struct{}{}, called: make(chan string, 64)}
	for _, s := range texts {
		g.gates[s] = make(chan struct{})
	}
	return g
}

func (g *gatedModel) release(text string) { close(g.gates[text]) }

func (g *gatedModel) script(ctx context.Context, req request) (agentloop.CallResult, error) {
	text := req.lastUser()
	g.called <- text
	g.mu.Lock()
	gate := g.gates[text]
	g.mu.Unlock()
	if gate == nil {
		return say("done"), nil
	}
	select {
	case <-gate:
		return say("done"), nil
	case <-ctx.Done():
		return agentloop.CallResult{}, ctx.Err()
	}
}

func oneTurnBudget(window int) func(*Config) {
	return func(c *Config) {
		p := c.Deployment.Providers["fake"]
		p.Models = map[string]agentdef.ModelEntry{"m1": {ContextWindow: window}}
		c.Deployment.Providers["fake"] = p
		c.MemoryBudget = idleMemory + turnMemory(window)
	}
}

func waitsFor(d *Driver, sid uuid.UUID) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Contains(d.memory.waiting, sid)
}

// Two drivers each with room for one turn: a third session waits, unleased, and runs when either
// frees room. Afterwards no reservation or waiting entry is left, and the stale entry the other
// driver kept costs no extra lease acquisition (lease epoch counts acquisitions).
func TestReviewTwoDriversShareWaitingSessions(t *testing.T) {
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.", "fake/m1")
	g := newGatedModel("s1", "s2", "s3")
	r.model.script = g.script
	const window = 10_000
	a, _ := r.start("driver-a", oneTurnBudget(window))
	b, _ := r.start("driver-b", oneTurnBudget(window))
	s := []uuid.UUID{r.session(sessionlog.SessionSpec{Agent: "coder"}), r.session(sessionlog.SessionSpec{Agent: "coder"}), r.session(sessionlog.SessionSpec{Agent: "coder"})}
	r.send(s[0], "s1", "s1")
	testwait.Receive(t, "s1's call", g.called)
	r.send(s[1], "s2", "s2")
	testwait.Receive(t, "s2's call", g.called)
	if r.head(s[0]).LeaseOwner == r.head(s[1]).LeaseOwner {
		t.Fatalf("both sessions are on %q; each driver has room for one", r.head(s[0]).LeaseOwner)
	}
	r.send(s[2], "s3", "s3")
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "s3 to wait on both drivers", func() bool {
		return waitsFor(a, s[2]) && waitsFor(b, s[2])
	})
	if owner := r.head(s[2]).LeaseOwner; owner != "" {
		t.Fatalf("s3 leased to %q with no room", owner)
	}
	g.release("s1")
	if got := testwait.Receive(t, "s3's call", g.called); got != "s3" {
		t.Fatalf("next call %q", got)
	}
	g.release("s3")
	r.await(s[2], "s3's turn", turnEnded(1))
	r.awaitRelease(s[2])
	epochAfterS3 := r.head(s[2]).Epoch
	g.release("s2")
	r.await(s[1], "s2's turn", turnEnded(1))
	for _, sid := range s {
		r.awaitRelease(sid)
	}
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "reservations and waits to end", func() bool {
		ra, _, wa := a.Admission()
		rb, _, wb := b.Admission()
		return ra == 0 && rb == 0 && wa == 0 && wb == 0
	})
	time.Sleep(500 * time.Millisecond)
	if e := r.head(s[2]).Epoch; e != epochAfterS3 {
		t.Errorf("s3 had no work after its turn, yet its lease was acquired %d more time(s): the other driver's stale waiting entry resumed it", e-epochAfterS3)
	}
}

// A driver with a waiting session stops; a new driver started later runs both sessions.
func TestReviewWaitingSessionSurvivesARestart(t *testing.T) {
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.", "fake/m1")
	g := newGatedModel("s1", "s2")
	r.model.script = g.script
	const window = 10_000
	a, stopA := r.start("driver-a", oneTurnBudget(window))
	s1, s2 := r.session(sessionlog.SessionSpec{Agent: "coder"}), r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(s1, "s1", "s1")
	testwait.Receive(t, "s1's call", g.called)
	r.send(s2, "s2", "s2")
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "s2 to wait", func() bool {
		_, _, w := a.Admission()
		return w == 1
	})
	stopA()
	r.awaitRelease(s1)
	g.release("s1")
	g.release("s2")
	b, _ := r.start("driver-b", oneTurnBudget(window))
	r.await(s1, "s1's turn after the restart", turnEnded(1))
	r.await(s2, "s2's turn after the restart", turnEnded(1))
	r.awaitRelease(s1)
	r.awaitRelease(s2)
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "reservations and waits to end", func() bool {
		rb, _, wb := b.Admission()
		return rb == 0 && wb == 0
	})
}

// A deployment with a large window reserves it for a session until its routes are read, then only
// what its own route needs: two small-window sessions run at once under a budget that holds one
// large-window turn and two small ones.
func TestReviewResumeShrinksTheReservation(t *testing.T) {
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.", "fake/m1")
	g := newGatedModel("s1", "s2")
	r.model.script = g.script
	const small, large = 10_000, 1_000_000
	d, _ := r.start("driver", func(c *Config) {
		p := c.Deployment.Providers["fake"]
		p.Models = map[string]agentdef.ModelEntry{"m1": {ContextWindow: small}, "m2": {ContextWindow: large}}
		c.Deployment.Providers["fake"] = p
		c.MemoryBudget = idleMemory + turnMemory(large) + turnMemory(small)
	})
	s1, s2 := r.session(sessionlog.SessionSpec{Agent: "coder"}), r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(s1, "s1", "s1")
	testwait.Receive(t, "s1's call", g.called)
	r.send(s2, "s2", "s2")
	if got := testwait.Receive(t, "s2's call while s1 runs", g.called); got != "s2" {
		t.Fatalf("next call %q", got)
	}
	reserved, _, waiting := d.Admission()
	if reserved != 2*turnMemory(small) || waiting != 0 {
		t.Fatalf("reserved %d with %d waiting; want two small reservations", reserved, waiting)
	}
	g.release("s1")
	g.release("s2")
	r.await(s1, "s1's turn", turnEnded(1))
	r.await(s2, "s2's turn", turnEnded(1))
}

// A budget that cannot hold one turn of the deployment's largest window is refused at New.
func TestReviewABudgetBelowOneTurnIsRefused(t *testing.T) {
	r := newRig(t, rigOptions{})
	cfg := Config{Log: r.log, Model: r.model.call, Owner: "x",
		Executor: func(context.Context, string) (executor.Commander, error) { return nil, nil },
		Agents:   func(string) ([]byte, string, error) { return nil, "", nil },
		Deployment: agentdef.Deployment{Providers: map[string]agentdef.Provider{"fake": {API: agentloop.OpenAIResponses, BaseURL: "http://127.0.0.1:9", TokenFile: "/nonexistent",
			Models: map[string]agentdef.ModelEntry{"m1": {ContextWindow: 1_000_000}}}}},
		MemoryBudget: idleMemory + turnMemory(1_000_000) - 1}
	_, err := New(cfg)
	if err == nil || !strings.Contains(err.Error(), "holds no turn") {
		t.Fatalf("New with a budget below one turn: %v", err)
	}
	t.Log(err)
}

// A driver sets the Go collector's percent it is given when it is made. A GOGC in the environment
// wins: the driver sets none and says so, once. A percent below 1 is refused at New.
func TestADriverSetsItsGCPercentUnlessGOGCIsSet(t *testing.T) {
	r := newRig(t, rigOptions{})
	made := func(percent int) ([]int, string, error) {
		var set []int
		var logged bytes.Buffer
		cfg := Config{Log: r.log, Model: r.model.call, Owner: "x",
			Executor: func(context.Context, string) (executor.Commander, error) { return nil, nil },
			Agents:   func(string) ([]byte, string, error) { return nil, "", nil },
			Deployment: agentdef.Deployment{Providers: map[string]agentdef.Provider{"fake": {API: agentloop.OpenAIResponses, BaseURL: "http://127.0.0.1:9", TokenFile: "/nonexistent",
				Models: map[string]agentdef.ModelEntry{"m1": {ContextWindow: 200_000}}}}},
			Logger:    slog.New(slog.NewTextHandler(&logged, nil)),
			GCPercent: percent, SetGCPercent: func(p int) int { set = append(set, p); return 100 }}
		_, err := New(cfg)
		return set, logged.String(), err
	}
	t.Setenv("GOGC", "")
	if set, _, err := made(85); err != nil || !slices.Equal(set, []int{85}) {
		t.Fatalf("with no GOGC the driver set %v (%v); want 85, once", set, err)
	}
	if set, _, err := made(0); err == nil || !strings.Contains(err.Error(), "GCPercent must be at least 1") || len(set) != 0 {
		t.Fatalf("a GC percent of 0: set %v, error %v; want it refused and none set", set, err)
	}
	t.Setenv("GOGC", "60")
	set, logged, err := made(85)
	if err != nil || len(set) != 0 || strings.Count(logged, "GOGC is set") != 1 {
		t.Fatalf("with GOGC=60 the driver set %v (%v) and logged:\n%s\nwant none set and one line that GOGC is set", set, err, logged)
	}
}

// A session is reserved for its routes' largest window, unknownWindow for a route whose catalog
// entry gives none, and the deployment's largest with no route. Its window's encoded bytes raise
// the reservation past that, a later route change grows it, and nothing shrinks it while the loop
// runs.
func TestAReservationFollowsRoutesAndBytes(t *testing.T) {
	d := &Driver{window: 922_000, memory: memoryAdmission{budget: 1 << 40}}
	route := func(window int) modelcall.Route {
		return modelcall.Route{Entry: agentdef.ModelEntry{ContextWindow: window}}
	}
	s := &session{d: d}
	for _, tc := range []struct {
		routes []modelcall.Route
		want   int
	}{{nil, 922_000}, {[]modelcall.Route{route(0)}, unknownWindow}, {[]modelcall.Route{route(0), route(922_000)}, 922_000}, {[]modelcall.Route{route(32_000)}, 32_000}} {
		s.routes = tc.routes
		if got := s.reservedWindow(); got != tc.want {
			t.Errorf("%d routes: reserved for %d tokens, want %d", len(tc.routes), got, tc.want)
		}
	}
	s.routes = []modelcall.Route{route(32_000)}
	s.entry = &entry{reserved: turnMemory(32_000)}
	d.memory.reserved = s.entry.reserved
	ev := mustEvent(t, event.KindInput, event.AuthorGateway, event.Input{Items: []event.Item{event.Text(event.RoleUser, strings.Repeat("i", 2<<20))}})
	ev.Seq = 1
	s.window.Append(ev)
	s.grow()
	bytes := turnFixed + heldByteMemory*int64(len(ev.Body))
	if s.entry.reserved != bytes || d.memory.reserved != bytes {
		t.Fatalf("a 2 MiB input left the reservation at %d (driver %d); want %d", s.entry.reserved, d.memory.reserved, bytes)
	}
	s.routes = []modelcall.Route{route(922_000)}
	s.grow()
	if want := turnMemory(922_000); want <= bytes || s.entry.reserved != want || d.memory.reserved != want {
		t.Fatalf("a route of 922,000 tokens left the reservation at %d; want %d", s.entry.reserved, want)
	}
	s.routes = []modelcall.Route{route(1_000)}
	s.grow()
	if s.entry.reserved != turnMemory(922_000) {
		t.Fatalf("a smaller route shrank a running session's reservation to %d", s.entry.reserved)
	}
}

// A window that holds more bytes than its route's window is reserved for them: a session resumed
// with a 600×600 image (few tokens, about 1.9 MB encoded) keeps a second session waiting under a
// budget that holds two small turns.
func TestAWindowsBytesRaiseItsReservation(t *testing.T) {
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.", "fake/m1")
	g := newGatedModel("s1", "s2")
	r.model.script = g.script
	const window = 10_000
	d, _ := r.start("driver", func(c *Config) {
		oneTurnBudget(window)(c)
		c.Deployment.Providers["fake"].Models["m1"] = agentdef.ModelEntry{ContextWindow: window, Vision: true}
		c.MemoryBudget += turnMemory(window)
	})
	s1, s2 := r.session(sessionlog.SessionSpec{Agent: "coder"}), r.session(sessionlog.SessionSpec{Agent: "coder"})
	big := mustEvent(t, event.KindInput, event.AuthorGateway, event.Input{DeliveryID: "big", Source: event.SourceACP, Items: []event.Item{noiseImage(t)}})
	if _, _, err := r.log.AppendInput(testwait.Context(t), s1, testOwner, big, sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	r.awaitRelease(s1)
	r.send(s1, "s1", "s1")
	testwait.Receive(t, "s1's call", g.called)
	r.send(s2, "s2", "s2")
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "s2 to wait for room", func() bool { return waitsFor(d, s2) })
	if owner := r.head(s2).LeaseOwner; owner != "" || len(g.called) != 0 {
		t.Fatalf("s2 is leased to %q beside a session holding a %d-byte image; %d more calls started", owner, len(big.Body), len(g.called))
	}
	g.release("s1")
	g.release("s2")
	r.await(s1, "s1's turn", turnEnded(1))
	r.await(s2, "s2's turn", turnEnded(1))
}

// A running session's reservation grows when an event it feeds holds more bytes than its window
// reserves: an input with a 600×600 image appended to a session whose model call is held keeps a
// second session waiting under a budget that holds two small turns. The session keeps its lease
// throughout, so no resume recomputes the reservation in grow's place.
func TestAFedImageGrowsARunningSessionsReservation(t *testing.T) {
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.", "fake/m1")
	g := newGatedModel("s1", "s1-image", "s2")
	r.model.script = g.script
	const window = 10_000
	d, _ := r.start("driver", func(c *Config) {
		oneTurnBudget(window)(c)
		c.Deployment.Providers["fake"].Models["m1"] = agentdef.ModelEntry{ContextWindow: window, Vision: true}
		c.MemoryBudget += turnMemory(window)
	})
	s1, s2 := r.session(sessionlog.SessionSpec{Agent: "coder"}), r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(s1, "s1", "s1")
	testwait.Receive(t, "s1's first call", g.called)
	epoch := r.head(s1).Epoch
	big := mustEvent(t, event.KindInput, event.AuthorGateway, event.Input{DeliveryID: "big", Source: event.SourceACP, Wake: true,
		Items: []event.Item{noiseImage(t), event.Text(event.RoleUser, "s1-image")}})
	if _, _, err := r.log.AppendInput(testwait.Context(t), s1, testOwner, big, sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	g.release("s1")
	if got := testwait.Receive(t, "s1's call with the image", g.called); got != "s1-image" {
		t.Fatalf("s1's next call was sent %q", got)
	}
	if now := r.head(s1).Epoch; now != epoch {
		t.Fatalf("s1's lease was taken again (epoch %d, then %d): a resume, not feed, sized its reservation", epoch, now)
	}
	if got := reservedFor(d, s1); got <= turnMemory(window) {
		t.Fatalf("s1 fed a %d-byte image and its reservation is %d bytes, no more than one small turn (%d)", len(big.Body), got, turnMemory(window))
	}
	r.send(s2, "s2", "s2")
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "s2 to wait for room", func() bool { return waitsFor(d, s2) })
	if owner := r.head(s2).LeaseOwner; owner != "" || len(g.called) != 0 {
		t.Fatalf("s2 is leased to %q beside a running session fed a %d-byte image; %d more calls started", owner, len(big.Body), len(g.called))
	}
	g.release("s1-image")
	g.release("s2")
	r.await(s2, "s2's turn", turnEnded(1))
	r.awaitRelease(s1)
	r.awaitRelease(s2)
}

// reservedFor is sid's reservation in d, 0 when d does not hold it.
func reservedFor(d *Driver, sid uuid.UUID) int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	if e := d.sessions[sid]; e != nil {
		return e.reserved
	}
	return 0
}

// noiseImage is a user message holding a 600×600 PNG of noise: few tokens, about 1.9 MB encoded.
func noiseImage(t *testing.T) event.Item {
	t.Helper()
	noise := image.NewNRGBA(image.Rect(0, 0, 600, 600))
	if _, err := rand.NewChaCha8([32]byte{1}).Read(noise.Pix); err != nil {
		t.Fatal(err)
	}
	var png bytes.Buffer
	if err := imagepng.Encode(&png, noise); err != nil {
		t.Fatal(err)
	}
	return event.Item{Type: event.ItemMessage, Role: event.RoleUser, Content: event.Parts{{Type: "input_image",
		ImageURL: "data:image/png;base64," + base64.StdEncoding.EncodeToString(png.Bytes())}}}
}
