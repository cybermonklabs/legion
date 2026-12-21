package claudebridge

import (
	"cmp"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	initializeTimeout = 30 * time.Second
	initializeID      = "legion-initialize"
	interruptPrefix   = "legion-interrupt-"
	cancelPrefix      = "legion-cancel-"
)

const (
	// legacyStopBound is the bound of a stop whose line states no wait, as claude-envoy 7.3.0 to
	// 10.0.6 write it: those releases give the stop up at 3.5 s and drop an answer that comes later.
	legacyStopBound = 3 * time.Second
	// stopAnswerRoom is the part of the wait a stop's line states that the bridge leaves for its
	// answer to reach the plugin.
	stopAnswerRoom = 500 * time.Millisecond
	// pendingMargin is how long before its bound a stop pressed with its records pending, settled
	// from lines held behind them, stops waiting for the loop to act on those lines and for the
	// withdrawals they make to be durable (heldWaits): it then answers without what is not durable
	// yet, so that its answer, with the time Dispatch's route takes, still comes within the bound
	// Dispatch counts from the press, whatever the outage that holds those lines.
	pendingMargin = 500 * time.Millisecond
	// maxStopWait is the longest wait a stop's line may state: Dispatch's route gives a stop up
	// within seconds, and a longer bound would hold the stop's queue for nothing.
	maxStopWait = 60 * time.Second
)

// The outcomes of a stop's answer (InboxAnswer.Outcome), as claude-envoy's stopTurn reads them
// (packages/claude-envoy/src/legion-inbox.ts): the stop withdrew the lines it names, the turn it
// names does not run, or the stop was not taken.
const (
	stopStopped  = "stopped"
	stopNothing  = "nothing"
	stopNotTaken = "not_taken"
)

// stopRequest is a stop line: wait is how long its plugin waits for the answer (wait_ms), and 0
// where the line states none.
type stopRequest struct {
	id, turn string
	wait     time.Duration
	answer   chan<- InboxAnswer
}

// bound is how long a stop of req waits for its step's result before it is answered without one:
// the line's wait less stopAnswerRoom, so the answer reaches the plugin while it still waits, or
// legacyStopBound where the line states no wait.
func (req stopRequest) bound() time.Duration {
	if req.wait == 0 {
		return legacyStopBound
	}
	return req.wait - stopAnswerRoom
}

// turnStop belongs to the current step of the named turn. It captures the deliveries queued
// before its press, those whose seq is below before. No step can start until the result resolves
// the stop (or its bound expires), so those still queued and the current, still unechoed taking
// deliveries are all the deliveries of the bridge's queue and step the press can withdraw. A
// captured delivery the transcript's read shows written leaves the queue, and the capture with it
// (reconciled); a delivery queued after the press is never captured. It also withdraws each
// person's Send it cancelled that Claude Code drops unrun (turnRecords). targetRecords counts the
// records of its turn that are not durable yet, pressed is whether it has sent its cancels and
// interrupt (pressStop), and pressedPending whether it sent them with those records pending. Only
// such a stop reads Claude Code's held answers to its cancels and settles from held lines without
// its records (heldCancelAnswer, heldEnd, settleHeld): a store that missed the press's wait, or a
// journal that cannot record, is the outage that may hold those lines past the stop's bound. Any
// other stop settles from held lines only at a held result of its own step that takes no frame, and
// otherwise once the lines are acted on, so it names a withdrawal that became durable meanwhile.
//
// interruptAnswered is whether Claude Code answered the interrupt the stop sent (interruptFrom).
// cancelBy is when the stop gives up waiting for Claude Code's answers to the cancels it sent
// (cancelAnswerBound), and cancelsLapsed whether that time has passed with one unanswered.
//
// The result fills in what the stop is settled with (settleStop): whether it aborted the step,
// whether a step of the bridge's was open, the deliveries queued by then (seq below ended) and the
// taking deliveries it ended without their echo. readFrom is the first read of the transcript
// that can settle the stop, one that starts after the result, where a taking delivery carries a
// native UUID the result does not show Claude Code dropped unrun at its prompt check
// (droppedAtCheck), and 0 where none does (reconciled). withdrawn is the Dispatch message ids of
// the deliveries it has withdrawn, which its one answer names: those it captured, withdrawn at once
// where a read that failed reached it (withdrawCaptured), and those it withdraws as it settles.
//
// held is a stop settled from lines read and held, not acted on, that end its step (settleHeld). It
// stays the pending stop until the loop acts on those lines, which only end the turn (result,
// endUnrunStep). answer is the answer it gave, which a later request of its turn gets too.
// outcome is the answer of a stop settled while a withdrawal of it waits for its record
// (pendingWithdrawal), or, pressed with its records pending, while lines it settled from wait for
// the loop (heldWaits), which it gives once nothing of it waits, or at its bound, or for such a
// stop at its margin, pendingMargin before that bound (recordBound).
type turnStop struct {
	// id names p in each record it makes (JournalRecord.Stop). Every stop of one turn gives the
	// same words (stopReason), so a released record undoes by it only what its own stop recorded.
	id              string
	requests        []stopRequest
	before          uint64
	deferred, retry bool
	probeFailed     bool
	bound           <-chan time.Time
	margin          <-chan time.Time
	started         time.Time

	pressed           bool
	pressedPending    bool
	pressBy           <-chan time.Time
	cancels           []string
	cancelBy          <-chan time.Time
	cancelsLapsed     bool
	interruptFrom     uint64
	interruptAnswered bool

	aborted, stepped bool
	ended            uint64
	taking           []delivery
	readFrom         uint64
	withdrawn        []string
	targetRecords    int
	// intents is p's record of each Send it targets (holdIntents, recordIntents), which every
	// answer but stopped drops (releaseStop). resulted is whether p's result, or what stands for
	// one, has come (stopResulted), and released whether p did not take, so that it gave back what
	// it took out (releaseStop).
	intents            []JournalRecord
	resulted, released bool

	held    bool
	answer  *InboxAnswer
	outcome string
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
	b.startQueued()
}

func (b *bridge) writeControl(id, subtype string) {
	b.writeClaude(map[string]any{"type": "control_request", "request_id": id,
		"request": map[string]string{"subtype": subtype}})
}

// controlResponse acts on Claude Code's answer to a control request of the bridge's; body is the
// answer's own response object.
func (b *bridge) controlResponse(id, subtype string, body json.RawMessage) {
	switch {
	case id == initializeID && b.initializeBound != nil && !b.claudeExited && (subtype == "success" || subtype == "error"):
		b.log.Printf("initialize control response: %s", subtype)
		b.initializeBound = nil
		b.releaseStartup()
	case strings.HasPrefix(id, interruptPrefix):
		// A success also comes for an idle or dropped interrupt. Only the step's result can
		// tell us how it ended; keeping the request id here also identifies late acknowledgments.
		b.log.Printf("interrupt control response %s: %s", id, subtype)
		b.interruptRead(id)
	case strings.HasPrefix(id, cancelPrefix):
		b.cancelAnswered(id, subtype, body)
	}
}

// interruptRead marks the pending stop's interrupt answered where id, the request id of an
// interrupt Claude Code answered, is that stop's interrupt or its retry's: Claude Code read it.
func (b *bridge) interruptRead(id string) {
	n, err := strconv.ParseUint(strings.TrimPrefix(id, interruptPrefix), 10, 64)
	if p := b.pendingStop; err == nil && p != nil && p.interruptFrom != 0 && n >= p.interruptFrom {
		p.interruptAnswered = true
	}
}

func (b *bridge) requestStop(req stopRequest, deferred bool) {
	b.expireStopIfReady()
	switch {
	case b.claudeExited:
		req.answer <- InboxAnswer{ID: req.id, Error: errClaudeExited.Error()}
		b.log.Printf("stop %s of turn %s: %s", req.id, req.turn, errClaudeExited)
	case b.turn == "" || req.turn != b.turn:
		req.answer <- InboxAnswer{ID: req.id, OK: true, Outcome: stopNothing}
		b.log.Printf("stop %s of turn %s: nothing in 0 ms, withdrew []", req.id, req.turn)
	case b.pendingStop != nil && b.pendingStop.answer != nil:
		answer := *b.pendingStop.answer
		answer.ID = req.id
		req.answer <- answer
		b.log.Printf("stop %s of turn %s: %s, as stop %s was", req.id, req.turn, answer.Outcome, b.pendingStop.requests[0].id)
	case b.pendingStop != nil:
		b.pendingStop.requests = append(b.pendingStop.requests, req)
		b.log.Printf("stop %s joins stop %s", req.id, b.pendingStop.requests[0].id)
	default:
		b.pendingStop = &turnStop{
			id: uuid.NewString(), requests: []stopRequest{req}, before: b.arrivals, deferred: deferred,
			bound: b.cfg.clock().After(req.bound()), margin: b.cfg.clock().After(req.bound() - pendingMargin), started: time.Now(),
		}
		switch {
		case b.recordingFrame != nil:
			b.stopRecording(b.pendingStop)
		case deferred:
			b.log.Printf("stop %s waits for Claude Code's output", req.id)
		default:
			b.sendFirstInterrupt()
		}
	}
}

// sendFirstInterrupt presses p: it records p's turn (turnRecords) and the withdrawal of each Send
// saved in the bridge's queue (withdrawQueuedFirst), and sends p's cancels and its interrupt
// (recordAndPress). p's intents count from now (holdIntents), not only once they are durable.
func (b *bridge) sendFirstInterrupt() {
	b.expireStopIfReady()
	p := b.pendingStop
	if p == nil {
		return
	}
	p.deferred = false
	records, cancels := b.turnRecords(p)
	p.intents = records
	b.holdIntents(p, records)
	b.recordAndPress(p, records, cancels, b.withdrawQueuedFirst(p))
}

// holdIntents gives each attempt a record of records, p's, targets (JournalStopTarget) that intent
// at once, as indexJournal does once the record is durable: a store that stalls past the press's
// wait must not let a read that decides an owed Send first (decideOwed) hand that Send over again,
// or a late decision miss the stop's meaning to withdraw it (recoverAttempt, recoverTake,
// replayBar). The intent decides nothing until p answers stopped (intentWaits): any other answer
// drops it (releaseStop).
func (b *bridge) holdIntents(p *turnStop, records []JournalRecord) {
	for _, r := range records {
		if r.Kind != JournalStopTarget {
			continue
		}
		if s := b.stateOf(JournalAttempt{ID: r.ID, UUID: r.UUID}); s.stopTarget == nil {
			s.stopTarget, s.intentOf = &r, p
		}
	}
}

