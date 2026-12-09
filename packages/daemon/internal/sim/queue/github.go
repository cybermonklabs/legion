package queue

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// The lengths the queue's own work takes, each measured over a busy day of one repository's
// merge queue by the merge-queue simulator this model was ported from.
const (
	// mergeDelay is the time from a group's checks passing to its merge (the median of 234
	// merges).
	mergeDelay = 13500 * time.Millisecond
	// batchGap is the time from one batch of merges to the next inside a burst (the median of
	// 27 gaps).
	batchGap = 2 * time.Second
	// lagRebuild is the time from a removal or a jump to the creation of the groups GitHub
	// builds again (a measured median of 25 to 38 seconds, which holds waits for a build slot
	// too; 20 seconds is the figure the ported model takes).
	lagRebuild = 20 * time.Second
	// lagStart is the time from a freed build slot or an enqueue to the next group's creation.
	lagStart = 10 * time.Second
	// noRunLength is how long a group runs for a repository whose record holds no run at all.
	noRunLength = 20 * time.Minute
)

// What a queue runs on where the window holds no settings of it at all: a collected window
// carries its queue's settings, and these are the model's own figures for one that does not —
// five group runs at once, five entries merged at once, and no minimum number of entries to
// wait for.
const (
	defaultBuild = 5
	defaultMerge = 5
	defaultMin   = 1
)

// The orders a queue's entries stand in.
const (
	// orderFIFO is the order they entered in, with the jumps the record shows.
	orderFIFO = "fifo"
	// orderArrival is the order they arrived in, every entry at the tail.
	orderArrival = "arrival"
)

// headGreen is the grouping strategy under which the last pull request of a group answers for
// the whole group: an entry whose own group failed merges all the same where a group that holds
// its change passes. Under every other strategy each entry answers for its own group.
const headGreen = "HEADGREEN"

// GitHubRule is GitHub's merge queue: its entries stand in order, an enqueue goes to the tail
// and a jump ahead of every entry that did not jump; it builds up to its build limit of group
// runs at once, each on the groups of the entries ahead of it; when the front entries' groups
// have passed, up to its group size of them merge, and the next batch follows; and a front
// entry whose group failed leaves, which builds every group on it again without it.
type GitHubRule struct {
	// order is the order the queue's entries stand in, and build and merge the limits the
	// rule's own name gave, zero where it gave none and the window's settings decide.
	order  string
	build  int
	merge  int
	queues map[string]*state
	groups []Group
}

// Group is one merge group a queue built: the entry it is of, the entries ahead of it it was
// built on, when its run began and ended, whether that run failed, and whether it replaced a
// group of the same entry that a change of the queue ahead of it took back (a rebuilt group).
// ID is the group's identity under capacity mode, "" in every other run, and a capacity group's
// End is the zero time until its jobs resolve it.
type Group struct {
	ID          string
	Repo        string
	PullRequest int
	Ahead       []int
	Start       time.Time
	End         time.Time
	Failed      bool
	Rebuilt     bool
}

// Groups is every group the rule has built, in the order it built them.
func (r *GitHubRule) Groups() []Group { return r.groups }

// RebuiltGroups is the start of each group of the repository repo the rule built again: each
// group it built for an entry in place of one a change of the queue ahead of that entry took
// back. It is what the measures of the spec's R4 read the groups a queue rebuilt from
// (sim.GroupsBuilt), each in the span its build started in.
func (r *GitHubRule) RebuiltGroups(repo string) []time.Time {
	var rebuilt []time.Time
	for _, group := range r.groups {
		if group.Repo == repo && group.Rebuilt {
			rebuilt = append(rebuilt, group.Start)
		}
	}
	return rebuilt
}

// JumpInference answers whether the rule reads jumps from the record's exit order under the
// capacity mode given, and why it does not where it does not: only a recorded_schedule run plays
// stays that hold a recorded exit of their own, and the rule reads jumps under the fifo order
// alone (state.enter).
func (r *GitHubRule) JumpInference(mode sim.CapacityMode) (bool, string) {
	switch {
	case mode != sim.ModeRecordedSchedule:
		return false, "a copy has no recorded exit of its own, and the rule reads jumps only from the recorded exit order, under the fifo order with no fitted models"
	case r.order != orderFIFO:
		return false, "the queue stands in arrival order, under which the rule reads no jump"
	}
	return true, ""
}

// Step answers what the queue does at at: every pull request waiting enters, since GitHub's
// queue holds none of them back, under capacity mode the removals and group resolutions the run's
// clock brought take effect, the queue's own work runs forward to at, and the moment its next
// piece of work falls due at is the moment the rule asks to be read again. Under capacity mode the
// step also names the group at the queue's front once its work is done (state.frontGroup).
func (r *GitHubRule) Step(q sim.Queue, at time.Time) sim.MergeStep {
	s := r.state(q.Repo)
	s.keep(q.Entries)
	in := &inputs{
		rule: r, repo: q.Repo, limits: r.limits(q.Settings), queue: s,
		record: q.Record, models: q.Run, draw: q.Draw, capacity: q.Capacity,
	}
	var step sim.MergeStep
	for _, waiting := range q.Waiting {
		step.Enters = append(step.Enters, waiting.PullRequest)
		s.enter(in, waiting, at)
	}
	if in.capacity != nil {
		s.capacityInputs(in, at)
	}
	s.advance(in, at)
	step.Leaves, s.out = s.out, nil
	step.Groups, s.changes = s.changes, nil
	step.Jumps, s.jumps = s.jumps, nil
	step.Next, _ = s.next()
	if in.capacity != nil {
		step.Front = s.frontGroup()
	}
	return step
}

