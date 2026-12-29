package agentrun

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/backoff"
)

const (
	firstLook   = 100 * time.Millisecond
	slowestLook = 2 * time.Second
	cancelAgain = time.Second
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
	over         bool
	sent         bool
	stopped      bool
	shown        bool
	done         chan struct{}
}

func (r *runner) begin(kind journal.Kind, message string, blocks []acp.ContentBlock) error {
	if r.closing {
		return errClosing
	}
	begun, err := r.journal.BeginTurn(kind, message)
	if err != nil {
		return err
	}
	t := &turn{
		id:           begun.ID,
		conversation: begun.Conversation,
		kind:         kind,
		message:      message,
		started:      begun.Started,
		blocks:       blocks,
		done:         make(chan struct{}),
	}
	r.turn, r.failed = t, nil
	r.announce()
	if kind != journal.KindProgram {
		r.prompts.Go(func() { r.prompt(t) })
	}
	return nil
}

func (r *runner) prompt(t *turn) {
	r.mu.Lock()
	t.sent = !t.stopped
	session := r.session
	r.mu.Unlock()
	if !t.sent {
		r.end(r.life, t, journal.Ending{Reason: launcherwire.EndReasonStopped})
		return
	}
	response, err := session.Prompt(r.life, acp.PromptRequest{SessionId: session.ID(), Prompt: t.blocks})
	if errors.Is(err, acpclient.ErrLost) || err != nil && r.isClosing() {
		return
	}
	r.finish(t, r.ending(response, err), err)
}

func (r *runner) ending(response acp.PromptResponse, failure error) journal.Ending {
	r.reading.Lock()
	defer r.reading.Unlock()
	return r.program.Ending(response, failure)
}

func (r *runner) finish(t *turn, ending journal.Ending, failure error) {
	r.mu.Lock()
	if ending.Reason == launcherwire.EndReasonStopped && !t.stopped {
		ending.Reason = launcherwire.EndReasonInterrupted
	}
	r.mu.Unlock()
	r.end(r.life, t, ending)
	if ending.Reason == launcherwire.EndReasonInterrupted {
		r.gone(failure)
	}
}

func (r *runner) end(ctx context.Context, t *turn, ending journal.Ending) {
	r.lookForPrompt(t)
	keys := r.savedSince(t.started)
	last, _ := r.journal.LastEnd()

	for failures := 1; ; failures++ {
		err := r.record(t, ending, slices.DeleteFunc(keys, func(key string) bool { return slices.Contains(last.Saved, key) }))
		if err == nil {
			return
		}
		r.log.Error("the end of the turn is not saved yet", "turn", t.id, "error", err)
		if backoff.Sleep(ctx, backoff.Wait(time.Second, failures)) != nil {
			return
		}
	}
}

func (r *runner) record(t *turn, ending journal.Ending, saved []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.turn != t {
		return nil
	}
	for _, key := range saved {
		if err := r.journal.Saved(key); err != nil {
			return err
		}
	}
	if ending.Reason == launcherwire.EndReasonFailed {
		ending.NextTry = r.nextTry(ending.Error)
	}
	end, err := r.journal.EndTurn(t.id, ending)
	if err != nil && !errors.Is(err, journal.ErrNoNewTry) {
		return err
	}
	r.ended = append(r.ended, end)
	r.turn = nil
	if end.Reason == launcherwire.EndReasonFailed {
		r.failed = t
	}
	if t.message != "" && !t.shown {
		r.unshown[t.message] = t
	}
	close(t.done)
	r.announce()
	r.poke()
	return nil
}

func (r *runner) nextTry(failure journal.TurnError) time.Time {
	retry, _ := r.journal.Retry()
	failures := retry.Failures + 1
	if failures > r.settings.NewTries || failure.Retryable != nil && !*failure.Retryable {
		return time.Time{}
	}
	next := time.Now().Add(backoff.Wait(retryDelay, failures))
	if failure.RetryAt.After(next) {
		return failure.RetryAt
	}
	return next
}

