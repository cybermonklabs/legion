package claudebridge

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	// Grace is how long Claude Code has to exit after the bridge's SIGTERM before it is killed.
	Grace = 3 * time.Second
	// drainTimeout bounds reading Claude Code's stdout once it has exited. What Claude Code wrote
	// is in the pipe by then, and once it has exited the loop takes its lines without waiting on the
	// shim, so a pipe's worth is read in well under a millisecond: only a process it started and
	// left holding the pipe keeps it open past this, and that output is not Claude Code's.
	drainTimeout = 500 * time.Millisecond
	// flushTimeout bounds, once the bridge is told to stop or its input has ended, how long it
	// still waits for the shim to read the frames queued for it. A shim that reads takes them as
	// fast as it forwards them: at most framesHighWater frames and the few its requests added,
	// most a few hundred bytes, none over shimwire.MaxFrameBytes. One that has not by then is one
	// the stop is not waiting on.
	//
	// Told to stop, the bridge exits within Grace + drainTimeout + inboxFlushTimeout + flushTimeout,
	// 4.1 s, which leaves 0.9 s of the 5 s the shim gives it before killing it (shim.DefaultGrace)
	// for the process to exit on a loaded machine; its inbox is gone 0.5 s before that.
	flushTimeout = 500 * time.Millisecond
	// busyWords is the words of the bridge's refusal of a prompt that arrives during a turn. They
	// are the words the release before this one wrote, kept so a daemon rolled back to that release
	// still reads the refusal as a turn of the agent's own: it reads a busy agent from the words'
	// opening, which is Oh My Pi's own. This release's daemon reads only the code the refusal
	// carries beside them, shimwire.CodeSessionBusy, from which its stream mints the agent's answer
	// that it is in a turn of its own, so the task goes back unread, uncharged, and is sent again
	// when the turn ends. They are unexported, so no other package can name them to match a
	// refusal against; supervise's outcome source test holds what the compiler cannot: that
	// supervise, the stream and the runtime do not write them out, and that the bridge uses them
	// only to write this refusal.
	busyWords = "Agent is already processing a turn; the Claude Code bridge takes a prompt only between turns"
)

// Released binaries keep the product's stop bounds. Tests running stand-ins give these waits
// their deadline through programbound; tests of the product's timers leave that deadline unset.
var (
	graceBound        = Grace
	drainTimeoutBound = drainTimeout
	flushTimeoutBound = flushTimeout
)

func init() {
	programbound.Register(&graceBound, &drainTimeoutBound, &flushTimeoutBound)
}

var (
	// errClaudeExited answers each Envoy delivery Claude Code had not taken when it exited.
	errClaudeExited = errors.New("Claude Code has exited")
	// errNotTaken answers a delivery whose step ended with no take evidence (echoed,
	// resultLine.takes). The delivery may still have been taken, so sending it again can duplicate it.
	errNotTaken = errors.New("Claude Code ended the step without taking the delivery")
)

// event is one input to the bridge's loop from the shim or the inbox.
type event struct {
	daemon   []byte    // a frame from the shim
	delivery *delivery // an Envoy delivery from the inbox
	stop     *stopRequest
	watch    *turnWatch
	unwatch  *turnWatch
}

// delivery is one Envoy delivery waiting to be a user turn. answer, buffered, is answered once:
// with nil when Claude Code takes it (echoed), otherwise with the error of its step's end, the
// process's exit or a Stop's withdrawal. blocks preserves the native content blocks, including
// pictures, where content alone is not the whole delivery.
type delivery struct {
	id      string
	uuid    string
	message string // Dispatch message id; empty for agent and phase deliveries
	wakeID  string
	content string
	blocks  []json.RawMessage
	answer  chan<- InboxAnswer
	replays []wakeReply
}

type wakeReply struct {
	id     string
	answer chan<- InboxAnswer
}

// nativeStep tracks the input a step wrote. deferred holds the first result of another turn read
// while the input had not ended (anotherTurnsResult). The input's own final row ends the step with
// that result unless the input was echoed (taken): an echoed input's consuming result still follows
// its final row. With no result held, a final row lets the next
// result of any turn end the step, since a hook can remove an input with no echo and its consuming
// result then names other inputs.
type nativeStep struct {
	uuid                               string
	started, initialized, ended, taken bool
	deferred                           resultLine
	hasDeferred                        bool
}

// ownResult is a result that ended one of the turn's own steps, with the failure words and
// provider refusal shown for it at that step. sequence is the report number reserved for it when
// another turn's result was reported after it (anotherTurnsResult), and 0 until then.
type ownResult struct {
	res              resultLine
	failure, refusal string
	sequence         uint64
}

