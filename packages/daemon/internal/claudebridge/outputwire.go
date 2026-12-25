package claudebridge

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
)

type unsealedFrame struct {
	attempt  JournalAttempt
	message  string
	after    uint64
	recorded bool
}

type heldOutput struct {
	line            *nativeLine
	seq             uint64
	planned, result bool
	op              *journalOp
	durable         bool
	head            *nativeHead
	read            headRead
}

type headRead int

const (
	headOK headRead = iota
	headPast
	headUnread
)

type heldRead struct {
	step        stepState
	gen         uint64
	started     map[string]bool
	rowSeen     bool
	cancelledAt map[string]uint64
	end         *resultLine
	endLine     *heldOutput
	before      int
	unread      *heldOutput
}

func (b *bridge) readClaude(line *nativeLine) {
	if line.partial {
		b.recordNativePart(line)
		return
	}
	l := &heldOutput{line: line, seq: b.readSeq}
	b.readSeq++
	if !b.recording && len(b.backlog) == 0 {
		b.planOutput(l)
		b.planOutputBarrier(l)
		if l.op == nil {
			b.expireStopIfReady()
			b.actOn(l)
			return
		}
	}
	b.backlog = append(b.backlog, l)
	b.backlogBytes += line.size
	b.planBacklog()
	if b.pendingStop == nil {
		b.heldStep = nil
		if len(b.cancelling) == 0 {
			return
		}
	} else {
		b.readHeld(l)
	}
	if head, read := l.heldHead(); read == headOK {
		b.heldInterruptAnswer(head)
		b.heldCancelAnswer(head, l.seq)
	}
	if b.heldEnd(l) {
		b.settleHeld(b.pendingStop)
	}
}

func (b *bridge) readHeld(l *heldOutput) {
	if r := b.heldStep; r != nil && r.gen == b.gen {
		r.apply(b, l)
		return
	}
	r := &heldRead{step: b.stepState, gen: b.gen, started: make(map[string]bool), cancelledAt: make(map[string]uint64)}
	b.heldStep = r
	for _, held := range b.backlog {
		r.apply(b, held)
	}
}

func (r *heldRead) apply(b *bridge, l *heldOutput) {
	if r.end != nil || r.unread != nil {
		return
	}
	head, read := l.heldHead()
	switch read {
	case headUnread:
		r.unread = l
		return
	case headPast:
		return
	}
	switch head.Type {
	case "user":
		if uuid := b.lineUUID(decoded[string](head.UUID)); head.IsReplay && uuid != "" && uuid == r.step.input.uuid && b.echoTakesAfter(uuid, r.started[uuid], r.rowSeen) {
			r.step.echo(uuid)
		}
	case "system":
		if head.Subtype == "init" {
			r.step.init(b.lineUUIDs(decoded[[]string](head.UserMessageUUIDs)))
		}
	case "command_lifecycle":
		r.before++
		command := b.lineUUID(head.CommandUUID)
		if b.frameRow(command, head.State) {
			r.rowSeen = true
			_, cancelled := r.cancelledAt[command]
			switch {
			case head.State == "started":
				r.started[command] = true
			case !cancelled && droppedUnrun(head.State, b.handed[command].started || r.started[command]):
				r.cancelledAt[command] = l.seq
			}
		}
		_, offered := b.offered[command]
		row := r.step.lifecycle(command, head.State, offered)
		if row != rowInputEnded {
			return
		}
		if res, ends := r.step.inputEnds(); ends {
			r.end, r.endLine = &res, l
		}
	case "result":
		res := b.resultOf(head)
		switch {
		case r.step.commandsResult(res):
			r.before++
		case r.step.anotherTurns(res.user, res.inputs.named, b.claudeVersion):
			r.step.anotherTurnEnded(res)
			r.before++
		default:
			r.end, r.endLine = &res, l
		}
	}
}

func (b *bridge) heldInterruptAnswer(head nativeHead) {
	if b.pendingStop != nil && head.Type == "control_response" && strings.HasPrefix(head.Response.RequestID, interruptPrefix) {
		b.interruptRead(head.Response.RequestID)
	}
}

func (b *bridge) heldCancelAnswer(head nativeHead, at uint64) {
	id := head.Response.RequestID
	c, ok := b.cancelling[id]
	if head.Type != "control_response" || !ok || c.heard || !c.p.pressedPending {
		return
	}
	c.heard, c.removed, c.heardAt = true, cancelledAnswer(head.Response.Subtype, head.Response.Body), at
	b.cancelling[id] = c
	b.resumeStop(c.p)
}

func (b *bridge) heldEnd(l *heldOutput) bool {
	p, r := b.pendingStop, b.heldStep
	if p == nil || p.deferred || p.held || b.turn == "" || b.recording || b.seeding || r == nil || r.unread != nil {
		return false
	}
	if !p.pressedPending {
		return len(b.taking) == 0 && r.endLine == l && r.before == 0 && r.end.interrupted()
	}
	droppedAt, dropped := b.heldDrop(p, r.cancelledAt)
	if dropped && !slices.ContainsFunc(b.taking, func(d delivery) bool { return d.uuid == r.step.input.uuid }) {
		return false
	}
	if dropped && (r.end == nil || droppedAt <= r.endLine.seq) {
		switch r.step.unrunEnd() {
		case unrunNow:
			return true
		case unrunAtResult:
			if res, ends := r.step.inputEnd(); ends {
				return res.interrupted()
			}
		}
	}
	return r.end != nil && r.end.interrupted()
}

