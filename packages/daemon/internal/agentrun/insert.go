package agentrun

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

// item is what goes into the conversation like a message, without a request on the agent's socket:
// the result of a background job that ended after its turn (Signal.Ended). The turn of a prompt that
// runs takes it with a steer. Else it starts a turn of its own, unless the journal counts failed turns
// in a row: then the launcher's new try, or the next turn that another starts, takes it. Each item goes
// in once.
//
// The journal holds the job's ID until the item is in the conversation. When the launcher starts with
// an ID held, the result is gone with the launcher before it, and an item says so in its place.
type item struct {
	id     string
	held   string
	blocks []acp.ContentBlock
	// turn is the turn that the runner began for the item, until it sent its prompt.
	turn *turn
	// passed is a turn that did not take the item. Steered is when the runner steered the item into
	// it, where the answer did not say whether the program took it.
	passed  *turn
	steered time.Time
}

// lostItems gives an item for each result that the journal holds from an earlier launcher.
func lostItems(held []string) []*item {
	items := make([]*item, 0, len(held))
	for _, id := range held {
		text := "The launcher of this agent restarted while it held the result of your background job " +
			strings.TrimPrefix(id, "job:") + ", so that result may not have reached you. " +
			"Look at what the job did, or start it again if you still need it."
		items = append(items, &item{id: id + ":lost", held: id, blocks: []acp.ContentBlock{acp.TextBlock(text)}})
	}
	return items
}

// add keeps the result of a job until it is in the conversation. The runner holds r.mu.
func (r *runner) add(job Job) {
	if job.Quiet {
		r.quiet = append(r.quiet, job)
		return
	}
	if r.inserted[job.ID] || r.journal.Message(job.ID).State != journal.MessageUnknown ||
		slices.ContainsFunc(r.items, func(it *item) bool { return it.held == job.ID }) {
		return
	}
	if err := r.journal.Hold(job.ID); err != nil {
		r.log.Error("the journal does not hold the job's ID, so a restart can lose its result unsaid", "job", job.ID, "error", err)
	}
	r.items = append(r.items, &item{id: job.ID, held: job.ID, blocks: job.Blocks})
	r.notify()
}

// before gives the quiet jobs that go before a prompt with these blocks, and tells the clients of them. A
// program reads a command, such as /compact, only at the start of a prompt, so none goes before one. The
// runner holds r.mu.
func (r *runner) before(blocks []acp.ContentBlock) []Job {
	if len(blocks) > 0 && blocks[0].Text != nil && strings.HasPrefix(strings.TrimSpace(blocks[0].Text.Text), "/") {
		return nil
	}
	quiet := r.quiet
	r.quiet = nil
	for _, job := range quiet {
		r.hub.Message(job.ID, legionacp.ActorLegion, job.Blocks)
	}
	return quiet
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
		if t := it.turn; t != nil {
			switch {
			case t.sent:
				r.went(it, false)
				continue
			case t.ending == nil:
				continue
			}
			it.turn = nil
		}
		if t := it.passed; t != nil {
			if r.turn == t {
				continue
			}
			if since := it.steered; !since.IsZero() {
				return func() { r.look(it, t.conversation, since) }
			}
			it.passed = nil
		}
		retry, _ := r.journal.Retry()
		if r.free() && !r.owes() && retry.Failures == 0 {
			switch err := r.begin(it.id, it.blocks); {
			case err == nil:
				it.turn = r.turn
			case errors.Is(err, journal.ErrStarted):
				r.went(it, false)
			default:
				r.log.Error("the turn for the result of a job did not start", "job", it.id, "error", err)
			}
			continue
		}
		if t := r.turn; t != nil && t.kind == journal.KindWork && t.sent && t.ending == nil && !t.stopped {
			session := r.session
			return func() { r.steer(it, t, session) }
		}
	}
	return nil
}

// steer puts the item into the turn of a prompt that runs.
func (r *runner) steer(it *item, t *turn, session *acpclient.Session) {
	steered := time.Now()
	err := session.Steer(r.life, it.blocks, nil)
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case err == nil, errors.Is(err, acpclient.ErrSteerStartedTurn):
		r.went(it, true)
	case errors.Is(err, acpclient.ErrIdle), errors.Is(err, acpclient.ErrNoSteering), errors.Is(err, acpclient.ErrSteerRefused):
		it.passed = t
	default:
		r.log.Warn("the program did not say whether it took the result of a job", "job", it.id, "error", err)
		it.passed, it.steered = t, steered
	}
}

// look reads in the conversation whether the program took an item whose steer had no clear answer.
func (r *runner) look(it *item, conversation string, since time.Time) {
	shown, read := r.shows(conversation, Sought{Blocks: it.blocks, Since: since.Add(-time.Millisecond)})
	r.mu.Lock()
	defer r.mu.Unlock()
	if shown || !read {
		r.went(it, shown)
		return
	}
	it.passed, it.steered = nil, time.Time{}
}

// went forgets an item that is in the conversation, and tells the clients of a steered one: the
// prompt of a turn tells them itself.
func (r *runner) went(it *item, steered bool) {
	r.items = slices.DeleteFunc(r.items, func(other *item) bool { return other == it })
	r.inserted[it.id] = true
	if err := r.journal.Release(it.held); err != nil {
		r.log.Error("the journal still holds the job's ID, so a restart says that its result may be lost", "job", it.held, "error", err)
	}
	if steered {
		r.hub.Message(it.id, legionacp.ActorLegion, it.blocks)
	}
}