// frontGroup is the identity of the group of the entry at the front of the queue: no entry stands
// ahead of it, so every entry its group was built on has merged and the queue's branch is at the
// group's base, which is what a hold of its verdict waits for. It is "" where the queue is empty,
// or the front entry is one the rule plays as the record shows it or has no group now.
func (s *state) frontGroup() string {
	if len(s.entries) == 0 {
		return ""
	}
	front := s.entries[0]
	if front.other || front.group == nil {
		return ""
	}
	return front.group.id
}

// state is one repository's queue as the rule runs it.
func (r *GitHubRule) state(repo string) *state {
	s := r.queues[repo]
	if s == nil {
		s = &state{merged: map[int]bool{}}
		r.queues[repo] = s
	}
	return s
}

// limits is what the queue's settings in force and the rule's own name say the queue may do.
func (r *GitHubRule) limits(settings window.QueueParams) limits {
	l := limits{
		build:     firstOf(r.build, settings.MaxEntriesToBuild, defaultBuild),
		merge:     firstOf(r.merge, settings.MaxEntriesToMerge, defaultMerge),
		min:       firstOf(0, settings.MinEntriesToMerge, defaultMin),
		wait:      time.Duration(settings.MinEntriesToMergeWaitMinutes) * time.Minute,
		headGreen: strings.EqualFold(settings.GroupingStrategy, headGreen),
	}
	if l.min > l.merge {
		// A minimum above the group size would hold every merge for its whole wait.
		l.min = l.merge
	}
	return l
}

// firstOf is the first of the three that is more than none: what the rule's name gave, else
// what the window's settings in force gave, else GitHub's own default.
func firstOf(named, setting, fallback int) int {
	switch {
	case named > 0:
		return named
	case setting > 0:
		return setting
	}
	return fallback
}

// limits is what a queue may do at one moment.
type limits struct {
	// build is how many group runs it runs at once and merge how many entries it merges at
	// once; min is how many entries it merges at the least, and wait how long it waits for
	// them before it merges what it holds.
	build     int
	merge     int
	min       int
	wait      time.Duration
	headGreen bool
}

// inputs is what the model reads at one step of one queue: the limits in force, the record it
// takes a group's run from, the run of a group the models of R5 give where the simulator's
// run takes its lengths from them, the run's source of draws, and the rule the groups it
// builds go to.
type inputs struct {
	rule   *GitHubRule
	repo   string
	limits limits
	// queue is the repository's own queue as the rule runs it, which holds what the record
	// gives the runs of a group the record holds none of (state.readRecordedRuns).
	queue  *state
	record *window.Repository
	models func() (time.Duration, bool)
	draw   *rand.Rand
	// capacity is what the run gives the queue under capacity mode (sim.QueueCapacity), nil in
	// every other run.
	capacity *sim.QueueCapacity
}

// status is where an entry stands with the group built for it.
type status int

const (
	// statusNone is an entry with no group of its own: none was built yet, or a change of the
	// queue ahead of it took the one it had back.
	statusNone status = iota
	statusRunning
	statusPassed
	statusFailed
)

// entry is one stay in the queue as the rule runs it.
type entry struct {
	pull int
	// other marks an entry whose place the rule does not order and whose end the record gives
	// (recExited, recMerged, recCause): another project's entry, or a stay the run asks the rule
	// to play as the record shows it (sim.QueueEntry.Playback).
	other      bool
	recEntered time.Time
	recExited  time.Time
	recMerged  bool
	recCause   string
	// buildSpans is each stretch an entry the rule plays (other) builds a group in this stay, in
	// the order they end (recordedBuilds for a played stay, inputs.otherBuilds for another
	// project's entry), and freed how many of them the queue's own work has seen end
	// (state.free): while one builds, the entry holds one of the queue's build slots.
	buildSpans []window.Span
	freed      int
	// jumped marks an entry the record shows going ahead of entries that stood before it.
	jumped bool
	status status
	group  *group
	// builds is how many groups the queue has built for it, so that each after the first is a
	// rebuilt group.
	builds int
	// foreign marks another project's entry, which no jump is read over. read is the entry as it
	// entered, which a conflict question names, and replaced the group of it the queue last
	// replaced, which the next group built for it replaces. passedBy is the entry whose group's
	// pass made this one pass: 0 for its own group's, and the head's of a group that sealed it.
	foreign  bool
	read     sim.QueueEntry
	replaced string
	passedBy int
}

// group is the group built for one entry: the entries ahead of it the group holds, when its run
// began and ends, and whether that run fails.
type group struct {
	ahead []int
	start time.Time
	end   time.Time
	fail  bool
	// id is the group's identity under capacity mode, "" in every other run, and index its
	// place among the rule's groups (GitHubRule.Groups).
	id    string
	index int
}

