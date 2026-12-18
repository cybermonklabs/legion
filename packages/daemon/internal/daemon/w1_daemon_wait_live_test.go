//go:build e2e

package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestR1DaemonWaitClosedLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	mode := w1CoreSelect(t, "daemon-wait-closed", "")
	for _, point := range []string{"register", "ready"} {
		t.Run(point, func(t *testing.T) { w1PortRun(t, mode, rigAPIPortClosed, point, false) })
	}
}

func TestR1DaemonWaitHeldLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	mode := w1CoreSelect(t, "daemon-wait-held", "")
	for _, point := range []string{"register", "ready"} {
		t.Run(point, func(t *testing.T) { w1PortRun(t, mode, rigAPIPortHeld, point, false) })
	}
}

func TestR1DaemonWaitBaseControlLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	mode := w1CoreSelect(t, "daemon-wait-control", "base")
	w1PortRun(t, mode, rigAPIPortClosed, "register", true)
}

func w1PortRun(t *testing.T, mode w1CoreMode, port rigAPIPortMode, point string, base bool) {
	row := "daemon-wait-" + string(port)
	if base {
		row = "daemon-wait-control"
	}
	r, evidence := w1CoreNew(t, row, false)
	if r.apiProxy != nil {
		t.Fatal("physical outage is behind an API proxy")
	}
	bound := mode.delay(20*time.Minute, 20*time.Second)
	if base {
		bound = 20 * time.Minute
	}
	r.cfg.StallLimits.CallBound = &bound
	r.rt.environment = append(r.rt.environment, "LEGION_STALL_CALL_BOUND_MS="+strconv.FormatInt(bound.Milliseconds(), 10))
	mergerKey, secondKey, controlKey := r.cfg.Project+"-1", r.cfg.Project+"-2", r.cfg.Project+"-3"
	merger, second, control := r.token(mergerKey, claim.RoleMerger), r.token(secondKey, claim.RoleImplementer), r.token(controlKey, claim.RoleImplementer)
	model := newCompletionStandin(t, rigModelProvider, runtime.BackendOmp)
	stuck := newScriptedStandin(t, "w1-port-control", "W1-NO-SUBAGENT-"+randomSuffix(t))
	w1PortModels(t, r, model, stuck, control)
	commit := w1PortWorkspace(t, r, mergerKey)
	barrier := &w1PortBarrier{}
	r.opts.bootOverrides = func(o *overrides) {
		listen := o.listen
		o.listen = func(network, address string) (net.Listener, error) {
			inner, err := listen(network, address)
			if err != nil {
				return nil, err
			}
			return &w1PortListener{Listener: inner, barrier: barrier, resolve: r.rt.bootTokenOf, closed: make(chan struct{})}, nil
		}
	}
	r.seed(rigSeed{issue: mergerKey, phase: phase.Merging, role: claim.RoleMerger, task: w1CoreTask},
		rigSeed{issue: controlKey, phase: phase.Implementing, role: claim.RoleImplementer, task: w1CoreTask})
	r.boot()
	for _, token := range []claim.Token{merger, control} {
		r.awaitReady(token)
		w1CoreIdle(r, token)
	}
	originalMerger := w1CoreIdentity(t, r, merger, true)
	originalSession := r.claim(merger).Session
	evidence.process(merger, originalMerger, originalSession)
	before := evidence.snapshot("before-interruption")
	from := r.daemon.count()
	marker := "W1-PORT-COMPLETE-" + randomSuffix(t)
	call := model.arm(marker, map[string]any{"op": "handoff_complete", "summary": marker}, true)
	t.Cleanup(call.release)
	r.legionClaims("deliver", "--claim", string(merger), "--task", marker+": report the merge using handoff_complete.")
	call.awaitReached(t, paneReady)
	controlMarker := "W1-PORT-STUCK-" + randomSuffix(t)
	pidFile := filepath.Join(r.rt.workDir(liveRepo, controlKey), "stuck.pid")
	stuck.callTool(promptCarrying(controlMarker), "bash", map[string]any{"command": "sh -c 'echo $$ > \"$1\"; exec sleep 14400' w1-stuck " + strconv.Quote(pidFile), "pty": true, "timeout": 0})
	r.legionClaims("deliver", "--claim", string(control), "--task", controlMarker+": run the check in the foreground.")
	var stuckPID int
	r.await("the unrelated foreground control to start", paneReady, func() bool {
		body, err := os.ReadFile(pidFile)
		if err != nil {
			return false
		}
		stuckPID, err = strconv.Atoi(strings.TrimSpace(string(body)))
		return err == nil && alive(stuckPID)
	})
	controlIdentity := w1CoreIdentity(t, r, control, true)
	if stuckPID == controlIdentity.omp || stuckPID == controlIdentity.pane.pid {
		t.Fatalf("foreground control recorded its shim/OMP PID instead of a separate child: %d", stuckPID)
	}
	stuckTicks, _, err := startTicks(stuckPID)
	if err != nil {
		t.Fatal(err)
	}
	evidence.event("watchdog-control-start", map[string]any{"claim": control, "pid": stuckPID, "ticks": stuckTicks, "bound": bound.String()})
	r.d.stop()
	r.seed(rigSeed{issue: secondKey, phase: phase.Implementing, role: claim.RoleImplementer, task: w1CoreTask})
	hello := r.relay.armHelloAck(second)
	t.Cleanup(hello.resume)
	var controllerHello *rigHelloAckGate
	var originalController w1CoreProcess
	controller := claim.ControllerToken(r.project)
	if port == rigAPIPortClosed && point == "register" && !base {
		r.cfg.ControllerLaunch = config.ControllerLaunchDaemon
		controllerHello = r.relay.armHelloAck(controller)
		t.Cleanup(controllerHello.resume)
	}
	route := w1CoreRegister
	if point == "ready" {
		route = w1CoreReady
	}
	gate := barrier.arm(second, route)
	r.boot()
	w1CoreAwaitAck(t, hello, second)
	if controllerHello != nil {
		w1CoreAwaitAck(t, controllerHello, controller)
		originalController = w1CoreIdentity(t, r, controller, false)
	}
	hello.resume()
	request := gate.await(t)
	if request.Claim != second || request.Route != route {
		t.Fatalf("wrong physical boundary: %+v", request)
	}
	secondIdentity := w1CoreIdentity(t, r, second, true)
	atStop := r.claim(second)
	if point == "register" && atStop.Session != "" {
		t.Fatalf("registration applied before stop: %+v", atStop)
	}
	if point == "ready" && (atStop.State != string(supervise.StateRegistered) || atStop.Session != request.Session) {
		t.Fatalf("ready did not prove successful register-answer consumption before interruption: %+v request=%+v", atStop, request)
	}
	before[second] = atStop
	stoppedAt := r.stopDaemonAPI(port)
	if controllerHello != nil {
		controllerHello.resume()
		r.await("the original controller to start its health-read wait", paneReady, func() bool {
			originalController.same(t, r, controller)
			return rigChildRunning(originalController.pane.pid, r.omp) != 0
		})
		originalController = w1CoreIdentity(t, r, controller, true)
		evidence.process(controller, originalController, "")
	}
	if point == "register" && w1CoreStore(t, r, second).Session != "" {
		t.Fatal("the gated register reached the daemon")
	}
	evidence.event("physical-outage-start", map[string]any{"port_mode": port, "interruption": point, "stopped": stoppedAt, "request": request,
		"before_counts": atStop.Budgets, "generation": atStop.Generation, "session": atStop.Session})
	evidence.process(second, secondIdentity, atStop.Session)
	call.release()
	released := time.Now()
	var result *toolResult
	var answeredAt time.Time
	probeAt := time.Time{}
	outage := mode.delay(w1CoreOutage, 2*time.Minute)
	if base && mode.smoke {
		outage = 11 * time.Minute
	}
	w1CoreUntil(t, stoppedAt.Add(outage), func() {
		originalMerger.same(t, r, merger)
		if !base {
			secondIdentity.same(t, r, second)
		}
		if controllerHello != nil {
			originalController.same(t, r, controller)
		}
		select {
		case answer := <-call.result:
			result, answeredAt = &answer, time.Now()
			evidence.event("completion-result-during-outage", map[string]any{"at": answeredAt, "error": answer.isError, "text": answer.text, "elapsed": answeredAt.Sub(released).String()})
		default:
		}
		if time.Since(probeAt) >= time.Minute {
			w1PortProbe(t, r, port, evidence)
			probeAt = time.Now()
		}
		if !base && result != nil {
			t.Fatalf("completion ended during the physical outage: %+v", *result)
		}
	})
	w1PortProbe(t, r, port, evidence)
	r.boot()
	serving := time.Now()
	evidence.event("physical-outage-end", map[string]any{"serving": serving, "outage": serving.Sub(stoppedAt).String(), "boot": r.boots})
	if base {
		if result == nil || !result.isError || !strings.Contains(result.text, "10 minutes") ||
			answeredAt.Sub(released) < 10*time.Minute || answeredAt.Sub(released) > 10*time.Minute+2*time.Minute {
			t.Fatalf("base control did not observe the old ten-minute phase-call failure: result=%+v elapsed=%s", result, answeredAt.Sub(released))
		}
	} else if result == nil {
		answer := call.awaitResult(t, 10*time.Minute)
		result, answeredAt = &answer, time.Now()
	}
	if !base {
		if result.isError && !strings.Contains(result.text, "earlier attempt") && !strings.Contains(result.text, "may have been applied") {
			t.Fatalf("real completion failed after recovery: %s", result.text)
		}
		w1PortCompletion(t, r, mergerKey, merger, commit, r.booted, evidence)
		r.awaitReady(second)
		w1CoreIdle(r, second)
		originalMerger.same(t, r, merger)
		secondIdentity.same(t, r, second)
		if r.claim(merger).Session != originalSession {
			t.Fatal("the first worker changed session")
		}
		if point == "ready" && r.claim(second).Session != atStop.Session {
			t.Fatal("the second worker changed its registered session")
		}
		readMarker := "W1-LATE-BOOT-READ-" + randomSuffix(t)
		read := model.arm(readMarker, map[string]any{"op": "read_record"}, false)
		r.legionClaims("deliver", "--claim", string(second), "--task", readMarker+": use the Legion read_record tool, then wait.")
		read.awaitReached(t, paneReady)
		if answer := read.awaitResult(t, paneReady); answer.isError || !strings.Contains(answer.text, secondKey) {
			t.Fatalf("the late-booted actual Legion tool is unusable: %+v", answer)
		}
		evidence.event("late-boot-legion-tool", map[string]any{"claim": second, "operation": "read_record", "issue": secondKey})
		if controllerHello != nil {
			r.awaitReady(controller)
			originalController.same(t, r, controller)
			w1PortController(t, r, controller, stoppedAt, r.booted, evidence)
		}
	}
	past := serving.Add(mode.delay(w1CoreBootAllowance(r)+w1CoreMargin, 5*time.Second))
	if !base && !mode.smoke {
		window := r.daemon.firstAfter(from, func(line loggedRecord) bool {
			if line.Message != "daemon contact deadline" || line.Attrs["claim"] != string(second) ||
				line.Attrs["action"] != "start" || w1CoreNumber(line.Attrs["rig_boot"]) != float64(r.boots) {
				return false
			}
			return w1CoreParseTime(t, line.Attrs["due"]).Sub(w1CoreParseTime(t, line.Attrs["origin"])) == w1CoreBootAllowance(r)
		})
		if window == nil {
			t.Fatal("the restarted daemon recorded no actual post-hello registration window")
		}
		past = w1CoreParseTime(t, window.Attrs["due"]).Add(w1CoreMargin)
		evidence.event("actual-restart-registration-window", window.Attrs)
	}
	if base && mode.smoke {
		past = serving.Add(runtime.RegistrationDeadline(r.cfg.WorkerBootTimeout, r.cfg.WorkerBootRegistrationDeadlineIntervals, 0) + w1CoreMargin)
	}
	w1CoreUntil(t, past, func() {
		if !base {
			originalMerger.same(t, r, merger)
			secondIdentity.same(t, r, second)
		}
	})
	evidence.snapshot("past-restart-registration-deadline")
	if base {
		charged := r.daemon.firstAfter(from, func(line loggedRecord) bool {
			return line.Attrs["claim"] == string(second) && w1CoreNumber(line.Attrs["rig_boot"]) == float64(r.boots) &&
				(strings.HasSuffix(line.Message, "; retired its process") && w1CoreNumber(line.Attrs["launchFailure"]) >= 1 ||
					w1CoreNumber(line.Attrs["launchFailures"]) >= 1)
		})
		if charged == nil {
			t.Fatal("base control observed no second-claim launch-failure event")
		}
		evidence.event("base-negative-control-observed", map[string]any{"phase_call_elapsed": answeredAt.Sub(released).String(), "phase_call_error": result.text,
			"launch_failure_message": charged.Message, "launch_failure_attributes": charged.Attrs})
	} else {
		w1CoreNoCharge(t, r, from, w1CoreOnly(before, merger, second))
		w1CoreNoWatch(t, r, merger, second)
	}
	controlSession := r.claim(control).SessionFile
	r.await("the enabled watchdog to stop unrelated stuck work", 3*time.Minute, func() bool {
		ticks, live, err := startTicks(stuckPID)
		watch, _ := w1CoreWatchRecords(t, controlSession)
		return err == nil && (!live || ticks != stuckTicks) && len(watch) > 0
	})
	evidence.event("watchdog-control-stopped", map[string]any{"claim": control, "pid": stuckPID, "session_file": controlSession})
	evidence.logs()
}

