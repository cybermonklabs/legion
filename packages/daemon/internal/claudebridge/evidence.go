package claudebridge

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	codeUndecided       = "undecided"
	codeTakeUnrecorded  = "take_unrecorded"
	codeFrameUnrecorded = "frame_unrecorded"
)

type handedFrame struct {
	state              string
	final              bool
	started            bool
	stepEnded, waiting bool
	foreign, fieldless bool
	behind             bool
	undecided          bool
	lapsed             bool
	pass               <-chan time.Time
	passed             bool
	handedAt           time.Time
	readAtStepEnd      bool
	bound              <-chan time.Time
	stop               *turnStop
	cancel             string
	row                string
	mark               bool
}

type resultInputs struct {
	listed      bool
	named       []string
	turns       int
	promptCheck bool
	blocked     bool
}

func readResultInputs(uuids *[]string, turns int, errors []string) resultInputs {
	in := resultInputs{listed: uuids != nil, turns: turns}
	if uuids != nil {
		in.named = *uuids
	}
	in.promptCheck = turns == 0 && slices.ContainsFunc(errors, func(e string) bool { return strings.HasPrefix(e, "prompt_check") })
	return in
}

func (in resultInputs) droppedAtCheck(uuid string) bool {
	return in.promptCheck && len(in.named) == 1 && in.named[0] == uuid
}

func (b *bridge) handOver(d delivery) {
	if d.uuid == "" {
		return
	}
	if b.handed == nil {
		b.handed = make(map[string]*handedFrame)
	}
	h := &handedFrame{row: d.row, mark: d.mark, handedAt: b.cfg.clock().Now()}
	b.handed[d.uuid] = h
	b.armFrame(d.uuid, h)
}

func (b *bridge) frameLifecycle(uuid, state string) {
	if !b.frameRow(uuid, state) {
		return
	}
	h := b.handed[uuid]
	b.lifecycleSeen = true
	if droppedUnrun(state, h.started) {
		b.leftQueue(cmp.Or(h.row, uuid), dropCancelledState)
		if p := h.stop; p != nil {
			b.withdrawCancelled(p, uuid)
			return
		}
	}
	if !h.stepEnded && h.state != state {
		h.bound = nil
	}
	h.state = state
	h.started = h.started || state == "started"
	if state == "queued" || state == "started" || h.final {
		b.paceQueued()
		return
	}
	h.final = true
	b.paceQueued()
	if h.foreign {
		b.undecide(uuid, "its final state came after a result that did not name it")
		return
	}
	if h.stepEnded && !h.undecided {
		b.armFrame(uuid, h)
	}
	b.startQueued()
}

func (b *bridge) frameRow(uuid, state string) bool {
	return b.handed[uuid] != nil && state != ""
}

func droppedUnrun(state string, started bool) bool {
	return state == "cancelled" && !started
}

func (b *bridge) echoTakes(uuid string) bool {
	return b.echoTakesAfter(uuid, false, false)
}

func (b *bridge) echoTakesAfter(uuid string, started, seen bool) bool {
	h := b.handed[uuid]
	if h == nil || h.started || started {
		return true
	}
	writes, _ := writesLifecycle(b.claudeVersion)
	return !writes && !b.lifecycleSeen && !seen
}

