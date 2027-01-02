package agentrun

import (
	"cmp"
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
	"github.com/sjawhar/legion/daemon/internal/acphub"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/backoff"
)

const (
	slowestLate = 10 * time.Second
	mostLost    = 3
	roleCheck   = 15 * time.Second
)

type message struct {
	actor   string
	blocks  []acp.ContentBlock
	turn    *turn
	going   bool
	steered bool
	waiting bool
	lost    bool
	key     string
	role    string
	epoch   uint64
}

type saidWords struct {
	Key    string             `json:"key,omitempty"`
	Role   string             `json:"role,omitempty"`
	Epoch  uint64             `json:"epoch,omitempty"`
	Blocks []acp.ContentBlock `json:"blocks"`
}

type roleVerdict uint8

const (
	roleHeld roleVerdict = iota
	roleMoved
	roleAgain
)

func (r *runner) stillHolds(ctx context.Context, m acphub.Message) (roleVerdict, error) {
	if m.Role == "" {
		return roleHeld, nil
	}
	before := r.changed
	r.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, roleCheck)
	held, err := r.hub.HoldsRole(ctx, m.Role, m.Epoch)
	cancel()
	r.mu.Lock()
	switch {
	case r.changed != before:
		return roleAgain, nil
	case errors.Is(err, acphub.ErrNoRoleClient):
		r.log.Warn("no program answers whether the session still holds the role of a message, so the message goes in", "message", m.ID, "role", m.Role)
		return roleHeld, nil
	case err != nil:
		return roleAgain, err
	case !held:
		return roleMoved, nil
	}
	return roleHeld, nil
}

func (a asked) firstWriter(m acphub.Message) string {
	if known := a.journal.Message(m.ID); known.State != "" {
		return known.Actor
	}
	return m.Actor
}

func (a asked) Steer(ctx context.Context, m acphub.Message) (answer legionacp.SteeringResult, refusal *acp.RequestError) {
	if refusal := a.refuses(m); refusal != nil {
		return answer, refusal
	}
	m.Actor, m.Blocks = a.firstWriter(m), a.taken(m.Blocks)
	for {
		in, refusal := a.wentIn(ctx, m)
		switch {
		case refusal != nil:
			return answer, refusal
		case in:
			return legionacp.SteeringResult{Outcome: legionacp.OutcomeInjected}, nil
		}
		a.mu.Lock()
		changed, t := a.changed, a.turn
		held, known := a.commandWaits(m.Blocks)
		switch {
		case a.messages[m.ID] != nil:
			a.mu.Unlock()
			continue
		case (a.free() && known || t != nil && !t.asked && a.commands[commandIn(t.blocks)]) && a.stopHolds(m.ID), a.free() && known && held:
			// A turn that has not asked the model is no work yet, such as a command that the program answers itself.
			a.mu.Unlock()
			return legionacp.SteeringResult{Outcome: legionacp.OutcomePromptRequired, Reason: legionacp.ReasonStopped}, nil
		case !a.admits():
			a.mu.Unlock()
			return answer, acphub.AdmissionClosed()
		case a.free() && known:
			answer = legionacp.SteeringResult{Outcome: legionacp.OutcomePromptRequired, Reason: legionacp.ReasonNoRunningTurn}
			a.mu.Unlock()
			return answer, nil
		case t == nil || a.rewinding || t.stopped || t.ending != nil || !t.sent && t.kind != journal.KindProgram,
			!t.asked && a.journal.Message(m.ID).Dropped:
			a.mu.Unlock()
			if refusal := await(ctx, changed); refusal != nil {
				return answer, refusal
			}
			continue
		case a.commands[commandIn(m.Blocks)], a.journal.Message(m.ID).Alone:
			a.mu.Unlock()
			return legionacp.SteeringResult{Outcome: legionacp.OutcomePromptRequired, Reason: legionacp.ReasonCommand}, nil
		}
		verdict, err := a.stillHolds(ctx, m)
		switch {
		case err != nil:
			a.mu.Unlock()
			return answer, internal(err)
		case verdict == roleMoved:
			a.mu.Unlock()
			return answer, a.refuse(m, legionacp.ReasonRoleMoved)
		case verdict == roleAgain:
			a.mu.Unlock()
			continue
		}
		sent, err := a.saveSteer(m)
		if err != nil {
			a.mu.Unlock()
			return answer, internal(err)
		}
		steered := &message{actor: m.Actor, blocks: m.Blocks, turn: t, going: true, steered: true, role: m.Role, epoch: m.Epoch}
		a.messages[m.ID], a.gave[sent] = steered, t
		a.sends(sent, nil, m.Blocks)
		a.hears(m)
		a.steering++
		session := a.session
		a.mu.Unlock()

		err = session.Steer(a.life, m.Blocks, map[string]any{legionacp.KeyMessageID: sent})
		took := err == nil || errors.Is(err, acpclient.ErrSteerStartedTurn)
		a.mu.Lock()
		a.steering--
		if took {
			steered.going = false
			a.hub.Message(m)
			a.watchers.Go(func() { a.watchFor(t, m.ID) })
		} else {
			delete(a.messages, m.ID)
		}
		a.notify()
		a.mu.Unlock()
		switch {
		case took:
			return legionacp.SteeringResult{Outcome: legionacp.OutcomeInjected}, nil
		case !errors.Is(err, acpclient.ErrIdle) && !errors.Is(err, acpclient.ErrNoSteering) && !errors.Is(err, acpclient.ErrSteerRefused):
			return answer, internal(err)
		}
	}
}

