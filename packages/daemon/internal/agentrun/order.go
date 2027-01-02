package agentrun

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const unsavedTurns = 100

var errTooManyTurns = errors.New("the program started more turns than the journal could take")

func (r *runner) free() bool { return r.turn == nil && len(r.queue) == 0 && !r.rewinding }

func (r *runner) heard(signal Signal) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.apply(signal)
	if signal.Asked {
		r.asks()
	}
	if !r.runsOn(running(r.program.Background())) {
		return
	}
	// The jobs that run changed, such as by a new list of Oh My Pi's jobs, which is no other Signal: the run's work
	// outside a turn changed with them.
	r.notify() // A new list of the jobs that run (tellWork).
	if r.free() || r.turn != nil && r.turn.kind == journal.KindProgram {
		r.saveRunning()
	}
}

// asks saves that the program asked the model in the turn that runs, at the first request of the turn.
func (r *runner) asks() {
	t := r.work
	if t == nil {
		t = r.prompted()
	}
	r.modelAsked(t)
}

// modelAsked saves that the program asked the model in the turn t, and tells the daemon. A turn of the program that the journal
// does not have yet gets it with its start.
func (r *runner) modelAsked(t *turn) {
	if t == nil || t.asked {
		return
	}
	if t != r.turn {
		t.asked = true
		return
	}
	if err := r.failure(r.journal.Asked(t.id)); err != nil {
		r.log.Error("the journal does not say that the model is asked, so the turn counts as no work", "turn", t.id, "error", err)
		return
	}
	t.asked = true
	r.announce()
	if r.endsUnsent {
		r.poke()
	}
}

func (r *runner) apply(signal Signal) {
	if r.deaf || !signal.says() {
		return
	}
	if signal.ofJobs() {
		if signal.Died {
			r.came()
			r.cut, r.dead = append(r.cut, r.cutOff(running(signal.Lost)...)...), true
		}
		for _, job := range signal.Ended {
			r.add(job)
		}
		r.notify() // The jobs that run changed, and with them the run's work (tellWork).
		return
	}
	if t := r.work; signal.Result && t != nil && t.ending != nil && slices.Contains(t.took, signal.Took) {
		r.program.Ending(acp.PromptResponse{}, nil)
		r.work = nil
		return
	}
	switch {
	case signal.Idle:
		r.leave()
	case r.work == nil || r.work.resulted:
		r.leave()
		r.enter()
	}
	if r.deaf {
		return
	}
	if signal.Took != "" {
		r.took(signal.Took)
	}
	if signal.Result {
		r.resulted()
	}
	r.notify()
}

func (r *runner) enter() {
	// saveStart counts each turn of the program's own as input when the journal has its start. A turn that the
	// program begins behind one of its own, whose end the journal does not have yet, counts now: its start waits
	// for that end.
	if t := r.turn; t != nil && t.kind == journal.KindProgram {
		r.came()
	}
	if r.session == nil && !r.interrupted() {
		r.calls = nil
	}
	r.work, r.moved = &turn{kind: journal.KindProgram, done: make(chan struct{})}, time.Now()
	r.queue = append(r.queue, r.work)
	if len(r.queue) > unsavedTurns {
		r.deaf = true
		r.gone(errTooManyTurns)
	}
}

func (r *runner) leave() {
	t := r.work
	r.work = nil
	if t == nil {
		return
	}
	r.countEarly(t)
	if t.kind != journal.KindProgram {
		return
	}
	t.over = true
	if !t.resulted {
		t.result = &journal.Ending{Reason: launcherwire.EndReasonCompleted}
		switch {
		case t.settled:
			t.result.Reason = launcherwire.EndReasonStopped
		case t.cancelled():
			t.result.Reason = launcherwire.EndReasonInterrupted
		case r.halted:
			t.result.Reason = launcherwire.EndReasonStopped
		}
	}
	t.ending = t.result
}

func (r *runner) settleTurn(t *turn) {
	t.settled = true
	switch open := r.turn; {
	case open == t:
		if err := r.failure(r.journal.Settle(t.id)); err != nil {
			r.log.Error("the journal does not say that a stop had ended this work", "turn", t.id, "error", err)
		}
	case open != nil && open.kind != journal.KindProgram && !open.stopped:
		r.queue = slices.DeleteFunc(r.queue, func(queued *turn) bool { return queued == t })
	}
}

