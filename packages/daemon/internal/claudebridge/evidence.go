package claudebridge

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

// The evidence rule for a frame the bridge wrote with a native UUID. Its bound starts at its
// hand-over whether or not this Claude Code has reported a command_lifecycle state of any input
// (lifecycleSeen). Until it has, a frame whose step ends without its echo before that bound waits
// for the read of the transcript after the step instead (answerUnechoed), within the bound that
// step's end starts (boundReads): that read takes it where it finds its row, answers it not taken
// where Claude Code dropped it for good (gone), and leaves it undecided otherwise; a frame the bound
// left undecided first is this rule's.
//
// A frame is taken by its echo, its own row in the transcript, or a result that names it alone
// with num_turns of 1 or more; where Claude Code writes lifecycle rows, as its version says or as it
// has shown (lifecycleSeen), only an echo that follows a started state of the frame since its
// hand-over takes it (echoTakes). Its row takes it whenever a read finds it: after its step, and
// while its step is open once Claude Code is known to have started it (seekRow). It is not taken
// where a result names it with num_turns 0 and a prompt_check error. Nothing else decides it: a
// read that succeeds and finds no row may have passed a write still to come, and a result that
// names other inputs, several inputs or none may be another turn's (Claude Code runs a background
// task's turn of its own while a frame waits in its queue). It is undecided once the bridge holds a
// final state of it and a later result that lists other inputs, in either order; or unreadBound
// after the newest of its hand-over, its final state and such a result, where it then has a final
// state, has no state at all, or is still queued with no turn running. While its step is open, only
// a frame with no state at all, or one waiting queued-only, has a bound: a frame reported started
// is a running turn, which has none, and a queued frame's bound starts when its queued-only wait
// starts, at its queued state or at the end of a turn Claude Code runs ahead of it, and stops while
// such a turn runs (paceQueued).
// An undecided frame is owned: a marked line is answered codeUndecided, an unmarked line's request
// stays pending, it is never written to this Claude Code again, and later evidence decides it: the
// read its undecided mark starts looks for its row, and so does the read at its step's end where
// that step was still open (readStepUndecided); after them, reads on the bridge's clock look for
// it, backing off from 1 s to 30 s, until evidence decides it (rereadOwed).
// While one frame of an ended step is still in Claude Code's queue, or an undecided one has no
// final state, no later frame is written: Claude Code would put it into the same model request.
// An undecided frame holds them so until unreadBound from its hand-over, or from an offer of it
// the bridge held (awaitRead), at most (passUndecided): one Claude Code may never decide would
// otherwise hold every later frame of the session until the next start, past any Stop. Later
// frames then go past it; it stays owned, is never written to this Claude Code again, and a
// person's Send of it is told that whether it arrived cannot be told (tellUntold).

const (
	// codeUndecided answers a marked line whose frame Claude Code neither took nor refused by
	// any evidence the bridge holds: it claims no take, no refusal and no write.
	codeUndecided = "undecided"
	// codeTakeUnrecorded answers a marked line whose take the bridge holds evidence of but could
	// not record yet; a settled line follows once the record is durable.
	codeTakeUnrecorded = "take_unrecorded"
	// codeFrameUnrecorded answers a marked agent's line whose frame the bridge could not record
	// before its hand-over: the bridge keeps it and writes it once a record is durable.
	codeFrameUnrecorded = "frame_unrecorded"
)

