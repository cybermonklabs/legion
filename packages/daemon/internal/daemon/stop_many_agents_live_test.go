//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	legionruntime "github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	manyStopStandinsVariable = "LEGION_E2E_STOP_STANDINS"
	manyStopControlVariable  = "LEGION_E2E_STOP_CONTROL"
	manyStopDropControl      = "drop-stop"
	manyStopAloneControl     = "no-stand-ins"

	manyStopLauncherArgument = "legion-stop-many-launcher"
	manyStopProgramArgument  = "legion-stop-many-program"
	manyStopLauncherVariable = "LEGION_E2E_STOP_LAUNCHER"
	manyStopProcessVariable  = "LEGION_E2E_STOP_PROCESS"

	manyStopWriteOrder = "WRITE "
	manyStopWriter     = `n=0; while [ $n -lt 18000 ]; do date +%s.%N >>"$1"; sleep 0.2; n=$((n+1)); done`

	manyStopCheckAgents = 905
	manyStopWithin      = 10 * time.Second
	manyStopTurnEvery   = 60 * time.Second
	manyStopWatch       = 45 * time.Second
	manyStopSpawners    = 16
	manyStopGrace       = 20 * time.Second
)

func init() {
	if len(os.Args) < 2 {
		return
	}
	switch os.Args[1] {
	case manyStopLauncherArgument:
		if err := manyStopRunLauncher(); err != nil {
			fmt.Fprintln(os.Stderr, "launcher:", err)
			os.Exit(1)
		}
		os.Exit(0)
	case manyStopProgramArgument:
		manyStopRunProgram()
	}
}

type manyStopLauncher struct {
	Connect, Token, Sandbox, Role, PodUID, Private, Workspace, GitHub string
}

func manyStopRunLauncher() error {
	var spec manyStopLauncher
	if err := json.Unmarshal([]byte(os.Getenv(manyStopLauncherVariable)), &spec); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	return launcher.Run(ctx, launcher.Config{Connect: spec.Connect, Token: spec.Token, Sandbox: spec.Sandbox, Role: spec.Role,
		PodUID: spec.PodUID, PrivateDir: spec.Private, Workspace: spec.Workspace, GHDir: spec.GitHub, ReapOrphans: true, StopGrace: manyStopGrace,
		Stdout: os.Stderr, Stderr: os.Stderr})
}

