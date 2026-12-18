//go:build e2e

package daemon

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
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

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// This file is part of the driver of scripts/e2e/legion-state-snapshot.sh
// (legion_state_snapshot_live_test.go): the run's daemons, those of this checkout in this process
// (snapshotDaemon) and those of the base commit in a process of the base driver (snapshotHosted,
// hostSnapshotDaemon), and the NATS proxy and the listeners they reach the bus through.

// ---- the daemons --------------------------------------------------------------------------------

// snapshotDaemonSpec is everything a daemon of the run boots on, which the run hands the base
// driver's process as JSON for a daemon it hosts: the project, the address it serves, its state
// directory and store, Dispatch and the bearer it presents there, the listener it publishes
// through, the bus, its admission cap and the file its log goes to.
type snapshotDaemonSpec struct {
	Project       string `json:"project"`
	Port          int    `json:"port"`
	StateDir      string `json:"stateDir"`
	Database      string `json:"database"`
	Dispatch      string `json:"dispatch"`
	DispatchToken string `json:"dispatchToken"`
	Envoy         string `json:"envoy"`
	NATS          string `json:"nats"`
	Cap           int    `json:"cap"`
	Log           string `json:"log"`
}

// daemonSpec is a spec of project's daemon on the run's Dispatch, with a state directory and a
// store of the run's own, serving port.
func (r *snapshotRun) daemonSpec(project string, cap int, envoy, natsURL string, port int, log string) snapshotDaemonSpec {
	return snapshotDaemonSpec{
		Project: project, Port: port, StateDir: shortTempDir(r.top), Database: blockersDatabase(r.top),
		Dispatch: r.disp.base, DispatchToken: scratchAgentToken, Envoy: envoy, NATS: natsURL, Cap: cap, Log: log,
	}
}

// localDaemon is project's daemon of this checkout in this process, on a port held for it.
func (r *snapshotRun) localDaemon(project string, cap int, envoy, natsURL string) *snapshotDaemon {
	spec := r.daemonSpec(project, cap, envoy, natsURL, holdPortOn(r.top, "127.0.0.1"), filepath.Join(r.evidence, "daemon-"+project+".log"))
	return newSnapshotDaemon(r.top, r.t, project+"'s daemon of this checkout", spec)
}

// freePort is a loopback port the run held and let go, for a daemon of another process to bind.
func (r *snapshotRun) freePort() int {
	port := holdPortOn(r.top, "127.0.0.1")
	listener, err := heldListen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		r.t.Fatalf("take the held port %d: %v", port, err)
	}
	_ = listener.Close()
	return port
}

// snapshotDaemon is one daemon in this process: booted through run, on the package's fake runtime,
// with GitHub answered by a stand-in, the workflow's handlers handed over at its boot (apply), and
// its state rows held in its outbox while holdState is set.
type snapshotDaemon struct {
	t, top    *testing.T
	label     string
	cfg       config.Config
	github    string
	log       io.Writer
	rt        *fake.Runtime
	d         *daemon
	mu        sync.Mutex
	apply     func(ctx context.Context, source, eventID string, fact intake.Fact) (intake.Result, error)
	holdState atomic.Bool
}

// newSnapshotDaemon readies spec's daemon, whose lifetime is top's and whose failures are t's.
func newSnapshotDaemon(top, t *testing.T, label string, spec snapshotDaemonSpec) *snapshotDaemon {
	return &snapshotDaemon{t: t, top: top, label: label, cfg: snapshotDaemonConfig(top, spec), github: blockersGitHub(top),
		log: evidenceFile(top, spec.Log)}
}

