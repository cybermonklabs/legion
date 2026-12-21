package claudebridge

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
)

// Output after a hand-over (the journal's output records): from a frame's hand-over until
// the turn that holds it is sealed, the bridge records Claude Code's output before it acts on it.
// The first assistant line after a frame is handed over, and each assistant line with a tool_use
// id not recorded yet, gets an output record naming every frame of the turn not answered not
// taken; that line and every later one wait, in the order Claude Code wrote them, until the record
// is durable. Each line of such a turn that shows a row of the conversation under a uuid of Claude
// Code's, an answer or a tool result, gets an observed_row record of its exact bytes too
// (observeRow), and waits for it the same way. A record asked for while a batch is being made
// durable joins the next batch (pumpJournal), so a line waits for the rest of the batch in flight
// and its own.
//
// A frame's turn is sealed by a result that names it or a frame handed over after it, by a result
// that lists no inputs at all, and by Claude Code's drained exit; a result that names neither, a
// background turn's or one Claude Code wrote while the frame still waited in its queue, seals
// nothing. While the journal cannot record, the held output is read on up to
// recordingBacklogLimit and Claude Code's stdout is then left unread, but for a stop waiting for
// its answer, which reads on into the spool up to stopSpoolLimit more; a failed append during a
// turn that holds a hand-over queues a failed_write marker naming its frames, written with the held
// records once the journal records again.

// unsealedFrame is a frame handed over whose turn is not sealed: its attempt, the count of lines
// read before its hand-over (a line read from then on may be its output), and whether an output
// record names it yet.
type unsealedFrame struct {
	attempt  JournalAttempt
	message  string
	after    uint64
	recorded bool
}

// heldOutput is a line of Claude Code's stdout read and not yet acted on: its place among the
// lines read, whether its record is decided (planned) and whether it is a result, the output
// record it waits for (op) until that record is durable, and what a pending stop read of it
// (head).
type heldOutput struct {
	line            *nativeLine
	seq             uint64
	planned, result bool
	op              *journalOp
	durable         bool
	head            *lineHead
}

// lineHead is what a stop reads of a held line (heldEnd, heldInterruptAnswer, heldCancelAnswer): its
// type and subtype, a result's terminal reason and the inputs it names, a lifecycle row's command
// and state, and a control response's request id, subtype and answer. The subtypes, the command, the
// state and the answer are read raw and decoded where they are used (decoded), so a value of an
// unexpected type costs that field alone, not the type and result fields every held line is read for.
type lineHead struct {
	Type             string          `json:"type"`
	Subtype          json.RawMessage `json:"subtype"`
	TerminalReason   string          `json:"terminal_reason"`
	UserMessageUUID  json.RawMessage `json:"user_message_uuid"`
	UserMessageUUIDs json.RawMessage `json:"user_message_uuids"`
	CommandUUID      json.RawMessage `json:"command_uuid"`
	State            json.RawMessage `json:"state"`
	Response         struct {
		RequestID string          `json:"request_id"`
		Subtype   json.RawMessage `json:"subtype"`
		Body      json.RawMessage `json:"response"`
	} `json:"response"`
}

// readClaude takes a line read from Claude Code's stdout: acted on at once where no line is held
// before it, no handover record is being made durable and it needs no record, and otherwise held.
// Held lines that show the pending stop's step ended with its interrupt settle that stop at once
// (heldEnd).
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
	b.heldInterruptAnswer(l)
	b.heldCancelAnswer(l)
	if b.heldEnd(l) {
		b.settleHeld(b.pendingStop)
	}
}

// heldInterruptAnswer marks the pending stop's interrupt answered where l, held, is Claude Code's
// answer to it: Claude Code read the interrupt, though the bridge has not acted on that answer, so
// at the stop's bound it counts as answered (stoppedAnotherTurn).
func (b *bridge) heldInterruptAnswer(l *heldOutput) {
	if b.pendingStop == nil || l.line.file != nil && l.line.size > nativeReadBuffer {
		return
	}
	if head := l.readHead(); head.Type == "control_response" && strings.HasPrefix(head.Response.RequestID, interruptPrefix) {
		b.interruptRead(head.Response.RequestID)
	}
}