// bridge is Run's state. Everything but the readers, the outputs' writers and end runs on Run's
// one goroutine, and none of those touches this state, so none of it is locked.
type bridge struct {
	cfg Config
	log *log.Logger
	// toShim and toClaude are the bridge's two outputs (output.go). frames encodes each frame for
	// the shim into encoded, which toShim then queues.
	toShim, toClaude *output
	frames           *shimwire.Writer
	encoded          lineCopy

	// Startup holds prompts and queues deliveries until the fresh session's `/rename` result
	// or the resumed session's initialize answer (or timeout). Neither is a turn.
	seeding bool
	held    [][]byte

	// Native UUIDs for Dispatch wakes Claude already took, restored lazily for a resumed session.
	acceptedWakes map[string]struct{}

	// A nonempty native.uuid is a step the bridge wrote and has not finished. A turn Claude Code
	// starts by itself has no such step, and its result ends that turn and releases queued input.
	turn   string // nonempty from agent_start through agent_end
	native nativeStep
	// foreignTurn is a turn of another input, or one Claude Code started by itself, running while
	// the step's input waits: its init came during the step and its result has not (systemInit).
	foreignTurn     bool
	initializeBound <-chan time.Time
	claudeExited    bool
	pendingStop     *turnStop
	interrupts      uint64
	watches         map[*turnWatch]struct{}
	// reports is this backend's producer of turn outcomes, nil for a pane that names no daemon
	// (turnoutcome.go).
	reports *turnReports
	// promptRun is the request id of the daemon's prompt whose turn is running, and "" in a turn
	// no prompt of the daemon's started — an Envoy delivery's, or one Claude Code started by
	// itself when a background task finished. Once the prompt ran, the bridge reports it as Oh My
	// Pi reports its own (shimwire.PromptResult), right behind that turn's agent_end: with
	// background work on it is the only thing that tells the daemon which of the turns it saw was
	// its task's. A prompt that never ran is refused busy before any queued Send or agent_end
	// (finishStep).
	promptRun string
	// turnOwn is the last own result of this turn (valid when hasTurnOwn). Each own step's result
	// replaces it, so a step that ran clears what an earlier failed step left; each turn begins
	// with none (beginRun). The turn's report, when it has one, comes from it, never from another
	// turn's result that ended a later step, which anotherTurnsResult reported already;
	// finishStep decides the prompt's answer. A prompt of the daemon's is always its turn's first
	// step (prompt refuses one that comes during a turn), so a turn with a prompt and !hasTurnOwn
	// has not run that prompt.
	turnOwn    ownResult
	hasTurnOwn bool
	// command is the command_uuid of the newest `started` row, for a slash command Claude Code runs
	// for a mod of the plugin's ($.command.run). A row of that same non-empty command_uuid in
	// any state but `started` clears it to "", and a later `started` row replaces it; nothing else
	// changes it, so it stays set when the closing row never comes (commandLifecycle). A command
	// writes a block of its own on the same stream — a `system` `init` of its own and a `result`
	// of its own, between the `command_lifecycle` rows that open and close it — and neither is a
	// turn's. Its `started` row owes one allowance for each (commandInit, commandResult), and the
	// command's init and result each spend one: that init starts no turn (systemInit), and that
	// result ends no step and no turn (result). Once an allowance is spent, a later line of its
	// kind is handled as any other is, even when the closing row never comes.
	command string
	// commandInit and commandResult are that block's own `init` and its own `result`, still
	// owed: the `started` row owes one of each, since the recorded block holds exactly one of
	// each between its two rows (testdata/command-block.jsonl), and the first such line after it
	// spends it. The row that closes the block, of the same command_uuid and any state but
	// `started` (commandLifecycle), spends both. This is the whole of what a block whose closing
	// row never came costs the bridge: one init and one result, not every one after them.
	commandInit, commandResult bool
	// queue is the Envoy deliveries waiting for the next step or turn; taking is those sent to
	// Claude Code that it has yet to re-emit, each answered when it does.
	queue, taking []delivery
	// lastResponse is the message id of the newest assistant line of the main conversation. A line
	// with the same id is a later block of that response, which ends no response (assistant).
	lastResponse string
	// setModelNamed is the launch's set model having been named to the shim (systemInit).
	setModelNamed bool
	// heldBack is the shim having once fallen framesHighWater frames behind, which is logged once.
	heldBack bool
}