// withdrawQueuedFirst takes out of the bridge's queue each person's Send p captured whose line
// the journal holds saved behind undecided input (delivery.line), and each card of claude-envoy
// 7.3.0 to 10.0.6 of a Send the bridge holds no attempt of that came before p (withdrawCards), and
// answers p's withdrawal of them, nil where there is none. Their withdrawn records join the
// records p makes durable before its cancels and interrupt, so that no restart hands them over
// (restoreHeld and answeredAsCard read withdrawals): they are withdrawn, and p names them, once
// those records are durable (withdrawRecorded). Any other queued line waits for the step's result,
// which decides whether p withdraws it at all (withdrawForStop).
func (b *bridge) withdrawQueuedFirst(p *turnStop) *pendingWithdrawal {
	w := &pendingWithdrawal{p: p, reason: stopReason(p)}
	b.withdrawCards(w)
	n := len(b.captured(p))
	var kept []delivery
	for _, d := range b.queue[:n] {
		if send, ok := b.sendOf(d); ok && d.line != nil {
			w.lines = append(w.lines, withheldLine{d: d, send: send})
			continue
		}
		kept = append(kept, d)
	}
	if len(w.lines) == 0 {
		return nil
	}
	b.queue = append(kept, b.queue[n:]...)
	return w
}

// withdrawCards adds to w each card of claude-envoy 7.3.0 to 10.0.6 of a Send the bridge holds no
// attempt of that came before w's stop: each held while Dispatch's record of its Send is read
// (readCardWithdrawal), whose wait it ends, the read under way and any wait before the next ending
// in nothing (cardReadEnded), and each that waits in the queue (queuedCard), which it takes out. A
// card names its Send only in its envelope, so a stop that matches queued lines by Dispatch message
// misses it, and the card, read or handed over after the stop, would run the Send. The bridge
// holds nothing else of such a Send, and those releases keep no withdrawal record of their own, so
// the stop withdraws each card as a saved line, once its withdrawn record is durable. Before any
// read of the transcript has succeeded, Claude Code may have run a card's Send before a restart,
// which only such a read can show: each card then waits under the stop's intent (cardIntents), a
// held one in the queue, for a read that decides it (answeredTargetedCard).
func (b *bridge) withdrawCards(w *pendingWithdrawal) {
	if b.native == nil {
		for _, id := range slices.Sorted(maps.Keys(b.cardReads)) {
			c := b.cardReads[id]
			delete(b.cardReads, id)
			for _, card := range c.cards {
				b.deliver(card)
			}
		}
		return
	}
	for _, id := range slices.Sorted(maps.Keys(b.cardReads)) {
		c := b.cardReads[id]
		delete(b.cardReads, id)
		send := delivery{id: id, uuid: c.cards[0].uuid, message: c.message}
		for _, card := range c.cards {
			w.lines = append(w.lines, withheldLine{d: card, send: send, read: true})
		}
	}
	n := len(b.captured(w.p))
	var kept []delivery
	for _, d := range b.queue[:n] {
		if send, ok := b.queuedCard(d); ok {
			w.lines = append(w.lines, withheldLine{d: d, send: send})
			continue
		}
		kept = append(kept, d)
	}
	if len(kept) < n {
		b.queue = append(kept, b.queue[n:]...)
	}
}

// cardIntents is p's intent to withdraw each card of claude-envoy 7.3.0 to 10.0.6 that
// withdrawCards leaves waiting for a read of the transcript, none having succeeded: each card held
// while Dispatch's record of its Send is read, and each queued card of a Send the bridge holds no
// attempt of (queuedCard). A restart that finds the intent decides the card as this bridge does.
func (b *bridge) cardIntents(p *turnStop) []JournalRecord {
	if b.native != nil {
		return nil
	}
	var records []JournalRecord
	intend := func(send delivery) {
		records = append(records, JournalRecord{Kind: JournalStopTarget, ID: send.id, UUID: send.uuid, DispatchMessageID: send.message, Stop: p.id, Reason: stopReason(p)})
	}
	for _, id := range slices.Sorted(maps.Keys(b.cardReads)) {
		c := b.cardReads[id]
		intend(delivery{id: id, uuid: c.cards[0].uuid, message: c.message})
	}
	for _, d := range b.captured(p) {
		if send, ok := b.queuedCard(d); ok {
			intend(send)
		}
	}
	return records
}

// queuedCard is the Send of which d, a queued line, is a card of claude-envoy 7.3.0 to 10.0.6, and
// whether a stop withdraws it: a card answeredAsCard would read Dispatch's record for or hand over,
// of a Send the bridge holds no attempt of (heldAttempt), that no stop withdrew, and of which the
// loaded transcript holds no row (ranAsAttempt).
func (b *bridge) queuedCard(d delivery) (delivery, bool) {
	send, ok := cardSend(d)
	if !ok {
		return delivery{}, false
	}
	_, withdrawn := b.withdrawnSends[send.message]
	if _, hold := b.heldAttempt(send.message); hold != cardFree || withdrawn || b.ranAsAttempt(send.message) {
		return delivery{}, false
	}
	return send, true
}

// cardSend is the person's Send of which d is a card of claude-envoy 7.3.0 to 10.0.6, and whether d
// is one: a line with no message and no UUID of its own whose envelope names the Send
// (legacyCardMessage).
func cardSend(d delivery) (delivery, bool) {
	if !d.derived || d.message != "" {
		return delivery{}, false
	}
	message, ok := legacyCardMessage(d.id, d.content)
	if !ok {
		return delivery{}, false
	}
	return delivery{id: d.id, uuid: d.uuid, message: message}, true
}

// handedSendOf is the person's Send d, a frame the bridge handed over, is a delivery of, and
// whether it is one: as sendOf, and a card of claude-envoy 7.3.0 to 10.0.6 (cardSend), which a stop
// cancels, targets with its intent and withdraws as it does any person's Send it handed over.
// Without its intent a restart that finds no row of the card hands it over again.
func (b *bridge) handedSendOf(d delivery) (delivery, bool) {
	if send, ok := b.sendOf(d); ok {
		return send, true
	}
	return cardSend(d)
}

// pressBound is how long a stop waits for its records to be durable before it sends its cancels
// and interrupt anyway, with the records pending: so a stalled store or a journal rewrite at the
// press still lets the stop stop Claude Code within the 2 s Legion promises.
const pressBound = time.Second

// cancelAnswerBound is how long a stop waits for Claude Code's answers to the cancels it sent, and
// for the own evidence of each frame whose cancel Claude Code answered false (awaitsEvidence),
// before it settles without them (lapseCancels): with pressBound before the press, the stop still
// answers within the 2 s Legion promises where Claude Code answers a cancel late or never, as a
// release whose version the probe could not tell may. A frame whose cancel it did not hear answered
// is withdrawn only once Claude Code reports it dropped unrun (withdrawCancelled).
const cancelAnswerBound = time.Second

// recordAndPress records p's records, with those of w, a withdrawal of p's whose records must be
// durable first, where there is one, and, where the journal records, sends p's cancels and its
// interrupt only once those records are durable, so that no restart can hand over again a frame p
// stopped while a crash before the records would leave that frame free to run (pressStop). The log
// gives that wait. A wait past pressBound, and a journal that does not record, have p press with
// its records pending (expirePress); p still answers within its bound, and waits for the records
// within that bound too (awaitsTarget, awaitsWithdrawal), but where it settles from lines held, not
// acted on (settleHeld), which waits only for the withdrawals among them.
func (b *bridge) recordAndPress(p *turnStop, records []JournalRecord, cancels []string, w *pendingWithdrawal) {
	if w != nil {
		records = append(records, b.withdrawalRecords(w)...)
	}
	if len(records) == 0 {
		b.pressStop(p, nil)
		return
	}
	p.cancels = cancels
	recorded := time.Now()
	p.targetRecords++
	op := &journalOp{records: records}
	op.durable = func() {
		b.log.Printf("stop %s holds the records of its turn durable in %d ms: no restart hands their frames over again", p.requests[0].id, time.Since(recorded).Milliseconds())
		p.targetRecords--
		if w != nil {
			b.withdrawRecorded(w)
		}
		b.pressStop(p, p.cancels)
		b.resumeStop(p)
	}
	op.unwritable = func(err error) bool {
		if op.abandoned {
			return false
		}
		b.log.Printf("stop %s presses with the records of its turn pending: the journal cannot record them: %v", p.requests[0].id, err)
		b.pressStop(p, p.cancels)
		return true
	}
	if w != nil {
		w.op = op
		b.withdrawing = append(b.withdrawing, w)
	}
	b.record(op)
	if !b.journalWritable() {
		b.log.Printf("stop %s presses with the records of its turn pending: the journal does not record", p.requests[0].id)
		b.pressStop(p, cancels)
		return
	}
	if !p.pressed {
		p.pressBy = b.cfg.clock().After(pressBound)
	}
}

// waitingPress is the stop that waits for its records before it presses (recordAndPress), if one
// does; pressBound is the end of that wait.
func (b *bridge) waitingPress() *turnStop {
	if p := b.pendingStop; p != nil && !p.pressed && p.pressBy != nil {
		return p
	}
	for _, p := range b.settling {
		if !p.pressed && p.pressBy != nil {
			return p
		}
	}
	return nil
}

func (b *bridge) pressBoundPassed() <-chan time.Time {
	if p := b.waitingPress(); p != nil && !b.claudeExited {
		return p.pressBy
	}
	return nil
}

// expirePress presses the stop whose records were not durable within pressBound, as a journal
// that cannot record has it press: with those records pending.
func (b *bridge) expirePress() {
	p := b.waitingPress()
	b.log.Printf("stop %s presses with the records of its turn pending: they were not durable within %v", p.requests[0].id, pressBound)
	b.pressStop(p, p.cancels)
}

// owedSends is each attempt of a person's Send a restart left owed, its read having failed, in a
// stable order.
func (b *bridge) owedSends() []JournalAttempt {
	var owed []JournalAttempt
	for a, s := range b.attempts {
		if s.outcome == recoveredOwed && s.handover != nil && s.handover.DispatchMessageID != "" && !s.taken {
			owed = append(owed, a)
		}
	}
	slices.SortFunc(owed, func(x, y JournalAttempt) int { return cmp.Compare(x.UUID, y.UUID) })
	return owed
}

// pressStop sends p's cancels and then its interrupt, once. A stop answered meanwhile, at its bound,
// sends neither; one whose step ended meanwhile sends only the cancels, of the frames still
// unstarted, its interrupt having no step to stop. p's interrupt is sent again at its step's init
// where the step had none yet (retry); interruptFrom is the first interrupt p sent, whose answer,
// or its retry's, tells that Claude Code read it. p waits for its cancels' answers only until
// cancelBy (cancelAnswerBound). It keeps whether its records were still pending (pressedPending).
func (b *bridge) pressStop(p *turnStop, cancels []string) {
	if p.pressed || p.answer != nil || b.claudeExited || b.toClaude.closed {
		return
	}
	p.pressed, p.pressedPending = true, p.targetRecords > 0
	for _, uuid := range cancels {
		if h := b.handed[uuid]; h != nil && h.stop == nil && b.unstarted(h) {
			h.stop = p
			b.writeCancel(p, uuid)
			if p.cancelBy == nil {
				p.cancelBy = b.cfg.clock().After(cancelAnswerBound)
			}
		}
	}
	if b.pendingStop == p && !p.held {
		p.retry = b.stepping() && (!b.input.initialized || b.commandInit || b.commandResult)
		b.interrupt()
		p.interruptFrom = b.interrupts
	}
}

