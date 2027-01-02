package shim

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/redial"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream/transport"
	"github.com/sjawhar/legion/daemon/internal/subreaper"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	backlogLimit  = 1000
	reconnectBase = 200 * time.Millisecond
	reconnectCap  = 5 * time.Second
	// DefaultGrace is how long the wrapped process has between its SIGTERM and its SIGKILL. Oh My Pi
	// ends on SIGTERM within its cleanup pass of 10 s, which waits up to 7 s for its queued session
	// writes and then names what it could not store; the 2 s beyond let it end by itself in a loaded pod.
	DefaultGrace     = 12 * time.Second
	DefaultStopGrace = 20 * time.Second
	DrainTimeout     = time.Second
	MinWarmUpDrain   = 3 * time.Second
	MinStopGrace     = DefaultGrace + DrainTimeout + MinWarmUpDrain
)

func warmUpDrain(stopGrace, grace time.Duration) time.Duration {
	return max(stopGrace-grace-DrainTimeout, programbound.Of(&warmUpDrainFloor))
}

var warmUpDrainFloor = MinWarmUpDrain

func init() {
	programbound.Register(&warmUpDrainFloor)
}

type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
	WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

func (realClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

func (realClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, d)
}

type Config struct {
	Network, Address  string
	StreamCAFile      string
	BootToken         string
	SessionEvidenceID string
	ResumedSession    string
	Argv              []string
	Env               []string
	ProviderEnv       []string
	AgentSecrets      *AgentSecrets
	WarmCodegraph     func(ctx context.Context, start procgroup.Starter, dir string, launched time.Time)
	ReapOrphans       bool
	TaskScope         bool
	FreezeWriters     bool
	LeakCheckDir      string
	Log               io.Writer
	Grace             time.Duration
	StopGrace         time.Duration
	Clock             Clock
	// Launch is a reporting generation's bound slot, or nil. The shim's one spawn consumes its
	// endpoint; Run closes an endpoint that no spawn consumed.
	Launch *Launch
}

func Run(ctx context.Context, cfg Config) (int, error) {
	defer cfg.Launch.close()
	dial, err := transport.NewDial(cfg.Network, cfg.StreamCAFile)
	if err != nil {
		return 1, err
	}
	s := &shim{cfg: cfg, dial: dial, clock: cfg.Clock, grace: cfg.Grace, stopGrace: cfg.StopGrace, childExited: make(chan struct{}), started: time.Now(), children: subreaper.NewGuard()}
	s.totals.unavailable = shimwire.EnvValue(cfg.Env, runtime.CodexThreadFileVariable) != ""
	if s.clock == nil {
		s.clock = realClock{}
	}
	if s.grace == 0 {
		s.grace = DefaultGrace
	}
	if s.stopGrace == 0 {
		s.stopGrace = DefaultStopGrace
	}
	out := cfg.Log
	if out == nil {
		out = io.Discard
	}
	s.log = log.New(out, "", 0)
	s.out.log = s.log
	if cfg.ReapOrphans || cfg.TaskScope || cfg.FreezeWriters {
		stopReaping, err := s.children.Serve(func(format string, args ...any) { s.log.Printf("[worker-shim] "+format, args...) })
		if err != nil {
			return 1, err
		}
		defer stopReaping()
		s.log.Print("[worker-shim] this shim is the child subreaper of everything it starts, and reaps their orphans")
	}
	s.loop, s.stop = context.WithCancel(context.Background())
	s.warm, s.stopWarm = context.WithCancel(s.loop)
	if cfg.SessionEvidenceID != "" {
		s.evidenceContext, s.cancelEvidence = context.WithCancel(s.loop)
		defer s.cancelEvidence()
	}
	s.commands, s.cancelCommands = context.WithCancel(ctx)
	context.AfterFunc(s.loop, s.endCommands)
	defer s.drainWarmUp()
	defer func() {
		if s.child == nil {
			s.closeEvidence()
		}
	}()
	defer s.renewers.Wait()
	defer s.drainCommands()
	defer s.stop()
	go s.watch(ctx)
	return s.run()
}

