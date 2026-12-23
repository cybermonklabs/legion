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
	legacyStopBound = 3 * time.Second
	stopAnswerRoom  = 500 * time.Millisecond
	pendingMargin   = 500 * time.Millisecond
	maxStopWait     = 60 * time.Second
)

const (
	stopStopped  = "stopped"
	stopNothing  = "nothing"
	stopNotTaken = "not_taken"
)

type stopRequest struct {
	id, turn string
	wait     time.Duration
	answer   chan<- InboxAnswer
}

func (req stopRequest) bound() time.Duration {
	if req.wait == 0 {
		return legacyStopBound
	}
	return req.wait - stopAnswerRoom
}

type turnStop struct {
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

	aborted, stepped   bool
	ended              uint64
	taking             []delivery
	readFrom           uint64
	withdrawn          []string
	targetRecords      int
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

func (b *bridge) controlResponse(id, subtype string, body json.RawMessage) {
	switch {
	case id == initializeID && b.initializeBound != nil && !b.claudeExited && (subtype == "success" || subtype == "error"):
		b.log.Printf("initialize control response: %s", subtype)
		b.initializeBound = nil
		b.releaseStartup()
	case strings.HasPrefix(id, interruptPrefix):
		b.log.Printf("interrupt control response %s: %s", id, subtype)
		b.interruptRead(id)
	case strings.HasPrefix(id, cancelPrefix):
		b.cancelAnswered(id, subtype, body)
	}
}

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

func (b *bridge) handedSendOf(d delivery) (delivery, bool) {
	if send, ok := b.sendOf(d); ok {
		return send, true
	}
	return cardSend(d)
}

const pressBound = time.Second

const cancelAnswerBound = time.Second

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

func (b *bridge) expirePress() {
	p := b.waitingPress()
	b.log.Printf("stop %s presses with the records of its turn pending: they were not durable within %v", p.requests[0].id, pressBound)
	b.pressStop(p, p.cancels)
}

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

type cancelRequest struct {
	p              *turnStop
	uuid           string
	heard, removed bool
	heardAt        uint64
}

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

func (b *bridge) owedRecords(p *turnStop) []JournalRecord {
	var records []JournalRecord
	for _, a := range b.owedSends() {
		if s := b.attempts[a]; s.stopTarget == nil {
			records = append(records, JournalRecord{Kind: JournalStopTarget, ID: a.ID, UUID: a.UUID, DispatchMessageID: s.handover.DispatchMessageID, Stop: p.id, Reason: stopReason(p)})
		}
	}
	return append(records, b.heldIntents(p)...)
}

func (b *bridge) unstarted(h *handedFrame) bool {
	if h.state == "queued" {
		return true
	}
	writes, known := writesLifecycle(b.claudeVersion)
	return h.state == "" && (b.lifecycleSeen || writes || !known)
}

func (b *bridge) handedDelivery(uuid string) (delivery, bool) {
	for _, ds := range [][]delivery{b.taking, b.unechoed, b.pending, b.undecided} {
		if i := slices.IndexFunc(ds, func(d delivery) bool { return d.uuid == uuid }); i >= 0 {
			return ds[i], true
		}
	}
	return delivery{}, false
}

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

func cancelledAnswer(subtype string, body json.RawMessage) bool {
	var answer struct {
		Cancelled bool `json:"cancelled"`
	}
	return subtype == "success" && json.Unmarshal(body, &answer) == nil && answer.Cancelled
}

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

func (b *bridge) awaitsTarget(p *turnStop) bool {
	return !(p.held && p.pressedPending) && (p.targetRecords > 0 || !p.cancelsLapsed && (b.awaitsCancel(p) || b.awaitsEvidence(p)))
}

func (b *bridge) awaitsEvidence(p *turnStop) bool {
	for _, h := range b.handed {
		if h.stop == p && h.cancel == "" {
			return true
		}
	}
	return false
}

func (b *bridge) awaitsCancel(p *turnStop) bool {
	for id, c := range b.cancelling {
		if h := b.handed[c.uuid]; c.p == p && !c.heard && h != nil && h.stop == p && h.cancel == id {
			return true
		}
	}
	return false
}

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

func (b *bridge) cancelBound() <-chan time.Time {
	if p := b.cancelWaiter(); p != nil {
		return p.cancelBy
	}
	return nil
}

func (b *bridge) cancelWaiter() *turnStop {
	for _, p := range append([]*turnStop{b.pendingStop}, b.settling...) {
		if p != nil && p.answer == nil && p.cancelBy != nil && !p.cancelsLapsed && !b.claudeExited {
			return p
		}
	}
	return nil
}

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

func (b *bridge) resumeStop(p *turnStop) {
	if !slices.Contains(b.settling, p) || b.awaitsTarget(p) || b.awaitsTranscript(p) {
		return
	}
	b.settling = slices.DeleteFunc(b.settling, func(q *turnStop) bool { return q == p })
	b.settleStop(p)
	b.startQueued()
}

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

func (b *bridge) settleStoppedAnotherTurn(p *turnStop) {
	p.held, p.retry = true, false
	p.aborted, p.stepped, p.ended = true, true, b.arrivals
	b.settleAtBound(p)
	b.startQueued()
}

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

func (b *bridge) settleHeld(p *turnStop) {
	p.held, p.retry = true, false
	p.aborted, p.stepped, p.ended = true, b.stepping(), b.arrivals
	b.settleOrWait(p)
	if p.answer == nil && b.heldWaits(p) {
		b.log.Printf("stop %s answers once the lines it settled from are acted on and what they withdraw is durable, or %v before its bound", p.requests[0].id, pendingMargin)
	}
}

type recordedFrame struct {
	d      delivery
	op     *journalOp
	orElse func()
}

func (b *bridge) stopRecording(p *turnStop) {
	f := b.recordingFrame
	b.recording, b.recordingUUID, b.recordingFrame = false, "", nil
	f.op.abandoned = true
	f.op.release()
	b.markFiled(f.d)
	b.pendingStop = nil
	p.aborted, p.ended, p.taking = true, b.arrivals, []delivery{f.d}
	b.log.Printf("stop %s withdraws Envoy delivery %s, whose handover record the journal has not made durable: it is never written", p.requests[0].id, f.d.id)
	b.recordUnpressed(p)
	b.settleOrWait(p)
	b.endTurnWithout(f.orElse)
}

func (b *bridge) recordUnpressed(p *turnStop) {
	p.deferred = false
	b.recordIntents(p, append(b.owedRecords(p), b.cardIntents(p)...))
	w := &pendingWithdrawal{p: p, reason: stopReason(p)}
	b.withdrawCards(w)
	if len(w.lines) > 0 {
		b.recordFirst(w)
	}
}

func (b *bridge) recordIntents(p *turnStop, intents []JournalRecord) {
	if len(intents) > 0 {
		p.intents = append(p.intents, intents...)
		b.holdIntents(p, intents)
		b.record(&journalOp{records: intents, durable: func() {}, unwritable: keepTrying})
	}
}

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

func (b *bridge) settleAtBound(p *turnStop) {
	b.settleStop(p)
	if p.answer == nil {
		b.answerAtBound(p)
	}
}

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

func (b *bridge) stopsTurn(p *turnStop) bool {
	return p.aborted || len(p.withdrawn) > 0 || b.awaitsWithdrawal(p) ||
		p.stepped && len(b.queue) > 0 && b.queue[0].seq < p.ended
}

func (b *bridge) withdrawCaptured(p *turnStop) {
	if b.stopsTurn(p) {
		b.withdrawForStop(p, true)
	}
}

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

func (b *bridge) settleBound() <-chan time.Time {
	if i := b.unansweredSettling(); i >= 0 && !b.claudeExited {
		return b.settling[i].bound
	}
	return nil
}

func (b *bridge) unansweredSettling() int {
	return slices.IndexFunc(b.settling, func(p *turnStop) bool { return p.answer == nil })
}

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

func (b *bridge) captured(p *turnStop) []delivery {
	n := 0
	for n < len(b.queue) && b.queue[n].seq < p.before {
		n++
	}
	return b.queue[:n]
}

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

func (b *bridge) sendOf(d delivery) (delivery, bool) {
	if d.message != "" {
		return d, true
	}
	if event, message, ok := b.noticeOf(d); ok {
		return delivery{id: event, message: message}, true
	}
	return delivery{}, false
}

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

func (b *bridge) nameWithdrawn(p *turnStop, message string) {
	if p.answer == nil && !slices.Contains(p.withdrawn, message) {
		p.withdrawn = append(p.withdrawn, message)
	}
}

func (b *bridge) recordsFirst(d delivery) bool {
	_, handed := b.offered[d.uuid]
	_, filed := b.filed[JournalAttempt{ID: d.id, UUID: d.uuid}]
	return d.uuid != "" && (handed || filed) || d.line != nil || !d.receipts && b.cfg.JournalSink == nil
}

func (b *bridge) filedSend(id string) bool {
	for a := range b.filed {
		if a.ID == id {
			return true
		}
	}
	return false
}

type pendingWithdrawal struct {
	p                     *turnStop
	op                    *journalOp
	reason                string
	lines                 []withheldLine
	expired               bool
	recorded, provisional bool
}

func (w *pendingWithdrawal) withdrawal() sendWithdrawal {
	return sendWithdrawal{stop: w.p.id, reason: w.reason}
}

type withheldLine struct {
	d, send delivery
	read    bool
}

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

func (b *bridge) awaitsWithdrawal(p *turnStop) bool {
	return slices.ContainsFunc(b.withdrawing, func(w *pendingWithdrawal) bool { return w.p == p && !w.expired })
}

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

func (b *bridge) answerSettled(p *turnStop) {
	if p.outcome != "" && p.answer == nil && !b.awaitsWithdrawal(p) && !b.heldWaits(p) {
		b.answerStop(p, p.outcome, p.withdrawn, nil)
	}
}

func (b *bridge) withholds(uuid string) bool {
	return slices.ContainsFunc(b.withdrawing, func(w *pendingWithdrawal) bool {
		return slices.ContainsFunc(w.lines, func(l withheldLine) bool { return l.d.uuid == uuid })
	})
}

func (b *bridge) expireRecords(p *turnStop) {
	for _, w := range b.withdrawing {
		if w.p == p {
			w.expired = true
		}
	}
}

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

func (b *bridge) expireRecordWait() {
	b.answerAtBound(b.recordWaiter())
	b.startQueued()
}

func (b *bridge) answerAtBound(p *turnStop) {
	b.log.Printf("stop %s answers without the withdrawals whose records are not durable: its wait for them has passed", p.requests[0].id)
	b.expireRecords(p)
	b.answerStop(p, p.outcome, p.withdrawn, nil)
}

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

type sendWithdrawal struct{ stop, reason string }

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
