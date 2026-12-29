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
	sent         bool
	stopped      bool
	shown        bool
	resulted     bool
	result       *journal.Ending
	over         bool
	ending       *journal.Ending
	counted      bool
	saved        []string
	done         chan struct{}
}

func (r *runner) begin(kind journal.Kind, message string, blocks []acp.ContentBlock) error {
	if r.closing {
		return errClosing
	}
	t := &turn{kind: kind, message: message, blocks: blocks, done: make(chan struct{})}
	if err := r.saveStart(t); err != nil {
		return err
	}
	r.learnKeys()
	r.prompts.Go(func() { r.prompt(t) })
	return nil
}

func (r *runner) prompt(t *turn) {
	r.sending.Lock()
	r.mu.Lock()
	t.sent = !t.stopped
	session := r.session
	if !t.sent {
		t.ending = &journal.Ending{Reason: launcherwire.EndReasonStopped}
		r.notify()
	}
	r.mu.Unlock()
	r.sending.Unlock()
	if !t.sent {
		return
	}
	response, err := session.Prompt(r.life, acp.PromptRequest{SessionId: session.ID(), Prompt: t.blocks})
	if errors.Is(err, acpclient.ErrLost) || err != nil && r.isClosing() {
		return
	}
	r.answered(t, response, err)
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
		var due <-chan time.Time
		if err := r.goOn(); err != nil {
			r.log.Error("the interrupted work did not start again", "error", err)
			due = time.After(retryDelay)
		}
		changed := r.changed
		retry, last := r.pending()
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
	if r.session == nil || r.closing || !r.free() || !found || last.Reason != launcherwire.EndReasonFailed {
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
	r.proveEarlierTurn(q)
	var blocks []acp.ContentBlock
	for had := false; ; {
		r.mu.Lock()
		answer, mine := r.answer(q)
		had = had || mine
		if answer == nil && !had && r.free() {
			if blocks == nil {
				r.mu.Unlock()
				blocks = r.promptFor(q)
				continue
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

func (r *runner) proveEarlierTurn(q launcherwire.TurnRequest) {
	message := r.journal.Message(q.Message)
	r.mu.Lock()
	t := r.unshown[q.Message]
	runs := r.turn != nil && r.turn.id == message.Turn
	r.mu.Unlock()
	if message.State == journal.MessageStarted || message.Turn == "" || runs || t != nil && r.lookForPrompt(t) {
		return
	}
	conversation, since, until, known := r.span(message.Turn)
	if !known {
		return
	}
	for _, sought := range []Sought{
		{Blocks: r.taken(q.Blocks), Since: since, Until: until},
		{Blocks: pointer(q.Message), More: true, Since: since, Until: until},
	} {
		if r.shows(conversation, sought) {
			r.prove(message.Turn, q.Message)
			return
		}
	}
}

func (r *runner) span(turn string) (conversation string, since, until time.Time, known bool) {
	ends := slices.Concat(r.earlier, r.journal.Ends())
	i := slices.IndexFunc(ends, func(end journal.End) bool { return end.Turn == turn })
	if i < 0 {
		return "", time.Time{}, time.Time{}, false
	}
	end := ends[i]
	if end.Number > 1 {
		i := slices.IndexFunc(ends, func(before journal.End) bool {
			return before.Conversation == end.Conversation && before.Number == end.Number-1
		})
		if i < 0 {
			return "", time.Time{}, time.Time{}, false
		}
		since = ends[i].At
	}
	return end.Conversation, since, end.At, true
}

func (r *runner) promptFor(q launcherwire.TurnRequest) []acp.ContentBlock {
	blocks := r.taken(q.Blocks)
	var place Place
	if q.Existing != nil && q.Existing.Row != "" {
		place = r.place(Sought{ID: q.Existing.Row})
	}
	if since, known := r.owedSince(q.Message); known && place.Row == "" {
		place = r.place(Sought{Blocks: blocks, Since: since})
	}
	if place.Row == "" && q.Existing == nil {
		return blocks
	}
	return pointingPrompt(q.Message, place, q.Existing)
}

func (r *runner) owedSince(message string) (since time.Time, known bool) {
	r.mu.Lock()
	since, known = r.waiting[message]
	t := r.unshown[message]
	r.mu.Unlock()
	switch {
	case known:
		return since, true
	case t != nil:
		return t.started, true
	default:
		_, since, _, known = r.span(r.journal.Message(message).Turn)
		return since, known
	}
}

func (r *runner) place(sought Sought) Place {
	place, err := r.program.Place(r.current(), sought)
	if err != nil {
		r.log.Error("look for a message in the conversation", "error", err)
	}
	return place
}

func (r *runner) shows(conversation string, sought Sought) bool {
	found, err := r.program.Shows(conversation, sought)
	if err != nil {
		r.log.Error("look for a prompt in the conversation", "error", err)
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
	for r.cancelOnce(session, t) && t.lasts(r.life, cancelAgain) {
	}
}

func (r *runner) cancelOnce(session *acpclient.Session, t *turn) bool {
	r.sending.Lock()
	defer r.sending.Unlock()
	r.mu.Lock()
	runs := r.turn == t && t.ending == nil && !t.resulted
	r.mu.Unlock()
	if !runs {
		return false
	}
	if err := session.Cancel(r.life); err != nil {
		r.log.Error("the stop did not reach the program", "turn", t.id, "error", err)
	}
	return true
}

func (r *runner) lookForPrompt(t *turn) bool {
	r.mu.Lock()
	took, looked := slices.Clone(t.took), t.message == "" || t.shown
	r.mu.Unlock()
	if looked {
		return t.message != ""
	}
	return slices.ContainsFunc(took, func(id string) bool {
		return r.shows(t.conversation, Sought{ID: id})
	}) && r.prove(t.id, t.message)
}

func (r *runner) prove(id, message string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.journal.Shown(id, message); err != nil {
		r.log.Error("the proof of a message is not saved", "turn", id, "error", err)
		return false
	}
	for _, t := range []*turn{r.turn, r.unshown[message]} {
		if t != nil && t.id == id {
			t.shown = true
		}
	}
	r.notify()
	return true
}

func (r *runner) watchPrompt(t *turn) {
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
	defer h.reading.Unlock()
	h.mu.Lock()
	if h.session == nil && h.owed {
		h.calls.read(update)
	}
	h.mu.Unlock()
	h.heard(h.program.Update(update))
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
