package daemon

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	pauseRigTick           = 100 * time.Millisecond
	pauseRigPodUpdateGrace = 15 * time.Minute
	pauseRigOutboxSweep    = time.Second
)

const (
	pausePausedLine   = "pause: the project is paused"
	pauseStoppedLine  = "outbox pause stop ended its stop row"
	pauseReleasedLine = pause.HeldRowReleasedMessage
)

const pauseRigReason = "the model provider is refusing every request"

type rigTrace struct {
	mu    sync.Mutex
	now   func() time.Time
	ticks []time.Time
	lanes map[record.LaneKey]*lanePasses
}

type lanePasses struct{ listed, ended int }

const (
	tracePodPass        = "where i.project = $1 and i.key <> i.tree"
	traceDueRowsOfIssue = "from outbox where issue = $10::text"
	traceNextDue        = "select min(next_at) from outbox"
)

func (tr *rigTrace) read(data pgx.TraceQueryStartData) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	switch args := data.Args; {
	case strings.Contains(data.SQL, tracePodPass) && len(args) == 3:
		tr.ticks = append(tr.ticks, tr.now())
	case strings.Contains(data.SQL, traceDueRowsOfIssue) && len(args) == 10:
		if passes := tr.laneLocked(args[9], args[8]); passes != nil {
			passes.listed++
		}
	case strings.Contains(data.SQL, traceNextDue) && len(args) == 3:
		if passes := tr.laneLocked(args[0], args[1]); passes != nil {
			passes.ended = passes.listed
		}
	}
}

func (tr *rigTrace) laneLocked(issue, kinds any) *lanePasses {
	key, ok := issue.(string)
	names, listed := kinds.([]string)
	if !ok || !listed || len(names) == 0 {
		return nil
	}
	lane := record.LaneKey{Issue: key, Lane: record.LaneOf(record.OutboxKind(names[0]))}
	if tr.lanes == nil {
		tr.lanes = map[record.LaneKey]*lanePasses{}
	}
	if tr.lanes[lane] == nil {
		tr.lanes[lane] = &lanePasses{}
	}
	return tr.lanes[lane]
}

func (tr *rigTrace) tickedSince(at time.Time) int {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	n := 0
	for _, read := range tr.ticks {
		if !read.Before(at) {
			n++
		}
	}
	return n
}

func (tr *rigTrace) passes(key record.LaneKey) lanePasses {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if passes := tr.lanes[key]; passes != nil {
		return *passes
	}
	return lanePasses{}
}

type rigTracer struct {
	trace *rigTrace
	also  pgx.QueryTracer
}

func (t rigTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	t.trace.read(data)
	if t.also != nil {
		return t.also.TraceQueryStart(ctx, conn, data)
	}
	return ctx
}

func (t rigTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if t.also != nil {
		t.also.TraceQueryEnd(ctx, conn, data)
	}
}

type pauseRuntime struct {
	*fake.Runtime
	clock     *waveClock
	mu        sync.Mutex
	runs      []waveLaunch
	sandboxes map[string]bool
	deleted   []string
	stopGates map[claim.Token]*stopGate
}

type stopGate struct {
	entered, release chan struct{}
	once             sync.Once
}

func newPauseRuntime(clock *waveClock) *pauseRuntime {
	rt := &pauseRuntime{Runtime: fake.NewRuntime(), clock: clock, sandboxes: map[string]bool{},
		stopGates: map[claim.Token]*stopGate{}}
	rt.InPod = true
	rt.Now = clock.Now
	return rt
}

func (r *pauseRuntime) gateStop(t *testing.T, token claim.Token) (entered <-chan struct{}, release func()) {
	t.Helper()
	gate := &stopGate{entered: make(chan struct{}), release: make(chan struct{})}
	r.mu.Lock()
	r.stopGates[token] = gate
	r.mu.Unlock()
	release = func() { gate.once.Do(func() { close(gate.release) }) }
	t.Cleanup(release)
	return gate.entered, release
}

func (r *pauseRuntime) Stop(ctx context.Context, loc runtime.Locator) error {
	r.mu.Lock()
	gate := r.stopGates[loc.Claim]
	delete(r.stopGates, loc.Claim)
	r.mu.Unlock()
	if gate != nil {
		close(gate.entered)
		select {
		case <-gate.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return r.Runtime.Stop(ctx, loc)
}

func (r *pauseRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	at := r.clock.Now()
	loc, err := r.Runtime.Spawn(ctx, spec)
	r.record(spec.Claim, at, false)
	return loc, err
}

func (r *pauseRuntime) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	at := r.clock.Now()
	loc, err := r.Runtime.Resume(ctx, prev, spec)
	r.record(spec.Claim, at, true)
	return loc, err
}

func (r *pauseRuntime) record(token claim.Token, at time.Time, resumed bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runs = append(r.runs, waveLaunch{claim: token, at: at, resumed: resumed})
}

func (r *pauseRuntime) launches() []waveLaunch {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.runs)
}

func (r *pauseRuntime) launchesOf(token claim.Token) []waveLaunch {
	var of []waveLaunch
	for _, launch := range r.launches() {
		if launch.claim == token {
			of = append(of, launch)
		}
	}
	return of
}