func (b *bridge) resultEvidence(in resultInputs) {
	for _, uuid := range b.handedUUIDs() {
		h := b.handed[uuid]
		if h == nil {
			continue
		}
		named := slices.Contains(in.named, uuid)
		switch {
		case named && in.promptCheck && b.pendingStop != nil && slices.ContainsFunc(b.taking, func(d delivery) bool { return d.uuid == uuid }):
			b.leftQueue(cmp.Or(h.row, uuid), dropPromptCheck)
			if p := b.pendingStop; p.held {
				b.withdrawCancelled(p, uuid)
			} else {
				delete(b.handed, uuid)
			}
		case named && in.promptCheck && h.stop != nil:
			b.leftQueue(cmp.Or(h.row, uuid), dropPromptCheck)
			b.withdrawCancelled(h.stop, uuid)
		case named && in.promptCheck:
			b.leftQueue(cmp.Or(h.row, uuid), dropPromptCheck)
			b.decideNotTaken(uuid, droppedAtPromptCheck, "a prompt_check result names it")
		case named && len(in.named) == 1 && in.turns >= 1:
			b.decideTaken(uuid, JournalEvidenceResult)
		case named && len(in.named) == 1 && in.blocked:
			b.leftQueue(cmp.Or(h.row, uuid), dropBlockedByHook)
			b.decideNotTaken(uuid, droppedByHook, "a UserPromptSubmit hook blocked it at its turn's start")
		case named && len(in.named) == 1:
			b.log.Printf("a result names %s alone with no turn and no hook's block, which decides nothing of it", uuid)
		case named:
			b.log.Printf("a result names %s beside other inputs, which decides none of them", uuid)
		case in.listed && h.final && !h.undecided:
			b.undecide(uuid, "a result that did not name it followed its final state")
		case in.listed:
			h.foreign = true
			if h.stepEnded && !h.final {
				b.armFrame(uuid, h)
			}
		default:
			h.fieldless = true
		}
	}
}

func (b *bridge) handedUUIDs() []string {
	uuids := make([]string, 0, len(b.handed))
	for uuid := range b.handed {
		uuids = append(uuids, uuid)
	}
	slices.Sort(uuids)
	return uuids
}

func (b *bridge) stepEnded(d delivery) bool {
	h := b.handed[d.uuid]
	if h == nil || !b.lifecycleSeen {
		return false
	}
	if !h.stepEnded {
		h.stepEnded = true
		h.waiting = !h.final && (h.state == "" || h.state == "queued")
		b.armFrame(d.uuid, h)
	}
	return true
}

func (b *bridge) ruled(d delivery) bool {
	h := b.handed[d.uuid]
	return h != nil && h.stepEnded && b.lifecycleSeen
}

func (b *bridge) forget(ds []delivery) {
	for _, d := range ds {
		delete(b.handed, d.uuid)
	}
}

func (b *bridge) framesHold() bool {
	for _, h := range b.handed {
		if h.stepEnded && !h.final && !h.passed && (h.waiting || h.undecided) {
			return true
		}
	}
	return false
}

func (b *bridge) ownTurnStarts() {
	for _, h := range b.handed {
		if !h.stepEnded && !h.final && (h.state == "" || h.state == "queued") {
			h.behind = true
		}
	}
	b.paceQueued()
}

func (b *bridge) ownTurnEnds() {
	for _, h := range b.handed {
		if !h.stepEnded {
			h.behind = false
		}
	}
	b.paceQueued()
}

func (b *bridge) turnRuns() bool {
	if b.command != "" {
		return true
	}
	for _, h := range b.handed {
		if h.state == "started" && !h.final && !h.lapsed || h.behind && !h.stepEnded {
			return true
		}
	}
	return false
}

func (b *bridge) paceQueued() {
	running := b.turnRuns()
	for uuid, h := range b.handed {
		if h.state != "queued" || h.stepEnded || h.final {
			continue
		}
		switch {
		case running:
			h.bound = nil
		case h.bound == nil:
			b.armFrame(uuid, h)
		}
	}
}

type frameExpiry struct {
	uuid  string
	bound <-chan time.Time
}

func (b *bridge) armFrame(uuid string, h *handedFrame) {
	h.bound = b.cfg.clock().After(unreadBound)
	b.expireAt(uuid, h.bound)
}

func (b *bridge) expireAt(uuid string, bound <-chan time.Time) {
	expiries, stop := b.expiries, b.stop
	go func() {
		select {
		case <-bound:
		case <-stop:
			return
		}
		select {
		case expiries <- frameExpiry{uuid: uuid, bound: bound}:
		case <-stop:
		}
	}()
}