func (a asked) saveSteer(m acphub.Message) (sent string, err error) {
	var words json.RawMessage
	if a.program.Keeps() {
		if words, err = json.Marshal(saidWords{Key: m.Key, Role: m.Role, Epoch: m.Epoch, Blocks: m.Blocks}); err != nil {
			return "", err
		}
	}
	sent, err = a.journal.Steer(m.ID, m.Actor, a.program.Size(m.Blocks), words)
	return sent, a.failure(err)
}

func (a asked) Prompt(ctx context.Context, m acphub.Message) (acp.StopReason, *acp.RequestError) {
	if refusal := a.refuses(m); refusal != nil {
		return "", refusal
	}
	m.Actor, m.Blocks = a.firstWriter(m), a.taken(m.Blocks)
	for {
		in, refusal := a.wentIn(ctx, m)
		if refusal != nil {
			return "", refusal
		}
		a.mu.Lock()
		changed, t, held := a.changed, a.turn, a.messages[m.ID]
		kept, known := a.commandWaits(m.Blocks)
		switch {
		case held != nil && held.lost && !held.waiting:
			a.mu.Unlock()
			if refusal := await(ctx, changed); refusal != nil {
				return "", refusal
			}
			continue
		case held != nil:
		case in && t != nil && t.id == a.journal.Message(m.ID).Turn:
			held = &message{turn: t}
		case in:
			a.mu.Unlock()
			return a.stopReason(a.journal.Message(m.ID).Turn), nil
		case a.free() && (a.stopHolds(m.ID) || kept && known):
			a.mu.Unlock()
			return "", acp.NewInvalidRequest(map[string]string{"reason": legionacp.ReasonStopped})
		case !a.admits():
			a.mu.Unlock()
			return "", acphub.AdmissionClosed()
		case a.free() && !a.owes() && !kept:
			verdict, err := a.stillHolds(ctx, m)
			switch {
			case err != nil:
				a.mu.Unlock()
				return "", internal(err)
			case verdict == roleMoved:
				a.mu.Unlock()
				return "", a.refuse(m, legionacp.ReasonRoleMoved)
			case verdict == roleAgain:
				a.mu.Unlock()
				continue
			}
			held = &message{actor: m.Actor, blocks: m.Blocks, role: m.Role, epoch: m.Epoch}
			a.messages[m.ID] = held
			kind := journal.KindWork
			if commandIn(m.Blocks) == "compact" {
				kind = journal.KindCompact
			}
			if err := a.begin(kind, m.ID, m.Blocks); err != nil {
				delete(a.messages, m.ID)
				a.mu.Unlock()
				return "", internal(err)
			}
			a.hears(m)
		case t != nil:
			t.busy = true
			a.mu.Unlock()
			return "", acp.NewInvalidRequest(map[string]string{"reason": "session_busy", "turn": t.id})
		default:
			a.mu.Unlock()
			if refusal := await(ctx, changed); refusal != nil {
				return "", refusal
			}
			continue
		}
		a.mu.Unlock()
		if refusal := await(ctx, held.turn.done); refusal != nil {
			return "", refusal
		}
		return held.turn.stopReason(), nil
	}
}

// commandWaits says whether these blocks are a command of the program, and the program keeps a message of a turn that
// is over. It gives such a message to the model after a command too, and no client sees that work. known is false
// while the runner still looks whether the model read the message, and until the turn starts that the message gets.
func (r *runner) commandWaits(blocks []acp.ContentBlock) (held, known bool) {
	if !r.commands[commandIn(blocks)] || !r.program.Keeps() {
		return false, true
	}
	_, due := r.journal.Unread()
	for _, m := range r.messages {
		if m.steered && !m.turn.runs() {
			held, known = true, known || m.waiting && !due
		}
	}
	return held, known || !held
}