func (l *heldOutput) heldHead() (nativeHead, headRead) {
	if l.head == nil {
		l.head = new(nativeHead)
		l.read = readHead(l.line, l.head)
	}
	return *l.head, l.read
}

func readHead(line *nativeLine, head *nativeHead) headRead {
	data := line.data
	if line.file != nil {
		if line.size > nativeReadBuffer {
			spool := &readFailure{r: line.reader()}
			projected, err := projectNative(spool)
			switch {
			case spool.err != nil:
				return headUnread
			case err != nil || json.Unmarshal(projected, head) != nil || !stepLine(head.Type, head.IsReplay):
				*head = nativeHead{}
				return headPast
			}
		}
		var err error
		if data, err = io.ReadAll(line.reader()); err != nil {
			return headUnread
		}
	}
	if json.Unmarshal(data, head) != nil {
		return headPast
	}
	return headOK
}

type readFailure struct {
	r   io.Reader
	err error
}

func (f *readFailure) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if err != nil && err != io.EOF {
		f.err = err
	}
	return n, err
}

func (b *bridge) planBacklog() {
	for _, l := range b.backlog {
		if !l.planned {
			b.planOutput(l)
			b.planOutputBarrier(l)
		}
		if l.result {
			return
		}
	}
}

func (b *bridge) nextOutput() *heldOutput {
	if b.recording || len(b.backlog) == 0 {
		return nil
	}
	b.planBacklog()
	l := b.backlog[0]
	if l.op != nil && !l.durable {
		if !b.outputDrained {
			return nil
		}
		if l.line.file != nil {
			b.failOutput(fmt.Errorf("native output spool is not journal-durable at exit"))
			return nil
		}
	}
	b.backlog[0] = nil
	b.backlog = b.backlog[1:]
	b.backlogBytes -= l.line.size
	if r := b.heldStep; r != nil && r.unread == l {
		b.heldStep = nil
	}
	if len(b.backlog) == 0 {
		b.heldStep = nil
	}
	return l
}

func (b *bridge) actOn(l *heldOutput) {
	defer l.line.close()
	b.lineSeq = l.seq
	data := l.line.data
	if l.line.file != nil {
		var err error
		data, err = io.ReadAll(l.line.reader())
		if err != nil {
			b.failOutput(err)
			return
		}
	}
	p := b.pendingStop
	b.fromClaude(data)
	if p != nil && p.held {
		b.answerSettled(p)
	}
}

func (b *bridge) planOutput(l *heldOutput) {
	l.planned = true
	if l.line.file != nil {
		l.result = true
		naming, _ := b.outputAttempts(l.seq)
		if len(naming) > 0 {
			b.recordSpoolCompletion(l, naming)
		}
		return
	}
	b.planOutputMetadata(l, l.line.data)
}

func (b *bridge) planOutputBarrier(l *heldOutput) {
	if l.op != nil || b.journalFlight == nil && len(b.journalOps) == 0 && !b.journalDown && !b.journalFlushing {
		return
	}
	naming, _ := b.outputAttempts(l.seq)
	if len(naming) == 0 {
		return
	}
	op := &journalOp{
		durable: func() {
			l.durable = true
			l.line.confirm()
		},
		unwritable: func(err error) bool {
			b.logHeldOutput(err)
			return true
		},
	}
	l.op = op
	b.trackOutput(op, naming)
	b.record(op)
}