// handedFrame is what Claude Code's stdout has said of one frame the bridge wrote with a native
// UUID, from its hand-over until evidence decides it.
type handedFrame struct {
	state string
	final bool
	// started is a started state of it since its hand-over, which a Claude Code that writes
	// lifecycle rows reports before the echo of each line it runs (echoTakes).
	started bool
	// stepEnded is its step having ended (result) without evidence of it; waiting is that it was
	// then still in Claude Code's queue, unstarted, so Claude Code would run it after later input.
	stepEnded, waiting bool
	// foreign is a result read after its hand-over that listed other inputs and not it, and
	// fieldless one that listed none.
	foreign, fieldless bool
	// behind is a turn of Claude Code's own having begun while it was unstarted in its open step
	// (ownTurnStarts), which that turn's result ends (ownTurnEnds), as the end of the step does.
	behind    bool
	undecided bool
	// lapsed is a started frame whose step ended and that got no final state within unreadBound
	// (expireFrame): it runs no turn as far as the bridge can tell, so it no longer holds later
	// frames as a running turn does (turnRuns, nativeTurnRunning).
	lapsed bool
	// pass is the bound, unreadBound from the bridge handing it over (handedAt), after which it
	// holds later frames no more (passUndecided), and passed that this bound has passed. handedAt
	// is when the bridge last handed it over or held a new offer of it (handOver, awaitRead).
	pass     <-chan time.Time
	passed   bool
	handedAt time.Time
	// readAtStepEnd is its having been undecided while its step was still open: Claude Code may
	// write its row by that step's end, so the step's end reads the transcript for it
	// (readStepUndecided).
	readAtStepEnd bool
	bound         <-chan time.Time
	// stop is the stop that cancelled it before Claude Code started it (pressStop), until Claude
	// Code drops it unrun, which withdraws it, starts it or reports another final state; cancel is
	// the request id of that stop's cancel of it while Claude Code has not answered, which the stop
	// waits for (awaitsTarget).
	stop   *turnStop
	cancel string
	// row is the row id of the bridge's own it went to Claude Code under, where not its own UUID
	// (delivery.row), which a cancel of it names (writeCancel); mark is its line's rehand_uuid mark,
	// which a Send Claude Code drops at a stop's cancel keeps (lateDropped).
	row  string
	mark bool
}

// resultInputs is what a result line says of the inputs of its turn: listed is whether it carries
// user_message_uuids at all.
type resultInputs struct {
	listed      bool
	named       []string
	turns       int
	promptCheck bool
	// blocked is whether the result is a success that a UserPromptSubmit hook's block notice of
	// a prompt not kept came before in its turn (hookBlocked): with no turn, that turn's input
	// never ran and never runs (dropBlockedByHook).
	blocked bool
}

func readResultInputs(uuids *[]string, turns int, errors []string) resultInputs {
	in := resultInputs{listed: uuids != nil, turns: turns}
	if uuids != nil {
		in.named = *uuids
	}
	in.promptCheck = turns == 0 && slices.ContainsFunc(errors, func(e string) bool { return strings.HasPrefix(e, "prompt_check") })
	return in
}

// droppedAtCheck is whether a result of these inputs shows Claude Code dropping uuid, its step's
// frame, unrun at the prompt check: user_message_uuids names it alone, num_turns is 0 and errors
// holds the prompt_check error, as Claude Code 2.1.310 writes the result of a turn a Stop cut in its
// prompt check. Claude Code never runs such a line again (lastingDrops), so the stop of that step
// settles the frame on this result alone, with no read of the transcript (readFrom).
func (in resultInputs) droppedAtCheck(uuid string) bool {
	return in.promptCheck && len(in.named) == 1 && in.named[0] == uuid
}

// handOver starts the evidence of d's frame, which the bridge has just written, and its bound,
// whether or not this Claude Code has reported a lifecycle state of any input: a frame Claude Code
// reports nothing of is undecided at that bound unless evidence decides it first (expireFrame).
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