// A daemon whose legion.yaml names no pacing key paces nothing, and still holds a pause. The rig
// boots with the rate and the burst such a file loads to. Ten claims a stopped daemon left
// mid-launch all launch at the boot, while the test clock stands at the boot's moment: each writes
// a wake line that says it was not paced, waited nothing and names rate 0, and no launch waits for
// a turn. The pause answers 200 and stops ten idle roles, and a message to each only marks its
// claim: the pause holds no start of them (workflow's listenerWake, markMessage). The resume
// answers 200, releases every row the store read held, and starts each stopped role itself
// (workflow's projectResumed), at once and unpaced, with the clock still at the boot's moment. A
// pacing of any rate would let out its burst and hold every other launch until the clock moved.
func TestADaemonWithNoPacingSettingLetsEveryWakeOutAndHoldsAPause(t *testing.T) {
	t.Parallel()
	const roles = 10
	path := filepath.Join(t.TempDir(), "legion.yaml")
	if err := os.WriteFile(path, []byte("project: DEMO\nstate_dir: /var/lib/legion\npostgres_dsn: postgres://legion@127.0.0.1:5432/legion\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	noKey, err := config.LoadForValidation(path, func(string) string { return "" })
	if err != nil {
		t.Fatalf("LoadForValidation of a file with no pacing key: %v", err)
	}
	r := newPauseDaemonRig(t, func(cfg *config.Config) {
		cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst = noKey.WorkerWakesPerMinute, noKey.WorkerWakeBurst
		cfg.AdmissionCap = 2*roles + 10
	})
	var launching, idle []claim.Token
	for n := 1; n <= 2*roles; n++ {
		c := r.unfinished(r.issue(n), claim.RoleImplementer)
		if n > roles {
			c = r.running(r.issue(n), claim.RoleImplementer, supervise.StateIdle)
			idle = append(idle, c.Token)
		} else {
			launching = append(launching, c.Token)
		}
		r.seed(r.root(r.issue(n), phase.Implementing), c)
	}
	bootAt := r.clock.Now()
	r.boot()

	unpacedLaunch := func(token claim.Token, since, mark int) {
		t.Helper()
		testwait.Eventually(t, fmt.Sprintf("the launch of %s", token), func() bool { return len(r.rt.launchesOf(token)) > since })
		if launched := r.rt.launchesOf(token)[since:]; len(launched) != 1 || !launched[0].at.Equal(bootAt) {
			t.Fatalf("%s launched %+v, want once, at the boot's moment %s", token, launched, bootAt)
		}
		var lines []map[string]any
		for _, line := range r.linesAfter(mark, supervise.WakeRanMessage) {
			if line["claim"] == string(token) {
				lines = append(lines, line)
			}
		}
		if len(lines) != 1 || lines[0]["paced"] != false || lines[0]["waited"] != false || lines[0]["rate"] != float64(0) {
			t.Fatalf("%s wrote the wake lines %v, want one that says paced false, waited false and rate 0", token, lines)
		}
	}
	for _, token := range launching {
		unpacedLaunch(token, 0, 0)
		testwait.Eventually(t, fmt.Sprintf("%s to record its launch", token), func() bool {
			c := r.claim(token)
			return c.State == supervise.StateLaunching && c.Locator != nil
		})
	}
	for _, line := range r.lines(supervise.WakeRanMessage) {
		if line["paced"] != false || line["waited"] != false || line["rate"] != float64(0) {
			t.Fatalf("a wake line of the boot reads %v, want paced false, waited false and rate 0", line)
		}
	}

	r.pauseProject()
	for _, token := range idle {
		r.awaitState(token, supervise.StateQueued, "the pause stops an idle role at once")
	}
	for i, token := range idle {
		r.applyFact("listener", fmt.Sprintf("wake-%d", i), intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(token),
			At: r.clock.Now(), Report: fmt.Sprintf("report-%d", i)})
	}
	for _, token := range idle {
		testwait.Eventually(t, fmt.Sprintf("%s's message to mark its claim", token), func() bool {
			var marked bool
			if err := r.pool.QueryRow(r.ctx, `select message_mark_at is not null from claims where token = $1`,
				string(token)).Scan(&marked); err != nil {
				t.Fatalf("read %s's message mark: %v", token, err)
			}
			return marked
		})
	}
	var held []record.PauseHeldRow
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		held, err = r.records.PauseHeldRows(ctx, tx, r.cfg.Project, r.clock.Now())
		return err
	}); err != nil {
		t.Fatalf("read the rows the pause holds: %v", err)
	}
	for _, token := range idle {
		if slices.ContainsFunc(held, func(row record.PauseHeldRow) bool { return row.Claim == token }) {
			t.Fatalf("the pause holds %+v, want no start of %s, whose message only marks its claim", held, token)
		}
	}

	before, mark := len(r.rt.launches()), r.mark()
	if resumed := r.resumeProject(); resumed.Released != len(held) {
		t.Fatalf("the resume released %d held rows, want the %d the store read held", resumed.Released, len(held))
	}
	for _, token := range idle {
		unpacedLaunch(token, 0, mark)
	}
	for _, launched := range r.rt.launches()[before:] {
		if !launched.at.Equal(bootAt) {
			t.Fatalf("the resume launched %+v after the boot's moment %s, want every launch at once: this daemon paces nothing", launched, bootAt)
		}
	}
	if strings.Contains(r.logs.String(), `"msg":"supervise: this launch waits for its turn in the wake pacing`) {
		t.Fatal("a launch waited for its turn in the wake pacing, want none: this daemon paces nothing")
	}
}