func w1PortModels(t *testing.T, r *rig, model *completionStandin, control *scriptedStandin, token claim.Token) {
	t.Helper()
	agent := filepath.Join(r.home, ".omp", "profiles", r.profile, "agent")
	writeProofFile(t, filepath.Join(agent, "models.yml"), "providers:\n"+standinProviderEntry(rigModelProvider, model.url, true)+standinProviderEntry(control.name, control.url, true))
	writeProofFile(t, filepath.Join(agent, "config.yml"), "enabledModels:\n  - "+standinModel(rigModelProvider)+"\n  - "+standinModel(control.name)+"\nstartup:\n  setupWizard: false\n")
	mainOverlay, controlOverlay := filepath.Join(t.TempDir(), "model.yml"), filepath.Join(t.TempDir(), "control.yml")
	writeRoleOverlay(t, mainOverlay, standinModel(rigModelProvider))
	writeRoleOverlay(t, controlOverlay, standinModel(control.name))
	r.rt.overlays = func(held claim.Token) []string {
		if held == token {
			return []string{controlOverlay}
		}
		return []string{mainOverlay}
	}
}

func w1PortWorkspace(t *testing.T, r *rig, issue string) string {
	t.Helper()
	jj := os.Getenv("LEGION_E2E_W1_JJ")
	if jj == "" {
		var err error
		jj, err = exec.LookPath("jj")
		if err != nil {
			t.Fatal("the physical completion proof requires a real jj executable")
		}
	}
	jj, err := filepath.Abs(jj)
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.Symlink(jj, filepath.Join(bin, "jj")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	workspace, home := r.rt.workDir(liveRepo, issue), t.TempDir()
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	configFile := filepath.Join(home, "config.toml")
	writeProofFile(t, configFile, "")
	run := func(args ...string) string {
		full := append([]string{"--config", "user.name=W1 proof", "--config", "user.email=w1@legion.invalid"}, args...)
		cmd := exec.Command(jj, full...)
		cmd.Dir = workspace
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "JJ_CONFIG=" + configFile, "LANG=C.UTF-8", "TMPDIR=" + os.Getenv("TMPDIR")}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("fixture jj %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("git", "init")
	writeProofFile(t, filepath.Join(workspace, "merge.txt"), "the physical outage completion\n")
	run("commit", "-m", "the proof's merged change")
	return run("log", "-r", "@-", "--no-graph", "-T", "commit_id")
}

func w1PortCompletion(t *testing.T, r *rig, issue string, token claim.Token, commit string, after time.Time, e *w1CoreEvidence) {
	t.Helper()
	var row record.PhaseRow
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.records.Phases(ctx, tx, issue)
		if err != nil {
			return err
		}
		for _, candidate := range rows {
			if candidate.Role == claim.RoleMerger {
				row = candidate
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if row.HandoffCommit != commit || row.CompletedAt.Before(after) {
		t.Fatalf("actual merger phase row does not record completion after recovery: %+v", row)
	}
	answered := r.daemon.matching(func(line loggedRecord) bool {
		return line.Message == "api: handoff completion answered" && line.Attrs["claim"] == string(token) && line.Attrs["commit"] == commit && w1CoreNumber(line.Attrs["status"]) == 200 && !line.at.Before(after)
	})
	if len(answered) == 0 {
		t.Fatal("no real successful completion application after restart")
	}
	e.event("completion-applied", map[string]any{"issue": issue, "commit": row.HandoffCommit, "completed_at": row.CompletedAt, "summary": row.Summary})
}

func w1PortController(t *testing.T, r *rig, token claim.Token, stopped, serving time.Time, e *w1CoreEvidence) {
	t.Helper()
	held := r.claim(token)
	pane := r.rt.current(token)
	body, err := os.ReadFile(pane.log)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "controller health") {
		t.Fatal("controller log records no health-read wait through the closed port")
	}
	if held.LastReady == nil || held.LastReady.Before(serving) {
		t.Fatalf("controller has no post-outage ready: %+v", held)
	}
	if held.Budgets.LaunchFailures != 0 || held.Budgets.Deaths != 0 {
		t.Fatalf("controller was charged: %+v", held)
	}
	for _, line := range r.daemon.matching(func(line loggedRecord) bool { return line.Attrs["claim"] == string(token) && !line.at.Before(stopped) }) {
		if w1CoreCharge(line) {
			t.Fatalf("controller startup charged in complete log: %+v", line)
		}
	}
	e.process(token, w1CoreIdentity(t, r, token, true), held.Session)
	e.event("controller-health-register-ready", held)
}

func w1PortProbe(t *testing.T, r *rig, mode rigAPIPortMode, e *w1CoreEvidence) {
	t.Helper()
	address := net.JoinHostPort(r.cfg.Bind, strconv.Itoa(r.cfg.Port))
	conn, err := net.DialTimeout("tcp", address, time.Second)
	if mode == rigAPIPortClosed {
		if conn != nil {
			_ = conn.Close()
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			t.Fatalf("closed physical port did not refuse: %v", err)
		}
		listener, listenErr := net.Listen("tcp", address)
		if listener != nil {
			_ = listener.Close()
		}
		if !errors.Is(listenErr, syscall.EADDRINUSE) {
			t.Fatalf("closed port reservation was not exclusive: %v", listenErr)
		}
		e.event("physical-port-probe", map[string]any{"mode": mode, "dial": err.Error(), "exclusive_bind": listenErr.Error()})
		return
	}
	if err != nil {
		t.Fatalf("held physical port did not take TCP connection: %v", err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(200 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, "GET /healthz HTTP/1.1\r\nHost: rig\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	var byte [1]byte
	_, err = conn.Read(byte[:])
	var timeout net.Error
	if !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Fatalf("held physical port answered/closed rather than no-answer: %v", err)
	}
	e.event("physical-port-probe", map[string]any{"mode": mode, "tcp_connected": true, "read": err.Error()})
}

type w1PortRequest struct {
	Claim   claim.Token `json:"claim"`
	Session string      `json:"session,omitempty"`
	Route   string      `json:"route"`
	At      time.Time   `json:"at"`
}

type w1PortRequestGate struct {
	token   claim.Token
	route   string
	reached chan w1PortRequest
}

func (g *w1PortRequestGate) await(t *testing.T) w1PortRequest {
	t.Helper()
	select {
	case request := <-g.reached:
		return request
	case <-time.After(paneReady):
		t.Fatal("the physical API request did not reach its listener barrier")
		return w1PortRequest{}
	}
}

type w1PortBarrier struct {
	mu   sync.Mutex
	gate *w1PortRequestGate
}

func (b *w1PortBarrier) arm(token claim.Token, route string) *w1PortRequestGate {
	b.mu.Lock()
	defer b.mu.Unlock()
	gate := &w1PortRequestGate{token: token, route: route, reached: make(chan w1PortRequest, 1)}
	b.gate = gate
	return gate
}

// The boundary decorates the daemon's own listener, so workers still dial the physical port.
type w1PortListener struct {
	net.Listener
	barrier *w1PortBarrier
	resolve func(string) (claim.Token, uint64, bool)
	closed  chan struct{}
	once    sync.Once
}

func (l *w1PortListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return l.Listener.Close()
}
func (l *w1PortListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &w1PortConn{Conn: conn, listener: l, reader: bufio.NewReader(conn)}, nil
}

type w1PortConn struct {
	net.Conn
	listener *w1PortListener
	reader   *bufio.Reader
	pending  bytes.Buffer
}

func (c *w1PortConn) Read(p []byte) (int, error) {
	if c.pending.Len() != 0 {
		return c.pending.Read(p)
	}
	req, err := http.ReadRequest(c.reader)
	if err != nil {
		return 0, err
	}
	body, err := io.ReadAll(req.Body)
	_ = req.Body.Close()
	if err != nil {
		return 0, err
	}
	var id struct {
		Boot    string      `json:"bootToken"`
		Claim   claim.Token `json:"claimToken"`
		Session string      `json:"sessionId"`
	}
	_ = json.Unmarshal(body, &id)
	if id.Boot != "" {
		if token, _, known := c.listener.resolve(id.Boot); known {
			id.Claim = token
		}
	}
	c.listener.barrier.mu.Lock()
	gate := c.listener.barrier.gate
	if gate != nil && gate.token == id.Claim && gate.route == req.URL.Path {
		c.listener.barrier.gate = nil
	} else {
		gate = nil
	}
	c.listener.barrier.mu.Unlock()
	if gate != nil {
		gate.reached <- w1PortRequest{Claim: id.Claim, Session: id.Session, Route: req.URL.Path, At: time.Now()}
		<-c.listener.closed
		return 0, io.EOF
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	if err := req.Write(&c.pending); err != nil {
		return 0, err
	}
	return c.pending.Read(p)
}