func (b *bridge) expireFrame(e frameExpiry) {
	h := b.handed[e.uuid]
	if h == nil || b.claudeExited {
		return
	}
	if h.pass != nil && h.pass == e.bound {
		b.passUndecided(e.uuid, h)
		return
	}
	if h.bound != e.bound || h.undecided {
		return
	}
	h.bound = nil
	switch {
	case h.final:
		b.undecide(e.uuid, "no result named it within "+unreadBound.String()+" of its final state")
	case h.state == "":
		b.undecide(e.uuid, "Claude Code reported no state of it within "+unreadBound.String())
		b.endUndecidedStep(e.uuid)
	case h.state == "started" && h.stepEnded:
		h.lapsed = true
		b.undecide(e.uuid, "its step ended with it started and no final state within "+unreadBound.String())
		b.paceQueued()
	case h.state == "queued" && !h.stepEnded:
		if !b.turnRuns() {
			b.undecide(e.uuid, "it stayed queued with no turn running for "+unreadBound.String())
		}
	case h.state == "queued" && (h.foreign || h.fieldless) && !b.nativeTurnRunning():
		b.undecide(e.uuid, "it stayed queued with no turn running for "+unreadBound.String())
	case h.state == "queued":
		b.armFrame(e.uuid, h)
	}
}

func (b *bridge) markUndecided(uuid string, h *handedFrame) {
	if !h.undecided && !h.passed {
		wait := unreadBound
		if !h.handedAt.IsZero() {
			wait = max(0, h.handedAt.Add(unreadBound).Sub(b.cfg.clock().Now()))
		}
		h.pass = b.cfg.clock().After(wait)
		b.expireAt(uuid, h.pass)
	}
	h.undecided, h.stepEnded, h.bound = true, true, nil
}

func (b *bridge) passUndecided(uuid string, h *handedFrame) {
	h.pass, h.passed = nil, true
	b.log.Printf("Envoy frame %s is undecided %v from its hand-over: later frames go past it, and it stays owned, never written to this Claude Code again", uuid, unreadBound)
	for _, d := range b.undecided {
		if d.uuid == uuid {
			b.tellUntold(d)
		}
	}
	b.reportAwaitingTake()
	if b.input.uuid == uuid && b.pendingStop == nil {
		b.finishStep(b.input.deferred, true, b.reads)
		return
	}
	b.startQueued()
}

func (b *bridge) tellUntold(d delivery) {
	if d.message == "" {
		return
	}
	if b.untold == nil {
		b.untold = make(map[string]struct{})
	}
	b.untold[d.uuid] = struct{}{}
	if d.receipts {
		b.recordUntold(d)
	}
}

var untoldReason = fmt.Sprintf("whether Claude Code took this Send was not known within %v of the bridge handing it over, so later deliveries went past it; it is not written again, and this answer proves no write", unreadBound)

func (b *bridge) answeredUntold(d delivery) bool {
	if _, told := b.untold[d.uuid]; !told || b.native == nil {
		return false
	}
	if _, taken := b.native[d.uuid]; taken || slices.ContainsFunc(b.undecided, func(u delivery) bool { return u.uuid == d.uuid }) {
		return false
	}
	b.log.Printf("Envoy delivery %s is not written: its person was told that whether Claude Code took it cannot be told, and Claude Code did not take it", d.id)
	if d.receipts {
		b.refusedLine(d, false)
		d.refuse(codeTranscriptUnread, untoldReason)
		return true
	}
	b.refuseHeld(d)
	return true
}

func (b *bridge) nativeTurnRunning() bool {
	if b.turn != "" {
		return true
	}
	for _, h := range b.handed {
		if h.state == "started" && !h.final && !h.lapsed {
			return true
		}
	}
	return false
}