// A restart writes the line of each held catch-up its boot restores, before the daemon says it
// started, naming the row, and the catch-up's wake line names the same row once it publishes. The
// rig boots at its pace of eight a minute, and stops with its architect's catch-up held, as a
// daemon that stopped with the row waiting its turn leaves it. A daemon with no rate writes no
// catch-up held, so the row is written while no daemon runs. The restart keeps the rate, or sets
// none, whose boot makes the row due at once.
func TestARestartLogsEachHeldCatchUpItRestoresAndItsWakeLineNamesTheRow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		rate int
	}{{"with the rate", 8}, {"with none", 0}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPauseDaemonRig(t, nil)
			issue := r.issue(1)
			architect := r.running(issue, claim.RoleArchitect, supervise.StateIdle)
			r.seed(r.root(issue, phase.Implementing), architect)
			r.envoy.hold(architect.Token)
			r.boot()

			r.d.stop()
			heldFrom := r.clock.Now().Add(-time.Minute)
			id := pacedCatchUp(t, r.pool, r.records, issue, 1, heldFrom, record.CatchUpHeldAt)
			r.cfg.WorkerWakesPerMinute = tc.rate
			rebindHeldPorts(t, &r.cfg)
			published, mark := len(r.envoy.publishedTo(architect.Token)), r.mark()
			r.boot()

			testwait.Eventually(t, "the restarted daemon to say it started", func() bool {
				return len(r.linesAfter(mark, "legion daemon started")) == 1
			})
			restored := r.linesAfter(mark, restoredCatchUpLine)
			if len(restored) != 1 || restored[0]["row"] != float64(id) || restored[0]["issue"] != issue ||
				restored[0]["heldFrom"] != heldFrom.UTC().Format(time.RFC3339Nano) {
				t.Fatalf("the restart's restore lines are %v, want one naming row %d of %s, held from %s", restored, id, issue, heldFrom)
			}
			since := r.logs.String()[mark:]
			if strings.Index(since, `"msg":"`+restoredCatchUpLine+`"`) > strings.Index(since, `"msg":"legion daemon started"`) {
				t.Fatal("the restore's line comes after `legion daemon started`, want it written by the boot before it")
			}

			testwait.Eventually(t, "the restored catch-up to publish", func() bool {
				return len(r.envoy.publishedTo(architect.Token)) > published
			})
			var wakes []map[string]any
			testwait.Eventually(t, "the catch-up's wake line", func() bool {
				wakes = nil
				for _, line := range r.linesAfter(mark, supervise.WakeRanMessage) {
					if line["kind"] == string(supervise.WakeCatchUp) && line["claim"] == string(architect.Token) {
						wakes = append(wakes, line)
					}
				}
				return len(wakes) > 0
			})
			if len(wakes) != 1 || wakes[0]["row"] != float64(id) {
				t.Fatalf("the catch-up's wake lines are %v, want one naming row %d", wakes, id)
			}
		})
	}
}

func TestUnmarkedWorkReachesTheOlderAdoptedProcess(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, func(cfg *config.Config) {
		cfg.Runtime.Kubernetes.Plugins = &config.PluginsConfig{PiLegion: "9.7.0", PiEnvoy: "9.6.1"}
		cfg.WorkerWakesPerMinute = 0
	})
	issue := r.issue(1)
	old := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
	old.PluginContract = api.DaemonAPIVersion() - 1
	r.seed(r.root(issue, phase.Implementing), old)
	r.boot()
	assertAdopted := func() {
		t.Helper()
		got := r.claim(old.Token)
		if launched := r.rt.launchesOf(old.Token); len(launched) != 0 || got.Generation != old.Generation ||
			got.Locator == nil || got.Locator.Incarnation != old.Locator.Incarnation {
			t.Fatalf("ordinary unmarked work replaced the adopted process: generation %d process %s became generation %d process %+v; launches %+v",
				old.Generation, old.Locator.Incarnation, got.Generation, got.Locator, launched)
		}
	}
	assertAdopted()

	const task = "review the pull request without a plugin requirement"
	r.deliver(old.Token, task)
	r.machine(old.Token).Wait()
	assertAdopted()
	sh := r.dialShim(pauseRigBootToken(old.Token))
	if got := sh.prompt().Message; got != task {
		t.Fatalf("the adopted process received %q, want its unmarked task %q", got, task)
	}
	assertAdopted()
}