// Run starts Claude Code and bridges until it exits, returning its exit status: its code, or 128
// plus the signal that ended it. ctx is the bridge's own termination, which ends Claude Code with
// SIGTERM and then, after Grace, SIGKILL. The error is the bridge's own failure to start.
//
// The loop never waits on a pipe's reader (output.go), and ending Claude Code is end's, so neither
// waits on the other. A shim that stops reading holds back Claude Code's output and nothing else
// (framesHighWater): the loop still takes the shim's input, Envoy's deliveries, Claude Code's exit
// and its own end. Once Claude Code has exited and its stdout is read, every Envoy delivery it has
// not taken is answered with an error, the inbox is removed, and Run returns once the shim has read
// every frame queued for it.
//
// Told to stop (ctx), the bridge returns within Grace + drainTimeout + inboxFlushTimeout +
// flushTimeout, 4.1 s, its inbox removed by Grace + drainTimeout + inboxFlushTimeout; after its
// input ends, within twice Grace + drainTimeout + inboxFlushTimeout + flushTimeout, 7.1 s; and a
// stop or the input's end that comes while it waits for the shim ends the wait within flushTimeout.
// end's timers need nothing of the loop, Claude Code is reaped by Grace after its SIGTERM, the loop
// takes that exit at once, drainTimeout bounds what is left of Claude Code's stdout,
// inboxFlushTimeout the answers the inbox's clients are owed, and flushTimeout what is left of the
// shim's frames. The bounds count on what no reader of the bridge's governs: Claude Code dying of
// SIGKILL, exec's Wait copying nothing (Claude Code's stderr is a file, as a pane's is), and the log
// taking the loop's writes.
func Run(ctx context.Context, cfg Config) (int, error) {
	logOut := cfg.Log
	if logOut == nil {
		logOut = io.Discard
	}
	// The bridge's own lines pass the URL rule: a turn report's failure quotes the daemon's URL,
	// its user name among it. Claude Code's stderr is logOut itself, below, so a file stays the
	// file Claude Code writes to and exec's Wait copies nothing.
	b := &bridge{cfg: cfg, log: log.New(redact.Writer(logOut), "[claude-bridge] ", 0)}
	b.frames = shimwire.NewWriter(&b.encoded)
	b.reports = startTurnReports(cfg, b.log)
	// stop ends the outputs' writers and every reader's send, once Run returns. It does not
	// interrupt a reader blocked on its pipe, and Run does not wait for those readers.
	stop := make(chan struct{})
	defer close(stop)
	b.toShim = newOutput("the shim", cfg.Stdout, stop, b.log)
	events := make(chan event)
	// inboxStop releases sends blocked on the loop and closes every inbox connection.
	inboxStop := make(chan struct{})
	inbox, err := listenInbox(events, inboxStop, cfg.clock(), b.log)
	if err != nil {
		return 1, err
	}
	closeInbox := sync.OnceFunc(func() {
		close(inboxStop)
		inbox.close()
	})
	defer closeInbox()

	cmd := exec.Command(cfg.Argv[0], cfg.Argv[1:]...)
	cmd.Env = append(slices.Clone(cfg.Env), InboxVariable+"="+inbox.path, InboxStopVariable+"="+inbox.path)
	cmd.Stderr = logOut
	setParentDeathSignal(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return 1, fmt.Errorf("start %s: %w", cfg.Argv[0], err)
	}
	// Claude Code's stdout is a pipe of the bridge's own rather than exec's, so its exit and the
	// end of its output are two facts waited on separately: exec's Wait closes its own pipe.
	stdout, childStdout, err := os.Pipe()
	if err != nil {
		return 1, fmt.Errorf("start %s: %w", cfg.Argv[0], err)
	}
	claudeOut, err := newClaudeOutput(stdout)
	if err != nil {
		_ = stdout.Close()
		_ = childStdout.Close()
		return 1, fmt.Errorf("read %s output: %w", cfg.Argv[0], err)
	}
	cmd.Stdout = childStdout
	if err := cmd.Start(); err != nil {
		_ = stdout.Close()
		_ = childStdout.Close()
		return 1, fmt.Errorf("start %s: %w", cfg.Argv[0], err)
	}
	_ = childStdout.Close()
	b.log.Printf("started %s (pid %d) for session %s", cfg.Argv[0], cmd.Process.Pid, cfg.SessionID)
	// A write blocked on a Claude Code that reads nothing ends with Claude Code: exec's Wait closes
	// the pipe once Claude Code is reaped.
	b.toClaude = newOutput("Claude Code", stdin, stop, b.log)
	// stalled is closed once Claude Code has stopped reading, and end ends Claude Code on it.
	stalled := make(chan struct{})
	b.toClaude.limit, b.toClaude.full = claudeQueueLength, func() { close(stalled) }

	// Claude Code's lines come on a channel of their own, so the loop can stop taking them alone.
	claudeLines, pipeEnded := make(chan []byte), make(chan struct{})
	go claudeOut.read(func(line []byte) bool { return send(claudeLines, stop, line) }, func() {
		_ = stdout.Close()
		close(pipeEnded)
	})
	inputEnded, claudeExited := make(chan struct{}), make(chan struct{})
	go readLines(cfg.Stdin, func(line []byte) bool { return send(events, stop, event{daemon: line}) },
		func() { close(inputEnded) })
	var status int // Claude Code's exit status, set before claudeExited is closed
	go func() {
		_ = cmd.Wait()
		status = exitStatus(cmd.ProcessState)
		close(claudeExited)
	}()
	go b.end(ctx, cmd.Process, inputEnded, claudeExited, stalled)

	if cfg.Seed {
		b.seeding = true
		b.writeUser("/rename "+cfg.Title, nil, "")
	} else {
		b.initializeBound = cfg.clock().After(initializeTimeout)
		b.writeControl(initializeID, "initialize")
	}

	// Claude Code is done once it has exited and its stdout has been read to its end, or
	// drainTimeout after the exit when something it started still holds the pipe: every line it
	// wrote before exiting is acted on first. Stopping is the bridge told to stop or its input
	// ended, which bounds the wait for the shim that follows.
	var (
		claudeDone, stopping, ignoring bool
		claudeExit                     = (<-chan struct{})(claudeExited)
		drained                        = (<-chan struct{})(pipeEnded)
		inputGone                      = (<-chan struct{})(inputEnded)
		done                           = ctx.Done()
		drainBound, flushBound         <-chan time.Time
		flushWait                      time.Duration
	)
	for {
		if !claudeDone && b.claudeExited && drained == nil {
			b.log.Printf("Claude Code exited with status %d", status)
			claudeDone = true
		}
		if claudeDone {
			answerAll(b.taking, errClaudeExited)
			answerAll(b.queue, errClaudeExited)
			b.taking, b.queue = nil, nil
			b.answerStop("", nil, errClaudeExited)
			b.initializeBound = nil
			closeInbox()
			if b.toShim.waiting() == 0 {
				return status, nil
			}
			if stopping && flushBound == nil {
				flushWait = programbound.Of(&flushTimeoutBound)
				flushBound = cfg.clock().After(flushWait)
			}
		}
		claudeIn := (<-chan []byte)(claudeLines)
		switch {
		case claudeDone:
			claudeIn = nil
		case !b.claudeExited && b.toShim.waiting() >= framesHighWater:
			claudeIn = nil
			if !b.heldBack {
				b.heldBack = true
				b.log.Printf("the shim has %d frames unread; Claude Code's output waits until it reads them, now and whenever it falls that far behind",
					framesHighWater)
			}
		}
		b.expireStopIfReady()
		var claudeSettled <-chan struct{}
		if p := b.pendingStop; p != nil && p.deferred && claudeIn != nil && !b.claudeExited {
			// A ready line takes precedence. Otherwise the reader and the pipe must both be
			// empty before an interrupt delayed behind the shim can be sent.
			select {
			case line := <-claudeIn:
				b.expireStopIfReady()
				b.fromClaude(line)
				continue
			default:
				unread, err := claudeOut.unread()
				if err != nil && !p.probeFailed {
					p.probeFailed = true
					b.log.Printf("cannot check Claude Code's unread output: %v; withholding the deferred interrupt", err)
				}
				if !unread && err == nil {
					b.sendFirstInterrupt()
				} else {
					claudeSettled = claudeOut.settled
				}
			}
		}
		initialize := b.initializeBound
		if b.claudeExited {
			initialize = nil
		}
		select {
		case line := <-claudeIn:
			b.expireStopIfReady()
			b.fromClaude(line)
		case <-b.stopBound():
			b.answerStop("not_taken", nil, nil)
		case <-initialize:
			b.initializeBound = nil
			b.log.Printf("no response to initialize within %v; releasing held input", initializeTimeout)
			b.releaseStartup()
		case <-claudeSettled:
			// The reader reached an empty pipe. Recheck it before sending a deferred stop.
		case <-b.toShim.wrote:
			b.toShim.written()
		case <-b.toClaude.wrote:
			b.toClaude.written()
		case ev := <-events:
			switch {
			case claudeDone:
				// Nothing answers the daemon once Claude Code is done: its frames are read so that
				// the end of the shim's input still reaches the loop.
				if ev.delivery != nil {
					ev.delivery.respond(errClaudeExited)
				}
				if ev.stop != nil {
					ev.stop.answer <- InboxAnswer{ID: ev.stop.id, Error: errClaudeExited.Error()}
				}
				if !ignoring {
					ignoring = true
					b.log.Printf("ignoring the shim's frames: Claude Code has exited")
				}
			case ev.daemon != nil:
				b.fromDaemon(ev.daemon)
			case ev.delivery != nil:
				b.deliver(*ev.delivery)
			case ev.stop != nil:
				b.requestStop(*ev.stop, claudeIn == nil)
			case ev.watch != nil:
				b.addWatch(ev.watch)
			case ev.unwatch != nil:
				b.removeWatch(ev.unwatch)
			}
		case <-done:
			done, stopping = nil, true
		case <-inputGone:
			// The shim is gone: nothing can reach the daemon. Claude Code ends with its input,
			// closed once what is queued for it is written, and end ends it if it has not within
			// Grace.
			inputGone, stopping = nil, true
			b.toClaude.close(func() { _ = stdin.Close() })
		case <-claudeExit:
			claudeExit, b.claudeExited = nil, true
			if drained != nil {
				drainBound = cfg.clock().After(programbound.Of(&drainTimeoutBound))
			}
		case <-drained:
			drained, drainBound = nil, nil
		case <-drainBound:
			drainBound, claudeDone = nil, true
			b.log.Printf("Claude Code exited with status %d, and something it started still holds its stdout", status)
		case <-flushBound:
			b.log.Printf("the shim has not read the %d frames still queued for it %v after the bridge was told to stop; leaving them",
				b.toShim.waiting(), flushWait)
			return status, nil
		}
	}
}