// state is one repository's queue as the rule runs it: its entries in their order, what it has
// merged, and the moments its own work falls due at.
type state struct {
	entries []*entry
	merged  map[int]bool
	now     time.Time
	// build is the moment the queue next tries to build the groups it can, and hold the moment
	// it may build again after a removal or a jump.
	build time.Time
	hold  time.Time
	// ready is the moment the front of the queue first held a passed entry, gap the delay that
	// merge waits, and met the moment the front first held the minimum number of entries to
	// merge; mergeAt is the moment the next batch merges at.
	ready   time.Time
	gap     time.Duration
	met     time.Time
	mergeAt time.Time
	// out is what left the queue in the step being answered.
	out []sim.MergeOutcome
	// ofPull is every recorded run of each pull request's own head, by number, and ofRepo
	// every recorded run of the repository, read at the first group that falls back to them
	// and kept for the groups that follow (state.readRecordedRuns); ofPull is nil until then.
	ofPull map[int][]recordedRun
	ofRepo []recordedRun
	// changes is each change the step being answered made to the groups under capacity mode,
	// jumps each jump it read from the record, and mergedLog each entry the queue merged under
	// capacity mode, in order, which a copy's conflict question at a group's build reads.
	changes     []sim.GroupChange
	jumps       []sim.InferredJump
	mergedLog   []mergedEntry
	lastOrderBy int
}

// mergedEntry is one entry the queue merged, as it entered, and when.
type mergedEntry struct {
	read sim.QueueEntry
	at   time.Time
}

// what is one piece of work a queue has under way.
type what int

const (
	whatNone what = iota
	// whatDone is a group's run ending, whatFreed a group of another project's entry ending
	// (entry.buildSpans), which frees its build slot, whatMerge a batch of entries merging, and
	// whatBuild the queue trying to build the groups it can.
	whatDone
	whatFreed
	whatMerge
	whatBuild
)

// next is the earliest moment the queue has work at, and what that work is: a group's run
// ending comes first of the work of one instant, then a group of another project's entry
// ending, which frees its build slot, then a merge falling due, then the next try at building,
// which is the order GitHub's own queue takes them in. The two walks of the entries stay apart
// to keep the first two in that order.
func (s *state) next() (time.Time, what) {
	when, work := time.Time{}, whatNone
	take := func(moment time.Time, kind what) {
		if moment.IsZero() || (!when.IsZero() && !moment.Before(when)) {
			return
		}
		when, work = moment, kind
	}
	for _, e := range s.entries {
		if e.status == statusRunning && e.group != nil {
			take(e.group.end, whatDone)
		}
	}
	for _, e := range s.entries {
		if e.freed < len(e.buildSpans) {
			take(e.buildSpans[e.freed].To, whatFreed)
		}
	}
	take(s.mergeAt, whatMerge)
	take(s.build, whatBuild)
	return when, work
}

// advance runs the queue's own work forward to at, each piece of it in its turn. Every piece
// either ends (a group's run, a batch of merges) or falls due again later (the next try at
// building), so the work of one step runs out.
func (s *state) advance(in *inputs, at time.Time) {
	for {
		when, work := s.next()
		if when.IsZero() || when.After(at) {
			break
		}
		if when.Before(s.now) {
			when = s.now
		}
		s.now = when
		switch work {
		case whatDone:
			s.finish(in, when)
		case whatFreed:
			s.free(when)
		case whatMerge:
			s.mergeBatch(in, when)
		case whatBuild:
			s.startGroups(in, when)
		}
	}
	if at.After(s.now) {
		s.now = at
	}
}

// keep drops each entry the run no longer holds: the run takes an entry out only where a step
// of this rule says so, so this keeps the model's queue the run's queue.
func (s *state) keep(entries []sim.QueueEntry) {
	if len(s.entries) == 0 {
		return
	}
	s.entries = slices.DeleteFunc(s.entries, func(e *entry) bool {
		return !slices.ContainsFunc(entries, func(each sim.QueueEntry) bool { return each.PullRequest == e.pull })
	})
}

// enter puts a pull request in the queue: at the tail, or, where the record shows it leaving
// before an entry that already stood there, ahead of every entry that did not jump and behind
// those that jumped before it, which is GitHub's jump to the top of the queue. A jump takes
// back every group behind it, since the order it changes breaks their commit graph.
func (s *state) enter(in *inputs, waiting sim.QueueEntry, at time.Time) {
	if slices.ContainsFunc(s.entries, func(e *entry) bool { return e.pull == waiting.PullRequest }) {
		return
	}
	e := &entry{
		pull: waiting.PullRequest, other: waiting.OtherProject || waiting.Playback, foreign: waiting.OtherProject,
		recEntered: waiting.RecordedEntered, recExited: waiting.RecordedExited,
		recMerged: waiting.RecordedMerged, recCause: waiting.RecordedCause, read: waiting,
	}
	place := len(s.entries)
	// A run that takes its outcomes from the models reads no exit of the window it forecasts,
	// so it reads no jump either: its entries stand in the order they entered. Neither does a
	// simulated capacity run, whose copies hold no recorded exit of their own (inputs.infersJumps),
	// and no jump is read of another project's entry.
	if !e.foreign && in.infersJumps() {
		if over := jumped(waiting, s.entries); len(over) > 0 {
			e.jumped = true
			place = 0
			for i, each := range s.entries {
				if each.jumped {
					place = i + 1
				}
			}
			s.jumps = append(s.jumps, sim.InferredJump{PullRequest: e.pull, At: at, From: len(s.entries), To: place, Over: over})
		}
	}
	if e.other {
		// An entry the rule plays as the record shows it — another project's entry, or a stay
		// the run asks it to play — stands in the queue from the moment it enters to the moment
		// the record shows it leaving, and leaves with the outcome the record gives it: the rule
		// orders its end in no way. The model builds no group of it, and the entries behind it
		// stand on it all the same, as they stand on any entry ahead. Each group it builds holds
		// one of the queue's build slots while it builds, since GitHub's build limit counts every
		// entry it builds, whatever project it is of (entry.building). A stay the run asks it to
		// play builds the groups the record shows (recordedBuilds), and another project's entry
		// the groups its run gives (inputs.otherBuilds).
		end := e.recExited
		if !end.IsZero() && end.Before(at) {
			end = at
		}
		e.group = &group{start: at, end: end}
		e.status = statusRunning
		if e.read.Playback {
			e.buildSpans = recordedBuilds(in.record, e)
		} else {
			e.buildSpans = in.otherBuilds(e, at)
		}
		e.passBuilds(at)
	}
	s.entries = slices.Insert(s.entries, place, e)
	if e.jumped {
		s.lastOrderBy = e.pull
		s.invalidate(place+1, 0, e.pull, at)
	}
	s.arm(at)
}