// The marked task replaces the adopted process even with no shim connection.
// The replacement installs the plugin pair and gets the relaunch record and
// task in one prompt. An unrelated retry can still register an older plugin.
func TestATaskRelaunchesAnIdleStaleSessionWithTheRecordAndTheTaskInOnePrompt(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, func(cfg *config.Config) {
		cfg.Runtime.Kubernetes.Plugins = &config.PluginsConfig{PiLegion: "9.7.0", PiEnvoy: "9.6.1"}
		cfg.WorkerWakeBurst = 3
	})
	issue := r.issue(1)
	idle := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
	idle.PluginContract = 0
	const secret = "the idle session's secret"
	held := sha256.Sum256([]byte(secret))
	idle.CapabilityHash = held[:]
	r.seed(r.root(issue, phase.Implementing), idle)
	registering := r.running(r.issue(2), claim.RoleImplementer, supervise.StateIdle)
	registering.PluginContract = api.DaemonAPIVersion() - 1
	r.seed(r.root(registering.Issue, phase.Implementing), registering)
	const relaunched = "supervise: the process speaks another plugin contract; relaunching it onto the current plugin"

	r.boot()

	for _, token := range []claim.Token{idle.Token, registering.Token} {
		if lines := r.linesOf(relaunched, token); len(lines) != 0 {
			t.Fatalf("the boot relaunched the idle session %s (%v), want it left on its plugin until its next task", token, lines)
		}
		if launched := r.rt.launchesOf(token); len(launched) != 0 {
			t.Fatalf("the boot launched the idle session %s %+v, want nothing", token, launched)
		}
	}

	if err := r.d.reportActivity(idle.Token, idle.Session, secret, claim.BackgroundWork{Running: true, Kinds: []string{"subagent"}}); err != nil {
		t.Fatalf("the idle stale session's activity report: %v", err)
	}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/owed", api.OwedRequest{
		ClaimToken: idle.Token, SessionID: idle.Session, Secret: secret,
	}, false); status != http.StatusOK {
		t.Fatalf("the idle stale session's question of what it owes = %d; body %s", status, body)
	}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/turn-outcome", claim.TurnOutcomeRequest{
		AgentCaller: claim.AgentCaller{ClaimToken: idle.Token, SessionID: idle.Session, Secret: secret},
		Generation:  idle.Generation, Sequence: 1, Outcome: claim.TurnClean,
	}, false); status != http.StatusOK {
		t.Fatalf("the idle stale session's turn outcome = %d; body %s", status, body)
	}

	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: pauseRigBootToken(registering.Token), SessionID: registering.Session, OmpSessionFile: registering.SessionFile,
		AgentID: "agent", PluginContract: registering.PluginContract,
	}, false)
	if status != http.StatusOK {
		t.Fatalf("retry of the adopted session's registration = %d; body %s", status, body)
	}
	if kept := r.claim(registering.Token); kept.Generation != registering.Generation || kept.Locator == nil ||
		kept.Locator.Incarnation != registering.Locator.Incarnation || len(r.rt.launchesOf(registering.Token)) != 0 {
		t.Fatalf("registration retry replaced an adopted process: %+v", kept)
	}

	route := "/legion/v1/operator/claims/" + string(registering.Token)
	for _, op := range []string{"stop", "retry"} {
		if status, body := r.d.request(http.MethodPost, route+"/"+op, nil, true); status != http.StatusOK && status != http.StatusAccepted {
			t.Fatalf("%s the second session = %d; body %s", op, status, body)
		}
		if op == "stop" {
			testwait.Eventually(t, "the adopted process to stop before the explicit retry", func() bool {
				return r.claim(registering.Token).Locator == nil
			})
		}
	}
	testwait.Eventually(t, "the explicit retry's new launch", func() bool {
		return len(r.rt.launchesOf(registering.Token)) == 1
	})
	retry := lastLaunch(t, r.rt.Runtime, registering.Token)
	r.dialShim(retry.BootToken)
	r.awaitState(registering.Token, supervise.StateShimConnected, "the explicitly retried process's shim said hello")
	status, body = r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: retry.BootToken, SessionID: registering.Session, OmpSessionFile: registering.SessionFile,
		AgentID: "agent", PluginContract: registering.PluginContract,
	}, false)
	if status != http.StatusOK || len(r.rt.launchesOf(registering.Token)) != 1 {
		t.Fatalf("an unmarked launch's older registration = %d %s, launches %v; want acceptance with no replacement",
			status, body, r.rt.launchesOf(registering.Token))
	}
	if launched := r.rt.launchesOf(idle.Token); len(launched) != 0 {
		t.Fatalf("the idle session was launched %+v before its task, want nothing", launched)
	}

	const task = "review the pull request"
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, issue, record.SuperviseRequest{
		Op: "start", Tree: issue, Role: idle.Role, Generation: 1, Task: task, MinPluginContract: api.DaemonAPIVersion(),
	}, time.Now().Add(-time.Minute)))

	testwait.Eventually(t, "the task's relaunch of the idle session", func() bool {
		return len(r.rt.launchesOf(idle.Token)) == 1
	})
	if lines := r.linesOf(relaunched, idle.Token); len(lines) != 1 || lines[0]["trigger"] != "task" {
		t.Fatalf("the relaunch lines of the session are %v, want the one its task raised", lines)
	}
	launch := lastLaunch(t, r.rt.Runtime, idle.Token)
	if want := (runtime.PluginInstall{PiLegion: "9.7.0", PiEnvoy: "9.6.1", Contract: api.DaemonAPIVersion()}); launch.Plugins == nil || *launch.Plugins != want {
		t.Fatalf("the relaunch's spawn spec installs %+v, want the daemon's pair %+v", launch.Plugins, want)
	}
	sh := r.dialShim(launch.BootToken)
	r.awaitState(idle.Token, supervise.StateShimConnected, "the relaunched process's shim said hello")
	status, body = r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: idle.Session, OmpSessionFile: idle.SessionFile, AgentID: "agent",
		PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("the relaunched process's registration on the daemon's contract = %d; body %s", status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration %s: %v", body, err)
	}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: idle.Token, SessionID: idle.Session, Secret: registered.Secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("the relaunched process's ready = %d; body %s", status, body)
	}

	prompt := sh.prompt()
	c := r.claim(idle.Token)
	if c.PluginContract != api.DaemonAPIVersion() {
		t.Fatalf("the relaunched claim records contract %d, want the daemon's %d", c.PluginContract, api.DaemonAPIVersion())
	}
	front, behind := strings.CutSuffix(prompt.Message, "\n\n"+task)
	because, _, _ := strings.Cut(supervise.RelaunchSentence(c.EndedWork), ". ")
	if !behind || strings.Contains(front, "\n\n") || !strings.HasPrefix(front, because) {
		t.Fatalf("the new process's first prompt is %q, want the relaunch's record, which opens %q, and the task %q together", prompt.Message, because, task)
	}
}

func (r *pauseRuntime) holdPod(issue string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sandboxes[issue] = true
}

func (r *pauseRuntime) IssueSandbox(issue string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return "sandbox-" + strings.ToLower(issue), r.sandboxes[issue]
}

func (r *pauseRuntime) ReleaseIssue(ctx context.Context, issue, _ string, authorize func(context.Context) (bool, error),
	writing func(context.Context) error) (bool, error) {
	return r.teardown(ctx, issue, authorize, writing)
}

func (r *pauseRuntime) SuspendIssue(ctx context.Context, issue, _ string, authorize func(context.Context) (bool, error),
	_ ...func(context.Context, runtime.ActRead) error) error {
	_, err := r.teardown(ctx, issue, authorize, nil)
	return err
}