type shim struct {
	cfg             Config
	dial            transport.Dial
	clock           Clock
	grace           time.Duration
	stopGrace       time.Duration
	log             *log.Logger
	dedupe          shimwire.Dedupe
	out             outbox
	totals          totals
	evidence        *ompsessions.Evidence
	evidenceErr     error
	evidenceContext context.Context
	cancelEvidence  context.CancelFunc
	stateSizeLogged sync.Once

	order    sync.Mutex
	turnEnds uint64

	children        *subreaper.Guard
	freezeOnce      sync.Once
	freezeErr       error
	recordScopeEnds atomic.Bool
	scopeExit       atomic.Pointer[scopeExit]

	loop     context.Context
	stop     context.CancelFunc
	warm     context.Context
	stopWarm context.CancelFunc
	started  time.Time

	commands         context.Context
	cancelCommands   context.CancelFunc
	commandsEnded    atomic.Int64
	commandRuns      sync.WaitGroup
	commandsInFlight atomic.Int64

	mu          sync.Mutex
	child       *exec.Cmd
	stdin       *shimwire.Writer
	exiting     bool
	terminating bool
	childExited chan struct{}
	thumbprint  string
	enrollment  string
	endRenewal  context.CancelFunc

	renewers sync.WaitGroup

	warmed      sync.Once
	warmUps     sync.WaitGroup
	warmMu      sync.Mutex
	warmStarted bool
	warmsOver   bool

	failed redial.Log

	once sync.Once
	code int
	err  error
}

type scopeExit struct {
	code int
	err  error
}

func (s *shim) run() (int, error) {
	failures := 0
	for s.loop.Err() == nil {
		acked, err := s.connect()
		if s.loop.Err() != nil {
			break
		}
		if acked {
			failures = 0
			s.failed.Failed(s.clock.Now(), err)
			s.log.Printf("[worker-shim] daemon stream %s closed (%v); reconnecting", s.cfg.Address, err)
			continue
		}
		delay := min(reconnectBase<<min(failures, 5), reconnectCap)
		failures++
		switch s.failed.Failed(s.clock.Now(), err) {
		case redial.Failure:
			s.log.Printf("[worker-shim] daemon stream %s unavailable (%v); retrying in %dms", s.cfg.Address, err, delay.Milliseconds())
		case redial.Still:
			s.log.Printf("[worker-shim] daemon stream %s still unavailable (%v), %d failures since %s; retrying in %dms",
				s.cfg.Address, err, s.failed.Failures(), s.failed.Since().UTC().Format(time.RFC3339), delay.Milliseconds())
		}
		select {
		case <-s.clock.After(delay):
		case <-s.loop.Done():
		}
	}
	return s.code, s.err
}