// end ends Claude Code with SIGTERM and then, after Grace, SIGKILL, once the bridge is told to stop
// (ctx), once Claude Code has stopped reading (stalled), or Grace after the bridge's input ended
// without Claude Code ending with it; it returns once Claude Code has exited, or once it has been
// killed. It runs apart from the loop, so its timers need nothing of it (Run states the bounds).
func (b *bridge) end(ctx context.Context, claude *os.Process, inputEnded, exited, stalled <-chan struct{}) {
	var inputBound, killAt <-chan time.Time
	var inputGrace, killGrace time.Duration
	terminate := func(why string) {
		if killAt != nil {
			return
		}
		b.log.Printf("%s: sending SIGTERM to Claude Code", why)
		_ = claude.Signal(syscall.SIGTERM)
		killGrace = programbound.Of(&graceBound)
		killAt = b.cfg.clock().After(killGrace)
	}
	done := ctx.Done()
	for {
		select {
		case <-exited:
			return
		case <-done:
			done = nil
			terminate("signalled to stop")
		case <-stalled:
			stalled = nil
			terminate("Claude Code stopped reading its input")
		case <-inputEnded:
			inputEnded = nil
			inputGrace = programbound.Of(&graceBound)
			inputBound = b.cfg.clock().After(inputGrace)
		case <-inputBound:
			inputBound = nil
			terminate(fmt.Sprintf("Claude Code is still running %v after its input ended", inputGrace))
		case <-killAt:
			b.log.Printf("Claude Code is still running %v after SIGTERM; killing it", killGrace)
			_ = claude.Kill()
			return
		}
	}
}

// send hands v to the loop on ch unless stop is closed first.
func send[T any](ch chan<- T, stop <-chan struct{}, v T) bool {
	select {
	case ch <- v:
		return true
	case <-stop:
		return false
	}
}

// readLines calls line with each line of r that is not empty once trimmed of the white space
// around it, the last one included where r ends without a newline: the trimmed line, as a copy
// the callee owns. It reads until r ends or line reports the reader should stop; then end.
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

func exitStatus(state *os.ProcessState) int {
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	return state.ExitCode()
}