// infersJumps says whether the rule reads jumps from the record's exit order at this step: under
// the fifo order alone, and then in a capacity run of recorded_schedule mode alone, whose stays
// are the record's own, and in any other run where no model gives the groups their runs.
func (in *inputs) infersJumps() bool {
	switch {
	case in.rule.order != orderFIFO:
		return false
	case in.capacity != nil:
		return in.capacity.Mode == sim.ModeRecordedSchedule
	}
	return in.models == nil
}

// jumped is each entry standing in the queue that the record shows the stay going ahead of: one
// that entered before the stay began and that the record shows leaving after it, or never. None
// is no jump. GitHub records no jump of its own, and an entry that left ahead of one that entered
// before it is what a jump leaves in the record, so this is the jump's evidence.
func jumped(waiting sim.QueueEntry, standing []*entry) []sim.JumpedOver {
	if waiting.RecordedExited.IsZero() || waiting.RecordedEntered.IsZero() {
		return nil
	}
	var over []sim.JumpedOver
	for _, each := range standing {
		if each.foreign || each.recEntered.IsZero() || !each.recEntered.Before(waiting.RecordedEntered) {
			continue
		}
		if each.recExited.IsZero() || waiting.RecordedExited.Before(each.recExited) {
			over = append(over, sim.JumpedOver{
				PullRequest: each.pull, Copy: each.read.Copy,
				RecordedEntered: each.recEntered, RecordedExited: each.recExited,
			})
		}
	}
	return over
}

// arm is the queue asking to try to build again: the lag after a freed slot or an enqueue, or
// the end of the hold a removal or a jump put on building, whichever is later.
func (s *state) arm(at time.Time) {
	next := at.Add(lagStart)
	if next.Before(s.hold) {
		next = s.hold
	}
	if s.build.IsZero() || next.Before(s.build) {
		s.build = next
	}
}

// invalidate takes back the groups from the place given on, those built on the pull request
// containing where one is named, every one of them where none is (no pull request is numbered
// 0), each a change made by the entry by, which left or jumped. GitHub builds them again once the
// rebuild lag has run.
func (s *state) invalidate(from, containing, by int, at time.Time) {
	hit := false
	reason := "entry_ahead_left"
	if containing == 0 {
		reason = "jump_ahead"
	}
	for _, e := range s.entries[min(from, len(s.entries)):] {
		if e.other || e.group == nil {
			continue
		}
		if containing != 0 && !slices.Contains(e.group.ahead, containing) {
			continue
		}
		s.supersede(e, at, reason, by)
		hit = true
	}
	if hit || containing == 0 {
		s.hold = at.Add(lagRebuild)
	}
	s.arm(at)
}

// supersede takes an entry's group back, a change the entry by made (sim.GroupChange.By): GitHub
// builds it again, on the entries that stand ahead of it then. Under capacity mode the step names
// the group replaced, with why, and the group built for the entry next names it as the group it
// replaces.
func (s *state) supersede(e *entry, at time.Time, reason string, by int) {
	if e.group != nil && e.group.id != "" {
		s.changes = append(s.changes, sim.GroupChange{
			Kind: sim.EventGroupReplaced, Group: e.group.id, PullRequest: e.pull, Reason: reason, By: by, At: at,
		})
		e.replaced = e.group.id
	}
	e.group, e.status = nil, statusNone
}

// startGroups builds a group for each entry that has none, up to the build limit of runs at
// once, each on the groups of the entries ahead of it, another project's entry that builds a
// group of its own counting against that limit (entry.building). A group whose entries ahead
// are no longer those it was built on is taken back first, which is what a jump or a removal
// leaves behind.
func (s *state) startGroups(in *inputs, at time.Time) {
	s.build = time.Time{}
	if at.Before(s.hold) {
		s.build = s.hold
		return
	}
	running := 0
	for _, e := range s.entries {
		if e.status == statusRunning && (!e.other || e.building(at)) {
			running++
		}
	}
	var chain []int
	for _, e := range s.entries {
		if e.other {
			chain = append(chain, e.pull)
			continue
		}
		if e.group != nil {
			standing := s.standing(e.group.ahead)
			if slices.Equal(standing, chain) {
				chain = append(chain, e.pull)
				continue
			}
			if e.status == statusRunning {
				running--
			}
			s.supersede(e, at, "chain_changed", s.chainCause(standing, chain))
		}
		if running >= in.limits.build {
			return
		}
		if in.capacity != nil && s.conflictsAtBuild(in, e) {
			// A copy that conflicts with what its group would stand on leaves the queue with
			// the cause conflict, which takes back the groups behind it; the entries ahead stand.
			s.leave(in, e, false, string(raw.RemovalConflict), at)
			s.resolve(in, at, mergeDelay)
			return
		}
		s.start(in, e, chain, at)
		running++
		chain = append(chain, e.pull)
	}
}