func (s *shim) connect() (acked bool, err error) {
	identity, err := s.identity()
	if err != nil {
		s.finish(1, err)
		return false, err
	}
	// arch: sends id=agent-daemon-worker in="Agents (their plugins and worker shim)" to="Legion daemon" via="Unix socket, TCP or secure WebSocket" crosses="Worker registration, launch and stop commands, agent input and output, and process status" direction="two-way"
	conn, err := s.dial(s.loop, s.cfg.Address)
	if err != nil {
		return false, err
	}
	defer conn.Close()
	defer context.AfterFunc(s.loop, func() { _ = conn.Close() })()

	w := shimwire.NewWriter(conn)
	if err := w.WriteFrame(shimwire.Hello2{BootToken: s.cfg.BootToken, AgentSecrets: identity, ModelTotals: !s.totals.unavailable, TurnEnds: true}); err != nil {
		return false, fmt.Errorf("send hello: %w", err)
	}
	r := shimwire.NewReader(conn)
	var ack shimwire.HelloAck
readAck:
	for {
		line, err := r.ReadLine()
		if err != nil {
			return false, fmt.Errorf("stream closed before hello_ack: %w", err)
		}
		switch frame, err := shimwire.Decode(line); {
		case err != nil:
		case frame.FrameType() == shimwire.TypeHelloAck:
			ack = frame.(shimwire.HelloAck)
			if ack.RecordTaskScopeEnd {
				s.recordScopeEnds.Store(true)
			}
			break readAck
		case frame.FrameType() == shimwire.TypeShutdown:
			s.stopBeforeAck()
			return false, errors.New("the daemon told this shim to stop before acking its hello")
		}
		s.log.Printf("[worker-shim] ignoring a frame received before hello_ack: %s", redact.Runes(string(line), 80))
	}
	if n := s.failed.Failures(); n > 0 {
		word := "failures"
		if n == 1 {
			word = "failure"
		}
		s.log.Printf("[worker-shim] daemon stream %s connected after %d %s since %s", s.cfg.Address, n, word, s.failed.Since().UTC().Format(time.RFC3339))
	}
	s.failed.Connected()
	if s.totals.unavailable {
		final := shimwire.ModelTotalsFinal{Totals: shimwire.Totals{Unavailable: true}}
		if err := w.WriteFrame(final); err != nil {
			return true, fmt.Errorf("send unavailable model totals: %w", err)
		}
	}
	if !s.spawnOnce() {
		<-s.loop.Done()
		return true, nil
	}
	s.out.attach(conn, w, ack.TurnEndAcks)
	defer s.out.detach(conn)
	s.sendTaskScopeEnd()
	for {
		line, err := r.ReadLine()
		if err != nil {
			return true, err
		}
		s.fromDaemon(line)
	}
}

func (s *shim) stopBeforeAck() {
	if status := s.scopeExit.Load(); status != nil {
		s.finish(status.code, status.err)
		return
	}
	if s.terminate("the daemon's stop frame before hello_ack") {
		return
	}
	s.log.Print("[worker-shim] told to stop before its hello was acked, with no wrapped process; exiting")
	s.finish(128+int(syscall.SIGTERM), nil)
}

func (s *shim) fromDaemon(line []byte) {
	if status := s.scopeExit.Load(); status != nil {
		if string(line) == shimwire.TaskScopeRecordedJSON {
			s.finish(status.code, status.err)
		}
		return
	}
	frame, err := shimwire.Decode(line)
	if err != nil {
		switch typ := frameType(line); typ {
		case shimwire.TypeWorkspaceWork, shimwire.TypeReadUnpushed, shimwire.TypeAgentSecretsEnrollment, shimwire.TypeAgentSecretsToken, shimwire.TypeModelTotals, shimwire.TypeTurnEndAck:
			s.log.Printf("[worker-shim] refusing a malformed %s frame: %v", typ, err)
			return
		}
		s.toChild(line)
		return
	}
	switch f := frame.(type) {
	case shimwire.Shutdown:
		s.terminate("the daemon's shutdown")
		return
	case shimwire.ReadUnpushed:
		s.answer(func() { s.readUnpushed(f) })
		return
	case shimwire.WorkspaceWork:
		s.answer(func() { s.workspaceWork(f) })
		return
	case shimwire.AgentSecretsEnrollment:
		s.enroll(f)
		return
	case shimwire.AgentSecretsToken:
		s.podToken(f)
		return
	case shimwire.ModelTotals:
		s.readTotals(f)
		return
	case shimwire.TurnEndAck:
		s.out.acknowledged(f.TurnEnd)
		return
	case shimwire.Prompt:
		if f.TaskLaunch != nil {
			if err := s.checkTaskDelivery(f); err != nil {
				s.toDaemon(shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Error: err.Error()})
				return
			}
		}
	}
	s.order.Lock()
	forward, replies := s.dedupe.DaemonFrame(frame)
	for _, reply := range replies {
		s.toDaemon(reply)
	}
	s.order.Unlock()
	if forward {
		s.toChild(line)
	}
}

