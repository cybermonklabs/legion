package claudebridge

import (
	"bufio"
	"bytes"
	"cmp"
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
	Grace        = 3 * time.Second
	drainTimeout = 500 * time.Millisecond
	flushTimeout = 500 * time.Millisecond
	busyWords    = "Agent is already processing a turn; the Claude Code bridge takes a prompt only between turns"
)

var (
	graceBound        = Grace
	drainTimeoutBound = drainTimeout
	flushTimeoutBound = flushTimeout
)

func init() {
	programbound.Register(&graceBound, &drainTimeoutBound, &flushTimeoutBound)
}

var (
	errClaudeExited = errors.New("Claude Code has exited")
	errNotTaken     = errors.New("Claude Code ended the step without taking the delivery")
)

type event struct {
	daemon   []byte
	delivery *delivery
	stop     *stopRequest
	watch    *turnWatch
	unwatch  *turnWatch
}

type delivery struct {
	id         string
	uuid       string
	message    string
	repeats    string
	content    string
	blocks     []json.RawMessage
	carried    string
	answer     chan<- InboxAnswer
	stopped    bool
	started    bool
	echoed     bool
	correlated bool
	place      *correlation
	late       bool
}

func (d delivery) first() string { return cmp.Or(d.repeats, d.uuid) }

type issuedInput struct {
	first                       string
	confirmed, started, dropped bool
}

type firstInput struct {
	received bool
	stop     string
}

type nativeStep struct {
	uuid                                                      string
	acknowledged, started, initialized, ended, dropped, taken bool
	echoed                                                    bool
	deferred                                                  resultLine
	hasDeferred                                               bool
}

type ownResult struct {
	res              resultLine
	failure, refusal string
	sequence         uint64
}

type bridge struct {
	cfg              Config
	ctx              context.Context
	log              *log.Logger
	toShim, toClaude *output
	frames           *shimwire.Writer
	encoded          lineCopy

	seeding bool
	held    [][]byte

	turn                       string
	native                     nativeStep
	foreignTurn                bool
	initializeBound            <-chan time.Time
	startupErr                 error
	claudeExited               bool
	pendingStop                *turnStop
	interrupts                 uint64
	watches                    map[*turnWatch]struct{}
	reports                    *turnReports
	promptRun                  string
	turnCarried                string
	turnOwn                    ownResult
	hasTurnOwn                 bool
	command                    string
	commandInit, commandResult bool
	queue, taking, unsettled   []delivery
	issued                     map[string]issuedInput
	firsts                     map[string]firstInput
	lastResponse               string
	setModelNamed              bool
	heldBack                   bool
}

// SessionVariable tells Claude Code which session this bridge started, so that claude-envoy knows whose input only the bridge
// writes (packages/claude-envoy/hooks/session-hook.ts). A claude that an agent starts inherits it, and compares it with its own id.
const SessionVariable = "LEGION_CLAUDE_BRIDGE_SESSION"

