package agentrun

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/backoff"
)

const (
	firstLook   = 100 * time.Millisecond
	slowestLook = 2 * time.Second
	cancelAgain = time.Second
	missedLooks = 5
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
	reason       acp.StopReason
	told         bool
	counted      bool
	keys         []string
	compacting   compacting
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
	r.prompts.Go(func() { r.prompt(t) })
	return nil
}

func (r *runner) prompt(t *turn) {
	r.sending.Lock()
	r.mu.Lock()
	t.sent = !t.stopped
	session := r.session
	var note []acp.ContentBlock
	if t.sent {
		note = r.before(t)
		writer := legionacp.ActorLegion
		if t.message != "" && !strings.HasPrefix(t.message, refusalMessage("")) &&
			!slices.ContainsFunc(r.items, func(it *item) bool { return it.id == t.message }) {
			writer = ""
		}
		r.hub.Message(t.messageID(), writer, t.blocks)
		r.watchForPrompt(t)
	} else {
		t.ending = &journal.Ending{Reason: launcherwire.EndReasonStopped}
	}
	r.notify()
	r.mu.Unlock()
	r.sending.Unlock()
	if !t.sent {
		return
	}
	response, err := session.Prompt(r.life, acp.PromptRequest{SessionId: session.ID(), Prompt: append(note, t.blocks...)})
	if errors.Is(err, acpclient.ErrLost) || err != nil && r.isClosing() {
		return
	}
	r.answered(t, response, err)
}

// nextTry gives the time of the new try after a failed turn, and says whether this failure used up the
// new tries after a model error. A failure that the program calls not retryable gets no new try, and
// is no last try either while the limit is not reached.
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
		r.mu.Unlock()
		if !retry.Due.IsZero() {
			wait := time.Until(retry.Due)
			if wait <= 0 {
				message, blocks := r.another(last, failed)
				r.mu.Lock()
				if now, end := r.pending(); !now.Due.IsZero() && !now.Due.After(time.Now()) && end.Turn == last.Turn {
					if err := r.begin(journal.KindWork, message, blocks); err != nil {
						r.log.Error("the new try did not start", "error", err)
					}
				}
				r.mu.Unlock()
				wait = retryDelay
			}
			due = time.After(wait)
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

func (r *runner) another(last journal.End, failed *turn) (message string, blocks []acp.ContentBlock) {
	here := failed != nil && failed.id == last.Turn
	if here && failed.message != "" && r.unsent(failed) {
		return failed.message, failed.blocks
	}
	return "", failedPrompt(last.Error, !here && r.hasTask())
}

func (r *runner) unsent(t *turn) bool {
	q := launcherwire.TurnRequest{Message: t.message, Blocks: t.blocks}
	return r.absent(q, r.journal.Message(t.message))
}

func (r *runner) take(ctx context.Context, q launcherwire.TurnRequest) (launcherwire.TurnAnswer, bool) {
	ctx, done := context.WithTimeout(ctx, launcherwire.RepeatAfter)
	defer done()
	var blocks []acp.ContentBlock
	var looked journal.Window
	for had, absent := false, true; ; {
		r.mu.Lock()
		changed := r.changed
		r.mu.Unlock()
		if message := r.journal.Message(q.Message); !absent || message.Window != looked {
			looked, absent = message.Window, r.absent(q, message)
		}
		r.mu.Lock()
		known := absent && r.journal.Message(q.Message).Window == looked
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

func (r *runner) absent(q launcherwire.TurnRequest, message journal.Message) bool {
	window := message.Window
	if window.Conversation == "" {
		return message.State != journal.MessageStarted
	}
	r.mu.Lock()
	t := r.unshown[q.Message]
	runs := r.turn != nil && r.turn.id == message.Turn
	took := t != nil && len(t.took) > 0
	r.mu.Unlock()
	if runs || t != nil && r.lookForPrompt(t) || took {
		return false
	}
	for _, sought := range []Sought{
		{Blocks: r.taken(q.Blocks), Since: window.Since, Until: window.Until},
		{Blocks: pointer(q.Message), More: true, Since: window.Since, Until: window.Until},
	} {
		shown, read := r.shows(window.Conversation, sought)
		if shown {
			r.prove(message.Turn, q.Message)
		}
		if shown || !read {
			return false
		}
	}
	return true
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

func (r *runner) shows(conversation string, sought Sought) (shown, read bool) {
	past, before := r.compacts()
	shown, err := r.program.Shows(conversation, sought)
	if err != nil {
		r.log.Error("look for a prompt in the conversation", "error", err)
	}
	if now, after := r.compacts(); sought.Seen && (before || after || now != past) {
		shown = false
	}
	return shown, err == nil
}

func (r *runner) compacts() (past int, compacts bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.past, r.turn != nil && r.turn.kind == journal.KindCompact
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
	t.stopped = true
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
	if len(took) == 0 {
		message := r.journal.Message(t.message)
		if message.Turn != t.id {
			return false
		}
		shown, _ := r.shows(t.conversation, Sought{Blocks: t.blocks, Since: message.Window.Since, Until: message.Window.Until})
		return shown && r.prove(t.id, t.message)
	}
	return slices.ContainsFunc(took, func(id string) bool {
		shown, _ := r.shows(t.conversation, Sought{ID: id})
		return shown
	}) && r.prove(t.id, t.message)
}

func (r *runner) prove(id, message string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.failure(r.journal.Shown(id, message)); err != nil {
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

func (r *runner) watchForPrompt(t *turn) {
	if t.message != "" && !t.looking {
		t.looking = true
		r.watchers.Go(func() { r.watchPrompt(t) })
	}
}

func (r *runner) watchPrompt(t *turn) {
	missed := 0
	for wait := firstLook; ; wait = min(2*wait, slowestLook) {
		over := !t.runs()
		if r.lookForPrompt(t) {
			return
		}
		r.mu.Lock()
		named := len(t.took) > 0
		r.mu.Unlock()
		if over && !named {
			return
		}
		if over {
			if missed++; missed == missedLooks {
				r.log.Error("the program took the prompt of a message, and the conversation does not show it",
					"turn", t.id, "message", t.message, "conversation", t.conversation)
			}
		}
		if backoff.Sleep(r.life, wait) != nil {
			return
		}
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
	h.hub.Update(update.Raw)
	h.reading.Lock()
	defer h.reading.Unlock()
	h.mu.Lock()
	if h.own(update) {
		h.calls.read(update, h.session == nil)
		if t := h.turn; t != nil && t.kind == journal.KindCompact {
			t.compacting.read(update)
		}
	}
	h.mu.Unlock()
	h.heard(h.program.Update(update))
	h.runsOn()
}

// own says whether an update is about the agent itself, and not about a subagent. The runner does not know
// the ID of the conversation while the program opens it.
func (r *runner) own(update acpclient.Update) bool {
	return (r.conversation == "" || string(update.SessionID) == r.conversation) && !r.program.Nested(update)
}

func (h handler) Extension(_ context.Context, method string, params json.RawMessage) (any, *acp.RequestError) {
	h.reading.Lock()
	defer h.reading.Unlock()
	h.heard(h.program.Extension(method, params))
	h.runsOn()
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