func (s *shim) checkTaskDelivery(prompt shimwire.Prompt) error {
	generation, err := strconv.ParseUint(shimwire.EnvValue(s.cfg.Env, "LEGION_GENERATION"), 10, 64)
	if err != nil {
		return fmt.Errorf("the worker has no generation for its task delivery")
	}
	request := claim.TaskDeliveryRequest{
		BootCaller: claim.BootCaller{BootToken: s.cfg.BootToken},
		Generation: generation, DeliveryID: prompt.DeliveryID, TaskLaunch: *prompt.TaskLaunch,
	}
	ctx, cancel := s.clock.WithTimeout(s.commands, taskDeliveryCheckBound)
	defer cancel()
	return request.Check(ctx, http.DefaultClient, shimwire.EnvValue(s.cfg.Env, "LEGION_DAEMON_URL"))
}

const taskDeliveryCheckBound = 5 * time.Second

func frameType(line []byte) string {
	var head struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(line, &head)
	return head.Type
}

func (s *shim) toChild(line []byte) {
	if err := s.stdin.WriteLine(line); err != nil {
		s.log.Printf("[worker-shim] could not forward a daemon frame to the wrapped process: %v", err)
	}
}

func (s *shim) toDaemon(frame shimwire.Frame) {
	if _, ended := frame.(shimwire.AgentEnd); ended {
		s.endTurn()
		return
	}
	line := s.encode(frame)
	if line == nil {
		return
	}
	if _, started := frame.(shimwire.AgentStart); started {
		s.out.sendTurnStart([][]byte{line})
		return
	}
	s.out.send([][]byte{line})
}

func (s *shim) endTurn(after ...[][]byte) {
	s.turnEnds++
	s.out.sendTurnEnd(s.turnEnds, s.encode(shimwire.AgentEnd{TurnEnd: s.turnEnds}), after...)
}

func (s *shim) encode(frame shimwire.Frame) []byte {
	line, err := json.Marshal(frame)
	if err != nil {
		s.log.Printf("[worker-shim] could not encode a %s frame: %v", frame.FrameType(), err)
		return nil
	}
	return line
}

func (s *shim) readTotals(request shimwire.ModelTotals) {
	if request.ID == "" {
		s.log.Printf("[worker-shim] refusing a model_totals frame with no id")
		return
	}
	stateID, refusal := s.totals.ask(request.ID)
	if refusal != "" {
		s.toDaemon(shimwire.ModelTotalsResult{ID: request.ID, Error: refusal})
		return
	}
	s.askHarness(stateID)
}

func (s *shim) askHarness(id string) {
	if err := s.stdin.WriteFrame(shimwire.GetState{ID: id}); err != nil {
		s.log.Printf("[worker-shim] could not ask the wrapped process for its state: %v", err)
	}
}