// heldCancelAnswer marks Claude Code's answer to a cancel a stop wrote heard where l, held, is that
// answer (cancelRequest) and the stop pressed with its records pending (pressedPending): Claude Code
// read the cancel, though the bridge has not acted on its answer, so the stop waits for it no longer
// (awaitsTarget), and cancelled true is Claude Code's word that it removed the frame from its queue
// unrun, which ends the frame's part in the stop's step (heldEnd). Acting on the answer later still
// withdraws the frame (cancelAnswered), and a stop settled from held lines waits for that until its
// margin (heldWaits), so that it names a withdrawal that becomes durable by then. A stop whose
// records were durable at its press reads the answer only when the loop acts on it, so a withdrawal
// that becomes durable meanwhile is named.
func (b *bridge) heldCancelAnswer(l *heldOutput) {
	if len(b.cancelling) == 0 || l.line.file != nil && l.line.size > nativeReadBuffer {
		return
	}
	head := l.readHead()
	id := head.Response.RequestID
	c, ok := b.cancelling[id]
	if head.Type != "control_response" || !ok || c.heard || !c.p.pressedPending {
		return
	}
	var answer struct {
		Cancelled bool `json:"cancelled"`
	}
	c.heard = true
	c.removed = decoded[string](head.Response.Subtype) == "success" && json.Unmarshal(head.Response.Body, &answer) == nil && answer.Cancelled
	b.cancelling[id] = c
	b.resumeStop(c.p)
}

// heldEnd is whether the held lines, l just held among them, end the pending stop's step with its
// interrupt (resultLine.interrupted), so that the stop is settled from them before the loop acts on
// them (settleHeld); only a held result or a heard answer to a cancel (heldCancelAnswer) can make
// them do so. The interrupt is sent, the turn is the stop's, and no frame is being recorded. Where
// the step is taking no frame, the end is a held result that is no other turn's (anotherTurns), as
// at the step's own result. Where Claude Code's heard answer says its cancel removed each frame the
// step is taking, its input has ended (inputEnded), and the step ends with the first result after
// it, held already for the step (nativeStep.deferred) or held among the lines, whatever it names;
// where no turn ran on the step, none held either, and no result is held, it ends at the drop itself
// (endUnrunStep), since none will come. Where Claude Code kept a frame the step is taking, with no
// such answer, only a stop that pressed with its records pending (pressedPending) is settled so, and
// only at a held result that is no other turn's: that result ends the turn that ran the frame, while
// another turn's result leaves a frame Claude Code may still hold queued, to run after the stop. No
// held line before that result may be a command's lifecycle or a line it cannot read, either of
// which could make it a command's result or another step's; for a stop that pressed with its
// records pending, neither is a queued or cancelled row of a frame it cancelled, nor, where Claude
// Code kept a frame the step is taking, the started row of the step's input. For any other stop, no
// held line before l may be a result or a lifecycle row at all, and l must be the result.
func (b *bridge) heldEnd(l *heldOutput) bool {
	p := b.pendingStop
	if p == nil || p.deferred || p.held || b.turn == "" || b.recording || b.seeding || b.commandResult {
		return false
	}
	if l.line.file != nil && l.line.size > nativeReadBuffer {
		return false
	}
	if head := l.readHead(); head.Type != "result" && (head.Type != "control_response" || !b.cancelling[head.Response.RequestID].heard) {
		return false
	}
	kept := slices.ContainsFunc(b.taking, func(d delivery) bool { return !b.heldRemoved(p, d.uuid) })
	if kept && !p.pressedPending {
		return false
	}
	dropped := len(b.taking) > 0 && !kept
	if dropped && !slices.ContainsFunc(b.taking, func(d delivery) bool { return d.uuid == b.input.uuid }) {
		return false
	}
	if dropped && b.input.hasDeferred {
		return b.input.deferred.interrupted()
	}
	ran := b.input.initialized || b.foreignTurn
	for _, held := range b.backlog {
		head := held.readHead()
		switch head.Type {
		case "":
			return false
		case "command_lifecycle":
			if !p.pressedPending {
				return false
			}
			command, state := b.lineUUID(decoded[string](head.CommandUUID)), decoded[string](head.State)
			h := b.handed[command]
			cancelled := h != nil && h.stop == p && (state == "queued" || state == "cancelled")
			if !cancelled && !(kept && command == b.input.uuid && state == "started") {
				return false
			}
		case "system":
			ran = ran || decoded[string](head.Subtype) == "init"
		case "result":
			if held != l && !p.pressedPending || !(resultLine{terminalReason: head.TerminalReason}).interrupted() {
				return false
			}
			return dropped || !b.anotherTurns(b.lineUUID(decoded[string](head.UserMessageUUID)), b.lineUUIDs(decoded[[]string](head.UserMessageUUIDs)), b.claudeVersion)
		}
	}
	return dropped && !ran
}

