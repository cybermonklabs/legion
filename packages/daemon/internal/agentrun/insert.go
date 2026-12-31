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
	"github.com/sjawhar/legion/daemon/internal/acphub"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/backoff"
)

// item is what goes into the conversation like a message, without a request on the agent's socket: the end
// of a background job (Signal.Ended). The turn of a prompt that runs takes it with a steer. Else it starts
// a turn of its own, unless the journal counts failed turns in a row: then the launcher's new try, or the
// next turn that another starts, takes it. A quiet item goes before the next prompt.
//
// The journal holds the jobs of an item until the conversation on the disk shows it, because the program's
// own answer says only that it will take it. Until then the item stays here, and goes in again when the
// conversation surely does not show it. A turn that the model answered is proof enough: it had the prompt,
// also when the conversation shows it in another way. Where only the program has the result (Job.Untold),
// the item then stays until the model has that too, but starts no other turn.
//
// A program can write an item that a turn takes at the very end of it, and ask the model nothing more. So the journal
// has it as one that went into the turn before the program gets it. The item goes when the conversation has it, and from
// then on the journal has it as unread (readUnread).
//
// A program that dies takes with it the jobs that ran and the results that only it had, and a launcher that
// dies also the results that it held. One item then names all these jobs. Those that a person's stop ended
// keep their own. When one of them went into a turn, and the launcher died before it found the line, the conversation can
// have it as unread. Then the turn of the item is the one that points to each unread message.
type item struct {
	id     string
	jobs   []journal.Held
	blocks []acp.ContentBlock
	untold func() []acp.ContentBlock
	quiet  bool
	// unread is set when the conversation can have the end of one of these jobs, and the model did not read it.
	unread bool
	// told is set when the model has the text of the item.
	told bool
	// asked is the last turn after which the runner asked untold again.
	asked string
	// sought is set while a goroutine looks for the item in the conversation.
	sought bool
	// soon is set while that look ends with the turn that took the item. The look for an item's own prompt can last as long
	// as the launcher.
	soon bool
	// absent is the last window of the item's own turn that surely does not show it.
	absent journal.Window
	// passed is a turn that did not take the item.
	passed *turn
}

func quietItem(job journal.Held) *item {
	text := StoppedNote + job.Name + ", so it does not run any more and gives no result."
	return &item{id: job.ID, jobs: []journal.Held{job}, blocks: []acp.ContentBlock{acp.TextBlock(text)}, quiet: true}
}

// heldItems gives the items for what the journal holds from an earlier launcher.
func (r *runner) heldItems() []*item {
	var items []*item
	var lost []journal.Held
	for _, job := range r.journal.Held() {
		switch {
		case job.State == journal.HeldStopped:
			items = append(items, quietItem(job))
		case job.State == journal.HeldEnded && r.journal.Message(job.ID).State == journal.MessageStarted:
			items = append(items, &item{id: job.ID, jobs: []journal.Held{job}})
		case job.State == journal.HeldRuns:
			lost = append(lost, r.cutOff(job)...)
		default:
			lost = append(lost, job)
		}
	}
	for _, it := range lostItem(lost, r.hasTask()) {
		if it.unread = slices.ContainsFunc(lost, func(job journal.Held) bool { return r.journal.Message(job.ID).Into }); it.unread {
			it.blocks = []acp.ContentBlock{acp.TextBlock(unreadNote + "\n\n" + it.blocks[0].Text.Text)}
		}
		items = append(items, it)
	}
	return items
}

// cutOff keeps these jobs, which ran when the program died, until the agent knows of it.
func (r *runner) cutOff(jobs ...journal.Held) []journal.Held {
	jobs = slices.Clone(jobs)
	for i := range jobs {
		jobs[i].State = journal.HeldCut
	}
	r.hold(jobs...)
	return jobs
}

// lostItem gives one item for all these jobs, whose results are gone. A command can outlive the program that
// started it. An agent whose launcher started again has no launch until it asks for its task again.
func lostItem(jobs []journal.Held, taskAgain bool) []*item {
	if len(jobs) == 0 {
		return nil
	}
	var ran, ended string
	for _, job := range jobs {
		if job.State == journal.HeldCut {
			ran += "\n- " + job.Name
		} else {
			ended += "\n- " + job.Name
		}
	}
	text := "The program that runs you ended, and was started again."
	if ran != "" {
		text += "\n\nThese background jobs of yours still ran then. Their results are not known, and a command among them may still run:\n" + ran
	}
	if ended != "" {
		text += "\n\nThese background jobs of yours had ended before, and their results may not have reached you:\n" + ended
	}
	text += "\n\nLook at what each job did before you start it again."
	if taskAgain {
		text += goOn(true)
	}
	return []*item{{id: jobs[len(jobs)-1].ID + ":lost", jobs: jobs, blocks: []acp.ContentBlock{acp.TextBlock(text)}}}
}