func (s *shim) spawnOnce() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.child != nil {
		return true
	}
	if s.exiting {
		return false
	}
	check, err := leakguard.Installed(s.cfg.Env, s.cfg.LeakCheckDir)
	if err != nil {
		s.exiting = true
		s.finish(1, err)
		return false
	}
	if check != "" {
		s.log.Printf("[worker-shim] the shared public leak check %s the pod's launcher installed is at %s", shimwire.EnvValue(s.cfg.Env, leakguard.TagVariable), check)
		if shimwire.EnvValue(s.cfg.Env, leakguard.CheckVar) == "" {
			s.log.Printf("[worker-shim] %s is unset, so the installed check %s is what this role's writes are checked against", leakguard.CheckVar, check)
			s.cfg.Env = append(slices.Clone(s.cfg.Env), leakguard.CheckVar+"="+check)
		}
	}
	if err := s.openEvidence(); err != nil {
		s.exiting = true
		s.finish(1, err)
		return false
	}
	if s.evidence != nil && s.commands.Err() != nil {
		s.exiting = true
		s.finish(1, errors.New("session evidence startup was cancelled before spawning the agent"))
		return false
	}
	argv, session, err := s.agentSession()
	if err != nil {
		s.exiting = true
		s.finish(1, err)
		return false
	}
	env := agentSessionEnv(shimwire.PreloadedAgentEnv(s.cfg.Env, s.cfg.ProviderEnv, os.Getpid()), session)
	env = shimwire.WithoutEnv(env, shimwire.WarmCodegraphEnv)
	if s.cfg.WarmCodegraph != nil {
		env = append(env, shimwire.WarmCodegraphEnv+"=1")
	}
	if s.cfg.Launch != nil {
		env = s.cfg.Launch.ordinaryEnv(env)
	}
	cmd, slot := s.command(argv, env)
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	var stdout, childStdout *os.File
	if err == nil {
		stdout, childStdout, err = os.Pipe()
	}
	if err != nil {
		if slot != nil {
			slot.abandon()
		}
		s.exiting = true
		s.finish(1, fmt.Errorf("spawn %s: %w", s.cfg.Argv[0], err))
		return false
	}
	cmd.Stdout = childStdout
	if _, err := s.children.Start(cmd); err != nil {
		_ = stdout.Close()
		_ = childStdout.Close()
		if slot != nil {
			slot.abandon()
		}
		s.exiting = true
		s.finish(1, fmt.Errorf("spawn %s: %w", s.cfg.Argv[0], err))
		return false
	}
	_ = childStdout.Close()
	s.child = cmd
	s.stdin = shimwire.NewWriter(stdin)
	s.log.Printf("[worker-shim] spawned %s (pid %d)", s.cfg.Argv[0], cmd.Process.Pid)
	if slot != nil {
		slot.started()
		if err := slot.publish(cmd.Process.Pid); err != nil {
			s.log.Printf("[worker-shim] the launch slot of pid %d was not sent, so it starts with no launch report: %v", cmd.Process.Pid, err)
		} else {
			s.log.Printf("[worker-shim] sent the launch slot of pid %d and released it", cmd.Process.Pid)
		}
	}
	pumped := make(chan struct{})
	go s.pump(stdout, pumped)
	go s.reap(cmd, stdout, pumped)
	return true
}

// command is the shim's one child: the compiled slot trampoline for a reporting generation whose
// endpoint no earlier spawn consumed, else the wrapped command itself.
func (s *shim) command(argv, env []string) (*exec.Cmd, *slotStart) {
	if endpoint := s.cfg.Launch.take(); endpoint != nil {
		cmd, slot, err := s.cfg.Launch.slotCommand(endpoint, argv, env)
		if err == nil {
			return cmd, slot
		}
		_ = endpoint.Close()
		s.log.Printf("[worker-shim] starting %s with no launch report: %v", argv[0], err)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = env
	return cmd, nil
}

const sessionIDVariable = "LEGION_SESSION_ID"

// agentSession chooses the wrapped command and its session: the launcher's verdict on a recorded
// session governs before agentSession can choose one.
func (s *shim) agentSession() ([]string, string, error) {
	if l := s.cfg.Launch; l != nil && l.Session != "" {
		return l.recordedSession(s.cfg.Argv, s.cfg.ResumedSession)
	}
	argv, session := agentSession(s.cfg.Argv, s.cfg.Env, s.cfg.ResumedSession)
	return argv, session, nil
}

func agentSession(argv, env []string, resumed string) ([]string, string) {
	if id := cmp.Or(resumed, sessionOf(argv)); id != "" {
		return argv, id
	}
	if rel, err := filepath.Rel(workspace.VirtualRoot, shimwire.EnvValue(env, "LEGION_WORKSPACE")); err != nil || !filepath.IsLocal(rel) {
		return argv, ""
	}
	id := claudelaunch.NewSessionID()
	return append(slices.Clip(argv), "--session-id", id), id
}

func agentSessionEnv(env []string, session string) []string {
	env = shimwire.WithoutEnv(env, sessionIDVariable)
	if session != "" {
		env = append(env, sessionIDVariable+"="+session)
	}
	return env
}

func sessionOf(argv []string) string {
	for i, arg := range argv {
		for _, flag := range []string{"--session-id", "--resume"} {
			value, joined := strings.CutPrefix(arg, flag+"=")
			switch {
			case joined:
			case arg == flag && i+1 < len(argv):
				value = argv[i+1]
			default:
				continue
			}
			return selectorID(value)
		}
	}
	return ""
}

// selectorID is the session ID a selector's value names: the value itself, or the ID in the name of
// the session file it names.
func selectorID(value string) string {
	if stem, file := strings.CutSuffix(filepath.Base(value), ".jsonl"); file {
		if _, id, timestamped := strings.Cut(stem, "_"); timestamped {
			stem = id
		}
		value = stem
	}
	return value
}

func (s *shim) pump(stdout *os.File, done chan<- struct{}) {
	defer close(done)
	defer stdout.Close()
	defer s.closeEvidence()
	var frames harnessFrames
	defer func() { s.out.send(frames.take()) }()
	r := shimwire.NewReader(stdout)
	for {
		line, original, err := r.ReadLineWithOriginal()
		if errors.Is(err, shimwire.ErrLineTooLong) {
			s.log.Printf("[worker-shim] the wrapped process broke its framing (%v); ending it", err)
			s.terminate("broken framing")
			_, _ = io.Copy(io.Discard, stdout)
			return
		}
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, os.ErrClosed) {
				s.log.Printf("[worker-shim] reading the wrapped process's stdout: %v", err)
			}
			return
		}
		s.warmed.Do(s.warmCodegraph)
		s.harnessLine(&frames, bytes.Clone(line), original)
	}
}