func (b *bridge) takeEach(uuid string) []delivery {
	var found []delivery
	match := func(d delivery) bool {
		if d.uuid != uuid {
			return false
		}
		found = append(found, d)
		return true
	}
	b.taking = slices.DeleteFunc(b.taking, match)
	before := len(b.unechoed)
	kept := b.unechoed[:0]
	for i, d := range b.unechoed {
		if match(d) {
			if i < b.covered {
				b.covered--
			}
			continue
		}
		kept = append(kept, d)
	}
	clear(b.unechoed[len(kept):before])
	b.unechoed = kept
	b.oldestBoundKnown = false
	b.pending = slices.DeleteFunc(b.pending, match)
	b.undecided = slices.DeleteFunc(b.undecided, match)
	for _, p := range b.settling {
		p.taking = slices.DeleteFunc(p.taking, match)
	}
	return found
}

func (b *bridge) decideTaken(uuid, evidence string) {
	p := b.stopOf(uuid)
	found := b.takeEach(uuid)
	delete(b.handed, uuid)
	if b.native != nil {
		b.native[uuid] = struct{}{}
		b.indexFamily(uuid)
	}
	for _, d := range found {
		b.log.Printf("Envoy delivery %s is taken: its %s", d.id, evidence)
		b.answerTaken(d, evidence)
	}
	b.startQueued()
	b.resumeCancelled(p)
}

func (b *bridge) decideNotTaken(uuid, drop, why string) {
	p := b.stopOf(uuid)
	found := b.takeEach(uuid)
	delete(b.handed, uuid)
	b.countDrop(found, drop)
	for _, cards := range []bool{false, true} {
		for _, d := range found {
			if (d.card != "") != cards {
				continue
			}
			b.log.Printf("Envoy delivery %s is not taken: %s", d.id, why)
			b.answerNotTaken(d, drop)
		}
	}
	b.startQueued()
	b.resumeCancelled(p)
}

func (b *bridge) stopOf(uuid string) *turnStop {
	if h := b.handed[uuid]; h != nil {
		return h.stop
	}
	return nil
}

func (b *bridge) resumeCancelled(p *turnStop) {
	if p != nil {
		b.resumeStop(p)
	}
}

func (b *bridge) undecide(uuid, why string, taken ...delivery) {
	h := b.handed[uuid]
	if h == nil || h.undecided {
		return
	}
	b.markUndecided(uuid, h)
	h.readAtStepEnd = slices.ContainsFunc(b.taking, func(d delivery) bool { return d.uuid == uuid })
	for _, d := range append(taken, b.takeEach(uuid)...) {
		b.log.Printf("Envoy delivery %s is undecided: %s", d.id, why)
		b.holdUndecided(d)
	}
	b.readFromNow()
	b.rereadOwed()
	b.startQueued()
}

func (b *bridge) readFromNow() {
	if b.reading == nil {
		b.readNative()
	} else {
		b.readWanted = true
	}
}

func (b *bridge) readStepUndecided(reads uint64) {
	wanted := false
	for _, h := range b.handed {
		wanted = wanted || h.readAtStepEnd
		h.readAtStepEnd = false
	}
	if wanted && b.reads == reads {
		b.readFromNow()
	}
}

func (b *bridge) seekRow() {
	if b.input.seek {
		return
	}
	b.input.seek = true
	if b.seeking() && b.retryRead == nil {
		b.retryRead = b.cfg.clock().After(rereadDelay)
	}
}

func (b *bridge) modelRequested() {
	if b.input.uuid != "" && b.captureHolds.modelRequests() > b.input.models {
		b.seekRow()
	}
}

func (b *bridge) seeking() bool {
	uuid := b.input.uuid
	return b.input.seek && slices.ContainsFunc(b.taking, func(d delivery) bool { return d.uuid == uuid })
}