func manyStopRunProgram() {
	agent := &agentruntest.Agent{ConfigDir: os.Getenv("CLAUDE_CONFIG_DIR"), Play: func(turn *agentruntest.Turn) agentruntest.Outcome {
		_, file, ordered := strings.Cut(turn.Text(), manyStopWriteOrder)
		if !ordered {
			return turn.Reply("OK")
		}
		turn.Show()
		if err := exec.CommandContext(context.Background(), "/bin/sh", "-c", manyStopWriter, "sh", file).Start(); err != nil {
			fmt.Fprintln(os.Stderr, "start the writer:", err)
			os.Exit(1)
		}
		return turn.Hold()
	}}
	if err := agent.Serve(struct {
		io.Reader
		io.Writer
	}{os.Stdin, os.Stdout}); err != nil {
		fmt.Fprintln(os.Stderr, "agent program:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

type manyStopKind int

const (
	manyStopUnclaimed manyStopKind = iota
	manyStopIdle
	manyStopWorking
	manyStopLaunching
	manyStopConnected
)

var manyStopStates = map[manyStopKind]supervise.ClaimState{
	manyStopIdle:      supervise.StateIdle,
	manyStopWorking:   supervise.StateWorking,
	manyStopLaunching: supervise.StateLaunching,
	manyStopConnected: supervise.StateShimConnected,
}

func manyStopLayout(standins int) [][]manyStopKind {
	if standins == 0 {
		return nil
	}
	issues := max(1, (standins*337+451)/903)
	three := min(issues, max(0, standins-2*issues))
	launching, connected := min(5, 1+standins*5/903), min(2, 1+standins*2/903)
	if issues < launching+connected {
		launching, connected = 0, 0
	}
	bulk := standins - launching - connected
	working := standins * 257 / 903
	layout := make([][]manyStopKind, issues)
	given := 0
	for issue := range layout {
		size := 2
		if issue < three {
			size = 3
		}
		if issues == 1 {
			size = standins
		}
		last := size
		if issue < launching+connected {
			last--
		}
		for range last {
			kind := manyStopIdle
			if (given+1)*working/bulk > given*working/bulk {
				kind = manyStopWorking
			}
			layout[issue] = append(layout[issue], kind)
			given++
		}
		switch {
		case issue < launching:
			layout[issue] = append(layout[issue], manyStopLaunching)
		case issue < launching+connected:
			layout[issue] = append(layout[issue], manyStopConnected)
		}
	}
	return layout
}

type manyStopClaim struct {
	issue string
	role  claim.Role
	kind  manyStopKind
}

type manyStopRuns struct{ set atomic.Pointer[taskwayRuns] }

func (r *manyStopRuns) Ordered(ctx context.Context, token claim.Token, podUID string, generation uint64, conversation string) error {
	return r.set.Load().Ordered(ctx, token, podUID, generation, conversation)
}

func (r *manyStopRuns) TurnEnded(ctx context.Context, token claim.Token, podUID string, ended shimwire.LauncherTurnEnded) error {
	return r.set.Load().TurnEnded(ctx, token, podUID, ended)
}

func (r *manyStopRuns) AgentStateTold(token claim.Token, podUID string, connection uint64, child shimwire.LauncherChild) {
	r.set.Load().AgentStateTold(token, podUID, connection, child)
}

func (r *manyStopRuns) CallLimits() shimwire.LauncherCallLimits { return r.set.Load().CallLimits() }

func (r *manyStopRuns) ReportsLate(token claim.Token, late []shimwire.LauncherLateReport) {
	r.set.Load().ReportsLate(token, late)
}

type manyStopReal struct {
	role                                             claim.Role
	private, workspace, state, home, program, writes string
	proxy                                            net.Listener
	drop                                             bool

	mu        sync.Mutex
	starts    []time.Time
	stops     []time.Time
	processes []*exec.Cmd
	ended     []chan struct{}
}

type manyStopRig struct {
	*stepRecordsRig
	ctx   context.Context
	mark  string
	kube  *issueSandboxAPI
	runs  manyStopRuns
	rt    atomic.Pointer[sandbox.Runtime]
	at    atomic.Pointer[string]
	tools string

	stopped, stoppedPod string
	kinds               map[string]manyStopKind
	reals               map[string]*manyStopReal

	moved                                      atomic.Pointer[time.Time]
	open, lost, turns, unended, ordersToOthers atomic.Int64
	podsAfterMove                              atomic.Int64

	mu     sync.Mutex
	frames map[string]int
	pods   map[string]context.CancelFunc
	wg     sync.WaitGroup
}

func (s *manyStopRig) count(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.frames[name]++
}

func (s *manyStopRig) daemonAddress() string { return strings.TrimPrefix(*s.at.Load(), "tcp://") }

func (s *manyStopRig) podReady(pod, uid string, tokens map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if pod == s.stoppedPod && s.moved.Load() != nil {
		s.podsAfterMove.Add(1)
	}
	ctx, cancel := context.WithCancel(s.ctx)
	if former := s.pods[pod]; former != nil {
		former()
	}
	s.pods[pod] = cancel
	for slot, token := range tokens {
		if real := s.reals[slot]; pod == s.stoppedPod && real != nil {
			s.launch(ctx, real, pod, uid, slot, token)
			continue
		}
		s.wg.Add(1)
		go s.standin(ctx, pod, uid, slot, token)
	}
}

func (s *manyStopRig) podGone(pod string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cancel := s.pods[pod]; cancel != nil {
		cancel()
		delete(s.pods, pod)
	}
}

func (s *manyStopRig) launch(ctx context.Context, real *manyStopReal, pod, uid, slot, token string) {
	spec, err := json.Marshal(manyStopLauncher{Connect: "tcp://" + real.proxy.Addr().String(), Token: token, Sandbox: pod, Role: slot,
		PodUID: uid, Private: real.private, Workspace: real.workspace, GitHub: filepath.Join(real.home, "gh")})
	if err != nil {
		panic(err)
	}
	log, err := os.OpenFile(filepath.Join(real.home, "launcher.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		panic(err)
	}
	self, err := os.Executable()
	if err != nil {
		panic(err)
	}
	cmd := exec.CommandContext(context.Background(), self, manyStopLauncherArgument)
	cmd.Env = append(os.Environ(), manyStopLauncherVariable+"="+string(spec), manyStopProcessVariable+"="+s.mark+"-launcher",
		"GORACE=atexit_sleep_ms=0")
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		s.t.Errorf("start the %s launcher: %v", slot, err)
		return
	}
	ended := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		_ = log.Close()
		close(ended)
	}()
	real.mu.Lock()
	real.processes, real.ended = append(real.processes, cmd), append(real.ended, ended)
	real.mu.Unlock()
	context.AfterFunc(ctx, func() {
		if real.drop && s.ctx.Err() == nil {
			return
		}
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-ended:
		case <-time.After(manyStopGrace):
			_ = cmd.Process.Kill()
		}
	})
}

func (s *manyStopRig) serveProxy(real *manyStopReal) {
	for {
		down, err := real.proxy.Accept()
		if err != nil {
			return
		}
		go s.relay(real, down)
	}
}

func (s *manyStopRig) relay(real *manyStopReal, down net.Conn) {
	defer down.Close()
	up, err := net.Dial("tcp", s.daemonAddress())
	if err != nil {
		return
	}
	defer up.Close()
	go func() {
		_, _ = io.Copy(up, down)
		_ = up.Close()
	}()
	read, write := shimwire.NewReader(up), shimwire.NewWriter(down)
	for {
		line, err := read.ReadLine()
		if err != nil {
			return
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			s.t.Errorf("the daemon sent the %s launcher a line that does not decode: %v", real.role, err)
			return
		}
		switch order := frame.(type) {
		case shimwire.LauncherStart:
			real.mu.Lock()
			real.starts = append(real.starts, time.Now())
			real.mu.Unlock()
			if order.Agent == nil {
				s.t.Errorf("the start of the %s carries no agent order, so the launcher would not run the agent program", real.role)
				return
			}
			err = write.WriteFrame(s.rewrite(real, order))
		case shimwire.LauncherStop:
			real.mu.Lock()
			real.stops = append(real.stops, time.Now())
			real.mu.Unlock()
			if real.drop {
				continue
			}
			err = write.WriteLine(line)
		default:
			err = write.WriteLine(line)
		}
		if err != nil {
			return
		}
	}
}

func (s *manyStopRig) rewrite(real *manyStopReal, start shimwire.LauncherStart) shimwire.LauncherStart {
	order := *start.Agent
	order.Directory, order.Executable, order.SkillInstaller = real.workspace, "/bin/true", "/bin/true"
	order.Model = agentruntest.Model
	order.RoleTextFile = filepath.Join(real.private, shimwire.GenerationDir(start.Generation), filepath.Base(order.RoleTextFile))
	order.PluginDirs, order.ToolServers, order.ProviderEnvDir, order.Beside = nil, nil, "", nil
	start.Agent, start.Argv = &order, []string{real.program}
	start.Env = []string{"XDG_STATE_HOME=" + real.state, "HOME=" + real.home, "LEGION_WORKSPACE=" + real.workspace,
		"PATH=" + os.Getenv("PATH"), manyStopProcessVariable + "=" + s.mark + "-agent", "GORACE=atexit_sleep_ms=0"}
	start.GitHubCredential, start.AgentExecutable = nil, ""
	start.ResumeFile, start.ResumeSession, start.ResumeSessionID = "", "", ""
	return start
}

type manyStopSlot struct {
	mu      sync.Mutex
	write   *shimwire.Writer
	state   shimwire.LauncherState
	turn    uint64
	ticking bool
	pending map[string]uint64
}

func (sl *manyStopSlot) send(frame shimwire.Frame) {
	sl.mu.Lock()
	write := sl.write
	sl.mu.Unlock()
	_ = write.WriteFrame(frame)
}

func (sl *manyStopSlot) told() shimwire.LauncherState {
	sl.mu.Lock()
	defer sl.mu.Unlock()
	state := sl.state
	if state.Child != nil {
		child := *state.Child
		if child.Agent != nil {
			agent := *child.Agent
			child.Agent = &agent
		}
		state.Child = &child
	}
	return state
}

func (sl *manyStopSlot) openTurn(open bool) {
	sl.mu.Lock()
	defer sl.mu.Unlock()
	if sl.state.Child == nil || sl.state.Child.Agent == nil {
		return
	}
	sl.state.Child.Agent.Turn = ""
	if open {
		sl.turn++
		sl.state.Child.Agent.Turn = "turn-" + strconv.FormatUint(sl.turn, 10)
	}
}

func (sl *manyStopSlot) endTurn() {
	sl.mu.Lock()
	child := sl.state.Child
	if child == nil || child.Agent == nil || child.Agent.Turn == "" {
		sl.mu.Unlock()
		return
	}
	id := child.Agent.Conversation + "-" + child.Agent.Turn + "-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	sl.pending[id] = sl.turn
	ended := shimwire.LauncherTurnEnded{ID: id, Generation: child.Generation, Session: child.Agent.Session,
		End: shimwire.LauncherTurnEnd{Turn: child.Agent.Turn, Number: sl.turn, Reason: launcherwire.EndReasonCompleted,
			At: time.Now().UTC(), Model: agentruntest.Model}}
	write := sl.write
	sl.mu.Unlock()
	_ = write.WriteFrame(ended)
}

func (s *manyStopRig) standin(ctx context.Context, pod, uid, slot, token string) {
	defer s.wg.Done()
	sl := &manyStopSlot{pending: map[string]uint64{}}
	for ctx.Err() == nil {
		if s.serve(ctx, sl, pod, uid, slot, token) && ctx.Err() == nil {
			s.lost.Add(1)
		}
		select {
		case <-ctx.Done():
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (s *manyStopRig) serve(ctx context.Context, sl *manyStopSlot, pod, uid, slot, token string) (accepted bool) {
	conn, err := net.Dial("tcp", s.daemonAddress())
	if err != nil {
		return false
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()
	write, read := shimwire.NewWriter(conn), shimwire.NewReader(conn)
	next := func() (shimwire.Frame, error) {
		line, err := read.ReadLine()
		if err != nil {
			return nil, err
		}
		return shimwire.Decode(line)
	}
	if write.WriteFrame(shimwire.LauncherHello{Token: token, Sandbox: pod, Role: slot, PodUID: uid, LauncherID: pod + "-" + slot + "-" + uid,
		CredentialWait: true, ResumesBySession: true, ReadsWorkspace: true, ActsAfterGiveUp: true, NestedFiles: true, TaskWorktrees: true,
		SendsReports: true, DispatchTaskStart: true, AgentPrograms: []string{shimwire.AgentProgramClaudeCode}}) != nil {
		return false
	}
	frame, err := next()
	if _, ok := frame.(shimwire.LauncherHelloAck); err != nil || !ok {
		return false
	}
	s.open.Add(1)
	defer s.open.Add(-1)
	sl.mu.Lock()
	sl.write = write
	sl.mu.Unlock()
	sl.send(sl.told())
	kind := s.kinds[pod+"/"+slot]
	for {
		frame, err := next()
		if err != nil {
			return true
		}
		switch order := frame.(type) {
		case shimwire.LauncherStart:
			s.count("start")
			if s.moved.Load() != nil {
				s.ordersToOthers.Add(1)
			}
			sl.send(shimwire.LauncherStartResult{ID: order.ID, OK: true, RunningGeneration: order.Generation})
			s.started(ctx, sl, kind, pod+"-"+slot, order.Generation)
		case shimwire.LauncherTurnEndedAnswer:
			sl.mu.Lock()
			delete(sl.pending, order.ID)
			sl.mu.Unlock()
			if order.Error != "" {
				s.unended.Add(1)
				s.count("turn end refused: " + order.Error)
				continue
			}
			s.turns.Add(1)
			sl.openTurn(false)
			sl.send(sl.told())
			if kind == manyStopWorking {
				sl.openTurn(true)
				sl.send(sl.told())
			}
		case shimwire.LauncherStop:
			s.count("stop")
			s.ordersToOthers.Add(1)
			sl.send(shimwire.LauncherStopResult{ID: order.ID, OK: true, ScopeEnded: order.ProveScope})
		case shimwire.LauncherRefreshGitHub:
			s.count("refresh github")
			sl.send(shimwire.LauncherRefreshGitHubResult{ID: order.ID, OK: true})
		case shimwire.LauncherLeakCheck:
			s.count("leak check")
			sl.send(shimwire.LauncherLeakCheckResult{ID: order.ID, Index: order.Index, OK: true, Installed: true})
		default:
			s.count(fmt.Sprintf("unanswered %T", order))
		}
	}
}

func (s *manyStopRig) started(ctx context.Context, sl *manyStopSlot, kind manyStopKind, conversation string, generation uint64) {
	if kind == manyStopLaunching || kind == manyStopUnclaimed {
		return
	}
	sl.mu.Lock()
	sl.state.Child = &shimwire.LauncherChild{Generation: generation, PID: 100}
	if kind != manyStopConnected {
		sl.state.Child.Agent = &shimwire.LauncherAgent{Session: conversation, Conversation: conversation}
	}
	tick := kind == manyStopWorking && !sl.ticking
	sl.ticking = sl.ticking || tick
	sl.mu.Unlock()
	if kind == manyStopConnected {
		sl.send(sl.told())
		return
	}
	sl.openTurn(true)
	sl.send(sl.told())
	if kind == manyStopIdle {
		sl.endTurn()
		return
	}
	if !tick {
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		wait := time.Duration(1 + time.Now().UnixNano()%int64(manyStopTurnEvery))
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
				wait = manyStopTurnEvery
				sl.endTurn()
			}
		}
	}()
}

func (s *manyStopRig) newRuntime(ctx context.Context, listener *stream.Listener, address string, _ appauth.Source, roleApps appauth.RoleApps,
	_ func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, _ func() []ghrepo.Repository,
	held func() bool,
) (legionruntime.Runtime, error) {
	s.at.Store(&address)
	k := *s.cfg.Runtime.Kubernetes
	opts, err := rigSandboxOptions(s.cfg, k, s.project, lookup(nil), slog.New(slog.NewJSONHandler(s.logs, nil)))
	if err != nil {
		return nil, fmt.Errorf("sandboxOptions: %w", err)
	}
	opts.Conns, opts.StreamURL, opts.Store, opts.RoleApps, opts.ProjectReleaseHolds = listener, address, st, roleApps, held
	opts.LaunchersClosed, opts.AgentRuns = listener.Closed(), &s.runs
	opts.Tokens = idleRigTokens{}
	opts.GitHubBundles = appauth.GitHubBundles(idleRigBundleTokens{}, func(repo ghrepo.Repository) bool { return strings.EqualFold(repo.String(), liveRepo) },
		ghrepo.Renames{}, nil, nil, opts.RoleApps, opts.Log)
	owner := strings.Split(liveRepo, "/")[0]
	opts.ControllerCredential = func(context.Context, string) (ghconfig.Bundle, error) {
		rendered := ghconfig.Render("ghs_stop_many", string(appauth.Review), time.Now().Add(time.Hour))
		return ghconfig.Bundle{Default: owner, Dirs: map[string]ghconfig.Rendered{owner: rendered}}, nil
	}
	opts.GitHubDirs = func(ghrepo.Repository, []appauth.AppRole) []string { return []string{owner} }
	opts.CacheRepositories = func() []ghrepo.Repository { return nil }
	opts.Tools.Legion = s.tools
	opts.Agent = []string{s.tools}
	opts.DaemonURL, opts.EnvoyURL = s.cfg.DaemonURL, s.cfg.EnvoyURL
	restConfig, err := kubeClient(k)
	if err != nil {
		return nil, err
	}
	restConfig.ContentType, restConfig.AcceptContentTypes = "application/json", "application/json"
	rt, err := sandbox.New(ctx, restConfig, opts)
	if err != nil {
		return nil, fmt.Errorf("sandbox.New: %w", err)
	}
	listener.SetLauncherResolver(rt.LauncherResolver())
	s.rt.Store(rt)
	return rt, nil
}

func (s *manyStopRig) seed(title string) (key string) {
	t := s.t
	t.Helper()
	var made createdIssue
	s.person(http.MethodPost, "/api/v1/issues", map[string]any{"project": s.cfg.Project, "title": title, "spec": "The case's issue.\n", "force": true},
		http.StatusCreated, &made)
	s.person(http.MethodPatch, "/api/v1/issues/"+made.Key, map[string]any{"status": "in_progress", "labels": []string{"legion"}},
		http.StatusOK, &made)
	ctx := context.Background()
	if err := store.Transact(ctx, s.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return recordtest.WriteIssue(ctx, tx, s.records, record.Issue{
			Key: made.Key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: made.Key, Project: s.cfg.Project,
			Title: title, Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
			Rank: made.Rank, LastDispatchSeq: made.LastSeq, HandedOver: true,
		})
	}); err != nil {
		t.Fatalf("seed %s: %v", made.Key, err)
	}
	if _, err := s.st.OpenTreeLifecycle(ctx, s.project, made.Key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", made.Key, err)
	}
	return made.Key
}

func (s *manyStopRig) token(issue string, role claim.Role) claim.Token {
	token, err := claim.NewToken(s.project, issue, role)
	if err != nil {
		s.t.Fatal(err)
	}
	return token
}

func (s *manyStopRig) spawn(claims []manyStopClaim) {
	t := s.t
	t.Helper()
	jobs, errs := make(chan manyStopClaim), make(chan error, len(claims))
	var wg sync.WaitGroup
	for range manyStopSpawners {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for c := range jobs {
				errs <- s.spawnOne(c)
			}
		}()
	}
	for _, c := range claims {
		jobs <- c
	}
	close(jobs)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}

func (s *manyStopRig) spawnOne(c manyStopClaim) error {
	body, err := json.Marshal(api.SpawnRequest{Tree: c.issue, Issue: c.issue, Role: c.role})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Minute)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.d.base+"/legion/v1/operator/claims", bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+testOperatorToken)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return fmt.Errorf("spawn the %s of %s: %w", c.role, c.issue, err)
	}
	defer response.Body.Close()
	said, _ := io.ReadAll(response.Body)
	if response.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("spawn the %s of %s = %d %s", c.role, c.issue, response.StatusCode, said)
	}
	return nil
}