func (r *pauseRuntime) teardown(ctx context.Context, issue string, authorize func(context.Context) (bool, error),
	writing func(context.Context) error) (bool, error) {
	act, err := authorize(ctx)
	if err != nil || !act {
		return false, err
	}
	if writing != nil {
		if err := writing(ctx); err != nil {
			return false, err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.deleted = append(r.deleted, issue)
	r.sandboxes[issue] = false
	return true, nil
}

func (r *pauseRuntime) podReads() (deleted, read []string) {
	for _, call := range r.CallsOf("WorkspaceWork") {
		read = append(read, call.Issue)
	}
	for _, call := range r.CallsOf("PodWorkspaceWork") {
		read = append(read, call.Issue)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.deleted), read
}

func (r *pauseRuntime) suspendedOf(token claim.Token) int {
	count := 0
	for _, call := range r.CallsOf("Stop") {
		if call.Locator.Claim == token {
			count++
		}
	}
	return count
}

type pauseEnvoy struct {
	clock      *waveClock
	url        string
	mu         sync.Mutex
	held       map[string]bool
	goneTopics map[string]bool
	sent       []pauseEnvoyPublish
}

type pauseEnvoyPublish struct {
	topic, message string
	at             time.Time
}

func newPauseEnvoy(t *testing.T, clock *waveClock) *pauseEnvoy {
	t.Helper()
	e := &pauseEnvoy{clock: clock, held: map[string]bool{}, goneTopics: map[string]bool{}}
	server := httptest.NewServer(http.HandlerFunc(e.serve))
	t.Cleanup(server.Close)
	e.url = server.URL
	return e
}

func (e *pauseEnvoy) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/publish":
		var body struct {
			Topic   string `json:"topic"`
			Message string `json:"message"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"bad body"}`)
			return
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		if strings.HasPrefix(body.Topic, notify.RoleTopicPrefix) && !e.held[body.Topic] {
			state := notify.StateUnresponsive
			if e.goneTopics[body.Topic] {
				state = "gone"
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprintf(w, `{"error":"the role's holder is not live","reason":"holder_lapsed","holder":"a-stopped-session","holder_state":%q}`, state)
			return
		}
		e.sent = append(e.sent, pauseEnvoyPublish{topic: body.Topic, message: body.Message, at: e.clock.Now()})
		_, _ = io.WriteString(w, `{}`)
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/sessions/"):
		_, _ = io.WriteString(w, `{"deleted":true}`)
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"not found"}`)
	}
}

func (e *pauseEnvoy) hold(token claim.Token) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.held[notify.RoleTopicPrefix+string(token)] = true
}

func (e *pauseEnvoy) gone(token claim.Token) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.goneTopics[notify.RoleTopicPrefix+string(token)] = true
}

func (e *pauseEnvoy) publishedTo(token claim.Token) []pauseEnvoyPublish {
	e.mu.Lock()
	defer e.mu.Unlock()
	var to []pauseEnvoyPublish
	for _, sent := range e.sent {
		if sent.topic == notify.RoleTopicPrefix+string(token) {
			to = append(to, sent)
		}
	}
	return to
}

type pauseDaemonRig struct {
	t       *testing.T
	ctx     context.Context
	cfg     config.Config
	pool    *store.Pool
	st      *store.Store
	records *record.Postgres
	clock   *waveClock
	rt      *pauseRuntime
	envoy   *pauseEnvoy
	board   *liveDispatch
	logs    *syncBuffer
	project string
	built   *built
	o       overrides
	d       *daemon
	waitFor func(what string, holds func() bool)

	mu    sync.Mutex
	sup   *supervisor
	apply func(ctx context.Context, source, eventID string, fact intake.Fact) (intake.Result, error)
}

func newPauseDaemonRig(t *testing.T, tune func(*config.Config)) *pauseDaemonRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	cfg := workflowConfig(t, workflowNATS(t))
	cfg.PostgresDSN = pool.Config().ConnString()
	board := newLiveDispatch(t, cfg.Project)
	board.lists = true
	cfg.DispatchURL = board.url
	cfg.Runtime = config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{
		Namespace: "legion", Image: idleRigImage, StorageClass: "standard", IssueVolume: "1Gi",
		Kubeconfig: writeKubeconfig(t, "https://127.0.0.1:1", "test"), Resources: config.DefaultResources(),
		RepositoryCache: config.DefaultRepositoryCache(),
	}}
	cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst = 8, 1
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	cfg.WorkerBootTimeout = time.Hour
	cfg.ProbeInterval = time.Hour
	cfg.PodUpdateGrace = pauseRigPodUpdateGrace
	cfg.ControllerWakeInterval = time.Second
	clock := newWaveClock()
	envoy := newPauseEnvoy(t, clock)
	cfg.EnvoyURL = envoy.url
	if tune != nil {
		tune(&cfg)
	}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the rig's store: %v", err)
	}
	t.Cleanup(st.Close)
	r := &pauseDaemonRig{t: t, ctx: ctx, cfg: cfg, pool: pool, st: st, records: record.NewStore(), clock: clock,
		rt: newPauseRuntime(clock), envoy: envoy, board: board, logs: &syncBuffer{}, project: project, built: &built{}}
	r.o = fakeRuntime(r.rt, r.built)
	r.o.clock = clock
	r.o.idleTick = pauseRigTick
	r.o.orphanSweep = time.Hour
	r.o.outboxSweep = pauseRigOutboxSweep
	r.o.controllerFirstWake = time.Second
	r.o.workflowTokens = idleRigAppTokens{workflowTokenRecorder: &workflowTokenRecorder{}}
	r.o.githubAPI = startedAgainGitHub(t)
	r.o.supervising = func(sup *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.sup, r.apply = sup, apply
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the daemon's log, its last lines but the idle passes':\n%s", r.tail(80))
		}
	})
	return r
}

func (r *pauseDaemonRig) issue(n int) string { return fmt.Sprintf("%s-%d", r.cfg.Project, n) }

func (r *pauseDaemonRig) token(issue string, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, issue, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

func (r *pauseDaemonRig) controller() claim.Token { return claim.ControllerToken(r.project) }

func (r *pauseDaemonRig) root(issue string, ph phase.Phase) record.Issue {
	status := "in_progress"
	if ph == phase.Reviewing {
		status = "needs_review"
	}
	return record.Issue{Key: issue, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Project: r.cfg.Project,
		Tree: issue, Title: "A paused issue", Phase: ph, Generation: 1, Status: status, DispatchStatus: status,
		HandedOver: true, Rank: "U"}
}

func pauseRigPodLocator(token claim.Token, issue string) *runtime.Locator {
	pod := "pod-" + strings.ToLower(issue)
	return &runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: token, Incarnation: runtime.SandboxIncarnation(pod, 1),
		Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "sandbox-" + strings.ToLower(issue), PodUID: pod,
			Container: runtime.IssuePodContainer, Generation: 1}}
}

func pauseRigBootToken(token claim.Token) string { return "boot-" + string(token) }

func (r *pauseDaemonRig) running(issue string, role claim.Role, state supervise.ClaimState) supervise.Claim {
	token := r.token(issue, role)
	return supervise.Claim{Token: token, Project: r.project, Tree: issue, Issue: issue, Role: role, Generation: 1,
		ServingGeneration: 1, State: state, Session: "ses-" + string(token), SessionFile: "/sessions/" + string(token) + ".jsonl",
		PluginContract: api.DaemonAPIVersion(), Locator: pauseRigPodLocator(token, issue),
		BootTokenHash: supervise.HashBootToken(pauseRigBootToken(token))}
}

func (r *pauseDaemonRig) stopped(issue string, role claim.Role) supervise.Claim {
	token := r.token(issue, role)
	return supervise.Claim{Token: token, Project: r.project, Tree: issue, Issue: issue, Role: role, Generation: 1,
		ServingGeneration: 1, State: supervise.StateQueued,
		Session: "ses-" + string(token), SessionFile: "/sessions/" + string(token) + ".jsonl", PluginContract: api.DaemonAPIVersion()}
}

func (r *pauseDaemonRig) unfinished(issue string, role claim.Role) supervise.Claim {
	token := r.token(issue, role)
	return supervise.Claim{Token: token, Project: r.project, Tree: issue, Issue: issue, Role: role, Generation: 1,
		ServingGeneration: 1, State: supervise.StateLaunching, Session: "ses-" + string(token),
		SessionFile: "/sessions/" + string(token) + ".jsonl", PluginContract: api.DaemonAPIVersion(),
		BootTokenHash: supervise.HashBootToken(pauseRigBootToken(token))}
}

func inPodRound(c supervise.Claim, opened time.Time) supervise.Claim {
	c.UpdateRound = supervise.PodRound("pod-" + strings.ToLower(c.Issue))
	c.UpdateReasons, c.UpdateOpenedAt, c.UpdateTaskedAt = "account default, now legion-worker", &opened, &opened
	return c
}

func (r *pauseDaemonRig) seed(root record.Issue, claims ...supervise.Claim) {
	r.t.Helper()
	seedWorkflowTreeIn(r.t, r.st, r.project, root, claims...)
	r.board.show(root.Key, root.DispatchStatus)
	for _, c := range claims {
		writePrompt(r.t, r.cfg, c.Token)
		if c.UpdateRound != "" {
			drift := runtime.DriftReason{Kind: runtime.DriftAccount, Text: c.UpdateReasons}
			r.rt.ScriptPodDrift(c.Token, drift)
			r.rt.ScriptIssuePodDrift(root.Key, drift)
		}
	}
	r.rt.holdPod(root.Key)
}

func (r *pauseDaemonRig) boot() {
	r.t.Helper()
	r.mu.Lock()
	r.sup, r.apply = nil, nil
	r.mu.Unlock()
	logger := slog.New(slog.NewJSONHandler(r.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	r.d = startDaemonLogging(r.t, r.cfg, r.o, logger)
	r.eventually("run to hand the rig its supervisor", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.sup != nil
	})
}

func (r *pauseDaemonRig) traced() *rigTrace {
	trace := &rigTrace{now: r.clock.Now}
	r.o.storeTracer = rigTracer{trace: trace, also: r.o.storeTracer}
	return trace
}

func (r *pauseDaemonRig) restart() []supervise.Claim {
	r.t.Helper()
	r.d.stop()
	stored, err := r.st.LiveClaims(r.ctx, r.project)
	if err != nil {
		r.t.Fatalf("read the claims the restart boots over: %v", err)
	}
	rebindHeldPorts(r.t, &r.cfg)
	r.boot()
	return stored
}

func (r *pauseDaemonRig) tail(n int) string {
	var lines []string
	for line := range strings.Lines(r.logs.String()) {
		if strings.Contains(line, `"msg":"unowned release:`) || strings.Contains(line, `"msg":"left pod close:`) {
			continue
		}
		lines = append(lines, strings.TrimRight(line, "\n"))
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func (r *pauseDaemonRig) supervisor() *supervisor {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sup
}

func (r *pauseDaemonRig) machine(token claim.Token) *supervise.Machine {
	r.t.Helper()
	m, ok := r.supervisor().Machine(token)
	if !ok {
		r.t.Fatalf("the daemon supervises no claim %s", token)
	}
	return m
}

func (r *pauseDaemonRig) claim(token claim.Token) supervise.Claim {
	r.t.Helper()
	return r.machine(token).View().Claim
}

func (r *pauseDaemonRig) handle(token claim.Token, ev supervise.Event) {
	r.t.Helper()
	if err := r.machine(token).Handle(r.ctx, ev); err != nil {
		r.t.Fatalf("handle %T for %s: %v", ev, token, err)
	}
}

func (r *pauseDaemonRig) applyFact(source, eventID string, fact intake.Fact) {
	r.t.Helper()
	r.mu.Lock()
	apply := r.apply
	r.mu.Unlock()
	result, err := apply(r.ctx, source, eventID, fact)
	if err != nil {
		r.t.Fatalf("apply %T %s: %v", fact, eventID, err)
	}
	if result.Refusal != nil {
		r.t.Fatalf("apply %T %s: refused %+v", fact, eventID, *result.Refusal)
	}
}

func (r *pauseDaemonRig) awaitState(token claim.Token, state supervise.ClaimState, why string) supervise.Claim {
	r.t.Helper()
	var c supervise.Claim
	r.eventually(fmt.Sprintf("%s to be %s: %s", token, state, why), func() bool {
		c = r.claim(token)
		return c.State == state && r.count(`select count(*) from claims where token = $1 and state = $2`, string(token), string(state)) == 1
	})
	return c
}

func (r *pauseDaemonRig) parkRelaunch(token claim.Token) {
	r.t.Helper()
	var c supervise.Claim
	testwait.Eventually(r.t, fmt.Sprintf("the boot's launch of %s, which the burst lets out", token), func() bool {
		c = r.claim(token)
		return len(r.rt.launchesOf(token)) == 1 && c.State == supervise.StateLaunching && c.Locator != nil
	})
	r.handle(token, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *c.Locator, Kind: runtime.Gone, At: r.clock.Now()}})
	testwait.Eventually(r.t, fmt.Sprintf("the relaunch of %s to wait in the pacing", token), func() bool {
		return slices.ContainsFunc(r.state().WakesWaiting, func(w api.WakeWaiting) bool { return w.Claim == token })
	})
	if launched := r.rt.launchesOf(token); len(launched) != 1 {
		r.t.Fatalf("%s was launched %d times, want the boot's one launch: its relaunch waits in the pacing", token, len(launched))
	}
}

func (r *pauseDaemonRig) pauseProject() api.PauseView {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/pause", api.OperatorPauseRequest{Reason: pauseRigReason}, true)
	if status != http.StatusOK {
		r.t.Fatalf("the operator's pause = %d; body %s", status, body)
	}
	var answer api.ProjectPauseResponse
	if err := json.Unmarshal(body, &answer); err != nil {
		r.t.Fatalf("decode the pause %s: %v", body, err)
	}
	return answer.Pause
}

func (r *pauseDaemonRig) resumeProject() api.ProjectResumeResponse {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true)
	if status != http.StatusOK {
		r.t.Fatalf("the operator's resume = %d; body %s", status, body)
	}
	var answer api.ProjectResumeResponse
	if err := json.Unmarshal(body, &answer); err != nil {
		r.t.Fatalf("decode the resume %s: %v", body, err)
	}
	return answer
}

func (r *pauseDaemonRig) advanceTicked(trace *rigTrace, d time.Duration) {
	r.t.Helper()
	r.clock.advance(d)
	since, moved := r.mark(), r.clock.Now()
	r.eventually("two passes of the pod pass at the clock's new moment", func() bool {
		unowned, err := r.st.UnownedPods(r.ctx, r.cfg.Project, r.project, record.OutOfWorkflowStatuses)
		if err != nil {
			r.t.Fatalf("list the pods no claim owns: %v", err)
		}
		if len(unowned) == 0 {
			return true
		}
		seen := map[string]int{}
		for _, msg := range []string{"unowned release: the pod is kept", "unowned release: decided every pod of the project no claim owns"} {
			for _, line := range r.linesAfter(since, msg) {
				key := msg + " " + fmt.Sprint(line["issue"])
				seen[key]++
				if seen[key] == 3 {
					return true
				}
			}
		}
		return false
	})
	r.awaitPodPass(trace, moved)
}

func (r *pauseDaemonRig) awaitPodPass(trace *rigTrace, at time.Time) {
	r.t.Helper()
	r.eventually("a whole pod pass at "+at.UTC().Format(time.RFC3339Nano)+" or later", func() bool {
		return trace.tickedSince(at) >= 2
	})
}

func (r *pauseDaemonRig) awaitLanePass(trace *rigTrace, issue string, kind record.OutboxKind) {
	r.t.Helper()
	key := record.LaneKey{Issue: issue, Lane: record.LaneOf(kind)}
	listed := trace.passes(key).listed
	r.eventually(fmt.Sprintf("a pass of %s's %s lane begun after list %d", issue, key.Lane, listed), func() bool {
		return trace.passes(key).ended > listed
	})
}

func (r *pauseDaemonRig) settled(token claim.Token) {
	r.t.Helper()
	claimSettled(r.t, r.supervisor(), token)
}

func claimSettled(t *testing.T, sup *supervisor, token claim.Token) {
	t.Helper()
	handled := make(chan struct{})
	sup.drained(token, handled)
	testwait.Receive(t, "the events posted to "+string(token)+" handled", handled)
	machine, ok := sup.Machine(token)
	if !ok {
		t.Fatalf("the daemon supervises no machine of %s", token)
	}
	waited := make(chan struct{})
	go func() {
		machine.Wait()
		close(waited)
	}()
	testwait.Receive(t, "the work of "+string(token)+"'s machine ended", waited)
}

func (r *pauseDaemonRig) awaitFullSweep() {
	r.t.Helper()
	before := len(r.rt.CallsOf("ReconcileOrphans"))
	r.eventually("a whole pass of the daemon's sweep after this moment", func() bool {
		return len(r.rt.CallsOf("ReconcileOrphans")) >= before+2
	})
}

func (r *pauseDaemonRig) eventually(what string, holds func() bool) {
	r.t.Helper()
	if r.waitFor != nil {
		r.waitFor(what, holds)
		return
	}
	testwait.Eventually(r.t, what, holds)
}

func (r *pauseDaemonRig) lines(msg string) []map[string]any {
	var found []map[string]any
	for line := range strings.Lines(r.logs.String()) {
		if !strings.Contains(line, msg) {
			continue
		}
		entry := map[string]any{}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			r.t.Fatalf("decode log line %q: %v", line, err)
		}
		if entry["msg"] == msg {
			found = append(found, entry)
		}
	}
	return found
}

func (r *pauseDaemonRig) linesOf(msg string, token claim.Token) []map[string]any {
	var of []map[string]any
	for _, line := range r.lines(msg) {
		if line["claim"] == string(token) {
			of = append(of, line)
		}
	}
	return of
}

func (r *pauseDaemonRig) mark() int { return len(r.logs.String()) }

func (r *pauseDaemonRig) linesAfter(mark int, msg string) []map[string]any {
	var found []map[string]any
	for line := range strings.Lines(r.logs.String()[mark:]) {
		if !strings.Contains(line, msg) {
			continue
		}
		entry := map[string]any{}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			r.t.Fatalf("decode log line %q: %v", line, err)
		}
		if entry["msg"] == msg {
			found = append(found, entry)
		}
	}
	return found
}

func (r *pauseDaemonRig) dialShim(bootToken string) *shim {
	r.t.Helper()
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	conn, err := net.Dial("tcp", strings.TrimPrefix(address, "tcp://"))
	if err != nil {
		r.t.Fatalf("dial the worker stream %s: %v", address, err)
	}
	r.t.Cleanup(func() { _ = conn.Close() })
	s := &shim{t: r.t, conn: conn, lines: bufio.NewReader(conn), writer: shimwire.NewWriter(conn)}
	s.send(shimwire.Hello2{BootToken: bootToken})
	if frame := s.next(); frame.FrameType() != shimwire.TypeHelloAck {
		r.t.Fatalf("the daemon answered the hello with %#v, want hello_ack", frame)
	}
	return s
}

func (r *pauseDaemonRig) controllerUp() *shim {
	r.t.Helper()
	token := r.controller()
	launch := controllerLaunched(r.t, r.rt.Runtime, token)
	sh := r.dialShim(launch.BootToken)
	r.awaitState(token, supervise.StateShimConnected, "the controller's shim said hello")
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: "ses_controller", OmpSessionFile: "/sessions/ses_controller.jsonl",
		AgentID: "ses_controller", PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		r.t.Fatalf("register the controller = %d; body %s", status, body)
	}
	var registration api.ControllerRegisterResponse
	if err := json.Unmarshal(body, &registration); err != nil {
		r.t.Fatalf("decode the controller's registration %s: %v", body, err)
	}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: "ses_controller", Secret: registration.Secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		r.t.Fatalf("the controller's ready = %d; body %s", status, body)
	}
	r.takeTurn(sh, ControllerStartMessage)
	r.awaitState(token, supervise.StateIdle, "the controller's start turn has ended")
	return sh
}

func (r *pauseDaemonRig) takeTurn(sh *shim, want string) {
	r.t.Helper()
	prompt := r.startTurn(sh, want)
	sh.send(shimwire.AgentEnd{})
	sh.send(shimwire.PromptResult{ID: prompt.ID, AgentInvoked: true})
}

func (r *pauseDaemonRig) startTurn(sh *shim, want string) shimwire.Prompt {
	r.t.Helper()
	prompt := sh.prompt()
	if !strings.HasSuffix(prompt.Message, want) {
		r.t.Fatalf("the agent was prompted %q, want a prompt ending %q", prompt.Message, want)
	}
	sh.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
	sh.send(shimwire.AgentStart{})
	return prompt
}

func (r *pauseDaemonRig) deliver(token claim.Token, task string) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver", api.DeliverRequest{Task: task}, true)
	if status != http.StatusOK && status != http.StatusAccepted {
		r.t.Fatalf("the operator's delivery to %s = %d; body %s", token, status, body)
	}
}

func (r *pauseDaemonRig) state() api.State {
	r.t.Helper()
	return r.d.state()
}

func (r *pauseDaemonRig) count(sql string, args ...any) int {
	r.t.Helper()
	var n int
	if err := r.pool.QueryRow(r.ctx, sql, args...).Scan(&n); err != nil {
		r.t.Fatalf("count %q: %v", sql, err)
	}
	return n
}

func (r *pauseDaemonRig) enqueue(issue string, payload record.OutboxPayload) int64 {
	r.t.Helper()
	row, err := record.NewOutboxRow(issue, payload, r.dueNow())
	if err != nil {
		r.t.Fatalf("build the outbox row of %s: %v", issue, err)
	}
	var id int64
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = r.records.EnqueueID(r.ctx, tx, row)
		return err
	}); err != nil {
		r.t.Fatalf("queue the outbox row of %s: %v", issue, err)
	}
	return id
}

func (r *pauseDaemonRig) outboxRows(issue string) map[int64]string {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select id, kind || '/' || coalesce(payload->>'kind', payload->>'op', '') from outbox where issue = $1`, issue)
	if err != nil {
		r.t.Fatalf("read the outbox rows of %s: %v", issue, err)
	}
	defer rows.Close()
	found := map[int64]string{}
	for rows.Next() {
		var id int64
		var what string
		if err := rows.Scan(&id, &what); err != nil {
			r.t.Fatalf("read the outbox rows of %s: %v", issue, err)
		}
		found[id] = what
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the outbox rows of %s: %v", issue, err)
	}
	return found
}

