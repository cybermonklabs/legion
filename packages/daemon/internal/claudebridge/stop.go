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

	held   bool
	answer *InboxAnswer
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
// loaded snapshot records (takeWritten).
func (b *bridge) settleStop(p *turnStop) {
	outcome := "nothing"
	if b.stopsTurn(p) {
		outcome = "stopped"
		b.withdrawForStop(p, false)
	}
	answer := func(d delivery) {
		b.retireHeld(d)
		b.notTaken(d)
		d.respond(errNotTaken)
	}
	for _, d := range p.taking {
		answer(d)
		b.settleWaiting(d.uuid, answer)
	}
	b.forget(p.taking)
	b.answerStop(p, outcome, p.withdrawn, nil)
}

// stopsTurn is whether p stopped its turn (settleStop): its result aborted the step, it has
// withdrawn a delivery already, or, in a turn the bridge stepped, a delivery queued by then would
// have been the next step.
func (b *bridge) stopsTurn(p *turnStop) bool {
	return p.aborted || len(p.withdrawn) > 0 || p.stepped && len(b.queue) > 0 && b.queue[0].seq < p.ended
}

// withdrawCaptured withdraws the person's deliveries p captured from the queue, as settleStop
// would, where a read that failed reached p while a delivery its step ended unechoed is still
// undecided (reconciled): none of them was written, whatever Claude Code did with that one. Each
// is answered withdrawn now, and p's one answer, once that delivery is decided or p's bound passes,
// names it (turnStop.withdrawn). The taking deliveries stay p's.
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
// withdrawn keeps its place. A stop that withdrew what it captured already, where a read that
// failed reached it (withdrawCaptured), stopped its turn, so it is answered stopped, naming those,
// whether its bound passed or Claude Code is done: each of them was answered withdrawn, and its
// one answer names every withdrawal. The taking deliveries its result ended are no longer the
// stop's: where its bound passed, each is what any step that ended without its echo leaves
// (awaitUnechoed), with the bound of its wait for a read that its step's end started
// (boundReads), and where Claude Code is done, no read will settle it, so each is answered err, as
// Run answers each delivery in unechoed then.
func (b *bridge) abandonStop(p *turnStop, outcome string, err error) {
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
// own turn.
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
	if !p.aborted && len(p.withdrawn) == 0 && !slices.ContainsFunc(captured, person) && len(refused) == 0 {
		return
	}
	var reason string
	withdrawal := func(send delivery) {
		if reason == "" {
			// Every request of p names its turn (requestStop), which may have ended since.
			reason = "withdrawn by a stop of turn " + p.requests[0].turn
		}
		b.recordWithdrawal(send, reason)
		// A redelivery that joined its delivery's wait (answeredNatively) names the same message.
		if !slices.Contains(p.withdrawn, send.message) {
			p.withdrawn = append(p.withdrawn, send.message)
		}
	}
	withdraw := func(d delivery) bool {
		send, ok := sendOf(d)
		if !ok {
			return false
		}
		withdrawal(send)
		withdrawn := func(w delivery) {
			w.refuse("withdrawn", reason)
			b.retireHeld(w)
			b.notTaken(w)
		}
		withdrawn(d)
		b.settleWaiting(d.uuid, withdrawn)
		delete(b.handed, d.uuid)
		return true
	}
	if !capturedAlone {
		p.taking = slices.DeleteFunc(p.taking, withdraw)
	}
	kept := len(slices.DeleteFunc(captured, withdraw))
	b.queue = slices.Delete(b.queue, kept, len(captured))
	for _, id := range refused {
		r := b.refused[id]
		r.unrecorded = false
		b.refused[id] = r
		b.log.Printf("stop %s withdraws Envoy delivery %s, which the bridge refused unrecorded: it is never written", p.requests[0].id, id)
		b.retireHeld(delivery{id: r.attempt.ID, uuid: r.attempt.UUID})
		withdrawal(delivery{id: r.attempt.ID, uuid: r.attempt.UUID, message: r.message})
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
// record waits behind a journal that cannot record, as every record does; nothing waits for it.
func (b *bridge) recordWithdrawal(d delivery, reason string) {
	if b.withdrawnSends == nil {
		b.withdrawnSends = make(map[string]string)
	}
	b.withdrawnSends[d.message] = reason
	b.record(&journalOp{records: []JournalRecord{{Kind: JournalWithdrawn, ID: d.id, UUID: d.uuid, Message: d.message, Reason: reason}},
		durable: func() {}, unwritable: keepTrying})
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
