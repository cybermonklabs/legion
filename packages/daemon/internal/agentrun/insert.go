package agentrun

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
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
// next turn that another starts, takes it. A quiet item goes before the next prompt, and so does a result that
// waits because a person stopped the last turn.
//
// The journal holds the jobs of an item until the conversation on the disk shows it, because the program's
// own answer says only that it will take it. Until then the item stays here, and goes in again when the
// conversation surely does not show it. A turn that the model answered is proof enough: it had the prompt,
// also when the conversation shows it in another way. Where only the program has the result (Job.Untold),
// the item then stays until the model has that too, but starts no other turn.
//
// A program can write an item that a turn takes at the very end of it, and ask the model nothing more. So such
// an item stays until a request to the model came after it. When no other turn brings one, the item starts a
// turn that points to it.
//
// A program that dies takes with it the jobs that ran and the results that only it had, and a launcher that
// dies also the results that it held, except one that waits for the next turn after a person's stop. One item
// then names all these jobs. Those that a person's stop ended keep their own.
type item struct {
	id     string
	jobs   []journal.Held
	blocks []acp.ContentBlock
	untold func() []acp.ContentBlock
	quiet  bool
	// told is set when the model has the text of the item.
	told bool
	// asked is the last turn after which the runner asked untold again.
	asked string
	// sought is set while a goroutine looks for the item in the conversation.
	sought bool
	// absent is runner.steps before the last look that found the item surely not there.
	absent int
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
		case job.Result != "":
			items = append(items, &item{id: job.ID, jobs: []journal.Held{job}, blocks: []acp.ContentBlock{acp.TextBlock(job.Result)}})
		case job.State == journal.HeldRuns:
			lost = append(lost, r.cutOff(job)...)
		default:
			lost = append(lost, job)
		}
	}
	// A turn that was open at the death is the last one, and recover has not ended it yet.
	open, found := r.journal.OpenTurn()
	stopped := open.Stopped || open.Settled || !found && r.personStopped()
	return append(items, lostItem(lost, r.hasTask(), stopped)...)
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
// started it. An agent whose launcher started again has no launch until it asks for its task again. After a stop the agent
// hears of its jobs too, and must not take that for a request to go on.
func lostItem(jobs []journal.Held, taskAgain, stopped bool) []*item {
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
	switch {
	case taskAgain && !stopped:
		text += goOn(true)
	case taskAgain:
		text += anew
	}
	if stopped {
		text += "\n\nYour work had been stopped on purpose. Do not go on with it. Say what you know of these jobs. After that, do only what a message that came after the stop asks for."
	}
	return []*item{{id: jobs[len(jobs)-1].ID + ":lost", jobs: jobs, blocks: []acp.ContentBlock{acp.TextBlock(text)}}}
}

func (r *runner) hold(jobs ...journal.Held) bool {
	err := r.failure(r.journal.Hold(jobs...))
	if err != nil {
		r.log.Error("the journal does not hold these jobs, so a restart can lose their ends unsaid", "jobs", jobs, "error", err)
	}
	return err == nil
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

// runsOn takes over which jobs the program lists now, and says whether that changed something. A turn that the program
// began can wait for the journal. Until that has it, each job stays, because the turn can be the one with its result.
func (r *runner) runsOn(listed []journal.Held) (changed bool) {
	jobs := slices.Clone(listed)
	r.listed = listed
	if len(r.queue) > 0 {
		for _, job := range r.running {
			if !slices.ContainsFunc(jobs, func(runs journal.Held) bool { return runs.ID == job.ID }) {
				jobs = append(jobs, job)
			}
		}
	}
	changed = !slices.Equal(jobs, r.running)
	r.running = jobs
	return changed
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

// saveRunning puts the jobs that run into the journal. In the turn of a prompt it waits for the end: a job that starts
// and ends there writes nothing. A turn of the program can begin before the model has the result of a job.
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
	r.items = append(r.items, lostItem(lost, false, r.personStopped())...)
}

// personStopped says whether a person stopped the turn that runs, or else the last one.
func (r *runner) personStopped() bool {
	if r.turn != nil {
		return r.turn.stopped
	}
	last, _ := r.journal.LastEnd()
	return last.Reason == launcherwire.EndReasonStopped
}

// before gives the text of the quiet items, and of the results that waited after a person's stop, that goes
// before the prompt of this turn. A program reads a command, such as /compact, only at the start of a prompt,
// so none goes before one. The journal has it that a note goes before this prompt, or none does. The runner holds r.mu.
func (r *runner) before(t *turn) []acp.ContentBlock {
	if len(t.blocks) > 0 && t.blocks[0].Text != nil && strings.HasPrefix(strings.TrimSpace(t.blocks[0].Text.Text), "/") {
		return nil
	}
	var items []*item
	var lines []string
	for _, it := range r.items {
		switch {
		case it.sought:
		case it.quiet:
			items, lines = append(items, it), append(lines, it.blocks[0].Text.Text)
		case r.rests() && it.result() != "" && r.journal.Message(it.id).State == journal.MessageUnknown:
			items, lines = append(items, it), append(lines, UnreadNote+it.result())
		}
	}
	if len(items) == 0 {
		return nil
	}
	if err := r.failure(r.journal.Note()); err != nil {
		r.log.Error("the journal does not say that a note goes before this prompt, so the next one takes it", "turn", t.id, "error", err)
		return nil
	}
	note := []acp.ContentBlock{acp.TextBlock(strings.Join(lines, "\n"))}
	for _, it := range items {
		r.given(it, t, t.id, true)
	}
	return note
}

// lost says whether the item names the jobs that a death took (lostItem).
func (it *item) lost() bool { return it.id != it.jobs[0].ID }

// result gives the text of a result that the launcher holds, and nothing for each other item.
func (it *item) result() string {
	if job := it.jobs[0]; it.untold != nil || it.lost() || job.State != journal.HeldEnded || len(it.blocks) != 1 || it.blocks[0].Text == nil {
		return ""
	}
	return it.blocks[0].Text.Text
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
		if r.free() && r.rests() {
			r.keepResult(it)
		}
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
		case len(message.Sent) > 0 && it.absent != r.steps:
			r.seek(it, func() bool { return r.settled(it) })
		case it.quiet, message.State == journal.MessageStopped, t != nil && it.passed == t:
		case r.starts(it):
			return func() { r.startFor(it) }
		case it.untold == nil && t != nil && t.kind == journal.KindWork && t.sent && t.ending == nil && !t.stopped:
			session := r.session
			return func() { r.steer(it, t, session) }
		}
	}
	return nil
}

