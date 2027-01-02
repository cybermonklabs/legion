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
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type item struct {
	id        string
	jobs      []journal.Held
	blocks    []acp.ContentBlock
	untold    func() []acp.ContentBlock
	quiet     bool
	lost      bool
	cancelled bool
	told      bool
	asked     string
	sought    bool
	soon      bool
	absent    int
	tried     *turn
	idle      int
	passed    *turn
	held      bool
	// read is set when a turn that the model completed came after the text of the item went into the
	// conversation.
	read bool
}

func quietItem(job journal.Held) *item {
	text := StoppedNote + job.Name + ", so it does not run any more and gives no result."
	if job.State == journal.HeldWorkspace {
		text = job.Name
	}
	return &item{id: job.ID, jobs: []journal.Held{job}, blocks: []acp.ContentBlock{acp.TextBlock(text)}, quiet: true}
}

func (r *runner) cutTurn() error {
	opens := journal.Conversation{ID: r.settings.Conversation, Directory: r.settings.Directory}
	if known, _ := r.journal.Conversation(); !r.settings.CutTurn || opens.ID == "" || known.ID == opens.ID {
		return nil
	}
	return r.failure(r.journal.CutOff(opens))
}

func (r *runner) newWorkspace() error {
	made := r.settings.NewWorkspace.UTC().Format(time.RFC3339)
	note := journal.Held{ID: "workspace:" + made, State: journal.HeldWorkspace, Name: NewWorkspaceNote + made +
		". The files and commits that you had not pushed before are gone, whatever this conversation says of them. Look at what is there before you go on."}
	if r.settings.NewWorkspace.IsZero() {
		return nil
	}
	return r.note(note)
}

func (r *runner) podFilled() error {
	filled := r.settings.PodFilled
	note := journal.Held{ID: "pod-filled:" + filled.At.UTC().Format(time.RFC3339Nano), State: journal.HeldWorkspace}
	switch filled.What {
	case shimwire.PodFilledMemory:
		note.Name = podOutOfMemory
	case shimwire.PodFilledDisk:
		note.Name = podOutOfDisk
	default:
		return nil
	}
	return r.note(note)
}

const (
	podOutOfMemory = "Your pod ran out of memory and was ended. What filled it can be another role's work. " +
		"Run a heavy build or a whole test suite in CI or where your deployment's instructions say."
	podOutOfDisk = "Your pod used too much of its own disk and was ended. What filled it can be another role's work. " +
		"Keep large files under $TMPDIR, on the issue's volume."
)

func (r *runner) note(note journal.Held) error {
	if r.saved[note.ID] {
		return nil
	}
	if known, _ := r.journal.Conversation(); known.ID != r.settings.Conversation {
		opens := journal.Conversation{ID: r.settings.Conversation, Directory: r.settings.Directory}
		if err := r.failure(r.journal.SetConversation(opens)); err != nil {
			return err
		}
	} else if r.journal.Message(note.ID).State == journal.MessageStarted {
		return nil // It was taken back since, and the journal has what of it is still to be said.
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
	taskAgain := len(lost) > 0 && r.hasTask()
	r.anew = r.anew || taskAgain
	items = append(items, lostItem(lost, taskAgain)...)
	if last, _ := r.journal.LastEnd(); len(lost) == 0 && last.Question != "" && r.unasked(last.Question) {
		r.anew = true
		if last.About.Attempt != "" {
			r.waitsFor(last.About)
		}
		items = append(items, &item{id: last.Question, blocks: []acp.ContentBlock{acp.TextBlock(openPrompt + goOn(true))}})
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
		text += anew
	}
	return []*item{{id: jobs[len(jobs)-1].ID + ":lost", jobs: jobs, blocks: []acp.ContentBlock{acp.TextBlock(text)}, lost: true}}
}

func (r *runner) hold(jobs ...journal.Held) {
	if err := r.failure(r.journal.Hold(jobs...)); err != nil {
		r.log.Error("the journal does not hold these jobs, so a restart can lose their ends unsaid", "jobs", jobs, "error", err)
	}
}

func (r *runner) add(job Job) {
	if r.inserted[job.ID] || r.journal.Message(job.ID).State != journal.MessageUnknown || job.Quiet && !r.stoppedFromOutside(job.ID) ||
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
	if !job.Quiet {
		r.came()
	}
	it.jobs = []journal.Held{kept}
	r.hold(kept)
	r.items = append(r.items, it)
	r.notify()
}

func (r *runner) stillWaits(it *item) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Contains(r.items, it)
}

