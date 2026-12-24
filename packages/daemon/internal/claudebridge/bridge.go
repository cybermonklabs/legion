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
	"path/filepath"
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
	exitTimeout  = Grace + drainTimeout + inboxFlushTimeout + flushTimeout
	busyWords    = "Agent is already processing a turn; the Claude Code bridge takes a prompt only between turns"
)

var (
	graceBound        = Grace
	drainTimeoutBound = drainTimeout
	flushTimeoutBound = flushTimeout
	exitTimeoutBound  = exitTimeout
)

func init() {
	programbound.Register(&graceBound, &drainTimeoutBound, &flushTimeoutBound, &exitTimeoutBound)
}

var (
	errClaudeExited = errors.New("Claude Code has exited")
	errNotTaken     = errors.New("Claude Code ended the step without taking the delivery")
)

type event struct {
	daemon               []byte
	delivery             *delivery
	stop                 *stopRequest
	watch                *turnWatch
	unwatch              *turnWatch
	receipts, unreceipts *receiptsWatch
	ack                  *receiptAck
	announce, unannounce *announcedFrame
}

type delivery struct {
	id                string
	uuid              string
	legacy            string
	derived           bool   // the bridge derived uuid from the inbox wire id
	message           string // Dispatch message id; empty for agent and phase deliveries
	published         string // its line's published_at (InboxDelivery.PublishedAt); "" where it gives none
	stored            string // its line's stored_at (InboxDelivery.StoredAt); "" where it gives none
	content           string
	blocks            []json.RawMessage
	carried           string
	answer            chan<- InboxAnswer
	seq               uint64
	readBound         <-chan time.Time
	rewrite           bool
	queuedAt          time.Time
	receipts, rowSeen bool
	held              bool
	line              []byte
	rerun             string
	card              string
	dispatchRead      bool
	dispatchBody      string
	dispatchUnreached bool
	owned             bool
	saving            bool
	mark              bool
	row               string
	handoffRecord     bool
}

func (d delivery) wireID() string {
	if d.card != "" {
		return d.card
	}
	return d.id
}

type nativeStep struct {
	uuid                               string
	started, initialized, ended, taken bool
	deferred                           resultLine
	hasDeferred                        bool
	models                             uint64
	seek                               bool
	rowTaken                           delivery
}

type ownResult struct {
	res              resultLine
	failure, refusal string
	sequence         uint64
}

type bridge struct {
	cfg                           Config
	log                           *log.Logger
	toShim, toClaude              *output
	frames                        *shimwire.Writer
	encoded                       lineCopy
	native                        map[string]struct{}
	nativeFamilies                map[uuidFamily]struct{}
	nativeFiles                   map[string]nativeFile
	reading                       <-chan nativeSnapshot
	reads                         uint64
	unechoed                      []delivery
	covered                       int
	oldestBound                   <-chan time.Time
	oldestBoundKnown              bool
	arrivals                      uint64
	settling                      []*turnStop
	withdrawing                   []*pendingWithdrawal
	offered, claimed              map[string]struct{}
	restoredLoaded, restoredFirst bool
	restored                      []restoredRow
	matched                       map[string]string
	cannotTellReplies             map[string]int
	withOwed                      []delivery
	newAfter                      time.Time
	droppedEvents                 map[string]struct{}
	takeRows                      map[JournalAttempt]string
	withdrawnSends                map[string]sendWithdrawal
	standing                      []JournalRecord
	refused                       map[string]refusedSend
	cardReads                     map[string]*cardRead
	cardMessages                  map[string]string
	withdrawals                   chan cardReadEnd
	replies                       map[string]int
	givingUp                      map[string]int
	replied                       chan replyEnd
	handed                        map[string]*handedFrame
	lifecycleSeen                 bool
	pending, undecided            []delivery
	untold                        map[string]struct{}
	retryRead                     <-chan time.Time
	readWanted                    bool
	readFailure                   error
	unread                        map[string]uint64

	seeding bool
	held    [][]byte

	turn string // nonempty from agent_start through agent_end
	stepState
	initializeBound <-chan time.Time
	claudeExited    bool
	pendingStop     *turnStop
	interrupts      uint64
	watches         map[*turnWatch]struct{}
	cancels         uint64
	cancelling      map[string]cancelRequest
	filed           map[JournalAttempt]struct{}
	reports         *turnReports
	promptRun       string
	turnCarried     string
	turnOwn         ownResult
	hasTurnOwn      bool
	queue, taking   []delivery
	lastResponse    string
	setModelNamed   bool
	heldBack        bool
	stop            <-chan struct{}
	expiries        chan frameExpiry

	journal            *Journal
	journalOpening     <-chan journalOpened
	openBound          <-chan time.Time
	journalOps         []*journalOp
	journalFlight      []*journalOp
	unconfirmed        []*journalOp
	journalFlushing    bool
	journalDone        chan error
	journalRetry       <-chan time.Time
	journalDown        bool
	journalErr         error
	rows               transcriptRows
	recording          bool
	journalOutageSince time.Time
	recordingUUID      string
	recordingFrame     *recordedFrame
	backlog            []*heldOutput
	backlogBytes       int64
	heldStep           *heldRead
	readSeq, lineSeq   uint64
	unsealed           []unsealedFrame
	recordedTools      map[string]struct{}
	outputDrained      bool
	outputHeldLogged   bool
	outputCapped       bool
	failedWriteQueued  bool
	outputError        error
	stopOutput         func()
	outputChunkSeq     uint64
	outputBlocks       map[JournalAttempt]int
	outputHoldBound    <-chan time.Time
	outputHoldVisible  bool
	captureHolds       *captureHolds
	captureHeld        bool
	attempts           map[JournalAttempt]*attemptState
	recovered          bool
	recoverRetry       <-chan time.Time
	recoveryReading    <-chan recoveryReadEnd
	owedReads          int
	receiptConns       map[*receiptsWatch]struct{}
	wrote              map[string]struct{}
	left               map[string]dropSigns
	rowAttempts        map[string]string
	rowUUIDs           map[JournalAttempt]string
	rehanding          *rehandWait
	takenReports       map[JournalAttempt]takenReport
	takeEvidence       map[JournalAttempt]string
	provingTakes       map[JournalAttempt]struct{}
	handingOff         *handoffWait
	recordedHandoffs   map[JournalAttempt]struct{}
	hookBlocked        bool
	syncWaits          []*syncWait
	answering          map[JournalAttempt]int
	rowFoundWaits      []delivery
	rowWaits           []rowWait
	stoppedTakes       []stoppedTake
	observedLast       string
	observedInit       bool
	observedHeld       []JournalRecord
	scan               rowScan
	claudePID          int
	claudeStart        string
	captureID          string
	captureGate        *CaptureGate
	claudeVersion      string
	heldSends          map[JournalAttempt]heldLine
	heldReported       bool
	heldCount          int
	heldReason         HeldReason
	heldEnded          bool
	untakenSince       time.Time
	untakenBound       <-chan time.Time
	untakenAt          time.Time
	announced          []*announcedFrame
	exitBound          <-chan time.Time
}