// fromDaemon answers one frame the shim forwarded: the three RPC commands the daemon sends a
// worker, and a refusal for any other request that names an id.
func (b *bridge) fromDaemon(line []byte) {
	frame, err := shimwire.Decode(line)
	if err != nil {
		b.log.Printf("ignoring a frame from the shim that is not one: %v", err)
		return
	}
	switch f := frame.(type) {
	case shimwire.NegotiateProtocol:
		b.respond(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
	case shimwire.GetState:
		data, _ := json.Marshal(map[string]bool{"isStreaming": b.turn != ""})
		b.respond(shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
	case shimwire.Prompt:
		if b.holdingStartup() {
			b.held = append(b.held, line)
			return
		}
		b.prompt(f)
	default:
		var request struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(line, &request)
		if request.ID == "" {
			b.log.Printf("ignoring a %s frame", frame.FrameType())
			return
		}
		b.respond(shimwire.Response{ID: request.ID, Command: frame.FrameType(), Success: false,
			Error: "the Claude Code bridge does not support " + frame.FrameType()})
	}
}

// prompt is the daemon's task. Between turns it starts one; during a turn, the bridge's own or one
// Claude Code started by itself, it is acknowledged and then refused busy, with the code Oh My Pi
// gives that refusal, so the daemon sends it again once the turn ends.
func (b *bridge) prompt(p shimwire.Prompt) {
	b.respond(shimwire.Response{ID: p.ID, Command: shimwire.TypePrompt, Success: true})
	if b.turn != "" {
		b.respond(shimwire.Response{ID: p.ID, Command: shimwire.TypePrompt, Success: false, Error: busyWords,
			Code: shimwire.CodeSessionBusy})
		return
	}
	b.startRun(p.Message, nil, p.ID, uuid.NewString())
}

// deliver queues Envoy deliveries in arrival order. Startup holds deliveries.
// With no running turn or startup hold, sendQueued sends the oldest and starts its turn.
// Otherwise result, releaseStartup and stop paths determine later steps, turns or withdrawal.
// The bridge acknowledges a delivery only when Claude Code takes it (echoed).
func (b *bridge) deliver(d delivery) {
	if d.wakeID != "" {
		d.uuid = goalWakeInput(b.cfg.SessionID, d.wakeID)
		if b.acceptedWakes == nil {
			accepted, err := acceptedGoalWakeInputs(b.cfg)
			if err != nil {
				d.respond(fmt.Errorf("read accepted Dispatch wakes: %w", err))
				return
			}
			b.acceptedWakes = accepted
		}
		if _, accepted := b.acceptedWakes[d.uuid]; accepted {
			d.respond(nil)
			return
		}
		// Keep the distinct inbox reply IDs, but hand only the first copy to Claude.
		for _, group := range [][]delivery{b.queue, b.taking} {
			for i := range group {
				if group[i].uuid == d.uuid {
					group[i].replays = append(group[i].replays, wakeReply{id: d.id, answer: d.answer})
					return
				}
			}
		}
	}
	b.queue = append(b.queue, d)
	if b.turn != "" || b.holdingStartup() {
		b.log.Printf("Envoy delivery %s waits for the next step", d.id)
		return
	}
	b.log.Printf("Envoy delivery %s starts a turn", d.id)
	b.sendQueued()
}

// sendQueued sends the oldest queued delivery as the next user message, a step of the turn running
// or else the first of a turn, and waits for Claude Code to take it.
func (b *bridge) sendQueued() {
	d := b.queue[0]
	if d.uuid == "" {
		d.uuid = uuid.NewString()
	}
	b.queue[0] = delivery{}
	b.queue = b.queue[1:]
	b.taking = append(b.taking, d)
	if b.turn != "" {
		b.step(d.content, d.blocks, d.uuid)
		return
	}
	b.startRun(d.content, d.blocks, "", d.uuid)
}

// beginRun marks a turn running and tells the daemon it began. prompt is the request id of the
// daemon's prompt that started it, and "" for a turn nothing of the daemon's did — an Envoy
// delivery's, or one Claude Code started by itself — which is why it is written rather than
// assumed to be clear already. The turn begins with no refusal against it: what the provider said
// about an earlier turn is not this turn's outcome.
func (b *bridge) beginRun(prompt string) {
	var id [16]byte
	_, _ = rand.Read(id[:]) // crypto/rand.Read always fills its buffer
	b.turn, b.promptRun, b.turnOwn, b.hasTurnOwn = hex.EncodeToString(id[:]), prompt, ownResult{}, false
	b.emit(shimwire.AgentStart{})
	b.publishTurn()
}

// startRun tells the daemon a turn of the bridge's own starts and sends its first message. prompt
// is the request id of the daemon's prompt that started it, and "" for a turn nothing of the
// daemon's did.
func (b *bridge) startRun(message string, blocks []json.RawMessage, prompt, input string) {
	b.beginRun(prompt)
	b.step(message, blocks, input)
}

// step sends one user message under the identity supplied by its caller.
func (b *bridge) step(message string, blocks []json.RawMessage, input string) {
	b.native = nativeStep{uuid: input}
	b.writeUser(message, blocks, input)
}

func (b *bridge) stepping() bool { return b.native.uuid != "" }

// fromClaude acts on one stream-json line of Claude Code's.
func (b *bridge) fromClaude(line []byte) {
	var head struct {
		Type             string          `json:"type"`
		Subtype          string          `json:"subtype"`
		Message          json.RawMessage `json:"message"`
		IsReplay         bool            `json:"isReplay"`
		UUID             json.RawMessage `json:"uuid"`
		UserMessageUUID  json.RawMessage `json:"user_message_uuid"`
		UserMessageUUIDs json.RawMessage `json:"user_message_uuids"`
		NumTurns         json.RawMessage `json:"num_turns"`
		// ParentToolUseID names the tool call an assistant line of a subagent serves; a line of
		// the main conversation carries null ("Follow subagent messages" of Claude Code's headless
		// docs). A subagent can run on a model of its own, so its lines name no model of the worker.
		ParentToolUseID string   `json:"parent_tool_use_id"`
		RequestID       string   `json:"request_id"`
		IsError         bool     `json:"is_error"`
		Errors          []string `json:"errors"`
		CommandUUID     string   `json:"command_uuid"`
		State           string   `json:"state"`
		// TerminalReason is what a result says ended the turn: the prompt_result carries an
		// error only for the one value a provider failure takes, `api_error` (result). It is a
		// member of the result line itself, measured on the pinned Claude Code
		// (testdata/api-error-529.jsonl:5, testdata/refusal-turn.jsonl:5).
		TerminalReason string `json:"terminal_reason"`
		// APIErrorStatus is the HTTP status of the provider request a result failed on, read raw
		// because it is `null` on a result that did not fail
		// (testdata/background-turn.jsonl:12) and because a value of an unexpected shape must
		// cost the status alone: a result line the decode refused whole would be a turn whose
		// end the daemon never learns.
		APIErrorStatus json.RawMessage `json:"api_error_status"`
		// Model is what an init line names: the model the launch runs on (systemInit).
		Model    string `json:"model"`
		Response struct {
			RequestID string `json:"request_id"`
			Subtype   string `json:"subtype"`
		} `json:"response"`
	}
	if err := json.Unmarshal(line, &head); err != nil {
		b.log.Printf("ignoring a line from Claude Code that is not JSON (%d bytes)", len(line))
		return
	}
	switch head.Type {
	case "assistant":
		b.assistant(head.Message, head.ParentToolUseID != "")
	case "user":
		// A user message Claude Code took from stdin comes back marked isReplay; the others are
		// its own, which the bridge does not read: tool results.
		if head.IsReplay {
			b.echoed(decoded[string](head.UUID))
		}
	case "system":
		if head.Subtype == "init" {
			b.systemInit(head.Model, decoded[[]string](head.UserMessageUUIDs))
		}
	case "command_lifecycle":
		b.commandLifecycle(head.CommandUUID, head.State)
	case "control_request":
		b.log.Printf("refusing Claude Code's control request %s: the bridge serves none", head.RequestID)
		b.writeClaude(map[string]any{"type": "control_response", "response": map[string]string{
			"subtype": "error", "request_id": head.RequestID, "error": "the Legion Claude Code bridge serves no control request"}})
	case "control_response":
		b.controlResponse(head.Response.RequestID, head.Response.Subtype)
	case "result":
		b.result(resultLine{
			subtype:        head.Subtype,
			isError:        head.IsError,
			errors:         head.Errors,
			httpStatus:     decoded[int](head.APIErrorStatus),
			terminalReason: head.TerminalReason,
			users:          decoded[[]string](head.UserMessageUUIDs),
			numTurns:       decoded[int](head.NumTurns),
			user:           decoded[string](head.UserMessageUUID),
		})
	}
}

// resultLine is what the bridge reads of one `result` line: what ended the step or the turn, and
// how. subtype and errors make the failure text the pane shows (the message_end's errorMessage).
// providerFailed reads isError, terminalReason and subtype to decide whether that end was a
// provider failure. For a provider failure ending a turn the daemon's prompt started, that text
// and httpStatus also fill the prompt_result's error (shimwire.PromptError). No other end fills
// that error (result). terminalReason also says whether a stop's interrupt ended the step
// (interrupted).
type resultLine struct {
	subtype        string
	isError        bool
	errors         []string
	httpStatus     int
	terminalReason string
	users          []string
	user           string
	numTurns       int
}

// takes is the one rule that counts a result as Claude Code taking the step's input: a result of
// a turn that ran (num_turns above 0) whose user_message_uuids is exactly [uuid]. A result listing
// several inputs, or naming uuid only in user_message_uuid, does not count, and its step ends with
// errNotTaken: the input may have been taken, so this risks a duplicate rather than a loss.
func (res resultLine) takes(uuid string) bool {
	return uuid != "" && res.numTurns > 0 && len(res.users) == 1 && res.users[0] == uuid
}

// decoded is raw decoded as T, or T's zero value where raw is absent, null or of another type.
// Each identity and count field is decoded on its own, so an unexpected type costs that field,
// not the line's end.
func decoded[T any](raw json.RawMessage) T {
	var value T
	if json.Unmarshal(raw, &value) != nil {
		var zero T
		return zero
	}
	return value
}

// terminalAPIError and subtypeMaxTurns are the two members providerFailed reads, as Claude Code
// writes them: measured on 2.1.310, whose recordings these are, and the same in 2.1.311, the
// version both pins name, whose binary holds the same `terminal_reason` values. Measured, not
// guessed: every result the provider failed carries `terminal_reason` "api_error" — a 529's, a
// 429's, and a content filter's refusal, which is the one of the three that names no
// `api_error_status` (testdata/api-error-529.jsonl:5, testdata/api-error-429.jsonl:5,
// testdata/refusal-turn.jsonl:5).
const (
	terminalAPIError = "api_error"
	// subtypeMaxTurns is Claude Code's own end of a turn it ran out of turns in, which is no
	// provider failure: the provider took every request of that turn. No `result` line of the
	// Claude Code 2.1.310 refusal measurement carries this subtype, so what `terminal_reason` it
	// comes with is unmeasured, and it is excluded by name rather than by trusting a field
	// nothing has measured.
	subtypeMaxTurns = "error_max_turns"
)

// providerFailed is whether the provider failed the turn res ended, which is the one end the
// prompt_result carries an error for.
// A turn that ended any other way — Claude Code's own turn limit, a tool that failed — is a turn
// the daemon retires the task on, as a turn that ended well is. It is also what the turn's own
// outcome report carries (turnoutcome.go): a turn the agent worked to Claude Code's own cap, or
// one a tool failed in, is work the agent did, not a provider refusal, so its report is clean.
func providerFailed(res resultLine) bool {
	return res.isError && res.terminalReason == terminalAPIError && res.subtype != subtypeMaxTurns
}

// commandLifecycle attributes rows naming the current input to its step, without opening or
// closing an outside command block. The input's final row ends the step with the result of another
// turn held for it (nativeStep), unless the input was echoed. A turn that was still running when
// the step ended there goes on as one Claude Code started by itself, so its result is read inside
// a turn.
//
// Other commands' started rows open or replace a block owing one init and one result. A final row
// for that command closes the block and clears anything still owed. Writing our own input closes
// no block: a plugin command can still write its result after the new input arrives.
func (b *bridge) commandLifecycle(command, state string) {
	if command != "" && command == b.native.uuid {
		switch state {
		case "started":
			b.native.started = true
		case "completed", "cancelled", "discarded", "refused":
			b.native.ended = true
			if b.native.hasDeferred && !b.native.taken {
				running := b.foreignTurn
				b.finishStep(b.native.deferred, true)
				if running && b.turn == "" {
					b.log.Printf("Claude Code's turn of its own runs on after the step it ended")
					b.beginRun("")
				}
			}
		}
		return
	}
	switch {
	case state == "started":
		b.command, b.commandInit, b.commandResult = command, true, true
	case command == b.command && command != "":
		b.command, b.commandInit, b.commandResult = "", false, false
	}
}

// systemInit acts on an `init` line of Claude Code's, which it writes for a step of a turn, for a
// turn it starts by itself, during startup and inside a command's block. The init a command's
// `started` owes is that command's, which starts no turn: no prompt and no delivery asked for it,
// and a turn reported for it would be one the daemon never sees end. Once that one init is spent,
// the next is handled as any other again, so a `started` whose closing row was lost leaves every
// turn after it reported. An init during startup (holdingStartup: the seeding, or the wait for a
// resumed session's initialize answer) starts no turn either. During a turn already begun the
// init is that turn's: in a turn of the bridge's own, the bridge set that state when it wrote the
// user message, before this line came back. Otherwise it begins a turn Claude Code started by
// itself when a background task it had left running finished, a turn no step of the bridge's is
// open in, and the daemon is told of it as it is told of any other, so the background result is
// read inside a turn rather than after one the daemon thinks has ended.
//
// model is the model the line names, which is the model the launch runs on. The first init that
// names one, other than `<synthetic>`, tells the shim the launch's set model, once. A command's
// init counts too, since it names the launch's model.
func (b *bridge) systemInit(model string, users []string) {
	if !b.setModelNamed && model != "" && model != shimwire.SyntheticModel {
		b.setModelNamed = true
		b.emit(shimwire.LegionSetModel{Provider: "anthropic", ID: model})
	}
	if b.commandInit && !slices.Contains(users, b.native.uuid) {
		b.commandInit = false
		b.log.Printf("ignoring the init of the command Claude Code is running")
		return
	}
	if b.stepping() {
		if slices.Contains(users, b.native.uuid) || b.native.started && len(users) == 0 {
			b.native.initialized = true
			b.native.started = true
			if p := b.pendingStop; p != nil && p.retry {
				p.retry = false
				b.interrupt()
			}
		} else {
			b.foreignTurn = true
		}
	}
	if b.turn != "" || b.holdingStartup() {
		return
	}
	b.log.Printf("Claude Code started a turn of its own")
	b.beginRun("")
}

// contentBlock is one block of a stream-json message's content.
type contentBlock struct {
	Type  string          `json:"type"`
	Text  string          `json:"text"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

func blocksOf(message json.RawMessage) []contentBlock {
	var m struct {
		Content []contentBlock `json:"content"`
	}
	_ = json.Unmarshal(message, &m)
	return m.Content
}

// assistant shows each tool call of the message on the pane through the shim, and names the model
// that wrote the message as Oh My Pi's message_end does (message.provider and message.model), which
// is what the daemon records as the model that served a step. A message no model wrote names none:
// Claude Code marks its own answer to a provider's refusal `<synthetic>`
// (testdata/api-error-429.jsonl:4). A subagent's message names none either: the subagent runs
// beside the worker's conversation, possibly on another model, and the step's model is the
// worker's. Nothing else of the message is read: the phase machine runs in the pane's `legion` MCP
// server, driven by Claude Code's own hooks, and the bridge is transport.
//
// Claude Code writes one assistant line for each content block of a response, and each line has
// the response's id. testdata/background-turn.jsonl holds three responses in seven lines. So the
// shim is told of each response once, at its first line. A line with no id is a response of its
// own.
func (b *bridge) assistant(message json.RawMessage, subagent bool) {
	// One decode for both: an error leaves what did decode, as blocksOf's does, so the model a
	// message names is read even where its content is not a list of blocks.
	var m struct {
		Content []contentBlock `json:"content"`
		Model   string         `json:"model"`
		ID      string         `json:"id"`
	}
	_ = json.Unmarshal(message, &m)
	for _, block := range m.Content {
		if block.Type != "tool_use" {
			continue
		}
		args := block.Input
		if len(args) == 0 {
			args = json.RawMessage("{}")
		}
		b.emitRaw(map[string]any{"type": "tool_execution_start", "toolName": block.Name, "args": args})
	}
	if subagent {
		return
	}
	again := m.ID != "" && m.ID == b.lastResponse
	b.lastResponse = m.ID
	if !again && m.Model != "" && m.Model != shimwire.SyntheticModel {
		b.emitRaw(map[string]any{"type": "message_end", "message": map[string]any{
			"role": "assistant", "provider": "anthropic", "model": m.Model}})
	}
}

// echoed answers with nil the delivery whose native UUID an echo carries or a result takes
// (resultLine.takes). Identity survives hook text rewrites; the seed and daemon prompts are not
// deliveries.
func (b *bridge) echoed(uuid string) {
	if uuid != "" && uuid == b.native.uuid {
		b.native.started, b.native.taken = true, true
	}
	for i, d := range b.taking {
		if uuid != "" && d.uuid == uuid {
			if d.wakeID != "" {
				b.acceptedWakes[uuid] = struct{}{}
			}
			d.respond(nil)
			b.taking = slices.Delete(b.taking, i, i+1)
			return
		}
	}
}

// answerAll answers each of deliveries with err.
func answerAll(deliveries []delivery, err error) {
	for _, d := range deliveries {
		d.respond(err)
	}
}

// result ends a step, or the turn Claude Code started by itself. The seed's ends the seeding.
// With no stop pending, a queued Envoy delivery continues a turn the bridge stepped as its next
// step. With none queued, the turn ends. With a stop pending, the turn ends and the stop may
// withdraw captured person deliveries (withdrawForStop).
//
// Remaining accepted deliveries belong to a later turn. The oldest eligible one can start it
// and others can become its steps. A self-started turn ends at its result, with no step of the
// bridge's open in it.
//
// A step that ends with no take evidence (resultLine.takes, echoed) answers its delivery
// errNotTaken. A result naming the step's input belongs to that step even while an outside command
// still owes a result. Other results first satisfy that command's pending result. A result of
// another turn does not end the input's step: anotherTurnsResult reports it and holds it for the
// step. The seed's result releases startup before turn handling.
//
// The turn's outcome is the outcome of its newest own step (turnOwn), reported when the turn ends
// with the bridge's own sequence (turnoutcome.go): a step the provider failed is the turn
// refused, and a step that ran clears what an earlier failed one left, since the provider
// answered after all. A refusal before a queued delivery's step is not yet the turn's outcome.
//
// A delivery the loop has not taken cannot change an outcome already reported. This includes
// one in flight: written to the inbox but not yet taken from the loop's channel. If accepted,
// it belongs to a later turn and need not start that turn. It may join a turn a prompt already
// began. If a self-started init arrived first, the delivery waits for that turn's result.
//
// The bridge reports the turn it ended rather than waiting for in-flight input.
// Such a wait would hold every refused turn open for as long as the inbox might still speak.
// The daemon's count of refusals is of turns that ended.
//
// The turn's end also carries a prompt_result when a prompt of the daemon's ran in it (an unrun
// one is refused busy, finishStep), and that frame says whether the provider failed the turn
// (providerFailed). A result that ends a step and not the turn says nothing — the turn runs on —
// so a turn of several steps is answered once, when it ends (finishStep); another turn's result
// that ended a step was already reported as that turn's. A command's result ends neither, so it
// carries no prompt_result.
func (b *bridge) result(res resultLine) {
	if b.seeding {
		b.seeding = false
		if res.isError {
			b.log.Printf("the session's seed failed (%s: %s); the claim registers no transcript until one is written", res.subtype, strings.Join(res.errors, "; "))
		} else {
			b.log.Printf("seeded session %s as %q", b.cfg.SessionID, b.cfg.Title)
		}
		b.releaseStartup()
		return
	}
	matches := b.native.uuid != "" && (res.user == b.native.uuid || slices.Contains(res.users, b.native.uuid))
	if b.commandResult && !matches {
		b.commandResult = false
		b.log.Printf("ignoring the %s result of the command Claude Code is running", res.subtype)
		return
	}
	if b.turn == "" {
		b.log.Printf("ignoring a %s result outside any turn", res.subtype)
		return
	}
	// A hook may remove a fold before any echo; its ended state allows the consuming result to
	// finish the step. Before that state, an unrelated result must not decide this input.
	if b.stepping() && !matches && !b.native.ended && (res.user != "" || len(res.users) > 0 || !b.native.started) {
		b.anotherTurnsResult(res)
		return
	}
	if res.takes(b.native.uuid) {
		b.echoed(b.native.uuid)
	}
	b.finishStep(res, false)
}

// anotherTurnsResult reports the turn res ended, another input's or one Claude Code started by
// itself, shows its end on the pane (aborted when a Stop is pending, else its failure), and holds
// the first such result for the step (nativeStep).
func (b *bridge) anotherTurnsResult(res resultLine) {
	b.log.Printf("another turn's result subtype=%s user=%q users=%q errors=%q; native input %s waits", res.subtype, res.user, res.users, res.errors, b.native.uuid)
	refusal := ""
	if b.pendingStop != nil && res.interrupted() {
		b.emitRaw(map[string]any{"type": "message_end", "message": map[string]any{
			"role": "assistant", "stopReason": "aborted"}})
	} else if res.isError {
		_, refusal = b.showFailure(res)
	}
	// The turn's own newest result came before this one, so its report is numbered first
	// (turnReports.reserve): a clean step that ended before another turn's failure must not end
	// the run that failure is part of.
	if b.hasTurnOwn && b.turnOwn.sequence == 0 {
		b.turnOwn.sequence = b.reports.reserve()
	}
	b.reports.turnEnded(0, refusal, res.httpStatus, false)
	b.foreignTurn = false
	if !b.native.hasDeferred {
		b.native.deferred, b.native.hasDeferred = res, true
	}
}

// showFailure puts a failed result on the pane as Oh My Pi reports a failed step, the assistant
// message that ends it with stopReason "error", and logs it. It returns the failure's words, and
// the same words as refusal where the provider failed the turn (providerFailed): what the turn's
// report carries. The daemon reads neither the frame nor the log; it counts the report.
func (b *bridge) showFailure(res resultLine) (failure, refusal string) {
	failure = "Claude Code: " + res.subtype + " " + strings.Join(res.errors, "; ")
	if providerFailed(res) {
		refusal = failure
		b.log.Printf("the turn failed: %s", failure)
	} else {
		b.log.Printf("the turn failed, for a reason that is not the provider failing it, so it counts toward no run of refusals: %s", failure)
	}
	b.emitRaw(map[string]any{"type": "message_end", "message": map[string]any{
		"role": "assistant", "stopReason": "error", "errorMessage": failure}})
	return failure, refusal
}

// finishStep ends the step with res. reported says res is another turn's result whose turn
// anotherTurnsResult already showed and reported, so neither is repeated here and res does not
// replace turnOwn, from which the turn's end is reported.
func (b *bridge) finishStep(res resultLine, reported bool) {
	stepped := b.stepping()
	b.native = nativeStep{}
	b.foreignTurn = false
	pending := b.pendingStop != nil
	aborted := pending && res.interrupted()
	stopOutcome := "nothing"
	var withdrawn []string
	// A result that ends the step before the interrupt takes it stops the turn only where the
	// turn would have gone on: in a turn the bridge stepped, the queued delivery would have been
	// the next step, and the turn ends here instead. A turn Claude Code started by itself ends
	// here with or without the stop, and its queue starts the next turn, so the stop is nothing
	// and the queue stays as it is.
	if pending && (aborted || stepped && len(b.queue) > 0) {
		stopOutcome = "stopped"
		withdrawn = b.withdrawForStop(aborted)
	}
	answerAll(b.taking, errNotTaken)
	b.taking = nil
	if !reported {
		own := ownResult{res: res}
		if aborted {
			b.emitRaw(map[string]any{"type": "message_end", "message": map[string]any{
				"role": "assistant", "stopReason": "aborted"}})
		} else if res.isError {
			own.failure, own.refusal = b.showFailure(res)
		}
		b.turnOwn, b.hasTurnOwn = own, true
	}
	if b.promptRun != "" && !b.hasTurnOwn {
		// The prompt ran no step of its own. Refuse it busy before continuing with any queued
		// Send or emitting agent_end (which clears stream.Conn's acknowledged prompt), so no
		// later Send completes this task and the daemon sends it again once the turn ends.
		b.respond(shimwire.Response{ID: b.promptRun, Command: shimwire.TypePrompt, Success: false, Error: busyWords,
			Code: shimwire.CodeSessionBusy})
		b.promptRun = ""
	}
	if !pending && stepped && len(b.queue) > 0 {
		b.sendQueued()
		return
	}
	own, ran := b.turnOwn, b.hasTurnOwn
	b.turnOwn, b.hasTurnOwn = ownResult{}, false
	b.emit(shimwire.AgentEnd{})
	// The turn is the daemon's prompt's while promptRun names it, which the prompt_result below
	// says to the daemon; a turn with none ran no prompt of the daemon's, and its report alone is
	// what the daemon judges it by (turnReports).
	var sequence uint64
	if ran {
		sequence = b.reports.turnEnded(own.sequence, own.refusal, own.res.httpStatus, b.promptRun != "")
	}
	if prompt := b.promptRun; prompt != "" {
		b.promptRun = ""
		// The turn that ran the daemon's prompt is over, and this is what says it was that
		// prompt's: an agent_end names no prompt, and a turn Claude Code started by itself
		// when a background task finished ends with one just like it.
		//
		// A turn the provider failed says so here as Oh My Pi does, in the frame's error
		// object: a prompt_result without one is a turn that ended, which the daemon retires
		// the task on. Only a provider failure carries one (providerFailed). The daemon
		// classifies the error this frame carries (supervise's providerErrored): where the
		// error can clear, the daemon keeps the task and sends it to the same session again
		// after a wait, and where it cannot, the claim fails, so not every error here is sent
		// again. A turn Claude Code's own limit ended, or one a tool failed in, is work the
		// agent did and no provider's fault, so it carries no error, and the daemon counts
		// neither as a provider-error turn. The message is Claude Code's own words, the same
		// the message_end above carries, and the status is the one Claude Code named in
		// api_error_status, zero when it named none — a content filter's refusal names none
		// (testdata/refusal-turn.jsonl:5). Retryable stays false: the daemon decides from
		// the status alone (supervise's classifyProviderError).
		//
		// The prompt ran (an unrun one was refused busy above). A Stop that ends the turn on a
		// held interrupted result answers it aborted whatever its own steps answered (aborted is
		// read from the result that ended this step); otherwise its newest own step answers it.
		status := shimwire.PromptStatusCompleted
		if aborted || own.res.interrupted() {
			status = "aborted"
		} else if own.res.isError {
			status = "error"
		}
		result := shimwire.PromptResult{ID: prompt, AgentInvoked: true, Status: status, TurnSequence: sequence}
		if !aborted && providerFailed(own.res) {
			result.Error = &shimwire.PromptError{Message: own.failure, HTTPStatus: own.res.httpStatus}
		}
		b.emit(result)
	}
	b.answerStop(stopOutcome, withdrawn, nil)
	b.turn = ""
	b.publishTurn()
	if len(b.queue) > 0 {
		b.sendQueued()
	}
}

// writeUser preserves native content blocks and writes uuid, which replay echoes, command
// lifecycle rows and result membership name, so none of them is matched by text. The seed passes
// no uuid, keeping its lifecycle outside turn and step bookkeeping.
//
// A user message of the bridge's own closes no command's block: the command runs on, and writes
// its own result whether or not Claude Code has read this message first. Closing it here would
// leave that result ending this message's step — the delivery the step carried answered
// errNotTaken and sent to the agent a second time, a prompt answered with its prompt_result
// before its turn had run — and a person's `/compact` runs for 6 to 29 s, long enough for a
// delivery or the daemon's prompt to arrive inside the block. A block is closed by a row of its
// own command_uuid in any state but `started` (commandLifecycle).
func (b *bridge) writeUser(text string, blocks []json.RawMessage, uuid string) {
	content := any([]map[string]string{{"type": "text", "text": text}})
	if len(blocks) > 0 {
		content = blocks
	}
	line := map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": content}}
	if uuid != "" {
		line["uuid"] = uuid
	}
	b.writeClaude(line)
}

// writeClaude queues v for Claude Code as one stream-json line.
func (b *bridge) writeClaude(v any) {
	line, err := json.Marshal(v)
	if err != nil {
		b.log.Printf("could not write to Claude Code: %v", err)
		return
	}
	b.toClaude.put(append(line, '\n'), "")
}

func (b *bridge) respond(r shimwire.Response) { b.emit(r) }

// emit queues f for the shim, encoded and checked as shimwire's Writer writes a frame.
func (b *bridge) emit(f shimwire.Frame) {
	if err := b.frames.WriteFrame(f); err != nil {
		b.log.Printf("could not write a %s frame to the shim: %v", f.FrameType(), err)
		return
	}
	b.toShim.put(b.encoded.take(), f.FrameType())
}

// emitRaw queues v for the shim as one frame line; a line over the frame limit is a pane summary
// the shim goes without.
func (b *bridge) emitRaw(v map[string]any) {
	line, err := json.Marshal(v)
	if err == nil {
		err = b.frames.WriteLine(line)
	}
	switch {
	case err == nil:
		b.toShim.put(b.encoded.take(), "")
	case !errors.Is(err, shimwire.ErrLineTooLong):
		b.log.Printf("could not write to the shim: %v", err)
	}
}

// lineCopy is where frames writes each line it encodes: a copy of the line, which take hands over
// for the shim's queue to own.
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