func (r *pauseDaemonRig) recordOf(key string) *record.Issue {
	r.t.Helper()
	var recorded *record.Issue
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		recorded, err = r.records.Issue(r.ctx, tx, key)
		return err
	}); err != nil {
		r.t.Fatalf("read the record of %s: %v", key, err)
	}
	return recorded
}

func (r *pauseDaemonRig) dueNow() time.Time {
	at := time.Now().UTC()
	if now := r.clock.Now().UTC(); now.Before(at) {
		at = now
	}
	return at
}

func (r *pauseDaemonRig) makeDue(kind record.OutboxKind, issues ...string) int {
	r.t.Helper()
	of := fmt.Sprintf("the %s rows of %s", kind, strings.Join(issues, ", "))
	r.eventually("no lane to hold "+of, func() bool {
		return r.count(`select count(*) from outbox where kind = $1 and issue = any($2) and lease_token <> ''`, string(kind), issues) == 0
	})
	moved, err := r.pool.Exec(r.ctx, `update outbox set next_at = least(now(), $3) - interval '1 minute' where kind = $1 and issue = any($2)`,
		string(kind), issues, r.clock.Now().UTC())
	if err != nil {
		r.t.Fatalf("make %s due: %v", of, err)
	}
	return int(moved.RowsAffected())
}

func (r *pauseDaemonRig) later() time.Time {
	now, wall := r.clock.Now().UTC(), time.Now().UTC()
	if wall.After(now) {
		return wall
	}
	return now
}

func (r *pauseDaemonRig) startRows(issue string, role claim.Role) []string {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select coalesce(payload->>'wakeKind', ''), coalesce(payload->>'pause', '0') from outbox
		where kind = 'supervise' and issue = $1 and payload->>'op' = 'start' and payload->>'role' = $2 order by id`, issue, string(role))
	if err != nil {
		r.t.Fatalf("read the starts of %s's %s: %v", issue, role, err)
	}
	defer rows.Close()
	var starts []string
	for rows.Next() {
		var kind, pause string
		if err := rows.Scan(&kind, &pause); err != nil {
			r.t.Fatal(err)
		}
		starts = append(starts, kind+"/"+pause)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the starts of %s's %s: %v", issue, role, err)
	}
	return starts
}

func heldIn(held []api.PauseHeldView, kind string, issue string) []api.PauseHeldView {
	var of []api.PauseHeldView
	for _, row := range held {
		if row.Issue == issue && row.Kind == kind {
			of = append(of, row)
		}
	}
	return of
}