func (r *runner) stopHolds(id string) bool {
	if !r.journal.Message(id).Dropped {
		return false
	}
	r.hub.MessageState(id, legionacp.MessageDropped)
	return true
}

func (r *runner) stopReason(turn string) acp.StopReason {
	if end, known := r.journal.End(turn); known {
		return stopReason(end.Ending)
	}
	return acp.StopReasonEndTurn
}

func (a asked) wentIn(ctx context.Context, m acphub.Message) (bool, *acp.RequestError) {
	for looked := false; ; {
		a.mu.Lock()
		changed, held, saved := a.changed, a.messages[m.ID], a.journal.Message(m.ID)
		runs := a.turn != nil && a.turn.id == saved.Turn
		switch {
		case a.closing || a.session == nil:
			a.mu.Unlock()
			return false, acp.NewInternalError(map[string]string{"reason": legionacp.ErrSessionEnded})
		case a.rewinding && saved.State != journal.MessageUnknown:
			a.mu.Unlock()
			if refusal := await(ctx, changed); refusal != nil {
				return false, refusal
			}
			continue
		case saved.TakenBack:
			a.mu.Unlock()
			return false, acp.NewInvalidRequest(map[string]string{"reason": legionacp.ReasonTakenBack})
		case saved.State == journal.MessageStarted, a.saved[m.ID]:
			if !looked {
				a.hub.MessageState(m.ID, legionacp.MessageSaved)
			}
			a.mu.Unlock()
			return true, nil
		case held != nil && !held.going && (held.turn.runs() || !saved.Dropped || held.steered && a.program.Keeps()):
			if held.waiting {
				a.hub.MessageState(m.ID, legionacp.MessageWaiting)
			}
			a.mu.Unlock()
			return true, nil
		case held == nil && saved.State == journal.MessageUnknown:
			a.mu.Unlock()
			return false, nil
		}
		a.mu.Unlock()
		switch {
		case held != nil || runs:
			if refusal := await(ctx, changed); refusal != nil {
				return false, refusal
			}
		case looked:
			return false, internal(errors.New("the conversation cannot be read"))
		case a.absent(m.ID):
			if saved.Lost >= mostLost {
				return false, a.refuse(m, legionacp.ReasonProgramDied)
			}
			return false, nil
		default:
			looked = true
		}
	}
}