type manyStopCount struct {
	byState         map[supervise.ClaimState]int
	byRole          map[claim.Role]int
	live, connected int
	others          map[claim.Token]string
}

func (s *manyStopRig) census() manyStopCount {
	rt := s.rt.Load()
	c := manyStopCount{byState: map[supervise.ClaimState]int{}, byRole: map[claim.Role]int{}, others: map[claim.Token]string{}}
	for _, held := range s.d.claims() {
		if word := api.ClaimWord(held.State); word != api.ClaimStarting && word != api.ClaimRunning {
			continue
		}
		c.live++
		c.byRole[held.Role]++
		if held.Locator == nil || held.Locator.Sandbox == nil {
			continue
		}
		_, connected := rt.PodLacksProgram(held.Token, "a-program-no-launcher-runs")
		if connected {
			c.connected++
		}
		sequence, _ := rt.AgentConnection(held.Token, held.Locator.Sandbox.PodUID, held.Generation)
		if held.Issue != s.stopped {
			c.others[held.Token] = fmt.Sprintf("generation %d session %q pod %s connected %t connection %d",
				held.Generation, held.Session, held.Locator.Sandbox.PodUID, connected, sequence)
		}
	}
	stored, err := s.st.LiveClaims(s.t.Context(), s.project)
	if err != nil {
		s.t.Fatal(err)
	}
	for _, held := range stored {
		c.byState[held.State]++
	}
	return c
}