func (r *runner) hold(jobs ...journal.Held) {
	if err := r.failure(r.journal.Hold(jobs...)); err != nil {
		r.log.Error("the journal does not hold these jobs, so a restart can lose their ends unsaid", "jobs", jobs, "error", err)
	}
}

// add keeps the end of a job until it is in the conversation. The runner holds r.mu.
func (r *runner) add(job Job) {
	if r.inserted[job.ID] || r.journal.Message(job.ID).State != journal.MessageUnknown || job.Quiet && !r.personStopped() ||
		slices.ContainsFunc(r.items, func(it *item) bool { return it.names(job.ID) }) {
		return
	}
	kept := journal.Held{ID: job.ID, Name: job.Name, State: journal.HeldEnded}
	it := &item{id: job.ID, blocks: job.Blocks, untold: job.Untold}
	switch {
	case job.Quiet:
		kept.State = journal.HeldStopped
		it = quietItem(kept)
	case job.Untold != nil:
		kept.State = journal.HeldUntold
	}
	it.jobs = []journal.Held{kept}
	r.hold(kept)
	r.items = append(r.items, it)
	r.notify()
}

func (it *item) names(id string) bool {
	return slices.ContainsFunc(it.jobs, func(job journal.Held) bool { return job.ID == id })
}

// runsOn keeps the jobs that run on after their turn in the journal, and never one that ends in its turn.
func (r *runner) runsOn() {
	r.mu.Lock()
	defer r.mu.Unlock()
	jobs := running(r.program.Background())
	if slices.Equal(jobs, r.running) {
		return
	}
	r.running = jobs
	if r.turn == nil {
		r.saveRunning()
	}
}

func running(jobs []Job) (held []journal.Held) {
	for _, job := range jobs {
		state := journal.HeldRuns
		if job.Blocks != nil {
			state = journal.HeldEnded
		}
		held = append(held, journal.Held{ID: job.ID, Name: job.Name, State: state})
	}
	return held
}

func (r *runner) saveRunning() {
	if err := r.failure(r.journal.Runs(r.running)); err != nil {
		r.log.Error("the journal does not have the jobs that run, so a restart can lose them unsaid", "jobs", r.running, "error", err)
	}
}

// lose puts one item in the place of all that the program took with it when it died.
func (r *runner) lose(items []*item) {
	gone := slices.DeleteFunc(items, func(it *item) bool { return it.untold == nil || len(it.untold()) == 0 })
	r.mu.Lock()
	defer r.mu.Unlock()
	lost := r.cut
	r.cut, r.dead = nil, false
	for _, it := range gone {
		lost = append(lost, it.jobs...)
		r.forget(it)
	}
	r.items = append(r.items, lostItem(lost, false)...)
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
	if r.session == nil || r.closing {
		return nil
	}
	items := slices.Clone(r.items)
	if r.dead {
		return func() { r.lose(items) }
	}
	for _, it := range items {
		t, message := r.turn, r.journal.Message(it.id)
		if message.State == journal.MessageStarted {
			r.told(it)
		}
		switch {
		case it.told:
			if last, _ := r.journal.LastEnd(); it.untold != nil && t == nil && it.asked != last.Turn {
				it.asked = last.Turn
				return func() { r.startFor(it) }
			}
		case it.sought, t != nil && t.message == it.id:
		case message.Window != it.absent:
			r.seek(it, func() bool { return r.settled(it) })
		case it.quiet, message.State == journal.MessageStopped, t != nil && it.passed == t:
		case r.startsFor(it):
			return func() { r.startFor(it) }
		case it.untold == nil && t != nil && t.kind == journal.KindWork && t.sent && t.ending == nil && !t.stopped:
			session := r.session
			return func() { r.steer(it, t, session) }
		}
	}
	return nil
}