func Run(ctx context.Context, cfg Config) (int, error) {
	logOut := cfg.Log
	if logOut == nil {
		logOut = io.Discard
	}
	b := &bridge{cfg: cfg, ctx: ctx, log: log.New(redact.Writer(logOut), "[claude-bridge] ", 0)}
	b.frames = shimwire.NewWriter(&b.encoded)
	b.reports = startTurnReports(cfg, b.log)
	stop := make(chan struct{})
	defer close(stop)
	b.toShim = newOutput("the shim", cfg.Stdout, stop, b.log)
	events := make(chan event)
	inboxStop := make(chan struct{})
	inbox, err := listenInbox(cfg.TempDir, events, inboxStop, cfg.clock(), b.log)
	if err != nil {
		return 1, err
	}
	closeInbox := sync.OnceFunc(func() {
		close(inboxStop)
		inbox.close()
	})
	defer closeInbox()

	cmd := exec.Command(cfg.Argv[0], cfg.Argv[1:]...)
	cmd.Env = append(slices.Clone(cfg.Env), InboxVariable+"="+inbox.path, InboxStopVariable+"="+inbox.path, SessionVariable+"="+cfg.SessionID)
	if cfg.PreparedHarness != nil {
		cmd.ExtraFiles = []*os.File{cfg.PreparedHarness}
	}
	cmd.Stderr = logOut
	setParentDeathSignal(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return 1, fmt.Errorf("start %s: %w", cfg.Argv[0], err)
	}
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
	err = cmd.Start()
	if cfg.PreparedHarness != nil {
		_ = cfg.PreparedHarness.Close()
	}
	if err != nil {
		_ = stdout.Close()
		_ = childStdout.Close()
		return 1, fmt.Errorf("start %s: %w", cfg.Argv[0], err)
	}
	_ = childStdout.Close()
	b.log.Printf("started %s (pid %d) for session %s", cfg.Argv[0], cmd.Process.Pid, cfg.SessionID)
	b.toClaude = newOutput("Claude Code", stdin, stop, b.log)
	stalled := make(chan struct{})
	b.toClaude.limit, b.toClaude.full = claudeQueueLength, func() { close(stalled) }

	claudeLines, pipeEnded := make(chan []byte), make(chan struct{})
	go claudeOut.read(func(line []byte) bool { return send(claudeLines, stop, line) }, func() {
		_ = stdout.Close()
		close(pipeEnded)
	})
	inputEnded, claudeExited := make(chan struct{}), make(chan struct{})
	go readLines(cfg.Stdin, func(line []byte) bool { return send(events, stop, event{daemon: line}) },
		func() { close(inputEnded) })
	var status int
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
		if b.startupErr != nil {
			_ = cmd.Process.Kill()
			<-claudeExited
			return 1, b.startupErr
		}
		if !claudeDone && b.claudeExited && drained == nil {
			b.log.Printf("Claude Code exited with status %d", status)
			claudeDone = true
		}
		if claudeDone {
			answerAll(b.taking, errClaudeExited)
			answerAll(b.unsettled, errClaudeExited)
			answerAll(b.queue, errClaudeExited)
			b.taking, b.unsettled, b.queue = nil, nil, nil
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
			b.initializeExpired()
		case <-claudeSettled:
		case <-b.toShim.wrote:
			b.toShim.written()
		case <-b.toClaude.wrote:
			b.toClaude.written()
		case ev := <-events:
			switch {
			case claudeDone:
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

func send[T any](ch chan<- T, stop <-chan struct{}, v T) bool {
	select {
	case ch <- v:
		return true
	case <-stop:
		return false
	}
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

func exitStatus(state *os.ProcessState) int {
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	return state.ExitCode()
}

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

func (b *bridge) prompt(p shimwire.Prompt) {
	if p.TaskLaunch != nil {
		if err := b.reports.checkTaskDelivery(b.ctx, p.DeliveryID, *p.TaskLaunch); err != nil {
			b.respond(shimwire.Response{ID: p.ID, Command: shimwire.TypePrompt, Success: false, Error: err.Error()})
			return
		}
	}
	b.respond(shimwire.Response{ID: p.ID, Command: shimwire.TypePrompt, Success: true})
	if b.turn != "" {
		b.respond(shimwire.Response{ID: p.ID, Command: shimwire.TypePrompt, Success: false, Error: busyWords,
			Code: shimwire.CodeSessionBusy})
		return
	}
	b.startRun(p.Message, nil, p.ID, uuid.NewString())
}

func (b *bridge) holdsInput(uuid string) bool {
	if uuid == "" {
		return false
	}
	_, issued := b.issued[uuid]
	return issued || slices.ContainsFunc(b.queue, func(d delivery) bool { return d.uuid == uuid })
}

func (b *bridge) deliver(d delivery) {
	if b.holdsInput(d.uuid) {
		b.log.Printf("Envoy delivery %s repeats input %s", d.id, d.uuid)
		d.refuse(codeRepeatPending, "the bridge already has input "+d.uuid)
		return
	}
	if d.uuid != "" {
		first := firstInput{received: true}
		if known := b.firsts[d.uuid]; !known.received {
			first.stop = known.stop
		}
		b.noteFirst(d.uuid, first)
	}
	if b.refuseRepeat(d) || b.joinHeldCopy(d) {
		return
	}
	b.queue = append(b.queue, d)
	if b.turn != "" || b.holdingStartup() {
		b.log.Printf("Envoy delivery %s waits for the next step", d.id)
		return
	}
	b.log.Printf("Envoy delivery %s starts a turn", d.id)
	b.sendQueued()
}

func (b *bridge) noteFirst(uuid string, first firstInput) {
	if b.firsts == nil {
		b.firsts = make(map[string]firstInput)
	}
	b.firsts[uuid] = first
}

func (b *bridge) joinHeldCopy(d delivery) bool {
	first := d.first()
	if first == "" {
		return false
	}
	same := func(held delivery) bool { return held.first() == first }
	for _, held := range [][]delivery{b.taking, b.queue, b.unsettled} {
		i := slices.IndexFunc(held, same)
		if i < 0 {
			continue
		}
		earlier := &held[i]
		if d.repeats == "" {
			b.log.Printf("Envoy delivery %s comes after its later copy %s", d.id, earlier.id)
			d.refuse(codeRepeatPending, "the bridge already has a later copy of the message")
			return true
		}
		b.log.Printf("Envoy delivery %s takes the place of %s", d.id, earlier.id)
		earlier.refuse(codeRepeatPending, "a later copy of the message took its place")
		earlier.id, earlier.answer, earlier.correlated = d.id, d.answer, d.correlated
		earlier.place, earlier.late = d.place, false
		if slices.ContainsFunc(b.unsettled, same) {
			earlier.giveBackPlace()
		}
		return true
	}
	return false
}

func (b *bridge) refuseRepeat(d delivery) bool {
	first := d.first()
	if first == "" {
		return false
	}
	for _, given := range b.issued {
		if given.first == first && given.confirmed {
			b.log.Printf("Envoy delivery %s repeats a message that Claude Code confirmed", d.id)
			d.refuse(codeRepeatPending, "Claude Code already confirmed this message")
			return true
		}
	}
	if code := b.firsts[first].stop; code != "" {
		b.log.Printf("Envoy delivery %s repeats a message that a stop answered as %s", d.id, code)
		d.refuse(code, "an earlier stop already answered this message")
		return true
	}
	return false
}

func (b *bridge) sendQueued() {
	d := b.queue[0]
	first := d.first()
	if d.uuid == "" {
		d.uuid = uuid.NewString()
	}
	if first != "" {
		if b.issued == nil {
			b.issued = make(map[string]issuedInput)
		}
		b.issued[d.uuid] = issuedInput{first: first}
	}
	b.queue[0] = delivery{}
	b.queue = b.queue[1:]
	b.taking = append(b.taking, d)
	if b.turn != "" {
		b.step(d.content, d.blocks, d.uuid)
	} else {
		b.startRun(d.content, d.blocks, "", d.uuid)
	}
	if d.carried != "" {
		b.turnCarried = d.carried
	}
}

func (b *bridge) beginRun(prompt string) {
	var id [16]byte
	_, _ = rand.Read(id[:])
	b.turn, b.promptRun, b.turnOwn, b.hasTurnOwn, b.turnCarried = hex.EncodeToString(id[:]), prompt, ownResult{}, false, ""
	b.emit(shimwire.AgentStart{})
	b.publishTurn()
}

func (b *bridge) startRun(message string, blocks []json.RawMessage, prompt, input string) {
	b.beginRun(prompt)
	b.step(message, blocks, input)
}

func (b *bridge) step(message string, blocks []json.RawMessage, input string) {
	b.native = nativeStep{uuid: input}
	b.writeUser(message, blocks, input)
}

func (b *bridge) stepping() bool { return b.native.uuid != "" }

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
		ParentToolUseID  string          `json:"parent_tool_use_id"`
		RequestID        string          `json:"request_id"`
		IsError          bool            `json:"is_error"`
		Errors           []string        `json:"errors"`
		CommandUUID      string          `json:"command_uuid"`
		State            string          `json:"state"`
		TerminalReason   string          `json:"terminal_reason"`
		APIErrorStatus   json.RawMessage `json:"api_error_status"`
		Model            string          `json:"model"`
		Response         struct {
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
		if b.preparedResume() && b.initializeBound != nil && head.IsError {
			b.startupErr = errors.New("Claude Code could not resume the recorded session")
			return
		}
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

func (res resultLine) names(uuid string) bool {
	return uuid != "" && (res.user == uuid || slices.Contains(res.users, uuid))
}

func (res resultLine) takes(uuid string) bool {
	return uuid != "" && res.numTurns > 0 && len(res.users) == 1 && res.users[0] == uuid
}

func decoded[T any](raw json.RawMessage) T {
	var value T
	if json.Unmarshal(raw, &value) != nil {
		var zero T
		return zero
	}
	return value
}

const (
	terminalAPIError = "api_error"
	subtypeMaxTurns  = "error_max_turns"
)

func providerFailed(res resultLine) bool {
	return res.isError && res.terminalReason == terminalAPIError && res.subtype != subtypeMaxTurns
}

func (b *bridge) noteLifecycle(input, state string) {
	given, issued := b.issued[input]
	if !issued || given.started {
		return
	}
	switch state {
	case "started":
		given.started = true
	case "cancelled", "discarded", "refused":
		given.dropped = true
	default:
		return
	}
	b.issued[input] = given
	first := b.firsts[given.first]
	if first.stop == codeNotKnown && !b.mayRun(delivery{repeats: given.first}) {
		first.stop = codeWithdrawn
		b.noteFirst(given.first, first)
	}
}

func (b *bridge) openLifecycle(input, state string) {
	i := slices.IndexFunc(b.unsettled, func(d delivery) bool { return d.uuid == input })
	if i < 0 {
		return
	}
	d := &b.unsettled[i]
	switch state {
	case "started":
		if b.turn == "" && d.echoed && !d.started {
			b.log.Printf("Claude Code still has the input of Envoy delivery %s", d.id)
			b.taking = append(b.taking, *d)
			b.unsettled = slices.Delete(b.unsettled, i, i+1)
			b.beginRun("")
			b.native = nativeStep{uuid: input, echoed: true}
			return
		}
		d.started = true
	case "completed":
		d.started = true
		if d.echoed {
			b.confirmOpen(i)
		}
	case "cancelled", "discarded", "refused":
		b.dropUnsettled(input)
	}
}

func (b *bridge) confirmOpen(i int) {
	d := b.unsettled[i]
	if given, issued := b.issued[d.uuid]; issued {
		given.confirmed = true
		b.issued[d.uuid] = given
	}
	d.respond(nil)
	b.unsettled = slices.Delete(b.unsettled, i, i+1)
}

func (b *bridge) commandLifecycle(command, state string) {
	b.noteLifecycle(command, state)
	b.openLifecycle(command, state)
	if command != "" && command == b.native.uuid {
		b.native.acknowledged = true
		switch state {
		case "started":
			b.start()
		case "completed", "cancelled", "discarded", "refused":
			b.native.ended, b.native.dropped = true, state != "completed"
			if b.native.hasDeferred && !b.native.taken && !(b.native.started && b.native.echoed) {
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
			b.start()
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

type contentBlock struct {
	Type  string          `json:"type"`
	Text  string          `json:"text"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

func (b *bridge) assistant(message json.RawMessage, subagent bool) {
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

func (b *bridge) start() {
	b.native.started = true
	b.noteLifecycle(b.native.uuid, "started")
	if i := slices.IndexFunc(b.taking, func(d delivery) bool { return d.uuid == b.native.uuid }); i >= 0 {
		b.taking[i].started = true
	}
}

func (b *bridge) dropUnsettled(input string) {
	i := slices.IndexFunc(b.unsettled, func(d delivery) bool { return d.uuid == input && !d.started })
	if i < 0 {
		return
	}
	b.unsettled[i].respond(errNotTaken)
	b.unsettled = slices.Delete(b.unsettled, i, i+1)
}

func (b *bridge) echoed(uuid string) {
	if uuid == "" {
		return
	}
	named := func(d delivery) bool { return d.uuid == uuid }
	if i := slices.IndexFunc(b.unsettled, named); i >= 0 {
		b.unsettled[i].echoed = true
		if b.unsettled[i].started {
			b.confirmOpen(i)
		}
		return
	}
	own, taking := uuid == b.native.uuid, slices.IndexFunc(b.taking, named)
	correlated := taking >= 0 && b.taking[taking].correlated
	given, issued := b.issued[uuid]
	replayOnly := own && given.first == uuid && !b.native.acknowledged && !b.native.started
	if own && correlated && !b.native.started && !replayOnly {
		b.native.echoed, b.taking[taking].echoed = true, true
		return
	}
	if issued && !replayOnly && (own || given.started) {
		given.confirmed = true
		b.issued[uuid] = given
	}
	if own {
		b.native.taken = true
		b.native.started = b.native.started || !correlated
	}
	stopTells := replayOnly && correlated && b.pendingStop != nil && b.taking[taking].stopped && b.taking[taking].message != ""
	if taking >= 0 && !stopTells {
		d := b.taking[taking]
		b.taking = slices.Delete(b.taking, taking, taking+1)
		if replayOnly {
			d.refuse(codeRepeatPending, "Claude Code only echoed input "+uuid)
		} else {
			d.respond(nil)
		}
		if replayOnly && correlated {
			d.answer, d.place, d.late, d.echoed = nil, nil, true, true
			b.unsettled = append(b.unsettled, d)
		}
	}
	if !replayOnly {
		return
	}
	b.native.ended = true
	if !b.foreignTurn {
		b.finishStep(b.native.deferred, true)
	}
}

func answerAll(deliveries []delivery, err error) {
	for _, d := range deliveries {
		d.respond(err)
	}
}

func (b *bridge) endTaking(dropped, completed bool) {
	for _, d := range b.taking {
		switch {
		case dropped || !d.correlated:
			d.respond(errNotTaken)
		case completed && d.echoed:
			d.respond(nil)
		default:
			b.log.Printf("Envoy delivery %s stays open: Claude Code ended its step without saying whether it took it", d.id)
			d.started = d.started || completed
			d.giveBackPlace()
			b.unsettled = append(b.unsettled, d)
		}
	}
	b.taking = nil
}

func (b *bridge) result(res resultLine) {
	if b.seeding {
		b.seeding = false
		if b.cfg.PreparedHarness != nil && res.isError {
			b.startupErr = errors.New("Claude Code could not seed the fresh session")
			return
		}
		if res.isError {
			b.log.Printf("the session's seed failed (%s: %s); the claim registers no transcript until one is written", res.subtype, strings.Join(res.errors, "; "))
		} else {
			if b.cfg.PreparedHarness != nil {
				b.initialized()
			}
			b.log.Printf("seeded session %s as %q", b.cfg.SessionID, b.cfg.Title)
		}
		b.releaseStartup()
		return
	}
	if res.numTurns > 0 {
		b.ran(res)
	}
	matches := res.names(b.native.uuid)
	if b.commandResult && !matches {
		b.commandResult = false
		b.log.Printf("ignoring the %s result of the command Claude Code is running", res.subtype)
		return
	}
	if b.turn == "" {
		b.log.Printf("ignoring a %s result outside any turn", res.subtype)
		return
	}
	if b.stepping() && !matches && !b.native.ended && (res.user != "" || len(res.users) > 0 || !b.native.started) {
		b.anotherTurnsResult(res)
		return
	}
	if matches && res.numTurns > 0 {
		b.start()
	}
	if res.takes(b.native.uuid) || matches && res.numTurns > 0 && b.native.echoed {
		b.echoed(b.native.uuid)
	}
	b.finishStep(res, false)
}

func (b *bridge) ran(res resultLine) {
	b.noteLifecycle(res.user, "started")
	for _, input := range res.users {
		b.noteLifecycle(input, "started")
	}
	for i := len(b.unsettled) - 1; i >= 0; i-- {
		d := &b.unsettled[i]
		if !res.names(d.uuid) {
			continue
		}
		d.started = true
		if d.echoed || res.takes(d.uuid) {
			b.confirmOpen(i)
		}
	}
}

func (b *bridge) anotherTurnsResult(res resultLine) {
	b.log.Printf("another turn's result subtype=%s user=%q users=%q errors=%q; native input %s waits", res.subtype, res.user, res.users, res.errors, b.native.uuid)
	refusal := ""
	if b.pendingStop != nil && res.interrupted() {
		b.emitRaw(map[string]any{"type": "message_end", "message": map[string]any{
			"role": "assistant", "stopReason": "aborted"}})
	} else if res.isError {
		_, refusal = b.showFailure(res)
	}
	if b.hasTurnOwn && b.turnOwn.sequence == 0 {
		b.turnOwn.sequence = b.reports.reserve()
	}
	b.reports.turnEnded(0, refusal, res.httpStatus, false, "")
	b.foreignTurn = false
	if !b.native.hasDeferred {
		b.native.deferred, b.native.hasDeferred = res, true
	}
}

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

func (b *bridge) finishStep(res resultLine, reported bool) {
	stepped := b.stepping()
	dropped := b.native.dropped && !b.native.started
	completed := b.native.ended && !b.native.dropped
	echoed := b.native.echoed && completed
	if given, issued := b.issued[b.native.uuid]; issued {
		given.confirmed, given.dropped = given.confirmed || echoed, dropped
		b.issued[b.native.uuid] = given
	}
	b.native = nativeStep{}
	b.foreignTurn = false
	pending := b.pendingStop != nil
	aborted := pending && res.interrupted()
	stopOutcome, withdrawn := b.settleStop(dropped, aborted, stepped)
	b.endTaking(dropped, completed)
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
	var sequence uint64
	if ran {
		carried := ""
		if b.promptRun == "" {
			carried = b.turnCarried
		}
		sequence = b.reports.turnEnded(own.sequence, own.refusal, own.res.httpStatus, b.promptRun != "", carried)
	}
	if prompt := b.promptRun; prompt != "" {
		b.promptRun = ""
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

func (b *bridge) writeClaude(v any) {
	line, err := json.Marshal(v)
	if err != nil {
		b.log.Printf("could not write to Claude Code: %v", err)
		return
	}
	b.toClaude.put(append(line, '\n'), "")
}

func (b *bridge) respond(r shimwire.Response) { b.emit(r) }

func (b *bridge) emit(f shimwire.Frame) {
	if err := b.frames.WriteFrame(f); err != nil {
		b.log.Printf("could not write a %s frame to the shim: %v", f.FrameType(), err)
		return
	}
	b.toShim.put(b.encoded.take(), f.FrameType())
}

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
