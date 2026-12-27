package acpbridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	// grace is how long the agent's processes have between SIGTERM and SIGKILL. The shim kills the
	// bridge 5 s after it asked it to stop (shim.DefaultGrace), and this must end before that.
	grace        = 4 * time.Second
	flushTimeout = 500 * time.Millisecond
	groupPoll    = 20 * time.Millisecond
	dueInterval  = 2 * time.Second
)

var (
	graceBound        = grace
	flushTimeoutBound = flushTimeout
)

func init() { programbound.Register(&graceBound, &flushTimeoutBound) }

var (
	errAgentExited = errors.New("the agent has exited")
	errNotTaken    = errors.New("the turn ended and the agent had not taken the message")
)

// Clock is the time that the bridge waits by.
type Clock interface {
	After(d time.Duration) <-chan time.Time
}

type wallClock struct{}

func (wallClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Config is one bridge.
type Config struct {
	Program Program
	Env     []string
	Dir     string

	// The turn reports go to the daemon at DaemonURL, for the claim that the token names.
	DaemonURL     string
	BootTokenFile string
	Generation    uint64

	Stdin   io.Reader // the shim's frames
	Stdout  io.Writer // the frames for the shim
	Log     io.Writer
	Clock   Clock
	TempDir string // where the plugin's socket goes
}

func (cfg Config) clock() Clock {
	if cfg.Clock == nil {
		return wallClock{}
	}
	return cfg.Clock
}

type event struct {
	delivery *delivery
	stop     *stopRequest
	watch    *turnWatch
	unwatch  *turnWatch
}

// mailbox carries work to the bridge's loop. put never waits, because a program can call it with a
// lock held that the loop is about to ask for.
type mailbox struct {
	mu    sync.Mutex
	work  []func()
	ready chan struct{}
}

func (m *mailbox) put(f func()) {
	m.mu.Lock()
	m.work = append(m.work, f)
	m.mu.Unlock()
	select {
	case m.ready <- struct{}{}:
	default:
	}
}

func (m *mailbox) take() []func() {
	m.mu.Lock()
	defer m.mu.Unlock()
	work := m.work
	m.work = nil
	return work
}

// bridge is owned by the goroutine of Run. Everything else reaches it through the mailbox.
type bridge struct {
	cfg     Config
	ctx     context.Context // ends when the bridge stops the agent
	log     *log.Logger
	mail    mailbox
	toShim  *output
	frames  *shimwire.Writer
	encoded lineCopy
	reports *turnReports

	turns   Turns
	session *acpclient.Session // nil until it is open
	ending  bool               // nothing more is started
	failure error              // why the session did not open

	turn            string // names the turn that runs, and is empty while none does
	opener          *delivery
	underway        bool // the agent is seen to be in the turn
	held            bool // the agent takes no steer in this turn
	steering        *delivery
	queue           []*delivery
	asked           map[string]*delivery // given to the program, and not known to be taken
	carried         string
	provider, model string
	due             uint64

	watches     map[*turnWatch]struct{}
	pendingStop *turnStop
}

// Run runs one agent until it ends or ctx does, and answers the exit status for the shim.
func Run(ctx context.Context, cfg Config) (int, error) {
	if cfg.Log == nil {
		cfg.Log = io.Discard
	}
	logTo := redact.Writer(cfg.Log)
	agentCtx, endAgent := context.WithCancel(context.WithoutCancel(ctx))
	defer endAgent()
	b := &bridge{cfg: cfg, ctx: agentCtx, log: log.New(logTo, "[acp-bridge] ", 0), asked: map[string]*delivery{}}
	b.mail.ready = make(chan struct{}, 1)
	b.frames = shimwire.NewWriter(&b.encoded)
	b.reports = startTurnReports(cfg, b.log)
	stop := make(chan struct{})
	defer close(stop)
	b.toShim = newOutput("the shim", cfg.Stdout, stop, b.log)

	events, inboxStop := make(chan event), make(chan struct{})
	inbox, err := listenInbox(cfg.TempDir, events, inboxStop, cfg.clock(), b.log)
	if err != nil {
		return 1, err
	}
	closeInbox := sync.OnceFunc(func() {
		close(inboxStop)
		inbox.close()
	})
	defer closeInbox()

	env := append(append([]string(nil), cfg.Env...), InboxVariable+"="+inbox.path, InboxStopVariable+"="+inbox.path)
	launch, err := cfg.Program.Open(ctx, env, cfg.Dir)
	if err != nil {
		return 1, fmt.Errorf("ready the agent: %w", err)
	}
	// Last of all, because a launch can hold what the agent itself still needs.
	defer func() {
		if err := launch.Close(); err != nil {
			b.log.Printf("closing the launch: %v", err)
		}
	}()
	agent, err := startAgent(launch.Adapter(), cfg.Log)
	if err != nil {
		return 1, err
	}
	b.log.Printf("started %s (pid %d)", launch.Adapter().Argv[0], agent.pid)
	slogger := slog.New(slog.NewTextHandler(logTo, nil))
	if b.turns, err = launch.Turns(slogger, agent.pid, host{b}); err != nil {
		agent.signal(syscall.SIGKILL)
		<-agent.gone
		return 1, fmt.Errorf("ready the agent's turns: %w", err)
	}
	go b.open(launch, agent, slogger)

	frames, inputEnded := make(chan []byte), make(chan struct{})
	go readLines(cfg.Stdin, func(line []byte) bool {
		select {
		case frames <- line:
			return true
		case <-stop:
			return false
		}
	}, func() { close(inputEnded) })

	var (
		done            = ctx.Done()
		inputGone       = (<-chan struct{})(inputEnded)
		gone            = (<-chan struct{})(agent.gone)
		killAt, flushAt <-chan time.Time
		tick            = cfg.clock().After(dueInterval)
	)
	end := func(why string) {
		if b.ending && killAt != nil {
			return
		}
		b.log.Printf("%s: ending the agent", why)
		b.ending = true
		endAgent()
		// The whole group, because an adapter can end and leave its agent running.
		agent.signal(syscall.SIGTERM)
		killAt = cfg.clock().After(programbound.Of(&graceBound))
	}
	for {
		if gone == nil && b.toShim.waiting() == 0 {
			return b.status(agent)
		}
		select {
		case <-b.mail.ready:
			for _, f := range b.mail.take() {
				f()
			}
			if b.ending && killAt == nil {
				end("the agent is lost")
			}
		case <-b.toShim.wrote:
			b.toShim.written()
		case line := <-frames:
			b.fromShim(line)
		case ev := <-events:
			b.fromPlugin(ev, gone == nil)
		case <-b.stopBound():
			b.answerStop("not_taken", nil, nil)
			b.advance()
		case <-tick:
			tick = cfg.clock().After(dueInterval)
			if b.session != nil && len(b.turns.Running()) > 0 {
				b.advance()
			}
		case <-done:
			done = nil
			end("signalled to stop")
		case <-inputGone:
			inputGone = nil
			end("the shim closed the bridge's input")
		case <-killAt:
			killAt = make(chan time.Time) // Never again, and not nil: the end has begun.
			b.log.Printf("the agent still runs %v after SIGTERM: killing it", programbound.Of(&graceBound))
			agent.signal(syscall.SIGKILL)
		case <-gone:
			gone, b.ending = nil, true
			endAgent()
			b.log.Printf("the agent has ended: %v", agent.state)
			b.abandon()
			closeInbox()
			flushAt = cfg.clock().After(programbound.Of(&flushTimeoutBound))
		case <-flushAt:
			b.log.Printf("the shim has not read %d frames: leaving them", b.toShim.waiting())
			return b.status(agent)
		}
	}
}

func (b *bridge) status(agent *agentProcess) (int, error) {
	if b.failure != nil {
		return 1, b.failure
	}
	return exitStatus(agent.state), nil
}

// open connects to the adapter and opens the session, while the loop already answers the shim and
// the plugin.
func (b *bridge) open(launch Launch, agent *agentProcess, logger *slog.Logger) {
	conn, err := acpclient.Connect(b.ctx, agent.stdio, acpclient.Options{
		Client:       acp.Implementation{Name: "legion", Version: "1"},
		Capabilities: launch.Capabilities(),
		Handler:      handler{b},
		Log:          logger,
	})
	var session *acpclient.Session
	if err == nil {
		session, err = launch.Session(b.ctx, conn)
	}
	b.mail.put(func() {
		switch {
		case b.ending:
		case session == nil:
			b.failure = fmt.Errorf("open the agent's session: %w", errors.Join(err, b.ctx.Err()))
			b.log.Print(b.failure)
			b.ending = true
		default:
			b.log.Printf("session %s is open", session.ID())
			b.session = session
			b.advance()
		}
	})
	if err == nil {
		<-conn.Done()
		b.mail.put(func() {
			if !b.ending {
				b.log.Printf("the adapter's connection ended: %v", conn.Err())
				b.ending = true
			}
		})
	}
}

func (b *bridge) fromPlugin(ev event, gone bool) {
	switch {
	case ev.delivery != nil && gone:
		ev.delivery.respond(errAgentExited)
	case ev.delivery != nil:
		b.deliver(ev.delivery)
	case ev.stop != nil && gone:
		ev.stop.answer <- InboxAnswer{ID: ev.stop.id, Error: errAgentExited.Error()}
	case ev.stop != nil:
		b.requestStop(*ev.stop)
	case ev.watch != nil:
		b.addWatch(ev.watch)
	case ev.unwatch != nil:
		b.removeWatch(ev.unwatch)
	}
}

func (b *bridge) fromShim(line []byte) {
	frame, err := shimwire.Decode(line)
	if err != nil {
		b.log.Printf("ignoring a frame of the shim that is not one: %v", err)
		return
	}
	switch f := frame.(type) {
	case shimwire.NegotiateProtocol:
		b.emit(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
	case shimwire.GetState:
		streaming := b.turn != ""
		data, _ := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
		b.emit(shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
	default:
		var request struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(line, &request)
		if request.ID == "" {
			b.log.Printf("ignoring a %s frame", frame.FrameType())
			return
		}
		b.emit(shimwire.Response{ID: request.ID, Command: frame.FrameType(), Error: "the bridge does not support " + frame.FrameType()})
	}
}

func (b *bridge) emit(f shimwire.Frame) {
	if err := b.frames.WriteFrame(f); err != nil {
		b.log.Printf("could not write a %s frame for the shim: %v", f.FrameType(), err)
		return
	}
	b.toShim.put(b.encoded.take(), f.FrameType())
}

// emitMessage writes a message_end, of which shimwire has no type of its own.
func (b *bridge) emitMessage(message map[string]any) {
	line, err := json.Marshal(map[string]any{"type": "message_end", "message": message})
	if err == nil {
		err = b.frames.WriteLine(line)
	}
	if err != nil {
		b.log.Printf("could not write a message_end frame for the shim: %v", err)
		return
	}
	b.toShim.put(b.encoded.take(), "message_end")
}

type lineCopy struct{ line []byte }

func (c *lineCopy) Write(p []byte) (int, error) {
	c.line = bytes.Clone(p)
	return len(p), nil
}

func (c *lineCopy) take() []byte {
	line := c.line
	c.line = nil
	return line
}

// handler gives the agent's messages to the program, and lets the bridge look for work after each.
type handler struct{ b *bridge }

func (h handler) Update(u acpclient.Update) {
	h.b.turns.Update(u)
	h.b.mail.put(h.b.heard)
}

func (h handler) Extension(_ context.Context, method string, params json.RawMessage) (any, *acp.RequestError) {
	h.b.turns.Extension(method, params)
	h.b.mail.put(h.b.heard)
	return nil, nil
}

// heard follows each message of the agent. During a turn it shows that the turn runs.
func (b *bridge) heard() {
	b.underway = b.turn != ""
	b.advance()
}

// Permission refuses. No person is present, and each program is launched so that it does not ask.
func (h handler) Permission(_ context.Context, r acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	h.b.mail.put(func() { h.b.log.Printf("refusing a permission that the agent asked for: %v", r.ToolCall.ToolCallId) })
	for _, option := range r.Options {
		if option.Kind == acp.PermissionOptionKindRejectOnce {
			return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeSelected(option.OptionId)}, nil
		}
	}
	return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeCancelled()}, nil
}

// agentProcess is the adapter and everything it started that stayed in its process group.
type agentProcess struct {
	pid   int
	stdio io.ReadWriteCloser
	state *os.ProcessState // the adapter's, once gone is closed
	gone  chan struct{}    // the group has no process left
}

type stdio struct {
	io.Reader
	io.WriteCloser
}

func startAgent(a Adapter, stderr io.Writer) (*agentProcess, error) {
	if len(a.Argv) == 0 {
		return nil, errors.New("the program names no adapter to start")
	}
	cmd := exec.Command(a.Argv[0], a.Argv[1:]...)
	cmd.Env, cmd.Dir, cmd.ExtraFiles, cmd.Stderr = a.Env, a.Dir, a.Files, stderr
	ownGroup(cmd)
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("start %s: %w", a.Argv[0], err)
	}
	out, childOut, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("start %s: %w", a.Argv[0], err)
	}
	cmd.Stdout = childOut
	err = cmd.Start()
	_ = childOut.Close()
	if err != nil {
		_ = out.Close()
		return nil, fmt.Errorf("start %s: %w", a.Argv[0], err)
	}
	p := &agentProcess{pid: cmd.Process.Pid, stdio: stdio{out, in}, gone: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		p.state = cmd.ProcessState
		// claude ran on for half a minute after its adapter was killed, and made model calls.
		p.signal(syscall.SIGTERM)
		killAt := time.Now().Add(programbound.Of(&graceBound))
		for poll := time.NewTicker(groupPoll); p.signal(0) == nil; <-poll.C {
			if time.Now().After(killAt) {
				p.signal(syscall.SIGKILL)
			}
		}
		_ = out.Close()
		close(p.gone)
	}()
	return p, nil
}

func (p *agentProcess) signal(s syscall.Signal) error { return syscall.Kill(-p.pid, s) }

func exitStatus(state *os.ProcessState) int {
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	return state.ExitCode()
}

func readLines(r io.Reader, line func([]byte) bool, end func()) {
	defer end()
	reader := bufio.NewReaderSize(r, 64<<10)
	for {
		raw, err := reader.ReadBytes('\n')
		if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 && !line(trimmed) {
			return
		}
		if err != nil {
			return
		}
	}
}