type harnessFrames struct {
	chunks shimwire.Reassembler
	held   [][]byte
}

func (h *harnessFrames) take() [][]byte {
	held := h.held
	h.held = nil
	return held
}

func (s *shim) harnessLine(h *harnessFrames, line, original []byte) {
	frame, err := shimwire.Decode(line)
	if err != nil {
		s.out.send([][]byte{line})
		return
	}
	chunk, isChunk := frame.(shimwire.RPCChunk)
	if (!isChunk || chunk.Index == 0) && len(h.held) != 0 {
		s.out.send(h.take())
	}
	if !isChunk {
		_ = h.chunks.Interrupt()
		s.harnessFrame(frame, [][]byte{line}, original, len(line))
		return
	}
	whole, _ := h.chunks.Push(chunk)
	if h.chunks.Building() {
		h.held = append(h.held, line)
		return
	}
	lines := append(h.take(), line)
	if whole != nil {
		if joined, err := shimwire.Decode(whole); err == nil {
			s.harnessFrame(joined, lines, whole, len(whole))
			return
		}
	}
	s.out.send(lines)
}

func (s *shim) harnessFrame(frame shimwire.Frame, lines [][]byte, raw []byte, size int) {
	switch f := frame.(type) {
	case shimwire.AgentEnd:
		if s.evidenceErr != nil {
			return
		}
		if s.evidence != nil {
			ctx, cancel := context.WithTimeout(s.evidenceContext, evidenceWriteTimeout)
			s.evidenceErr = s.evidence.AgentEnd(ctx, raw)
			cancel()
			if s.evidenceErr != nil {
				s.terminate("session evidence write failed")
				return
			}
		}
		if f.Continues() {
			s.log.Print("[worker-shim] the agent goes on after this agent_end, so it ends no turn")
			return
		}
	case shimwire.Response:
		if strings.HasPrefix(f.ID, ownPrefix) {
			s.ownAnswer(f, size)
			return
		}
	case shimwire.LegionSetModel:
		s.totals.bridgeNames(f)
		return
	case shimwire.Raw:
		switch f.Type {
		case shimwire.TaskScopeEndedFrame:
			return
		case "message_end":
			s.totals.call(f.JSON)
		case "ready":
			if id := s.totals.askReady(); id != "" {
				s.askHarness(id)
			}
		}
	}
	s.order.Lock()
	owed := s.dedupe.AgentFrame(frame)
	written := make([][][]byte, 0, 1+len(owed))
	if _, ended := frame.(shimwire.AgentEnd); !ended {
		written = append(written, lines)
	}
	for _, f := range owed {
		if line := s.encode(f); line != nil {
			written = append(written, [][]byte{line})
		}
	}
	switch frame.(type) {
	case shimwire.AgentStart:
		s.out.sendTurnStart(written...)
	case shimwire.AgentEnd:
		s.endTurn(written...)
	default:
		s.out.send(written...)
	}
	s.order.Unlock()
	if summary := summarize(frame); summary != "" {
		s.log.Print(summary)
	}
}

