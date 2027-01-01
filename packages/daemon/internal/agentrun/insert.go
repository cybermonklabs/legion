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

type item struct {
	id     string
	jobs   []journal.Held
	blocks []acp.ContentBlock
	untold func() []acp.ContentBlock
	quiet  bool
	unread bool
	told   bool
	asked  string
	sought bool
	soon   bool
	absent journal.Window
	tried  *turn
	idle   int
	passed *turn
}

func quietItem(job journal.Held) *item {
	text := StoppedNote + job.Name + ", so it does not run any more and gives no result."
	if job.State == journal.HeldWorkspace {
		text = job.Name
	}
	return &item{id: job.ID, jobs: []journal.Held{job}, blocks: []acp.ContentBlock{acp.TextBlock(text)}, quiet: true}
}

func (r *runner) newWorkspace() error {
	made := r.settings.NewWorkspace.UTC().Format(time.RFC3339)
	note := journal.Held{ID: "workspace:" + made, State: journal.HeldWorkspace, Name: NewWorkspaceNote + made +
		". The files and commits that you had not pushed before are gone, whatever this conversation says of them. Look at what is there before you go on."}
	if r.settings.NewWorkspace.IsZero() || r.saved[note.ID] {
		return nil
	}
	if known, _ := r.journal.Conversation(); known.ID != r.settings.Conversation {
		opens := journal.Conversation{ID: r.settings.Conversation, Directory: r.settings.Directory}
		if err := r.failure(r.journal.SetConversation(opens)); err != nil {
			return err
		}
	}
	return r.failure(r.journal.Hold(note))
}

func (r *runner) heldItems() []*item {
	var items []*item
	var lost []journal.Held
	for _, job := range r.journal.Held() {
		switch {
		case job.State == journal.HeldStopped, job.State == journal.HeldWorkspace:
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

func (r *runner) cutOff(jobs ...journal.Held) []journal.Held {
	jobs = slices.Clone(jobs)
	for i := range jobs {
		jobs[i].State = journal.HeldCut
	}
	r.hold(jobs...)
	return jobs
}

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

func (r *runner) personStopped() bool {
	if r.turn != nil {
		return r.turn.stopped
	}
	last, _ := r.journal.LastEnd()
	return last.Reason == launcherwire.EndReasonStopped
}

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
	t.notes = quiet
	for _, it := range quiet {
		r.given(it, t, Sought{Blocks: note, More: true, Since: time.Now().Add(-time.Millisecond)}, true)
	}
	return note
}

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

func (r *runner) startsFor(it *item) bool {
	if r.session == nil || r.closing || !r.free() || r.owes() || it.unread && r.journal.Halted() {
		return false
	}
	retry, _ := r.journal.Retry()
	return retry.Failures == 0 || it.unread && !r.triesAgain() && r.journal.Message(it.id).Window == journal.Window{}
}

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
	if it.tried != t {
		it.tried, it.idle = t, 0
	}
	switch {
	case errors.Is(err, acpclient.ErrIdle) && it.idle < missedLooks:
		r.notIn(it)
		it.idle++
		looks := it.idle
		r.seek(it, func() bool { looks--; return looks < 0 })
		return
	case errors.Is(err, acpclient.ErrIdle), errors.Is(err, acpclient.ErrNoSteering), errors.Is(err, acpclient.ErrSteerRefused):
		it.passed = t
		r.notIn(it)
		return
	case err != nil && inside:
		r.log.Warn("the program did not say whether it took the end of a job", "job", it.id, "error", err)
	}
	r.given(it, t, Sought{Blocks: it.blocks, Since: since}, inside)
}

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
		if slices.Contains(r.items, it) {
			r.went(it)
		}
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

func (t *turn) answered() bool { return t.ending.Reason == launcherwire.EndReasonCompleted }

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

func (r *runner) told(it *item) {
	it.told = true
	if it.untold == nil {
		r.went(it)
	}
}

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