// cancelRequest is a cancel_async_message a stop wrote (writeCancel): the stop, and the frame it
// names. heard is Claude Code's answer to it being read and held, not acted on yet, where the stop
// pressed with its records pending (heldCancelAnswer), removed that answer being cancelled true,
// and heardAt the place among the lines read of the held line that holds it.
type cancelRequest struct {
	p              *turnStop
	uuid           string
	heard, removed bool
	heardAt        uint64
}

// turnRecords is the record of p's turn, a JournalStopTarget for each frame the bridge handed over
// that Claude Code holds no final state of, started or not, and the frames p cancels. p's interrupt
// may abort a turn before any model response reaches the capture, and Claude Code may drop a queued
// frame unrun, so a restart decides such a frame by that record (recoverAttempt). p cancels each
// person's Send Claude Code has not started (unstarted), however many there are, each with a
// cancel_async_message of its own (writeCancel): Claude Code keeps a queued input through a plain
// interrupt and runs it after the stopped turn, so a Send p left uncancelled would run after the
// person's Stop, and a cancel written after the interrupt comes too late, the next turn having
// taken the input, so each cancel goes before p's interrupt (pressStop). Each cancel's answer
// decides its own frame alone (cancelAnswered): Claude Code may coalesce queued prompts into one
// batch, whose representative's cancel drops the whole batch and is answered false (Claude Code
// 2.1.310's still_queued description, @239919526), so a false answer withdraws nothing, and each
// frame of the batch is decided by its own evidence, its cancelled state among it. A record names
// its Send's message, p's intent to withdraw it, for every person's Send, started or not, and for
// each a restart left owed, its read having failed (owedSends); p makes those records durable
// before its cancels (recordAndPress). An agent's message, which a stop never withdraws (sendOf),
// names none and gets no cancel, and its own evidence decides it. A cancelled frame stays p's until
// a decision of it: Claude Code drops it unrun, which withdraws it (withdrawCancelled), or evidence
// decides it otherwise; its started and final states decide nothing (frameLifecycle). p waits for
// each cancel's answer, and for the decision of a frame whose cancel Claude Code answered false
// (awaitsTarget).
func (b *bridge) turnRecords(p *turnStop) ([]JournalRecord, []string) {
	if b.claudeExited || b.toClaude.closed {
		return nil, nil
	}
	var records []JournalRecord
	var cancels []string
	for _, uuid := range b.handedUUIDs() {
		h := b.handed[uuid]
		d, ok := b.handedDelivery(uuid)
		if h.final || !ok {
			continue
		}
		record := JournalRecord{Kind: JournalStopTarget, ID: d.id, UUID: d.uuid, Stop: p.id, Reason: stopReason(p)}
		if send, person := b.handedSendOf(d); person {
			record.DispatchMessageID = send.message
			if b.unstarted(h) && h.stop == nil {
				cancels = append(cancels, uuid)
			}
		}
		records = append(records, record)
	}
	return append(append(records, b.owedRecords(p)...), b.cardIntents(p)...), cancels
}

// owedRecords is p's intent for each person's Send a restart left owed, its read having failed
// (owedSends), and for each one that waits with those Sends past their bound, a card's Send among
// them (heldIntents): a later read that finds it absent withdraws it, late, and one that finds its
// row takes it (recoverAttempt, releaseWithOwed). A Send another stop's intent already targets stays
// that stop's, which p's answer neither applies nor drops.
func (b *bridge) owedRecords(p *turnStop) []JournalRecord {
	var records []JournalRecord
	for _, a := range b.owedSends() {
		if s := b.attempts[a]; s.stopTarget == nil {
			records = append(records, JournalRecord{Kind: JournalStopTarget, ID: a.ID, UUID: a.UUID, DispatchMessageID: s.handover.DispatchMessageID, Stop: p.id, Reason: stopReason(p)})
		}
	}
	return append(records, b.heldIntents(p)...)
}

// unstarted is whether Claude Code holds h queued or has reported no state of it, where this Claude
// Code may report states: it has shown one (lifecycleSeen), its version writes them
// (writesLifecycle), or its version is unknown. A stop may come before the bridge reads the queued
// row of a frame it has just written, the session's first among them, and it chooses its cancels
// then, without waiting for that row. A release known to predate those states reports none, and
// takes no cancel either.
func (b *bridge) unstarted(h *handedFrame) bool {
	if h.state == "queued" {
		return true
	}
	writes, known := writesLifecycle(b.claudeVersion)
	return h.state == "" && (b.lifecycleSeen || writes || !known)
}

// handedDelivery is a delivery of the handed frame uuid that the bridge still holds.
func (b *bridge) handedDelivery(uuid string) (delivery, bool) {
	for _, ds := range [][]delivery{b.taking, b.unechoed, b.pending, b.undecided} {
		if i := slices.IndexFunc(ds, func(d delivery) bool { return d.uuid == uuid }); i >= 0 {
			return ds[i], true
		}
	}
	return delivery{}, false
}

// writeCancel writes a cancel_async_message of the frame uuid that p targets, under the row id it
// went to Claude Code under (handedFrame.row).
func (b *bridge) writeCancel(p *turnStop, uuid string) {
	b.cancels++
	id := cancelPrefix + strconv.FormatUint(b.cancels, 10)
	h := b.handed[uuid]
	h.cancel = id
	if b.cancelling == nil {
		b.cancelling = make(map[string]cancelRequest)
	}
	b.cancelling[id] = cancelRequest{p: p, uuid: uuid}
	b.log.Printf("stop %s cancels %s, a frame Claude Code has not started (%s)", p.requests[0].id, uuid, id)
	b.writeClaude(map[string]any{"type": "control_request", "request_id": id,
		"request": map[string]string{"subtype": "cancel_async_message", "message_uuid": cmp.Or(h.row, uuid)}})
}

// cancelAnswered takes Claude Code's answer to a cancel a stop wrote. cancelled true is Claude
// Code's word that it removed the frame from its queue before any turn took it: the stop withdraws
// it. Any other answer, an error among them, leaves the frame to its own evidence, which the stop
// waits for within cancelAnswerBound (awaitsEvidence): Claude Code answers false for a frame a turn
// has taken, whose turn the stop's interrupt may cut at its prompt check (resultEvidence), and for a
// line it has not queued yet, whose uuid it then marks, so that it drops the line unrun at its
// dispatch; either drop still withdraws the frame (withdrawCancelled). A stop settled from held
// lines that waited for this answer answers once nothing else of it waits (answerSettled).
func (b *bridge) cancelAnswered(id, subtype string, body json.RawMessage) {
	c, ok := b.cancelling[id]
	if !ok {
		b.log.Printf("ignoring Claude Code's answer to %s, a cancel the bridge did not write", id)
		return
	}
	delete(b.cancelling, id)
	defer b.answerSettled(c.p)
	cancelled := cancelledAnswer(subtype, body)
	b.log.Printf("Claude Code answered %s of %s: %s, cancelled %t", id, c.uuid, subtype, cancelled)
	h := b.handed[c.uuid]
	if h == nil || h.stop != c.p {
		return
	}
	h.cancel = ""
	if cancelled {
		b.leftQueue(cmp.Or(h.row, c.uuid), dropCancelAnswered)
		b.withdrawCancelled(c.p, c.uuid)
		return
	}
	b.resumeStop(c.p)
}

// cancelledAnswer is whether Claude Code's answer to a cancel_async_message, of subtype and with
// the answer's own response object body, says it removed the frame from its queue unrun.
func cancelledAnswer(subtype string, body json.RawMessage) bool {
	var answer struct {
		Cancelled bool `json:"cancelled"`
	}
	return subtype == "success" && json.Unmarshal(body, &answer) == nil && answer.Cancelled
}

// withdrawCancelled withdraws the deliveries of the frame uuid, which Claude Code dropped unrun at
// p's cancel: it is never handed over again. The journal holds the frame's handover, so each line
// of a person's Send is withdrawn, and p names it, only once its withdrawal is durable
// (recordsFirst); any other delivery is answered not taken. A Send the bridge answered
// transcript_unread, whose owed mark alone keeps the frame, is such a line too (lateDropped). Each
// line is withdrawn once, whatever holds it (oncePerLine). A withdrawal p's answer cannot name
// reaches Dispatch as one made after a stop's bound does: through the line's own answer, or for a
// Send of claude-envoy 7.3.0 to 10.0.6 through the bridge's reply (withdrawRecorded). Where p did
// not take (released), each such line goes back to the queue instead, to be handed over again in
// its order (giveBack), under a row id of the bridge's own, since Claude Code skips a line whose
// uuid it has read (announceRehand); until its released record is durable the line is withheld,
// as a withdrawal waiting for its record is, so no later delivery is handed over first (sendable).
// Where the frame was the last of p's step and no turn of Claude Code's ran on that step, p ends
// it (endUnrunStep).
func (b *bridge) withdrawCancelled(p *turnStop, uuid string) {
	if b.handed[uuid] == nil {
		return
	}
	ds := oncePerLine(append(b.takeEach(uuid), b.lateDropped(uuid)...))
	delete(b.handed, uuid)
	pending := &pendingWithdrawal{p: p, reason: stopReason(p), expired: p.answer != nil}
	for _, d := range ds {
		if send, ok := b.handedSendOf(d); ok {
			pending.lines = append(pending.lines, withheldLine{d: d, send: send})
		} else {
			b.unstopped(d)
		}
	}
	switch {
	case len(pending.lines) == 0:
	case p.released:
		b.withdrawing = append(b.withdrawing, pending)
		pending.op = b.giveBack(p, pending.lines, nil, func() { b.dropPending(pending) })
	default:
		b.recordFirst(pending)
	}
	b.endUnrunStep(p)
	b.resumeStop(p)
}

// oncePerLine is ds with one delivery of each line its client wrote, the first, so a Send is
// withdrawn once, with one withdrawal in the journal and one refused line, which its client
// acknowledges once. A line the bridge holds undecided, which its owed mark keeps too, is both one
// of its lists' (takeEach) and the owed Send lateDropped finds once those lists hold it no more, in
// whichever order the two are read. The delivery kept owes its client the refusal where either
// does (owned).
func oncePerLine(ds []delivery) []delivery {
	var kept []delivery
	for _, d := range ds {
		i := slices.IndexFunc(kept, func(k delivery) bool { return k.wireID() == d.wireID() && k.uuid == d.uuid })
		if i < 0 {
			kept = append(kept, d)
			continue
		}
		kept[i].owned = kept[i].owned || d.owned
	}
	return kept
}

