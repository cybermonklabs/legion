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
	id      string
	uuid    string
	message string
	content string
	blocks  []json.RawMessage
	answer  chan<- InboxAnswer
}

type nativeStep struct {
	uuid                               string
	initModel                          string
	started, initialized, ended, taken bool
	deferred                           resultLine
	hasDeferred                        bool
}

// ownResult is a result that ended one of the turn's own steps, with the provider refusal shown
// for it at that step. sequence is the report number reserved for it when another turn's result
// was reported after it (anotherTurnsResult), and 0 until then.
type ownResult struct {
	res      resultLine
	refusal  string
	sequence uint64
}

type bridge struct {
	cfg              Config
	log              *log.Logger
	toShim, toClaude *output
	frames           *shimwire.Writer
	encoded          lineCopy

	// Startup queues deliveries until the fresh session's `/rename` result or the resumed
	// session's initialize answer (or timeout). Neither is a turn.
	seeding bool

	turn                       string
	native                     nativeStep
	foreignTurn                bool
	initializeBound            <-chan time.Time
	claudeExited               bool
	pendingStop                *turnStop
	interrupts                 uint64
	watches                    map[*turnWatch]struct{}
	reports                    *turnReports
	turnOwn                    ownResult
	hasTurnOwn                 bool
	command                    string
	commandInit, commandResult bool
	queue, taking              []delivery
	lastResponse               string
	answeredModel              string
	setModelNamed              bool
	heldBack                   bool
}