func (it *item) names(id string) bool {
	return slices.ContainsFunc(it.jobs, func(job journal.Held) bool { return job.ID == id })
}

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

func (r *runner) stoppedFromOutside(job string) bool {
	if slices.ContainsFunc(r.cancelled, func(held journal.Held) bool { return held.ID == job }) {
		return true
	}
	if r.turn != nil {
		return r.turn.stopped || r.turn.overdue != nil
	}
	last, _ := r.journal.LastWork()
	return last.Reason == launcherwire.EndReasonStopped
}

func (r *runner) addCancelled() {
	for _, waiting := range r.journal.Cancelled() {
		if !slices.ContainsFunc(r.items, func(it *item) bool { return it.id == waiting.Message }) {
			r.items = append(r.items, &item{id: waiting.Message, blocks: cancelledMessage(waiting), cancelled: true})
		}
	}
}

func (r *runner) unsaid(it *item) bool {
	t := r.unshown[it.id]
	return it.cancelled && !it.sought && r.journal.Message(it.id).State != journal.MessageStarted && (t == nil || len(t.took) == 0)
}

func (r *runner) cancelledWaits() bool {
	_, failing := r.journal.Retry()
	return !r.journal.Halted() && slices.ContainsFunc(r.items, func(it *item) bool {
		return r.unsaid(it) && (!failing || len(r.journal.Message(it.id).Sent) == 0)
	})
}

func (r *runner) unheard() []*item {
	r.mu.Lock()
	notes := slices.DeleteFunc(slices.Clone(r.items), func(it *item) bool {
		return !it.quiet || it.tried == nil || it.tried.answered()
	})
	r.mu.Unlock()
	return slices.DeleteFunc(notes, func(it *item) bool {
		_, shown, _ := r.shows(it.id, it.tried.conversation, []string{it.tried.id})
		return shown
	})
}

func (r *runner) before(t *turn, unheard []*item) []acp.ContentBlock {
	// Words before a command of the program would make it a prompt to the model. A text that begins with a path is a plain
	// message. Before the program has listed its commands, each text that begins with "/" counts as a command.
	if name := commandIn(t.blocks); t.kind == journal.KindCompact || r.commands[name] || r.commands == nil && name != "" {
		return nil
	}
	var items []*item
	var lines []string
	for _, it := range r.items {
		if it.quiet && (it.tried == nil || slices.Contains(unheard, it)) ||
			it.lost && !it.sought && r.journal.Message(it.id).State == journal.MessageUnknown {
			items, lines = append(items, it), append(lines, it.blocks[0].Text.Text)
		}
	}
	if len(items) == 0 && !slices.ContainsFunc(r.shells, r.unreported) {
		return nil
	}
	t.notes = items
	for _, it := range items {
		it.tried = t
		r.given(it, t, t.id, true)
	}
	if lines = append(lines, r.shellReports(t)...); len(lines) == 0 {
		return nil
	}
	return []acp.ContentBlock{acp.TextBlock(strings.Join(lines, "\n"))}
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
	if r.session == nil || r.closing || r.rewinding {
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
			if last, _ := r.journal.LastWork(); it.untold != nil && t == nil && it.asked != last.Turn {
				it.asked = last.Turn
				return func() { r.startFor(it) }
			}
		case it.sought, t != nil && t.message == it.id, t == nil && it.cancelled:
		case len(message.Sent) > 0 && it.absent != r.steps:
			r.seek(it, func() bool { return r.settled(it) })
		case it.quiet, message.State == journal.MessageStopped, t != nil && it.passed == t:
		case it.held:
		case r.starts(it):
			return func() { r.startFor(it) }
		case r.asksLater(it): // The verdict on the turn that runs takes the place of this question.
		case it.untold == nil && t != nil && t.kind == journal.KindWork && t.sent && t.asked && t.ending == nil && !t.stopped && t.overdue == nil:
			// A turn that has not asked the model is no work yet, such as a command that the program answers itself: a word
			// steered into it would start work, and only starts decides that.
			session := r.session
			r.steering++
			return func() { r.steer(it, t, session) }
		}
	}
	return nil
}

func (r *runner) starts(it *item) bool {
	retry, _ := r.journal.Retry()
	return r.session != nil && !r.closing && r.free() && !r.owes() && retry.Failures == 0 && !(it.lost && r.journal.Halted())
}

