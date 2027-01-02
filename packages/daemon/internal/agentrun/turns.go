package agentrun

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/acphub"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/backoff"
)

const (
	firstLook   = 100 * time.Millisecond
	slowestLook = 2 * time.Second
	cancelAgain = time.Second
	missedLooks = 5
	latestRow   = 1500 * time.Millisecond
)

var errClosing = errors.New("the agent is being ended")

type turn struct {
	id           string
	conversation string
	kind         journal.Kind
	message      string
	started      time.Time
	blocks       []acp.ContentBlock
	took         []string
	looking      bool
	sent         bool
	asked        bool
	stopped      bool
	settled      bool
	overdue      *journal.Overdue
	replied      bool
	busy         bool
	shown        bool
	resulted     bool
	result       *journal.Ending
	over         bool
	ending       *journal.Ending
	reason       acp.StopReason
	told         bool
	counted      bool
	keys         []string
	notes        []*item
	compacting   compacting
	done         chan struct{}
}

func (r *runner) begin(kind journal.Kind, message string, blocks []acp.ContentBlock) error {
	if r.closing {
		return errClosing
	}
	if !r.admits() {
		return ErrAdmissionClosed
	}
	if i := slices.IndexFunc(r.items, r.startOwed); i >= 0 && message == "" && kind == journal.KindWork {
		message, blocks = r.items[i].id, slices.Concat(r.items[i].blocks, blocks) // The start comes first in each generation.
	} else if i := slices.IndexFunc(r.items, r.unsaid); i >= 0 && message == "" && kind != journal.KindCompact {
		message, blocks = r.items[i].id, slices.Concat(r.items[i].blocks, blocks)
	}
	t := &turn{kind: kind, message: message, blocks: blocks, done: make(chan struct{})}
	if err := r.saveStart(t); err != nil {
		return err
	}
	if m := r.messages[message]; m != nil {
		m.turn, m.steered, m.waiting, m.lost = t, false, false, false
	}
	r.prompts.Go(func() { r.prompt(t) })
	return nil
}

func (r *runner) prompt(t *turn) {
	r.sending.Lock()
	unheard := r.unheard()
	r.mu.Lock()
	t.sent = !t.stopped
	session := r.session
	var note []acp.ContentBlock
	if t.sent {
		note = r.before(t, unheard)
		r.moved = time.Now()
		r.hub.Message(acphub.Message{ID: t.messageID(), Actor: r.writer(t.message), Blocks: t.blocks})
		r.watchForPrompt(t)
		r.gave[t.id] = t
	} else {
		t.ending = &journal.Ending{Reason: launcherwire.EndReasonStopped}
	}
	r.notify()
	r.mu.Unlock()
	r.sending.Unlock()
	if !t.sent {
		return
	}
	response, err := session.Prompt(r.life, acp.PromptRequest{
		Meta:      acp.Meta{legionacp.KeyMessageID: json.RawMessage(strconv.Quote(t.id))},
		SessionId: session.ID(),
		Prompt:    append(note, t.blocks...),
	})
	if errors.Is(err, acpclient.ErrLost) || err != nil && r.isClosing() {
		return
	}
	r.settleProgram()
	r.answered(t, response, err)
}

// settleTimeout bounds the wait for the program to write a turn that it has answered.
const settleTimeout = 5 * time.Second

func (r *runner) settleProgram() {
	settler, ok := r.program.(Settler)
	if !ok {
		return
	}
	ctx, done := context.WithTimeout(r.life, settleTimeout)
	defer done()
	if err := settler.Settle(ctx); err != nil {
		r.log.Error("the program did not write its last turn in time, so the end of the turn can lack its model, its cost and an error of the model", "error", err)
	}
}