// endUnrunStep ends p's step where Claude Code dropped every frame of it at p's cancels, as the
// step's rule for that drop says (unrunEnd): where no turn ran on the step (no init since the
// step's frame was written), no result will end it, so p settles now, as at a result its
// interrupt aborted, and the turn ends. Where a turn of Claude Code's own ran on the step, its
// result, which already showed its end, ends the step as at the input's final row (inputEnded). A
// stop that pressed with its records pending and settled from those drops while they were held
// (settleHeld) has its answer already: the step and the turn end, and it is not settled again. Any
// other held stop leaves the step to its result or to its input's final row.
func (b *bridge) endUnrunStep(p *turnStop) {
	if b.pendingStop != p || p.held && !p.pressedPending || len(b.taking) > 0 {
		return
	}
	switch b.unrunEnd() {
	case unrunOpen:
		return
	case unrunAtResult:
		b.inputEnded(b.reads)
		return
	}
	b.log.Printf("stop %s ends its step: Claude Code dropped its frames unrun, and ran no turn on it", p.requests[0].id)
	b.pendingStop = nil
	b.clearStep()
	settle := p
	if p.held {
		settle = nil
	} else {
		p.aborted, p.stepped, p.ended = true, true, b.arrivals
	}
	b.emitRaw(map[string]any{"type": "message_end", "message": map[string]any{
		"role": "assistant", "stopReason": "aborted"}})
	b.endTurn(settle, true)
}

// awaitsTarget is whether p waits on what it targeted (recordAndPress): its records not durable
// yet, or, while p still waits for its cancels (cancelsLapsed), a cancel of p's that Claude Code
// has not answered, or a frame whose cancel Claude Code answered false that no evidence has
// decided since (awaitsEvidence). A stop that pressed with its records pending and settled from
// lines held (settleHeld) waits on neither here: it waits for the loop to act on those lines
// instead, up to its margin (heldWaits).
func (b *bridge) awaitsTarget(p *turnStop) bool {
	return !(p.held && p.pressedPending) && (p.targetRecords > 0 || !p.cancelsLapsed && (b.awaitsCancel(p) || b.awaitsEvidence(p)))
}

// awaitsEvidence is whether a frame p cancelled, which Claude Code answered false, still waits on
// its own evidence: no drop, take or refusal of it has come. Claude Code answers false for a line
// it has taken off its queue for a turn, and p's interrupt may then cut that turn at its prompt
// check, which withdraws the frame as p's drop (resultEvidence). So that p names such a withdrawal,
// p waits for that evidence as long as it waits for its cancels' answers (cancelAnswerBound), which
// keeps its answer within the 2 s Legion promises; a drop that comes later still withdraws the
// frame, unnamed (withdrawCancelled).
func (b *bridge) awaitsEvidence(p *turnStop) bool {
	for _, h := range b.handed {
		if h.stop == p && h.cancel == "" {
			return true
		}
	}
	return false
}

// awaitsCancel is whether a cancel of p's, whose frame still waits on it, has no answer from Claude
// Code in any line read, acted on or held (heldCancelAnswer).
func (b *bridge) awaitsCancel(p *turnStop) bool {
	for id, c := range b.cancelling {
		if h := b.handed[c.uuid]; c.p == p && !c.heard && h != nil && h.stop == p && h.cancel == id {
			return true
		}
	}
	return false
}

// heldDrop is whether the lines held behind p's records drop every frame p's step is taking unrun,
// and at, the place of the held line that drops the last of them. The loop drops a frame p
// cancelled at the first of two held lines it acts on: Claude Code's answer to p's cancel that says
// it removed the frame (heldCancelAnswer, cancelAnswered), and the frame's row that drops it unrun
// (droppedUnrun), at its place in cancelledAt (heldRead, frameLifecycle), which also drops a frame
// whose cancel Claude Code answered false before it dropped the frame at its dispatch. Only a
// stop that pressed with its records pending reads these.
func (b *bridge) heldDrop(p *turnStop, cancelledAt map[string]uint64) (at uint64, dropped bool) {
	for _, d := range b.taking {
		h := b.handed[d.uuid]
		if h == nil || h.stop != p {
			return 0, false
		}
		dropAt, found := cancelledAt[d.uuid]
		if c := b.cancelling[h.cancel]; h.cancel != "" && c.heard && c.removed && (!found || c.heardAt < dropAt) {
			dropAt, found = c.heardAt, true
		}
		if !found {
			return 0, false
		}
		at = max(at, dropAt)
	}
	return at, len(b.taking) > 0
}

// cancelBound is when the stop that waits for its cancels' answers stops waiting (cancelBy), or nil
// where none waits.
func (b *bridge) cancelBound() <-chan time.Time {
	if p := b.cancelWaiter(); p != nil {
		return p.cancelBy
	}
	return nil
}

// cancelWaiter is the pending or settling stop that still waits for an answer to a cancel it sent,
// or nil.
func (b *bridge) cancelWaiter() *turnStop {
	for _, p := range append([]*turnStop{b.pendingStop}, b.settling...) {
		if p != nil && p.answer == nil && p.cancelBy != nil && !p.cancelsLapsed && !b.claudeExited {
			return p
		}
	}
	return nil
}

// lapseCancels has the stop whose cancelBy passed wait no more for its cancels' answers, or for the
// own evidence of the frames whose cancel Claude Code answered false, and settles it where it waited
// only on them: in settling (resumeStop), or still pending where it stopped a turn ahead of its
// step's frame, which waits only on its cancel (stoppedAnotherTurn), as its bound would. A cancel
// answered later still withdraws its frame where it was answered true (cancelAnswered), and so does
// a later report that Claude Code dropped the frame unrun or cut it at its prompt check
// (withdrawCancelled).
func (b *bridge) lapseCancels() {
	p := b.cancelWaiter()
	p.cancelsLapsed = true
	b.log.Printf("stop %s waits no longer for Claude Code's answers to its cancels or for the frames it answered false: %v passed", p.requests[0].id, cancelAnswerBound)
	if p == b.pendingStop && b.stoppedAnotherTurn(p) {
		b.settleStoppedAnotherTurn(p)
		return
	}
	b.resumeStop(p)
}

// resumeStop settles p where it waited in settling only on its targets (awaitsTarget), none of
// which it waits on now.
func (b *bridge) resumeStop(p *turnStop) {
	if !slices.Contains(b.settling, p) || b.awaitsTarget(p) || b.awaitsTranscript(p) {
		return
	}
	b.settling = slices.DeleteFunc(b.settling, func(q *turnStop) bool { return q == p })
	b.settleStop(p)
	b.startQueued()
}

// stopReason is the words a withdrawal by p gives. Every request of p names its turn
// (requestStop), which may have ended since.
func stopReason(p *turnStop) string {
	return "withdrawn by a stop of turn " + p.requests[0].turn
}

func (b *bridge) interrupt() {
	if b.claudeExited || b.toClaude.closed {
		return
	}
	b.interrupts++
	b.writeControl(interruptPrefix+strconv.FormatUint(b.interrupts, 10), "interrupt")
}

func (b *bridge) stopBound() <-chan time.Time {
	if p := b.pendingStop; p != nil && !p.held && !b.claudeExited {
		return p.bound
	}
	return nil
}

func (b *bridge) expireStopIfReady() {
	select {
	case <-b.stopBound():
		b.expireStop()
	default:
	}
}

// expireStop answers the pending stop, whose bound has passed before the result of its step. One
// that stopped a turn ahead of its step's frame, which waits only on the stop's cancel, settles as
// at that turn's result (stoppedAnotherTurn), answered at once (settleAtBound). Any other is
// answered not_taken, naming nothing: only the result that ends its turn interrupted shows the
// stop stopped it, not Claude Code's acknowledgement of the interrupt, and a Claude Code that never
// answered the interrupt, as one that reads no stdin, may still run the turn. Such a stop did not
// take, so it leaves the queue and every Send it targeted as they were: it gives back every line it
// took out and drops every intent it recorded (releaseStop), and withdraws nothing late; the Sends
// it held back run once Claude Code runs a turn again. A stop deferred behind output the shim has
// not read, which never sent its interrupt, records and takes out nothing.
func (b *bridge) expireStop() {
	p := b.pendingStop
	if b.stoppedAnotherTurn(p) {
		b.log.Printf("stop %s settles at its bound as at the result of the turn its interrupt stopped: its step's frame waits on its cancel", p.requests[0].id)
		b.settleStoppedAnotherTurn(p)
		return
	}
	if p != nil && !p.held && !b.claudeExited {
		switch {
		case p.deferred:
			b.log.Printf("stop %s sent no interrupt within its bound, Claude Code's output unread: the turn may still run", p.requests[0].id)
		case p.pressed && p.interruptFrom != 0 && !p.interruptAnswered:
			b.log.Printf("stop %s had no answer to its interrupt within its bound: the turn may still run", p.requests[0].id)
		}
		b.releaseStop(p)
	}
	b.dropStop(stopNotTaken, nil)
}

// settleStoppedAnotherTurn settles p, which stopped a turn ahead of its step's frame while that
// frame waits only on p's cancel (stoppedAnotherTurn), as at that turn's result, answered at once
// (settleAtBound).
func (b *bridge) settleStoppedAnotherTurn(p *turnStop) {
	p.held, p.retry = true, false
	p.aborted, p.stepped, p.ended = true, true, b.arrivals
	b.settleAtBound(p)
	b.startQueued()
}

// stoppedAnotherTurn is whether p, past its bound, stopped a turn ahead of its step's frame while
// that frame waits only on p's cancel: Claude Code answered p's interrupt, the open step holds the
// interrupted result of that turn (anotherTurnsResult), and the step's frame, unstarted, waits on
// p's cancel, which Claude Code has not answered, or has answered only in a held line that says it
// removed the frame (heldCancelAnswer). The step ends at that frame's own final row, where its
// cancel withdraws it (withdrawCancelled), which may come after p's bound; p need not wait for it,
// since its interrupt stopped the turn that ran.
func (b *bridge) stoppedAnotherTurn(p *turnStop) bool {
	if p == nil || p.held || !p.interruptAnswered || b.claudeExited || !b.stepping() || b.input.started ||
		!b.input.hasDeferred || !b.input.deferred.interrupted() {
		return false
	}
	h := b.handed[b.input.uuid]
	if h == nil || h.stop != p || h.cancel == "" {
		return false
	}
	c := b.cancelling[h.cancel]
	return !c.heard || c.removed
}

// dropStop answers the pending stop, if one is, with outcome or err, withdrawing nothing. A stop
// settled from lines held (settleHeld) has its answer already, waits for it in settling, or, where
// it waits for those lines (heldWaits) and Claude Code is done, is answered as abandonStop answers.
func (b *bridge) dropStop(outcome string, err error) {
	if p := b.pendingStop; p != nil {
		b.pendingStop = nil
		switch {
		case !p.held:
			b.answerStop(p, outcome, nil, err)
		case p.outcome != "" && p.answer == nil:
			b.abandonStop(p, outcome, err)
		}
	}
}