func (b *bridge) takeSought() {
	if !b.seeking() {
		return
	}
	uuid := b.input.uuid
	if _, row := b.native[uuid]; !row {
		return
	}
	b.input.rowTaken = b.taking[slices.IndexFunc(b.taking, func(d delivery) bool { return d.uuid == uuid })]
	b.log.Printf("Envoy frame %s is in the native transcript while its step is open, so Claude Code took it", uuid)
	b.decideTaken(uuid, JournalEvidenceRow)
}

func (b *bridge) awaitsEcho(a JournalAttempt) bool {
	if s := b.attempts[a]; s != nil && s.unsynced {
		return false
	}
	_, proving := b.provingTakes[a]
	return proving || a.UUID != "" && b.input.rowTaken.uuid == a.UUID
}

func (b *bridge) clearStep() {
	rowTaken := b.input.rowTaken
	b.clear()
	if rowTaken.uuid != "" {
		b.publishReceipts()
	}
}

func (b *bridge) provesRowTake(d delivery, evidence string) {
	if !d.receipts || d.message == "" {
		return
	}
	a := JournalAttempt{ID: d.id, UUID: d.uuid}
	if synced, _, _ := b.rows.rowSync(b.rowOf(a)); synced {
		return
	}
	if b.provingTakes == nil {
		b.provingTakes = make(map[JournalAttempt]struct{})
	}
	b.provingTakes[a] = struct{}{}
	b.record(&journalOp{records: b.takeRecords(d, evidence), durable: func() { delete(b.provingTakes, a) }, unwritable: keepTrying})
}

func (b *bridge) takeRecords(d delivery, evidence string) []JournalRecord {
	a := JournalAttempt{ID: d.id, UUID: d.uuid}
	records := []JournalRecord{{Kind: JournalTake, ID: d.id, UUID: d.uuid, Evidence: evidence, RowFound: evidence == JournalEvidenceRow, Row: b.takeRows[a]}}
	if s := b.attempts[a]; s != nil && s.unsynced && evidence != JournalEvidenceRow {
		records = append(records, JournalRecord{Kind: JournalLateTake, ID: d.id, UUID: d.uuid})
	}
	return records
}

func (b *bridge) holdUndecided(d delivery) {
	if message, ok := legacySend(d); ok {
		d.message = message
	}
	answer := d
	answered := false
	undecided := func() {
		if answered || !answer.receipts {
			return
		}
		answered = true
		answer.refuse(codeUndecided, "whether Claude Code took this delivery is not known yet; it is not written again, and this answer claims no take, no refusal and no write")
	}
	switch {
	case d.receipts:
		d.answer = nil
	case d.card != "":
		b.refuseHeld(d)
		return
	case d.derived && d.message != "" && d.answer != nil:
		b.refuseHeld(d)
		d.answer, d.owned = nil, true
	}
	b.hold(d, HeldUndecidedInput)
	b.undecided = append(b.undecided, d)
	if d.uuid == "" {
		undecided()
		return
	}
	b.record(&journalOp{records: []JournalRecord{markRecord(JournalUndecided, d)}, durable: undecided,
		unwritable: func(err error) bool {
			b.log.Printf("the undecided mark of Envoy delivery %s waits for the journal: %v", d.id, err)
			undecided()
			return true
		}})
}

func (b *bridge) answerNotTaken(d delivery, drop string) {
	b.notTaken(d)
	switch {
	case b.goesAgain(d, drop):
		b.offerAgain(d)
		return
	case d.card != "" && slices.ContainsFunc(b.queue, func(q delivery) bool { return q.id == d.id && q.uuid == d.uuid }):
		b.pending = append(b.pending, d)
		return
	}
	b.retireHeld(d)
	if d.answer != nil || d.uuid == "" {
		b.refusedLine(d, false)
		b.recordNotTaken(d, nil, func() { d.respondNotTaken(drop) })
		return
	}
	if !d.receipts {
		b.recordNotTaken(d, nil, func() {})
		return
	}
	s := b.attemptOf(d)
	s.refused++
	b.recordNotTaken(d, []JournalRecord{{Kind: JournalRefused, ID: d.id, UUID: d.uuid, Count: s.refused, Drop: drop}}, func() {})
}