// recordedBuilds is each stretch the record shows another project's entry building a group in
// its stay, the groups of its pull request that ran while it stood in the queue, in the order
// they end, a group the record never ended last. A stay the record ends at no moment runs on.
func recordedBuilds(record *window.Repository, e *entry) []window.Span {
	if record == nil {
		return nil
	}
	var builds []window.Span
	for _, group := range record.MergeGroups {
		if group.PullRequest != e.number() || (!e.recExited.IsZero() && !group.Start.Before(e.recExited)) ||
			(!group.End.IsZero() && !group.End.After(e.recEntered)) {
			continue
		}
		builds = append(builds, window.Span{From: group.Start, To: group.End})
	}
	slices.SortStableFunc(builds, func(a, b window.Span) int {
		switch {
		case a.To.IsZero() == b.To.IsZero():
			return a.To.Compare(b.To)
		case a.To.IsZero():
			return 1
		}
		return -1
	})
	return builds
}

// number is the pull request whose record the entry reads: a copy's source, and the entry's own
// pull request otherwise.
func (e *entry) number() int {
	if e.read.Copy != "" {
		return e.read.Source
	}
	return e.pull
}

// otherBuilds is each stretch another project's entry that enters the queue at at builds a group
// in its stay: in a run with the record's own lengths and outcomes, the groups the record shows
// (recordedBuilds); in a run that takes its outcomes from the models, one group from its entry,
// for the run the models give a group of the queue, since a group the held-out window ran is an
// outcome of that window (R5).
func (in *inputs) otherBuilds(e *entry, at time.Time) []window.Span {
	if in.models == nil {
		return recordedBuilds(in.record, e)
	}
	length, _ := in.models()
	return []window.Span{{From: at, To: at.Add(length)}}
}

// building says whether another project's entry holds one of the queue's build slots at at:
// while a group of it builds (entry.buildSpans), or, where it builds none in this stay, for the
// whole of the stay, the one stretch the record gives of it in the queue.
func (e *entry) building(at time.Time) bool {
	if len(e.buildSpans) == 0 {
		return true
	}
	for _, build := range e.buildSpans[e.freed:] {
		if !build.From.After(at) && (build.To.IsZero() || build.To.After(at)) {
			return true
		}
	}
	return false
}

// free marks each group of another project's entry that has ended by at, which frees the build
// slot it held: the queue tries to build again after the lag a freed slot takes.
func (s *state) free(at time.Time) {
	for _, e := range s.entries {
		e.passBuilds(at)
	}
	s.arm(at)
}

// passBuilds counts each group of the entry that has ended by at as freed.
func (e *entry) passBuilds(at time.Time) {
	for e.freed < len(e.buildSpans) && !e.buildSpans[e.freed].To.IsZero() && !e.buildSpans[e.freed].To.After(at) {
		e.freed++
	}
}

// standing is the entries of a group's chain that still stand in the queue: one that merged is
// in the base branch, and the group holds its change all the same.
func (s *state) standing(ahead []int) []int {
	out := make([]int, 0, len(ahead))
	for _, pull := range ahead {
		if !s.merged[pull] {
			out = append(out, pull)
		}
	}
	return out
}

// start builds the group of one entry on the entries ahead of it. Under capacity mode the group
// runs until its jobs resolve it (state.capacityInputs), and the rule asks no run of it.
func (s *state) start(in *inputs, e *entry, chain []int, at time.Time) {
	ahead := slices.Clone(chain)
	e.builds++
	e.status = statusRunning
	if in.capacity != nil {
		id := e.read.Stay + "/g" + strconv.Itoa(e.builds)
		e.group = &group{ahead: ahead, start: at, id: id, index: len(in.rule.groups)}
		in.rule.groups = append(in.rule.groups, Group{
			ID: id, Repo: in.repo, PullRequest: e.pull, Ahead: ahead, Start: at, Rebuilt: e.builds > 1,
		})
		s.changes = append(s.changes, sim.GroupChange{
			Kind: sim.EventGroupCreated, Group: id, PullRequest: e.pull, Ahead: ahead, Replaces: e.replaced, At: at,
		})
		e.replaced = ""
		return
	}
	length, failed := in.run(e.pull, at)
	e.group = &group{ahead: ahead, start: at, end: at.Add(length), fail: failed}
	in.rule.groups = append(in.rule.groups, Group{
		Repo: in.repo, PullRequest: e.pull, Ahead: ahead, Start: at, End: e.group.end,
		Failed: failed, Rebuilt: e.builds > 1,
	})
}