func (r *runner) tryAgain(ctx context.Context) {
	for {
		r.mu.Lock()
		changed := r.changed
		retry, last := r.pending()
		var due <-chan time.Time
		if !retry.Due.IsZero() {
			wait := time.Until(retry.Due)
			if wait <= 0 {
				if err := r.begin(r.another(retry, last)); err != nil {
					r.log.Error("the new try did not start", "error", err)
				}
				wait = retryDelay
			}
			due = time.After(wait)
		}
		r.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-due:
		}
	}
}

func (r *runner) pending() (journal.Retry, journal.End) {
	last, found := r.journal.LastEnd()
	if r.session == nil || r.closing || r.turn != nil || !found || last.Reason != launcherwire.EndReasonFailed {
		return journal.Retry{}, last
	}
	retry, _ := r.journal.Retry()
	return retry, last
}

func (r *runner) another(retry journal.Retry, last journal.End) (journal.Kind, string, []acp.ContentBlock) {
	switch {
	case retry.Kind == journal.KindCompact:
		return journal.KindCompact, "", r.program.Compact()
	case r.failed != nil && r.failed.message != "" && !r.failed.shown:
		return journal.KindWork, r.failed.message, r.failed.blocks
	default:
		return journal.KindWork, "", failedPrompt(last.Error, last.Run != r.settings.Run && r.hasTask())
	}
}

func (r *runner) take(ctx context.Context, q launcherwire.TurnRequest) (launcherwire.TurnAnswer, bool) {
	ctx, done := context.WithTimeout(ctx, launcherwire.RepeatAfter)
	defer done()
	existing := q.Existing != nil
	searched, had := false, false
	for {
		r.mu.Lock()
		answer, mine := r.answer(q)
		had = had || mine
		if answer == nil && !had && r.turn == nil {
			if !searched && r.journal.Message(q.Message).State != journal.MessageUnknown {
				unshown, since := r.unshown[q.Message], r.waiting[q.Message]
				r.mu.Unlock()
				if unshown != nil && since.IsZero() {
					since = unshown.started
				}
				if (unshown == nil || !r.lookForPrompt(unshown)) && !existing {
					existing = r.finds(q.Blocks, since)
				}
				searched = true
				continue
			}
			blocks := pointingPrompt()
			if !existing {
				blocks = r.taken(q.Blocks)
			}
			switch err := r.begin(journal.KindWork, q.Message, blocks); {
			case err == nil:
				had = true
			case errors.Is(err, journal.ErrStarted), errors.Is(err, errClosing):
				r.mu.Unlock()
				continue
			default:
				r.mu.Unlock()
				r.log.Error("the turn did not start", "message", q.Message, "error", err)
				return nil, false
			}
		}
		changed := r.changed
		r.mu.Unlock()
		if answer != nil {
			return answer, true
		}
		select {
		case <-ctx.Done():
			return nil, false
		case <-changed:
		}
	}
}

func (r *runner) answer(q launcherwire.TurnRequest) (answer launcherwire.TurnAnswer, mine bool) {
	refused := func(code launcherwire.Refusal) (launcherwire.TurnAnswer, bool) {
		return launcherwire.TurnRefused{ID: q.ID, Code: code}, false
	}
	message := r.journal.Message(q.Message)
	switch {
	case message.State == journal.MessageStarted:
		delete(r.waiting, q.Message)
		delete(r.unshown, q.Message)
		return launcherwire.TurnStarted{ID: q.ID, Turn: message.Turn, Proof: message.Proof}, false
	case r.closing:
		return refused(launcherwire.RefusalClosing)
	case r.conversation == "":
		return refused(launcherwire.RefusalNotOpen)
	case q.Conversation != r.conversation:
		return refused(launcherwire.RefusalOtherConversation)
	case r.turn != nil && r.turn.message == q.Message:
		return nil, true
	case message.State == journal.MessageStopped:
		return refused(launcherwire.RefusalStopped)
	case r.turn == nil || r.turn.stopped:
		return nil, false
	}
	open, err := r.journal.Busy(q.Message)
	if err != nil {
		r.log.Error("the answer busy is not saved", "message", q.Message, "error", err)
		return nil, false
	}
	if _, known := r.waiting[q.Message]; !known {
		r.waiting[q.Message] = r.turn.started
	}
	return launcherwire.TurnBusy{ID: q.ID, Turn: open}, false
}