// readHead reads l's lineHead once, its Type empty where l is no JSON object it can read. A line
// spooled for its length is read by projectNative, which keeps no terminal reason.
func (l *heldOutput) readHead() lineHead {
	if l.head != nil {
		return *l.head
	}
	var data []byte
	var err error
	switch {
	case l.line.file == nil:
		data = l.line.data
	case l.line.size <= nativeReadBuffer:
		data, err = io.ReadAll(l.line.reader())
	default:
		data, err = projectNative(l.line.reader())
	}
	var head lineHead
	if err != nil || json.Unmarshal(data, &head) != nil {
		head = lineHead{}
	}
	l.head = &head
	return head
}

// planBacklog decides the record of each held line in order, through the first result line: the
// result may seal the turn, so the lines after it are decided once it has been acted on.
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

// nextOutput is the oldest held line, taken off the backlog, where the loop may act on it: none
// while a handover record is being made durable, and none while that line waits for its record,
// until Claude Code's drained exit seals every turn.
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
	return l
}

// actOn releases a complete line only after its journal barrier. The existing parser may allocate
// for a large, now durable line; that transient allocation is not unconfirmed held-output memory.
// A stop settled from held lines with its records pending answers once the loop has acted on them
// and what they withdraw is durable (answerSettled), unless its margin passed first.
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

// planOutput decides whether l needs an output record, and queues that record.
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

// Lines without new metadata still follow earlier appends. An empty append is a flush in the
// journal; queuing it behind the earlier operations preserves local-and-store ordering without
// inventing an assistant output record for a control response or lifecycle line.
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
		// names, beside each tool request's id, is its tool's name, which a restart that finds
		// the take with its row missing tells the person (reportIncomplete).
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

// recordNativePart journals partial lines in bounded chunks, each read from the spool as its
// record is appended (journalOp.part). The reader's byte budget is released by durability, not by
// writing the spool, so a blocked store pauses even an incomplete line.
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

// recordSpoolCompletion follows every chunk of a complete line. Only after that barrier may
// metadata be decoded; tool ids then have their own durable record before normal handling.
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

// handedOver starts the turn of d's frame, which the bridge has just handed over.
func (b *bridge) handedOver(d delivery) {
	b.unsealed = append(b.unsealed, unsealedFrame{attempt: JournalAttempt{ID: d.id, UUID: d.uuid}, message: d.message, after: b.readSeq})
}

// notTaken drops d's frame from its turn: output after it is not its own.
func (b *bridge) notTaken(d delivery) {
	b.unsealed = slices.DeleteFunc(b.unsealed, func(f unsealedFrame) bool { return f.attempt.UUID == d.uuid })
	b.afterSeal()
}

// seal seals, at the result line just acted on (lineSeq), the turns it ended: every frame handed
// over before it where it lists no inputs, and otherwise every frame handed over no later than the
// newest frame it names. open is the input of the step that result was another turn's result for
// (anotherTurnsResult), and "" otherwise: that frame's own turn is still to come, so it is not
// sealed.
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

// drainOutput seals every turn at Claude Code's drained exit, after which no held line waits for
// its record. The sealed record says so (sealedByExit): no result ended those turns.
func (b *bridge) drainOutput() {
	b.outputDrained = true
	var sealed []JournalAttempt
	for _, f := range b.unsealed {
		sealed = append(sealed, f.attempt)
	}
	b.unsealed = nil
	b.recordSealed(sealed, sealedByExit)
}

// sealedByExit is the Cause of a sealed record of turns Claude Code's exit sealed.
const sealedByExit = "exit"

func (b *bridge) recordSealed(sealed []JournalAttempt, reason string) {
	if len(sealed) > 0 {
		b.record(&journalOp{records: []JournalRecord{{Kind: JournalSealed, Handovers: sealed, Cause: reason}}, durable: func() {}, unwritable: keepTrying})
	}
	b.afterSeal()
}

// afterSeal forgets the recorded tool_use ids once no turn holds a hand-over.
func (b *bridge) afterSeal() {
	b.refreshOutputHold()
	if len(b.unsealed) == 0 {
		b.recordedTools = nil
	}
}

// markFailedWrite queues, after a failed append during a turn that holds a hand-over, the marker
// naming the turn's frames, which the journal writes once it records again: no restart replays
// them on complete context loss (replayBar).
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