// snapshotDaemonConfig is spec's configuration: testConfig's, but on spec's port, state directory
// and store, a Dispatch, a listener and a bus of the run's, and the design gate off, so an
// architect's registration of its design starts the planning. No controller tick runs: the first
// is an hour after the start.
func snapshotDaemonConfig(t *testing.T, spec snapshotDaemonSpec) config.Config {
	t.Helper()
	operatorToken := filepath.Join(t.TempDir(), "operator-token")
	dispatchToken := filepath.Join(t.TempDir(), "dispatch-token")
	for path, value := range map[string]string{operatorToken: testOperatorToken, dispatchToken: spec.DispatchToken} {
		if err := os.WriteFile(path, []byte(value+"\n"), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	cfg := config.Config{
		Project:                                 spec.Project,
		Projects:                                map[string]config.Project{spec.Project: {}},
		Port:                                    spec.Port,
		Bind:                                    "127.0.0.1",
		PostgresDSN:                             spec.Database,
		StateDir:                                spec.StateDir,
		Runtime:                                 config.Runtime{Name: "tmux"},
		AdmissionCap:                            spec.Cap,
		ReviewRoundCap:                          config.DefaultReviewRoundCap,
		DaemonURL:                               "http://127.0.0.1:" + strconv.Itoa(spec.Port),
		WorkerStreamPort:                        0,
		WorkerBootTimeout:                       120 * time.Second,
		WorkerBootRegistrationDeadlineIntervals: 3,
		WorkerRPCTimeout:                        5 * time.Second,
		WorkerStopTimeout:                       10 * time.Second,
		TreeStopTimeout:                         60 * time.Second,
		SlowCommandTimeout:                      300 * time.Second,
		ProbeInterval:                           30 * time.Second,
		LaunchFailureLimit:                      3,
		PromptFailureLimit:                      3,
		PromptRetireLimit:                       2,
		OperatorTokenFile:                       operatorToken,
		EnvoyURL:                                spec.Envoy,
		ControllerLaunch:                        config.ControllerLaunchOperator,
		ControllerWakeInterval:                  time.Hour,
		DispatchURL:                             spec.Dispatch,
		DispatchTokenFile:                       dispatchToken,
		NatsURLs:                                []string{spec.NATS},
	}
	cfg.Gates.Design = config.DesignGateOff.Steps()
	return cfg
}

func (s *snapshotDaemon) on(t *testing.T) {
	s.t = t
	if s.d != nil {
		s.d.t = t
	}
}

func (s *snapshotDaemon) name() string { return s.label }
func (s *snapshotDaemon) api() *daemon { return s.d }

// boot starts the daemon on a fresh fake runtime, its address held already (holdPortOn, holdPortAt
// or rebindHeldPorts), as personHandoverRig.boot does, with its JSON log at debug in its file.
func (s *snapshotDaemon) boot() {
	s.t.Helper()
	s.rt = fake.NewRuntime()
	// A pods runtime provisions each claim's workspace itself, so the daemon clones nothing.
	s.rt.InPod = true
	o := fakeRuntime(s.rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = s.github
	o.controllerFirstWake = time.Hour
	o.supervising = func(_ *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		s.mu.Lock()
		s.apply = apply
		s.mu.Unlock()
	}
	o.holdOutbox = func(row record.OutboxRow) bool {
		return s.holdState.Load() && record.LaneOf(row.Kind) == record.LaneState
	}
	s.d = startDaemonLoggingFor(s.top, s.t, s.cfg, o, slog.New(slog.NewJSONHandler(s.log, &slog.HandlerOptions{Level: slog.LevelDebug})))
}

func (s *snapshotDaemon) stop() {
	s.t.Helper()
	s.d.stop()
}

// admitToPlanning hands key, a root a session labelled, to Legion as the person's todo, waits for
// its admission and its architect's launch, registers that launch's session, and has the architect
// register key's primary document as its design, which with the gate off starts its planning.
func (s *snapshotDaemon) admitToPlanning(key, artifact string) {
	t := s.t
	t.Helper()
	setDispatchStatus(t, s.cfg.DispatchURL, key, "todo")
	settled(t, s.d, "admit "+key+" into a slot", func(state api.State) bool { return slices.Contains(state.Admission.Active, key) })
	architect := snapshotToken(t, s.cfg.Project, key, claim.RoleArchitect)
	testwait.Eventually(t, "the daemon to launch the architect of "+key, func() bool {
		return slices.ContainsFunc(s.rt.Calls(), func(call fake.Call) bool {
			return (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == architect
		})
	})
	session, secret := registerLaunch(t, s.d, lastLaunch(t, s.rt, architect))
	awaitDispatchStatus(t, s.cfg.DispatchURL, key, "in_progress")
	grant := sessionGrants(t, s.d, session, secret, key)
	if status, answer := s.d.request(http.MethodPost, "/legion/v1/gates/register", api.GateRegisterRequest{
		GrantID: grant(), Issue: key, ArtifactID: artifact, Version: 1,
	}, false); status != http.StatusOK {
		t.Fatalf("the architect's design-gate registration on %s = %d; body %s", key, status, answer)
	}
	settled(t, s.d, "start the planning of "+key, func(state api.State) bool { return state.Issues[key].Phase == phase.Planning })
}

// hold fails key's planner, as its machine fails a claim whose budgets ran out: the daemon applies
// the claim's failure (intake.ClaimFailed, under the supervisor's source), which holds key.
func (s *snapshotDaemon) hold(key string) {
	t := s.t
	t.Helper()
	planner := snapshotToken(t, s.cfg.Project, key, claim.RolePlanner)
	s.applyFact(terminalSource, fmt.Sprintf("supervise:%s:rig-%s:failed", planner, rand.Text()), intake.ClaimFailed{
		Issue: key, Role: claim.RolePlanner, Reason: "the planner's process died, and its budget of launches is spent", Cause: supervise.CauseDied,
	})
	settled(t, s.d, "hold "+key, func(state api.State) bool { return state.Issues[key].Phase == phase.Held })
}

// release is the operator's retry of key's planner (`legion claims retry`, intake.RestartPhase),
// which gives the held issue its phase back.
func (s *snapshotDaemon) release(key string) {
	t := s.t
	t.Helper()
	planner := snapshotToken(t, s.cfg.Project, key, claim.RolePlanner)
	s.applyFact("api", "api:claims/retry:"+rand.Text(), intake.RestartPhase{Issue: key, Role: claim.RolePlanner, Claim: planner})
	settled(t, s.d, "give "+key+" its planning back", func(state api.State) bool { return state.Issues[key].Phase == phase.Planning })
}

// applyFact applies fact with the daemon's own handlers under eventID, as its machines and its API
// apply one, and fails on a refusal.
func (s *snapshotDaemon) applyFact(source, eventID string, fact intake.Fact) {
	t := s.t
	t.Helper()
	s.mu.Lock()
	apply := s.apply
	s.mu.Unlock()
	if apply == nil {
		t.Fatalf("the daemon handed over no handlers at its boot")
	}
	result, err := apply(t.Context(), source, eventID, fact)
	if err != nil {
		t.Fatalf("apply %T %s: %v", fact, eventID, err)
	}
	if result.Refusal != nil {
		t.Fatalf("apply %T %s: refused %+v", fact, eventID, *result.Refusal)
	}
}

// snapshotToken is role's claim token on key in project.
func snapshotToken(t *testing.T, project, key string, role claim.Role) claim.Token {
	t.Helper()
	token, err := claim.ProjectToken(project)
	if err != nil {
		t.Fatalf("the project token of %s: %v", project, err)
	}
	claimed, err := claim.NewToken(token, key, role)
	if err != nil {
		t.Fatalf("the %s claim token of %s: %v", role, key, err)
	}
	return claimed
}

// ---- the daemon of the base commit, in the base driver's process --------------------------------

// snapshotHosted is a daemon the base driver's process hosts (hostSnapshotDaemon): this driver writes
// one command a line to its standard input and reads its replies, each a line of its standard
// output marked snapshotHostReplyMark; everything else it prints goes to its log. d reads its
// daemon's API.
type snapshotHosted struct {
	t       *testing.T
	label   string
	d       *daemon
	stdin   io.WriteCloser
	replies chan string
	exited  chan struct{}
	output  *syncBuffer
}

// startSnapshotHost starts the base driver as the host of spec's daemon and waits for its boot.
func startSnapshotHost(r *snapshotRun, label string, spec snapshotDaemonSpec) *snapshotHosted {
	t := r.t
	t.Helper()
	encoded, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(r.programs[snapshotBaseDriverEnv], "-test.run", "^TestLegionStateSnapshotLive$", "-test.count=1", "-test.timeout=90m")
	command.Dir = r.top.TempDir()
	command.Env = append(os.Environ(), snapshotHostEnv+"="+string(encoded))
	h := &snapshotHosted{t: t, label: label, replies: make(chan string, 4), exited: make(chan struct{}), output: &syncBuffer{}}
	file := evidenceFile(r.top, filepath.Join(r.evidence, "host-"+spec.Project+"-base.log"))
	logged := io.MultiWriter(file, h.output)
	command.Stderr = logged
	if h.stdin, err = command.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatalf("start the base driver as the host of %s: %v", label, err)
	}
	scanned := make(chan struct{})
	go func() {
		defer close(scanned)
		lines := bufio.NewScanner(stdout)
		lines.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for lines.Scan() {
			line := lines.Text()
			fmt.Fprintln(logged, line)
			if reply, ok := strings.CutPrefix(line, snapshotHostReplyMark); ok {
				h.replies <- reply
			}
		}
	}()
	go func() {
		<-scanned
		_ = command.Wait()
		close(h.exited)
	}()
	r.top.Cleanup(func() {
		_ = h.stdin.Close()
		select {
		case <-h.exited:
		case <-time.After(snapshotTeardownBudget):
			_ = command.Process.Kill()
			<-h.exited
		}
	})
	ready := h.await("its daemon's boot")
	base, ok := strings.CutPrefix(ready, "ready ")
	if !ok {
		t.Fatalf("the host of %s answered %q to its boot", label, ready)
	}
	h.d = &daemon{t: t, cfg: snapshotDaemonConfig(r.top, spec), base: base, client: &http.Client{Timeout: 10 * time.Second}}
	return h
}

func (h *snapshotHosted) on(t *testing.T) {
	h.t = t
	if h.d != nil {
		h.d.t = t
	}
}

func (h *snapshotHosted) name() string { return h.label }
func (h *snapshotHosted) api() *daemon { return h.d }

// await reads the host's next reply, failing with the host's output where it ended or gave none.
func (h *snapshotHosted) await(what string) string {
	h.t.Helper()
	select {
	case reply := <-h.replies:
		if strings.HasPrefix(reply, "fail") {
			h.t.Fatalf("the host of %s failed %s: %s\n%s", h.label, what, reply, h.output.String())
		}
		return reply
	case <-h.exited:
		h.t.Fatalf("the host of %s ended before %s:\n%s", h.label, what, h.output.String())
	case <-time.After(snapshotHostCallBound):
		h.t.Fatalf("the host of %s answered nothing for %s to %s:\n%s", h.label, snapshotHostCallBound, what, h.output.String())
	}
	return ""
}

// call sends one command and reads its reply.
func (h *snapshotHosted) call(words ...string) string {
	h.t.Helper()
	if _, err := fmt.Fprintln(h.stdin, strings.Join(words, " ")); err != nil {
		h.t.Fatalf("send %v to the host of %s: %v\n%s", words, h.label, err, h.output.String())
	}
	return h.await(strings.Join(words, " "))
}

func (h *snapshotHosted) admitToPlanning(key, artifact string) { h.call("admit", key, artifact) }
func (h *snapshotHosted) hold(key string)                      { h.call("hold", key) }
func (h *snapshotHosted) release(key string)                   { h.call("release", key) }

// stop stops the hosted daemon and waits for the host to end.
func (h *snapshotHosted) stop() {
	h.t.Helper()
	h.call("stop")
	select {
	case <-h.exited:
	case <-time.After(snapshotTeardownBudget):
		h.t.Fatalf("the host of %s did not end after its daemon stopped:\n%s", h.label, h.output.String())
	}
}

// hostSnapshotDaemon is the base driver's process as the host of the daemon encoded names: it
// boots that daemon, the base commit's own, says `ready <address>`, and then makes each command of
// its standard input, a line each, replying to each: `admit <key> <artifact>`, `hold <key>`,
// `release <key>` and `stop`, the last of which stops the daemon and ends the host.
func hostSnapshotDaemon(t *testing.T, encoded string) {
	var spec snapshotDaemonSpec
	if err := json.Unmarshal([]byte(encoded), &spec); err != nil {
		t.Fatalf("decode %s: %v", snapshotHostEnv, err)
	}
	reply := func(format string, args ...any) { fmt.Printf(snapshotHostReplyMark+format+"\n", args...) }
	s := newSnapshotDaemon(t, t, spec.Project+"'s daemon", spec)
	holdPortAt(t, "127.0.0.1", spec.Port)
	s.boot()
	reply("ready %s", s.d.base)
	lines := bufio.NewScanner(os.Stdin)
	for lines.Scan() {
		words := strings.Fields(lines.Text())
		switch {
		case len(words) == 3 && words[0] == "admit":
			s.admitToPlanning(words[1], words[2])
		case len(words) == 2 && words[0] == "hold":
			s.hold(words[1])
		case len(words) == 2 && words[0] == "release":
			s.release(words[1])
		case len(words) == 1 && words[0] == "stop":
			s.stop()
			reply("ok stopped")
			return
		default:
			reply("fail no command %q", lines.Text())
			t.Fatalf("no command %q", lines.Text())
		}
		reply("ok %s %s", words[1], s.d.state().Issues[words[1]].Phase)
	}
}

// ---- the proxy and the listeners ----------------------------------------------------------------

// snapshotProxy is a TCP proxy to the run's nats-server, which every daemon's NATS connection goes
// through. Cut, it closes each connection it carries and every one it accepts, as a network that
// no longer reaches the server does; the daemon's client reconnects once it carries them again.
type snapshotProxy struct {
	listener net.Listener
	target   string
	mu       sync.Mutex
	cutOff   bool
	links    map[net.Conn]struct{}
}

func startSnapshotProxy(t *testing.T, natsURL string) *snapshotProxy {
	t.Helper()
	target := strings.TrimPrefix(natsURL, "nats://")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the NATS proxy: %v", err)
	}
	p := &snapshotProxy{listener: listener, target: target, links: map[net.Conn]struct{}{}}
	go p.serve()
	t.Cleanup(func() {
		_ = listener.Close()
		p.cut(true)
	})
	return p
}

func (p *snapshotProxy) url() string { return "nats://" + p.listener.Addr().String() }

func (p *snapshotProxy) serve() {
	for {
		client, err := p.listener.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		cut := p.cutOff
		p.mu.Unlock()
		if cut {
			_ = client.Close()
			continue
		}
		server, err := net.DialTimeout("tcp", p.target, 5*time.Second)
		if err != nil {
			_ = client.Close()
			continue
		}
		p.mu.Lock()
		p.links[client], p.links[server] = struct{}{}, struct{}{}
		p.mu.Unlock()
		pipe := func(to, from net.Conn) {
			_, _ = io.Copy(to, from)
			_ = to.Close()
			_ = from.Close()
			p.mu.Lock()
			delete(p.links, to)
			delete(p.links, from)
			p.mu.Unlock()
		}
		go pipe(server, client)
		go pipe(client, server)
	}
}

// cut makes the proxy refuse (true) or carry (false) connections, closing every one it carries
// when it refuses.
func (p *snapshotProxy) cut(refuse bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cutOff = refuse
	if !refuse {
		return
	}
	for link := range p.links {
		_ = link.Close()
	}
	clear(p.links)
}

// startSnapshotListener runs the listener binary on natsURL as machine, serving on a loopback port
// held for it (ENVOY_LISTEN_FD), its output in log, and answers its URL once /healthz answers
// healthy. Its environment is its own: nothing of this pod's Envoy or Dispatch settings reaches it.
func startSnapshotListener(t *testing.T, binary, natsURL, machine, log string) string {
	t.Helper()
	held, port := heldSocket(t)
	command := exec.Command(binary)
	command.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "ENVOY_LISTEN_FD=3", "ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=" + machine, "NATS_URLS=" + natsURL,
	}
	command.ExtraFiles = []*os.File{held}
	file := evidenceFile(t, log)
	command.Stdout, command.Stderr = file, file
	startSessionsProcess(t, "the Envoy listener "+machine, command)
	_ = held.Close()
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	sessionsAwait(t, "the Envoy listener "+machine+" to answer /healthz healthy", 90*time.Second, func() bool {
		response, err := pollClient.Get(base + "/healthz")
		if err != nil {
			return false
		}
		defer response.Body.Close()
		var health struct {
			Status string `json:"status"`
		}
		return json.NewDecoder(response.Body).Decode(&health) == nil && health.Status == "healthy"
	})
	return base
}