// capacityInputs takes in what the run's clock brought the queue since its last step under
// capacity mode: each copy a source push or a source's recorded dequeue removes leaves with that
// cause, and each group the job model resolved passes or fails. A resolution of a group the queue
// has since replaced or removed is stale and changes nothing. A change of the queue's settings
// makes the queue's next decision at once, under the settings in force after it: it tries to
// build at the change's instant, and sets its merge again by the new limits.
func (s *state) capacityInputs(in *inputs, at time.Time) {
	moved := false
	for _, removal := range in.capacity.Removals {
		place := slices.IndexFunc(s.entries, func(e *entry) bool { return e.pull == removal.PullRequest })
		if place < 0 {
			continue
		}
		s.leave(in, s.entries[place], false, string(removal.Cause), at)
		moved = true
	}
	for _, resolved := range in.capacity.Resolutions {
		e := s.buildingGroup(resolved.Group)
		if e == nil {
			continue
		}
		e.group.end, e.group.fail = at, !resolved.Passed
		built := &in.rule.groups[e.group.index]
		built.End, built.Failed = at, !resolved.Passed
		e.status = statusFailed
		if resolved.Passed {
			e.status, e.passedBy = statusPassed, 0
			if in.limits.headGreen {
				s.seal(e)
			}
		}
		moved = true
	}
	if in.capacity.SettingsChanged {
		if s.build.IsZero() || at.Before(s.build) {
			s.build = at
		}
		s.mergeAt = time.Time{}
		moved = true
	}
	if moved {
		s.arm(at)
		s.resolve(in, at, mergeDelay)
	}
}

// buildingGroup is the entry whose group of that identity still runs, nil where none does: a
// group the queue replaced or removed since is no group of the queue's now.
func (s *state) buildingGroup(id string) *entry {
	for _, e := range s.entries {
		if e.status == statusRunning && e.group != nil && e.group.id == id {
			return e
		}
	}
	return nil
}

// conflictsAtBuild asks, before the group of a copy is built, whether the copy conflicts with
// what the group would stand on, and stops at the first conflict: the base in force at the copy's
// arrival, each entry the queue merged since that arrival, in the order they merged, and each
// entry standing ahead of it, in the queue's order. Each question says how many changes to the
// groups the step has made before it.
func (s *state) conflictsAtBuild(in *inputs, e *entry) bool {
	question := sim.ConflictQuestion{
		Group: e.read.Stay + "/g" + strconv.Itoa(e.builds+1), Subject: e.read, Point: sim.PointGroupBuild, After: len(s.changes),
	}
	if in.capacity.Conflicts.Conflicts(question) {
		return true
	}
	for _, merged := range s.mergedLog {
		if merged.at.Before(e.read.Arrived) {
			continue
		}
		question.Opposing = merged.read
		if in.capacity.Conflicts.Conflicts(question) {
			return true
		}
	}
	for _, ahead := range s.entries {
		if ahead == e {
			break
		}
		question.Opposing = ahead.read
		if in.capacity.Conflicts.Conflicts(question) {
			return true
		}
	}
	return false
}

// recheck asks again, as the base moves by the merge of merged, whether the copy of each group
// still building conflicts with it, and takes each copy that does out of the queue with the cause
// conflict, which takes back the groups behind it. Each question follows the merge's change.
func (s *state) recheck(in *inputs, merged *entry, at time.Time) {
	var conflicted []*entry
	for _, e := range s.entries {
		if e.group == nil || e.group.id == "" || e.status != statusRunning {
			continue
		}
		question := sim.ConflictQuestion{Group: e.group.id, Subject: e.read, Opposing: merged.read, Point: sim.PointBaseMove, After: len(s.changes)}
		if in.capacity.Conflicts.Conflicts(question) {
			conflicted = append(conflicted, e)
		}
	}
	for _, e := range conflicted {
		s.leave(in, e, false, string(raw.RemovalConflict), at)
	}
}

// finish ends the earliest group run that has come to its end: its entry has passed or failed,
// and another project's entry leaves with the outcome the record gives it.
func (s *state) finish(in *inputs, at time.Time) {
	var done *entry
	for _, e := range s.entries {
		if e.status != statusRunning || e.group == nil || e.group.end.IsZero() || e.group.end.After(at) {
			continue
		}
		if done == nil || e.group.end.Before(done.group.end) {
			done = e
		}
	}
	if done == nil {
		return
	}
	if done.other {
		s.leave(in, done, done.recMerged, done.recCause, at)
		s.resolve(in, at, mergeDelay)
		return
	}
	if done.group.fail {
		done.status = statusFailed
	} else {
		done.status, done.passedBy = statusPassed, 0
		if in.limits.headGreen {
			s.seal(done)
		}
	}
	s.arm(at)
	s.resolve(in, at, mergeDelay)
}

// seal passes every entry the group holds: under the grouping strategy that reads the head of a
// group alone, the last pull request of a group answers for the whole group, so the entries
// ahead of it merge with it, those whose own group failed included, each passed by the head.
func (s *state) seal(head *entry) {
	for _, e := range s.entries {
		if e != head && !e.other && slices.Contains(head.group.ahead, e.pull) {
			e.status, e.passedBy = statusPassed, head.pull
		}
	}
}

