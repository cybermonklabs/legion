package claudebridge

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	initializeTimeout = 30 * time.Second
	turnStopTimeout   = 3 * time.Second
	initializeID      = "legion-initialize"
	interruptPrefix   = "legion-interrupt-"
)

type stopRequest struct {
	id, turn string
	answer   chan<- InboxAnswer
}

type turnStop struct {
	requests        []stopRequest
	queued          int
	deferred, retry bool
	probeFailed     bool
	bound           <-chan time.Time
	started         time.Time
}

func (b *bridge) holdingStartup() bool { return b.seeding || b.initializeBound != nil }

func (b *bridge) releaseStartup() {
	if b.claudeExited {
		return
	}
	held := b.held
	b.held = nil
	for _, line := range held {
		b.fromDaemon(line)
	}
	if b.turn == "" && len(b.queue) > 0 {
		b.sendQueued()
	}
}

func (b *bridge) writeControl(id, subtype string) {
	b.writeClaude(map[string]any{"type": "control_request", "request_id": id,
		"request": map[string]string{"subtype": subtype}})
}

func (b *bridge) preparedResume() bool {
	return b.cfg.PreparedHarness != nil && !b.cfg.Seed
}

func (b *bridge) initialized() {
	b.emitRaw(map[string]any{"type": shimwire.ClaudeInitialized})
}

func (b *bridge) initializeExpired() {
	if b.preparedResume() {
		b.startupErr = fmt.Errorf("Claude Code did not initialize the resumed session within %v", initializeTimeout)
		return
	}
	b.initializeBound = nil
	b.log.Printf("no response to initialize within %v; releasing held input", initializeTimeout)
	b.releaseStartup()
}

func (b *bridge) controlResponse(id, subtype string) {
	switch {
	case id == initializeID && b.initializeBound != nil && !b.claudeExited && (subtype == "success" || subtype == "error"):
		b.log.Printf("initialize control response: %s", subtype)
		if b.preparedResume() {
			if subtype != "success" {
				b.startupErr = errors.New("Claude Code refused to initialize the resumed session")
				return
			}
			b.initialized()
		}
		b.initializeBound = nil
		b.releaseStartup()
	case strings.HasPrefix(id, interruptPrefix):
		b.log.Printf("interrupt control response %s: %s", id, subtype)
	}
}

func (b *bridge) requestStop(req stopRequest, deferred bool) {
	b.expireStopIfReady()
	switch {
	case b.claudeExited:
		req.answer <- InboxAnswer{ID: req.id, Error: errClaudeExited.Error()}
		b.log.Printf("stop %s of turn %s: %s", req.id, req.turn, errClaudeExited)
	case b.turn == "" || req.turn != b.turn:
		req.answer <- InboxAnswer{ID: req.id, OK: true, Outcome: "nothing"}
		b.log.Printf("stop %s of turn %s: nothing in 0 ms, withdrew []", req.id, req.turn)
	case b.pendingStop != nil:
		b.pendingStop.requests = append(b.pendingStop.requests, req)
		b.log.Printf("stop %s joins stop %s", req.id, b.pendingStop.requests[0].id)
	default:
		for i := range b.taking {
			b.taking[i].stopped = true
		}
		b.unsettled = slices.DeleteFunc(b.unsettled, b.refuseNotKnown)
		b.pendingStop = &turnStop{
			requests: []stopRequest{req}, queued: len(b.queue), deferred: deferred,
			bound: b.cfg.clock().After(turnStopTimeout), started: time.Now(),
		}
		if deferred {
			b.log.Printf("stop %s waits for Claude Code's output", req.id)
		} else {
			b.sendFirstInterrupt()
		}
	}
}

func (b *bridge) sendFirstInterrupt() {
	b.expireStopIfReady()
	p := b.pendingStop
	if p == nil {
		return
	}
	p.deferred = false
	p.retry = b.stepping() && (!b.native.initialized || b.commandInit || b.commandResult)
	b.interrupt()
}

func (b *bridge) interrupt() {
	if b.claudeExited || b.toClaude.closed {
		return
	}
	b.interrupts++
	b.writeControl(interruptPrefix+strconv.FormatUint(b.interrupts, 10), "interrupt")
}

func (b *bridge) stopBound() <-chan time.Time {
	if b.pendingStop != nil && !b.claudeExited {
		return b.pendingStop.bound
	}
	return nil
}