func Run(ctx context.Context, cfg Config) (int, error) {
	logOut := cfg.Log
	if logOut == nil {
		logOut = io.Discard
	}
	b := &bridge{cfg: cfg, log: log.New(redact.Writer(logOut), "[claude-bridge] ", 0),
		offered: make(map[string]struct{}), claimed: make(map[string]struct{})}
	b.frames = shimwire.NewWriter(&b.encoded)
	b.rows.log, b.rows.fsync, b.rows.recording = b.log, cfg.syncTranscript, cfg.recordingSyncFailure
	b.rows.saveGate, b.rows.clock = cfg.SaveGate, cfg.clock()
	if config, err := claudeConfigDir(cfg.Env); err == nil {
		b.rows.root = filepath.Clean(config)
	}
	b.rows.changed = make(chan struct{}, 1)
	defer b.rows.close()
	b.reports = startTurnReports(cfg, b.log)
	defer b.closeHeld()
	stop := make(chan struct{})
	defer close(stop)
	b.stop, b.expiries, b.journalDone, b.withdrawals = stop, make(chan frameExpiry), make(chan error), make(chan cardReadEnd)
	b.replied = make(chan replyEnd)
	opened := b.openJournalNow(context.WithoutCancel(ctx))
	b.repairStoppedTurns(opened.journal)
	b.repairLostRows(opened.journal)
	b.observedLast = cfg.transcriptLastRow()
	b.claudeVersion = b.probeClaudeVersion(ctx)
	captureEnv, claudeArgv, stopCapture := b.startCapture(ctx, opened.journal)
	defer stopCapture()
	defer func() {
		if b.journal != nil {
			_ = b.journal.Close()
		}
	}()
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

	cmd := exec.Command(claudeArgv[0], claudeArgv[1:]...)
	cmd.Env = append(slices.Clone(cfg.Env), InboxVariable+"="+inbox.path, InboxStopVariable+"="+inbox.path,
		InboxAttemptRowsVariable+"="+inbox.path, InboxReceiptsVariable+"="+inbox.path, InboxWaitingVariable+"="+inbox.path)
	cmd.Env = append(cmd.Env, captureEnv...)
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
	claudeOut, err := newClaudeOutput(stdout, cfg.pipeRead)
	if err != nil {
		_ = stdout.Close()
		_ = childStdout.Close()
		return 1, fmt.Errorf("read %s output: %w", cfg.Argv[0], err)
	}
	if cfg.outputLines != nil {
		claudeOut.lines = cfg.outputLines
	}
	claudeOut.lines.onHold = func() {
		b.log.Printf("Claude Code's output waits: unconfirmed native bytes reached its cap of %d, including reader look-ahead and the partial line", recordingBacklogLimit)
	}
	claudeOut.lines.onPastCap = func(full bool) {
		if full {
			b.log.Printf("Claude Code's output waits: the spool holds the %d bytes past its cap that a stop may read", stopSpoolLimit)
		} else {
			b.log.Printf("Claude Code's output goes on past its cap of %d bytes, into the spool, while a stop waits for its answer: by up to %d bytes", recordingBacklogLimit, stopSpoolLimit)
		}
	}
	defer claudeOut.lines.close()
	cmd.Stdout = childStdout
	if err := cmd.Start(); err != nil {
		_ = stdout.Close()
		_ = childStdout.Close()
		return 1, fmt.Errorf("start %s: %w", cfg.Argv[0], err)
	}
	_ = childStdout.Close()
	b.log.Printf("started %s (pid %d) for session %s", cfg.Argv[0], cmd.Process.Pid, cfg.SessionID)
	b.claudePID = cmd.Process.Pid
	if b.claudeStart, err = cfg.processStart(b.claudePID); err != nil {
		b.log.Printf("the handover records name Claude Code's pid alone: its start cannot be read: %v", err)
	}
	b.toClaude = newOutput("Claude Code", stdin, stop, b.log)
	stalled := make(chan struct{})
	b.stopOutput = sync.OnceFunc(func() { close(stalled) })
	b.toClaude.limit, b.toClaude.full = claudeQueueLength, b.stopOutput

	claudeLines, pipeEnded := make(chan *nativeLine), make(chan struct{})
	go claudeOut.read(func(line *nativeLine) bool { return send(claudeLines, stop, line) }, func() {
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
	b.journalOpenEnded(opened)

	var (
		claudeDone, stopping, ignoring bool
		claudeExit                     = (<-chan struct{})(claudeExited)
		drained                        = (<-chan struct{})(pipeEnded)
		inputGone                      = (<-chan struct{})(inputEnded)
		done                           = ctx.Done()
		drainBound, flushBound         <-chan time.Time
		flushWait                      time.Duration
	)
	pastCap := false
	for {
		if l := b.nextOutput(); l != nil {
			b.expireStopIfReady()
			b.actOn(l)
			continue
		}
		if b.outputError != nil && b.claudeExited && drained == nil {
			for _, l := range b.backlog {
				l.line.close()
			}
			b.backlog, b.backlogBytes = nil, 0
			return 1, b.outputError
		}
		if b.claudeExited && drained == nil && !b.outputDrained {
			b.drainOutput()
			continue
		}
		if !claudeDone && b.claudeExited && drained == nil && len(b.backlog) == 0 {
			b.log.Printf("Claude Code exited with status %d", status)
			claudeDone = true
		}
		if claudeDone {
			answerAll(b.taking, errClaudeExited)
			answerAll(b.unechoed, errClaudeExited)
			answerAll(b.queue, errClaudeExited)
			answerAll(b.pending, errClaudeExited)
			answerAll(b.undecided, errClaudeExited)
			answerAll(b.withOwed, errClaudeExited)
			for _, w := range b.syncWaits {
				if !w.held {
					w.held = true
					b.refuseUnsynced(w.d, "Claude Code exited before a sync of the transcript covered its row", true)
				}
			}
			b.syncWaits = nil
			for _, c := range b.cardReads {
				answerAll(c.cards, errClaudeExited)
			}
			b.pending, b.undecided, b.handed, b.cardReads, b.withOwed = nil, nil, nil, nil, nil
			b.taking, b.unechoed, b.covered, b.queue = nil, nil, 0, nil
			b.oldestBoundKnown = false
			b.dropWithdrawals(errClaudeExited)
			b.dropStop("", errClaudeExited)
			for _, p := range b.settling {
				b.abandonStop(p, "", errClaudeExited)
			}
			b.settling = nil
			b.initializeBound = nil
			b.endHeld()
			closeInbox()
			if b.toShim.waiting() == 0 {
				return status, nil
			}
			if stopping && flushBound == nil {
				flushWait = programbound.Of(&flushTimeoutBound)
				flushBound = cfg.clock().After(flushWait)
			}
		}
		claudeIn := (<-chan *nativeLine)(claudeLines)
		if b.backlogBytes < recordingBacklogLimit {
			b.outputCapped = false
		}
		stopReads := b.pendingStop != nil && !b.pendingStop.held
		if stopReads != pastCap {
			pastCap = stopReads
			if past := claudeOut.lines.readPastCap(pastCap); !pastCap && past > 0 {
				b.log.Printf("Claude Code's output waits at its cap again, no stop waiting for it: %d bytes read past the cap wait in the spool for their records", past)
			}
		}
		switch {
		case claudeDone:
			claudeIn = nil
		case b.backlogBytes >= recordingBacklogLimit && !stopReads:
			claudeIn = nil
			if !b.outputCapped {
				b.outputCapped = true
				b.log.Printf("Claude Code's output waits: the bridge holds %d bytes of it not acted on, its cap, and reads no more until it can act on them", b.backlogBytes)
			}
		case !b.claudeExited && b.toShim.waiting() >= framesHighWater:
			claudeIn = nil
			if !b.heldBack {
				b.heldBack = true
				b.log.Printf("the shim has %d frames unread; Claude Code's output waits until it reads them, now and whenever it falls that far behind",
					framesHighWater)
			}
		}
		b.expireStopIfReady()
		b.trackUntaken()
		var claudeSettled <-chan struct{}
		if p := b.pendingStop; p != nil && p.deferred && claudeIn != nil && !b.claudeExited && !b.recording {
			select {
			case line := <-claudeIn:
				b.readClaude(line)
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
			b.readClaude(line)
		case e := <-b.expiries:
			b.expireFrame(e)
		case <-b.untakenWait():
			b.holdBehindUntaken()
		case o := <-b.journalOpening:
			b.journalOpenEnded(o)
		case <-b.rows.changed:
			b.endSyncWaits()
			b.endRowWaits()
			b.recordRowsFound()
			b.publishReceipts()
		case <-b.syncBound():
			b.expireSyncWait()
		case <-b.rehandBound():
			b.expireRehand()
		case err := <-b.journalDone:
			b.journaled(err)
		case <-b.journalRetry:
			b.retryJournal(ctx)
		case <-b.openBound:
			b.openOutlasted()
		case <-b.outputHoldBound:
			b.showOutputHold()
		case <-b.captureHolds.wake():
			b.captureChanged()
			b.modelRequested()
		case <-b.recoverRetry:
			b.recoverRetry = nil
			b.recoverJournal()
		case end := <-b.recoveryReading:
			b.recoveryReadEnded(end)
		case end := <-b.withdrawals:
			b.cardReadEnded(end)
		case end := <-b.replied:
			b.replyEnded(end)
		case <-b.stopBound():
			b.expireStop()
		case <-b.pressBoundPassed():
			b.expirePress()
		case <-b.cancelBound():
			b.lapseCancels()
		case snapshot := <-b.reading:
			b.reconciled(snapshot)
		case <-b.settleBound():
			b.expireSettling()
		case <-b.recordBound():
			b.expireRecordWait()
		case <-b.unechoedBound():
			b.expireUnechoed()
		case <-b.heldStepBound():
			b.expireHeldStep()
		case <-b.retryRead:
			b.readAgain()
		case <-b.queueBound():
			b.expireQueue()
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
			case ev.receipts != nil:
				b.addReceipts(ev.receipts)
			case ev.unreceipts != nil:
				b.removeReceipts(ev.unreceipts)
			case ev.announce != nil:
				b.announce(ev.announce)
			case ev.unannounce != nil:
				b.unannounce(ev.unannounce)
			case ev.ack != nil:
				b.acknowledged(*ev.ack)
			}
		case <-done:
			done, stopping = nil, true
			if cfg.Held != nil {
				b.exitBound = cfg.clock().After(programbound.Of(&exitTimeoutBound))
			}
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
			claudeOut.mu.Lock()
			readErr := claudeOut.failure
			claudeOut.mu.Unlock()
			if readErr != nil {
				b.failOutput(readErr)
			}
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
	b.respond(shimwire.Response{ID: p.ID, Command: shimwire.TypePrompt, Success: true})
	if b.turn != "" {
		b.respond(shimwire.Response{ID: p.ID, Command: shimwire.TypePrompt, Success: false, Error: busyWords,
			Code: shimwire.CodeSessionBusy})
		return
	}
	b.beginRun(p.ID)
	b.step(p.Message, nil, uuid.NewString())
}

func (b *bridge) deliver(d delivery) {
	b.lineCame(d)
	if b.answeredWithdrawn(d) || b.answeredNotice(d) {
		return
	}
	if d.rowSeen {
		b.answerSeen(d)
		return
	}
	if b.recovered && b.answeredFromJournal(&d) {
		return
	}
	if d.derived {
		same := func(q delivery) bool { return q.id == d.id && q.uuid == d.uuid }
		if b.recordingUUID == d.uuid || slices.ContainsFunc(b.queue, same) || slices.ContainsFunc(b.taking, same) || b.withholds(d.uuid) {
			b.pending = append(b.pending, d)
			return
		}
	}
	if b.answeredUntold(d) {
		return
	}
	if b.heldWithOwed(d) {
		return
	}
	if d.uuid != "" {
		if b.native != nil {
			answered := b.answeredNatively(d, b.queue, false)
			if d.legacy != "" {
				b.supersedeQueued()
			}
			if answered {
				return
			}
		} else {
			d.readBound = b.cfg.clock().After(unreadBound)
			if b.reading == nil {
				b.readNative()
			}
		}
	}
	d.seq = b.arrivals
	b.arrivals++
	if now := b.cfg.clock().Now(); d.queuedAt.IsZero() || d.queuedAt.After(now) {
		d.queuedAt = now
	}
	if d.uuid != "" && b.journalDown && !b.holdUnrecorded(&d, b.journalErr) {
		return
	}
	b.queue = append(b.queue, d)
	if b.announceRehand(); !slices.ContainsFunc(b.queue, func(q delivery) bool { return q.seq == d.seq }) {
		return
	}
	b.holdUnmarkedQueue()
	switch {
	case b.framesHold():
		b.log.Printf("Envoy delivery %s waits behind an input Claude Code has not decided", d.id)
		b.holdBehind()
	case b.turn != "" || b.holdingStartup():
		b.log.Printf("Envoy delivery %s waits for the next step", d.id)
	case b.awaitsRehand():
		b.log.Printf("Envoy delivery %s waits behind a frame the bridge hands over again once its client acknowledges the frame's row", d.id)
	case b.awaitsHandoff() && b.sendableBeforeHandoff():
		b.askHandoff()
	case !b.sendable():
		b.log.Printf("Envoy delivery %s waits for the read of the native transcript", d.id)
	default:
		b.log.Printf("Envoy delivery %s starts a turn", d.id)
		b.sendQueued()
	}
}

func (b *bridge) sendable() bool {
	return b.sendableBeforeHandoff() && !b.awaitsHandoff()
}

func (b *bridge) sendableBeforeHandoff() bool {
	if len(b.queue) == 0 || b.recording || b.settlingHolds() || len(b.withdrawing) > 0 || b.framesHold() || b.queue[0].saving || b.awaitsRehand() {
		return false
	}
	return b.queue[0].uuid == "" || b.native != nil && (b.restoredLoaded || b.restartPassed()) && b.journalWritable() && b.recovered
}

func (b *bridge) settlingHolds() bool {
	return slices.ContainsFunc(b.settling, func(p *turnStop) bool { return b.queue[0].seq < p.ended })
}

func (b *bridge) startQueued() {
	b.announceRehand()
	b.holdBehind()
	b.holdUnmarkedQueue()
	if b.turn == "" && !b.holdingStartup() {
		b.askHandoff()
		if b.sendable() {
			b.sendQueued()
		}
	}
}

func (b *bridge) sendQueued() {
	b.sendNext(nil)
}

func (b *bridge) sendNext(orElse func()) {
	for len(b.queue) > 0 && (b.answeredWithdrawn(b.queue[0]) || b.answeredNotice(b.queue[0]) || b.answeredAsCard(b.queue[0])) {
		b.queue[0] = delivery{}
		b.queue = b.queue[1:]
	}
	b.announceRehand()
	b.askHandoff()
	if !b.sendable() {
		if orElse != nil {
			orElse()
		}
		return
	}
	d := b.queue[0]
	b.queue[0] = delivery{}
	b.queue = b.queue[1:]
	d.readBound = nil
	delete(b.recordedHandoffs, JournalAttempt{ID: d.id, UUID: d.uuid})
	if b.turn == "" {
		b.beginRun("")
	}
	if d.carried != "" {
		b.turnCarried = d.carried
	}
	input := d.uuid
	if input == "" {
		input = uuid.NewString()
	}
	seen := b.seen(d)
	line, err := d.line, error(nil)
	switch {
	case line == nil:
		line, err = userLine(d.content, d.blocks, cmp.Or(d.row, input))
	case seen:
		line, err = rowLine(line, d.row)
	}
	if err != nil {
		b.log.Printf("could not write Envoy delivery %s to Claude Code: %v", d.id, err)
		d.respond(err)
		b.settleWaiting(d.uuid, func(w delivery) { w.respond(err) })
		b.endTurnWithout(orElse)
		return
	}
	if d.uuid == "" {
		b.handTo(d, line, input, nil)
		return
	}
	b.holdUnmarked(d)
	if seen {
		b.rehanding = nil
		b.log.Printf("Envoy delivery %s, a line of whose uuid Claude Code has read, is handed over again under row %s", d.id, d.row)
	}
	b.recording, b.recordingUUID = true, d.uuid
	records := []JournalRecord{b.handoverRecord(d, line)}
	if d.held && d.receipts && d.answer == nil {
		records = append(records, markRecord(JournalOwed, d))
	}
	op := &journalOp{records: records}
	b.recordingFrame = &recordedFrame{d: d, op: op, orElse: orElse}
	op.durable = func() {
		b.recording, b.recordingUUID, b.recordingFrame = false, "", nil
		b.handTo(d, line, input, op.release)
	}
	op.unwritable = func(err error) bool {
		if op.abandoned {
			return false
		}
		b.recording, b.recordingUUID, b.recordingFrame = false, "", nil
		if errors.Is(err, ErrJournalUnconfirmed) {
			b.markFiled(d)
		}
		if seen {
			b.queue = slices.Insert(b.queue, 0, d)
		} else if held := d; b.holdUnrecorded(&held, err) {
			b.queue = slices.Insert(b.queue, 0, held)
		}
		b.endTurnWithout(orElse)
		return false
	}
	b.recordHandover(op)
}

func (b *bridge) markFiled(d delivery) {
	if b.filed == nil {
		b.filed = make(map[JournalAttempt]struct{})
	}
	b.filed[JournalAttempt{ID: d.id, UUID: d.uuid}] = struct{}{}
}

func (b *bridge) endTurnWithout(orElse func()) {
	if orElse != nil {
		orElse()
		return
	}
	b.endTurn(nil, false)
}

func (b *bridge) handTo(d delivery, line []byte, input string, written func()) {
	b.taking = append(b.taking, d)
	b.handOver(d)
	if b.wrote == nil {
		b.wrote = make(map[string]struct{})
	}
	b.wrote[cmp.Or(d.row, input)] = struct{}{}
	if d.uuid != "" {
		b.offered[d.uuid] = struct{}{}
		b.handedOver(d)
		if r, ok := b.refused[d.id]; ok && r.unrecorded && r.attempt.UUID == d.uuid {
			r.unrecorded = false
			b.refused[d.id] = r
		}
	}
	b.begin(input, b.captureHolds.modelRequests())
	b.toClaude.putThen(line, "", written)
}

func (b *bridge) holdUnrecorded(d *delivery, err error) bool {
	why := recordUnrecorded("this frame before handing it to Claude Code", err)
	switch {
	case d.receipts && d.message != "":
		b.log.Printf("Envoy delivery %s is refused unwritten: %s", d.id, why)
		reason := why + "; it was not handed over"
		d.refuse(codeFrameUnrecorded, reason)
		b.settleWaiting(d.uuid, func(w delivery) {
			if w.receipts {
				w.refuse(codeFrameUnrecorded, reason)
				return
			}
			w.respond(errors.New(reason))
		})
		b.refusedLine(*d, true)
		b.hold(*d, HeldRecordUnsaved)
		return false
	case d.receipts:
		b.log.Printf("Envoy delivery %s is held unwritten: %s", d.id, why)
		d.refuse(codeFrameUnrecorded, why+"; the bridge keeps it and hands it over once it can record it")
		d.answer = nil
	default:
		b.log.Printf("Envoy delivery %s waits unwritten: %s", d.id, why)
	}
	d.held = true
	b.hold(*d, HeldRecordUnsaved)
	return true
}

func (b *bridge) holdQueuedUnrecorded(err error) {
	kept := b.queue[:0]
	for _, d := range b.queue {
		if d.uuid == "" || d.answer == nil || d.held || d.saving || d.line != nil || b.seen(d) || b.holdUnrecorded(&d, err) {
			kept = append(kept, d)
		}
	}
	clear(b.queue[len(kept):])
	b.queue = kept
}

func (b *bridge) saveBehind(d *delivery) {
	if d.answer == nil || d.saving || !b.journalWritable() || !d.receipts && (!d.derived || d.message == "") {
		return
	}
	line, err := userLine(d.content, d.blocks, d.uuid)
	if err != nil {
		return
	}
	id, uuid, seq, marked := d.id, d.uuid, d.seq, d.receipts
	records := []JournalRecord{{Kind: JournalHeld, ID: d.id, UUID: d.uuid, LegacyUUID: d.legacy, DispatchMessageID: d.message, Line: line, ReceiptRequired: marked, HandoffRecord: d.handoffRecord}}
	if marked {
		records = append(records, markRecord(JournalUndecided, *d))
	}
	d.saving = true
	b.record(&journalOp{records: records,
		durable: func() {
			q := b.savingAt(seq)
			if q == nil {
				return
			}
			q.saving, q.line = false, line
			if marked {
				b.log.Printf("Envoy delivery %s waits behind an input Claude Code has not decided, its frame saved: it is answered undecided, and the bridge hands that frame over itself", id)
				q.refuse(codeUndecided, "this delivery waits behind an earlier one whose arrival is not known yet; the bridge keeps it and hands it over once nothing holds it back, and this answer claims no take, no refusal and no write")
			} else {
				b.log.Printf("Envoy delivery %s waits behind an input Claude Code has not decided, its frame saved: its line is refused, and the bridge hands that frame over itself", id)
				b.refuseHeld(*q)
			}
			q.answer, q.owned = nil, true
			b.startQueued()
		},
		unwritable: func(err error) bool {
			if q := b.savingAt(seq); q != nil {
				q.saving = false
			}
			if errors.Is(err, ErrJournalUnconfirmed) {
				b.markFiled(delivery{id: id, uuid: uuid})
			}
			b.log.Printf("Envoy delivery %s stays pending behind an input Claude Code has not decided: its frame could not be saved: %v", id, err)
			return false
		}})
}

func (b *bridge) savingAt(seq uint64) *delivery {
	for i := range b.queue {
		if b.queue[i].seq == seq && b.queue[i].saving {
			return &b.queue[i]
		}
	}
	for _, w := range b.withdrawing {
		for i := range w.lines {
			if l := &w.lines[i]; l.d.seq == seq && l.d.saving {
				return &l.d
			}
		}
	}
	return nil
}

func (b *bridge) beginRun(prompt string) {
	var id [16]byte
	_, _ = rand.Read(id[:])
	b.turn, b.promptRun, b.turnOwn, b.hasTurnOwn, b.turnCarried = hex.EncodeToString(id[:]), prompt, ownResult{}, false, ""
	b.emit(shimwire.AgentStart{})
	b.publishTurn()
}

func (b *bridge) step(message string, blocks []json.RawMessage, input string) {
	b.begin(input, 0)
	b.writeUser(message, blocks, input)
}

type nativeHead struct {
	Type                string          `json:"type"`
	Subtype             string          `json:"subtype"`
	IsReplay            bool            `json:"isReplay"`
	UUID                json.RawMessage `json:"uuid"`
	UserMessageUUID     json.RawMessage `json:"user_message_uuid"`
	UserMessageUUIDs    json.RawMessage `json:"user_message_uuids"`
	NumTurns            json.RawMessage `json:"num_turns"`
	ParentToolUseID     string          `json:"parent_tool_use_id"`
	RequestID           string          `json:"request_id"`
	IsError             bool            `json:"is_error"`
	Errors              []string        `json:"errors"`
	CommandUUID         string          `json:"command_uuid"`
	State               string          `json:"state"`
	TerminalReason      string          `json:"terminal_reason"`
	APIErrorStatus      json.RawMessage `json:"api_error_status"`
	Model               string          `json:"model"`
	PromptSubmitOutcome struct {
		Kind       string `json:"kind"`
		PromptKept bool   `json:"prompt_kept"`
	} `json:"prompt_submit_outcome"`
	Response struct {
		RequestID string          `json:"request_id"`
		Subtype   string          `json:"subtype"`
		Body      json.RawMessage `json:"response"`
	} `json:"response"`
}

func (b *bridge) fromClaude(line []byte) {
	var head struct {
		nativeHead
		Message json.RawMessage `json:"message"`
	}
	if err := json.Unmarshal(line, &head); err != nil {
		b.log.Printf("ignoring a line from Claude Code that is not JSON (%d bytes)", len(line))
		return
	}
	switch head.Type {
	case "assistant":
		b.assistant(head.Message, head.ParentToolUseID != "")
	case "user":
		if !head.IsReplay {
			break
		}
		uuid := b.lineUUID(decoded[string](head.UUID))
		if !b.echoTakes(uuid) {
			b.log.Printf("Claude Code echoed %s with no started state since the bridge wrote it, as it answers a line whose UUID it already read: the echo takes nothing", uuid)
			break
		}
		b.echoed(uuid, JournalEvidenceEcho)
	case "system":
		if head.Subtype == "init" {
			b.systemInit(head.Model, b.lineUUIDs(decoded[[]string](head.UserMessageUUIDs)))
		}
		if head.PromptSubmitOutcome.Kind == "blocked_by_hook" && !head.PromptSubmitOutcome.PromptKept {
			b.hookBlocked = true
		}
	case "command_lifecycle":
		b.commandLifecycle(b.lineUUID(head.CommandUUID), head.State)
	case "control_request":
		b.log.Printf("refusing Claude Code's control request %s: the bridge serves none", head.RequestID)
		b.writeClaude(map[string]any{"type": "control_response", "response": map[string]string{
			"subtype": "error", "request_id": head.RequestID, "error": "the Legion Claude Code bridge serves no control request"}})
	case "control_response":
		b.controlResponse(head.Response.RequestID, head.Response.Subtype, head.Response.Body)
	case "result":
		res := b.resultOf(head.nativeHead)
		res.inputs.blocked = b.hookBlocked && head.Subtype == "success" && !head.IsError
		b.hookBlocked = false
		open := ""
		if b.result(res) {
			open = b.input.uuid
		}
		b.seal(res.inputs, open)
		b.observeTakenRows()
	}
}

func (b *bridge) resultOf(head nativeHead) resultLine {
	named := decoded[*[]string](head.UserMessageUUIDs)
	if named != nil {
		*named = b.lineUUIDs(*named)
	}
	return resultLine{
		subtype:        head.Subtype,
		isError:        head.IsError,
		errors:         head.Errors,
		httpStatus:     decoded[int](head.APIErrorStatus),
		terminalReason: head.TerminalReason,
		inputs:         readResultInputs(named, decoded[int](head.NumTurns), head.Errors),
		user:           b.lineUUID(decoded[string](head.UserMessageUUID)),
	}
}

func stepLine(typ string, replay bool) bool {
	switch typ {
	case "user":
		return replay
	case "system", "command_lifecycle", "control_response", "result":
		return true
	}
	return false
}

func (b *bridge) lineUUID(row string) string {
	if uuid, ok := b.rowAttempts[row]; ok {
		return uuid
	}
	return row
}

func (b *bridge) lineUUIDs(rows []string) []string {
	for i, row := range rows {
		rows[i] = b.lineUUID(row)
	}
	return rows
}

type resultLine struct {
	subtype        string
	isError        bool
	errors         []string
	httpStatus     int
	terminalReason string
	inputs         resultInputs
	user           string
}

func (res resultLine) takes(uuid string) bool {
	return uuid != "" && res.inputs.turns > 0 && len(res.inputs.named) == 1 && res.inputs.named[0] == uuid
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

func (b *bridge) commandLifecycle(command, state string) {
	reads := b.reads
	b.frameLifecycle(command, state)
	_, offered := b.offered[command]
	switch b.lifecycle(command, state, offered) {
	case rowInputStarted:
		b.seekRow()
	case rowInputEnded:
		b.inputEnded(reads)
	case rowCommand:
		b.paceQueued()
	}
}

func (b *bridge) inputEnded(reads uint64) {
	res, ends := b.inputEnds()
	if !ends {
		return
	}
	running := b.foreignTurn
	b.finishStep(res, true, reads)
	if running && b.turn == "" {
		b.log.Printf("Claude Code's turn of its own runs on after the step it ended")
		b.beginRun("")
	}
}

func (b *bridge) systemInit(model string, users []string) {
	if !b.setModelNamed && model != "" && model != shimwire.SyntheticModel {
		b.setModelNamed = true
		b.emit(shimwire.LegionSetModel{Provider: "anthropic", ID: model})
	}
	kind := b.init(users)
	if kind == initOfCommand {
		b.log.Printf("ignoring the init of the command Claude Code is running")
		return
	}
	if kind != initOfStep {
		b.ownTurnStarts()
	}
	if p := b.pendingStop; kind == initOfStep && p != nil && p.retry {
		p.retry = false
		b.interrupt()
	}
	if b.turn != "" || b.holdingStartup() {
		return
	}
	b.log.Printf("Claude Code started a turn of its own")
	b.beginRun("")
}

type contentBlock struct {
	Type  string          `json:"type"`
	ID    string          `json:"id"`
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

func (b *bridge) echoed(uuid, evidence string) {
	if uuid == "" {
		return
	}
	b.echo(uuid)
	for _, ds := range [][]delivery{b.taking, b.unechoed, b.pending, b.undecided} {
		if i := slices.IndexFunc(ds, func(d delivery) bool { return d.uuid == uuid }); i >= 0 {
			b.takenDuringStop(ds[i])
			b.decideTaken(uuid, evidence)
			return
		}
	}
	if d := b.input.rowTaken; d.uuid == uuid {
		b.input.rowTaken = delivery{}
		b.takenDuringStop(d)
		b.provesRowTake(d, evidence)
		return
	}
	for i, d := range b.taking {
		if d.uuid == "" && uuid == b.input.uuid {
			d.respond(nil)
			b.taking = slices.Delete(b.taking, i, i+1)
			return
		}
	}
}

func answerAll(deliveries []delivery, err error) {
	for _, d := range deliveries {
		d.respond(err)
	}
}

func (b *bridge) result(res resultLine) (another bool) {
	if b.seeding {
		b.seeding = false
		if res.isError {
			b.log.Printf("the session's seed failed (%s: %s); the claim registers no transcript until one is written", res.subtype, strings.Join(res.errors, "; "))
		} else {
			b.log.Printf("seeded session %s as %q", b.cfg.SessionID, b.cfg.Title)
		}
		b.releaseStartup()
		return false
	}
	if b.commandsResult(res) {
		b.log.Printf("ignoring the %s result of the command Claude Code is running", res.subtype)
		return false
	}
	reads := b.reads
	b.resultEvidence(res.inputs)
	if b.turn == "" {
		b.log.Printf("ignoring a %s result outside any turn", res.subtype)
		return false
	}
	if b.anotherTurns(res.user, res.inputs.named, b.claudeVersion) {
		b.anotherTurnsResult(res)
		return true
	}
	if res.takes(b.input.uuid) {
		b.echoed(b.input.uuid, JournalEvidenceResult)
	}
	b.finishStep(res, false, reads)
	return false
}

func (b *bridge) endUndecidedStep(input string) {
	if input != b.input.uuid || b.lifecycleSeen {
		return
	}
	if _, known := writesLifecycle(b.claudeVersion); known {
		return
	}
	b.log.Printf("the step of Envoy frame %s ends undecided: Claude Code's version is unknown and it reported no state of any input", input)
	b.finishStep(b.input.deferred, true, b.reads)
}

func (b *bridge) anotherTurnsResult(res resultLine) {
	b.log.Printf("another turn's result subtype=%s user=%q users=%q errors=%q; native input %s waits", res.subtype, res.user, res.inputs.named, res.errors, b.input.uuid)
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
	b.anotherTurnEnded(res)
	b.ownTurnEnds()
	if p := b.pendingStop; p != nil && p.cancelsLapsed && b.stoppedAnotherTurn(p) {
		b.settleStoppedAnotherTurn(p)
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

func (b *bridge) finishStep(res resultLine, reported bool, reads uint64) {
	stepped := b.stepping()
	b.clearStep()
	b.boundReads(b.taking)
	var legacy []delivery
	for _, d := range b.taking {
		if b.ruled(d) {
			b.awaitUnechoed(d)
		} else {
			legacy = append(legacy, d)
		}
	}
	p := b.pendingStop
	b.pendingStop = nil
	aborted := p != nil && res.interrupted()
	settle := p
	if p != nil && p.held {
		settle = nil
	}
	if settle != nil {
		settle.aborted, settle.stepped, settle.ended, settle.taking = aborted, stepped, b.arrivals, legacy
		if slices.ContainsFunc(settle.taking, func(d delivery) bool { return d.uuid != "" && !res.inputs.droppedAtCheck(d.uuid) }) {
			settle.readFrom = b.reads + 1
		}
	} else {
		for _, d := range legacy {
			b.awaitUnechoed(d)
		}
	}
	b.readStepUndecided(reads)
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
		b.respond(shimwire.Response{ID: b.promptRun, Command: shimwire.TypePrompt, Success: false, Error: busyWords,
			Code: shimwire.CodeSessionBusy})
		b.promptRun = ""
	}
	if p == nil && stepped && b.sendable() {
		b.sendNext(func() { b.endTurn(nil, false) })
		return
	}
	b.endTurn(settle, aborted)
}

func (b *bridge) endTurn(p *turnStop, aborted bool) {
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
	if p != nil {
		b.settleOrWait(p)
	}
	b.turn = ""
	b.publishTurn()
	b.startQueued()
}

func (b *bridge) writeUser(text string, blocks []json.RawMessage, uuid string) {
	line, err := userLine(text, blocks, uuid)
	if err != nil {
		b.log.Printf("could not write to Claude Code: %v", err)
		return
	}
	b.toClaude.put(line, "")
}

func userLine(text string, blocks []json.RawMessage, uuid string) ([]byte, error) {
	content := any([]map[string]string{{"type": "text", "text": text}})
	if len(blocks) > 0 {
		content = blocks
	}
	frame := map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": content}}
	if uuid != "" {
		frame["uuid"] = uuid
	}
	line, err := json.Marshal(frame)
	if err != nil {
		return nil, err
	}
	return append(line, '\n'), nil
}

func rowLine(line []byte, row string) ([]byte, error) {
	var frame map[string]json.RawMessage
	if err := json.Unmarshal(line, &frame); err != nil {
		return nil, err
	}
	id, err := json.Marshal(row)
	if err != nil {
		return nil, err
	}
	frame["uuid"] = id
	rowed, err := json.Marshal(frame)
	if err != nil {
		return nil, err
	}
	return append(rowed, '\n'), nil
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
		if errors.Is(err, shimwire.ErrLineTooLong) {
			line, encodeErr := json.Marshal(f)
			if encodeErr == nil {
				b.emitChunks(line, f.FrameType())
				return
			}
			err = encodeErr
		}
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
	case errors.Is(err, shimwire.ErrLineTooLong):
		b.emitChunks(line, "")
	default:
		b.log.Printf("could not write to the shim: %v", err)
	}
}

func (b *bridge) emitChunks(line []byte, kind string) {
	b.outputChunkSeq++
	chunks, err := shimwire.SplitChunks(fmt.Sprintf("claude-output-%d", b.outputChunkSeq), line)
	if err != nil {
		b.failOutput(fmt.Errorf("chunk native %s frame for the shim: %w", kind, err))
		return
	}
	for _, chunk := range chunks {
		if err := b.frames.WriteFrame(chunk); err != nil {
			b.failOutput(fmt.Errorf("write native %s chunk for the shim: %w", kind, err))
			return
		}
		b.toShim.put(b.encoded.take(), kind)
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