// resolve takes out each failed entry that stands at the front and sets the moment the front's
// passed entries merge at: the merge delay after the front first held a passed entry, or, where
// fewer entries have passed than the queue merges at the least, the wait its settings give.
func (s *state) resolve(in *inputs, at time.Time, gap time.Duration) {
	for len(s.entries) > 0 {
		front := s.entries[0]
		if front.status != statusFailed || s.carried(in, front) {
			break
		}
		s.leave(in, front, false, string(raw.RemovalFailedChecks), at)
	}
	if len(s.entries) == 0 || s.entries[0].status != statusPassed {
		s.ready, s.gap, s.met, s.mergeAt = time.Time{}, 0, time.Time{}, time.Time{}
		return
	}
	if s.ready.IsZero() {
		s.ready, s.gap = at, gap
	}
	if s.frontPassed(in.limits.merge) >= in.limits.min {
		if s.met.IsZero() {
			s.met = at
		}
		if due := s.met.Add(s.gap); s.mergeAt.IsZero() || due.Before(s.mergeAt) {
			s.mergeAt = due
		}
		return
	}
	if s.mergeAt.IsZero() {
		wait := s.gap
		if in.limits.wait > wait {
			wait = in.limits.wait
		}
		s.mergeAt = s.ready.Add(wait)
	}
}

// carried says whether a group that is still running holds the entry's change: under the
// grouping strategy that reads the head of a group alone, such a group can carry an entry whose
// own group failed into a merge, so the queue waits for it rather than taking the entry out.
func (s *state) carried(in *inputs, e *entry) bool {
	if !in.limits.headGreen {
		return false
	}
	for _, other := range s.entries {
		if other.status == statusRunning && other.group != nil && slices.Contains(other.group.ahead, e.pull) {
			return true
		}
	}
	return false
}

// frontPassed is how many entries at the front of the queue have passed, up to the group size.
func (s *state) frontPassed(size int) int {
	passed := 0
	for _, e := range s.entries {
		if e.status != statusPassed || passed >= size {
			break
		}
		passed++
	}
	return passed
}

// mergeBatch merges the entries at the front of the queue that have passed, up to the group
// size, and sets the next batch going.
func (s *state) mergeBatch(in *inputs, at time.Time) {
	s.mergeAt = time.Time{}
	var batch []*entry
	for _, e := range s.entries {
		if e.status != statusPassed || len(batch) >= in.limits.merge {
			break
		}
		batch = append(batch, e)
	}
	s.ready, s.gap, s.met = time.Time{}, 0, time.Time{}
	for _, e := range batch {
		s.leave(in, e, true, string(raw.RemovalMerged), at)
	}
	s.resolve(in, at, batchGap)
	s.arm(at)
}

// leave takes an entry out of the queue: a merged entry's change is in the base branch, and
// every group built on an entry that leaves any other way is built again without it. Under
// capacity mode the step names the entry's group merged or removed, and a merge moves the base
// under every group still building, whose copy the rule asks about again (state.recheck).
func (s *state) leave(in *inputs, e *entry, merged bool, cause string, at time.Time) {
	place := slices.Index(s.entries, e)
	if place < 0 {
		return
	}
	s.entries = slices.Delete(s.entries, place, place+1)
	s.out = append(s.out, sim.MergeOutcome{PullRequest: e.pull, Merged: merged, Cause: cause})
	if e.group != nil && e.group.id != "" {
		change := sim.GroupChange{Kind: sim.EventGroupRemoved, Group: e.group.id, PullRequest: e.pull, Reason: cause, At: at}
		if merged {
			change.Kind, change.By = sim.EventGroupMerged, e.passedBy
		}
		s.changes = append(s.changes, change)
	}
	if merged {
		s.merged[e.pull] = true
		s.arm(at)
		if in.capacity != nil {
			s.mergedLog = append(s.mergedLog, mergedEntry{read: e.read, at: at})
			s.recheck(in, e, at)
		}
		return
	}
	s.lastOrderBy = e.pull
	s.invalidate(place, e.pull, e.pull, at)
}

// chainCause names the entry whose transition changed a group's standing chain from standing to
// chain: an entry in standing that is no longer in chain (left without merging), an entry in chain
// that was not in standing (jumped or entered ahead), or the last entry whose move changed queue
// order.
func (s *state) chainCause(standing, chain []int) int {
	for _, pull := range standing {
		if !slices.Contains(chain, pull) {
			return pull
		}
	}
	for _, pull := range chain {
		if !slices.Contains(standing, pull) {
			return pull
		}
	}
	if s.lastOrderBy != 0 {
		return s.lastOrderBy
	}
	return sim.UnattributedChange
}

// recordedRun is one run the record holds: how long it took and whether it failed.
type recordedRun struct {
	length time.Duration
	failed bool
}

// run is how long a group of the pull request runs and whether its checks fail: the run the
// models give where the simulator's run takes its lengths and outcomes from them, which reads
// no run of the window it forecasts (R5); else the recorded run of a group of that pull
// request nearest in start time, where the record holds one; else a run drawn from the pull
// request's own recorded runs; else one drawn from the repository's. A repository the record
// holds no run of at all gives a group that runs noRunLength and passes.
func (in *inputs) run(pull int, at time.Time) (time.Duration, bool) {
	if in.models != nil {
		return in.models()
	}
	if in.record == nil {
		return noRunLength, false
	}
	if length, failed, held := nearestGroup(in.record, pull, at); held {
		return length, failed
	}
	if length, failed, drawn := drawRun(in.draw, in.queue.pullRuns(in.record, pull)); drawn {
		return length, failed
	}
	if length, failed, drawn := drawRun(in.draw, in.queue.repoRuns(in.record)); drawn {
		return length, failed
	}
	return noRunLength, false
}