func manyStopProcesses(mark string) map[int]string {
	found := map[int]string{}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		panic(err)
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		environ, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "environ"))
		if err != nil || !bytes.Contains(append([]byte{0}, environ...), []byte("\x00"+manyStopProcessVariable+"="+mark+"\x00")) {
			continue
		}
		line, _ := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		found[pid] = strings.TrimSpace(string(bytes.ReplaceAll(line, []byte{0}, []byte(" "))))
	}
	return found
}

func manyStopWrites(path string) []time.Time {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var writes []time.Time
	for line := range strings.Lines(string(data)) {
		whole, complete := strings.CutSuffix(line, "\n")
		seconds, nanos, dotted := strings.Cut(whole, ".")
		s, errS := strconv.ParseInt(seconds, 10, 64)
		n, errN := strconv.ParseInt(nanos, 10, 64)
		if complete && dotted && errS == nil && errN == nil {
			writes = append(writes, time.Unix(s, n))
		}
	}
	return writes
}

func (s *manyStopRig) launcherLogs() {
	for role, real := range s.reals {
		log, _ := os.ReadFile(filepath.Join(real.home, "launcher.log"))
		s.t.Logf("the %s launcher's log:\n%s", role, log)
	}
}

func (s *manyStopRig) await(what string, within time.Duration, done func() bool) {
	t := s.t
	t.Helper()
	began := time.Now()
	for !done() {
		if time.Since(began) > within {
			t.Fatalf("waited %s for %s; the daemon holds %+v", within, what, s.census().byState)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (s *manyStopRig) prompt(real *manyStopReal, generation uint64, conversation, text string) {
	t := s.t
	t.Helper()
	socket := filepath.Join(real.private, shimwire.GenerationDir(generation), "agent.sock")
	var conn net.Conn
	s.await("the agent's socket "+socket, time.Minute, func() bool {
		dialed, err := net.Dial("unix", socket)
		conn = dialed
		return err == nil
	})
	t.Cleanup(func() { _ = conn.Close() })
	line, err := launcherwire.TurnRequest{ID: "order-" + string(real.role), Conversation: conversation, Message: "message-" + string(real.role),
		Blocks: []acp.ContentBlock{acp.TextBlock(text)}}.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
}

func newManyStopRig(t *testing.T, standins int, drop bool) (*manyStopRig, []manyStopClaim, []manyStopClaim) {
	t.Helper()
	proof := newLiveProofOn(t, testnats.URL(t))
	dispatch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: proof.cfg.NatsURLs[0], env: createsStaged})
	proof.cfg.Project = "SM" + randomSuffix(t)[:6]
	proof.cfg.Projects = map[string]config.Project{proof.cfg.Project: {}}
	proof.cfg.AdmissionCap = 400
	var err error
	if proof.project, err = claim.ProjectToken(proof.cfg.Project); err != nil {
		t.Fatal(err)
	}
	github := newStepRecordsGitHub(t)
	ctx, cancel := context.WithCancel(context.Background())
	s := &manyStopRig{
		stepRecordsRig: &stepRecordsRig{liveProof: proof, dispatch: dispatch, github: github, logs: &syncBuffer{}},
		ctx:            ctx, mark: "stop-" + randomSuffix(t), kinds: map[string]manyStopKind{}, reals: map[string]*manyStopReal{},
		frames: map[string]int{}, pods: map[string]context.CancelFunc{},
	}
	t.Cleanup(func() {
		cancel()
		if t.Failed() {
			s.launcherLogs()
		}
		for _, real := range s.reals {
			_ = real.proxy.Close()
			for i, process := range real.processes {
				_ = process.Process.Kill()
				<-real.ended[i]
			}
		}
		for pid := range manyStopProcesses(s.mark + "-agent") {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		s.wg.Wait()
	})
	if err := os.WriteFile(s.cfg.DispatchTokenFile, []byte(dispatch.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.cfg.DispatchURL = dispatch.base
	s.person(http.MethodPost, "/api/v2/projects", map[string]string{"key": s.cfg.Project, "name": "Stop with many agents"}, http.StatusCreated, nil)
	s.person(http.MethodPatch, "/api/v2/projects/"+s.cfg.Project, map[string]any{"default_repository": liveRepo}, http.StatusOK, nil)

	streamSocket, streamPort := heldSocket(t)
	s.cfg.WorkerStreamPort = streamPort
	s.cfg.Linger, s.cfg.WorkerStopTimeout = idleRigLinger, manyStopGrace
	s.cfg.ACPRoles = claim.RolesByCommand
	s.cfg.WorkerBackends = map[claim.Role]legionruntime.Backend{}
	for _, role := range claim.RolesByCommand {
		s.cfg.WorkerBackends[role] = legionruntime.BackendClaude
	}
	s.kube = newIssueSandboxAPI()
	s.kube.onPodReady, s.kube.onPodGone = s.podReady, s.podGone
	kubeconfig := writeKubeconfig(t, s.kube.serve(t), "test")
	s.cfg.Runtime = config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{
		Namespace: sandboxNamespace, Image: idleRigImage, StorageClass: "standard", IssueVolume: "1Gi", Kubeconfig: kubeconfig,
		Resources: config.DefaultResources(), RepositoryCache: config.DefaultRepositoryCache(),
		SessionStore: ompsessions.Store{Kind: ompsessions.StoreCloudSQLIAM, Database: ompsessions.Database{
			Instance: "legion-test:us-central1:sessions", Name: idleRigDatabase(t, s.st.Pool()), User: idleRigUser(t, s.st.Pool())}},
	}}
	s.tools = filepath.Join(testtmp.Dir(t, "legion"), "legion")
	if err := execfile.Write(s.tools, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	var bulk, stuck []manyStopClaim
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RolePlanner}
	for place, kinds := range manyStopLayout(standins) {
		issue := s.seed(fmt.Sprintf("Stand-in issue %d", place))
		for i, kind := range kinds {
			c := manyStopClaim{issue: issue, role: roles[i], kind: kind}
			s.kinds[sandbox.SandboxName(s.token(issue, c.role))+"/"+string(c.role)] = kind
			if kind == manyStopLaunching || kind == manyStopConnected {
				stuck = append(stuck, c)
			} else {
				bulk = append(bulk, c)
			}
		}
		if place%50 == 49 {
			t.Logf("seeded %d stand-in issues", place+1)
		}
	}
	s.stopped = s.seed("The issue that the person stops")
	s.stoppedPod = sandbox.SandboxName(s.token(s.stopped, claim.RoleImplementer))

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		own := testtmp.Dir(t, filepath.Join("p", shimwire.GenerationDir(999), "agent.sock"))
		real := &manyStopReal{role: role, private: filepath.Join(own, "p"), workspace: filepath.Join(own, "w"), state: filepath.Join(own, "s"),
			home: filepath.Join(own, "h"), program: filepath.Join(own, "program"), writes: filepath.Join(own, "turn-writes")}
		script := "#!/bin/sh\n"
		if role == claim.RoleTester {
			real.writes = filepath.Join(own, "job-writes")
			real.drop = drop
			script += "setsid /bin/sh -c " + shellQuote(`trap "" HUP TERM; `+manyStopWriter) + " sh " + shellQuote(real.writes) +
				" </dev/null >/dev/null 2>&1 &\n"
		}
		script += "exec " + shellQuote(self) + " " + manyStopProgramArgument + "\n"
		for _, dir := range []string{real.private, real.workspace, real.state, filepath.Join(real.home, "gh")} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := execfile.Write(real.program, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		if real.proxy, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			t.Fatal(err)
		}
		s.reals[string(role)] = real
		go s.serveProxy(real)
	}

	s.kube.run(t)
	o := fakeRuntime(nil, &built{})
	o.runtime = s.newRuntime
	o.clock = supervise.RealClock{}
	o.streamListen = heldSocketListen(streamSocket, streamPort)
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = github.url
	o.bootAgentRuns = func(runs *taskwayRuns) { s.runs.set.Store(runs) }
	s.d = startDaemonLogging(t, s.cfg, o, quietLogger())
	return s, bulk, stuck
}

func manyStopCase(t *testing.T, standins, want int, drop bool) {
	t.Helper()
	began := time.Now()
	s, bulk, stuck := newManyStopRig(t, standins, drop)
	t.Logf("seeded and booted in %s", time.Since(began).Round(time.Second))

	spawning := time.Now()
	s.spawn(bulk)
	t.Logf("spawned %d stand-in claims in %s", len(bulk), time.Since(spawning).Round(time.Second))
	implementer, tester := s.reals[string(claim.RoleImplementer)], s.reals[string(claim.RoleTester)]
	s.spawn([]manyStopClaim{{issue: s.stopped, role: claim.RoleImplementer}, {issue: s.stopped, role: claim.RoleTester}})
	runs := map[claim.Role]api.OperatorClaim{}
	s.await("both real agents to be ready", 2*time.Minute, func() bool {
		for _, held := range s.d.claims() {
			if held.Issue == s.stopped && held.State == string(api.ClaimRunning) && held.Session != "" {
				runs[held.Role] = held
			}
		}
		return len(runs) == 2
	})
	s.prompt(implementer, runs[claim.RoleImplementer].Generation, runs[claim.RoleImplementer].Session, manyStopWriteOrder+implementer.writes)
	s.prompt(tester, runs[claim.RoleTester].Generation, runs[claim.RoleTester].Session, "say OK")
	s.await("both files to grow", time.Minute, func() bool {
		return len(manyStopWrites(implementer.writes)) > 3 && len(manyStopWrites(tester.writes)) > 3
	})
	s.spawn(stuck)

	asked := map[supervise.ClaimState]int{supervise.StateWorking: 1, supervise.StateIdle: 1}
	for _, c := range slices.Concat(bulk, stuck) {
		asked[manyStopStates[c.kind]]++
	}
	var census manyStopCount
	settling := time.Now()
	for {
		census = s.census()
		if (census.live == want && census.connected == want && maps.Equal(census.byState, asked)) || time.Since(settling) > time.Minute {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Logf("before the move, as the daemon reads it: %d live claims, %d with their launcher's connection open",
		census.live, census.connected)
	t.Logf("claims by state: %v; by role: %v", census.byState, census.byRole)
	t.Logf("launcher connections open: %d of stand-in containers (every slot of every pod) and 2 of the real launchers", s.open.Load())
	t.Logf("turn ends the daemon took from stand-ins: %d (refused: %d); one turn per working stand-in each %s",
		s.turns.Load(), s.unended.Load(), manyStopTurnEvery)
	s.mu.Lock()
	t.Logf("frames the stand-ins got: %v", s.frames)
	s.mu.Unlock()
	if census.live != want || census.connected != want {
		t.Fatalf("UNKNOWN: the daemon holds %d live claims and %d open launcher connections of them, not %d, so the stop was not judged",
			census.live, census.connected, want)
	}
	if !maps.Equal(census.byState, asked) {
		t.Fatalf("UNKNOWN: the daemon's claims by state are %v, not %v, so the stop was not judged", census.byState, asked)
	}
	for _, real := range []*manyStopReal{implementer, tester} {
		before := len(manyStopWrites(real.writes))
		time.Sleep(time.Second)
		if len(manyStopWrites(real.writes)) == before {
			t.Fatalf("UNKNOWN: %s did not grow in the second before the move, so it cannot show a stop", filepath.Base(real.writes))
		}
	}
	running := manyStopProcesses(s.mark + "-agent")
	for _, real := range []*manyStopReal{implementer, tester} {
		if !slices.ContainsFunc(slices.Collect(maps.Values(running)), func(command string) bool {
			return strings.Contains(command, manyStopWriter) && strings.Contains(command, real.writes)
		}) {
			t.Fatalf("UNKNOWN: the scan of /proc does not find the writer of %s, so it cannot show that the process ended: %v", filepath.Base(real.writes), running)
		}
	}
	t.Logf("processes of the issue's two agents before the move: %d", len(running))
	lostBefore := s.lost.Load()

	moved := time.Now()
	s.moved.Store(&moved)
	s.person(http.MethodPatch, "/api/v1/issues/"+s.stopped, map[string]any{"status": "backlog"}, http.StatusOK, nil)
	answered := time.Since(moved)
	var gone time.Time
	for time.Since(moved) < manyStopWatch {
		if gone.IsZero() && len(manyStopProcesses(s.mark+"-agent")) == 0 {
			gone = time.Now()
		}
		if !gone.IsZero() && time.Since(moved) > manyStopWithin+5*time.Second {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	since := func(at time.Time) string {
		if at.IsZero() {
			return "never"
		}
		return fmt.Sprintf("%.2fs", at.Sub(moved).Seconds())
	}
	t.Logf("the person's PATCH was sent at %s and answered after %.2fs", moved.UTC().Format(time.RFC3339Nano), answered.Seconds())
	result := []string{}
	for _, real := range []*manyStopReal{implementer, tester} {
		name := filepath.Base(real.writes)
		writes := manyStopWrites(real.writes)
		last := writes[len(writes)-1]
		real.mu.Lock()
		var stop, restart time.Time
		for _, at := range real.stops {
			if at.After(moved) {
				stop = at
				break
			}
		}
		for _, at := range real.starts {
			if at.After(moved) {
				restart = at
			}
		}
		real.mu.Unlock()
		time.Sleep(time.Second)
		growing := len(manyStopWrites(real.writes)) > len(writes)
		result = append(result, fmt.Sprintf("%s: stop order %s, last line %s", name, since(stop), since(last)))
		if last.Sub(moved) > manyStopWithin {
			t.Errorf("%s grew after the move: its last line so far came %s after it, over %s (still growing: %t)",
				name, since(last), manyStopWithin, growing)
		}
		if stop.IsZero() {
			t.Errorf("the daemon sent the %s launcher no stop order within %s of the move", real.role, manyStopWatch)
		}
		if !restart.IsZero() {
			t.Errorf("the daemon sent the %s launcher a start %s after the move", real.role, since(restart))
		}
	}
	left := manyStopProcesses(s.mark + "-agent")
	if gone.IsZero() || len(left) != 0 {
		t.Errorf("processes of the stopped issue are left: %v", left)
	}

	time.Sleep(15 * time.Second)
	after := s.census()
	for token, held := range census.others {
		if after.others[token] != held {
			t.Errorf("the claim %s of another issue changed: before the move %q, after it %q", token, held, after.others[token])
		}
	}
	if len(census.others) != want-2 || len(after.others) != want-2 {
		t.Errorf("claims of other issues with a connection to compare: %d before the move and %d after, want %d", len(census.others), len(after.others), want-2)
	}
	if lost, ordered := s.lost.Load()-lostBefore, s.ordersToOthers.Load(); lost != 0 || ordered != 0 {
		t.Errorf("after the move %d stand-in connections closed and the stand-ins got %d starts or stops", lost, ordered)
	}
	if pods := s.podsAfterMove.Load(); pods != 0 {
		t.Errorf("the daemon had %d pods made for the stopped issue after the move", pods)
	}
	for _, held := range s.d.claims() {
		if held.Issue == s.stopped {
			t.Logf("after the move the %s claim of the stopped issue is %s, generation %d", held.Role, held.State, held.Generation)
			if word := api.ClaimWord(held.State); !drop && (word == api.ClaimStarting || word == api.ClaimRunning) {
				t.Errorf("the %s claim of the stopped issue is still %s", held.Role, held.State)
			}
		}
	}
	slices.Sort(result)
	t.Logf("RESULT agents=%d live=%d connected=%d byState=%v; from the move: %s; processes gone %s",
		want, census.live, census.connected, census.byState, strings.Join(result, "; "), since(gone))
	t.Logf("the daemon's lines about %s from the move on:\n%s", s.stopped, manyStopLog(s.d.logs.String(), s.stopped, moved, 60))
}

func manyStopLog(logged, issue string, from time.Time, most int) string {
	var lines []string
	for line := range strings.Lines(logged) {
		var entry struct{ Time time.Time }
		if !strings.Contains(strings.ToLower(line), strings.ToLower(issue)) || json.Unmarshal([]byte(line), &entry) != nil ||
			entry.Time.Before(from) {
			continue
		}
		lines = append(lines, fmt.Sprintf("+%.2fs %.500s", entry.Time.Sub(from).Seconds(), strings.TrimSpace(line)))
		if len(lines) == most {
			break
		}
	}
	return strings.Join(lines, "\n")
}

//nolint:paralleltest // it times one daemon's stop, so nothing else of this process runs beside it.
func TestAPersonsStopEndsTwoAgentsOfADaemonThatHoldsManyLive(t *testing.T) {
	set := os.Getenv(manyStopStandinsVariable)
	if set == "" {
		t.Skipf("%s is unset; scripts/e2e/stop-with-many-agents.sh runs this case and sets it", manyStopStandinsVariable)
	}
	standins, err := strconv.Atoi(set)
	if err != nil {
		t.Fatalf("%s=%q: %v", manyStopStandinsVariable, set, err)
	}
	switch control := os.Getenv(manyStopControlVariable); control {
	case "":
		t.Run("the two agents alone", func(t *testing.T) { manyStopCase(t, 0, 2, false) })
		t.Run("beside the stand-ins", func(t *testing.T) { manyStopCase(t, standins, standins+2, false) })
	case manyStopDropControl:
		t.Run("one launcher does not get the stop", func(t *testing.T) { manyStopCase(t, standins, standins+2, true) })
	case manyStopAloneControl:
		t.Run("no stand-ins where the check counts many", func(t *testing.T) { manyStopCase(t, 0, manyStopCheckAgents, false) })
	default:
		t.Fatalf("%s=%q: it is empty, %s or %s", manyStopControlVariable, control, manyStopDropControl, manyStopAloneControl)
	}
}
