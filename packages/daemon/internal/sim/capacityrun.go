package sim

import (
	"cmp"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This file is a capacity run's queue (Options.Capacity): its copies, each a queue entry of its
// own under a handle below zero, which touches no issue of the window; the transitions that remove
// a copy, each keeping its own cause; the re-entry of a removed copy; the conflict questions of
// its groups; and the job model that ends each group, all on the run's own clock.

// passCapacity is a recorded fact of a capacity run's own (capacityWake): a copy's ready arrival,
// an offer of one of its stays, a source push or a source's recorded dequeue that removes it, a
// recorded group of a recorded_schedule copy, and a change of a queue's settings the record shows
// in the span. passJobs is a wake the job model asked for, and passCheckDeadline a group's check
// deadline. They come after the work's own ends and ready marks of their instant and before the
// merge queue's own facts there, in that order (kindOrder), so the queue's step of that instant
// reads them, and a check the job model concludes at a deadline's instant is read before that
// deadline; the pass that follows one, where an entry of a pull request moved, is the merge
// queue's (PassMerge). passJump is a jump the rule read from the record's exit order, which stands
// at its application time after the queue's own facts of that instant, and so after every
// recorded stay event there; it changes nothing, since only a recorded_schedule run reads jumps
// and that mode makes no queue decision.
const (
	passCapacity      PassKind = "capacity"
	passJobs          PassKind = "jobs"
	passCheckDeadline PassKind = "check-deadline"
	passJump          PassKind = "jump"
)

// capacityWakeKind is what a fact of a capacity run's own is.
type capacityWakeKind int

const (
	wakeArrival capacityWakeKind = iota
	wakeOffer
	wakePush
	wakeDequeue
	wakeJobs
	wakeRecordedGroup
	wakeDeadline
	wakeSettings
	wakeJump
)

// capacityWake is one fact of a capacity run's own: its kind, the copy it is of, the stay it
// offers or dequeues (or whose recorded group it plays, or that jumped), the head a push moves the
// source to, the removal ordinal a dequeue stands for or the place of a recorded group in the
// record, the recorded group with whether this is its end, the simulated group whose check
// deadline it is, the settings version that comes into force, and the jump the rule read.
type capacityWake struct {
	kind     capacityWakeKind
	copy     *copyRun
	entry    *queueEntry
	head     string
	ordinal  int
	group    window.MergeGroup
	end      bool
	jobGroup string
	settings *window.QueueSettings
	jump     InferredJump
}

// jobsWake is every wake the job model asks for, which is of no copy.
var jobsWake = &capacityWake{kind: wakeJobs}

// capacityRun is what a run under capacity mode keeps beside its issues and queues: its input,
// the seed its keyed draws read, its report, its copies in arrival order and by handle, the pull
// requests they copy by repository, the answer to each conflict question and how often each was
// given again, each group the queue built for a copy, the place of the group_replaced record of
// each group not yet replaced by a new one, the group at the front of each repository's queue,
// the moments the job model asked to be woken at, the queues whose settings changed since their
// rule's last step, the copies one step of the merge rule let in and took out and the conflict
// questions it asked, and how many draws of each model it made, the job model's keyed draws by
// their kind. Of its records it keeps the place the next one takes, the records made since the
// first one whose payload a later transition completes (held, each such one's place in pending),
// which reach the run's readers once it is complete, the place of each copy's latest record of
// its queue (last), the tip of each queue's branch (tips), and the place of the last change to
// the groups the current step of a queue's rule made (stepChange, -1 for none).
type capacityRun struct {
	opts            CapacityOptions
	seed            uint64
	report          CapacityReport
	copies          []*copyRun
	byHandle        map[int]*copyRun
	selected        map[string]map[int]bool
	decided         map[string]bool
	reused          map[string]int
	groups          map[string]*groupRun
	replaced        map[string]*GroupRecord
	fronts          map[string]string
	jobWakes        map[int64]bool
	settingsChanged map[string]bool
	entered         []*queueEntry
	left            []leftEntry
	retainedLeft    []leftEntry
	asked           []askedConflict
	jobDraws        int
	kindDraws       map[DrawKind]int
	modelDraws      int
	waitDraws       int
	next            int
	held            []CapacityEvent
	pending         map[int]bool
	last            map[string]int
	tips            map[string]string
	stepChange      int
}

// askedConflict is the record of a conflict question one step of the merge rule asked, with how
// many of the step's group changes came before it.
type askedConflict struct {
	after  int
	record CapacityEvent
}

// groupRun is one group the queue built for a copy: its repository, the copy and stay, its
// members, the required checks the job model froze at its creation, the place of its creation
// record, whether its jobs resolved it with the place of the record that did, and whether the
// queue ended it.
type groupRun struct {
	repo     string
	copy     *copyRun
	stay     string
	members  []string
	checks   GroupChecks
	created  int
	resolved bool
	outcome  int
	ended    bool
}

// leftEntry is one copy's stay a step of the merge rule ended, and how.
type leftEntry struct {
	entry   *queueEntry
	outcome MergeOutcome
}

// copyRun is one arrival copy as the run runs it: its arrival, its handle, the source pull
// request and its source class, the source head it stands on now, the source's recorded removals
// and its terminal state at the window's end, how many stays it began and how many removals it
// had, the stay it stands in and the group the queue built it last, whether it is over (merged or
// abandoned for good), the input it lacked where its re-entry could not be decided, and the place
// of the record its next stay enters by: its ready arrival, then the end of the stay it re-enters
// after.
type copyRun struct {
	arrival    CapacityArrival
	handle     int
	source     *window.PullRequest
	class      SourceClass
	head       string
	removals   []sourceRemoval
	terminal   string
	terminalAt time.Time
	stays      int
	removed    int
	current    *queueEntry
	group      string
	over       bool
	incomplete string
	enter      int
}

// sourceRemoval is one recorded removal of a source pull request: the stay it ended, its class,
// and the source's next entry after it, the zero time for none.
type sourceRemoval struct {
	stay  window.QueueStay
	class raw.RemovalClass
	next  time.Time
}

// sourcePR is the copy's source_pr_id: its repository and number.
func (c *copyRun) sourcePR() string {
	return c.arrival.Repo + "#" + strconv.Itoa(c.arrival.PullRequest)
}

// simHead is the copy's simulated head, in a namespace of copies apart from every pull request's
// head: two copies of one source never share one, and a source push gives the copy a new one.
func (c *copyRun) simHead() string {
	return "copy:" + c.arrival.ID + "@" + c.head
}

// newCapacityRun reads a run's capacity input, which readCapacity accepted: each copy, in
// arrival order with its handle, its source and source class, its source's recorded removals from
// its ready second on and the source's terminal state at the window's end, the pull requests the
// copies are of, the predecessor links the copies drop, and whether the rule reads jumps. Copies
// that arrive at one moment stand in the order of their identities, two copies of one source in the
// order of their ordinals (copyOrdinal), so its tenth copy comes after its second.
func newCapacityRun(w window.Window, opts Options, rule CapacityRule) *capacityRun {
	c := &capacityRun{
		opts: *opts.Capacity, seed: opts.Seed,
		byHandle: map[int]*copyRun{}, selected: map[string]map[int]bool{}, decided: map[string]bool{},
		reused: map[string]int{}, groups: map[string]*groupRun{}, replaced: map[string]*GroupRecord{}, fronts: map[string]string{},
		jobWakes: map[int64]bool{}, settingsChanged: map[string]bool{}, kindDraws: map[DrawKind]int{},
		pending: map[int]bool{}, last: map[string]int{}, tips: map[string]string{}, stepChange: -1,
	}
	c.report.Mode, c.report.Scenario = c.opts.Mode, c.opts.Scenario
	c.report.JumpInference.Enabled, c.report.JumpInference.Reason = rule.JumpInference(c.opts.Mode)
	c.report.Conflicts.ByReason = map[string]int{}
	c.report.Conflicts.BySource = map[ConflictSource]int{}
	arrivals := slices.Clone(c.opts.Arrivals)
	slices.SortStableFunc(arrivals, func(a, b CapacityArrival) int {
		if at := a.ReadyAt.Compare(b.ReadyAt); at != 0 {
			return at
		}
		if a.Repo == b.Repo && a.PullRequest == b.PullRequest {
			if ordinal := cmp.Compare(copyOrdinal(a.ID), copyOrdinal(b.ID)); ordinal != 0 {
				return ordinal
			}
		}
		return cmp.Compare(a.ID, b.ID)
	})
	end := w.End()
	for place, arrival := range arrivals {
		source := sourceOf(w, arrival)
		cp := &copyRun{
			arrival: arrival, handle: -(place + 1), source: source, class: sourceClassOf(source),
			head: arrival.Head, removals: sourceRemovals(source, arrival.ReadyAt),
		}
		cp.terminal, cp.terminalAt = sourceTerminal(source, end)
		c.copies = append(c.copies, cp)
		c.byHandle[cp.handle] = cp
		if c.selected[arrival.Repo] == nil {
			c.selected[arrival.Repo] = map[int]bool{}
		}
		c.selected[arrival.Repo][arrival.PullRequest] = true
		// A copy inherits no explicit merge order of its source's issue: each link is dropped,
		// and counted.
		if in := w.Issues[source.Issue]; in != nil {
			c.report.DroppedPredecessorLinks += len(in.Predecessors)
		}
	}
	c.report.ReEntry.Originals = map[string]map[SourceClass]map[raw.RemovalClass]int{}
	for repo := range c.selected {
		for class, byRemoval := range c.opts.ReEntry[repo] {
			if c.report.ReEntry.Originals[repo] == nil {
				c.report.ReEntry.Originals[repo] = map[SourceClass]map[raw.RemovalClass]int{}
			}
			counts := map[raw.RemovalClass]int{}
			for removal, waits := range byRemoval {
				counts[removal] = len(waits)
			}
			c.report.ReEntry.Originals[repo][class] = counts
		}
	}
	return c
}

// copyOrdinal is a copy's ordinal among the copies of its source, the number its identity ends in
// after its last slash (<repository>#<number>/<ordinal>, as an arrival manifest writes it), 0 for
// an identity that ends in none.
func copyOrdinal(id string) int {
	n, err := strconv.Atoi(id[strings.LastIndex(id, "/")+1:])
	if err != nil {
		return 0
	}
	return n
}

// sourceRemovals is each recorded removal of the source from its ready second on, in order: a
// stay that ended in no merge, with the source's next entry after it.
func sourceRemovals(pull *window.PullRequest, readyAt time.Time) []sourceRemoval {
	var out []sourceRemoval
	for at, stay := range pull.QueueStays {
		class := removalClass(stay.ExitCause)
		if stay.Entered.Before(readyAt) || stay.Merged || class == raw.RemovalMerged || stay.Exited.IsZero() {
			continue
		}
		removal := sourceRemoval{stay: stay, class: class}
		if at+1 < len(pull.QueueStays) {
			removal.next = pull.QueueStays[at+1].Entered
		}
		out = append(out, removal)
	}
	return out
}

// readCopies puts each copy's facts on the heap: its ready arrival, at the window's start for a
// copy carried in, and, in a simulated mode, each push of its source after the source's ready
// second, at the same offset from the copy's arrival, which is that ready second; a push before
// the window's start is the head the copy stands on there. A copy whose ready second falls at or
// after the run's end is outside the span: it arrives at no moment of the run, has no outcome in
// it, and the report names it. A recorded_schedule copy's stays are its source's own
// (readRecordedStays). Each change of a queue's settings the record shows in the span goes on the
// heap first, so it stands before every other fact of its instant (readSettingsChanges). The
// opening snapshot names the copies carried in, each with its source and the head it stands on
// there, and the recorded stays standing at the start. Before it, each reader of the run's records
// takes the run's start (EventSink.Begin), and the tip of each queue's branch is the recorded base
// commit in force at the start. The job model then begins its work of the run's start, apart from
// every group (JobModel.Begin): in a recorded_schedule run, the playback of the record's runs and
// jobs, where one is given.
func (r *run) readCopies() {
	c := r.capacity
	r.readSettingsChanges()
	snapshot := &SnapshotRecord{}
	for _, cp := range c.copies {
		at := cp.arrival.ReadyAt
		if !at.Before(r.end) {
			cp.over = true
			c.report.OutsideSpan = append(c.report.OutsideSpan, cp.arrival.ID)
			continue
		}
		carried := at.Before(r.w.From)
		if carried {
			at = r.w.From
		}
		r.schedule(event{at: at, kind: passCapacity, repo: cp.arrival.Repo, capacity: &capacityWake{kind: wakeArrival, copy: cp}})
		if c.opts.Mode == ModeRecordedSchedule {
			r.readRecordedStays(cp)
		} else {
			for _, head := range cp.source.Heads {
				switch {
				case !head.At.After(cp.arrival.ReadyAt) || head.SHA == cp.arrival.Head:
				case head.At.Before(r.w.From):
					cp.head = head.SHA
				default:
					r.schedule(event{at: head.At, kind: passCapacity, repo: cp.arrival.Repo, capacity: &capacityWake{kind: wakePush, copy: cp, head: head.SHA}})
				}
			}
		}
		if carried {
			snapshot.Copies = append(snapshot.Copies, SnapshotCopy{Copy: cp.arrival.ID, SourcePR: cp.sourcePR(), SourceHead: cp.head, SourceClass: cp.class,
				ReadyAt: cp.arrival.ReadyAt})
		}
	}
	for _, stay := range c.report.RetainedStays {
		if stay.Entered.Before(r.w.From) {
			snapshot.Stays = append(snapshot.Stays, stay)
		}
	}
	start := CapacityStart{JumpInference: c.report.JumpInference, DroppedPredecessorLinks: c.report.DroppedPredecessorLinks}
	for _, name := range r.repos {
		repo := r.w.Repositories[name]
		if repo == nil || r.queues[name] == nil {
			continue
		}
		version, id := r.settingsVersion(name, r.w.From)
		initial := InitialSettings{Repository: name, BaseBranch: cmp.Or(repo.BaseBranch, "main"), Version: id}
		if version != nil && version.Params != nil {
			initial.Params = new(*version.Params)
		}
		start.InitialSettings = append(start.InitialSettings, initial)
		c.tips[name] = repo.BaseSHA(r.bases.index(name, repo.BaseBranch).at(r.w.From))
	}
	for _, sink := range c.opts.Events {
		sink.Begin(start)
	}
	c.emit(CapacityEvent{Kind: EventOpeningSnapshot, At: r.w.From, Provenance: ProvenanceBoundary, Snapshot: snapshot})
	if c.opts.Jobs != nil {
		c.opts.Jobs.Begin(jobClock{run: r})
	}
}

// readSettingsChanges puts on the heap, at its own moment, each version of a queue's settings that
// the record shows coming into force inside the span: a version of the queue's base branch whose
// moment falls in [Window.From, end). A version with no moment, or one before the start, is the
// settings in force at the start, which no change of the span brings.
func (r *run) readSettingsChanges() {
	for _, name := range r.repos {
		repo := r.w.Repositories[name]
		if repo == nil || r.queues[name] == nil {
			continue
		}
		for i := range repo.QueueSettings {
			each := &repo.QueueSettings[i]
			if (each.Branch != "" && each.Branch != repo.BaseBranch) || each.From.IsZero() || each.From.Before(r.w.From) {
				continue
			}
			r.schedule(event{at: each.From, kind: passCapacity, repo: name, capacity: &capacityWake{kind: wakeSettings, settings: each}})
		}
	}
}

// settingsVersion is the version of a queue's settings in force at at, as queueSettings reads
// it, with its identity as the event-source manifest names a change of it, <repository>:<branch>@
// <its moment>, "start" standing for the moment of a version with none; nil and "" where no
// version is in force.
func (r *run) settingsVersion(name string, at time.Time) (*window.QueueSettings, string) {
	repo := r.w.Repositories[name]
	if repo == nil {
		return nil, ""
	}
	var version *window.QueueSettings
	for i := range repo.QueueSettings {
		each := &repo.QueueSettings[i]
		if (each.Branch != "" && each.Branch != repo.BaseBranch) || each.From.After(at) {
			continue
		}
		version = each
	}
	if version == nil {
		return nil, ""
	}
	moment := "start"
	if !version.From.IsZero() {
		moment = version.From.UTC().Format(time.RFC3339Nano)
	}
	return version, name + ":" + cmp.Or(version.Branch, repo.BaseBranch, "main") + "@" + moment
}

// settingsChange records a change of a queue's settings at the run's moment (settings_changed): the
// version in force just before it and the one that comes into force, each whole, nil where it holds
// no parameters, and the timing the record gives it; and the queue's next decision, which the step
// that follows at once makes, reads the settings in force after it.
func (r *run) settingsChange(name string, version *window.QueueSettings) bool {
	c := r.capacity
	repo := r.w.Repositories[name]
	record := &SettingsRecord{
		BaseBranch: cmp.Or(version.Branch, repo.BaseBranch, "main"), AppliedAt: r.now, Source: version.Source,
		SourceReadAt: version.ReadAt, UnchangedSince: version.UnchangedSince, TimingQuality: TimingUnknown,
	}
	_, record.Version = r.settingsVersion(name, r.now)
	if before, _ := r.settingsVersion(name, r.now.Add(-time.Nanosecond)); before != nil && before.Params != nil {
		old := *before.Params
		record.Old = &old
	}
	if version.Params != nil {
		params := *version.Params
		record.New = &params
	}
	switch {
	case version.Source == "history":
		// The history records the moment the settings changed.
		record.TimingQuality, record.KnownFrom, record.KnownTo = TimingExact, version.From, version.From
	case !version.UnchangedSince.IsZero() && !version.ReadAt.IsZero():
		record.TimingQuality, record.KnownFrom, record.KnownTo = TimingInterval, version.UnchangedSince, version.ReadAt
	}
	c.emit(CapacityEvent{Kind: EventSettingsChanged, At: r.now, RecordedAt: version.From, Provenance: ProvenanceRecorded, Repo: name, Source: record.Version,
		Settings: record})
	c.settingsChanged[name] = true
	return r.stepQueue(r.queues[name])
}

// readRecordedStays puts each recorded stay of a recorded_schedule copy's source from its ready
// second on before the queue at the moment the record shows it entering, played as the record
// shows it (QueueEntry.Playback); a stay standing at the window's start enters there.
func (r *run) readRecordedStays(cp *copyRun) {
	for _, stay := range cp.source.QueueStays {
		if stay.Entered.Before(cp.arrival.ReadyAt) || (!stay.Exited.IsZero() && !stay.Exited.After(r.w.From)) {
			continue
		}
		entry := r.newCopyEntry(cp)
		entry.playback = true
		entry.recEntered, entry.recExited, entry.merged, entry.cause = stay.Entered, stay.Exited, stay.Merged, stay.ExitCause
		at := stay.Entered
		if at.Before(r.w.From) {
			entry.standing, at = true, r.w.From
		}
		r.schedule(event{at: at, kind: passCapacity, repo: cp.arrival.Repo, capacity: &capacityWake{kind: wakeOffer, copy: cp, entry: entry}})
	}
}

// newCopyEntry is the copy's next stay: an entry of its own handle and no issue, so neither its
// entry nor its removal touches an issue of the window, with no wait of the queue signal.
func (r *run) newCopyEntry(cp *copyRun) *queueEntry {
	cp.stays++
	return &queueEntry{
		repo: cp.arrival.Repo, pullRequest: cp.handle, copy: cp,
		stayID: cp.arrival.ID + "/s" + strconv.Itoa(cp.stays), counted: true, wait: -1,
	}
}

// applyCapacity does what a fact of the capacity run's own says, and answers whether an entry of
// a pull request moved, which asks for a pass: a copy's moves touch no issue. A ready arrival is a
// recorded root, the record its first stay enters by. A source push that removes a standing copy,
// and a source's recorded dequeue that does, is played as the source's pull_request event
// (pr_event), a recorded root whose rule is the run's own (copySourcePush, copySourceDequeue), and
// the removal it makes names it as its cause.
func (r *run) applyCapacity(ev event) bool {
	c, wake := r.capacity, ev.capacity
	cp := wake.copy
	switch wake.kind {
	case wakeArrival:
		cp.enter = c.emit(CapacityEvent{
			Kind: EventReadyArrival, At: r.now, RecordedAt: cp.arrival.ReadyAt, Provenance: ProvenanceRecorded,
			Repo: cp.arrival.Repo, Copy: cp.arrival.ID, Source: cp.sourcePR() + "@" + cp.arrival.Head + "/ready",
			Arrival: &ArrivalRecord{
				SourcePR: cp.sourcePR(), SourceHead: cp.arrival.Head, SourceClass: cp.class,
				ReadyAt: cp.arrival.ReadyAt, ManifestEntry: cp.arrival.ID,
			},
		})
		if c.opts.Mode == ModeRecordedSchedule {
			return false
		}
		return r.offerEntry(r.newCopyEntry(cp))
	case wakeOffer:
		return r.offerEntry(wake.entry)
	case wakePush:
		cp.head = wake.head
		if cp.current == nil {
			return false
		}
		c.mark(cp, c.emit(CapacityEvent{
			Kind: EventPREvent, At: r.now, RecordedAt: r.now, Provenance: ProvenanceRecorded, Repo: cp.arrival.Repo, Copy: cp.arrival.ID,
			Source: cp.sourcePR() + "@" + wake.head + "/push",
			PR:     &PRRecord{SourcePR: cp.sourcePR(), Event: "pull_request", Action: "synchronize", SourceHead: wake.head, Rule: copySourcePush},
		}))
		return r.removeCopy(cp, raw.RemovalHeadPushed)
	case wakeDequeue:
		// The dequeue stands for the copy's removal of its ordinal in the stay it was armed in;
		// a copy that left that stay another way has had that removal.
		if cp.current != wake.entry || cp.removed+1 != wake.ordinal {
			return false
		}
		c.mark(cp, c.emit(CapacityEvent{
			Kind: EventPREvent, At: r.now, RecordedAt: cp.removals[wake.ordinal-1].stay.Exited, Provenance: ProvenanceRecorded,
			Repo: cp.arrival.Repo, Copy: cp.arrival.ID, Source: cp.sourcePR() + "/removal/" + strconv.Itoa(wake.ordinal),
			PR: &PRRecord{SourcePR: cp.sourcePR(), Event: "pull_request", Action: "dequeued", SourceHead: cp.head, Rule: copySourceDequeue},
		}))
		return r.removeCopy(cp, raw.RemovalDequeued)
	case wakeJobs:
		delete(c.jobWakes, ev.at.UnixNano())
		c.opts.Jobs.Wake(jobClock{run: r})
		return r.stepPending()
	case wakeDeadline:
		// A deadline acts only while the queue holds its group unresolved: a group the queue
		// replaced or removed since, or resolved, keeps no deadline.
		if g := c.groups[wake.jobGroup]; g == nil || g.resolved || g.ended {
			return false
		}
		c.opts.Jobs.Deadline(wake.jobGroup, jobClock{run: r})
		return r.stepPending()
	case wakeRecordedGroup:
		r.recordedGroup(wake)
	case wakeSettings:
		return r.settingsChange(ev.repo, wake.settings)
	case wakeJump:
		r.copyJumped(wake.entry, wake.jump)
	}
	return false
}

// removeCopy brings the removal of a standing copy, with its cause, to its queue's rule.
func (r *run) removeCopy(cp *copyRun, cause raw.RemovalClass) bool {
	queue := r.queues[cp.arrival.Repo]
	queue.removals = append(queue.removals, CopyRemoval{PullRequest: cp.handle, Cause: cause})
	return r.stepQueue(queue)
}

// stepPending asks the rule of each queue that the job model brought a resolution what the
// queue does now.
func (r *run) stepPending() bool {
	moved := false
	for _, name := range r.repos {
		if queue := r.queues[name]; queue.pending() {
			moved = r.stepQueue(queue) || moved
		}
	}
	return moved
}

// pending says whether the run's clock brought the queue a removal or a resolution its rule has
// not read yet.
func (q *queueRun) pending() bool {
	return len(q.removals) > 0 || len(q.resolutions) > 0
}

// queueCapacity is what the queue's rule reads under capacity mode at this step: what the run's
// clock brought it since its last step, and the run's answers to its copies' conflict questions.
func (r *run) queueCapacity(queue *queueRun) *QueueCapacity {
	queue.capacity = QueueCapacity{
		Mode: r.capacity.opts.Mode, Removals: queue.removals, Resolutions: queue.resolutions,
		SettingsChanged: r.capacity.settingsChanged[queue.repo], Conflicts: copyConflicts{run: r, repo: queue.repo},
	}
	return &queue.capacity
}

// capacityStep records what one step of the rule did to the copies of a queue, in its order:
// each copy that entered, with each jump the rule read of it put on the heap at this moment, to
// stand after every recorded stay event of the instant (passJump); each change to the groups,
// which starts or ends a group's jobs, with each conflict question in its place among them; the
// group that became the front of the queue, which the job model's holds wait for, told the record
// of the step's last change to the groups, which made it the front; and each copy's stay that
// ended, with its re-entry. The rule has read what the run's clock brought the queue, which the
// run lets go of.
func (r *run) capacityStep(queue *queueRun, step MergeStep) {
	c := r.capacity
	queue.removals, queue.resolutions = queue.removals[:0], queue.resolutions[:0]
	delete(c.settingsChanged, queue.repo)
	c.stepChange = -1
	for _, entry := range c.entered {
		if entry.copy == nil {
			r.retainedEntered(entry)
			continue
		}
		r.copyEntered(entry)
		for _, jump := range step.Jumps {
			if jump.PullRequest == entry.pullRequest {
				r.schedule(event{at: r.now, kind: passJump, repo: queue.repo, capacity: &capacityWake{kind: wakeJump, copy: entry.copy, entry: entry, jump: jump}})
			}
		}
	}
	c.entered = c.entered[:0]
	for _, each := range c.retainedLeft {
		r.retainedLeft(each.entry, each.outcome)
	}
	c.retainedLeft = c.retainedLeft[:0]
	asked := c.asked
	for place, change := range step.Groups {
		for ; len(asked) > 0 && asked[0].after <= place; asked = asked[1:] {
			c.emitAsked(asked[0].record)
		}
		r.groupChanged(queue, change)
	}
	for _, each := range asked {
		c.emitAsked(each.record)
	}
	c.asked = c.asked[:0]
	if step.Front != c.fronts[queue.repo] {
		c.fronts[queue.repo] = step.Front
		if g := c.groups[step.Front]; g != nil && !g.ended {
			c.opts.Jobs.GroupAtFront(step.Front, c.stepChange, jobClock{run: r})
		}
	}
	for _, each := range c.left {
		r.copyLeft(each.entry, each.outcome)
	}
	c.left = c.left[:0]
}

// retainedEntered records a retained recorded stay entering its queue as a recorded root, so any
// replacement or conflict question it causes names an emitted record of the stream.
func (r *run) retainedEntered(entry *queueEntry) {
	c := r.capacity
	pr := entry.repo + "#" + strconv.Itoa(entry.pullRequest)
	stayID := pr + "/stay@" + entry.recEntered.UTC().Format(time.RFC3339Nano)
	var head string
	class := SourceRest
	if pull := r.pullOf(entry.repo, entry.pullRequest); pull != nil {
		head, class = r.workHead(*pull, r.now), sourceClassOf(pull)
	}
	record := &StayRecord{
		Stay: stayID, SourcePR: pr, SourceHead: head, SourceClass: class, Priority: EntryPriority,
		SettingsFrom: r.settingsFrom(entry.repo),
	}
	_, record.SettingsVersion = r.settingsVersion(entry.repo, r.now)
	c.last[pr] = c.emit(CapacityEvent{
		Kind: EventQueueEntered, At: r.now, RecordedAt: entry.recEntered, Provenance: ProvenanceRecorded,
		Repo: entry.repo, Source: stayID, Stay: record,
	})
}

// retainedLeft records a retained recorded stay leaving its queue as a recorded root, emitted
// before the step's group changes so any group replacement or base-move check it triggers names it.
func (r *run) retainedLeft(entry *queueEntry, outcome MergeOutcome) {
	c := r.capacity
	pr := entry.repo + "#" + strconv.Itoa(entry.pullRequest)
	stayID := pr + "/stay@" + entry.recEntered.UTC().Format(time.RFC3339Nano)
	var head string
	class := SourceRest
	if pull := r.pullOf(entry.repo, entry.pullRequest); pull != nil {
		head, class = r.workHead(*pull, r.now), sourceClassOf(pull)
	}
	record := &StayRecord{
		Stay: stayID, SourcePR: pr, SourceHead: head, SourceClass: class,
		SettingsFrom: r.settingsFrom(entry.repo),
	}
	if outcome.Merged {
		record.Reason = OutcomeMerged
	} else {
		record.Reason = "removed"
		record.RunCause = removalClass(outcome.Cause)
		record.SourceRecordedCause, record.SourceCauseClass, record.Matched = entry.cause, removalClass(entry.cause), true
	}
	c.last[pr] = c.emit(CapacityEvent{
		Kind: EventQueueStayEnded, At: r.now, RecordedAt: entry.recExited, Provenance: ProvenanceRecorded,
		Repo: entry.repo, Source: stayID, Stay: record,
	})
}

// emitAsked records a conflict question at its place among the step's changes, caused by the
// latest record of the queue of the copy whose transition asked it: the subject's own, which
// brought it to a build (its entry, the replacement of its group, or the question before), or,
// for a question asked as the base moves, the merged copy's merge.
func (c *capacityRun) emitAsked(ev CapacityEvent) {
	by := ev.Copy
	if ev.Conflict.Point == PointBaseMove {
		by = ev.Conflict.Opposing
	}
	ev.Cause = c.causeOf(by)
	c.last[ev.Copy] = c.emit(ev)
}

// copyEntered records a copy's entry into its queue, caused by the record its stay enters by (its
// ready arrival, or the end of the stay it re-enters after), at the tail of the queue under the
// settings in force. In a simulated mode, a removal of the source's that has the ordinal the
// copy's next removal will have and that the record shows as a dequeue arms that dequeue at its
// offset from the start of the source's stay; a recorded_schedule copy's entry is a recorded root,
// which plays its recorded groups instead (readRecordedGroups).
func (r *run) copyEntered(entry *queueEntry) {
	c, cp := r.capacity, entry.copy
	cp.current = entry
	record := &StayRecord{
		Stay: entry.stayID, SourcePR: cp.sourcePR(), SourceHead: cp.head, SourceClass: cp.class, Priority: EntryPriority,
		SettingsFrom: r.settingsFrom(cp.arrival.Repo),
	}
	_, record.SettingsVersion = r.settingsVersion(cp.arrival.Repo, r.now)
	ev := CapacityEvent{
		Kind: EventQueueEntered, At: r.now, Provenance: ProvenanceSimulated, Repo: cp.arrival.Repo, Copy: cp.arrival.ID,
		Cause: new(cp.enter), Stay: record,
	}
	if c.opts.Mode == ModeRecordedSchedule {
		ev.RecordedAt, ev.Provenance, ev.Cause, ev.Source = entry.recEntered, ProvenanceRecorded, nil, recordedStay(cp, entry)
		c.mark(cp, c.emit(ev))
		r.readRecordedGroups(entry)
		return
	}
	c.mark(cp, c.emit(ev))
	ordinal := cp.removed + 1
	if ordinal <= len(cp.removals) && cp.removals[ordinal-1].class == raw.RemovalDequeued {
		stay := cp.removals[ordinal-1].stay
		r.schedule(event{
			at: entry.entered.Add(stay.Exited.Sub(stay.Entered)), kind: passCapacity, repo: cp.arrival.Repo,
			capacity: &capacityWake{kind: wakeDequeue, copy: cp, entry: entry, ordinal: ordinal},
		})
	}
}

// recordedStay is the identity of the recorded stay of a copy's source a recorded_schedule entry
// plays: the source and the moment the record shows it entering.
func recordedStay(cp *copyRun, entry *queueEntry) string {
	return cp.sourcePR() + "/stay@" + entry.recEntered.UTC().Format(time.RFC3339Nano)
}

// readRecordedGroups puts each group the record shows the source building in the stay a
// recorded_schedule copy plays on the heap, at its recorded start and end.
func (r *run) readRecordedGroups(entry *queueEntry) {
	cp := entry.copy
	for place, group := range r.w.Repositories[cp.arrival.Repo].MergeGroups {
		if group.PullRequest != cp.source.Number || group.Start.IsZero() || group.Start.Before(entry.recEntered) ||
			(!entry.recExited.IsZero() && !group.Start.Before(entry.recExited)) {
			continue
		}
		created := &capacityWake{kind: wakeRecordedGroup, copy: cp, entry: entry, group: group, ordinal: place}
		r.schedule(event{at: group.Start, kind: passCapacity, repo: cp.arrival.Repo, capacity: created})
		if group.End.After(group.Start) {
			ended := *created
			ended.end = true
			r.schedule(event{at: group.End, kind: passCapacity, repo: cp.arrival.Repo, capacity: &ended})
		}
	}
}

// recordedGroup records the start or the end of a recorded group a recorded_schedule copy plays,
// each a recorded root of that group's identity. Its start is the record's workflow start, not an
// observed creation, which its timing says.
func (r *run) recordedGroup(wake *capacityWake) {
	cp := wake.copy
	record := &GroupRecord{
		Group: wake.entry.stayID + "/rg" + strconv.Itoa(wake.ordinal), Stay: wake.entry.stayID,
		Members: []string{cp.arrival.ID}, Timing: "recorded_workflow_start",
	}
	ev := CapacityEvent{
		Kind: EventGroupCreated, At: r.now, RecordedAt: wake.group.Start, Provenance: ProvenanceRecorded,
		Repo: cp.arrival.Repo, Copy: cp.arrival.ID, Source: cp.sourcePR() + "/merge-group@" + wake.group.Start.UTC().Format(time.RFC3339Nano),
		Group: record,
	}
	if wake.end {
		ev.Kind, ev.RecordedAt, record.Timing = EventGroupChecksCompleted, wake.group.End, ""
		record.Outcome = "failed"
		if strings.EqualFold(wake.group.Conclusion, "success") {
			record.Outcome = "passed"
		}
	}
	r.capacity.emit(ev)
}

// copyJumped records a jump the rule read of a copy's stay from the record's exit order, a
// recorded root of that stay: GitHub records no jump, so its actor and recorded moment are nil,
// and its evidence is the exit order.
func (r *run) copyJumped(entry *queueEntry, jump InferredJump) {
	cp := entry.copy
	r.capacity.emit(CapacityEvent{
		Kind: EventJump, At: r.now, Provenance: ProvenanceRecorded, Repo: cp.arrival.Repo, Copy: cp.arrival.ID, Source: recordedStay(cp, entry),
		Jump: &JumpRecord{
			Stay: entry.stayID, Source: "inferred", From: jump.From, To: jump.To,
			StayEntered: entry.recEntered, StayExited: entry.recExited, Evidence: jump.Over,
		},
	})
}

// groupChanged records a change the rule made to a group of a copy, caused by the transition that
// made it (changeCause), and tells the job model: a created group, with its head and the tip of
// the queue's branch it is built on, starts its jobs with the settings in force frozen, and the
// identity of their version, its creation record takes the required checks the model froze for
// it, so it reaches the run's readers once the model has frozen them, and the run wakes the model
// at their deadline; a group merged, replaced or removed ends them once, the model told which of
// the three and the record of the change. A merged group's head is the merge it makes, the
// branch's tip from then on. A replaced group's record names its members and, once the rule
// builds it, the group that replaces it, or none where its entry leaves the queue first or the
// run ends first (completeReplaced); until then it holds each later record back.
func (r *run) groupChanged(queue *queueRun, change GroupChange) {
	c := r.capacity
	cp := c.byHandle[change.PullRequest]
	if cp == nil {
		return
	}
	g := c.groups[change.Group]
	stay := ""
	switch {
	case g != nil:
		stay = g.stay
	case cp.current != nil:
		stay = cp.current.stayID
	}
	record := &GroupRecord{Group: change.Group, Stay: stay, Reason: change.Reason}
	ev := CapacityEvent{Kind: change.Kind, At: r.now, Provenance: ProvenanceSimulated, Repo: queue.repo, Copy: cp.arrival.ID,
		Cause: c.changeCause(queue.repo, cp, change), Group: record}
	clock := jobClock{run: r}
	var place int
	switch change.Kind {
	case EventGroupCreated:
		record.Members = append(r.memberIDs(queue.repo, change.Ahead), cp.arrival.ID)
		record.Head, record.Base = GroupHead(change.Group), c.tips[queue.repo]
		record.Replaces, record.Settings = change.Replaces, r.queueSettings(queue.repo)
		_, record.SettingsVersion = r.settingsVersion(queue.repo, r.now)
		if prev, held := c.replaced[change.Replaces]; held {
			prev.Replacement = change.Group
			delete(c.replaced, change.Replaces)
		}
		place = c.hold(ev)
		c.mark(cp, place)
		c.stepChange, cp.group = place, change.Group
		created := &groupRun{repo: queue.repo, copy: cp, stay: stay, members: record.Members, created: place}
		c.groups[change.Group] = created
		created.checks = c.opts.Jobs.GroupCreated(JobGroup{
			ID: change.Group, Repo: queue.repo, Copy: cp.arrival.ID, Stay: stay,
			Members: record.Members, Created: r.now, Settings: record.Settings, SettingsVersion: record.SettingsVersion, Event: place,
		}, clock)
		checks := created.checks
		record.ChecksVersion, record.ChecksDigest, record.Checks = checks.Version, checks.Digest, checks.Checks
		record.TimeoutMinutes, record.CheckDeadline = checks.TimeoutMinutes, checks.Deadline
		c.release(place)
		if !checks.Deadline.IsZero() {
			r.schedule(event{
				at: checks.Deadline, kind: passCheckDeadline, repo: queue.repo,
				capacity: &capacityWake{kind: wakeDeadline, jobGroup: change.Group},
			})
		}
		return
	case EventGroupReplaced:
		if g != nil {
			record.Members = g.members
		}
		place = c.emit(ev)
		c.replaced[change.Group] = record
	case EventGroupMerged:
		record.Merged, record.Merge, record.TargetBranch = []string{cp.arrival.ID}, GroupHead(change.Group), r.w.Repositories[queue.repo].BaseBranch
		place = c.emit(ev)
		c.tips[queue.repo] = record.Merge
	default:
		place = c.emit(ev)
	}
	c.mark(cp, place)
	c.stepChange = place
	if g != nil && !g.ended {
		g.ended = true
		c.opts.Jobs.GroupEnded(change.Group, string(change.Kind), place, clock)
	}
}

// changeCause is the record whose transition made a change to a group of cp: for a change the
// rule names another entry for (GroupChange.By), that entry's latest record of the queue (the
// removal of the entry ahead whose leave replaced the group, or the entry's jump), or, for a group
// merged because the group of an entry behind it passed, that group's resolution; for a group
// merged or removed for failed checks, its own resolution; and for every other change, cp's latest
// record of the queue: its entry, its group's replacement, the conflict question its build asked,
// or the conflict question, source push or dequeue that removed it. It is nil where the rule names
// no entry, or names a pull request's, whose transitions the run does not record.
func (c *capacityRun) changeCause(repo string, cp *copyRun, change GroupChange) *int {
	switch {
	case change.By == UnattributedChange:
		return nil
	case change.By > 0:
		return c.causeOf(repo + "#" + strconv.Itoa(change.By))
	case change.By < 0:
		by := c.byHandle[change.By]
		switch {
		case by == nil:
			return nil
		case change.Kind == EventGroupMerged:
			return c.outcomeOf(by.group)
		}
		return c.causeOf(by.arrival.ID)
	case change.Kind == EventGroupMerged || change.Kind == EventGroupRemoved && change.Reason == string(raw.RemovalFailedChecks):
		return c.outcomeOf(change.Group)
	}
	return c.causeOf(cp.arrival.ID)
}

// outcomeOf is the place of the resolution of group, nil where its jobs have not resolved it.
func (c *capacityRun) outcomeOf(group string) *int {
	g := c.groups[group]
	if g == nil || !g.resolved {
		return nil
	}
	return new(g.outcome)
}

// causeOf is the place of the copy's latest record of its queue, nil where it has none.
func (c *capacityRun) causeOf(copyID string) *int {
	place, held := c.last[copyID]
	if !held {
		return nil
	}
	return new(place)
}

// mark keeps place as the copy's latest record of its queue.
func (c *capacityRun) mark(cp *copyRun, place int) {
	c.last[cp.arrival.ID] = place
}

// memberIDs names the entries a group stands on: a copy by its identity, a pull request by its
// repository and number.
func (r *run) memberIDs(repo string, handles []int) []string {
	members := make([]string, 0, len(handles)+1)
	for _, handle := range handles {
		if cp := r.capacity.byHandle[handle]; cp != nil {
			members = append(members, cp.arrival.ID)
			continue
		}
		members = append(members, repo+"#"+strconv.Itoa(handle))
	}
	return members
}

// copyLeft records the end of a copy's stay and decides its re-entry. A merge ends the copy. A
// removal keeps the cause its transition gave (run_cause) and is numbered among the copy's own
// removals; in a simulated mode the n-th removal matches the source's n-th recorded removal only
// where both are of one class that is not unknown. A match re-enters after the recorded gap to
// the source's next entry; a match with no later entry abandons the copy for good where the
// source merged or closed before the window's end, draws a wait where the source stood open
// there, which is censored, and is incomplete where the record holds neither; a nonmatch draws a
// wait (drawWait). A recorded_schedule copy's next stay is its source's next recorded stay, and
// its stay's end is a recorded root. A simulated stay's end is caused by the copy's latest record
// of its queue, the change that ended its group or what removed it, and causes the copy's next
// entry and its outcome. A group of the stay replaced and not yet built again gets no replacement.
func (r *run) copyLeft(entry *queueEntry, outcome MergeOutcome) {
	c, cp := r.capacity, entry.copy
	if cp.current == entry {
		cp.current = nil
	}
	for group, rec := range c.replaced {
		if rec.Stay == entry.stayID {
			delete(c.replaced, group)
		}
	}
	record := &StayRecord{
		Stay: entry.stayID, SourcePR: cp.sourcePR(), SourceHead: cp.head, SourceClass: cp.class,
		SettingsFrom: r.settingsFrom(cp.arrival.Repo),
	}
	ev := CapacityEvent{Kind: EventQueueStayEnded, At: r.now, Provenance: ProvenanceSimulated, Repo: cp.arrival.Repo, Copy: cp.arrival.ID,
		Cause: c.causeOf(cp.arrival.ID), Stay: record}
	recorded := c.opts.Mode == ModeRecordedSchedule
	if recorded {
		ev.Provenance, ev.RecordedAt, ev.Cause, ev.Source = ProvenanceRecorded, entry.recExited, nil, recordedStay(cp, entry)
	}
	if outcome.Merged {
		record.Reason = OutcomeMerged
		place := c.emit(ev)
		c.mark(cp, place)
		r.copyOver(cp, OutcomeRecord{Outcome: OutcomeMerged}, place)
		return
	}
	cp.removed++
	c.report.ReEntry.Removals++
	record.Reason, record.RemovalIndex, record.RunCause = "removed", cp.removed, removalClass(outcome.Cause)
	record.SourceTerminalState, record.SourceTerminalAt = cp.terminal, cp.terminalAt
	if recorded {
		r.recordedReEntry(cp, entry, record)
	} else {
		r.decideReEntry(cp, record)
	}
	if record.ReEntryOrigin == ReEntryIncomplete {
		c.report.ReEntry.Incomplete++
		c.report.Incomplete = append(c.report.Incomplete, entry.stayID+": "+cp.incomplete)
	}
	var next *queueEntry
	if !recorded && record.ReEntryAllowed {
		if at := r.now.Add(record.ReEntryDelay); at.Before(r.end) {
			next = r.newCopyEntry(cp)
			record.ReplacementStay = next.stayID
			r.schedule(event{at: at, kind: passCapacity, repo: cp.arrival.Repo, capacity: &capacityWake{kind: wakeOffer, copy: cp, entry: next}})
		}
	}
	place := c.emit(ev)
	c.mark(cp, place)
	if next != nil {
		cp.enter = place
	}
	if record.ReEntryOrigin == ReEntryAbandoned {
		r.copyOver(cp, OutcomeRecord{
			Outcome: OutcomeAbandoned, Reason: "the source has no entry after its matched removal",
			TerminalState: cp.terminal, TerminalAt: cp.terminalAt,
		}, place)
	}
}

// decideReEntry decides a simulated copy's re-entry after its removal (copyLeft).
func (r *run) decideReEntry(cp *copyRun, record *StayRecord) {
	c := r.capacity
	var source *sourceRemoval
	if cp.removed <= len(cp.removals) {
		source = &cp.removals[cp.removed-1]
		record.SourceRecordedCause, record.SourceCauseClass = source.stay.ExitCause, source.class
		record.SourceRemovalID = record.SourcePR + "/removal/" + strconv.Itoa(cp.removed)
	}
	record.Matched = source != nil && source.class == record.RunCause && source.class != raw.RemovalUnknown
	if record.Matched {
		c.report.ReEntry.Matched++
	} else {
		c.report.ReEntry.Unmatched++
	}
	switch {
	case record.Matched && !source.next.IsZero():
		record.ReEntryOrigin, record.ReEntryDelay = ReEntryRecorded, max(source.next.Sub(source.stay.Exited), 0)
		record.ReEntryAllowed = true
		c.report.ReEntry.Recorded++
	case record.Matched && (cp.terminal == TerminalMerged || cp.terminal == TerminalClosed):
		record.ReEntryOrigin = ReEntryAbandoned
		c.report.ReEntry.Abandoned++
	case record.Matched && cp.terminal == TerminalUnknown:
		record.ReEntryOrigin = ReEntryIncomplete
		cp.incomplete = "the source's terminal state at the window's end is unknown"
	default:
		// A nonmatch, or a matched removal whose source stood open at the window's end: a
		// censored source, whose copy draws a wait as a nonmatch does.
		record.SourceCensored = record.Matched
		if record.SourceCensored {
			c.report.ReEntry.Censored++
		}
		c.drawWait(cp, record)
	}
}

// drawWait draws a copy's re-entry wait from its repository's fit of its source class, by the
// removal class the run gave the removal: from that class's original waits where they number 30
// or more, and from the source class's pool of every class's waits below that, which counts as a
// fallback. The draw is keyed by the copy and the removal's ordinal. Where the pool holds no wait
// either, the re-entry is incomplete: the copy stays out rather than come back at a wait no
// record gives.
func (c *capacityRun) drawWait(cp *copyRun, record *StayRecord) {
	fits := c.opts.ReEntry[cp.arrival.Repo][cp.class]
	waits := fits[record.RunCause]
	record.ClassWaitSampleCount, record.FitScope = len(waits), FitSourceClassRemoval
	if len(waits) < reEntryFloor {
		record.FitScope = FitSourceClassPooled
		record.FallbackReason = fmt.Sprintf("%d original waits of %s in %s, below the floor of %d",
			len(waits), record.RunCause, cp.class, reEntryFloor)
		waits = nil
		for _, class := range reEntryClasses {
			waits = append(waits, fits[class]...)
		}
	}
	if len(waits) == 0 {
		record.ReEntryOrigin = ReEntryIncomplete
		cp.incomplete = fmt.Sprintf("no original re-entry wait of %s in %s", cp.class, cp.arrival.Repo)
		return
	}
	if record.FitScope == FitSourceClassPooled {
		c.report.ReEntry.Fallback++
	}
	c.waitDraws++
	c.report.ReEntry.Drawn++
	record.ReEntryOrigin, record.ReEntryAllowed = ReEntryDrawn, true
	record.ReEntryDelay = waits[keyedDraw(c.seed, "reentry", cp.arrival.ID, strconv.Itoa(record.RemovalIndex)).IntN(len(waits))]
}

// recordedReEntry records how a recorded_schedule copy comes back after a recorded removal: at
// its source's next recorded stay, already on the heap, and for good where the source has none and
// merged or closed before the window's end.
func (r *run) recordedReEntry(cp *copyRun, entry *queueEntry, record *StayRecord) {
	c := r.capacity
	record.SourceRecordedCause, record.SourceCauseClass, record.Matched = entry.cause, record.RunCause, true
	for _, stay := range cp.source.QueueStays {
		if stay.Entered.After(entry.recEntered) {
			record.ReEntryOrigin, record.ReEntryAllowed = ReEntryRecorded, true
			record.ReEntryDelay = max(stay.Entered.Sub(entry.recExited), 0)
			c.report.ReEntry.Recorded++
			return
		}
	}
	switch cp.terminal {
	case TerminalMerged, TerminalClosed:
		record.ReEntryOrigin = ReEntryAbandoned
		c.report.ReEntry.Abandoned++
	case TerminalOpen:
		// The source stood open at the window's end with no later stay: the copy plays the
		// record and stays out, which the stay's record says is censored. No wait is drawn, so
		// the count of censored draws does not move.
		record.SourceCensored = true
	}
}

// copyOver records a copy's one terminal outcome, at the run's moment, caused by the end of its
// stay at cause.
func (r *run) copyOver(cp *copyRun, outcome OutcomeRecord, cause int) {
	cp.over = true
	r.capacity.emit(CapacityEvent{
		Kind: EventCopyOutcome, At: r.now, Provenance: ProvenanceSimulated, Repo: cp.arrival.Repo, Copy: cp.arrival.ID,
		Cause: new(cause), Outcome: &outcome,
	})
}

// settingsFrom is when the version of a queue's settings in force at the run's moment came into
// force, as queueSettings reads that version, the zero time where the record gives it no moment.
func (r *run) settingsFrom(name string) time.Time {
	repo := r.w.Repositories[name]
	var from time.Time
	for _, each := range repo.QueueSettings {
		if (each.Branch != "" && each.Branch != repo.BaseBranch) || each.From.After(r.now) {
			continue
		}
		from = each.From
	}
	return from
}

// emit makes one record of the run at the next place, in the order the run made it, and answers
// its place: the run's readers take it at once, unless an earlier record waits for its payload
// (hold), behind which it waits.
func (c *capacityRun) emit(ev CapacityEvent) int {
	ev.Seq = c.next
	c.next++
	if len(c.held) > 0 {
		c.held = append(c.held, ev)
	} else {
		c.deliver(ev)
	}
	return ev.Seq
}

// hold makes one record whose payload a later transition of the run completes: it takes its
// place now, and it and every record after it wait until release.
func (c *capacityRun) hold(ev CapacityEvent) int {
	ev.Seq = c.next
	c.next++
	c.pending[ev.Seq] = true
	c.held = append(c.held, ev)
	return ev.Seq
}

// release completes the synchronously held record at place and gives the run's readers each
// waiting record up to the next that waits for its payload.
func (c *capacityRun) release(place int) {
	delete(c.pending, place)
	n := 0
	for n < len(c.held) && !c.pending[c.held[n].Seq] {
		c.deliver(c.held[n])
		n++
	}
	c.held = append(c.held[:0], c.held[n:]...)
}

// deliver gives one record to each of the run's readers.
func (c *capacityRun) deliver(ev CapacityEvent) {
	for _, sink := range c.opts.Events {
		sink.Event(ev)
	}
}

// capacityReport is the run's capacity report at its end: each replaced group the rule has not
// built again gets no replacement in the span, the boundary snapshot names what stands open there
// (boundarySnapshot), each copy still open there then gets its terminal outcome at the boundary,
// and the report counts its records and names each distribution the run drew from.
func (r *run) capacityReport() *CapacityReport {
	c := r.capacity
	if c == nil {
		return nil
	}
	clear(c.replaced)
	r.boundarySnapshot()
	for _, cp := range c.copies {
		if cp.over {
			continue
		}
		cp.over = true
		c.emit(CapacityEvent{
			Kind: EventCopyOutcome, At: r.end, Provenance: ProvenanceBoundary, Repo: cp.arrival.Repo, Copy: cp.arrival.ID,
			Outcome: &OutcomeRecord{Outcome: OutcomeOpen, Reason: cp.incomplete},
		})
	}
	c.report.Records = c.next
	if draws := c.kindDraws[DrawCancelDelay]; draws > 0 {
		c.report.Distributions = append(c.report.Distributions, Distribution{
			Name:  "a cancelled job's request-to-stop delay",
			From:  "the measured observations of the cancellation policy's act that stops it, one drawn by the job instance's identity",
			Draws: draws,
		})
	}
	if c.waitDraws > 0 {
		c.report.Distributions = append(c.report.Distributions, Distribution{
			Name:  "a copy's re-entry wait",
			From:  "each repository's original waits by source class and removal class, a class of fewer than 30 drawing from its source class's pool",
			Draws: c.waitDraws,
		})
	}
	if c.modelDraws > 0 {
		c.report.Distributions = append(c.report.Distributions, Distribution{
			Name:  "a copy's conflict the record holds no verdict of",
			From:  fmt.Sprintf("the copy conflict model fitted on %d recorded stretches", c.opts.Conflicts.Stretches),
			Draws: c.modelDraws,
		})
	}
	if c.jobDraws > 0 {
		c.report.Distributions = append(c.report.Distributions, Distribution{
			Name: "a job's outcome", From: "the job model of the run's capacity input", Draws: c.jobDraws,
		})
	}
	if draws := c.kindDraws[DrawJobTemplate]; draws > 0 {
		c.report.Distributions = append(c.report.Distributions, Distribution{
			Name:  "a job's intrinsic duration",
			From:  "the recorded source jobs of its workflow, event, job, matrix leg and workload revision, one drawn by the instance's identity",
			Draws: draws,
		})
	}
	return &c.report
}

// boundarySnapshot records what stands open at the run's end (boundary_snapshot), instead of
// inferring its completion: each copy with no terminal outcome and the stay it stands in, each
// group the queue still holds, the job model's open attempts and jobs, each with the bound of what
// it still holds (JobBoundary), and each competitor's contribution over a part of the span its
// record leaves uncovered (uncovered). An unknown contribution makes the result incomplete, naming
// the competitor and the interval; a complete cohort does not excuse it.
func (r *run) boundarySnapshot() {
	c := r.capacity
	snapshot := &BoundaryRecord{}
	for _, cp := range c.copies {
		if cp.over {
			continue
		}
		snapshot.Copies = append(snapshot.Copies, cp.arrival.ID)
		if cp.current != nil {
			snapshot.Stays = append(snapshot.Stays, cp.current.stayID)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(c.groups)) {
		if !c.groups[id].ended {
			snapshot.Groups = append(snapshot.Groups, id)
		}
	}
	if open, held := c.opts.Jobs.(JobBoundary); held {
		work := open.Open(r.end)
		snapshot.Attempts, snapshot.Jobs, snapshot.Requests = work.Attempts, work.Jobs, work.Requests
	}
	snapshot.Contributions = uncovered(c.opts.Coverage, r.w.From, r.end)
	for _, each := range snapshot.Contributions {
		if each.Status == ContributionUnknown {
			c.report.Incomplete = append(c.report.Incomplete, fmt.Sprintf("%s %s: its record leaves [%s, %s) of the span uncovered and its source supplies no bound, so its contribution there is unknown",
				each.Kind, each.Competitor, each.From.UTC().Format(time.RFC3339Nano), each.To.UTC().Format(time.RFC3339Nano)))
		}
	}
	c.emit(CapacityEvent{Kind: EventBoundarySnapshot, At: r.end, Provenance: ProvenanceBoundary, Boundary: snapshot})
}

// uncovered is each competitor's contribution over a part of the span [from, end) its record
// leaves uncovered, before its coverage starts and after it ends, the run-out included: bounded
// where its source supplies an explicit conservative bound, and unknown where it supplies none.
func uncovered(coverage []CompetitorCoverage, from, end time.Time) []Contribution {
	var out []Contribution
	for _, each := range coverage {
		var gaps [][2]time.Time
		switch {
		case each.From.IsZero() && each.End.IsZero():
			gaps = append(gaps, [2]time.Time{from, end})
		default:
			if each.From.After(from) {
				gaps = append(gaps, [2]time.Time{from, minTime(each.From, end)})
			}
			if each.End.Before(end) {
				gaps = append(gaps, [2]time.Time{maxTime(each.End, from), end})
			}
		}
		for _, gap := range gaps {
			if !gap[1].After(gap[0]) {
				continue
			}
			contribution := Contribution{Competitor: each.Competitor, Kind: each.Kind, Status: ContributionUnknown, From: gap[0], To: gap[1]}
			if each.Bound != nil {
				bound := *each.Bound
				contribution.Status, contribution.Bound = ContributionBounded, &bound
			}
			out = append(out, contribution)
		}
	}
	return out
}

// copyConflicts is the run's answer to a queue's copy conflict questions.
type copyConflicts struct {
	run  *run
	repo string
}

// Conflicts answers the question through the run (run.copyConflict).
func (k copyConflicts) Conflicts(question ConflictQuestion) bool {
	return k.run.copyConflict(k.repo, question)
}

// copyConflict answers one conflict question of a copy, deciding each question once a run by its
// identity — the copy's simulated head and the base at its arrival, or the two simulated heads —
// and giving that answer again to each later question of it, as a reuse that names the
// original. The record's verdicts come first: the source head's verdict against the base in force
// at the copy's arrival, and the source heads' pair verdict, where git read both heads' paths and
// they share none a clean pair; else the fitted model, under the reason missing_base_verdict or
// missing_pair_verdict. Two copies of one source take same_source_copy_model under the run's
// scenario, never the equal-number answer of a question between two pull requests. The answer is
// given at once, and its record waits for its place among the step's group changes
// (capacityStep).
func (r *run) copyConflict(name string, question ConflictQuestion) bool {
	c := r.capacity
	cp := c.byHandle[question.Subject.PullRequest]
	if cp == nil {
		return false
	}
	record := &ConflictRecord{
		Group: question.Group, Subject: cp.arrival.ID, SubjectHead: cp.simHead(), SubjectSourceHead: cp.head,
		Point: question.Point,
	}
	base := question.Opposing.PullRequest == 0
	var other *copyRun
	var otherPull *window.PullRequest
	if base {
		repo := r.w.Repositories[name]
		record.InitialBase = repo.BaseSHA(r.bases.index(name, repo.BranchOf(cp.source)).at(cp.arrival.ReadyAt))
		record.Question = "base:" + record.SubjectHead + "|" + record.InitialBase
	} else {
		if other = c.byHandle[question.Opposing.PullRequest]; other != nil {
			otherPull = other.source
			record.Opposing, record.OpposingHead, record.OpposingSourceHead = other.arrival.ID, other.simHead(), other.head
		} else {
			otherPull = r.pullOf(name, question.Opposing.PullRequest)
			record.Opposing = name + "#" + strconv.Itoa(question.Opposing.PullRequest)
			if otherPull != nil {
				record.OpposingSourceHead = r.workHead(*otherPull, r.now)
			}
			record.OpposingHead = "pr:" + record.Opposing + "@" + record.OpposingSourceHead
		}
		low, high := record.SubjectHead, record.OpposingHead
		if high < low {
			low, high = high, low
		}
		record.Question = "pair:" + low + "|" + high
	}
	if answer, held := c.decided[record.Question]; held {
		reuses := c.reused[record.Question] + 1
		c.reused[record.Question] = reuses
		record.Original, record.Reused, record.Conflict = record.Question, true, answer
		record.Question += "/reuse/" + strconv.Itoa(reuses)
		c.report.Conflicts.Reused++
		c.asked = append(c.asked, askedConflict{after: question.After, record: CapacityEvent{
			Kind: EventConflictEvaluated, At: r.now, Provenance: ProvenanceSimulated, Repo: name, Copy: cp.arrival.ID, Conflict: record,
		}})
		return answer
	}
	switch {
	case base:
		r.decideCopyBase(name, cp, record)
		c.report.Conflicts.InitialBase++
	case other != nil && other.arrival.Repo == cp.arrival.Repo && other.arrival.PullRequest == cp.arrival.PullRequest:
		c.decideSameSource(record)
	default:
		r.decideCopyPair(name, cp, otherPull, record)
	}
	c.decided[record.Question] = record.Conflict
	c.report.Conflicts.Evaluated++
	c.report.Conflicts.BySource[record.Source]++
	if record.Reason != "" {
		c.report.Conflicts.ByReason[record.Reason]++
	}
	c.asked = append(c.asked, askedConflict{after: question.After, record: CapacityEvent{
		Kind: EventConflictEvaluated, At: r.now, Provenance: ProvenanceSimulated, Repo: name, Copy: cp.arrival.ID, Conflict: record,
	}})
	return record.Conflict
}

// decideCopyBase decides a copy's conflict with the base in force at its arrival: git's verdict of
// the source head against that base where the window holds it, else the copy conflict model over
// the merges the base took from the head's push to the copy's arrival.
func (r *run) decideCopyBase(name string, cp *copyRun, record *ConflictRecord) {
	bases := r.bases.index(name, r.w.Repositories[name].BranchOf(cp.source))
	conflict, reason := gitVerdict(r.w, bases, cp.source, cp.head, bases.at(cp.arrival.ReadyAt))
	if reason == "" {
		record.Conflict, record.Source = conflict, FromGitBase
		return
	}
	var pushed time.Time
	if read := headRead(cp.source, cp.head); read != nil {
		pushed = read.At
	}
	merges, shares, _ := conflictFeatures(r.w, bases, cp.source, cp.head, pushed, cp.arrival.ReadyAt)
	record.Source, record.Reason, record.Detail = FromModel, ReasonMissingBaseVerdict, reason
	record.Conflict = r.capacity.modelAnswer(r.capacity.opts.Conflicts.Chance(conflictBase, merges, shares, false), record.Question)
}

// decideSameSource decides the conflict of two copies of one source by the run's scenario: both
// bounds answer alike every time, and the fitted scenario draws from the model for distinct pull
// requests.
func (c *capacityRun) decideSameSource(record *ConflictRecord) {
	record.Source, record.Reason, record.Detail = FromModel, ReasonSameSourceCopy, string(c.opts.Scenario)
	c.report.Conflicts.SameSourcePairs++
	switch c.opts.Scenario {
	case CopyScenarioAllConflict:
		record.Conflict = true
	case CopyScenarioNoConflict:
		record.Conflict = false
	default:
		record.Conflict = c.modelAnswer(c.pairChance(), record.Question)
	}
}

// decideCopyPair decides the conflict of a copy with another source's copy or a pull request:
// git's verdict of the two source heads where the window holds it, a clean pair where git read
// both heads' paths and they share none, and else the model for distinct pull requests.
func (r *run) decideCopyPair(name string, cp *copyRun, otherPull *window.PullRequest, record *ConflictRecord) {
	if otherPull != nil && cp.head != "" && record.OpposingSourceHead != "" {
		key := pairKey{repo: name, low: cp.source.Number, high: otherPull.Number, lowHead: cp.head, highHead: record.OpposingSourceHead}
		if key.low > key.high {
			key = pairKey{repo: name, low: otherPull.Number, high: cp.source.Number, lowHead: record.OpposingSourceHead, highHead: cp.head}
		}
		if verdict, held := r.conflicts.verdict(r.w.Repositories[name], key); held {
			record.Conflict, record.Source = verdict, FromGitHeads
			return
		}
		if sharesNoPath(r.w, headRead(cp.source, cp.head), headRead(otherPull, record.OpposingSourceHead)) {
			record.Source = FromNoSharedPath
			return
		}
	}
	record.Source, record.Reason = FromModel, ReasonMissingPairVerdict
	record.Conflict = r.capacity.modelAnswer(r.capacity.pairChance(), record.Question)
}

// pairChance is the copy conflict model's chance that merging one distinct pull request adds a
// conflict to another, read as the run reads a pair of heads git did not merge (addsConflict).
func (c *capacityRun) pairChance() float64 {
	return c.opts.Conflicts.Chance(conflictBase, 1, true, false)
}

// modelAnswer is the model's answer at the chance given, drawn on the question's own key: a
// chance of none and a chance of one draw nothing.
func (c *capacityRun) modelAnswer(chance float64, key string) bool {
	c.modelDraws++
	switch {
	case chance <= 0:
		return false
	case chance >= 1:
		return true
	}
	return keyedDraw(c.seed, "conflict", key).Float64() < chance
}

// jobClock is the run as its job model reads and moves it (JobClock).
type jobClock struct {
	run *run
}

// Now is the run's moment.
func (k jobClock) Now() time.Time { return k.run.now }

// WakeAt puts a wake of the job model on the run's heap, once for each moment, at the run's own
// moment for one already past.
func (k jobClock) WakeAt(at time.Time) {
	c := k.run.capacity
	if at.Before(k.run.now) {
		at = k.run.now
	}
	if c.jobWakes[at.UnixNano()] {
		return
	}
	c.jobWakes[at.UnixNano()] = true
	k.run.schedule(event{at: at, kind: passJobs, capacity: jobsWake})
}

// Resolve brings a group's resolution to its queue's rule and records it, once, with the required
// checks frozen at the group's creation and each one's observed state at the resolution, caused by
// the record the model names (GroupResolution.Cause): a resolution of a group already resolved or
// ended is stale, and the run counts it and changes nothing.
func (k jobClock) Resolve(group string, resolution GroupResolution) {
	c := k.run.capacity
	g := c.groups[group]
	if g == nil || g.resolved || g.ended {
		c.report.StaleResolutions++
		return
	}
	g.resolved = true
	if resolution.TimedOut {
		c.report.Timeouts++
	}
	queue := k.run.queues[g.repo]
	queue.resolutions = append(queue.resolutions, GroupResolved{Group: group, Passed: resolution.Passed, TimedOut: resolution.TimedOut})
	outcome := "failed"
	if resolution.Passed {
		outcome = "passed"
	}
	g.outcome = c.emit(CapacityEvent{
		Kind: EventGroupChecksCompleted, At: k.run.now, Provenance: ProvenanceSimulated, Repo: g.repo, Copy: g.copy.arrival.ID,
		Cause: resolution.Cause,
		Group: &GroupRecord{
			Group: group, Stay: g.stay, Outcome: outcome, TimedOut: resolution.TimedOut,
			ChecksVersion: g.checks.Version, ChecksDigest: g.checks.Digest, Checks: resolution.Checks,
			TimeoutMinutes: g.checks.TimeoutMinutes, CheckDeadline: g.checks.Deadline, ResolvingEvent: resolution.ResolvingEvent,
		},
	})
	c.mark(g.copy, g.outcome)
}

// Draw is the source of one job's outcome draw, keyed by the job's identity.
func (k jobClock) Draw(key JobKey) *rand.Rand {
	c := k.run.capacity
	c.jobDraws++
	return keyedDraw(c.seed, "job", key.Copy, key.Group, key.Workflow, key.Job, strconv.Itoa(key.Attempt))
}

// DrawOf is the source of one draw of kind for a job, keyed by the kind and the job's identity.
func (k jobClock) DrawOf(kind DrawKind, key JobKey) *rand.Rand {
	c := k.run.capacity
	c.kindDraws[kind]++
	return keyedKindDraw(c.seed, kind, key.Copy, key.Group, key.Workflow, key.Job, strconv.Itoa(key.Attempt))
}

// Emit keeps one record of the job model's at the run's moment, a transition the run made where
// the record names no provenance of its own.
func (k jobClock) Emit(ev CapacityEvent) int {
	ev.At = k.run.now
	if ev.Provenance == "" {
		ev.Provenance = ProvenanceSimulated
	}
	return k.run.capacity.emit(ev)
}

// Incomplete names an input the run lacked in its capacity report.
func (k jobClock) Incomplete(reason string) {
	c := k.run.capacity
	c.report.Incomplete = append(c.report.Incomplete, reason)
}

// RequestIncomplete names a traced request the run could not play whole in its capacity report,
// and keeps its place there, so the run's accounting takes the gap from the request's trace
// contribution alone (CapacityReport.RunGaps).
func (k jobClock) RequestIncomplete(reason string) {
	c := k.run.capacity
	c.report.requestGaps = append(c.report.requestGaps, len(c.report.Incomplete))
	c.report.Incomplete = append(c.report.Incomplete, reason)
}