func (s *shim) ownAnswer(response shimwire.Response, size int) {
	s.stateSizeLogged.Do(func() { s.log.Printf("[worker-shim] the harness's state answer is %d bytes", size) })
	if result := s.totals.answered(response); result != nil {
		s.order.Lock()
		s.toDaemon(*result)
		s.order.Unlock()
	}
}

func (s *shim) warmCodegraph() {
	if s.cfg.WarmCodegraph == nil {
		return
	}
	dir := shimwire.EnvValue(s.cfg.Env, "LEGION_WORKSPACE")
	if dir == "" {
		s.log.Printf("[worker-shim] no CodeGraph warm-up: LEGION_WORKSPACE is unset")
		return
	}
	s.warmMu.Lock()
	defer s.warmMu.Unlock()
	if s.warmsOver {
		return
	}
	s.warmStarted = true
	s.warmUps.Add(1)
	go func() {
		defer s.warmUps.Done()
		s.cfg.WarmCodegraph(s.warm, s.children.Starter(), dir, s.started)
	}()
}

func (s *shim) drainWarmUp() {
	s.warmMu.Lock()
	s.warmsOver = true
	started := s.warmStarted
	s.warmMu.Unlock()
	if !started {
		return
	}
	drained := make(chan struct{})
	go func() {
		s.warmUps.Wait()
		close(drained)
	}()
	bound := warmUpDrain(s.stopGrace, s.grace)
	select {
	case <-drained:
	case <-s.clock.After(bound):
		s.log.Printf("[worker-shim] the CodeGraph warm-up is still running %v after the wrapped process exited; leaving it", bound)
	}
}

func (s *shim) reap(cmd *exec.Cmd, stdout *os.File, pumped <-chan struct{}) {
	_ = cmd.Wait()
	s.children.Done(cmd.Process.Pid)
	freezeErr := s.freezeWriters()
	close(s.childExited)
	select {
	case <-pumped:
	case <-time.After(DrainTimeout):
		if s.cancelEvidence != nil {
			s.cancelEvidence()
		}
		s.log.Printf("[worker-shim] the wrapped process exited and something it started still holds its stdout; closing it")
		_ = stdout.Close()
		<-pumped
	}
	if !s.totals.unavailable {
		refused, final := s.totals.exit()
		s.order.Lock()
		for _, result := range refused {
			s.toDaemon(result)
		}
		s.toDaemon(final)
		s.order.Unlock()
	}
	status := scopeExit{code: exitStatus(cmd.ProcessState)}
	if err := errors.Join(s.evidenceErr, freezeErr); err != nil {
		status = scopeExit{code: 1, err: err}
	}
	if s.cfg.TaskScope {
		s.stopWarm()
		s.endCommands()
		s.drainCommands()
		s.drainWarmUp()
		if err := s.children.EndScope(s.loop); err != nil {
			s.finish(1, fmt.Errorf("end the task process scope: %w", err))
			return
		}
		if s.recordScopeEnds.Load() {
			s.scopeExit.Store(&status)
			s.sendTaskScopeEnd()
			return
		}
		s.toDaemon(shimwire.Raw{Type: shimwire.TaskScopeEndedFrame, JSON: []byte(shimwire.TaskScopeEndedJSON)})
	}
	s.finish(status.code, status.err)
}