// settleHeld settles p from lines read and held, not acted on yet, that end its step with its
// interrupt (heldEnd), as settleStop settles it at that end: p stopped the turn, and withdraws the
// person's deliveries it captured, none of which was handed over, whatever keeps the loop from
// acting on those lines, such as a journal that cannot record the output before them. Where p
// pressed with its records pending (pressedPending), it waits neither for those records nor for its
// cancels' answers (awaitsTarget), but for the loop to act on the held lines and for each
// withdrawal they make to be durable, which it then names, until its margin, pendingMargin before
// its bound (heldWaits): the store or the journal that holds those lines back may stay out past
// p's bound, and p stopped its turn, so at its margin it answers without what is not durable yet,
// which is withdrawn late, unnamed. Where what it withdraws waits for the transcript's first read
// (awaitsTranscript), it waits in settling, and where a withdrawal of it waits for its record, it
// answers once that record is durable or at its bound, as at its result (settleStop). Its step's
// taking deliveries are none, or, where it pressed with its records pending, each one whose cancel
// Claude Code's held answer says removed it, which acting on that answer withdraws, or one Claude
// Code kept for the turn the held result ends, which acting on the lines leaves to its own
// evidence, its echo or that result, or withdraws where that result shows the interrupt cut it at
// its prompt check (resultEvidence). No step can start before the loop acts on the held lines,
// whose result, or the frames' drop where no turn ran on the step (endUnrunStep), then ends the
// turn.
func (b *bridge) settleHeld(p *turnStop) {
	p.held, p.retry = true, false
	p.aborted, p.stepped, p.ended = true, b.stepping(), b.arrivals
	b.settleOrWait(p)
	if p.answer == nil && b.heldWaits(p) {
		b.log.Printf("stop %s answers once the lines it settled from are acted on and what they withdraw is durable, or %v before its bound", p.requests[0].id, pendingMargin)
	}
}

// recordedFrame is a frame whose handover record is being made durable (recording): the delivery,
// its record's op, and what ends the turn it would have been a step of where it is never handed
// over (sendNext).
type recordedFrame struct {
	d      delivery
	op     *journalOp
	orElse func()
}

// stopRecording settles p, a stop that comes while the frame of its turn's next step is being
// recorded, before it is written: that frame is never handed over, whatever its record does next,
// so Claude Code has nothing of the step to interrupt. The frame is p's as the frame of a step
// Claude Code never took is (settleStop): a person's Send is withdrawn, named in p's answer, and any
// other delivery is answered not taken. A card of claude-envoy 7.3.0 to 10.0.6 is a person's Send
// there, known by its envelope (handedSendOf), and is withdrawn as a saved line once its withdrawn
// record is durable, since its handover record may have reached the journal's file (markFiled):
// answered not taken, the relay would offer it again and the bridge would hand it over. It
// records what a press records of the Sends it holds no frame of (recordUnpressed). The turn the
// frame was to be a step of then ends.
func (b *bridge) stopRecording(p *turnStop) {
	f := b.recordingFrame
	b.recording, b.recordingUUID, b.recordingFrame = false, "", nil
	f.op.abandoned = true
	f.op.release()
	// The record may reach the journal's local file all the same.
	b.markFiled(f.d)
	b.pendingStop = nil
	p.aborted, p.ended, p.taking = true, b.arrivals, []delivery{f.d}
	b.log.Printf("stop %s withdraws Envoy delivery %s, whose handover record the journal has not made durable: it is never written", p.requests[0].id, f.d.id)
	b.recordUnpressed(p)
	b.settleOrWait(p)
	b.endTurnWithout(f.orElse)
}

// recordUnpressed records, for p, a stop that settles without sending its interrupt (it came while
// its step's frame was being recorded, or it stopped its turn, whose own result came before its
// deferred interrupt), what its press would have recorded of Sends no step of it holds: its intent
// for each Send a restart left owed, held from now (recordIntents), and the withdrawal of each
// card of claude-envoy 7.3.0 to 10.0.6 of a Send the bridge holds no attempt of that came before it
// (withdrawCards), made once its record is durable. Without them a read that decides an owed Send
// hands it over again after the stop, and a card runs after it. p then counts as pressed.
func (b *bridge) recordUnpressed(p *turnStop) {
	p.deferred = false
	b.recordIntents(p, append(b.owedRecords(p), b.cardIntents(p)...))
	w := &pendingWithdrawal{p: p, reason: stopReason(p)}
	b.withdrawCards(w)
	if len(w.lines) > 0 {
		b.recordFirst(w)
	}
}

// recordIntents records intents, p's records of the Sends it targets, and holds them from now
// (holdIntents).
func (b *bridge) recordIntents(p *turnStop, intents []JournalRecord) {
	if len(intents) > 0 {
		p.intents = append(p.intents, intents...)
		b.holdIntents(p, intents)
		b.record(&journalOp{records: intents, durable: func() {}, unwritable: keepTrying})
	}
}

// stopResulted marks that p's result, or what stands for one, has come, and makes each withdrawal
// of p that waited for it with its record durable (withdrawRecorded): until then p may yet pass its
// bound with no result and give those lines back (releaseStop).
func (b *bridge) stopResulted(p *turnStop) {
	if p.resulted {
		return
	}
	p.resulted = true
	for _, w := range slices.Clone(b.withdrawing) {
		if w.p == p && w.recorded {
			b.withdrawRecorded(w)
		}
	}
}

// releaseStop gives back what p, a stop that did not take, took out of the queue or targeted: its
// bound passed with no result, or it answered nothing or not_taken after its result. The bridge
// leaves its queue and the Sends p targeted as they were. Each line of a withdrawal of p, its
// record durable or not, goes back to where it waited, and no intent of p's decides any Send from
// now (giveBack): a card it meant to withdraw at the transcript's first good read, and a Send a
// restart left owed, are decided by the next good read as if no stop had come, and a frame Claude
// Code still holds by its own evidence. Nothing of p is withdrawn late.
func (b *bridge) releaseStop(p *turnStop) {
	p.released = true
	var given []*pendingWithdrawal
	var lines []withheldLine
	for _, w := range b.withdrawing {
		if w.p == p {
			given = append(given, w)
			lines = append(lines, w.lines...)
		}
	}
	if len(lines) == 0 && len(p.intents) == 0 {
		return
	}
	b.log.Printf("stop %s did not take: it gives back the %d lines it took out of the queue and drops its %d intents once the journal holds that durable", p.requests[0].id, len(lines), len(p.intents))
	b.giveBack(p, lines, p.intents, func() {
		b.withdrawing = slices.DeleteFunc(b.withdrawing, func(w *pendingWithdrawal) bool { return slices.Contains(given, w) })
	})
}

// giveBack ends p's withdrawal of lines and its intents for the attempts targets name, from now in
// what the bridge holds and, once a released record of each is durable after the records it
// undoes, in the journal, so that no restart withdraws them (indexJournal); then, after done, it
// puts each line back where it waited: a card p took while Dispatch's record of its Send was read
// is read again (readCardWithdrawal), and handed over only once a read shows no withdrawal; any
// other line goes back into the queue in its order, before any delivery that came after it, where a
// line Claude Code dropped unrun at p's cancel goes to it again only as any line of a uuid it has
// read does (announceRehand). A crash before that record is durable leaves the withdrawal standing,
// so a restart withdraws those lines late, with the withdrawal reply, and none runs twice. A target
// whose intent is another stop's (holdIntents) keeps it, with no released record: that stop may
// have taken. It answers the op of the released records, nil where there are none.
func (b *bridge) giveBack(p *turnStop, lines []withheldLine, targets []JournalRecord, done func()) *journalOp {
	var records []JournalRecord
	release := func(a JournalAttempt, message string) {
		records = append(records, JournalRecord{Kind: JournalReleased, ID: a.ID, UUID: a.UUID, DispatchMessageID: message, Stop: p.id})
		if s := b.attempts[a]; s != nil && s.intentOf == p {
			s.stopTarget, s.intentOf = nil, nil
		}
	}
	for _, l := range lines {
		release(JournalAttempt{ID: l.send.id, UUID: l.send.uuid}, l.send.message)
	}
	for _, t := range targets {
		if a := (JournalAttempt{ID: t.ID, UUID: t.UUID}); b.attempts[a] != nil && b.attempts[a].intentOf == p {
			release(a, "")
		}
	}
	put := func() {
		done()
		for _, l := range lines {
			if l.read {
				b.readCardWithdrawal(l.d, l.send.message)
				continue
			}
			at := slices.IndexFunc(b.queue, func(q delivery) bool { return q.seq > l.d.seq })
			if at < 0 {
				at = len(b.queue)
			}
			b.queue = slices.Insert(b.queue, at, l.d)
		}
		b.startQueued()
	}
	if len(records) == 0 {
		put()
		return nil
	}
	op := &journalOp{records: records, unwritable: keepTrying, durable: put}
	b.record(op)
	return op
}

// settleOrWait settles p now, or, where what it withdraws waits for the native transcript's read
// (awaitsTranscript), once that read ends (reconciled), and where it waits on a frame it targeted
// (awaitsTarget), once that wait ends (resumeStop): each within p's bound (expireSettling).
func (b *bridge) settleOrWait(p *turnStop) {
	b.stopResulted(p)
	switch {
	case b.awaitsTranscript(p):
		b.log.Printf("stop %s waits for the native transcript to settle what it withdraws", p.requests[0].id)
		b.settling = append(b.settling, p)
		if b.reading == nil {
			b.readNative()
		}
	case b.awaitsTarget(p):
		b.log.Printf("stop %s waits for what Claude Code does with the frames it cancelled", p.requests[0].id)
		b.settling = append(b.settling, p)
	default:
		b.settleStop(p)
	}
}

// settleStop answers p as its result decides. A result that aborted the step stopped the turn. One
// that ends the step before the interrupt takes it stops the turn only where the turn would have
// gone on: in a turn the bridge stepped, a delivery queued by then would have been the next step,
// and the turn ends there instead. A turn Claude Code started by itself ends there with or without
// the stop, and its queue starts the next turn, so the stop is nothing: it did not take, so it
// gives back what it took out and drops its intents (releaseStop), and the queue stays as it is. A
// stop that has withdrawn a delivery already stopped its turn (stopsTurn), and so did one answered
// stopped at its bound while a read decided what it withdraws (answerWhileReading). A stop whose
// interrupt was never sent records what its press records only once it stopped the turn
// (recordUnpressed), so that nothing it would take decides that it took. The taking deliveries the
// stop does not withdraw are those the read p waited for did not find, since it took out those the
// loaded snapshot records (takeWritten): each is undecided unless Claude Code dropped it for good
// (unfound). Where a withdrawal of p waits for its record (pendingWithdrawal), p answers once that
// record is durable, or at its bound without it (recordBound; settleAtBound where the bound has
// passed already), and where p waits for lines it settled from (heldWaits), once the loop has
// acted on them, or at its margin.
func (b *bridge) settleStop(p *turnStop) {
	b.stopResulted(p)
	stopped := p.answer != nil && p.answer.Outcome == stopStopped || b.stopsTurn(p)
	if stopped {
		if p.deferred {
			b.recordUnpressed(p)
		}
		b.withdrawForStop(p, false)
	}
	b.unfound(p.taking)
	p.taking = nil
	switch {
	case !stopped:
		b.releaseStop(p)
		b.answerStop(p, stopNothing, nil, nil)
	case b.awaitsWithdrawal(p):
		p.outcome = stopStopped
		b.log.Printf("stop %s answers once the journal holds what it withdraws durable", p.requests[0].id)
	default:
		p.outcome = stopStopped
		b.answerSettled(p)
	}
}