// startsFor says whether the runner may start a turn for this item now. After a failure for good only an unread item gets
// one, and gets it once. A stop that holds back the turn for unread messages holds back this item too.
func (r *runner) startsFor(it *item) bool {
	if r.session == nil || r.closing || !r.free() || r.owes() || it.unread && r.journal.Halted() {
		return false
	}
	retry, _ := r.journal.Retry()
	return retry.Failures == 0 || it.unread && !r.triesAgain() && r.journal.Message(it.id).Window == journal.Window{}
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
	case it.told:
	case r.startsFor(it):
		it.blocks = blocks
		kind := journal.KindWork
		if it.unread {
			kind = journal.KindPointing
		}
		err = r.begin(kind, it.id, blocks)
	}
	r.mu.Unlock()
	if err != nil {
		r.log.Error("the turn for the end of a job did not start", "job", it.id, "error", err)
		_ = backoff.Sleep(r.life, retryDelay)
	}
}

// steer puts the item into the turn of a prompt that runs. When the journal cannot say so first, it does not go.
func (r *runner) steer(it *item, t *turn, session *acpclient.Session) {
	switch err := r.failure(r.journal.Into(t.id, it.id)); {
	case errors.Is(err, journal.ErrNotOpen):
		return
	case err != nil:
		r.log.Error("the journal does not say that the end of a job goes into a turn, so it waits", "job", it.id, "turn", t.id, "error", err)
		_ = backoff.Sleep(r.life, retryDelay)
		return
	}
	since := time.Now().Add(-time.Millisecond)
	err := session.Steer(r.life, it.blocks, nil)
	r.mu.Lock()
	defer r.mu.Unlock()
	inside := !errors.Is(err, acpclient.ErrSteerStartedTurn)
	switch {
	case errors.Is(err, acpclient.ErrIdle), errors.Is(err, acpclient.ErrNoSteering), errors.Is(err, acpclient.ErrSteerRefused):
		it.passed = t
		r.notIn(it)
		return
	case err != nil && inside:
		r.log.Warn("the program did not say whether it took the end of a job", "job", it.id, "error", err)
	}
	r.given(it, t, Sought{Blocks: it.blocks, Since: since}, inside)
}

// given tells the clients of an item that the program got in this turn, and looks for it. When it went
// inside the turn, the end of the turn without it says that it is not in the conversation. When the conversation
// has it, it is unread like a message of a client (readUnread), and the launcher lets go of the job.
func (r *runner) given(it *item, t *turn, sought Sought, inside bool) {
	r.hub.Message(acphub.Message{ID: it.id, Actor: legionacp.ActorLegion, Blocks: it.blocks})
	turn := t.id
	if it.quiet {
		turn = ""
	}
	it.soon = inside
	r.seek(it, func() bool {
		over := !t.runs()
		shown, read := r.find(&sent{id: it.id, turn: turn, conversation: t.conversation, went: sought.Since.Add(time.Millisecond), note: it.quiet, sought: []Sought{sought}})
		if !shown && !(over && it.quiet && t.answered()) {
			return over && read && inside && r.notIn(it)
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		r.went(it)
		if !shown {
			r.hub.MessageState(it.id, legionacp.MessageSaved)
		}
		return true
	})
}

func (r *runner) notIn(it *item) bool {
	err := r.failure(r.journal.NotIn(it.id))
	if err != nil {
		r.log.Error("the journal does not say that the end of a job is not in the conversation", "job", it.id, "error", err)
	}
	return err == nil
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
		r.told(it)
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
		it.sought, it.soon = false, false
		r.notify()
		r.mu.Unlock()
	})
}

// told notes that the model has the text of an item, which can say only that a result is still to come.
func (r *runner) told(it *item) {
	it.told = true
	if it.untold == nil {
		r.went(it)
	}
}

// went lets go of an item that the model has, with the result.
func (r *runner) went(it *item) {
	r.forget(it)
	var ids []string
	for _, job := range it.jobs {
		ids = append(ids, job.ID)
	}
	if err := r.failure(r.journal.Release(ids...)); err != nil {
		r.log.Error("the journal still holds the job, so a restart says that its result may be lost", "job", it.id, "error", err)
	}
}

func (r *runner) forget(it *item) {
	r.items = slices.DeleteFunc(r.items, func(other *item) bool { return other == it })
	for _, job := range it.jobs {
		r.inserted[job.ID] = true
	}
	delete(r.unshown, it.id)
}