// frameLifecycle reads a command_lifecycle state of a frame the bridge wrote. A cancelled state
// before any started one is Claude Code's drop of the line from its queue, unrun (leftQueue). Any
// other state of a frame a stop cancelled leaves it that stop's until a decision: Claude Code
// answers the cancel false for a line it has taken off its queue for a turn and writes the frame's
// started state, and where the stop's interrupt cuts that turn at its prompt check, the turn's
// result is the stop's drop (resultEvidence), which Claude Code follows with the frame's cancelled
// state; that state, were it to come first, would decide nothing either. The link outlives the
// stop's answer: a drop that comes later, such as a prompt_check result after another stop's
// interrupt, withdraws the frame late under the stop that cancelled it, with that stop's words
// (withdrawCancelled), so the frame neither runs twice nor reads not taken, and a later stop sends
// it no cancel of its own (pressStop).
func (b *bridge) frameLifecycle(uuid, state string) {
	if !b.frameRow(uuid, state) {
		return
	}
	h := b.handed[uuid]
	b.lifecycleSeen = true
	if droppedUnrun(state, h.started) {
		b.leftQueue(cmp.Or(h.row, uuid), dropCancelledState)
		if p := h.stop; p != nil {
			// Claude Code drops a frame it never started with this state at a stop's cancel, or,
			// where that cancel came before it queued the line and was answered false, at the
			// line's dispatch, which the cancel's pending mark stops: positive evidence that the
			// frame never ran.
			b.withdrawCancelled(p, uuid)
			return
		}
	}
	if !h.stepEnded && h.state != state {
		// While its step is open, a new state ends the bound it had: a queued state starts its
		// queued-only wait anew (paceQueued), a started frame is a running turn, which has no
		// bound, and a frame with a final state waits for its step's result.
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

// frameRow is whether a lifecycle row of uuid in state reports a state of a frame the bridge wrote
// and still holds, the rows frameLifecycle reads.
func (b *bridge) frameRow(uuid, state string) bool {
	return b.handed[uuid] != nil && state != ""
}

// droppedUnrun is whether a lifecycle row in state of a frame the bridge wrote, started where a row
// showed it started, is Claude Code's drop of the frame from its queue unrun, as frameLifecycle and
// the held read (heldRead) read it.
func droppedUnrun(state string, started bool) bool {
	return state == "cancelled" && !started
}

// echoTakes is whether Claude Code's echo of uuid takes the frame the bridge wrote under it.
// Claude Code 2.1.310 and 2.1.311 skip a user line whose UUID they already read in the process and
// answer it with its echo alone, writing no lifecycle row and running no turn of it, while each line
// they run is started before its echo. So where Claude Code writes lifecycle rows, an echo of a
// frame with no started state since its hand-over takes nothing: the frame is left to the rest of
// its evidence, and its bound leaves it undecided where none comes (expireFrame). Claude Code writes
// them where its version says so (writesLifecycle), and where it has reported a lifecycle state of
// an input (lifecycleSeen), whatever the version probe found: only a Claude Code that does neither
// takes a frame by its echo alone.
func (b *bridge) echoTakes(uuid string) bool {
	return b.echoTakesAfter(uuid, false, false)
}

// echoTakesAfter is echoTakes once Claude Code's lines not acted on yet have been: started, a
// started row of uuid among them, and seen, a row of any frame the bridge wrote among them
// (heldRead).
func (b *bridge) echoTakesAfter(uuid string, started, seen bool) bool {
	h := b.handed[uuid]
	if h == nil || h.started || started {
		return true
	}
	writes, _ := writesLifecycle(b.claudeVersion)
	return !writes && !b.lifecycleSeen && !seen
}

// resultEvidence reads what a result says of each frame the bridge holds undecided.
func (b *bridge) resultEvidence(in resultInputs) {
	for _, uuid := range b.handedUUIDs() {
		h := b.handed[uuid]
		if h == nil {
			// A stop this result settled already withdrew it (withdrawLine).
			continue
		}
		named := slices.Contains(in.named, uuid)
		switch {
		case named && in.promptCheck && b.pendingStop != nil && slices.ContainsFunc(b.taking, func(d delivery) bool { return d.uuid == uuid }):
			// Not taken, and its step's Stop settles it (settleStop): a person's Send is withdrawn,
			// once that withdrawal is durable where the journal could hand it over later. A Stop
			// settled from this result while it was held (heldEnd) is settled no more, so the frame
			// is that Stop's drop, withdrawn late.
			b.leftQueue(cmp.Or(h.row, uuid), dropPromptCheck)
			if p := b.pendingStop; p.held {
				b.withdrawCancelled(p, uuid)
			} else {
				delete(b.handed, uuid)
			}
		case named && in.promptCheck && h.stop != nil:
			// The interrupt of the stop that cancelled it cut its turn at the prompt check, after
			// Claude Code answered that cancel false, having taken it off its queue for that turn:
			// the stop's drop, whatever states of it came, its started state and a cancelled state
			// before this result among them (frameLifecycle). Answered not taken, its person would
			// be told to send again a Send they stopped.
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

// handedUUIDs is the frames the bridge holds evidence of, in a fixed order.
func (b *bridge) handedUUIDs() []string {
	uuids := make([]string, 0, len(b.handed))
	for uuid := range b.handed {
		uuids = append(uuids, uuid)
	}
	slices.Sort(uuids)
	return uuids
}

// stepEnded takes d, whose step ended without evidence of it, under the evidence rule where this
// Claude Code reports lifecycle states (lifecycleSeen), and answers whether it did: its bound
// starts now, and it holds later frames back where Claude Code still had it queued, unstarted.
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

// ruled is whether the evidence rule decides d, whose step ended (stepEnded).
func (b *bridge) ruled(d delivery) bool {
	h := b.handed[d.uuid]
	return h != nil && h.stepEnded && b.lifecycleSeen
}

// forget drops the evidence of the frames of ds, which another rule has answered.
func (b *bridge) forget(ds []delivery) {
	for _, d := range ds {
		delete(b.handed, d.uuid)
	}
}

// framesHold is whether a frame Claude Code may still hold in its queue keeps every later frame
// from being written: one whose step ended while it waited there unstarted, until its final state
// or evidence, and one undecided with no final state, until its pass bound (passUndecided). A
// Claude Code that reports no lifecycle state gives no final state, so its undecided frame holds
// them until evidence decides it or that bound passes.
func (b *bridge) framesHold() bool {
	for _, h := range b.handed {
		if h.stepEnded && !h.final && !h.passed && (h.waiting || h.undecided) {
			return true
		}
	}
	return false
}

// ownTurnStarts reads an init of Claude Code's while a frame of the open step is still unstarted:
// Claude Code writes a frame's started state before its step's init, so this is a turn of its own,
// run ahead of that frame.
func (b *bridge) ownTurnStarts() {
	for _, h := range b.handed {
		if !h.stepEnded && !h.final && (h.state == "" || h.state == "queued") {
			h.behind = true
		}
	}
	b.paceQueued()
}

// ownTurnEnds reads the result of a turn Claude Code ran ahead of the open step's frames, which
// does not end that step (anotherTurnsResult): no turn of its own runs ahead of them any more, so
// the queued-only wait of each starts its bound (paceQueued).
func (b *bridge) ownTurnEnds() {
	for _, h := range b.handed {
		if !h.stepEnded {
			h.behind = false
		}
	}
	b.paceQueued()
}

// turnRuns is whether Claude Code runs a turn ahead of a frame waiting queued-only in its open
// step: a frame reported started with no final state that has not lapsed, a slash command's block,
// which is agent work however long it runs (commandLifecycle), or a turn of its own
// (ownTurnStarts). The bridge's own turn of a step whose frame Claude Code never started is no such
// turn.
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

// paceQueued stops the bound of each frame waiting queued-only in its open step while a turn runs
// (turnRuns), and otherwise starts it where it has none: the bound starts when that wait starts.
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

// frameExpiry is the end of one bound of a frame (armFrame, markUndecided): the loop acts on it
// only while it is still the frame's newest of its kind.
type frameExpiry struct {
	uuid  string
	bound <-chan time.Time
}

// armFrame starts the frame's bound anew.
func (b *bridge) armFrame(uuid string, h *handedFrame) {
	h.bound = b.cfg.clock().After(unreadBound)
	b.expireAt(uuid, h.bound)
}

// expireAt has the end of bound, a bound of uuid's frame, reach the loop (expireFrame). Each
// frame's bound starts at a time of its own, so its end reaches the loop as an input of its own
// rather than as one channel among several the loop could wait on in the wrong order.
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

// expireFrame applies a frame's bound: it is undecided where it has a final state or no state at
// all, or is still queued with no turn running, after a result or, its step open, with no turn of
// Claude Code's ahead of it (turnRuns); a started frame waits for its final state while its step
// is open, and once its step has ended is undecided and lapsed, holding later frames no more as a
// running turn; a queued one behind a running turn waits another bound, or, its step open, for
// that turn's end (paceQueued). The end of an undecided frame's pass bound lets later frames go
// past it (passUndecided).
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
		// A Claude Code that runs a frame writes its final state with the result that ends its step;
		// one missing past the bound shows no turn the bridge can wait on, and the transcript's read
		// undecide starts may still decide the frame (transcriptEvidence).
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

// markUndecided marks h, uuid's frame, undecided, its step ended, and starts its pass bound where
// none ran since it became undecided: it holds later frames until unreadBound from its hand-over at
// most, at once where that time has passed, so a later frame goes past it at its evidence bound
// however long it took to become undecided (passUndecided).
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

// passUndecided lets later frames go past uuid's frame, undecided unreadBound from its hand-over:
// a frame Claude Code may never decide would otherwise hold every later frame of the session,
// whatever a Stop withdraws, until the next start. No bound hands the frame over again: it stays
// owned and undecided, is never written to this Claude Code again, and its evidence still decides
// it; at the next start, a model response its capture recorded after its hand-over bars its replay
// (replayBar). Each person's Send of it is told that whether it arrived cannot be told
// (tellUntold), and each Send that waited behind it now waits in the bridge's own queue
// (reportAwaitingTake). Where its own step is still open, as for a frame Claude Code reported no
// state of, that step ends here, as at its final row, since no result of it may come; a stop
// pending on that step ends it itself.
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

// tellUntold tells the person of d, where d is a line of a person's Send whose frame went past
// its pass bound undecided (passUndecided), that whether Claude Code took it cannot be told, and
// keeps that told for the bridge's life (untold), so neither a later drop of it nor a later line
// of it hands it over again (goesAgain, answeredUntold): its person may have sent it again. A
// marked line, which its client holds on its undecided answer, gets a transcript_unread receipts
// line, with which its client posts the cannot-tell reply (recordUntold). claude-envoy 7.3.0 to
// 10.0.6 post no such reply: their Send keeps the undecided input's held line, which says the
// same. An agent's message or a notice has no card to tell, and stays owed.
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

// untoldReason is the error of the transcript_unread answers of a Send told that whether it
// arrived cannot be told (tellUntold).
var untoldReason = fmt.Sprintf("whether Claude Code took this Send was not known within %v of the bridge handing it over, so later deliveries went past it; it is not written again, and this answer proves no write", unreadBound)

// answeredUntold answers d, a later line of a person's Send told that whether it arrived cannot
// be told (untold), where no frame of it waits undecided and Claude Code took none: evidence
// decided Claude Code did not take it, and it is never written again, since its person may have
// sent it again. A marked line is answered codeTranscriptUnread, as the receipts line of its frame
// was, and a line of claude-envoy 7.3.0 to 10.0.6 is refused plainly, as each of its lines was
// while its frame was undecided (refuseHeld).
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

// nativeTurnRunning is whether Claude Code runs a turn: the bridge's own or one it started, or a
// frame reported started with no final state that has not lapsed.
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

// takeEach takes out of every list that holds deliveries of a handed frame those of uuid.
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

// decideTaken answers taken every delivery of uuid the bridge holds, on evidence.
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

// decideNotTaken answers not taken every delivery of uuid the bridge holds, on evidence that
// Claude Code refused it: why, and drop, the lasting drop that evidence shows (InboxAnswer.Drop).
// The drop counts once toward the give-up of a Send of claude-envoy 7.3.0 to 10.0.6 whose frame
// it is (countDrop), however many of its lines wait on that frame. A card answered as the frame's
// attempt (answeredAsCard) is answered after the frame's own lines, since it waits for the offer
// that the answer of the frame's line may queue (answerNotTaken).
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

// stopOf is the stop that cancelled the frame uuid (pressStop), nil where none did or the bridge
// holds no evidence of the frame.
func (b *bridge) stopOf(uuid string) *turnStop {
	if h := b.handed[uuid]; h != nil {
		return h.stop
	}
	return nil
}

// resumeCancelled settles p, the stop that cancelled a frame evidence has just decided, where it
// waited in settling only on that frame's own evidence (awaitsEvidence).
func (b *bridge) resumeCancelled(p *turnStop) {
	if p != nil {
		b.resumeStop(p)
	}
}

// undecide answers every delivery of uuid the bridge holds undecided, and each of taken, the
// deliveries of uuid its caller took out of the bridge's lists already: owned, never written to
// this Claude Code again, and decided by later evidence.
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
	// The transcript may record what decides it: its row, or a hook's drop of it
	// (transcriptEvidence). It is read again on the clock while the frame stays undecided, since the
	// read from now may fail in a session that reads the transcript for nothing else.
	b.readFromNow()
	b.rereadOwed()
	b.startQueued()
}

// readFromNow has the transcript read by a read that starts from now: one it starts where none is
// under way, and otherwise the next one (readWanted), since the one under way may have passed a row
// Claude Code wrote after it started.
func (b *bridge) readFromNow() {
	if b.reading == nil {
		b.readNative()
	} else {
		b.readWanted = true
	}
}

// readStepUndecided has the transcript read from a step's end where a frame was undecided while
// that step was open (readAtStepEnd), since the read its undecided mark started may have come
// before Claude Code wrote its row. reads is the count of reads when the step's result came: a
// read started since then already starts after the step's end.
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

// seekRow has the transcript read for the row of the open step's frame once Claude Code is known to
// have started it: by its started state (commandLifecycle), or by the capture's first model request
// since its hand-over (modelRequested), which the capture sees on every version, lifecycle rows or
// none. Claude Code 2.1.310 and 2.1.311 write that row within tens of milliseconds after the model
// request, as they take the frame from their queue, but echo the frame only with the answer's first
// assistant line, once its first content block has ended: a model answer that stalls would
// otherwise hold back, for as long as it stalls, a take the row already proves. The transcript is
// read rereadDelay from now, and again rereadDelay after each read that ends with the frame still
// waiting (seeking): until its row, its echo or its step's end. The first read waits that gap too,
// since the started state and the request come before the row: a read at once would find nothing
// a read a gap later does not. A read any other wait starts takes the frame too where it finds the
// row (takeSought). So a row written within rereadDelay of the trigger is found by a read that
// starts at most rereadDelay after the trigger, and a later row by one that starts at most
// rereadDelay after it was written, or after the end of a read then under way. No bound comes of
// this, and nothing but the frame's own row decides it here.
func (b *bridge) seekRow() {
	if b.input.seek {
		return
	}
	b.input.seek = true
	if b.seeking() && b.retryRead == nil {
		b.retryRead = b.cfg.clock().After(rereadDelay)
	}
}

// modelRequested reads the capture's count of model requests: the first since the open step's
// frame was handed over starts the read for its row (seekRow). It may be another turn's request,
// a session title's or a tool's: the read decides on the frame's own row alone.
func (b *bridge) modelRequested() {
	if b.input.uuid != "" && b.captureHolds.modelRequests() > b.input.models {
		b.seekRow()
	}
}

// seeking is whether the open step's frame, known started (seekRow), waits for a read to find its
// row: neither its echo nor any other evidence has taken it out of taking, so it is not decided or
// undecided, and its step has not ended.
func (b *bridge) seeking() bool {
	uuid := b.input.uuid
	return b.input.seek && slices.ContainsFunc(b.taking, func(d delivery) bool { return d.uuid == uuid })
}

// takeSought takes the open step's frame that waits for its row (seeking) where the reads of the
// transcript have found that row or a fold of it, by its UUID alone, as a read after its step would
// (transcriptEvidence): its take is durable before any answer, and a person's Send whose client
// takes receipts is answered taken only once a sync covers that row (answerTaken). Its echo, or a
// result naming it alone, which still comes, then decides nothing more, though it proves the take
// apart from the row (echoed, provesRowTake): where no sync can cover the row, the take waits
// until that evidence's take record is durable, or until the step ends with none (awaitsEcho).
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

// awaitsEcho is whether the take of a rests on its row alone while evidence apart from that row
// may still prove it: its step is open (takeSought), so its echo, or a result naming it alone, may
// still come, or one has come whose take record is not durable yet (provesRowTake, provingTakes).
// Claude Code echoes the frame only once the model answer's first content block has ended, often
// more than a second after it wrote the row, and a transcript_unread answer, or line, goes out once
// on its connection, with the report the journal holds then (takenOf). So a row of such a take that
// no sync can cover any more waits as one a sync can still cover does (answerSynced,
// publishReceipts), until the take record of that echo or result is durable, or until the step
// ends with neither (clearStep). A take recorded unsynced already (recordUnsynced), as at its
// bound (expireSyncWait), waits for nothing: its attempt's one transcript_unread line is recorded,
// so a later line of it held for that line would wait for one that is owed or sent already, and
// evidence that comes later is told on a taken line of its own (takeRecords).
func (b *bridge) awaitsEcho(a JournalAttempt) bool {
	if s := b.attempts[a]; s != nil && s.unsynced {
		return false
	}
	_, proving := b.provingTakes[a]
	return proving || a.UUID != "" && b.input.rowTaken.uuid == a.UUID
}

// clearStep clears the open step (nativeStep) at its end. A take its row alone proved (takeSought)
// whose echo has not come waits for it no more (awaitsEcho): where no sync can cover its row, its
// transcript_unread line follows now (publishReceipts), with no report of the take. One whose echo
// came waits on for that echo's take record (provesRowTake).
func (b *bridge) clearStep() {
	rowTaken := b.input.rowTaken
	b.clear()
	if rowTaken.uuid != "" {
		b.publishReceipts()
	}
}

// provesRowTake journals evidence, the echo of d or a result naming d alone, which came after its
// row took d (takeSought), as a take record of its own: where no sync can cover that row, the echo
// or result still proves the take. d's take waits for that evidence until its record is durable
// (awaitsEcho, provingTakes): the take record of d's row, ahead of this one in the journal, can be
// durable first, and the report of the take rests on this one (takenOf). So d's transcript_unread
// answer or line carries that report, at this start and after a restart, unless the take was
// recorded unsynced before, as at its bound (expireSyncWait): such a take waits for no evidence
// (awaitsEcho), so its line, and any later answer of its attempt, carries the report only where
// this record is durable before it goes out, and the late take record beside this one owes its
// client a taken line that carries the report all the same (takeRecords). Only the client of a
// person's Send that takes receipts reads that report. Once a sync covers the row nothing reads the
// evidence, and a take record after the ack of the take's settled line would owe that line again
// (receiptsOwed).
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

// takeRecords is the take record of d on evidence (JournalTake), naming the row its take rests on
// where that is not its own (takeRows), and, where evidence other than that row proves the take of
// an attempt recorded unsynced already (recordUnsynced, recordUntold), the late take record that
// owes its client a taken line (JournalLateTake): the attempt's transcript_unread answer or line
// goes out once on its connection, with the report the journal holds then, so one that went out
// before this take carries no report of it.
func (b *bridge) takeRecords(d delivery, evidence string) []JournalRecord {
	a := JournalAttempt{ID: d.id, UUID: d.uuid}
	records := []JournalRecord{{Kind: JournalTake, ID: d.id, UUID: d.uuid, Evidence: evidence, RowFound: evidence == JournalEvidenceRow, Row: b.takeRows[a]}}
	if s := b.attempts[a]; s != nil && s.unsynced && evidence != JournalEvidenceRow {
		records = append(records, JournalRecord{Kind: JournalLateTake, ID: d.id, UUID: d.uuid})
	}
	return records
}

// holdUndecided keeps d, a delivery of an undecided frame, owned, records its undecided mark, and
// reports it held as the undecided input itself (hold; a card's delivery excepted, whose frame's
// own line holds it): a marked line is answered so, once the mark is durable or the journal fails
// it. A line of a person's Send from claude-envoy 7.3.0 to 10.0.6, which names no UUID of its own
// and reads no receipts codes, is refused plainly at once (refuseHeld), never left pending,
// since that client writes none of its later deliveries while one waits: it stays owned, and later
// evidence takes it, or hands it over once more where it decides Claude Code did not take it
// (offerAgain). So is that client's card of a Send, held as a line of the message its envelope
// names (legacySend), so its hold reaches Dispatch under that message. Any other unmarked line's
// request stays pending, owed the answer later evidence gives. The mark is durable before any late
// settled or refused line of it (Journal.Receipts).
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
		// A card waiting on the frame (answeredAsCard) waits no more: the frame's own line keeps
		// its obligation.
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

// answerNotTaken answers d not taken: a pending request with errNotTaken, and a marked delivery
// whose answer was given already with a refused line, the attempt's next refusal, once it is
// durable (Journal.Receipts); each names drop, the lasting drop Claude Code showed of its line,
// where it showed one. Either answer follows the not-taken decision of d's attempt
// (recordNotTaken). The bridge hands d over once more itself instead where it goes again
// (goesAgain), and a card answered as d's attempt (answeredAsCard) then waits for that offer as
// the line does. Such a frame keeps its hold, which Dispatch was told of before the drop, so the
// take of the new offer clears it (unhold). Every other answer retires d's local held count, and
// Dispatch clears the attempt only when it records the outcome. Output after its frame is not its
// own.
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

// recordNotTaken records, after records, that Claude Code did not take the frame of d's attempt,
// where the journal may hold that frame's handover (handoverJournaled), and runs answer once those
// records are durable, trying them again while the journal cannot record. Without that record a
// restart would judge the handover as one Claude Code may have taken: it would leave the frame
// undecided, so that its next offer is never written, or hand it over itself while its client
// sends that offer, which runs it twice. Where the journal holds no such handover, records are
// recorded as they are, and answer runs at once when there are none.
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

// handoverJournaled is whether the journal may hold a handover of d's attempt: the bridge handed
// a frame of its UUID over (offered), a handover record of it reached the journal's file with no
// durable answer (filed), or the journal holds one an earlier bridge made.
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

// goesAgain is whether the bridge hands d, a line of a person's Send of claude-envoy 7.3.0 to
// 10.0.6 that Claude Code did not take, over once more itself (offerAgain), until that Send is
// given up (givenUp). That holds where the bridge owns the line (delivery.owned), whose client
// sends no other line of it, and where its client still waits for its answer and Claude Code
// dropped it for good (drop): that answer then waits for the new offer's evidence. Answered not
// taken, that client sends the Send again only as a card, which runs as an Envoy card and not as
// the person's own turn, and which that client links to no row of the Send. A Send whose person
// was told that whether it arrived cannot be told (untold) goes again no more.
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

// attemptOf is what the bridge holds of d's attempt, made where it holds nothing yet.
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

// offerAgain queues d, the line of a person's Send that evidence decided Claude Code did not take,
// to be handed over once more (goesAgain): only the bridge can still deliver it as that line. The
// non-take counted toward the Send's give-up (countDrop). Where the queue holds that frame already,
// as for a copy of the line its client sent while the first waited, a line still owed its answer
// waits for that frame's decision (pending).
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

// answerTaken answers d taken once its take record is durable. While the record cannot be
// written, a marked line is answered take_unrecorded, which claims nothing about a write, and
// later gets a settled line, its owed mark recorded before it; an unmarked line's request stays
// pending until the record is durable. A take that may come to owe a settled line so, or by its
// answer (answerSynced), is pinned until its answer goes out or the owed mark that makes it owe
// that line is durable (transcriptRows.pin). A person's Send that waits for its answer is counted
// among its attempt's answering takes over the same span (bridge.answering): a take decides every
// delivery of a frame in one turn, and the unhold of one with no answer of its own comes before
// the answer of another holds the attempt for its settled line.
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
