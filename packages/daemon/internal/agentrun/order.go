package agentrun

import (
	"cmp"
	"context"
	"errors"
	"fmt"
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

func (r *runner) free() bool { return r.turn == nil && len(r.queue) == 0 }

func (r *runner) heard(signal Signal) {
	if !signal.says() {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.deaf {
		return
	}
	if signal.ofJobs() {
		if signal.Died {
			r.came()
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
		if t.cancelled() {
			t.result.Reason = launcherwire.EndReasonInterrupted
		}
	}
	t.ending = t.result
}

func (r *runner) took(id string) {
	t := r.prompted()
	switch {
	case t == nil || r.work == nil || slices.Contains(r.work.took, id):
		return
	case r.work == t:
	case len(t.took) > 0:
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
	if r.session != nil || !r.interrupted() {
		r.calls = slices.DeleteFunc(r.calls, func(known call) bool { return !known.owed })
	}
	r.countEarly(t)
	if t != r.prompted() {
		r.unread = append(r.unread, t)
	}
	r.readResults()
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
	if c, ok := r.program.(Compacter); ok && t.kind == journal.KindCompact && c.Compacted() {
		t.compacting.status = acp.CompactionStatusCompleted
	}
	r.running = running(r.program.Background())
	if ending.Reason == launcherwire.EndReasonCompleted && t.compacting.status == acp.CompactionStatusFailed {
		ending.Reason, ending.Error = launcherwire.EndReasonFailed, journal.TurnError{Message: t.compacting.failure}
	}
	answered := ending.Reason == launcherwire.EndReasonCompleted && t.replied
	if t.cancelled() && !answered && (ending.Reason != launcherwire.EndReasonInterrupted || t.kind == journal.KindProgram) {
		ending.Reason = launcherwire.EndReasonInterrupted
		return &ending
	}
	if ending.Reason == launcherwire.EndReasonStopped && !t.stopped {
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
	begun, err := r.journal.BeginTurn(t.kind, t.message, r.writer(t.message), r.program.Size(t.blocks), client)
	if err := r.failure(err); err != nil {
		return err
	}
	t.id, t.conversation, t.started, t.kind = begun.ID, begun.Conversation, begun.Started, begun.Kind
	r.turn = t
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
	if ending.Reason == launcherwire.EndReasonFailed && t.kind != journal.KindCompact {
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
