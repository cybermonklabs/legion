package claudebridge

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"time"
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

// turnStop belongs to the current step of the named turn. It captures the deliveries queued
// before its press, those whose seq is below before. No step can start until the result resolves
// the stop (or its bound expires), so those still queued and the current, still unechoed taking
// deliveries are all the deliveries the press can withdraw. A captured delivery the transcript's
// read shows written leaves the queue, and the capture with it (reconciled); a delivery queued
// after the press is never captured.
//
// The result fills in what the stop is settled with (settleStop): whether it aborted the step,
// whether a step of the bridge's was open, the deliveries queued by then (seq below ended) and the
// taking deliveries it ended without their echo. readFrom is the first read of the transcript
// that can settle the stop, one that starts after the result, where a taking delivery carries a
// native UUID, and 0 where none does (reconciled). withdrawn is the Dispatch message ids of the
// deliveries it has withdrawn, which its one answer names: those it captured, withdrawn at once
// where a read that failed reached it (withdrawCaptured), and those it withdraws as it settles.
//
// held is a stop settled from its result while that result is read and held, not acted on
// (settleHeld). It stays the pending stop until the loop acts on that result, which only ends the
// turn (result). answer is the answer it gave, which a later request of its turn gets too.
// outcome is the answer of a stop settled while a withdrawal of it waits for its record
// (pendingWithdrawal), which it gives once none waits or its bound passes.
type turnStop struct {
	requests        []stopRequest
	before          uint64
	deferred, retry bool
	probeFailed     bool
	bound           <-chan time.Time
	started         time.Time

	aborted, stepped bool
	ended            uint64
	taking           []delivery
	readFrom         uint64
	withdrawn        []string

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

func (b *bridge) controlResponse(id, subtype string) {
	switch {
	case id == initializeID && b.initializeBound != nil && !b.claudeExited && (subtype == "success" || subtype == "error"):
		b.log.Printf("initialize control response: %s", subtype)
		b.initializeBound = nil
		b.releaseStartup()
	case strings.HasPrefix(id, interruptPrefix):
		// A success also comes for an idle or dropped interrupt. Only the step's result can
		// tell us how it ended; keeping the request id here also identifies late acknowledgments.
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
			requests: []stopRequest{req}, before: b.arrivals, deferred: deferred,
			bound: b.cfg.clock().After(turnStopTimeout), started: time.Now(),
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

func (b *bridge) sendFirstInterrupt() {
	b.expireStopIfReady()
	p := b.pendingStop
	if p == nil {
		return
	}
	p.deferred = false
	p.retry = b.stepping && (!b.stepInitialized || b.commandInit || b.commandResult)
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
	if p := b.pendingStop; p != nil && !p.held && !b.claudeExited {
		return p.bound
	}
	return nil
}

func (b *bridge) expireStopIfReady() {
	select {
	case <-b.stopBound():
		b.dropStop("not_taken", nil)
	default:
	}
}

// dropStop answers the pending stop, if one is, with outcome or err, withdrawing nothing. A stop
// settled from its held result has its answer already, or waits for it in settling.
func (b *bridge) dropStop(outcome string, err error) {
	if p := b.pendingStop; p != nil {
		b.pendingStop = nil
		if !p.held {
			b.answerStop(p, outcome, nil, err)
		}
	}
}

// settleHeld settles p from the result that ends its step with its interrupt, which is read and
// held, not acted on yet (heldEnd), as settleStop settles it at that result: p stopped the turn,
// and withdraws the person's deliveries it captured, none of which was handed over, whatever keeps
// the loop from acting on the result, such as a journal that cannot record the output before it.
// Where what it withdraws waits for the transcript's first read (awaitsTranscript), it waits in
// settling, as at its result. Its step's taking deliveries are none (heldEnd), and no step can
// start before the loop acts on the result, which then ends the turn (result).
func (b *bridge) settleHeld(p *turnStop) {
	p.held, p.retry = true, false
	p.aborted, p.stepped, p.ended = true, b.stepping, b.arrivals
	b.settleOrWait(p)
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
// other delivery is answered not taken. The turn the frame was to be a step of then ends.
func (b *bridge) stopRecording(p *turnStop) {
	f := b.recordingFrame
	b.recording, b.recordingUUID, b.recordingFrame = false, "", nil
	f.op.abandoned = true
	f.op.release()
	b.pendingStop = nil
	p.aborted, p.ended, p.taking = true, b.arrivals, []delivery{f.d}
	b.log.Printf("stop %s withdraws Envoy delivery %s, whose handover record the journal has not made durable: it is never written", p.requests[0].id, f.d.id)
	b.settleOrWait(p)
	b.endTurnWithout(f.orElse)
}

// settleOrWait settles p now, or, where what it withdraws waits for the native transcript's read
// (awaitsTranscript), once that read ends (reconciled).
func (b *bridge) settleOrWait(p *turnStop) {
	if b.awaitsTranscript(p) {
		b.log.Printf("stop %s waits for the native transcript to settle what it withdraws", p.requests[0].id)
		b.settling = append(b.settling, p)
		if b.reading == nil {
			b.readNative()
		}
		return
	}
	b.settleStop(p)
}

// settleStop answers p as its result decides. A result that aborted the step stopped the turn. One
// that ends the step before the interrupt takes it stops the turn only where the turn would have
// gone on: in a turn the bridge stepped, a delivery queued by then would have been the next step,
// and the turn ends there instead. A turn Claude Code started by itself ends there with or without
// the stop, and its queue starts the next turn, so the stop is nothing and the queue stays as it
// is. A stop that has withdrawn a delivery already stopped its turn (stopsTurn). The taking
// deliveries the stop does not withdraw were never taken: the read p waited for took out those the
// loaded snapshot records (takeWritten). Where a withdrawal of p waits for its record
// (pendingWithdrawal), p answers once that record is durable, or at its bound without it.
func (b *bridge) settleStop(p *turnStop) {
	outcome := "nothing"
	if b.stopsTurn(p) {
		outcome = "stopped"
		b.withdrawForStop(p, false)
	}
	for _, d := range p.taking {
		b.unstopped(d)
	}
	p.taking = nil
	if b.awaitsWithdrawal(p) {
		p.outcome = outcome
		b.log.Printf("stop %s answers once the journal holds what it withdraws durable", p.requests[0].id)
		return
	}
	b.answerStop(p, outcome, p.withdrawn, nil)
}

// unstopped answers d, a delivery whose step a stop ended without its echo and that the stop does
// not withdraw, and each line that waits on it, not taken.
func (b *bridge) unstopped(d delivery) {
	answer := func(w delivery) {
		b.retireHeld(w)
		b.notTaken(w)
		w.respond(errNotTaken)
	}
	answer(d)
	b.settleWaiting(d.uuid, answer)
	delete(b.handed, d.uuid)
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
// records, and takes it out of p.taking: Claude Code wrote it, so the stop neither withdraws it
// nor answers it not taken.
func (b *bridge) takeWritten(p *turnStop) {
	p.taking = slices.DeleteFunc(p.taking, func(d delivery) bool {
		if _, written := b.native[d.uuid]; d.uuid == "" || !written {
			return false
		}
		b.log.Printf("Envoy delivery %s is in the native transcript, so Claude Code took it before stop %s", d.id, p.requests[0].id)
		d.respond(nil)
		b.settleWaiting(d.uuid, func(w delivery) { w.respond(nil) })
		return true
	})
}

// awaitsTranscript is whether settling p, whose result has come, must wait for a read of the
// native transcript. It must where its result ended a delivery with a native UUID unechoed
// (readFrom): the delivery is taken where the loaded snapshot records it once a read that started
// after that result ends. It must also wait for the first read that succeeds, while no snapshot is
// loaded, where a delivery that read has yet to reconcile decides it: a captured person's
// delivery, which the stop withdraws only where the transcript does not record it, or, for a step
// of the bridge's that ended by itself, a queue of such deliveries alone, which is a next step
// only where one of them is unwritten. Until a read succeeds, every queued delivery with a native
// UUID is one it has yet to reconcile, between a read that failed and the next too (rereadDelay):
// an earlier process may have written it, so a read that fails decides none of them but a
// delivery of a UUID already refused at a bound, which it refuses the same way, unwritten, and the
// stop keeps waiting past it (reconciled). Once a snapshot is loaded, each queued delivery has
// been checked against it (answeredNatively), as deliver took it or as the read that loaded it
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
		outcome, err = "stopped", nil
	}
	b.answerStop(p, outcome, p.withdrawn, err)
}

// settleBound is the bound of the oldest stop in settling. They wait in the order they were
// pressed, so it is the first to pass.
func (b *bridge) settleBound() <-chan time.Time {
	if len(b.settling) > 0 && !b.claudeExited {
		return b.settling[0].bound
	}
	return nil
}

// expireSettling answers the oldest stop in settling not_taken once its bound has passed before
// the transcript's read ended: like a stop no result answered in time, it withdraws nothing, and
// the deliveries it held back go on (sendable) once no stop holds them.
func (b *bridge) expireSettling() {
	p := b.settling[0]
	b.settling = slices.Delete(b.settling, 0, 1)
	b.abandonStop(p, "not_taken", nil)
	b.startQueued()
}

// answerStop sends the same answer to every request that p holds. A stopped answer always carries
// a withdrawn list, empty where the stop withdrew nothing.
func (b *bridge) answerStop(p *turnStop, outcome string, withdrawn []string, err error) {
	answer := InboxAnswer{OK: err == nil, Outcome: outcome}
	label := outcome
	if err != nil {
		answer.Error = err.Error()
		label = answer.Error
	}
	if outcome == "stopped" {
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
// and withdrawn only once its record is (recordFirst).
func (b *bridge) withdrawForStop(p *turnStop, capturedAlone bool) {
	captured := b.captured(p)
	refused := b.refusedBefore(p)
	sendOf := func(d delivery) (delivery, bool) {
		if d.message != "" {
			return d, true
		}
		if event, message, ok := b.noticeOf(d); ok {
			return delivery{id: event, message: message}, true
		}
		return delivery{}, false
	}
	person := func(d delivery) bool {
		_, ok := sendOf(d)
		return ok
	}
	if len(p.taking) == 0 && len(captured) == 0 && len(refused) == 0 {
		return
	}
	if !p.aborted && len(p.withdrawn) == 0 && !b.awaitsWithdrawal(p) && !slices.ContainsFunc(captured, person) && len(refused) == 0 {
		return
	}
	// Every request of p names its turn (requestStop), which may have ended since.
	pending := &pendingWithdrawal{p: p, reason: "withdrawn by a stop of turn " + p.requests[0].turn}
	withdraw := func(taking bool) func(delivery) bool {
		return func(d delivery) bool {
			send, ok := sendOf(d)
			switch {
			case !ok:
				return false
			case b.recordsFirst(d):
				pending.lines = append(pending.lines, withheldLine{d: d, send: send, taking: taking})
			default:
				b.recordWithdrawal(send, pending.reason)
				b.withdrawLine(p, d, send.message, pending.reason)
			}
			return true
		}
	}
	if !capturedAlone {
		p.taking = slices.DeleteFunc(p.taking, withdraw(true))
	}
	kept := len(slices.DeleteFunc(captured, withdraw(false)))
	b.queue = slices.Delete(b.queue, kept, len(captured))
	for _, id := range refused {
		r := b.refused[id]
		r.unrecorded = false
		b.refused[id] = r
		b.log.Printf("stop %s withdraws Envoy delivery %s, which the bridge refused unrecorded: it is never written", p.requests[0].id, id)
		b.retireHeld(delivery{id: r.attempt.ID, uuid: r.attempt.UUID})
		b.recordWithdrawal(delivery{id: r.attempt.ID, uuid: r.attempt.UUID, message: r.message}, pending.reason)
		b.nameWithdrawn(p, r.message)
	}
	if len(pending.lines) > 0 {
		b.recordFirst(pending)
	}
}

// withdrawLine answers d, a line of a person's Send of message that p withdraws for reason,
// withdrawn, and so each line that waits on it, a card answered from its attempt among them, whose
// wire id a relay's notice names (refused), and names message in p's answer.
func (b *bridge) withdrawLine(p *turnStop, d delivery, message, reason string) {
	withdrawn := func(w delivery) {
		w.refuse("withdrawn", reason)
		b.refusedLine(w, false)
		b.retireHeld(w)
		b.notTaken(w)
	}
	withdrawn(d)
	b.settleWaiting(d.uuid, withdrawn)
	delete(b.handed, d.uuid)
	b.nameWithdrawn(p, message)
}

// nameWithdrawn adds message to what p's one answer names, where p has not answered yet. A
// redelivery that joined its delivery's wait (answeredNatively) names the same message.
func (b *bridge) nameWithdrawn(p *turnStop, message string) {
	if p.answer == nil && !slices.Contains(p.withdrawn, message) {
		p.withdrawn = append(p.withdrawn, message)
	}
}

// recordsFirst is whether a stop withdraws d, a line of a person's Send, only once the journal
// holds that withdrawal durable. A line with no take_receipts mark comes from a plugin that keeps
// no withdrawal record of its own, claude-envoy 7.3.0, which runs only under tmux, where the
// journal has no store and is durable at one local sync. Told of a withdrawal the journal then
// lost, that plugin would settle the line and the stop's answer would name the Send, while the
// next bridge, finding no record, hands the Send's card over. A line of the current plugin, and
// any line where the journal has a store, as in a pod, is withdrawn at once: its plugin keeps the
// withdrawal itself, and a stop does not wait on the store.
func (b *bridge) recordsFirst(d delivery) bool {
	return !d.receipts && b.cfg.JournalSink == nil
}

// pendingWithdrawal is a stop's withdrawal of lines that must be durable first (recordsFirst),
// made only once op, their withdrawn records, is (withdrawRecorded): each line with the Send it is
// a delivery of and whether it was a taking delivery of p's step. Until then the lines are in no
// queue or list, and no later delivery is handed over (sendable). expired marks one whose stop's
// bound passed while op was in flight: the stop was answered without its lines, and op's batch
// decides them, withdrawing them where it is durable and giving them back where it fails.
type pendingWithdrawal struct {
	p       *turnStop
	op      *journalOp
	reason  string
	lines   []withheldLine
	expired bool
}

type withheldLine struct {
	d, send delivery
	taking  bool
}

// recordFirst queues the withdrawn records of w's lines, and keeps w until they are durable or
// given up. Where the journal cannot record, its op is tried again until p's bound.
func (b *bridge) recordFirst(w *pendingWithdrawal) {
	records := make([]JournalRecord, 0, len(w.lines))
	for _, l := range w.lines {
		records = append(records, JournalRecord{Kind: JournalWithdrawn, ID: l.send.id, UUID: l.send.uuid, Message: l.send.message, Reason: w.reason})
		b.log.Printf("stop %s withdraws Envoy delivery %s once the journal holds that withdrawal durable", w.p.requests[0].id, l.d.wireID())
	}
	w.op = &journalOp{records: records}
	w.op.durable = func() { b.withdrawRecorded(w) }
	w.op.unwritable = func(err error) bool {
		switch {
		case w.op.abandoned:
			return false
		case w.expired:
			b.restoreWithdrawal(w)
			return false
		}
		b.log.Printf("stop %s withdraws nothing yet: the journal cannot record its withdrawal: %v", w.p.requests[0].id, err)
		return true
	}
	b.withdrawing = append(b.withdrawing, w)
	b.record(w.op)
}

// withdrawRecorded makes w's withdrawal, whose records are durable, and answers its stop where it
// waits for nothing else. A withdrawal durable only once its stop's bound answered the stop
// without it (expired) is in no stop's answer, so Dispatch hears of it as of one an open finds in
// the journal (replyWithdrawals), whatever the line's client posts: the reply route takes an error
// on an attempt already failed or withdrawn as the attempt's answer and writes nothing
// (packages/envoy/internal/dispatch/api, route_api_v1_messages_{id}_reply+post.go).
func (b *bridge) withdrawRecorded(w *pendingWithdrawal) {
	b.dropPending(w)
	for _, l := range w.lines {
		b.withdrawLine(w.p, l.d, l.send.message, w.reason)
	}
	if p := w.p; p.outcome != "" && p.answer == nil && !b.awaitsWithdrawal(p) {
		b.answerStop(p, p.outcome, p.withdrawn, nil)
	}
	if w.expired {
		b.replyWithdrawals(w.op.records)
	}
	b.startQueued()
}

// restoreWithdrawal gives w's lines back, its records never durable: each queued line, and each
// taking one of a frame never written to Claude Code (stopRecording), to its place in the queue,
// and each taking one Claude Code was handed is answered not taken, as a stop that withdraws
// nothing answers it (unstopped).
func (b *bridge) restoreWithdrawal(w *pendingWithdrawal) {
	b.dropPending(w)
	for _, l := range w.lines {
		if _, wrote := b.offered[l.d.uuid]; l.taking && wrote {
			b.unstopped(l.d)
			continue
		}
		at := slices.IndexFunc(b.queue, func(q delivery) bool { return q.seq > l.d.seq })
		if at < 0 {
			at = len(b.queue)
		}
		b.queue = slices.Insert(b.queue, at, l.d)
		b.log.Printf("stop %s does not withdraw Envoy delivery %s: the journal did not hold that withdrawal durable within the stop's bound, and it keeps its place", w.p.requests[0].id, l.d.wireID())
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

// withholds is whether a withdrawal waiting for its record holds a line of uuid.
func (b *bridge) withholds(uuid string) bool {
	return slices.ContainsFunc(b.withdrawing, func(w *pendingWithdrawal) bool {
		return slices.ContainsFunc(w.lines, func(l withheldLine) bool { return l.d.uuid == uuid })
	})
}

// expireRecords ends p's waits for its withdrawals' records, p's bound having passed: a record not
// yet appended never is, and its lines keep their place (restoreWithdrawal); one in flight is left
// to its batch (pendingWithdrawal.expired).
func (b *bridge) expireRecords(p *turnStop) {
	for _, w := range slices.Clone(b.withdrawing) {
		if w.p != p || w.expired {
			continue
		}
		if i := slices.Index(b.journalOps, w.op); i >= 0 {
			b.journalOps = slices.Delete(b.journalOps, i, i+1)
			b.restoreWithdrawal(w)
			continue
		}
		w.expired = true
		// A failure of its batch then asks unwritable again, which gives the lines back.
		w.op.failed = false
	}
}

// recordWaiter is the oldest stop settled while a withdrawal of it waits for its record, and nil
// where none is; recordBound is its bound.
func (b *bridge) recordWaiter() *turnStop {
	for _, w := range b.withdrawing {
		if p := w.p; p.outcome != "" && p.answer == nil && !w.expired {
			return p
		}
	}
	return nil
}

func (b *bridge) recordBound() <-chan time.Time {
	if p := b.recordWaiter(); p != nil && !b.claudeExited {
		return p.bound
	}
	return nil
}

// expireRecordWait answers the stop recordBound belongs to, whose bound has passed, without the
// withdrawals whose records are not durable.
func (b *bridge) expireRecordWait() {
	p := b.recordWaiter()
	b.expireRecords(p)
	b.answerStop(p, p.outcome, p.withdrawn, nil)
	b.startQueued()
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

// recordWithdrawal keeps that a stop withdrew d, a person's Send, for reason: at once for the
// bridge's life, and in the journal once it records, from which a later bridge restores it
// (indexJournal), so that no line or card of that Send is handed over after a restart either. The
// record waits behind a journal that cannot record, as every record does; nothing waits for it. A
// marked line the bridge answered undecided while it held it (saveBehind) is held by its client
// until a settled or refused line, so the same batch refuses it with reason, the attempt's next
// refusal: that line ends the client's hold, and its next offer of the Send is answered withdrawn
// (answeredWithdrawn).
func (b *bridge) recordWithdrawal(d delivery, reason string) {
	if b.withdrawnSends == nil {
		b.withdrawnSends = make(map[string]string)
	}
	b.withdrawnSends[d.message] = reason
	records := []JournalRecord{{Kind: JournalWithdrawn, ID: d.id, UUID: d.uuid, Message: d.message, Reason: reason}}
	if d.receipts && d.owned {
		s := b.attemptOf(d)
		s.refused++
		records = append(records, JournalRecord{Kind: JournalRefused, ID: d.id, UUID: d.uuid, Count: s.refused, Reason: reason})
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