func (r *runner) took(id string) {
	t, in := r.prompted(), r.gave[id]
	switch {
	case r.work == nil || slices.Contains(r.work.took, id):
		return
	case in != nil && in.stopped && (in != t || t.resulted):
		if r.work != t {
			r.settleTurn(r.work)
		}
		return
	case r.work == t:
	case t == nil || len(t.took) > 0:
		return
	default:
		r.queue = slices.DeleteFunc(r.queue, func(queued *turn) bool { return queued == r.work })
		if r.work.asked {
			r.modelAsked(t)
		}
		r.work = t
	}
	t.took = append(t.took, id)
	r.watchForPrompt(t)
}

func (r *runner) prompted() *turn {
	if t := r.turn; t != nil && t.kind != journal.KindProgram && t.sent && t.ending == nil {
		return t
	}
	return nil
}

func (r *runner) resulted() {
	t := r.work
	t.resulted = true
	if t == r.prompted() {
		r.calls = nil
	}
	if r.session != nil || !r.interrupted() {
		r.calls = slices.DeleteFunc(r.calls, func(known call) bool { return !known.owed })
	}
	r.countEarly(t)
	if t != r.prompted() {
		r.unread = append(r.unread, t)
	}
	r.readResults()
	if t.kind == journal.KindProgram {
		r.leave()
	}
}

func (r *runner) readResults() {
	if t := r.prompted(); t != nil && t.resulted {
		return
	}
	for _, t := range r.unread {
		t.result = r.ending(t, acp.PromptResponse{}, nil)
		if t.over {
			t.ending = t.result
		}
	}
	r.unread = nil
}

func (r *runner) answered(t *turn, response acp.PromptResponse, failure error) {
	r.reading.Lock()
	defer r.reading.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.countEarly(t)
	if t.resulted && r.work == t {
		r.work = nil
	}
	t.ending, t.reason = r.ending(t, response, failure), response.StopReason
	if !t.stopped && t.asked {
		maps.DeleteFunc(r.gave, func(_ string, sent *turn) bool { return !sent.stopped })
		r.halted = false
	}
	if !t.resulted && t.ending.Reason != launcherwire.EndReasonInterrupted {
		r.calls = nil
	}
	t.resulted = true
	r.readResults()
	r.notify()
}

func (r *runner) ending(t *turn, response acp.PromptResponse, failure error) *journal.Ending {
	ending := r.program.Ending(response, failure)
	if c, ok := r.program.(Compacter); ok && t.kind == journal.KindCompact && c.Compacted() {
		t.compacting.status = acp.CompactionStatusCompleted
	}
	r.runsOn(running(r.program.Background()))
	if ending.Reason == launcherwire.EndReasonCompleted && t.compacting.status == acp.CompactionStatusFailed {
		ending.Reason, ending.Error = launcherwire.EndReasonFailed, journal.TurnError{Message: t.compacting.failure}
	}
	answered := ending.Reason == launcherwire.EndReasonCompleted && t.replied
	switch {
	case t.settled:
		ending.Reason = launcherwire.EndReasonStopped
	case t.cancelled() && !answered && (ending.Reason != launcherwire.EndReasonInterrupted || t.kind == journal.KindProgram):
		ending.Reason = launcherwire.EndReasonInterrupted
		return &ending
	case ending.Reason != launcherwire.EndReasonStopped || t.stopped:
	case t.kind == journal.KindProgram && r.halted:
		r.settleTurn(t)
	default:
		ending.Reason = launcherwire.EndReasonInterrupted
	}
	if ending.Reason == launcherwire.EndReasonInterrupted {
		r.gone(failure)
	}
	return &ending
}

func (t *turn) cancelled() bool { return t.overdue != nil && !t.stopped }

func (r *runner) interrupt() {
	r.reading.Lock()
	defer r.reading.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.deaf = true
	if t := r.prompted(); t != nil {
		ending := journal.Ending{}
		if t.resulted {
			ending = r.program.Ending(acp.PromptResponse{}, nil)
		}
		ending.Reason = launcherwire.EndReasonInterrupted
		t.ending = &ending
	}
	r.readResults()
	if r.session == nil {
		r.queue = nil
	}
	for _, t := range append(slices.Clone(r.queue), r.turn) {
		if t != nil && t.ending == nil {
			t.ending = cmp.Or(t.result, &journal.Ending{Reason: launcherwire.EndReasonInterrupted})
		}
	}
	r.notify()
}

func (r *runner) keep(ctx context.Context) {
	for {
		r.mu.Lock()
		changed := r.changed
		r.mu.Unlock()
		r.catchUp(ctx)
		select {
		case <-ctx.Done():
			return
		case <-changed:
		}
	}
}

func (r *runner) catchUp(ctx context.Context) {
	for failures := 0; ; {
		more, err := r.saveNext()
		switch {
		case err != nil:
			failures++
			r.log.Error("the journal does not have each turn yet", "error", err)
			if backoff.Sleep(ctx, backoff.Wait(time.Second, failures)) != nil {
				return
			}
		case !more:
			return
		default:
			failures = 0
		}
	}
}