func (b *bridge) expireStopIfReady() {
	select {
	case <-b.stopBound():
		b.answerStop("not_taken", nil, nil)
	default:
	}
}

func (b *bridge) answerStop(outcome string, withdrawn []delivery, err error) {
	p := b.pendingStop
	if p == nil {
		return
	}
	b.pendingStop = nil
	answer := InboxAnswer{OK: err == nil, Outcome: outcome}
	label := outcome
	if err != nil {
		answer.Error = err.Error()
		label = answer.Error
	}
	messages, inputs := make([]string, 0, len(withdrawn)), make([]string, 0, len(withdrawn))
	for _, d := range withdrawn {
		messages = append(messages, d.message)
		if first := d.first(); first != "" {
			inputs = append(inputs, first)
		}
	}
	if outcome == "stopped" {
		answer.Withdrawn, answer.WithdrawnInputs = &messages, &inputs
	}
	elapsed := time.Since(p.started).Milliseconds()
	for _, req := range p.requests {
		answer.ID = req.id
		b.log.Printf("stop %s of turn %s: %s in %d ms, withdrew %v", req.id, req.turn, label, elapsed, messages)
		req.answer <- answer
	}
}

func (res resultLine) interrupted() bool {
	switch res.terminalReason {
	case "aborted_streaming", "aborted_tools", "stop_hook_prevented":
		return true
	}
	return false
}

func (b *bridge) settleStop(dropped, aborted, stepped bool) (outcome string, withdrawn []delivery) {
	withdraw := func(d delivery) bool {
		if d.message == "" {
			return false
		}
		if b.mayRun(d) {
			return b.refuseNotKnown(d)
		}
		b.refuseStopped(d, codeWithdrawn, "withdrawn by a stop of turn "+b.turn)
		withdrawn = append(withdrawn, d)
		return true
	}
	var captured []delivery
	if b.pendingStop != nil {
		captured = b.queue[:b.pendingStop.queued]
	}
	withdrawsSent := aborted || slices.ContainsFunc(captured, func(d delivery) bool { return d.message != "" })
	b.taking = slices.DeleteFunc(b.taking, func(d delivery) bool {
		switch {
		case !d.stopped:
			return false
		case !d.correlated:
			return withdrawsSent && withdraw(d)
		case dropped:
			return withdraw(d)
		}
		return b.refuseNotKnown(d)
	})
	if b.pendingStop == nil || !aborted && len(withdrawn) == 0 && (!stepped || len(b.queue) == 0) {
		return "nothing", nil
	}
	if len(captured) == 0 {
		return "stopped", withdrawn
	}
	n := len(slices.DeleteFunc(captured, withdraw))
	b.queue = slices.Delete(b.queue, n, len(captured))
	return "stopped", withdrawn
}

func (b *bridge) mayRun(d delivery) bool {
	if d.repeats != "" && !b.firsts[d.repeats].received {
		return true
	}
	first := d.first()
	for _, given := range b.issued {
		if given.first == first && !given.dropped {
			return true
		}
	}
	return false
}

func (b *bridge) refuseNotKnown(d delivery) bool {
	if d.message == "" || d.answer == nil {
		return false
	}
	b.refuseStopped(d, codeNotKnown, "a stop of turn "+b.turn+" found this message already with Claude Code, which did not say whether it ran")
	return true
}

func (b *bridge) refuseStopped(d delivery, code, reason string) {
	d.refuse(code, reason)
	if first := d.first(); d.correlated && first != "" {
		b.noteFirst(first, firstInput{received: b.firsts[first].received, stop: code})
	}
}

func (b *bridge) addWatch(w *turnWatch) {
	if b.watches == nil {
		b.watches = make(map[*turnWatch]struct{})
	}
	b.watches[w] = struct{}{}
	w.updates <- b.turn
	b.log.Print("turn watch subscribed")
}

func (b *bridge) removeWatch(w *turnWatch) {
	if _, exists := b.watches[w]; exists {
		delete(b.watches, w)
		b.log.Printf("turn watch %s closed", w.id)
	}
}

func (b *bridge) publishTurn() {
	for w := range b.watches {
		select {
		case w.updates <- b.turn:
		default:
			b.log.Print("closing a turn watch that stopped reading")
			delete(b.watches, w)
			close(w.dropped)
		}
	}
}
