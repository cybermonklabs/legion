package agentrun

import (
	"context"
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

// item is what goes into the conversation like a message, without a request on the agent's socket: the end
// of a background job (Signal.Ended). The turn of a prompt that runs takes it with a steer. Else it starts
// a turn of its own, unless the journal counts failed turns in a row: then the launcher's new try, or the
// next turn that another starts, takes it. A quiet item goes before the next prompt.
//
// The journal holds the IDs in held until the conversation on the disk shows the item, because the
// program's own answer says only that it will take it. Until then the item stays here, and goes in again
// when the conversation surely does not show it. When the launcher starts with an ID held, the result is
// gone with the launcher before it, and one item says so for all of them.
type item struct {
	id     string
	held   []string
	blocks []acp.ContentBlock
	untold func() []acp.ContentBlock
	quiet  bool
	// sought is set while a goroutine looks for the item in the conversation.
	sought bool
	// absent is the last window of the item's own turn that surely does not show it.
	absent journal.Window
	// passed is a turn that did not take the item.
	passed *turn
}

func quietItem(id, name string) *item {
	text := StoppedNote + name + ", so it does not run any more and gives no result."
	return &item{id: id, held: []string{id}, blocks: []acp.ContentBlock{acp.TextBlock(text)}, quiet: true}
}

// lostItems gives an item for what the journal holds from an earlier launcher.
func (r *runner) lostItems() []*item {
	var items []*item
	var lost, names []string
	for _, job := range r.journal.Held() {
		switch {
		case job.Quiet:
			items = append(items, quietItem(job.ID, job.Name))
		case r.journal.Message(job.ID).State == journal.MessageStarted:
			items = append(items, &item{id: job.ID, held: []string{job.ID}})
		default:
			lost, names = append(lost, job.ID), append(names, "- "+job.Name)
		}
	}
	if len(lost) == 0 {
		return items
	}
	text := "The launcher of this agent restarted while it held the ends of these background jobs of yours, so " +
		"their results may not have reached you:\n\n" + strings.Join(names, "\n") +
		"\n\nLook at what each job did, or start it again if you still need it."
	return append(items, &item{id: lost[len(lost)-1] + ":lost", held: lost, blocks: []acp.ContentBlock{acp.TextBlock(text)}})
}

// add keeps the end of a job until it is in the conversation. The runner holds r.mu.
func (r *runner) add(job Job) {
	if r.inserted[job.ID] || r.journal.Message(job.ID).State != journal.MessageUnknown || job.Quiet && !r.personStopped() ||
		slices.ContainsFunc(r.items, func(it *item) bool { return slices.Contains(it.held, job.ID) }) {
		return
	}
	if err := r.journal.Hold(journal.Held{ID: job.ID, Name: job.Name, Quiet: job.Quiet}); err != nil {
		r.log.Error("the journal does not hold the job's ID, so a restart can lose its end unsaid", "job", job.ID, "error", err)
	}
	it := &item{id: job.ID, held: []string{job.ID}, blocks: job.Blocks, untold: job.Untold}
	if job.Quiet {
		it = quietItem(job.ID, job.Name)
	}
	r.items = append(r.items, it)
	r.notify()
}

// personStopped says whether a person stopped the turn that runs, or else the last one.
func (r *runner) personStopped() bool {
	if r.turn != nil {
		return r.turn.stopped
	}
	last, _ := r.journal.LastEnd()
	return last.Reason == launcherwire.EndReasonStopped
}

// before gives the text of the quiet items that goes before the prompt of this turn. A program reads a
// command, such as /compact, only at the start of a prompt, so none goes before one. The runner holds r.mu.
func (r *runner) before(t *turn) []acp.ContentBlock {
	if len(t.blocks) > 0 && t.blocks[0].Text != nil && strings.HasPrefix(strings.TrimSpace(t.blocks[0].Text.Text), "/") {
		return nil
	}
	var quiet []*item
	var lines []string
	for _, it := range r.items {
		if it.quiet && !it.sought {
			quiet, lines = append(quiet, it), append(lines, it.blocks[0].Text.Text)
		}
	}
	if len(quiet) == 0 {
		return nil
	}
	note := []acp.ContentBlock{acp.TextBlock(strings.Join(lines, "\n"))}
	for _, it := range quiet {
		r.given(it, t, Sought{Blocks: note, More: true, Since: time.Now().Add(-time.Millisecond)}, true)
	}
	return note
}

// insert puts each item into the conversation, until ctx ends.
func (r *runner) insert(ctx context.Context) {
	for {
		r.mu.Lock()
		changed := r.changed
		step := r.nextItem()
		r.mu.Unlock()
		if step != nil {
			step()
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		}
	}
}

// nextItem moves each item as far as it goes under r.mu, and gives the first step that must be done
// without r.mu, or nil when no item can move now.
func (r *runner) nextItem() func() {
	if r.session == nil || r.closing || r.deaf {
		return nil
	}
	for _, it := range slices.Clone(r.items) {
		t, message := r.turn, r.journal.Message(it.id)
		switch {
		case message.State == journal.MessageStarted:
			r.went(it)
		case it.sought, t != nil && t.message == it.id:
		case message.Window != it.absent:
			r.seek(it, func() bool { return r.settled(it) })
		case it.quiet, message.State == journal.MessageStopped, t != nil && it.passed == t:
		case r.starts():
			return func() { r.startFor(it) }
		case it.untold == nil && t != nil && t.kind == journal.KindWork && t.sent && t.ending == nil && !t.stopped:
			session := r.session
			return func() { r.steer(it, t, session) }
		}
	}
	return nil
}

// starts says whether the runner may start a turn for an item now.
func (r *runner) starts() bool {
	retry, _ := r.journal.Retry()
	return r.session != nil && !r.closing && r.free() && !r.owes() && retry.Failures == 0
}

// startFor starts the turn of an item, or forgets the item when the model has its result.
func (r *runner) startFor(it *item) {
	blocks := it.blocks
	if it.untold != nil {
		blocks = it.untold()
	}
	r.mu.Lock()
	var err error
	switch {
	case len(blocks) == 0:
		r.went(it)
	case r.starts():
		it.blocks = blocks
		err = r.begin(journal.KindWork, it.id, blocks)
	}
	r.mu.Unlock()
	if err != nil {
		r.log.Error("the turn for the end of a job did not start", "job", it.id, "error", err)
		_ = backoff.Sleep(r.life, retryDelay)
	}
}

// steer puts the item into the turn of a prompt that runs.
func (r *runner) steer(it *item, t *turn, session *acpclient.Session) {
	since := time.Now().Add(-time.Millisecond)
	err := session.Steer(r.life, it.blocks, nil)
	r.mu.Lock()
	defer r.mu.Unlock()
	inside := !errors.Is(err, acpclient.ErrSteerStartedTurn)
	switch {
	case errors.Is(err, acpclient.ErrIdle), errors.Is(err, acpclient.ErrNoSteering), errors.Is(err, acpclient.ErrSteerRefused):
		it.passed = t
		return
	case err != nil && inside:
		r.log.Warn("the program did not say whether it took the end of a job", "job", it.id, "error", err)
	}
	r.given(it, t, Sought{Blocks: it.blocks, Since: since}, inside)
}

// given tells the clients of an item that the program got in this turn, and looks for it. When it went
// inside the turn, the end of the turn without it says that it is not in the conversation.
func (r *runner) given(it *item, t *turn, sought Sought, inside bool) {
	r.hub.Message(it.id, legionacp.ActorLegion, it.blocks)
	r.seek(it, func() bool {
		over := !t.runs()
		shown, read := r.shows(t.conversation, sought)
		if shown || over && it.quiet && t.answered() {
			r.mu.Lock()
			r.went(it)
			r.mu.Unlock()
			return true
		}
		return over && read && inside
	})
}

// answered says whether the model answered the prompt of this turn, which is over. The model had the
// prompt then, also when the conversation shows it in another way than the runner gave it. Without this
// rule such an item would start one turn after the other.
func (t *turn) answered() bool { return t.ending.Reason == launcherwire.EndReasonCompleted }

// settled says whether the item's own turn gave it to the model, or surely did not.
func (r *runner) settled(it *item) bool {
	message := r.journal.Message(it.id)
	if message.State == journal.MessageStarted {
		return true
	}
	if !r.absent(launcherwire.TurnRequest{Message: it.id, Blocks: it.blocks}, message) {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	it.absent = message.Window
	if t := r.unshown[it.id]; t != nil && t.answered() {
		r.log.Error("the model answered the end of a job, and the conversation does not show it", "job", it.id, "turn", t.id)
		r.went(it)
	}
	return true
}

// seek calls look again and again until it says that the place of the item is known. No other step gives
// the item to the program meanwhile. The runner holds r.mu.
func (r *runner) seek(it *item, look func() bool) {
	it.sought = true
	r.watchers.Go(func() {
		for wait := firstLook; !look(); wait = min(2*wait, slowestLook) {
			if backoff.Sleep(r.life, wait) != nil {
				return
			}
		}
		r.mu.Lock()
		it.sought = false
		r.notify()
		r.mu.Unlock()
	})
}

// went forgets an item that the conversation shows.
func (r *runner) went(it *item) {
	r.items = slices.DeleteFunc(r.items, func(other *item) bool { return other == it })
	for _, id := range it.held {
		r.inserted[id] = true
	}
	delete(r.unshown, it.id)
	if err := r.failure(r.journal.Release(it.held...)); err != nil {
		r.log.Error("the journal still holds the job's ID, so a restart says that its result may be lost", "job", it.id, "error", err)
	}
}