func (r *runner) caughtUp(ctx context.Context) {
	for {
		r.mu.Lock()
		free, changed := r.free(), r.changed
		r.mu.Unlock()
		if free {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		}
	}
}

func (r *runner) unsaved() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	turns := len(r.queue)
	if r.turn != nil {
		turns++
	}
	if turns == 0 {
		return nil
	}
	return fmt.Errorf("turns whose end the journal lacks: %d", turns)
}

func (r *runner) saveNext() (more bool, err error) {
	r.mu.Lock()
	if r.turn == nil && len(r.queue) > 0 && r.session != nil {
		defer r.mu.Unlock()
		if err := r.saveStart(r.queue[0]); err != nil {
			return false, err
		}
		r.queue = r.queue[1:]
		r.runsOn(r.listed)
		r.saveRunning()
		return true, nil
	}
	t := r.turn
	over := t != nil && t.ending != nil
	if over && !t.told {
		t.told = true
		r.hub.TurnEnded(t.id, t.messageID(), t.stopReason())
		r.worksNoMore(t.stopReason())
	}
	r.mu.Unlock()
	if !over {
		return false, nil
	}
	r.lookForPrompt(t)
	return true, r.saveEnd(t)
}

func (r *runner) saveStart(t *turn) error {
	_, client := r.messages[t.message]
	asked := t.asked || !r.program.Asks()
	begun, err := r.journal.BeginTurn(t.kind, t.message, r.writer(t.message), r.program.Size(t.blocks), client, asked)
	if err := r.failure(err); err != nil {
		return err
	}
	t.id, t.conversation, t.started, t.kind, t.asked = begun.ID, begun.Conversation, begun.Started, begun.Kind, asked
	r.turn = t
	if t.settled {
		r.settleTurn(t)
	}
	r.steps++
	if t.kind == journal.KindProgram {
		r.came()
	}
	r.hub.TurnStarted(t.id, t.messageID())
	r.works(shimwire.TypeAgentStart)
	r.announce()
	return nil
}

func (r *runner) saveEnd(t *turn) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.count(t); err != nil {
		return err
	}
	ending := *t.ending
	ending.Command = r.commands[commandIn(t.blocks)]
	if ending.Reason == launcherwire.EndReasonFailed && t.kind != journal.KindCompact && !ending.Command {
		ending.NextTry, ending.LastTry = r.nextTry(ending.Error)
	}
	question, waiting, err := r.judge(t, &ending)
	if err != nil {
		return err
	}
	r.saveRunning()
	owed := t.message != "" && r.journal.Message(t.message).State != journal.MessageStarted
	end, err := r.journal.EndTurn(t.id, ending, t.keys, r.calls.open()...)
	if err := r.failure(err); err != nil && !errors.Is(err, journal.ErrNoNewTry) {
		return err
	}
	r.readItems(ending)
	for _, later := range r.queue {
		if later.counted {
			later.keys = slices.Concat(later.keys, t.keys)
			slices.Sort(later.keys)
			later.keys = slices.Compact(later.keys)
		}
	}
	if t.answered() {
		for _, it := range t.notes {
			r.release(it)
		}
	}
	r.ended = append(r.ended, end)
	if t.shown || t.ending.Reason == launcherwire.EndReasonCompleted {
		r.readShellsIn(t.id)
	}
	r.turn, r.waiting = nil, waiting
	if ending.Silent != nil && r.left.Attempt == "" {
		r.anew = false // The question about some task that waits was this one.
	}
	r.steps++
	if debt, _ := r.journal.Owed(); debt.End.Turn == t.id {
		r.failed = t
	}
	if t.kind == journal.KindWork {
		r.reopened = false
	}
	if t.overdue != nil {
		r.cancelled = r.running
	}
	if end.Overdue != nil {
		r.calls = slices.DeleteFunc(r.calls, func(known call) bool { return !known.owed || !r.interrupted() })
	}
	if r.session != nil {
		r.addCancelled()
	}
	if t.message != "" && !t.shown {
		r.unshown[t.message] = t
	}
	if owed && r.journal.Message(t.message).State == journal.MessageStarted {
		r.hub.MessageState(t.message, legionacp.MessageSaved)
	}
	close(t.done)
	if !t.sent {
		r.forgetMessage(t, t.message, true)
	}
	if question != nil || ending.Question == "" {
		r.items = slices.DeleteFunc(r.items, r.asksLater)
	}
	if question != nil && !r.closing {
		r.askQuestion(question)
	}
	r.announce()
	r.poke()
	return nil
}