// settleAtBound settles p, whose bound has passed, as its result decides (settleStop), and answers
// it at once, without each withdrawal still waiting for its record (answerAtBound). Its bound fires
// only once, so p would otherwise be answered only once the store confirms the record, after the
// plugin has given p up.
func (b *bridge) settleAtBound(p *turnStop) {
	b.settleStop(p)
	if p.answer == nil {
		b.answerAtBound(p)
	}
}

// unfound answers ds, the deliveries whose step a stop ended without their echo, that the stop does
// not withdraw and that the read it waited for did not find (takeWritten), and each line that waits
// on them. One the bridge holds no hand-over of (handOver), as the frame a stop withdrew while its
// record was being made (stopRecording), one Claude Code dropped for good (gone), and one with no
// native UUID, whose row no read can find, is not taken (unstopped). Any other is undecided: a read
// that finds no row may have passed a write still to come, and absence decides an undecided frame
// only in a restart's recovery.
func (b *bridge) unfound(ds []delivery) {
	frames := make(map[string][]delivery)
	var order []string
	for _, d := range ds {
		if d.uuid == "" || b.handed[d.uuid] == nil || b.gone(d) {
			b.unstopped(d)
			continue
		}
		if _, ok := frames[d.uuid]; !ok {
			order = append(order, d.uuid)
		}
		frames[d.uuid] = append(frames[d.uuid], d)
	}
	for _, uuid := range order {
		b.undecide(uuid, "the read of the native transcript after the step a stop ended found no row of it, which decides nothing while Claude Code runs", frames[uuid]...)
	}
}

// unstopped answers d, a delivery a stop does not withdraw that Claude Code dropped unrun
// (withdrawCancelled, unfound), that the bridge holds no hand-over of (unfound) or that has no
// native UUID (unfound), and each line that waits on it, not taken, once the not-taken decision
// of d's attempt is durable (recordNotTaken).
func (b *bridge) unstopped(d delivery) {
	lines := []delivery{d}
	b.settleWaiting(d.uuid, func(w delivery) { lines = append(lines, w) })
	for _, w := range lines {
		b.retireHeld(w)
		b.notTaken(w)
	}
	delete(b.handed, d.uuid)
	b.recordNotTaken(d, nil, func() {
		for _, w := range lines {
			w.respond(errNotTaken)
		}
	})
}

// stopsTurn is whether p stopped its turn (settleStop): its result aborted the step, it has
// withdrawn a delivery already or waits for the record of one, or, in a turn the bridge stepped, a
// delivery queued by then would have been the next step.
func (b *bridge) stopsTurn(p *turnStop) bool {
	return p.aborted || len(p.withdrawn) > 0 || b.awaitsWithdrawal(p) ||
		p.stepped && len(b.queue) > 0 && b.queue[0].seq < p.ended
}

// withdrawCaptured withdraws the person's deliveries p captured from the queue, as settleStop
// would, where a read that failed reached p while a delivery its step ended unechoed is still
// undecided (reconciled): none of them was written, whatever Claude Code did with that one. Each
// is answered withdrawn now, or once its record is durable (recordsFirst), and p's one answer,
// once that delivery is decided or p's bound passes, names it (turnStop.withdrawn). The taking
// deliveries stay p's.
func (b *bridge) withdrawCaptured(p *turnStop) {
	if b.stopsTurn(p) {
		b.withdrawForStop(p, true)
	}
}

// takeWritten answers as taken each delivery of p.taking whose user row the loaded snapshot
// records, once its take record is durable (answerTaken), and takes it out of p.taking: Claude
// Code wrote it, so the stop neither withdraws it nor answers it not taken.
func (b *bridge) takeWritten(p *turnStop) {
	p.taking = slices.DeleteFunc(p.taking, func(d delivery) bool {
		if _, written := b.native[d.uuid]; d.uuid == "" || !written {
			return false
		}
		b.log.Printf("Envoy delivery %s is in the native transcript, so Claude Code took it before stop %s", d.id, p.requests[0].id)
		b.answerTaken(d, JournalEvidenceRow)
		b.settleWaiting(d.uuid, func(w delivery) { b.answerTaken(w, JournalEvidenceRow) })
		delete(b.handed, d.uuid)
		return true
	})
}

// awaitsTranscript is whether settling p, whose result has come, must wait for a read of the
// native transcript. It must where its result ended a delivery with a native UUID unechoed and did
// not show Claude Code dropped it unrun at its prompt check (readFrom): the delivery is taken where
// the loaded snapshot records it once a read that started after that result ends. One the result
// shows dropped so waits for no read. It must also wait for the first read that succeeds, while no
// snapshot is loaded, where a delivery that read has yet to reconcile decides it: a captured
// person's delivery, which the stop withdraws only where the transcript does not record it, or,
// for a step of the bridge's that ended by itself, a queue of such deliveries alone, which is a
// next step only where one of them is unwritten. Until a read succeeds, every queued delivery with
// a native UUID is one it has yet to reconcile, between a read that failed and the next too
// (rereadDelay): an earlier process may have written it, so a read that fails decides none of them
// but a delivery of a UUID already refused at a bound, which it refuses the same way, unwritten,
// and the stop keeps waiting past it (reconciled). Once a snapshot is loaded, each queued delivery
// has been checked against it (answeredNatively), as deliver took it or as the read that loaded it
// ended, so the stop waits for no later read.
func (b *bridge) awaitsTranscript(p *turnStop) bool {
	if p.readFrom != 0 {
		return true
	}
	if b.native != nil {
		return false
	}
	if slices.ContainsFunc(b.captured(p), func(d delivery) bool { return d.uuid != "" && d.message != "" }) {
		return true
	}
	return !p.aborted && p.stepped && len(b.queue) > 0 && !slices.ContainsFunc(b.queue, func(d delivery) bool { return d.uuid == "" })
}

// abandonStop answers p, whose result has come, without the withdrawals it waited for: its bound
// passed first (not_taken), or Claude Code is done (err). Every delivery it captured and has not
// withdrawn keeps its place, a withdrawal whose record it waited for among them (expireRecords).
// A stop that withdrew what it captured already, where a read that failed reached it
// (withdrawCaptured), stopped its turn, so it is answered stopped, naming those, whether its bound
// passed or Claude Code is done: each of them was answered withdrawn, and its one answer names
// every withdrawal. The taking deliveries its result ended are no longer the stop's: where its
// bound passed, each is what any step that ended without its echo leaves (awaitUnechoed), with the
// bound of its wait for a read that its step's end started (boundReads), and where Claude Code is
// done, no read will settle it, so each is answered err, as Run answers each delivery in unechoed
// then.
func (b *bridge) abandonStop(p *turnStop, outcome string, err error) {
	if err == nil {
		b.expireRecords(p)
	}
	for _, d := range p.taking {
		if err != nil {
			d.respond(err)
		} else {
			b.awaitUnechoed(d)
		}
	}
	if err != nil {
		b.forget(p.taking)
	}
	if len(p.withdrawn) > 0 {
		outcome, err = stopStopped, nil
	}
	b.answerStop(p, outcome, p.withdrawn, err)
}

// settleBound is the bound of the oldest stop in settling that has not answered. They wait in the
// order they were pressed, so it is the first to pass.
func (b *bridge) settleBound() <-chan time.Time {
	if i := b.unansweredSettling(); i >= 0 && !b.claudeExited {
		return b.settling[i].bound
	}
	return nil
}

// unansweredSettling is the index of the oldest stop in settling that has not answered, or -1. A
// stop answered at its bound while a read decides what it withdraws stays in settling until that
// read (answerWhileReading).
func (b *bridge) unansweredSettling() int {
	return slices.IndexFunc(b.settling, func(p *turnStop) bool { return p.answer == nil })
}

// expireSettling answers the oldest unanswered stop in settling once its bound has passed. One
// that waits for the transcript's read is answered as answerWhileReading says. One that waited
// only on what it targeted settles as its result decides, answered at once (settleAtBound), naming
// none of the frames that Claude Code has not dropped yet; one it drops later is withdrawn all the
// same (withdrawCancelled).
func (b *bridge) expireSettling() {
	i := b.unansweredSettling()
	p := b.settling[i]
	b.settling = slices.Delete(b.settling, i, i+1)
	switch {
	case !b.awaitsTranscript(p):
		b.settleAtBound(p)
	case b.answerWhileReading(p):
		b.settling = slices.Insert(b.settling, i, p)
	}
	b.startQueued()
}

// answerWhileReading answers p, whose bound has passed while what it withdraws waits for a read of
// the native transcript (awaitsTranscript), and answers whether p still waits for that read. A
// stop never waits on a read, and is answered as its result decides (settleStop): where p stopped
// its turn (stopsTurn), as one whose turn ended interrupted or that withdraws a line it took out
// before its interrupt does, it is answered stopped at once, naming what it has withdrawn, as at
// its bound with withdrawals whose records are not durable (answerAtBound). Where a snapshot is
// loaded, each person's delivery p captured from the queue was checked against it as it came
// (answeredNatively), so none was written: p withdraws them now and names them, as after a read
// that failed (withdrawCaptured), since only its step's own deliveries wait for the read. Each
// delivery that read has yet to decide stays p's, held where it is, until a read decides it
// (settleStop): taken where the read finds its row, and otherwise withdrawn, late and unnamed.
// Reads that fail, or one that never ends, decide none of them, so none runs after the stopped
// turn; a delivery its step ended unechoed is still answered at the bound its step's end started
// (expireHeldStep). Any other such stop did not take: it gives back what it took out and drops
// its intents (releaseStop), and is answered not_taken, withdrawing nothing (abandonStop), and the
// deliveries it held back go on (sendable) once no stop holds them.
func (b *bridge) answerWhileReading(p *turnStop) bool {
	if !b.stopsTurn(p) {
		b.releaseStop(p)
		b.abandonStop(p, stopNotTaken, nil)
		return false
	}
	b.log.Printf("stop %s answers at its bound: it stopped its turn, and what it withdraws waits for a read of the native transcript", p.requests[0].id)
	if p.deferred {
		b.recordUnpressed(p)
	}
	if b.native != nil {
		b.withdrawForStop(p, true)
	}
	b.expireRecords(p)
	b.answerStop(p, stopStopped, p.withdrawn, nil)
	return true
}

// heldStepBound is the oldest bound of a delivery that a stop answered at its bound holds while a
// read decides it (answerWhileReading): one its step ended unechoed, whose bound that step's end
// started (boundReads). It is nil where none has a bound or Claude Code has exited.
func (b *bridge) heldStepBound() <-chan time.Time {
	if b.claudeExited {
		return nil
	}
	for _, p := range b.settling {
		if p.answer == nil {
			continue
		}
		for _, d := range p.taking {
			if d.readBound != nil {
				return d.readBound
			}
		}
	}
	return nil
}