func Run(ctx context.Context, cfg Config) (int, error) {
	logOut := cfg.Log
	if logOut == nil {
		logOut = io.Discard
	}
	b := &bridge{cfg: cfg, log: log.New(redact.Writer(logOut), "[claude-bridge] ", 0)}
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
	cmd.Env = append(slices.Clone(cfg.Env), InboxVariable+"="+inbox.path, InboxStopVariable+"="+inbox.path)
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
	if err := cmd.Start(); err != nil {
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

// fromDaemon answers one frame the shim forwarded: the two RPC commands the bridge answers itself
// (negotiate_protocol and get_state), and a refusal for any other request that names an id. A task
// reaches Claude Code through the inbox as an Envoy delivery (deliver), never as a frame here.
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
		streaming := b.turn != ""
		// Only the bounded initialize wait can defer the daemon's take check; seeding has no such deadline.
		data, _ := json.Marshal(shimwire.StateData{IsStreaming: &streaming, StartupHold: b.initializeBound != nil})
		b.respond(shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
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

func (b *bridge) deliver(d delivery) {
	b.queue = append(b.queue, d)
	if b.turn != "" || b.holdingStartup() {
		b.log.Printf("Envoy delivery %s waits for the next step", d.id)
		return
	}
	b.log.Printf("Envoy delivery %s starts a turn", d.id)
	b.sendQueued()
}

func (b *bridge) sendQueued() {
	d := b.queue[0]
	d.uuid = uuid.NewString()
	b.queue[0] = delivery{}
	b.queue = b.queue[1:]
	b.taking = append(b.taking, d)
	if b.turn != "" {
		b.step(d.content, d.blocks, d.uuid)
		return
	}
	b.startRun(d.content, d.blocks, d.uuid)
}

// beginRun marks a turn running and tells the daemon it began. The turn begins with no refusal
// against it: what the provider said about an earlier turn is not this turn's outcome.
func (b *bridge) beginRun() {
	var id [16]byte
	_, _ = rand.Read(id[:])
	b.turn, b.turnOwn, b.hasTurnOwn = hex.EncodeToString(id[:]), ownResult{}, false
	b.emit(shimwire.AgentStart{})
	b.publishTurn()
}

// startRun tells the daemon a turn of the bridge's own starts and sends its first message.
func (b *bridge) startRun(message string, blocks []json.RawMessage, input string) {
	b.beginRun()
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

// provider failure. terminalReason also says whether a stop's interrupt ended the step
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

// turn's outcome report carries as refused.
func providerFailed(res resultLine) bool {
	return res.isError && res.terminalReason == terminalAPIError && res.subtype != subtypeMaxTurns
}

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
					b.beginRun()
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

// `started` owes is that command's, which starts no turn: no delivery asked for it,
func (b *bridge) systemInit(model string, users []string) {
	namesModel := model != "" && model != shimwire.SyntheticModel
	if !b.setModelNamed && namesModel {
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
			if namesModel {
				b.native.initModel = model
			}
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
	b.beginRun()
}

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
	if m.Model != "" && m.Model != shimwire.SyntheticModel {
		b.answeredModel = m.Model
	}
	if !again && m.Model != "" && m.Model != shimwire.SyntheticModel {
		b.emitRaw(map[string]any{"type": "message_end", "message": map[string]any{
			"role": "assistant", "provider": "anthropic", "model": m.Model}})
	}
}

// ownEnd names a model so the daemon can read the stop reason even if none answered. Another
// turn's end names none (anotherTurnsResult): its failure is that turn's, which its own report
// carries.
func (b *bridge) ownEnd(stopReason, initModel string) map[string]any {
	message := map[string]any{"role": "assistant", "stopReason": stopReason}
	if model := cmp.Or(b.answeredModel, initModel); model != "" {
		message["provider"], message["model"] = "anthropic", model
	}
	return message
}

// (resultLine.takes). Identity survives hook text rewrites; the seed is not a delivery. A
// delivery taken is written to the shim as the card Oh My Pi writes for an Envoy
// card it takes (takenCard), in the place Claude Code took it: inside the turn whose step it is,
// before that turn's end. The daemon reads the card's event id as the take of the task it
// published, as it reads Oh My Pi's.
func (b *bridge) echoed(uuid string) {
	if uuid != "" && uuid == b.native.uuid {
		b.native.started, b.native.taken = true, true
	}
	for i, d := range b.taking {
		if uuid != "" && d.uuid == uuid {
			d.respond(nil)
			b.taking = slices.Delete(b.taking, i, i+1)
			b.emitRaw(takenCard(d.id))
			return
		}
	}
}

// takenCard is the message_end Oh My Pi writes for an Envoy card its session took (pi-envoy's
// handCard): a custom message of type envoy-message whose details name the Envoy message by
// event_id, which is the delivery's id as claude-envoy writes it to the inbox
// (packages/claude-envoy's createInboxNotifier). It carries no text of the card.
func takenCard(eventID string) map[string]any {
	return map[string]any{"type": "message_end", "message": map[string]any{
		"role": "custom", "customType": "envoy-message", "details": map[string]string{"event_id": eventID}}}
}

func answerAll(deliveries []delivery, err error) {
	for _, d := range deliveries {
		d.respond(err)
	}
}

// it belongs to a later turn and need not start that turn. It may join a turn already begun.
// If a self-started init arrived first, the delivery waits for that turn's result.
// A result that ends a step and not the turn says nothing — the turn runs on — so a turn of
// several steps is reported once, when it ends (finishStep); another turn's result that ended a
// step was already reported as that turn's. A command's result ends neither.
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
	if b.stepping() && !matches && !b.native.ended && (res.user != "" || len(res.users) > 0 || !b.native.started) {
		b.anotherTurnsResult(res)
		return
	}
	if res.takes(b.native.uuid) {
		b.echoed(b.native.uuid)
	}
	b.finishStep(res, false)
}

func (b *bridge) anotherTurnsResult(res resultLine) {
	b.log.Printf("another turn's result subtype=%s user=%q users=%q errors=%q; native input %s waits", res.subtype, res.user, res.users, res.errors, b.native.uuid)
	refusal := ""
	if b.pendingStop != nil && res.interrupted() {
		b.emitRaw(map[string]any{"type": "message_end", "message": map[string]any{
			"role": "assistant", "stopReason": "aborted"}})
	} else if res.isError {
		_, refusal = b.showFailure(res, map[string]any{"role": "assistant", "stopReason": "error"})
	}
	if b.hasTurnOwn && b.turnOwn.sequence == 0 {
		b.turnOwn.sequence = b.reports.reserve()
	}
	b.reports.turnEnded(0, refusal, res.httpStatus)
	b.foreignTurn = false
	if !b.native.hasDeferred {
		b.native.deferred, b.native.hasDeferred = res, true
	}
}

// message that ends it (message, with stopReason "error") carrying the failure as errorMessage,
// and logs it. It returns the failure's words, and the same words as refusal where the provider
// failed the turn (providerFailed): what the turn's report carries.
func (b *bridge) showFailure(res resultLine, message map[string]any) (failure, refusal string) {
	failure = "Claude Code: " + res.subtype + " " + strings.Join(res.errors, "; ")
	if providerFailed(res) {
		refusal = failure
		b.log.Printf("the turn failed: %s", failure)
	} else {
		b.log.Printf("the turn failed, for a reason that is not the provider failing it, so it counts toward no run of refusals: %s", failure)
	}
	message["errorMessage"] = failure
	b.emitRaw(map[string]any{"type": "message_end", "message": message})
	return failure, refusal
}

// finishStep ends the step with res. A reported result belongs to another turn and must not
// replace turnOwn or repeat that turn's report.
func (b *bridge) finishStep(res resultLine, reported bool) {
	stepped, initModel := b.stepping(), b.native.initModel
	b.native = nativeStep{}
	b.foreignTurn = false
	pending := b.pendingStop != nil
	aborted := pending && res.interrupted()
	stopOutcome := "nothing"
	var withdrawn []string
	if pending && (aborted || stepped && len(b.queue) > 0) {
		stopOutcome = "stopped"
		withdrawn = b.withdrawForStop(aborted)
	}
	answerAll(b.taking, errNotTaken)
	b.taking = nil
	// The foreign abort names no model. If Stop also ended a turn with an own result, the daemon
	// needs the own abort to settle its task without recording completion.
	if aborted && (!reported || b.hasTurnOwn && b.answeredModel != "") {
		b.emitRaw(map[string]any{"type": "message_end", "message": b.ownEnd("aborted", initModel)})
	}
	if !reported {
		own := ownResult{res: res}
		if !aborted && res.isError {
			_, own.refusal = b.showFailure(res, b.ownEnd("error", initModel))
		}
		b.turnOwn, b.hasTurnOwn = own, true
	}
	if !pending && stepped && len(b.queue) > 0 {
		b.sendQueued()
		return
	}
	own, ran := b.turnOwn, b.hasTurnOwn
	b.turnOwn, b.hasTurnOwn = ownResult{}, false
	b.emit(shimwire.AgentEnd{})
	if ran {
		b.reports.turnEnded(own.sequence, own.refusal, own.res.httpStatus)
	}
	b.answerStop(stopOutcome, withdrawn, nil)
	b.turn = ""
	b.publishTurn()
	if len(b.queue) > 0 {
		b.sendQueued()
	}
}

// errNotTaken and sent to the agent a second time — and a person's `/compact` runs for 6 to 29 s,
// long enough for a delivery to arrive inside the block. A block is closed by a row of its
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
