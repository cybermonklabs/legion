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
// record it waits for (op) until that record is durable, and what the step rules read of it
// (heldHead) once a stop has read it.
type heldOutput struct {
	line            *nativeLine
	seq             uint64
	planned, result bool
	op              *journalOp
	durable         bool
	head            *nativeHead
	read            headRead
}

// headRead is how a held line reads (heldHead).
type headRead int

const (
	// headOK is a line whose head the step rules read.
	headOK headRead = iota
	// headPast is a line that changes nothing of the step: one the loop ignores as not JSON
	// (fromClaude), or one spooled for its length of a type no step rule reads (stepLine).
	headPast
	// headUnread is a line whose spool cannot be read, which ends the loop's handling of Claude
	// Code's output when it acts on it (actOn, failOutput): nothing is read past it.
	headUnread
)

// heldRead is the loop's step-end rules (stepState) applied, ahead of the loop, to the lines held
// behind their records, so that a pending stop reads where they end its step (heldEnd) while the
// loop acts on none of them. step is a copy of the bridge's step state, advanced once by each line
// as it is held, as the loop advances the bridge's when it acts on that line. gen is the step's
// generation (stepState.gen) when it was copied: a copy of another generation is made again and
// advanced by every held line. started and rowSeen are the frames the bridge wrote that a held row
// shows started and whether any frame the bridge wrote has a held row (frameRow), which decide an
// echo of the input as the loop will have decided it (echoTakesAfter). cancelledAt is the place of
// the first held row of each such frame that drops it unrun (droppedUnrun): the loop drops a frame
// a stop cancelled there when it acts on that row (frameLifecycle, heldDrop). end is the
// result the held lines end the step with, once one does, and endLine the line it came in; before
// counts the results and lifecycle rows held before that end. Where the loop acts on the input's
// final row while lines are held, the generation changes and the copy is made again from the lines
// still held, so before counts only those. unread is a held line the read cannot read
// (headUnread), past which it decides nothing.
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

// readHeld advances the held read by l, just held: the copy it holds by l alone, or, where it holds
// none of the bridge's step as it is now, a new copy by every held line. That costs one pass over
// the held lines for each stop that reads them, each step the loop begins, clears or ends the input
// of while lines are held, and each unread line the loop acts on (nextOutput); each line's head is
// read once (heldHead).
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

// apply advances r by l as the loop's handlers will advance the bridge's step when it acts on l
// (fromClaude): an echo of the input (echoed), an init (systemInit), a lifecycle row
// (commandLifecycle) and a result (result), each by the stepState rule its handler applies. A
// cancel's answer changes nothing of the step here: a held answer that Claude Code removed a frame
// is read by heldEnd, by the rule of the drop (unrunEnd), as is a held cancelled row of a frame a
// stop cancelled (cancelledAt), and the loop's own drop of the frame, when it acts on that answer,
// that row or a prompt check's result, ends the input or clears the step, a new generation.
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

// heldInterruptAnswer marks the pending stop's interrupt answered where head, of a held line, is
// Claude Code's answer to it: Claude Code read the interrupt, though the bridge has not acted on
// that answer, so at the stop's bound it counts as answered (stoppedAnotherTurn).
func (b *bridge) heldInterruptAnswer(head nativeHead) {
	if b.pendingStop != nil && head.Type == "control_response" && strings.HasPrefix(head.Response.RequestID, interruptPrefix) {
		b.interruptRead(head.Response.RequestID)
	}
}

// heldCancelAnswer marks Claude Code's answer to a cancel a stop wrote heard, whether it says Claude
// Code removed the frame (cancelledAnswer, the loop's own reading of it), and at, the place of the
// held line that holds it, where head, of that line, is that answer (cancelRequest) and the stop
// pressed with its records pending (pressedPending): Claude Code read the cancel, though the bridge
// has not acted on its answer, so the stop waits for it no longer (awaitsTarget), and an answer that
// it removed the frame ends the frame's part in the stop's step (heldEnd). Acting on the answer
// later still withdraws the frame (cancelAnswered), once, and a stop settled from held lines waits
// for that until its margin (heldWaits), so that it names a withdrawal that becomes durable by then.
// A stop whose records were durable at its press reads the answer only when the loop acts on it, so
// a withdrawal that becomes durable meanwhile is named.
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

// heldEnd is whether the held lines, l just held among them, end the pending stop's step with its
// interrupt (resultLine.interrupted), so that the stop is settled from them before the loop acts on
// them (settleHeld), as the loop's rules read them (heldRead). The interrupt is sent, the turn is
// the stop's, and no frame is being recorded. A held result that ends the step before the line that
// drops the last of its frames, Claude Code's answer that removed the frame or its cancelled row,
// whichever came first (heldDrop), ends it, as the loop acts on that result first. Otherwise, where
// the held lines drop each frame the step is taking, the step ends as the loop's drop of them ends
// it (unrunEnd): at once where no turn ran on it, or as at its input's final row, with the result
// of another turn held for it (inputEnd), interrupted; otherwise with the first held result that
// ends the step. Where the held lines leave a frame the step is taking, only a stop that pressed
// with its records pending (pressedPending) is settled so, at the held line that ends the step by
// the loop's rules: a result that is the step's own, neither another turn's nor a command's, or the
// input's final row where another turn's result is held for the step.
//
// A stop whose records were durable at its press is settled so only where its step takes no frame,
// at its own result held as l, with no result or lifecycle row held before it. Its lines wait
// behind another record, which outlasts no outage of its own, so it waits for the loop to act on
// them and names what they withdraw, and only a stop pressed with its records pending, which an
// outage may hold past its bound, answers from the held lines without it.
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

// heldHead is what the step rules read of l, read once, as the loop reads l when it acts on it
// (actOn, fromClaude): the whole line decoded as nativeHead, and how it reads. A line spooled for
// its length is read whole only where its type, and isReplay of a user line, make it one
// fromClaude reads for a step or a stop (stepLine, projectNative), since the loop reads it whole
// too; any other changes nothing of the step whether or not the loop can decode it.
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

// readFailure is r, keeping the error of a read of it that failed, its end aside.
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
// until Claude Code's drained exit seals every turn. The held read is read again from the bridge's
// step once the loop has acted on the line it could not read, and dropped with the held answers
// once no line is held.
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