func (r *runner) takeUp() {
	if held, known := r.journal.Conversation(); !known || held.ID != r.settings.Conversation {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, words := range r.journal.Words() {
		var was saidWords
		if err := json.Unmarshal(words.Said, &was); err != nil {
			r.log.Error("the words of a message cannot be read, so it goes in only when its sender repeats it", "message", words.Message, "error", err)
			continue
		}
		saved := r.journal.Message(words.Message)
		end, known := r.journal.End(saved.Turn)
		if !known {
			end.Reason = launcherwire.EndReasonInterrupted
		}
		over := &turn{id: saved.Turn, conversation: saved.Conversation, ending: &end.Ending, done: make(chan struct{})}
		close(over.done)
		r.messages[words.Message] = &message{actor: saved.Actor, key: was.Key, role: was.Role, epoch: was.Epoch, blocks: was.Blocks, turn: over, steered: true, lost: true}
		r.watchers.Go(func() { r.watchFor(over, words.Message) })
	}
}

func (r *runner) watchFor(t *turn, id string) {
	most, late, newest := slowestLook, 0, ""
	for wait := firstLook; ; wait = min(2*wait, most) {
		over, end := !t.runs(), r.newestEnd()
		shown, read := r.look(t, id)
		if shown {
			return
		}
		if over {
			if end != newest {
				most, late, newest, wait = slowestLook, 0, end, firstLook
			}
			if late++; r.settle(t, id, late, read) {
				return
			}
		}
		if late < missedLooks || r.comes(id) {
			if backoff.Sleep(r.life, min(wait, slowestLook)) != nil {
				return
			}
			continue
		}
		most = slowestLate
		if r.untilTurnEnds(id, end, wait); r.life.Err() != nil {
			return
		}
	}
}

func (r *runner) look(t *turn, id string) (shown, read bool) {
	if id == t.message {
		return r.lookForPrompt(t)
	}
	r.mu.Lock()
	m := r.messages[id]
	r.mu.Unlock()
	if m == nil || m.turn != t {
		return false, true
	}
	return r.find(id, nil)
}

func (r *runner) newestEnd() string {
	end, _ := r.journal.LastEnd()
	return end.Turn
}

// comes says whether the message waits for a turn and one runs, which can show it at any time.
func (r *runner) comes(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.messages[id]
	return m != nil && m.waiting && r.turn != nil
}

func (r *runner) untilTurnEnds(id, newest string, within time.Duration) {
	ctx, done := context.WithTimeout(r.life, within)
	defer done()
	for {
		r.mu.Lock()
		changed := r.changed
		r.mu.Unlock()
		if r.newestEnd() != newest || r.comes(id) || await(ctx, changed) != nil {
			return
		}
	}
}

func (r *runner) settle(t *turn, id string, looks int, read bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.rewinding {
		return false
	}
	m, named := r.messages[id], id == t.message && len(t.took) > 0
	if looks == missedLooks && id == t.message && commandIn(t.blocks) == "" && (named || t.answered()) {
		r.log.Error("the program took the prompt of a message, and the conversation does not show it",
			"turn", t.id, "message", id, "conversation", t.conversation)
	}
	switch {
	case looks >= missedLooks && read && id == t.message && r.hadPrompt(t, true):
		return r.prove(id, t, written{})
	case m == nil:
		return !named
	case m.turn != t:
		return true
	case looks < missedLooks:
		return false
	case m.lost && r.journal.Halted():
		r.waitForPrompt(id, m)
		return false
	case m.steered && !m.lost && r.program.Keeps():
		if read && !m.waiting {
			if err := r.failure(r.journal.Keep(id)); err != nil {
				r.log.Error("the journal does not say that the program keeps a message", "message", id, "error", err)
				return false
			}
			r.waitForPrompt(id, m)
		}
		return false
	case t.stopped, read && !m.lost && r.journal.Message(id).Dropped:
		r.forgetMessage(t, id, read)
		return true
	case read && r.journal.Message(id).Lost >= mostLost:
		delete(r.messages, id)
		delete(r.unshown, id)
		r.forgetWords(id)
		r.refuse(acphub.Message{ID: id, Actor: m.actor, Blocks: m.blocks}, legionacp.ReasonProgramDied)
		r.notify()
		return true
	case !read || r.session == nil || !r.free() || r.owes() || r.triesAgain() || r.behind(id):
		return false
	}
	switch verdict, err := r.stillHolds(r.life, acphub.Message{ID: id, Actor: m.actor, Key: m.key, Role: m.role, Epoch: m.epoch, Blocks: m.blocks}); {
	case err != nil:
		r.log.Warn("whether the session still holds the role of a message is not known, so its turn starts", "message", id, "role", m.role, "error", err)
	case verdict == roleAgain:
		return false
	case verdict == roleMoved:
		delete(r.messages, id)
		delete(r.unshown, id)
		r.forgetWords(id)
		r.refuse(acphub.Message{ID: id, Actor: m.actor, Blocks: m.blocks}, legionacp.ReasonRoleMoved)
		r.notify()
		return true
	}
	if err := r.begin(journal.KindWork, id, m.blocks); err != nil {
		if !errors.Is(err, ErrAdmissionClosed) {
			r.log.Error("the turn for a message that the last one did not read did not start", "message", id, "turn", t.id, "error", err)
		}
		return false
	}
	r.hears(acphub.Message{ID: id, Actor: m.actor, Key: m.key})
	return true
}

func (r *runner) waitForPrompt(id string, m *message) {
	if m.waiting {
		return
	}
	m.waiting = true
	r.hub.MessageState(id, legionacp.MessageWaiting)
	r.notify()
}

func (r *runner) forgetWords(id string) {
	if err := r.failure(r.journal.Forget(id)); err != nil {
		r.log.Error("the journal still has the words of a message that does not go in again", "message", id, "error", err)
	}
}

func (r *runner) behind(id string) bool {
	went := r.journal.Message(id).Went
	for other, m := range r.messages {
		if m.steered && !m.turn.runs() && cmp.Or(r.journal.Message(other).Went.Compare(went), strings.Compare(other, id)) < 0 {
			return true
		}
	}
	return false
}

func (r *runner) forgetMessage(t *turn, id string, certain bool) {
	if m := r.messages[id]; m == nil || m.turn != t {
		return
	}
	delete(r.messages, id)
	if certain && (t.stopped || r.journal.Message(id).Dropped) {
		delete(r.unshown, id)
		r.forgetWords(id)
		r.hub.MessageState(id, legionacp.MessageDropped)
	}
	r.notify()
}

func (r *runner) writer(id string) string {
	if id == "" || slices.ContainsFunc(r.items, func(it *item) bool { return it.id == id }) {
		return legionacp.ActorLegion
	}
	if m := r.messages[id]; m != nil {
		return m.actor
	}
	return r.journal.Message(id).Actor
}

func await(ctx context.Context, ready <-chan struct{}) *acp.RequestError {
	select {
	case <-ready:
		return nil
	case <-ctx.Done():
		return internal(ctx.Err())
	}
}

func internal(err error) *acp.RequestError {
	return acp.NewInternalError(map[string]string{"error": err.Error()})
}