func (b *bridge) recordNotTaken(d delivery, records []JournalRecord, answer func()) {
	if b.handoverJournaled(d) {
		records = append(records, JournalRecord{Kind: JournalDecided, ID: d.id, UUID: d.uuid, Outcome: JournalOutcomeNotTaken})
	}
	if len(records) == 0 {
		answer()
		return
	}
	b.record(&journalOp{records: records, durable: answer, unwritable: keepTrying})
}

func (b *bridge) handoverJournaled(d delivery) bool {
	if d.uuid == "" {
		return false
	}
	a := JournalAttempt{ID: d.id, UUID: d.uuid}
	_, offered := b.offered[d.uuid]
	_, filed := b.filed[a]
	s := b.attempts[a]
	return offered || filed || s != nil && s.handover != nil
}

func (b *bridge) goesAgain(d delivery, drop string) bool {
	_, untold := b.untold[d.uuid]
	switch {
	case d.receipts || untold || b.givenUp(d):
		return false
	case d.answer == nil:
		return d.owned
	}
	return drop != "" && d.derived && d.message != ""
}

func (b *bridge) attemptOf(d delivery) *attemptState {
	a := JournalAttempt{ID: d.id, UUID: d.uuid}
	if b.attempts == nil {
		b.attempts = make(map[JournalAttempt]*attemptState)
	}
	s := b.attempts[a]
	if s == nil {
		s = &attemptState{}
		b.attempts[a] = s
	}
	return s
}

func (b *bridge) offerAgain(d delivery) {
	if slices.ContainsFunc(b.queue, func(q delivery) bool { return q.uuid == d.uuid }) {
		if d.answer != nil {
			b.pending = append(b.pending, d)
		}
		return
	}
	if d.answer != nil {
		b.log.Printf("Envoy delivery %s is not taken: the bridge hands it over once more, and its line waits for that offer's evidence", d.id)
	} else {
		b.log.Printf("Envoy delivery %s, whose line the bridge answered already, is not taken: the bridge hands it over once more", d.id)
	}
	d.seq, d.readBound = b.arrivals, nil
	b.arrivals++
	b.queue = append(b.queue, d)
}

func (b *bridge) answerTaken(d delivery, evidence string) {
	if d.uuid == "" {
		d.respond(nil)
		return
	}
	a := JournalAttempt{ID: d.id, UUID: d.uuid}
	deferred, pinned := false, syncAnswered(d)
	answering := pinned
	if pinned {
		b.rows.pin(d.uuid)
		if b.answering == nil {
			b.answering = make(map[JournalAttempt]int)
		}
		b.answering[a]++
	}
	unpin := func() {
		if pinned {
			b.rows.unpin(d.uuid)
		}
		if answering {
			if b.answering[a]--; b.answering[a] == 0 {
				delete(b.answering, a)
			}
		}
	}
	op := &journalOp{records: b.takeRecords(d, evidence)}
	op.durable = func() {
		others := b.answering[a]
		if answering {
			others--
		}
		b.unhold(d, deferred, others > 0)
		if deferred {
			b.record(&journalOp{records: []JournalRecord{markRecord(JournalOwed, d)}, durable: unpin, unwritable: keepTrying})
			return
		}
		b.answerSynced(d)
		unpin()
	}
	op.unwritable = func(err error) bool {
		b.log.Printf("the take of Envoy delivery %s waits for the journal: %v", d.id, err)
		if d.receipts && d.answer != nil {
			d.refuse(codeTakeUnrecorded, recordUnrecorded("this delivery's take", err)+"; a settled line follows once it can")
			d.answer, deferred = nil, true
			if !pinned {
				pinned = true
				b.rows.pin(d.uuid)
			}
		}
		b.hold(d, HeldRecordUnsaved)
		return true
	}
	b.record(op)
}