func (r *runner) finds(blocks []acp.ContentBlock, since time.Time) bool {
	r.looking.Lock()
	defer r.looking.Unlock()
	found, err := r.program.Shows(r.conversation, Sought{Blocks: blocks, Since: since})
	if err != nil {
		r.log.Error("search the conversation for a message", "error", err)
	}
	return found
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

func (r *runner) stop(ctx context.Context, q launcherwire.StopRequest) launcherwire.StopOutcome {
	r.mu.Lock()
	t := r.turn
	if t == nil || t.id != q.Turn || r.conversation != q.Conversation {
		r.mu.Unlock()
		return launcherwire.StopOutcomeNothing
	}
	if err := r.journal.Stop(t.id); err != nil {
		r.mu.Unlock()
		r.log.Error("the stop is not saved, and the turn goes on", "turn", t.id, "error", err)
		return launcherwire.StopOutcomeNotKnown
	}
	again := t.stopped
	t.stopped = true
	running := t.sent || t.kind == journal.KindProgram
	session := r.session
	r.notify()
	r.mu.Unlock()
	if running && !again {
		go r.cancel(session, t)
	}

	timeout := time.NewTimer(launcherwire.StopTimeout)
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
	for {
		if err := session.Cancel(r.life); err != nil {
			r.log.Error("the stop did not reach the program", "turn", t.id, "error", err)
		}
		if !t.lasts(r.life, cancelAgain) {
			return
		}
	}
}

func (r *runner) lookForPrompt(t *turn) bool {
	r.mu.Lock()
	took := slices.Clone(t.took)
	r.mu.Unlock()
	for _, id := range took {
		if r.look(t, Sought{ID: id, Since: t.started}) {
			return true
		}
	}
	return false
}

func (r *runner) look(t *turn, sought Sought) bool {
	r.mu.Lock()
	settled := t.message == "" || t.shown
	r.mu.Unlock()
	if settled {
		return t.message != ""
	}
	r.looking.Lock()
	found, err := r.program.Shows(t.conversation, sought)
	r.looking.Unlock()
	if err != nil {
		r.log.Error("look for a message in the conversation", "turn", t.id, "error", err)
	}
	if !found {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.journal.Shown(t.id, t.message); err != nil {
		r.log.Error("the proof of a message is not saved", "turn", t.id, "error", err)
		return false
	}
	t.shown = true
	r.notify()
	return true
}

func (r *runner) prove(t *turn) {
	for wait := firstLook; !r.lookForPrompt(t); wait = min(2*wait, slowestLook) {
		if !t.lasts(r.life, wait) {
			return
		}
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
	h.reading.Lock()
	signal := h.program.Update(update)
	h.reading.Unlock()
	h.mu.Lock()
	if h.session == nil && h.owed {
		h.calls.read(update)
	}
	h.mu.Unlock()
	h.heard(signal)
}

func (h handler) Extension(_ context.Context, method string, params json.RawMessage) (any, *acp.RequestError) {
	h.reading.Lock()
	signal := h.program.Extension(method, params)
	h.reading.Unlock()
	h.heard(signal)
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

func (r *runner) heard(signal Signal) {
	if signal == (Signal{}) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.turn
	switch {
	case r.session == nil || r.closing:
	case t == nil && (signal.Running || signal.Working):
		if err := r.begin(journal.KindProgram, "", nil); err != nil {
			r.log.Error("the turn that the program started is not saved", "error", err)
		}
	case t != nil && signal.Took != "" && t.message != "":
		t.took = append(t.took, signal.Took)
		if !t.looking && !t.shown {
			t.looking = true
			go r.prove(t)
		}
	case t != nil && signal.Idle && t.kind == journal.KindProgram && !t.over:
		t.over = true
		ending := r.ending(acp.PromptResponse{}, nil)
		r.prompts.Go(func() { r.finish(t, ending, nil) })
	}
}