// expireHeldStep answers each delivery whose bound heldStepBound gave has passed with no read that
// decided it, as expireUnechoed answers one in unechoed: transcript_unread, with an owed mark for a
// marked line (refuseUnread, markUnread), and so each line that waits on it, a redelivery that
// joined it among them, so no line of its client waits without a bound. Its stop keeps the
// attempt once, its client answered (owned), so a later read that succeeds still decides it: taken
// where it finds its row, which sends a marked line its settled line, and otherwise withdrawn,
// late, with the one refused line or withdrawal reply that a stop's late withdrawal sends.
func (b *bridge) expireHeldStep() {
	bound := b.heldStepBound()
	for _, p := range b.settling {
		if p.answer == nil {
			continue
		}
		kept := p.taking[:0]
		answered := make(map[string]bool)
		for _, d := range p.taking {
			if d.readBound != bound {
				kept = append(kept, d)
				continue
			}
			b.log.Printf("Envoy delivery %s is refused: no read of the native transcript has decided it within %v; stop %s keeps it until one does", d.id, unreadBound, p.requests[0].id)
			b.refuseUnread(d)
			if answered[d.uuid] {
				continue
			}
			answered[d.uuid] = true
			b.markUnread(d)
			b.settleWaiting(d.uuid, b.refuseUnread)
			d.answer, d.readBound, d.owned = nil, nil, true
			kept = append(kept, d)
		}
		clear(p.taking[len(kept):])
		p.taking = kept
	}
}