func (r *runner) nextTry(failure journal.TurnError) (next time.Time, last bool) {
	retry, _ := r.journal.Retry()
	failures := retry.Failures + 1
	if failures > r.settings.NewTries {
		return time.Time{}, true
	}
	if failure.Retryable != nil && !*failure.Retryable {
		return time.Time{}, false
	}
	next = time.Now().Add(backoff.Wait(retryDelay, failures))
	if failure.RetryAt.After(next) {
		return failure.RetryAt, false
	}
	return next, false
}

func (r *runner) tryAgain(ctx context.Context) {
	for {
		r.mu.Lock()
		var due <-chan time.Time
		if err := r.goOn(); err != nil {
			r.log.Error("the interrupted work did not start again", "error", err)
			due = time.After(retryDelay)
		}
		changed := r.changed
		retry, last := r.pending()
		failed := r.failed
		waits := r.startWaits()
		r.mu.Unlock()
		if !retry.Due.IsZero() && !waits {
			wait, held := time.Until(retry.Due), false
			if wait <= 0 {
				message, blocks, anew := r.another(last, failed)
				r.mu.Lock()
				var err error
				r.anew = r.anew || anew
				if now, end := r.pending(); !now.Due.IsZero() && !now.Due.After(time.Now()) && end.Turn == last.Turn {
					err = r.begin(journal.KindWork, message, blocks)
				}
				r.mu.Unlock()
				switch {
				case errors.Is(err, ErrAdmissionClosed):
					held = true
				case err != nil:
					r.log.Error("the new try did not start", "error", err)
				}
				wait = retryDelay
			}
			if !held {
				due = time.After(wait)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-due:
		}
	}
}

func (r *runner) pending() (journal.Retry, journal.End) {
	debt, _ := r.journal.Owed()
	if r.session == nil || r.closing || !r.free() || debt.End.Reason != launcherwire.EndReasonFailed {
		return journal.Retry{}, debt.End
	}
	retry, _ := r.journal.Retry()
	return retry, debt.End
}

func (r *runner) triesAgain() bool {
	retry, _ := r.pending()
	return !retry.Due.IsZero()
}

func (r *runner) another(last journal.End, failed *turn) (message string, blocks []acp.ContentBlock, anew bool) {
	here := failed != nil && failed.id == last.Turn
	if here && failed.message != "" && r.absent(failed.message) {
		return failed.message, failed.blocks, false
	}
	anew = !here && r.hasTask()
	return "", failedPrompt(last.Error, anew), anew
}

func (r *runner) take(ctx context.Context, q launcherwire.TurnRequest) (launcherwire.TurnAnswer, bool) {
	ctx, done := context.WithTimeout(ctx, launcherwire.RepeatAfter)
	defer done()
	var blocks []acp.ContentBlock
	looked := -1
	for had, absent := false, false; ; {
		r.mu.Lock()
		changed, steps := r.changed, r.steps
		r.mu.Unlock()
		if !absent || steps != looked {
			looked, absent = steps, r.absent(q.Message)
		}
		r.mu.Lock()
		known := absent && r.steps == looked
		answer, mine := r.answer(q, known)
		had = had || mine
		if answer == nil && !had && known && r.free() && !r.owes() {
			if blocks == nil {
				r.mu.Unlock()
				blocks, absent = r.promptFor(q), false
				continue
			}
			switch err := r.begin(journal.KindWork, q.Message, blocks); {
			case err == nil:
				had = true
			case errors.Is(err, journal.ErrStarted), errors.Is(err, errClosing):
				r.mu.Unlock()
				continue
			case errors.Is(err, ErrAdmissionClosed):
			default:
				r.mu.Unlock()
				r.log.Error("the turn did not start", "message", q.Message, "error", err)
				return nil, false
			}
		}
		r.mu.Unlock()
		if answer != nil {
			if since, waits := r.journal.WaitsSince(q.Message); waits {
				time.Sleep(min(time.Until(since.Truncate(time.Millisecond).Add(time.Millisecond)), time.Millisecond))
			}
			return answer, true
		}
		select {
		case <-ctx.Done():
			return nil, false
		case <-changed:
			blocks = nil
		}
	}
}

func (r *runner) answer(q launcherwire.TurnRequest, known bool) (answer launcherwire.TurnAnswer, mine bool) {
	refused := func(code launcherwire.Refusal) (launcherwire.TurnAnswer, bool) {
		return launcherwire.TurnRefused{ID: q.ID, Code: code}, false
	}
	message := r.journal.Message(q.Message)
	switch {
	case message.State == journal.MessageStarted:
		return launcherwire.TurnStarted{ID: q.ID, Turn: message.Turn, Proof: message.Proof}, false
	case r.closing:
		return refused(launcherwire.RefusalClosing)
	case r.conversation == "":
		return refused(launcherwire.RefusalNotOpen)
	case q.Conversation != r.conversation:
		return refused(launcherwire.RefusalOtherConversation)
	case r.turn != nil && r.turn.message == q.Message:
		return nil, true
	case message.State == journal.MessageStopped && r.turn != nil && !r.turn.stopped && r.turn.kind != journal.KindProgram:
		return nil, false
	case message.State == journal.MessageStopped:
		return refused(launcherwire.RefusalStopped)
	case !r.admits():
		return nil, false
	case !known:
		return nil, false
	case r.turn == nil || r.turn.stopped:
		return nil, false
	}
	open, err := r.journal.Busy(q.Message)
	if err := r.failure(err); err != nil {
		r.log.Error("the answer busy is not saved", "message", q.Message, "error", err)
		return nil, false
	}
	return launcherwire.TurnBusy{ID: q.ID, Turn: open}, false
}

func (r *runner) absent(id string) bool {
	message := r.journal.Message(id)
	if message.State == journal.MessageStarted || len(message.Sent) == 0 {
		return message.State != journal.MessageStarted
	}
	r.mu.Lock()
	t := r.unshown[id]
	runs := r.turn != nil && r.turn.id == message.Turn
	r.mu.Unlock()
	if runs || t != nil && len(t.took) > 0 {
		return false
	}
	var shown, read bool
	if t != nil {
		shown, read = r.lookForPrompt(t)
	} else {
		shown, read = r.find(id, nil)
	}
	return read && !shown
}

func (r *runner) promptFor(q launcherwire.TurnRequest) []acp.ContentBlock {
	blocks := r.taken(q.Blocks)
	var place Place
	if q.Existing != nil && q.Existing.Row != "" {
		place = r.place(Sought{ID: q.Existing.Row})
	}
	if since, waits := r.journal.WaitsSince(q.Message); waits && place.Row == "" {
		place = r.place(Sought{Blocks: blocks, Since: since})
	}
	if place.Row == "" && q.Existing == nil {
		return blocks
	}
	return pointingPrompt(q.Message, place, q.Existing)
}

func (r *runner) place(sought Sought) Place {
	place, err := r.program.Place(r.current(), sought)
	if err != nil {
		r.log.Error("look for a message in the conversation", "error", err)
	}
	return place
}

func (r *runner) taken(blocks []acp.ContentBlock) []acp.ContentBlock {
	taken := make([]acp.ContentBlock, len(blocks))
	for i, block := range blocks {
		if r.program.Takes(block) {
			taken[i] = block
		} else {
			taken[i] = missingBlock(block)
		}
	}
	return taken
}

func (r *runner) stop(ctx context.Context, q launcherwire.StopRequest, wait time.Duration) launcherwire.StopOutcome {
	r.mu.Lock()
	t := r.turn
	if t == nil || t.id != q.Turn || r.conversation != q.Conversation {
		r.mu.Unlock()
		return launcherwire.StopOutcomeNothing
	}
	if err := r.failure(r.journal.Stop(t.id)); err != nil {
		r.mu.Unlock()
		r.log.Error("the stop is not saved, and the turn goes on", "turn", t.id, "error", err)
		return launcherwire.StopOutcomeNotKnown
	}
	again := t.stopped
	if !again {
		t.stopped, r.halted = true, true
		for _, waits := range r.queue {
			waits.settled = true
		}
	}
	running := t.sent || t.kind == journal.KindProgram
	session := r.session
	r.notify()
	r.mu.Unlock()
	if running && !again {
		r.watchers.Go(func() { r.cancel(session, t) })
	}

	timeout := time.NewTimer(wait)
	defer timeout.Stop()
	select {
	case <-t.done:
		return launcherwire.StopOutcomeStopped
	case <-timeout.C:
	case <-ctx.Done():
	}
	return launcherwire.StopOutcomeNotKnown
}

func (r *runner) cancel(session *acpclient.Session, t *turn) {
	for r.cancelOnce(session, t) && t.lasts(r.life, cancelAgain) {
	}
}

func (r *runner) cancelOnce(session *acpclient.Session, t *turn) bool {
	r.sending.Lock()
	defer r.sending.Unlock()
	r.mu.Lock()
	works := !t.resulted || r.work == t || r.work != nil && r.work.settled
	runs := r.turn == t && t.ending == nil && works
	r.mu.Unlock()
	if !runs {
		return false
	}
	if err := session.Cancel(r.life); err != nil {
		r.log.Error("the stop did not reach the program", "turn", t.id, "error", err)
	}
	return true
}

func (r *runner) lookForPrompt(t *turn) (shown, read bool) {
	r.mu.Lock()
	if t.message == "" || t.shown {
		r.mu.Unlock()
		return t.shown, true
	}
	if r.hadPrompt(t, false) {
		defer r.mu.Unlock()
		shown = r.prove(t.message, t, written{})
		return shown, shown
	}
	r.mu.Unlock()
	return r.find(t.message, t)
}

func (r *runner) hadPrompt(t *turn, late bool) bool {
	name := commandIn(t.blocks)
	switch {
	case !t.sent || t.ending == nil || t.ending.Reason == launcherwire.EndReasonInterrupted:
		return false
	case r.commands[name]:
		return true
	default:
		return late && t.answered() && (name != "" || r.messages[t.message] != nil)
	}
}

func (r *runner) watchForPrompt(t *turn) {
	if t.message != "" && !t.looking {
		t.looking = true
		r.watchers.Go(func() { r.watchFor(t, t.message) })
	}
}

func (t *turn) runs() bool {
	select {
	case <-t.done:
		return false
	default:
		return true
	}
}

func (t *turn) lasts(ctx context.Context, wait time.Duration) bool {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.done:
		return false
	case <-timer.C:
		return true
	}
}