func (b *bridge) planOutputMetadata(l *heldOutput, data []byte) {
	var head struct {
		Type    string `json:"type"`
		Message struct {
			ID      string `json:"id"`
			Content []struct {
				Type string `json:"type"`
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(data, &head) != nil {
		return
	}
	l.result = head.Type == "result"
	observed := b.observeRow(l, data)
	naming, fresh := b.outputAttempts(l.seq)
	if len(naming) == 0 {
		return
	}
	records := observed
	for i := range records {
		records[i].Handovers = naming
	}
	if head.Type == "assistant" {
		var tools, names []string
		for _, block := range head.Message.Content {
			if _, seen := b.recordedTools[block.ID]; block.Type == "tool_use" && block.ID != "" && !seen {
				tools = append(tools, block.ID)
				names = append(names, block.Name)
			}
		}
		if fresh || len(tools) > 0 {
			for i := range b.unsealed {
				if b.unsealed[i].after <= l.seq {
					b.unsealed[i].recorded = true
				}
			}
			if b.recordedTools == nil {
				b.recordedTools = make(map[string]struct{})
			}
			for _, id := range tools {
				b.recordedTools[id] = struct{}{}
			}
			records = append(records, JournalRecord{Kind: JournalOutput, Handovers: naming, MessageID: head.Message.ID, ToolUseIDs: tools, ToolNames: names})
		}
	}
	if len(records) == 0 {
		return
	}
	op := &journalOp{records: records}
	op.durable = func() {
		l.durable = true
		l.line.confirm()
	}
	op.unwritable = func(err error) bool {
		b.logHeldOutput(err)
		return true
	}
	l.op = op
	b.trackOutput(op, naming)
	b.record(op)
}

func (b *bridge) outputAttempts(seq uint64) ([]JournalAttempt, bool) {
	var naming []JournalAttempt
	fresh := false
	for _, f := range b.unsealed {
		if f.after <= seq {
			naming = append(naming, f.attempt)
			fresh = fresh || !f.recorded
		}
	}
	return naming, fresh
}

func (b *bridge) recordNativePart(line *nativeLine) {
	naming, _ := b.outputAttempts(b.readSeq)
	if len(naming) == 0 {
		line.close()
		return
	}
	line.retain()
	op := &journalOp{
		records: []JournalRecord{{Kind: JournalOutput, Handovers: naming, Bytes: int(line.size)}},
		part:    line,
		durable: line.close,
		unwritable: func(err error) bool {
			b.logHeldOutput(err)
			return true
		},
	}
	b.trackOutput(op, naming)
	b.record(op)
}

func (b *bridge) recordSpoolCompletion(l *heldOutput, naming []JournalAttempt) {
	op := &journalOp{records: []JournalRecord{{Kind: JournalOutput, Handovers: naming, Final: true}}}
	op.unwritable = func(err error) bool {
		b.logHeldOutput(err)
		return true
	}
	op.durable = func() {
		metadata, err := projectNative(l.line.reader())
		if err != nil {
			b.failOutput(err)
			return
		}
		previous := l.op
		b.planOutputMetadata(l, metadata)
		if l.op == previous {
			l.durable = true
		}
	}
	l.op = op
	b.trackOutput(op, naming)
	b.record(op)
}

func (b *bridge) logHeldOutput(err error) {
	b.showOutputHold()
	if !b.outputHeldLogged {
		b.outputHeldLogged = true
		b.log.Printf("Claude Code's output waits for its record, and none of it is acted on: %v", err)
	}
}

func (b *bridge) failOutput(err error) {
	if b.outputError == nil {
		b.outputError = err
		b.log.Printf("cannot handle Claude Code's output: %v", err)
		if b.stopOutput != nil {
			b.stopOutput()
		}
	}
}

func (b *bridge) handedOver(d delivery) {
	b.unsealed = append(b.unsealed, unsealedFrame{attempt: JournalAttempt{ID: d.id, UUID: d.uuid}, message: d.message, after: b.readSeq})
}

func (b *bridge) notTaken(d delivery) {
	b.unsealed = slices.DeleteFunc(b.unsealed, func(f unsealedFrame) bool { return f.attempt.UUID == d.uuid })
	b.afterSeal()
}

func (b *bridge) seal(in resultInputs, open string) {
	limit, sealing := b.lineSeq, !in.listed
	if in.listed {
		for _, f := range b.unsealed {
			if f.after <= b.lineSeq && slices.Contains(in.named, f.attempt.UUID) && (!sealing || f.after > limit) {
				limit, sealing = f.after, true
			}
		}
	}
	if !sealing {
		return
	}
	var sealed []JournalAttempt
	b.unsealed = slices.DeleteFunc(b.unsealed, func(f unsealedFrame) bool {
		if f.after <= limit && (open == "" || f.attempt.UUID != open) {
			sealed = append(sealed, f.attempt)
			return true
		}
		return false
	})
	b.recordSealed(sealed, "")
}

func (b *bridge) drainOutput() {
	b.outputDrained = true
	var sealed []JournalAttempt
	for _, f := range b.unsealed {
		sealed = append(sealed, f.attempt)
	}
	b.unsealed = nil
	b.recordSealed(sealed, sealedByExit)
}

const sealedByExit = "exit"

func (b *bridge) recordSealed(sealed []JournalAttempt, reason string) {
	if len(sealed) > 0 {
		b.record(&journalOp{records: []JournalRecord{{Kind: JournalSealed, Handovers: sealed, Cause: reason}}, durable: func() {}, unwritable: keepTrying})
	}
	b.afterSeal()
}

func (b *bridge) afterSeal() {
	b.refreshOutputHold()
	if len(b.unsealed) == 0 {
		b.recordedTools = nil
	}
}

func (b *bridge) markFailedWrite() {
	if len(b.unsealed) == 0 || b.failedWriteQueued {
		return
	}
	var naming []JournalAttempt
	for _, f := range b.unsealed {
		naming = append(naming, f.attempt)
	}
	b.failedWriteQueued = true
	b.journalOps = append(b.journalOps, &journalOp{records: []JournalRecord{{Kind: JournalFailedWrite, Handovers: naming}},
		durable: func() { b.failedWriteQueued = false }, unwritable: keepTrying})
}