func (r *runner) startFor(it *item) {
	blocks := it.blocks
	if it.untold != nil {
		blocks = it.untold()
	}
	r.mu.Lock()
	var err error
	switch {
	case !slices.Contains(r.items, it): // A later turn took a waiting question back.
	case len(blocks) == 0, r.asksLater(it) && r.reported():
		r.went(it)
	case it.told, it.sought, !slices.Contains(r.items, it):
	case r.starts(it):
		it.blocks = blocks
		err = r.begin(journal.KindWork, it.id, blocks)
		if errors.Is(err, ErrAdmissionClosed) {
			it.held, err = true, nil
		}
	}
	r.mu.Unlock()
	if err != nil {
		r.log.Error("the turn for the end of a job did not start", "job", it.id, "error", err)
		_ = backoff.Sleep(r.life, retryDelay)
	}
}

func (r *runner) steer(it *item, t *turn, session *acpclient.Session) {
	defer func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.steering--
		r.notify()
	}()
	if r.holds(it) {
		return
	}
	sent, err := r.journal.Into(t.id, it.id, legionacp.ActorLegion, r.program.Size(it.blocks))
	switch err := r.failure(err); {
	case errors.Is(err, journal.ErrNotOpen):
		return
	case err != nil:
		r.log.Error("the journal does not say that the end of a job goes into a turn, so it waits", "job", it.id, "turn", t.id, "error", err)
		_ = backoff.Sleep(r.life, retryDelay)
		return
	}
	r.mu.Lock()
	r.gave[sent] = t
	r.sends(sent, nil, it.blocks)
	r.mu.Unlock()
	err = session.Steer(r.life, it.blocks, map[string]any{legionacp.KeyMessageID: sent})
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
	r.given(it, t, sent, inside)
}

func (r *runner) given(it *item, t *turn, sent string, inside bool) {
	r.hub.Message(acphub.Message{ID: it.id, Actor: legionacp.ActorLegion, Blocks: it.blocks})
	it.soon = inside
	went, note, ended := time.Now(), sent == t.id, time.Time{}
	r.seek(it, func() bool {
		over := !t.runs()
		if over && ended.IsZero() {
			ended = time.Now()
		}
		shown, there, read := r.shows(it.id, t.conversation, []string{sent})
		if !there && !(over && note && t.answered()) {
			return over && read && inside && time.Since(ended) >= latestRow && r.notIn(it)
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if there && !r.prove(it.id, nil, r.lineOf(t, note, shown, went)) {
			return false
		}
		r.went(it)
		if !there {
			r.hub.MessageState(it.id, legionacp.MessageSaved)
		}
		return true
	})
}

func (r *runner) lineOf(t *turn, note bool, shown Shown, went time.Time) written {
	line := r.partOf(shown, t.blocks)
	if note && line.Message != "" {
		line.Block, line.Blocks = line.Block-1, 1
	}
	line.At = went
	return line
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

func (r *runner) seek(it *item, look func() bool) {
	it.sought = true
	r.watchers.Go(func() {
		for wait := firstLook; r.stillWaits(it) && !look(); wait = min(2*wait, slowestLook) {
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
	r.release(it)
}

// release drops what the journal holds of an item, so that a later start of the launcher does not say it. What a note
// said comes again when its message is taken back.
func (r *runner) release(it *item) {
	var ids []string
	for _, job := range it.jobs {
		ids = append(ids, job.ID)
	}
	save := func() error { return r.journal.Release(ids...) }
	if it.quiet || it.lost {
		told := journal.Told{Message: it.id, Jobs: it.jobs}
		if it.tried != nil {
			told.Prompt = it.tried.message
		}
		save = func() error { return r.journal.Tell(told) }
	}
	if err := r.failure(save()); err != nil {
		r.log.Error("the journal still holds the job, so a restart says that its result may be lost", "job", it.id, "error", err)
	}
}

// readItems notes, at the end of a turn that the model completed, each item whose text the conversation has:
// the model has read it. The runner holds r.mu.
func (r *runner) readItems(ending journal.Ending) {
	if ending.Reason != launcherwire.EndReasonCompleted {
		return
	}
	for _, it := range r.items {
		if it.told || r.journal.Message(it.id).State == journal.MessageStarted {
			it.read = true
		}
	}
}

func (r *runner) forget(it *item) {
	r.items = slices.DeleteFunc(r.items, func(other *item) bool { return other == it })
	for _, job := range it.jobs {
		r.inserted[job.ID] = true
	}
	delete(r.unshown, it.id)
}