type handler struct{ *runner }

func (h handler) Update(update acpclient.Update) {
	if !h.again(update) && !h.hub.Update(h.offered(update)) {
		return
	}
	h.reading.Lock()
	defer h.reading.Unlock()
	h.mu.Lock()
	if h.own(update) {
		h.worksWith(update)
		h.readCall(update)
		if t := h.turn; t != nil && t.kind == journal.KindCompact {
			t.compacting.read(update)
		}
	}
	h.mu.Unlock()
	h.heard(h.program.Update(update))
}

func (r *runner) own(update acpclient.Update) bool {
	return (r.conversation == "" || string(update.SessionID) == r.conversation) && !r.program.Nested(update)
}

func (h handler) Extension(_ context.Context, method string, params json.RawMessage) (any, *acp.RequestError) {
	h.reading.Lock()
	defer h.reading.Unlock()
	h.heard(h.program.Extension(method, params))
	return nil, acp.NewMethodNotFound(method)
}

func (h handler) Permission(_ context.Context, request acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	h.log.Warn("the program asked for a permission, and the answer was no")
	for _, option := range request.Options {
		if option.Kind == acp.PermissionOptionKindRejectOnce {
			return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeSelected(option.OptionId)}, nil
		}
	}
	return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeCancelled()}, nil
}