// answerStop sends the same answer to every request that p holds, once: p keeps it, and a later
// settling of p, as answerWhileReading leaves, answers nothing. A stopped answer always carries a
// withdrawn list, empty where the stop withdrew nothing.
func (b *bridge) answerStop(p *turnStop, outcome string, withdrawn []string, err error) {
	if p.answer != nil {
		return
	}
	if b.cfg.answeringStop != nil {
		b.cfg.answeringStop()
	}
	answer := InboxAnswer{OK: err == nil, Outcome: outcome}
	label := outcome
	if err != nil {
		answer.Error = err.Error()
		label = answer.Error
	}
	if outcome == stopStopped {
		if withdrawn == nil {
			withdrawn = []string{}
		}
		answer.Withdrawn = &withdrawn
	}
	given := answer
	p.answer = &given
	elapsed := time.Since(p.started).Milliseconds()
	for _, req := range p.requests {
		answer.ID = req.id
		b.log.Printf("stop %s of turn %s: %s in %d ms, withdrew %v", req.id, req.turn, label, elapsed, withdrawn)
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

// captured is the deliveries p may withdraw that are still queued: the oldest, those queued before
// its press.
func (b *bridge) captured(p *turnStop) []delivery {
	n := 0
	for n < len(b.queue) && b.queue[n].seq < p.before {
		n++
	}
	return b.queue[:n]
}

// withdrawForStop removes only captured person deliveries, and, unless capturedAlone, the person
// deliveries of p.taking, leaving everything else in order, and adds their Dispatch message ids to
// p.withdrawn. A relay's notice of a Send whose line the bridge refused (noticeOf) is a delivery of
// that Send. So is each Send refused unrecorded before the press that no later line of it has been
// handed over since (refusedBefore): its client offers it again until the journal records, so the
// stop withdraws it as one it holds queued. A step of the bridge's that ended by itself, with no
// captured person delivery queued or withdrawn, withdraws nothing: the next delivery starts its
// own turn. A line whose withdrawal must be durable first (recordsFirst) is taken out of its list
// and withdrawn only once its record is (recordFirst). Where p has answered already, at its bound
// while a read decided these (answerWhileReading), each withdrawal is late, unnamed: one of a line
// whose client keeps no withdrawal record of its own, as claude-envoy 7.3.0 to 10.0.6 keep none,
// waits for its record too, so the bridge then posts it to Dispatch (withdrawRecorded).
func (b *bridge) withdrawForStop(p *turnStop, capturedAlone bool) {
	captured := b.captured(p)
	refused := b.refusedBefore(p)
	person := func(d delivery) bool {
		_, ok := b.sendOf(d)
		return ok
	}
	if len(p.taking) == 0 && len(captured) == 0 && len(refused) == 0 {
		return
	}
	if !p.aborted && len(p.withdrawn) == 0 && !b.awaitsWithdrawal(p) && !slices.ContainsFunc(captured, person) && len(refused) == 0 {
		return
	}
	pending := &pendingWithdrawal{p: p, reason: stopReason(p), expired: p.answer != nil}
	// A frame the bridge handed over may be a card of claude-envoy 7.3.0 to 10.0.6
	// (handedSendOf); a queued card of a Send the bridge holds an attempt of is answered from that
	// attempt instead.
	withdrawWith := func(sendOf func(delivery) (delivery, bool)) func(delivery) bool {
		return func(d delivery) bool {
			send, ok := sendOf(d)
			switch {
			case !ok:
				return false
			case b.recordsFirst(d), p.answer != nil && !d.receipts:
				pending.lines = append(pending.lines, withheldLine{d: d, send: send})
			default:
				b.recordWithdrawal(send, pending.withdrawal())
				b.withdrawLine(p, d, send.message, pending.reason)
			}
			return true
		}
	}
	if !capturedAlone {
		p.taking = slices.DeleteFunc(p.taking, withdrawWith(b.handedSendOf))
	}
	kept := len(slices.DeleteFunc(captured, withdrawWith(b.sendOf)))
	b.queue = slices.Delete(b.queue, kept, len(captured))
	for _, id := range refused {
		r := b.refused[id]
		r.unrecorded = false
		b.refused[id] = r
		b.log.Printf("stop %s withdraws Envoy delivery %s, which the bridge refused unrecorded: it is never written", p.requests[0].id, id)
		send := delivery{id: r.attempt.ID, uuid: r.attempt.UUID, message: r.message}
		if b.filedSend(r.attempt.ID) {
			pending.lines = append(pending.lines, withheldLine{d: send, send: send})
			continue
		}
		b.retireHeld(send)
		b.recordWithdrawal(send, pending.withdrawal())
		b.nameWithdrawn(p, r.message)
	}
	if len(pending.lines) > 0 {
		b.recordFirst(pending)
	}
}

// sendOf is the person's Send d is a delivery of, and whether d is one: d itself where it names a
// Dispatch message, and the Send whose refused line a relay's notice names (noticeOf).
func (b *bridge) sendOf(d delivery) (delivery, bool) {
	if d.message != "" {
		return d, true
	}
	if event, message, ok := b.noticeOf(d); ok {
		return delivery{id: event, message: message}, true
	}
	return delivery{}, false
}

// withdrawLine answers d, a line of a person's Send of message that p withdraws for reason,
// withdrawn, and so each line that waits on it, a card answered from its attempt among them, whose
// wire id a relay's notice names (refused), and names message in p's answer.
func (b *bridge) withdrawLine(p *turnStop, d delivery, message, reason string) {
	withdrawn := func(w delivery) {
		w.refuse(codeWithdrawn, reason)
		b.refusedLine(w, false)
		b.retireHeld(w)
		b.notTaken(w)
	}
	withdrawn(d)
	b.settleWaiting(d.uuid, withdrawn)
	delete(b.handed, d.uuid)
	delete(b.filed, JournalAttempt{ID: d.id, UUID: d.uuid})
	b.nameWithdrawn(p, message)
}

// nameWithdrawn adds message to what p's one answer names, where p has not answered yet. A
// redelivery that joined its delivery's wait (answeredNatively) names the same message.
func (b *bridge) nameWithdrawn(p *turnStop, message string) {
	if p.answer == nil && !slices.Contains(p.withdrawn, message) {
		p.withdrawn = append(p.withdrawn, message)
	}
}

// recordsFirst is whether a stop withdraws d, a line of a person's Send, and names it, only once
// the journal holds that withdrawal durable: wherever a restart could hand the Send over again
// without that record. That is a frame the bridge handed over, whose handover the journal holds
// (offered); a line saved behind undecided input, whose frame the journal holds (delivery.line);
// one whose handover or held record reached the journal's local file with no durable answer
// (filed); and a line of claude-envoy 7.3.0 to 10.0.6 where the journal has no store, as under
// tmux: those releases keep no withdrawal record of their own, so told of a withdrawal the
// journal then lost, such a client would settle the line and the stop's answer would name the
// Send, while the next bridge, finding no record, hands the Send's card over. Any other line of
// the current plugin, which keeps the withdrawal itself and has no record in the journal's file,
// is withdrawn at once.
func (b *bridge) recordsFirst(d delivery) bool {
	_, handed := b.offered[d.uuid]
	_, filed := b.filed[JournalAttempt{ID: d.id, UUID: d.uuid}]
	return d.uuid != "" && (handed || filed) || d.line != nil || !d.receipts && b.cfg.JournalSink == nil
}

// filedSend is whether an attempt of the Send of wire id id is filed: each offer of a Send the
// bridge refused unrecorded is a new attempt, and the record of any of them may be in the file.
func (b *bridge) filedSend(id string) bool {
	for a := range b.filed {
		if a.ID == id {
			return true
		}
	}
	return false
}

// pendingWithdrawal is a stop's withdrawal of lines that must be durable first (recordsFirst),
// made only once op, their withdrawn records, is (withdrawRecorded): each line with the Send it is
// a delivery of. Until then the lines are in no queue or list, owned, and no later delivery is
// handed over (sendable); the journal tries op again until it is durable. expired marks one whose
// stop's bound passed first: the stop was answered without its lines, which are withdrawn once op
// is durable, unnamed. recorded marks one whose records are durable while its stop waits for its
// result, which makes it (stopResulted), or its bound, which gives its lines back (releaseStop);
// provisional one whose records were made so, its stop's outcome unknown (withdrawalRecords).
type pendingWithdrawal struct {
	p                     *turnStop
	op                    *journalOp
	reason                string
	lines                 []withheldLine
	expired               bool
	recorded, provisional bool
}

// withdrawal is what withdrawnSends keeps of w's withdrawal of a Send.
func (w *pendingWithdrawal) withdrawal() sendWithdrawal {
	return sendWithdrawal{stop: w.p.id, reason: w.reason}
}

// withheldLine is a line a withdrawal holds, d, with the Send it is a delivery of. read marks a
// card of claude-envoy 7.3.0 to 10.0.6 that a stop took while Dispatch's record of its Send was
// read (withdrawCards), which goes back to that read if the stop gives it back (giveBack).
type withheldLine struct {
	d, send delivery
	read    bool
}

// recordFirst queues the records of w (withdrawalRecords), and keeps w until they are durable.
func (b *bridge) recordFirst(w *pendingWithdrawal) {
	w.op = &journalOp{records: b.withdrawalRecords(w)}
	w.op.durable = func() { b.withdrawRecorded(w) }
	w.op.unwritable = func(err error) bool {
		if w.op.abandoned {
			return false
		}
		b.log.Printf("stop %s withdraws nothing yet: the journal cannot record its withdrawal: %v", w.p.requests[0].id, err)
		return true
	}
	b.withdrawing = append(b.withdrawing, w)
	b.record(w.op)
}

// withdrawalRecords is the withdrawn record of each of w's lines, and a refused record of each
// marked line the bridge owns, as recordWithdrawal makes. While w's stop waits for its result,
// which may give the lines back, those withdrawn records are provisional, so that no rewrite drops
// what a line given back needs (keptJournal), and the refused records, which once durable send
// their line's client a refused receipts line, wait for w to be made (refusalRecords).
func (b *bridge) withdrawalRecords(w *pendingWithdrawal) []JournalRecord {
	w.provisional = !w.p.resulted && !w.expired
	records := make([]JournalRecord, 0, len(w.lines))
	for _, l := range w.lines {
		records = append(records, JournalRecord{Kind: JournalWithdrawn, ID: l.send.id, UUID: l.send.uuid, DispatchMessageID: l.send.message, Stop: w.p.id, Reason: w.reason, Provisional: w.provisional})
		b.log.Printf("stop %s withdraws Envoy delivery %s once the journal holds that withdrawal durable", w.p.requests[0].id, l.d.wireID())
	}
	if w.provisional {
		return records
	}
	return append(records, b.refusalRecords(w)...)
}

// refusalRecords is a refused record of each marked line of w the bridge owns.
func (b *bridge) refusalRecords(w *pendingWithdrawal) []JournalRecord {
	var records []JournalRecord
	for _, l := range w.lines {
		if l.send.receipts && l.send.owned {
			s := b.attemptOf(l.send)
			s.refused++
			records = append(records, JournalRecord{Kind: JournalRefused, ID: l.send.id, UUID: l.send.uuid, Count: s.refused, Reason: w.reason})
		}
	}
	return records
}

// withdrawRecorded makes w's withdrawal, whose records are durable, and answers its stop where it
// waits for nothing else. Each later line of a withdrawn Send is answered withdrawn from then on
// (withdrawnSends). A withdrawal durable only once its stop's bound answered the stop without it
// (expired) is in no stop's answer, so Dispatch hears of it as of one an open finds in the journal
// (replyWithdrawals), whatever the line's client posts: the reply route takes an error on an
// attempt already failed or withdrawn as the attempt's answer and writes nothing
// (packages/envoy/internal/dispatch/api, route_api_v1_messages_{id}_reply+post.go). One whose stop
// has no result yet waits for it (recorded), and one whose stop gave its lines back is made never:
// the released record that follows its records hands them back (giveBack). A withdrawal recorded
// provisional is confirmed with a withdrawn record of each line that is not, beside the refusals
// it deferred, so that a rewrite then drops what the Send's records held (keptJournal).
func (b *bridge) withdrawRecorded(w *pendingWithdrawal) {
	switch {
	case w.p.released:
		return
	case !w.p.resulted && !w.expired:
		w.recorded = true
		return
	}
	b.dropPending(w)
	if w.provisional {
		records := make([]JournalRecord, 0, len(w.lines))
		for _, l := range w.lines {
			records = append(records, JournalRecord{Kind: JournalWithdrawn, ID: l.send.id, UUID: l.send.uuid, DispatchMessageID: l.send.message, Stop: w.p.id, Reason: w.reason})
		}
		b.record(&journalOp{records: append(records, b.refusalRecords(w)...), durable: func() {}, unwritable: keepTrying})
	}
	if b.withdrawnSends == nil {
		b.withdrawnSends = make(map[string]sendWithdrawal)
	}
	for _, l := range w.lines {
		b.withdrawnSends[l.send.message] = w.withdrawal()
		b.withdrawLine(w.p, l.d, l.send.message, w.reason)
	}
	b.answerSettled(w.p)
	if w.expired {
		// The client of a marked line posts its withdrawal itself; claude-envoy 7.3.0 to 10.0.6
		// keep none.
		var unmarked []JournalRecord
		for _, l := range w.lines {
			if !l.d.receipts {
				unmarked = append(unmarked, JournalRecord{Kind: JournalWithdrawn, DispatchMessageID: l.send.message})
			}
		}
		b.replyWithdrawals(unmarked)
	}
	b.startQueued()
}

func (b *bridge) dropPending(w *pendingWithdrawal) {
	b.withdrawing = slices.DeleteFunc(b.withdrawing, func(o *pendingWithdrawal) bool { return o == w })
}

// awaitsWithdrawal is whether a withdrawal of p waits for its record within p's bound.
func (b *bridge) awaitsWithdrawal(p *turnStop) bool {
	return slices.ContainsFunc(b.withdrawing, func(w *pendingWithdrawal) bool { return w.p == p && !w.expired })
}

// heldWaits is whether p, settled from lines held behind its records, which it pressed with
// pending (settleHeld), still waits for the loop to act on those lines before it answers: its
// step's end among them, and each held answer to a cancel of its (heldCancelAnswer), which may
// withdraw a Send that p then names once that withdrawal is durable (withdrawRecorded). It waits so
// until its margin (recordBound).
func (b *bridge) heldWaits(p *turnStop) bool {
	if !p.held || !p.pressedPending {
		return false
	}
	if b.pendingStop == p {
		return true
	}
	for _, c := range b.cancelling {
		if c.p == p && c.heard {
			return true
		}
	}
	return false
}

// answerSettled answers p, settled with p.outcome, once nothing of it waits: no withdrawal for its
// record, and no line it settled from for the loop (heldWaits).
func (b *bridge) answerSettled(p *turnStop) {
	if p.outcome != "" && p.answer == nil && !b.awaitsWithdrawal(p) && !b.heldWaits(p) {
		b.answerStop(p, p.outcome, p.withdrawn, nil)
	}
}

// withholds is whether a withdrawal waiting for its record holds a line of uuid.
func (b *bridge) withholds(uuid string) bool {
	return slices.ContainsFunc(b.withdrawing, func(w *pendingWithdrawal) bool {
		return slices.ContainsFunc(w.lines, func(l withheldLine) bool { return l.d.uuid == uuid })
	})
}

// expireRecords ends p's waits for its withdrawals' records, p's bound having passed: each stays
// owned until its record is durable, when its lines are withdrawn, unnamed
// (pendingWithdrawal.expired).
func (b *bridge) expireRecords(p *turnStop) {
	for _, w := range b.withdrawing {
		if w.p == p {
			w.expired = true
		}
	}
}

// recordWaiter is the oldest stop settled while a withdrawal of it waits for its record, or, ahead
// of those, a stop that waits for lines it settled from (heldWaits): the pending stop, or one whose
// held answer to a cancel the loop has not acted on yet. It is nil where none is; recordBound is
// its bound, or for a stop pressed with its records pending and settled from held lines its margin.
func (b *bridge) recordWaiter() *turnStop {
	if p := b.pendingStop; p != nil && p.outcome != "" && p.answer == nil && b.heldWaits(p) {
		return p
	}
	for _, c := range b.cancelling {
		if p := c.p; c.heard && p.outcome != "" && p.answer == nil && b.heldWaits(p) {
			return p
		}
	}
	for _, w := range b.withdrawing {
		if p := w.p; p.outcome != "" && p.answer == nil && !w.expired {
			return p
		}
	}
	return nil
}

func (b *bridge) recordBound() <-chan time.Time {
	p := b.recordWaiter()
	switch {
	case p == nil || b.claudeExited:
		return nil
	case p.held && p.pressedPending:
		return p.margin
	}
	return p.bound
}

// expireRecordWait answers the stop recordBound belongs to, whose bound or margin has passed
// (answerAtBound).
func (b *bridge) expireRecordWait() {
	b.answerAtBound(b.recordWaiter())
	b.startQueued()
}

// answerAtBound answers p, settled with p.outcome and past its bound or its margin, without the
// withdrawals whose records are not durable: each is made once its record is, unnamed
// (expireRecords).
func (b *bridge) answerAtBound(p *turnStop) {
	b.log.Printf("stop %s answers without the withdrawals whose records are not durable: its wait for them has passed", p.requests[0].id)
	b.expireRecords(p)
	b.answerStop(p, p.outcome, p.withdrawn, nil)
}

// dropWithdrawals ends every withdrawal waiting for its record once Claude Code is done: no record
// of one is appended, each line is answered err, and each stop that waits only for them is
// answered as abandonStop answers a stop then.
func (b *bridge) dropWithdrawals(err error) {
	waiting := b.withdrawing
	b.withdrawing = nil
	for _, w := range waiting {
		if i := slices.Index(b.journalOps, w.op); i >= 0 {
			b.journalOps = slices.Delete(b.journalOps, i, i+1)
		}
		w.op.abandoned = true
		for _, l := range w.lines {
			l.d.respond(err)
		}
	}
	for _, w := range waiting {
		if p := w.p; p.outcome != "" && p.answer == nil {
			b.abandonStop(p, "", err)
		}
	}
}

// refusedBefore is the wire ids of the person's Sends refused unrecorded before p's press that no
// later line of has been handed over (refused), in the order of their refusals.
func (b *bridge) refusedBefore(p *turnStop) []string {
	var ids []string
	for id, r := range b.refused {
		if r.unrecorded && r.seq < p.before {
			ids = append(ids, id)
		}
	}
	slices.SortFunc(ids, func(x, y string) int { return cmp.Compare(b.refused[x].seq, b.refused[y].seq) })
	return ids
}

// sendWithdrawal is a withdrawal of a person's Send (withdrawnSends): reason, the words every later
// line or card of the Send is refused with, and stop, the id of the stop that made it
// (JournalRecord.Stop), "" where its record names none. Only a released record of the same stop
// undoes it (indexJournal).
type sendWithdrawal struct{ stop, reason string }

// recordWithdrawal keeps w, a withdrawal of d, a person's Send: at once for the bridge's life, and
// in the journal once it records, from which a later bridge restores it (indexJournal), so that no
// line or card of that Send is handed over after a restart either. The record waits behind a
// journal that cannot record, as every record does; nothing waits for it. A marked line the bridge
// answered undecided while it held it (saveBehind) is held by its client until a settled or
// refused line, so the same batch refuses it with w's words, the attempt's next refusal: that
// line ends the client's hold, and its next offer of the Send is answered withdrawn
// (answeredWithdrawn).
func (b *bridge) recordWithdrawal(d delivery, w sendWithdrawal) {
	if b.withdrawnSends == nil {
		b.withdrawnSends = make(map[string]sendWithdrawal)
	}
	b.withdrawnSends[d.message] = w
	records := []JournalRecord{{Kind: JournalWithdrawn, ID: d.id, UUID: d.uuid, DispatchMessageID: d.message, Stop: w.stop, Reason: w.reason}}
	if d.receipts && d.owned {
		s := b.attemptOf(d)
		s.refused++
		records = append(records, JournalRecord{Kind: JournalRefused, ID: d.id, UUID: d.uuid, Count: s.refused, Reason: w.reason})
	}
	b.record(&journalOp{records: records, durable: func() {}, unwritable: keepTrying})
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
