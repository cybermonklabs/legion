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
)

const unsavedTurns = 100

var errTooManyTurns = errors.New("the program started more turns than the journal could take")

func (r *runner) free() bool { return r.turn == nil && len(r.queue) == 0 }

// heard takes what a message of the program says: what became of its turns, and which jobs run now. Both change at
// once. So where a job runs until the program begins the turn with its result, one of the two is always there.
func (r *runner) heard(signal Signal) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.apply(signal)
	if r.runsOn(running(r.program.Background())) && (r.free() || r.turn != nil && r.turn.kind == journal.KindProgram) {
		r.saveRunning()
	}
}

func (r *runner) apply(signal Signal) {
	if r.deaf || !signal.says() {
		return
	}
	if signal.ofJobs() {
		if signal.Died {
			r.cut, r.dead = append(r.cut, r.cutOff(running(signal.Lost)...)...), true
			r.notify()
		}
		for _, job := range signal.Ended {
			r.add(job)
		}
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
	case signal.Working:
		if r.session == nil || r.work != nil {
			return
		}
		r.enter()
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
	r.work = &turn{kind: journal.KindProgram, done: make(chan struct{})}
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
		if t.settled || r.halted { // It asked the model nothing: Claude Code dropped the message that was stopped.
			t.result.Reason = launcherwire.EndReasonStopped
		}
	}
	t.ending = t.result
}

// settleTurn gives a turn to a stop. A stop ends all that was there: the turn that ran, each turn of the program that
// waited behind it, and each message that the program had got. The adapter answers a stop at once. Claude Code can
// begin such a message all the same, or say only later how such a turn ended. In whatever order that comes, it ends as
// stopped, and gives no new try, no debt and no turn. A turn that had completed before the stop stays completed, but
// frees no message that the stop holds. Only what came after the stop starts work.
//
// While the turn of a later message is open, the daemon needs no other one.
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
	case in != nil && in.stopped && (in != t || r.work != t && len(t.took) > 0):
		// The program can also work for this message and a later one at once. Then that work is not stopped.
		if r.work != t {
			r.settleTurn(r.work)
		}
		return
	case r.work == t:
	case t == nil || len(t.took) > 0:
		return
	default:
		r.queue = slices.DeleteFunc(r.queue, func(queued *turn) bool { return queued == r.work })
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
	if r.session != nil || !r.owes() {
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
	if !t.stopped {
		// The program can still begin a message that was stopped before this one.
		maps.DeleteFunc(r.gave, func(_ string, sent *turn) bool { return !sent.stopped })
		r.halted = false
	}
	if t.resulted && r.work == t {
		r.work = nil
	}
	t.ending, t.reason = r.ending(t, response, failure), response.StopReason
	if !t.resulted && t.ending.Reason != launcherwire.EndReasonInterrupted {
		r.calls = nil
	}
	t.resulted = true
	r.readResults()
	r.notify()
}

func (r *runner) ending(t *turn, response acp.PromptResponse, failure error) *journal.Ending {
	ending := r.program.Ending(response, failure)
	r.runsOn(running(r.program.Background())) // The end can say that the program died, with no update after it.
	if ending.Reason == launcherwire.EndReasonCompleted && t.compacting.status == acp.CompactionStatusFailed {
		ending.Reason, ending.Error = launcherwire.EndReasonFailed, journal.TurnError{Message: t.compacting.failure}
	}
	switch {
	case t.settled:
		ending.Reason = launcherwire.EndReasonStopped
	case ending.Reason != launcherwire.EndReasonStopped || t.stopped:
	case t.kind == journal.KindProgram && r.halted:
		// Claude Code began this turn, for the end of a job, just before the stop reached it. The launcher heard of the
		// turn after the stop, and only this end says that it was stopped too.
		r.settleTurn(t)
	default:
		ending.Reason = launcherwire.EndReasonInterrupted
	}
	if ending.Reason == launcherwire.EndReasonInterrupted {
		r.gone(failure)
	}
	return &ending
}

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
	}
	r.mu.Unlock()
	if !over {
		return false, nil
	}
	r.lookForPrompt(t)
	return true, r.saveEnd(t)
}

func (r *runner) saveStart(t *turn) error {
	var begun journal.Turn
	var err error
	if t.settled {
		begun, err = r.journal.BeginSettled()
	} else {
		_, client := r.messages[t.message]
		begun, err = r.journal.BeginTurn(t.kind, t.message, r.writer(t.message), r.program.Size(t.blocks), client)
	}
	if err := r.failure(err); err != nil {
		return err
	}
	t.id, t.conversation, t.started = begun.ID, begun.Conversation, begun.Started
	r.turn = t
	r.steps++
	r.hub.TurnStarted(t.id, t.messageID())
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
	if ending.Reason == launcherwire.EndReasonFailed && t.kind != journal.KindCompact {
		ending.NextTry = r.nextTry(ending.Error)
	}
	r.saveRunning()
	owed := t.message != "" && r.journal.Message(t.message).State != journal.MessageStarted
	end, err := r.journal.EndTurn(t.id, ending, t.keys, r.calls.open()...)
	if err := r.failure(err); err != nil && !errors.Is(err, journal.ErrNoNewTry) {
		return err
	}
	for _, later := range r.queue {
		if later.counted {
			later.keys = slices.Concat(later.keys, t.keys)
			slices.Sort(later.keys)
			later.keys = slices.Compact(later.keys)
		}
	}
	r.ended = append(r.ended, end)
	r.turn = nil
	r.steps++
	if debt, _ := r.journal.Owed(); debt.End.Turn == t.id {
		r.failed = t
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
	r.announce()
	r.poke()
	return nil
}