// nearestGroup is the recorded run of a group of that pull request whose start is nearest to
// at, and whether the record holds one at all.
func nearestGroup(record *window.Repository, pull int, at time.Time) (time.Duration, bool, bool) {
	var near *window.MergeGroup
	for i := range record.MergeGroups {
		group := &record.MergeGroups[i]
		if group.PullRequest != pull || group.Start.IsZero() || !group.End.After(group.Start) {
			continue
		}
		if near == nil || apart(group.Start, at) < apart(near.Start, at) {
			near = group
		}
	}
	if near == nil {
		return 0, false, false
	}
	return near.End.Sub(near.Start), !strings.EqualFold(near.Conclusion, "success"), true
}

// apart is how far two moments stand from each other, whichever comes first.
func apart(a, b time.Time) time.Duration {
	if gap := a.Sub(b); gap >= 0 {
		return gap
	}
	return b.Sub(a)
}

// pullRuns is every recorded run of the pull request's own head.
func (s *state) pullRuns(record *window.Repository, pull int) []recordedRun {
	s.readRecordedRuns(record)
	return s.ofPull[pull]
}

// repoRuns is every recorded run of the repository: the runs of its queue's groups, then the
// runs of its pull requests' own heads.
func (s *state) repoRuns(record *window.Repository) []recordedRun {
	s.readRecordedRuns(record)
	return s.ofRepo
}

// readRecordedRuns reads the record's runs into the queue's own, by pull request and for the
// repository, at the first group that falls back to them: the rule asks for them at every
// group it builds where the record holds no group of that pull request.
func (s *state) readRecordedRuns(record *window.Repository) {
	if s.ofPull != nil {
		return
	}
	s.ofPull = map[int][]recordedRun{}
	for _, group := range record.MergeGroups {
		if group.Start.IsZero() || !group.End.After(group.Start) {
			continue
		}
		s.ofRepo = append(s.ofRepo, recordedRun{
			length: group.End.Sub(group.Start),
			failed: !strings.EqualFold(group.Conclusion, "success"),
		})
	}
	for _, each := range record.PullRequests {
		runs := checkRuns(each.Checks)
		s.ofPull[each.Number] = append(s.ofPull[each.Number], runs...)
		s.ofRepo = append(s.ofRepo, runs...)
	}
}

// checkRuns is each run of a pull request's checks that ran to an end.
func checkRuns(runs []window.CheckRun) []recordedRun {
	var out []recordedRun
	for _, run := range runs {
		if run.Started.IsZero() || !run.Ended.After(run.Started) {
			continue
		}
		out = append(out, recordedRun{
			length: run.Ended.Sub(run.Started),
			failed: !strings.EqualFold(run.Conclusion, "success"),
		})
	}
	return out
}

// drawRun takes one of the runs by the run's own source of merge draws, and says whether there
// was one to take.
func drawRun(source *rand.Rand, runs []recordedRun) (time.Duration, bool, bool) {
	if len(runs) == 0 {
		return 0, false, false
	}
	place := 0
	if source != nil {
		place = source.IntN(len(runs))
	}
	return runs[place].length, runs[place].failed, true
}

// newGitHub reads the parameters a rule's name gave into a queue of GitHub's.
func newGitHub(given sim.Params) (*GitHubRule, error) {
	rule := &GitHubRule{order: orderFIFO, queues: map[string]*state{}}
	if order, named := given["order"]; named {
		if order != orderFIFO && order != orderArrival {
			return nil, fmt.Errorf("the order %q is neither %s nor %s", order, orderFIFO, orderArrival)
		}
		rule.order = order
	}
	for _, each := range []struct {
		name  string
		limit *int
	}{{"build", &rule.build}, {"merge", &rule.merge}} {
		value, named := given[each.name]
		if !named {
			continue
		}
		whole, err := strconv.Atoi(value)
		if err != nil || whole < 1 {
			return nil, fmt.Errorf("%s takes a whole number of one or more, not %q", each.name, value)
		}
		*each.limit = whole
	}
	return rule, nil
}

// queueParams are the parameters both rules of this package take: the queue behind the merge
// window is GitHub's, with the same limits.
func queueParams() []sim.Param {
	return []sim.Param{
		{Name: "order", Doc: "the order of the queue: fifo, the default, with the record's jumps, or arrival"},
		{Name: "build", Doc: "how many group runs the queue builds at once, over the window's own setting"},
		{Name: "merge", Doc: "how many entries the queue merges at once, over the window's own setting"},
	}
}

// mustRegister adds a rule of this package to the simulator's registry. A refusal is a mistake
// of the rule as this package writes it — a name no caller could pick, a doc of more than one
// line — which no input can cause and every run would meet, so it stops the program where it is
// made, as regexp.MustCompile does for a pattern of a package's own.
func mustRegister(rule sim.Rule[sim.MergeRule]) {
	if err := sim.Register(sim.Rules, sim.Merge, rule); err != nil {
		panic(err)
	}
}

func init() {
	mustRegister(sim.Rule[sim.MergeRule]{
		Name:   "github-queue",
		Doc:    "GitHub's merge queue: entries in order, each group built on the entries ahead, merges in batches",
		Params: queueParams(),
		New:    func(given sim.Params) (sim.MergeRule, error) { return newGitHub(given) },
	})
}