func (s *shim) sendTaskScopeEnd() {
	if s.scopeExit.Load() != nil {
		s.toDaemon(shimwire.Raw{Type: shimwire.TaskScopeEndedFrame, JSON: []byte(shimwire.TaskScopeEndedJSON)})
	}
}

func exitStatus(state *os.ProcessState) int {
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	return state.ExitCode()
}

func (s *shim) watch(ctx context.Context) {
	select {
	case <-ctx.Done():
		if !s.terminate("signalled to stop") {
			s.log.Print("[worker-shim] signalled to stop before the wrapped process was spawned; exiting")
			s.finish(128+int(syscall.SIGTERM), nil)
		}
	case <-s.loop.Done():
	}
}

func (s *shim) terminate(reason string) bool {
	s.mu.Lock()
	child := s.child
	switch {
	case child == nil:
		s.exiting = true
		s.mu.Unlock()
		return false
	case s.terminating:
		s.mu.Unlock()
		return true
	}
	s.terminating = true
	s.mu.Unlock()

	s.stopWarm()
	s.endCommands()
	if s.freezes() {
		s.log.Printf("[worker-shim] %s: stopping the worker's process tree", reason)
		if s.freezeWriters() == nil {
			return true
		}
	}
	s.log.Printf("[worker-shim] %s: sending SIGTERM to the wrapped process", reason)
	_ = child.Process.Signal(syscall.SIGTERM)
	expired := s.clock.After(s.grace)
	go func() {
		select {
		case <-s.childExited:
		case <-expired:
			s.log.Printf("[worker-shim] the wrapped process is still running %v after SIGTERM; killing it", s.grace)
			_ = child.Process.Kill()
		}
	}()
	return true
}

var writerFreeze = "on"

const writerFreezeBound = 2 * time.Second

func (s *shim) freezes() bool {
	return s.cfg.FreezeWriters && writerFreeze != "omit"
}

func (s *shim) freezeWriters() error {
	if !s.freezes() {
		return nil
	}
	s.freezeOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), writerFreezeBound)
		defer cancel()
		if err := s.children.KillChildren(ctx); err != nil {
			s.freezeErr = fmt.Errorf("stop the worker's writer processes: %w", err)
			s.log.Printf("[worker-shim] %v", s.freezeErr)
		}
	})
	return s.freezeErr
}

func (s *shim) finish(code int, err error) {
	s.once.Do(func() {
		s.code, s.err = code, err
		s.stop()
	})
}

func summarize(frame shimwire.Frame) string {
	switch f := frame.(type) {
	case shimwire.AgentStart:
		return shimwire.TypeAgentStart
	case shimwire.AgentEnd:
		return shimwire.TypeAgentEnd
	case shimwire.Response:
		if !f.Success {
			return strings.TrimSpace("error " + f.Command + " " + f.Error)
		}
	case shimwire.ToolExecutionStart:
		tool := f.ToolName
		if tool == "" {
			tool = "unknown"
		}
		var args bytes.Buffer
		if json.Compact(&args, f.Args) != nil || args.String() == "null" {
			args.Reset()
			args.WriteString("{}")
		}
		return shimwire.TypeToolExecutionStart + " " + tool + " " + redact.Runes(args.String(), 80)
	case shimwire.Raw:
		switch f.Type {
		case "error":
			var event struct {
				Message *string `json:"message"`
			}
			if json.Unmarshal(f.JSON, &event) == nil && event.Message != nil {
				return "error " + *event.Message
			}
			return "error " + string(f.JSON)
		case "extension_error":
			var event struct {
				ExtensionPath string `json:"extensionPath"`
				Event         string `json:"event"`
				Error         string `json:"error"`
			}
			_ = json.Unmarshal(f.JSON, &event)
			return "extension_error " + event.ExtensionPath + " " + event.Event + ": " + event.Error
		}
	}
	return ""
}