// starts says whether the runner may start a turn for an item now. After a person's stop the agent hears at once only of
// the jobs that a death took.
func (r *runner) starts(it *item) bool {
	retry, _ := r.journal.Retry()
	return r.session != nil && !r.closing && r.free() && !r.owes() && retry.Failures == 0 && (it.lost() || !r.rests())
}

// rests says whether a person stopped the last turn that ended. The agent then waits for a turn that begins for
// another reason than the end of a job. A cancel by the controller is no such wish.
func (r *runner) rests() bool {
	last, _ := r.journal.LastEnd()
	return last.Reason == launcherwire.EndReasonStopped && !last.Cancelled
}

// keepResult puts the result of a job into the journal. While the agent rests, the item can wait for hours, and the
// launcher can start again in that time.
func (r *runner) keepResult(it *item) {
	job := it.jobs[0]
	if job.Result != "" || it.result() == "" {
		return
	}
	if job.Result = it.result(); r.hold(job) {
		it.jobs[0] = job
	}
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
	case r.starts(it):
		it.blocks = blocks
		err = r.begin(journal.KindWork, it.id, blocks)
	}
	r.mu.Unlock()
	if err != nil {
		r.log.Error("the turn for the end of a job did not start", "job", it.id, "error", err)
		_ = backoff.Sleep(r.life, retryDelay)
	}
}

// steer puts the item into the turn of a prompt that runs. The journal does not have the ID: a launcher that starts
// again tells the agent that the result can be lost (heldItems).
func (r *runner) steer(it *item, t *turn, session *acpclient.Session) {
	sent := uuid.NewString()
	r.mu.Lock()
	r.gave[sent] = t
	r.mu.Unlock()
	err := session.Steer(r.life, it.blocks, map[string]any{legionacp.KeyMessageID: sent})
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
	r.given(it, t, sent, inside)
}

// given tells the clients of an item that the program got in this turn under this ID, and looks for it. When it went
// inside the turn, the end of the turn without it says that it is not in the conversation. When the conversation has
// it and a person stopped that turn or the last one, the next turn reads it, and none starts for it. An item under the
// ID of the turn is in the block before the turn's own prompt.
func (r *runner) given(it *item, t *turn, sent string, inside bool) {
	r.hub.Message(acphub.Message{ID: it.id, Actor: legionacp.ActorLegion, Blocks: it.blocks})
	went, note := time.Now(), sent == t.id
	r.seek(it, func() bool {
		over := !t.runs()
		r.mu.Lock()
		steps, rests := r.steps, r.rests()
		r.mu.Unlock()
		shown, there, read := r.shows(it.id, t.conversation, []string{sent})
		saved := there && (shown.Read || note || !inside || over && rests)
		if saved || over && note && t.answered() {
			blocks := it.blocks
			if note {
				blocks = t.blocks
			}
			line := r.partOf(shown, blocks)
			if note && line.Message != "" {
				line.Block, line.Blocks = line.Block-1, 1
			}
			line.At = went
			r.mu.Lock()
			defer r.mu.Unlock()
			if saved && !r.prove(it.id, nil, line) {
				return false
			}
			r.went(it)
			if !saved {
				r.hub.MessageState(it.id, legionacp.MessageSaved)
			}
			return true
		}
		return over && read && inside && (!there || r.pointTo(it, steps))
	})
}

// pointTo starts a turn that points to an item, because the conversation shows it and the model did not see it.
// While another turn runs or is due, it says no: the first request of that turn has the item too. So it does when
// a turn began or ended since the look at the conversation.
func (r *runner) pointTo(it *item, steps int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.starts(it) || r.steps != steps {
		return false
	}
	blocks := unreadPrompt()
	if err := r.begin(journal.KindWork, it.id, blocks); err != nil {
		r.log.Error("the turn for the end of a job did not start", "job", it.id, "error", err)
		return false
	}
	it.blocks = blocks
	return true
}

func unreadPrompt() []acp.ContentBlock {
	return []acp.ContentBlock{acp.TextBlock("What came in before this message, at the very end of your turn, you have not read yet. Read it now, and go on.")}
}

// answered says whether the model answered the prompt of this turn, which is over. The model had the
// prompt then, also when the conversation shows it in another way than the runner gave it. Without this
// rule such an item would start one turn after the other.
func (t *turn) answered() bool { return t.ending.Reason == launcherwire.EndReasonCompleted }

// settled says whether the item's own turn gave it to the model, or surely did not.
func (r *runner) settled(it *item) bool {
	if r.journal.Message(it.id).State == journal.MessageStarted {
		return true
	}
	r.mu.Lock()
	steps := r.steps
	r.mu.Unlock()
	if !r.absent(it.id) {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	it.absent = steps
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
		it.sought = false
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
