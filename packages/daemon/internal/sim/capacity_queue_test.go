package sim_test

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim"
	_ "github.com/sjawhar/legion/daemon/internal/sim/queue"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// capRepo is the repository of these capacity runs, whose merge queue builds up to five groups
// at once and merges one entry at a time.
const capRepo = "acme/repo-1"

// capAt is a moment of the fixtures' day, written as a clock: "10:00", "10:15:30" or
// "10:15:30.5".
func capAt(t *testing.T, clock string) time.Time {
	t.Helper()
	if strings.Count(clock, ":") == 1 {
		clock += ":00"
	}
	moment, err := time.Parse(time.RFC3339Nano, "2001-03-05T"+clock+"Z")
	if err != nil {
		t.Fatalf("the clock %q is no moment of the fixtures' day: %v", clock, err)
	}
	return moment.UTC()
}

// capMoment is capAt, or the zero time for "".
func capMoment(t *testing.T, clock string) time.Time {
	t.Helper()
	if clock == "" {
		return time.Time{}
	}
	return capAt(t, clock)
}

// capWindow is the window of these runs, from 08:00 to 20:00: one repository whose base branch
// took c0 at 07:00 and c1 at 09:00, each changing b.go alone, and whose queue's settings build
// five groups at once and merge one entry at a time, with the pull requests given.
func capWindow(t *testing.T, pulls ...window.PullRequest) window.Window {
	t.Helper()
	params := window.QueueParams{MaxEntriesToBuild: 5, MaxEntriesToMerge: 1, MinEntriesToMerge: 1}
	return window.Window{
		Format:       window.Format,
		Project:      "ACME",
		From:         capAt(t, "08:00"),
		To:           capAt(t, "20:00"),
		Caps:         []window.CapAt{{At: capAt(t, "00:00"), Cap: 2}},
		TickInterval: window.Duration(2 * time.Hour),
		Issues:       map[string]*window.Issue{},
		Paths:        []string{"a.go", "b.go"},
		PathSets:     [][]int{{0}, {1}},
		Repositories: map[string]*window.Repository{capRepo: {
			BaseBranch: "main",
			BaseCommits: []window.BaseCommit{
				{SHA: "c0", At: capAt(t, "07:00"), PathSet: 1},
				{SHA: "c1", At: capAt(t, "09:00"), PathSet: 1},
			},
			QueueSettings: []window.QueueSettings{{From: capAt(t, "00:00"), Params: &params, Source: "history"}},
			PullRequests:  pulls,
		}},
	}
}

// capPull is an open pull request into main standing on head from 08:30, which git did not read,
// with the queue stays given.
func capPull(t *testing.T, number int, head string, stays ...window.QueueStay) window.PullRequest {
	t.Helper()
	return window.PullRequest{
		Number: number, Base: "main", State: "open",
		Heads:      []window.PRHead{{SHA: head, At: capAt(t, "08:30"), PathSet: -1}},
		QueueStays: stays,
	}
}

// capRead is the pull request with each of its heads read by git: from c0, changing a.go alone,
// so no commit of the base chain up to c1 changes a path of it and it merges clean with that base.
func capRead(pull window.PullRequest) window.PullRequest {
	pull.Heads = slices.Clone(pull.Heads)
	for i := range pull.Heads {
		pull.Heads[i].PathSet, pull.Heads[i].MergeBase, pull.Heads[i].Tip = 0, "c0", "c1"
	}
	return pull
}

// capStay is one recorded queue stay, merged where its cause says so and still standing where it
// gives no exit.
func capStay(t *testing.T, entered, exited, cause string) window.QueueStay {
	t.Helper()
	return window.QueueStay{Entered: capAt(t, entered), Exited: capMoment(t, exited), ExitCause: cause, Merged: cause == "merged"}
}

// capID is the identity of copy k of the pull request number, as an arrival manifest writes it.
func capID(number, k int) string {
	return capRepo + "#" + strconv.Itoa(number) + "/" + strconv.Itoa(k)
}

// capCopy is copy k of the pull request number on head, arriving at the ready second given.
func capCopy(t *testing.T, number, k int, head, ready string) sim.CapacityArrival {
	t.Helper()
	return sim.CapacityArrival{ID: capID(number, k), Repo: capRepo, PullRequest: number, Head: head, ReadyAt: capAt(t, ready)}
}

// capModel is a copy conflict model fitted on ten stretches, conflicts of them in a conflict:
// none gives a chance of none, ten a chance of one, and five an even chance.
func capModel(conflicts int) *sim.ConflictModel {
	return &sim.ConflictModel{Stretches: 10, Conflicts: conflicts}
}

// capOptions are the options of a simulated_historical capacity run of the copies given under the
// fitted scenario, with the job model and copy conflict model given.
func capOptions(jobs *capJobs, model *sim.ConflictModel, arrivals ...sim.CapacityArrival) sim.Options {
	return sim.Options{
		Admission: "main+cap=2", Merge: "github-queue", Priority: "rank", Seed: 1,
		Capacity: &sim.CapacityOptions{
			Mode: sim.ModeSimulatedHistorical, Arrivals: arrivals, Scenario: sim.CopyScenarioFitted,
			Conflicts: model, Jobs: jobs,
		},
	}
}

// capResult is a capacity run's result with every record the run made, which the test keeps
// whole through an event log of its own (sim.EventLog), as the run keeps none: its Capacity is the
// run's report beside those records.
type capResult struct {
	sim.Result
	Capacity *capReport
}

// capReport is a capacity run's report and its records in their order.
type capReport struct {
	*sim.CapacityReport
	Events []sim.CapacityEvent
	Start  sim.CapacityStart
}

// capRun runs w under opts, failing the test where the run refuses, with an event log of the
// test's own among the run's readers.
func capRun(t *testing.T, w window.Window, opts sim.Options) capResult {
	t.Helper()
	log := &sim.EventLog{}
	if opts.Capacity != nil {
		capacity := *opts.Capacity
		capacity.Events = append(slices.Clone(capacity.Events), log)
		opts.Capacity = &capacity
	}
	got, err := sim.Run(w, opts)
	if err != nil {
		t.Fatalf("the capacity run: %v", err)
	}
	if got.Capacity == nil {
		t.Fatal("the capacity run answered no capacity report")
	}
	return capResult{Result: got, Capacity: &capReport{CapacityReport: got.Capacity, Events: log.Events, Start: log.Start}}
}

// capJobs is the job model of these runs: each group's jobs report a run after its creation,
// passing unless the test fails that group, by its identity, and failing at its deadline where
// the test times it out; with draws set, the outcome of each group's one job is drawn from the
// run's source keyed by that job's identity instead. It keeps each group it was told of and each
// resolution it gave. It holds no required checks of its own, so it sets no deadline for the run
// to wake it at, and no work of it stands apart from the groups or waits for the queue's front.
type capJobs struct {
	runs     time.Duration
	failed   map[string]bool
	timedOut map[string]bool
	draws    bool
	due      []capDue
	created  []sim.JobGroup
	ended    map[string]string
	outcomes map[sim.JobKey]bool
	resolved []capResolved
}

// capDue is a group whose jobs report at a moment.
type capDue struct {
	group sim.JobGroup
	at    time.Time
}

// capResolved is a resolution the job model gave.
type capResolved struct {
	group  string
	at     time.Time
	passed bool
}

// newCapJobs is a job model whose groups' jobs report runs after each group's creation.
func newCapJobs(runs time.Duration) *capJobs {
	return &capJobs{
		runs: runs, failed: map[string]bool{}, timedOut: map[string]bool{},
		ended: map[string]string{}, outcomes: map[sim.JobKey]bool{},
	}
}

// Begin has no work apart from the groups to start.
func (j *capJobs) Begin(sim.JobClock) {}

// GroupCreated starts the group's jobs, which report a run later, and answers no required check
// and no deadline.
func (j *capJobs) GroupCreated(group sim.JobGroup, clock sim.JobClock) sim.GroupChecks {
	j.created = append(j.created, group)
	at := clock.Now().Add(j.runs)
	j.due = append(j.due, capDue{group: group, at: at})
	clock.WakeAt(at)
	return sim.GroupChecks{}
}

// GroupAtFront changes nothing: no job of these groups waits for the queue's front.
func (j *capJobs) GroupAtFront(string, int, sim.JobClock) {}

// GroupEnded keeps why the queue ended the group.
func (j *capJobs) GroupEnded(group string, reason string, _ int, _ sim.JobClock) {
	j.ended[group] = reason
}

// Deadline is never asked: these groups set none.
func (j *capJobs) Deadline(group string, _ sim.JobClock) {
	panic("the run woke the queue tests' job model at a deadline it never set, of " + group)
}

// Wake resolves each group whose jobs report by the clock's moment.
func (j *capJobs) Wake(clock sim.JobClock) {
	now := clock.Now()
	var later []capDue
	for _, due := range j.due {
		if due.at.After(now) {
			later = append(later, due)
			continue
		}
		passed := !j.failed[due.group.ID] && !j.timedOut[due.group.ID]
		if j.draws {
			key := sim.JobKey{Copy: due.group.Copy, Group: due.group.ID, Workflow: ".github/workflows/ci.yaml", Job: "ci-ok", Attempt: 1}
			passed = clock.Draw(key).Float64() < 0.5
			j.outcomes[key] = passed
		}
		j.resolved = append(j.resolved, capResolved{group: due.group.ID, at: now, passed: passed})
		// The group's jobs report at a moment its creation set, which causes the resolution.
		clock.Resolve(due.group.ID, sim.GroupResolution{Passed: passed, TimedOut: j.timedOut[due.group.ID], Cause: new(due.group.Event)})
	}
	j.due = later
}

// capEvents is each record of the run of that kind, of the copy named or of any copy for "".
func capEvents(got capResult, kind sim.CapacityEventKind, of string) []sim.CapacityEvent {
	var out []sim.CapacityEvent
	for _, ev := range got.Capacity.Events {
		if ev.Kind == kind && (of == "" || ev.Copy == of) {
			out = append(out, ev)
		}
	}
	return out
}

// capStayRecord is the record of that kind of the stay named, failing the test where the run made
// none.
func capStayRecord(t *testing.T, got capResult, kind sim.CapacityEventKind, stay string) sim.CapacityEvent {
	t.Helper()
	for _, ev := range got.Capacity.Events {
		if ev.Kind == kind && ev.Stay != nil && ev.Stay.Stay == stay {
			return ev
		}
	}
	t.Fatalf("the run made no %s record of the stay %s; its records:\n%s", kind, stay, capShow(got))
	return sim.CapacityEvent{}
}

// capGroupRecord is the record of that kind of the group named, failing the test where the run
// made none.
func capGroupRecord(t *testing.T, got capResult, kind sim.CapacityEventKind, group string) sim.CapacityEvent {
	t.Helper()
	for _, ev := range got.Capacity.Events {
		if ev.Kind == kind && ev.Group != nil && ev.Group.Group == group {
			return ev
		}
	}
	t.Fatalf("the run made no %s record of the group %s; its records:\n%s", kind, group, capShow(got))
	return sim.CapacityEvent{}
}

// capShow is the run's records as a person reads them, one a line.
func capShow(got capResult) string {
	var b strings.Builder
	for _, ev := range got.Capacity.Events {
		fmt.Fprintf(&b, "%s %s %s", ev.At.UTC().Format("15:04:05.9"), ev.Kind, ev.Copy)
		switch {
		case ev.Stay != nil:
			fmt.Fprintf(&b, " stay=%s reason=%s cause=%s matched=%t reentry=%s delay=%s",
				ev.Stay.Stay, ev.Stay.Reason, ev.Stay.RunCause, ev.Stay.Matched, ev.Stay.ReEntryOrigin, ev.Stay.ReEntryDelay)
		case ev.Group != nil:
			fmt.Fprintf(&b, " group=%s outcome=%s replaces=%s members=%v", ev.Group.Group, ev.Group.Outcome, ev.Group.Replaces, ev.Group.Members)
		case ev.Conflict != nil:
			fmt.Fprintf(&b, " question=%s conflict=%t source=%s reason=%s reused=%t",
				ev.Conflict.Question, ev.Conflict.Conflict, ev.Conflict.Source, ev.Conflict.Reason, ev.Conflict.Reused)
		case ev.Outcome != nil:
			fmt.Fprintf(&b, " outcome=%s %s", ev.Outcome.Outcome, ev.Outcome.Reason)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// capIssue is ACME-1, whose pull request is #10: it plans from 09:00 and merges from 09:30 to
// its close at 10:00, and records an explicit merge order behind ACME-9.
func capIssue(t *testing.T) *window.Issue {
	t.Helper()
	return &window.Issue{
		Key: "ACME-1", Project: "ACME", Repo: capRepo,
		Status:       []window.StatusAt{{At: capAt(t, "09:00"), Status: "todo"}},
		Labels:       []window.LabelsAt{{At: capAt(t, "09:00"), Labels: []string{"legion"}}},
		Predecessors: []window.PredecessorLink{{Predecessor: "ACME-9", From: capAt(t, "08:00")}},
		Timeline: window.IssueTimeline{
			Segments: []window.WorkSegment{
				{Phase: string(phase.Planning), Start: capAt(t, "09:00"), End: capAt(t, "09:30"), EndedBy: "move"},
				{Phase: string(phase.Merging), Start: capAt(t, "09:30"), End: capAt(t, "10:00"), EndedBy: "move"},
			},
			Leaves: []window.Leave{{At: capAt(t, "10:00"), Status: "done"}},
		},
	}
}

// refusedLengths is forecast lengths a capacity run must refuse: no draw of it may be made.
type refusedLengths struct{}

func (refusedLengths) Segment(phase.Phase, *rand.Rand) sim.Work {
	panic("a capacity run drew a segment")
}
func (refusedLengths) SendBack(phase.Phase, *rand.Rand) (string, phase.Phase) {
	panic("a capacity run drew a send-back")
}
func (refusedLengths) Stay(string, bool, *rand.Rand) (time.Duration, bool) {
	panic("a capacity run drew a stay")
}
func (refusedLengths) GroupRun(string, *rand.Rand) (time.Duration, bool) {
	panic("a capacity run drew a group run")
}
func (refusedLengths) Removal(string, *rand.Rand) string { panic("a capacity run drew a removal") }
func (refusedLengths) ReEnter(string, *rand.Rand) time.Duration {
	panic("a capacity run drew a re-entry")
}
func (refusedLengths) Answer(*rand.Rand) time.Duration { panic("a capacity run drew an answer") }
func (refusedLengths) From(sim.Drawn) string           { return "lengths a capacity run refuses" }

// A capacity run takes its own models and no forecast lengths: options that carry both are
// refused before anything runs, and the same capacity input alone runs.
func TestCapacityModeTakesNoForecastLengths(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		lengths sim.Lengths
		refused bool
	}{
		{name: "capacity input alone runs"},
		{name: "capacity input beside forecast lengths is refused", lengths: refusedLengths{}, refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := capWindow(t, capPull(t, 10, "h10"))
			opts := capOptions(newCapJobs(10*time.Minute), capModel(0), capCopy(t, 10, 1, "h10", "10:00"))
			opts.Lengths = row.lengths
			got, err := sim.Run(w, opts)
			switch {
			case row.refused && (err == nil || !strings.Contains(err.Error(), "no forecast lengths")):
				t.Errorf("the run of capacity input and forecast lengths answered %v; want a refusal naming the forecast lengths", err)
			case !row.refused && err != nil:
				t.Errorf("the run of capacity input alone was refused: %v", err)
			case !row.refused && got.Capacity == nil:
				t.Error("the run of capacity input alone answered no capacity report")
			}
		})
	}
}

// Two copies of one source arriving at one second are two entries: each enters under a stay of
// its own, builds a group of its own and merges, and neither touches the source's issue, whose
// run is the same with one copy as with two. Each copy drops the source issue's explicit merge
// order, and the source's own recorded stay is not replayed beside them.
func TestTwoCopiesOfOneSourceAtOneSecondKeepTheirOwnState(t *testing.T) {
	t.Parallel()
	fixture := func() window.Window {
		pull := capPull(t, 10, "h10", capStay(t, "09:40", "10:00", "merged"))
		pull.Issue = "ACME-1"
		w := capWindow(t, pull)
		w.Issues["ACME-1"] = capIssue(t)
		return w
	}
	one := capRun(t, fixture(), capOptions(newCapJobs(10*time.Minute), capModel(0), capCopy(t, 10, 1, "h10", "10:00")))
	got := capRun(t, fixture(), capOptions(newCapJobs(10*time.Minute), capModel(0),
		capCopy(t, 10, 1, "h10", "10:00"), capCopy(t, 10, 2, "h10", "10:00")))
	stays, groups := map[string]bool{}, map[string]bool{}
	for k := 1; k <= 2; k++ {
		id := capID(10, k)
		entered := capEvents(got, sim.EventQueueEntered, id)
		created := capEvents(got, sim.EventGroupCreated, id)
		outcomes := capEvents(got, sim.EventCopyOutcome, id)
		if len(entered) != 1 || len(created) != 1 || len(outcomes) != 1 || outcomes[0].Outcome.Outcome != sim.OutcomeMerged {
			t.Fatalf("%s entered %d times, built %d groups and had %d outcomes; want one stay, one group and a merge:\n%s",
				id, len(entered), len(created), len(outcomes), capShow(got))
		}
		if want := id + "/s1"; entered[0].Stay.Stay != want {
			t.Errorf("%s entered as the stay %s; want %s", id, entered[0].Stay.Stay, want)
		}
		if want := id + "/s1/g1"; created[0].Group.Group != want {
			t.Errorf("%s built the group %s; want %s", id, created[0].Group.Group, want)
		}
		stays[entered[0].Stay.Stay], groups[created[0].Group.Group] = true, true
		capStayRecord(t, got, sim.EventQueueStayEnded, id+"/s1")
	}
	if len(stays) != 2 || len(groups) != 2 {
		t.Errorf("the two copies stood in the stays %v and the groups %v; want two of each", stays, groups)
	}
	if !reflect.DeepEqual(got.Issues, one.Issues) {
		t.Errorf("the source's issue ran %+v with two copies and %+v with one; a copy touches no issue", got.Issues, one.Issues)
	}
	if got.Capacity.DroppedPredecessorLinks != 2 || one.Capacity.DroppedPredecessorLinks != 1 {
		t.Errorf("two copies dropped %d predecessor links and one copy %d; want one for each copy",
			got.Capacity.DroppedPredecessorLinks, one.Capacity.DroppedPredecessorLinks)
	}
	if len(got.Capacity.RetainedStays) != 0 {
		t.Errorf("the run kept the recorded stays %+v beside the copies; want none of the source's", got.Capacity.RetainedStays)
	}
}

// A copy of another project's pull request is a full entry: its source class is rest, it builds a
// group whose jobs run, and it merges when they pass, at 10:10:23.5, not when the record shows
// its source leaving the queue (10:20); the source's recorded stay is not replayed beside it.
func TestACopyOfAnotherProjectsPullRequestIsAFullEntry(t *testing.T) {
	t.Parallel()
	pull := capPull(t, 30, "h30", capStay(t, "10:05", "10:20", "merged"))
	pull.OtherProject = true
	w := capWindow(t, pull)
	w.Repositories[capRepo].MergeGroups = []window.MergeGroup{
		{PullRequest: 30, Base: "main", Start: capAt(t, "10:06"), End: capAt(t, "10:19"), Conclusion: "success"},
	}
	jobs := newCapJobs(10 * time.Minute)
	id := capID(30, 1)
	got := capRun(t, w, capOptions(jobs, capModel(0), capCopy(t, 30, 1, "h30", "10:00")))
	arrival := capEvents(got, sim.EventReadyArrival, id)
	if len(arrival) != 1 || arrival[0].Arrival.SourceClass != sim.SourceRest {
		t.Fatalf("the copy of another project's pull request arrived as %+v; want one arrival of the source class rest", arrival)
	}
	created := capGroupRecord(t, got, sim.EventGroupCreated, id+"/s1/g1")
	if !slices.Equal(created.Group.Members, []string{id}) {
		t.Errorf("the copy's group holds %v; want the copy alone", created.Group.Members)
	}
	if len(jobs.created) != 1 || jobs.created[0].Copy != id {
		t.Errorf("the job model ran the groups %+v; want the copy's one group", jobs.created)
	}
	ended := capStayRecord(t, got, sim.EventQueueStayEnded, id+"/s1")
	if ended.Stay.Reason != sim.OutcomeMerged || !ended.At.Equal(capAt(t, "10:10:23.5")) {
		t.Errorf("the copy's stay ended %s at %s; want merged at 10:10:23.5, after its own jobs", ended.Stay.Reason, ended.At)
	}
	if len(got.Capacity.RetainedStays) != 0 {
		t.Errorf("the run replayed the recorded stays %+v beside the copy", got.Capacity.RetainedStays)
	}
}

// A conflict found as a group is built removes the copy whose group it is, with the cause
// conflict, and no other entry. Four copies build at 10:00:10; the front one's jobs fail at
// 10:10:10, which takes back every group behind it, and a recorded stay of #60 merges at
// 10:10:20. At the rebuild the copy of #20 conflicts with #60, by git's verdict of the two heads,
// and leaves; the copy ahead of it builds its group and merges, the merged entry stays merged,
// and the group behind is built again without the copy removed. The fitted scenario and both
// bounds take that one path.
func TestAConflictRemovesOnlyTheEntryBeingBuilt(t *testing.T) {
	t.Parallel()
	ahead, subject, behind := capID(10, 1), capID(20, 1), capID(40, 1)
	for _, scenario := range []sim.CopyScenario{sim.CopyScenarioFitted, sim.CopyScenarioAllConflict, sim.CopyScenarioNoConflict} {
		t.Run(string(scenario), func(t *testing.T) {
			t.Parallel()
			w := capWindow(t,
				capPull(t, 10, "h10"), capPull(t, 20, "h20"), capPull(t, 30, "h30"), capPull(t, 40, "h40"),
				capPull(t, 60, "h60", capStay(t, "10:05", "10:10:20", "merged")))
			repo := w.Repositories[capRepo]
			repo.HeadSHAs = []string{"h10", "h20", "h30", "h40", "h60"}
			repo.PairVerdicts = []window.PairVerdict{
				{PR1: 10, Head1: 0, PR2: 60, Head2: 4},
				{PR1: 20, Head1: 1, PR2: 60, Head2: 4, Conflict: true, PathCount: 1},
				{PR1: 40, Head1: 3, PR2: 60, Head2: 4},
			}
			jobs := newCapJobs(10 * time.Minute)
			jobs.failed[capID(30, 1)+"/s1/g1"] = true
			opts := capOptions(jobs, capModel(0),
				capCopy(t, 30, 1, "h30", "10:00"), capCopy(t, 10, 1, "h10", "10:00:01"),
				capCopy(t, 20, 1, "h20", "10:00:02"), capCopy(t, 40, 1, "h40", "10:00:03"))
			opts.Capacity.Scenario = scenario
			got := capRun(t, w, opts)

			removed := capStayRecord(t, got, sim.EventQueueStayEnded, subject+"/s1")
			if removed.Stay.RunCause != raw.RemovalConflict || !removed.At.Equal(capAt(t, "10:10:30")) {
				t.Errorf("the copy of #20 left %s at %s; want the cause conflict at its rebuild, 10:10:30\n%s",
					removed.Stay.RunCause, removed.At, capShow(got))
			}
			var question *sim.ConflictRecord
			for _, ev := range capEvents(got, sim.EventConflictEvaluated, subject) {
				if ev.Conflict.Conflict {
					question = ev.Conflict
				}
			}
			if question == nil || question.Opposing != capRepo+"#60" || question.Source != sim.FromGitHeads ||
				question.Point != sim.PointGroupBuild || question.Group != subject+"/s1/g2" {
				t.Errorf("the conflict that removed the copy of #20 was %+v; want git's verdict against #60 as its second group was built", question)
			}
			if stays := capStayRecord(t, got, sim.EventQueueStayEnded, ahead+"/s1"); stays.Stay.Reason != sim.OutcomeMerged {
				t.Errorf("the copy ahead of the one removed left %s; want it merged", stays.Stay.RunCause)
			}
			rebuilt := capGroupRecord(t, got, sim.EventGroupCreated, behind+"/s1/g2")
			if rebuilt.Group.Replaces != behind+"/s1/g1" || !slices.Equal(rebuilt.Group.Members, []string{ahead, behind}) {
				t.Errorf("the group behind was built again as %+v; want it to replace its first group and stand on the copy ahead alone", *rebuilt.Group)
			}
			if replaced := capGroupRecord(t, got, sim.EventGroupReplaced, behind+"/s1/g1"); replaced.Group.Replacement != behind+"/s1/g2" {
				t.Errorf("the first group behind names %q as its replacement; want %s", replaced.Group.Replacement, behind+"/s1/g2")
			}
			conflicts := 0
			for _, ev := range capEvents(got, sim.EventQueueStayEnded, "") {
				if ev.Stay.RunCause == raw.RemovalConflict {
					conflicts++
				}
			}
			if conflicts != 1 {
				t.Errorf("%d stays ended with the cause conflict; want the copy of #20's alone\n%s", conflicts, capShow(got))
			}
			if len(got.Capacity.RetainedStays) != 1 || got.Capacity.RetainedStays[0].PullRequest != 60 {
				t.Errorf("the run kept the recorded stays %+v; want #60's alone", got.Capacity.RetainedStays)
			}
		})
	}
}

// The record's verdicts come before the model: git's verdict of the source head against the base
// in force at the copy's arrival, and git's verdict of the two source heads. Under a model that
// answers every question with a conflict, a copy each verdict holds clean builds and merges, and
// the same copy with no verdict to read is removed by the model.
func TestARecordedVerdictComesBeforeTheModel(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		read   bool
		pair   bool
		copies []int
		source sim.ConflictSource
		merged bool
	}{
		{name: "the source head's verdict against the base at arrival", read: true, copies: []int{10}, source: sim.FromGitBase, merged: true},
		{name: "the source heads' pair verdict", read: true, pair: true, copies: []int{10, 20}, source: sim.FromGitHeads, merged: true},
		{name: "no verdict leaves the question to the model", copies: []int{10}, source: sim.FromModel},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pulls := []window.PullRequest{capPull(t, 10, "h10"), capPull(t, 20, "h20")}
			if row.read {
				pulls = []window.PullRequest{capRead(pulls[0]), capRead(pulls[1])}
			}
			w := capWindow(t, pulls...)
			if row.pair {
				repo := w.Repositories[capRepo]
				repo.HeadSHAs = []string{"h10", "h20"}
				repo.PairVerdicts = []window.PairVerdict{{PR1: 20, Head1: 1, PR2: 10, Head2: 0}}
			}
			var arrivals []sim.CapacityArrival
			for at, number := range row.copies {
				arrivals = append(arrivals, capCopy(t, number, 1, "h"+strconv.Itoa(number), "10:00:0"+strconv.Itoa(at)))
			}
			got := capRun(t, w, capOptions(newCapJobs(10*time.Minute), capModel(10), arrivals...))
			last := capID(row.copies[len(row.copies)-1], 1)
			evaluated := capEvents(got, sim.EventConflictEvaluated, last)
			if len(evaluated) == 0 {
				t.Fatalf("the run asked no conflict question of %s\n%s", last, capShow(got))
			}
			decisive := evaluated[len(evaluated)-1].Conflict
			if decisive.Source != row.source || decisive.Conflict == row.merged {
				t.Errorf("the last question of %s was answered %t by %s; want %t by %s\n%s",
					last, decisive.Conflict, decisive.Source, !row.merged, row.source, capShow(got))
			}
			ended := capStayRecord(t, got, sim.EventQueueStayEnded, last+"/s1")
			if merged := ended.Stay.Reason == sim.OutcomeMerged; merged != row.merged {
				t.Errorf("%s left %s/%s; want merged %t", last, ended.Stay.Reason, ended.Stay.RunCause, row.merged)
			}
		})
	}
}

// A copy whose source head has no verdict of git's against the base at its arrival is answered
// by the copy conflict model under the reason missing_base_verdict, against c1, the base in force
// at its arrival: a model of a conflict every time removes it as its group is built, with the
// cause conflict, and a model of none lets it merge. The reason is counted and the model named.
func TestAMissingBaseVerdictUsesTheModelUnderItsReason(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		conflicts int
		conflict  bool
	}{
		{name: "a model of a conflict every time", conflicts: 10, conflict: true},
		{name: "a model of no conflict", conflicts: 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			id := capID(10, 1)
			got := capRun(t, capWindow(t, capPull(t, 10, "h10")),
				capOptions(newCapJobs(10*time.Minute), capModel(row.conflicts), capCopy(t, 10, 1, "h10", "10:00")))
			evaluated := capEvents(got, sim.EventConflictEvaluated, id)
			if len(evaluated) != 1 {
				t.Fatalf("the run asked %d questions of the copy; want its base's alone\n%s", len(evaluated), capShow(got))
			}
			base := evaluated[0].Conflict
			if base.Source != sim.FromModel || base.Reason != sim.ReasonMissingBaseVerdict || base.InitialBase != "c1" ||
				base.Opposing != "" || base.Conflict != row.conflict {
				t.Errorf("the base question was answered %+v; want the model's %t under missing_base_verdict against c1", *base, row.conflict)
			}
			if n := got.Capacity.Conflicts.ByReason[sim.ReasonMissingBaseVerdict]; n != 1 {
				t.Errorf("the run counted %d decisions under missing_base_verdict; want 1", n)
			}
			ended := capStayRecord(t, got, sim.EventQueueStayEnded, id+"/s1")
			switch {
			case row.conflict && (ended.Stay.RunCause != raw.RemovalConflict || !ended.At.Equal(capAt(t, "10:00:10"))):
				t.Errorf("the copy left %s at %s; want the cause conflict as its group was built at 10:00:10", ended.Stay.RunCause, ended.At)
			case !row.conflict && ended.Stay.Reason != sim.OutcomeMerged:
				t.Errorf("the copy left %s; want it merged", ended.Stay.RunCause)
			}
			named := false
			for _, each := range got.Capacity.Distributions {
				named = named || (strings.Contains(each.Name, "conflict") && strings.Contains(each.From, "copy conflict model") && each.Draws == 1)
			}
			if !named {
				t.Errorf("the capacity report names the distributions %+v; want the copy conflict model's one draw", got.Capacity.Distributions)
			}
		})
	}
}

// A pair of heads is decided once a run: the copy arriving at 10:05 asks about the copy ahead of
// it as its group is built, and again when that copy merges under its building group at
// 10:10:23.5, where the answer is given again as a reuse that names the first question, with no
// new draw.
func TestAPairIsDecidedOnce(t *testing.T) {
	t.Parallel()
	ahead, subject := capID(10, 1), capID(20, 1)
	got := capRun(t, capWindow(t, capPull(t, 10, "h10"), capPull(t, 20, "h20")),
		capOptions(newCapJobs(10*time.Minute), capModel(0), capCopy(t, 10, 1, "h10", "10:00"), capCopy(t, 20, 1, "h20", "10:05")))
	var pair []*sim.ConflictRecord
	for _, ev := range capEvents(got, sim.EventConflictEvaluated, subject) {
		if ev.Conflict.Opposing == ahead {
			pair = append(pair, ev.Conflict)
		}
	}
	if len(pair) != 2 {
		t.Fatalf("the copy was asked about the copy ahead %d times; want twice, at its build and at that copy's merge\n%s", len(pair), capShow(got))
	}
	first, again := pair[0], pair[1]
	if first.Reused || first.Point != sim.PointGroupBuild || first.Reason != sim.ReasonMissingPairVerdict {
		t.Errorf("the first question of the pair was %+v; want a decision of the model as the group was built", *first)
	}
	if !again.Reused || again.Point != sim.PointBaseMove || again.Original != first.Question || again.Conflict != first.Conflict {
		t.Errorf("the second question of the pair was %+v; want a reuse of %s at the base move", *again, first.Question)
	}
	if counts := got.Capacity.Conflicts; counts.Evaluated != 3 || counts.Reused != 1 {
		t.Errorf("the run decided %d questions and reused %d; want the two bases and the pair decided and the pair reused once", counts.Evaluated, counts.Reused)
	}
	for _, each := range got.Capacity.Distributions {
		if strings.Contains(each.From, "copy conflict model") && each.Draws != 3 {
			t.Errorf("the copy conflict model was drawn %d times; want 3, none for the reuse", each.Draws)
		}
	}
}

// capDecisions is each question a run decided, by its identity, with its answer and reason.
func capDecisions(got capResult) map[string]sim.ConflictRecord {
	out := map[string]sim.ConflictRecord{}
	for _, ev := range capEvents(got, sim.EventConflictEvaluated, "") {
		if !ev.Conflict.Reused {
			out[ev.Conflict.Question] = *ev.Conflict
		}
	}
	return out
}

// capScenarioRuns runs w under each copy conflict scenario, with a job model each run makes.
func capScenarioRuns(t *testing.T, w func() window.Window, jobs func() *capJobs, arrivals ...sim.CapacityArrival) map[sim.CopyScenario]capResult {
	t.Helper()
	runs := map[sim.CopyScenario]capResult{}
	for _, scenario := range []sim.CopyScenario{sim.CopyScenarioFitted, sim.CopyScenarioAllConflict, sim.CopyScenarioNoConflict} {
		opts := capOptions(jobs(), capModel(5), arrivals...)
		opts.Capacity.Scenario = scenario
		runs[scenario] = capRun(t, w(), opts)
	}
	return runs
}

// capBoundsWindow is the window of the scenario runs: three sources whose heads git read clean
// against the base, sharing a.go, so every pair of copies is the model's at an even chance.
func capBoundsWindow(t *testing.T) func() window.Window {
	return func() window.Window {
		return capWindow(t, capRead(capPull(t, 10, "h10")), capRead(capPull(t, 20, "h20")), capRead(capPull(t, 40, "h40")))
	}
}

// The two bounds change only the questions between two copies of one source: every question
// between copies of two sources that the fitted scenario and both bounds ask is answered alike in
// all three, each pair of copies of one source is in conflict under all_conflict and in none
// under no_conflict, and every such pair is counted.
func TestTheBoundsChangeOnlySameSourcePairs(t *testing.T) {
	t.Parallel()
	runs := capScenarioRuns(t, capBoundsWindow(t), func() *capJobs { return newCapJobs(10 * time.Minute) },
		capCopy(t, 10, 1, "h10", "10:00"), capCopy(t, 10, 2, "h10", "10:00"),
		capCopy(t, 20, 1, "h20", "10:00:01"), capCopy(t, 40, 1, "h40", "10:00:02"))
	fitted := capDecisions(runs[sim.CopyScenarioFitted])
	all, none := capDecisions(runs[sim.CopyScenarioAllConflict]), capDecisions(runs[sim.CopyScenarioNoConflict])
	shared := 0
	for question, decision := range fitted {
		allOf, inAll := all[question]
		noneOf, inNone := none[question]
		if decision.Reason == sim.ReasonSameSourceCopy || !inAll || !inNone {
			continue
		}
		shared++
		if allOf.Conflict != decision.Conflict || noneOf.Conflict != decision.Conflict {
			t.Errorf("%s was answered %t fitted, %t under all_conflict and %t under no_conflict; a bound changes no pair of two sources",
				question, decision.Conflict, allOf.Conflict, noneOf.Conflict)
		}
	}
	if shared == 0 {
		t.Fatalf("the three scenarios shared no question between copies of two sources\nfitted:\n%s", capShow(runs[sim.CopyScenarioFitted]))
	}
	for scenario, want := range map[sim.CopyScenario]bool{sim.CopyScenarioAllConflict: true, sim.CopyScenarioNoConflict: false} {
		same := 0
		for _, decision := range capDecisions(runs[scenario]) {
			if decision.Reason != sim.ReasonSameSourceCopy {
				continue
			}
			same++
			if decision.Conflict != want {
				t.Errorf("under %s the copies of one source were answered %t; want %t", scenario, decision.Conflict, want)
			}
		}
		if same == 0 || runs[scenario].Capacity.Conflicts.SameSourcePairs != same {
			t.Errorf("under %s the run decided %d pairs of one source and counted %d; want them decided and counted",
				scenario, same, runs[scenario].Capacity.Conflicts.SameSourcePairs)
		}
	}
}

// A removal for failed checks keeps that cause, whether a required check failed or the checks'
// deadline failed the group, and draws no cause of the forecast's: the source's first recorded
// removal is of the same class, so the copy comes back after the source's recorded gap, half an
// hour, as a stay of its own. A timeout is counted apart.
func TestAFailedCheckRemovalKeepsItsCause(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		timeout bool
	}{
		{name: "a failed check"},
		{name: "the checks' deadline", timeout: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			id := capID(10, 1)
			w := capWindow(t, capPull(t, 10, "h10", capStay(t, "10:00", "10:20", "failed-checks"), capStay(t, "10:50", "11:00", "merged")))
			jobs := newCapJobs(10 * time.Minute)
			if row.timeout {
				jobs.timedOut[id+"/s1/g1"] = true
			} else {
				jobs.failed[id+"/s1/g1"] = true
			}
			got := capRun(t, w, capOptions(jobs, capModel(0), capCopy(t, 10, 1, "h10", "10:00")))
			ended := capStayRecord(t, got, sim.EventQueueStayEnded, id+"/s1")
			stay := ended.Stay
			if !ended.At.Equal(capAt(t, "10:10:10")) || stay.RunCause != raw.RemovalFailedChecks || stay.RemovalIndex != 1 || !stay.Matched ||
				stay.ReEntryOrigin != sim.ReEntryRecorded || stay.ReEntryDelay != 30*time.Minute || stay.ReplacementStay != id+"/s2" {
				t.Errorf("the copy's first stay ended at %s as %+v; want failed checks at 10:10:10, matched, back after the recorded 30m as %s/s2",
					ended.At, *stay, id)
			}
			checks := capGroupRecord(t, got, sim.EventGroupChecksCompleted, id+"/s1/g1")
			if checks.Group.Outcome != "failed" || checks.Group.TimedOut != row.timeout {
				t.Errorf("the group's checks completed %s with a timeout %t; want failed with a timeout %t", checks.Group.Outcome, checks.Group.TimedOut, row.timeout)
			}
			if want := map[bool]int{true: 1}[row.timeout]; got.Capacity.Timeouts != want {
				t.Errorf("the run counted %d timeouts; want %d", got.Capacity.Timeouts, want)
			}
			if len(got.Distributions) != 0 {
				t.Errorf("the run drew from the forecast's models: %+v", got.Distributions)
			}
			if again := capStayRecord(t, got, sim.EventQueueEntered, id+"/s2"); !again.At.Equal(capAt(t, "10:40:10")) {
				t.Errorf("the copy entered again at %s; want 10:40:10", again.At)
			}
		})
	}
}

// A source push the record shows 600 s after the source's ready second removes each copy standing
// in the queue 600 s after its own arrival, with the cause head pushed. That is each copy's first
// removal, and the source's first recorded removal is a head push too, so each copy comes back
// after the source's recorded gap of two minutes, standing on the head pushed.
func TestAHeadPushRemovesTheCopyWithItsCause(t *testing.T) {
	t.Parallel()
	pull := capPull(t, 10, "h10", capStay(t, "10:00", "10:10", "head-pushed"), capStay(t, "10:12", "10:40", "merged"))
	pull.Heads = append(pull.Heads, window.PRHead{SHA: "h10b", At: capAt(t, "10:10"), PathSet: -1})
	got := capRun(t, capWindow(t, pull), capOptions(newCapJobs(30*time.Minute), capModel(0),
		capCopy(t, 10, 1, "h10", "10:00"), capCopy(t, 10, 2, "h10", "10:00")))
	for k := 1; k <= 2; k++ {
		id := capID(10, k)
		ended := capStayRecord(t, got, sim.EventQueueStayEnded, id+"/s1")
		stay := ended.Stay
		if offset := ended.At.Sub(capAt(t, "10:00")); offset != 600*time.Second || stay.RunCause != raw.RemovalHeadPushed {
			t.Errorf("%s left %s, %s after its arrival; want the cause head pushed 600s after", id, stay.RunCause, offset)
		}
		if stay.RemovalIndex != 1 || !stay.Matched || stay.SourceCauseClass != raw.RemovalHeadPushed ||
			stay.ReEntryOrigin != sim.ReEntryRecorded || stay.ReEntryDelay != 2*time.Minute || stay.ReplacementStay != id+"/s2" {
			t.Errorf("%s's first removal was %+v; want the first, matched to the source's head push, back after its 2m", id, *stay)
		}
		again := capStayRecord(t, got, sim.EventQueueEntered, id+"/s2")
		if !again.At.Equal(capAt(t, "10:12")) || again.Stay.SourceHead != "h10b" {
			t.Errorf("%s entered again at %s on %s; want 10:12:00 on the head pushed", id, again.At, again.Stay.SourceHead)
		}
	}
}

// A copy is removed with the cause dequeued only where its source's recorded removal of the same
// ordinal is a dequeue: the source of the first copy was dequeued at its second removal, seven
// minutes into that stay, so the copy's second stay is dequeued seven minutes in, and comes back
// after the source's gap to its next entry; the source of the second copy was never dequeued, and
// neither is the copy.
func TestADequeueComesOnlyFromTheSourcesRecordedDequeue(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		stays    []window.QueueStay
		dequeued string
	}{
		{
			name: "a dequeue at the source's second removal",
			stays: []window.QueueStay{
				capStay(t, "10:00", "10:05", "failed-checks"), capStay(t, "10:20", "10:27", "dequeued"), capStay(t, "10:40", "10:50", "merged"),
			},
			dequeued: "10:32:10",
		},
		{
			name:  "a source that was never dequeued",
			stays: []window.QueueStay{capStay(t, "10:00", "10:05", "failed-checks"), capStay(t, "10:20", "10:30", "merged")},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			id := capID(10, 1)
			jobs := newCapJobs(10 * time.Minute)
			jobs.failed[id+"/s1/g1"] = true
			got := capRun(t, capWindow(t, capPull(t, 10, "h10", row.stays...)), capOptions(jobs, capModel(0), capCopy(t, 10, 1, "h10", "10:00")))
			var dequeues []sim.CapacityEvent
			for _, ev := range capEvents(got, sim.EventQueueStayEnded, id) {
				if ev.Stay.RunCause == raw.RemovalDequeued {
					dequeues = append(dequeues, ev)
				}
			}
			if row.dequeued == "" {
				if len(dequeues) != 0 {
					t.Errorf("a copy whose source was never dequeued was dequeued: %+v", dequeues)
				}
				return
			}
			if len(dequeues) != 1 || dequeues[0].Stay.RemovalIndex != 2 || dequeues[0].Stay.Stay != id+"/s2" ||
				!dequeues[0].At.Equal(capAt(t, row.dequeued)) || !dequeues[0].Stay.Matched || dequeues[0].Stay.ReEntryDelay != 13*time.Minute {
				t.Errorf("the copy was dequeued as %+v; want its second removal, of its second stay, at %s, matched and back after 13m\n%s",
					dequeues, row.dequeued, capShow(got))
			}
			if first := capStayRecord(t, got, sim.EventQueueStayEnded, id+"/s1"); first.Stay.RunCause != raw.RemovalFailedChecks {
				t.Errorf("the copy's first removal was %s; want failed checks, the source's first removal being no dequeue", first.Stay.RunCause)
			}
		})
	}
}

// A copy's n-th removal matches the source's n-th recorded removal only where both are of one
// class, and unknown matches nothing: a match comes back after the source's recorded gap, five
// minutes; a removal of another class, and one the record could not classify, draw a wait from the
// source class's fit of the run's class, whose thirty original waits are all seven minutes.
func TestReentryMatchesTheNthRemovalOfTheSameClass(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		cause   string
		class   raw.RemovalClass
		matched bool
		origin  string
		delay   time.Duration
	}{
		{name: "matched", cause: "failed-checks", class: raw.RemovalFailedChecks, matched: true, origin: sim.ReEntryRecorded, delay: 5 * time.Minute},
		{name: "unmatched", cause: "conflict", class: raw.RemovalConflict, origin: sim.ReEntryDrawn, delay: 7 * time.Minute},
		{name: "unknown", cause: "removed for a reason no class has", class: raw.RemovalUnknown, origin: sim.ReEntryDrawn, delay: 7 * time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			id := capID(10, 1)
			jobs := newCapJobs(10 * time.Minute)
			jobs.failed[id+"/s1/g1"] = true
			opts := capOptions(jobs, capModel(0), capCopy(t, 10, 1, "h10", "10:00"))
			opts.Capacity.ReEntry = sim.ReEntryFits{capRepo: {sim.SourceThisProject: {raw.RemovalFailedChecks: slices.Repeat([]time.Duration{7 * time.Minute}, 30)}}}
			got := capRun(t, capWindow(t, capPull(t, 10, "h10", capStay(t, "10:00", "10:02", row.cause), capStay(t, "10:07", "10:30", "merged"))), opts)
			stay := capStayRecord(t, got, sim.EventQueueStayEnded, id+"/s1").Stay
			if stay.RunCause != raw.RemovalFailedChecks || stay.SourceCauseClass != row.class || stay.SourceRemovalID != capRepo+"#10/removal/1" ||
				stay.Matched != row.matched || stay.ReEntryOrigin != row.origin || stay.ReEntryDelay != row.delay {
				t.Errorf("the copy's first removal was %+v; want failed checks against the source's %s, matched %t, %s after %s",
					*stay, row.class, row.matched, row.origin, row.delay)
			}
			if !row.matched && (stay.FitScope != sim.FitSourceClassRemoval || stay.ClassWaitSampleCount != 30) {
				t.Errorf("the drawn wait came from %s of %d waits; want this_project's failed checks, 30 waits", stay.FitScope, stay.ClassWaitSampleCount)
			}
			if again := capStayRecord(t, got, sim.EventQueueEntered, id+"/s2"); !again.At.Equal(capAt(t, "10:10:10").Add(row.delay)) {
				t.Errorf("the copy entered again at %s; want %s after its removal", again.At, row.delay)
			}
		})
	}
}

// A matched removal whose source has no later entry and still stood open at the window's end is
// censored: the copy draws a wait from its source class's fit, nine minutes, and comes back, and
// the censored draw is counted apart.
func TestACensoredSourceDrawsAWait(t *testing.T) {
	t.Parallel()
	id := capID(10, 1)
	jobs := newCapJobs(10 * time.Minute)
	jobs.failed[id+"/s1/g1"] = true
	opts := capOptions(jobs, capModel(0), capCopy(t, 10, 1, "h10", "10:00"))
	opts.Capacity.ReEntry = sim.ReEntryFits{capRepo: {sim.SourceThisProject: {raw.RemovalFailedChecks: slices.Repeat([]time.Duration{9 * time.Minute}, 30)}}}
	got := capRun(t, capWindow(t, capPull(t, 10, "h10", capStay(t, "10:00", "10:02", "failed-checks"))), opts)
	stay := capStayRecord(t, got, sim.EventQueueStayEnded, id+"/s1").Stay
	if !stay.Matched || !stay.SourceCensored || stay.SourceTerminalState != sim.TerminalOpen ||
		stay.ReEntryOrigin != sim.ReEntryDrawn || stay.ReEntryDelay != 9*time.Minute || !stay.ReEntryAllowed {
		t.Errorf("the copy's removal was %+v; want a matched removal of a source open at the window's end, censored, drawing 9m", *stay)
	}
	if counts := got.Capacity.ReEntry; counts.Censored != 1 || counts.Abandoned != 0 {
		t.Errorf("the run counted %d censored draws and %d abandoned copies; want one censored draw and no abandonment", counts.Censored, counts.Abandoned)
	}
	if again := capStayRecord(t, got, sim.EventQueueEntered, id+"/s2"); !again.At.Equal(capAt(t, "10:19:10")) {
		t.Errorf("the censored copy entered again at %s; want 10:19:10", again.At)
	}
}

// A matched removal whose source has no later entry abandons the copy for good where the source
// closed unmerged, or merged without entering again, before the window's end, with that terminal
// state and moment as evidence; where the record holds neither a close nor an open state, the
// re-entry is incomplete, which the report names, and the copy stays open at the boundary.
func TestAClosedSourceAbandonsItsCopy(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		state    string
		closed   string
		merged   string
		terminal string
		outcome  string
	}{
		{name: "closed unmerged", state: "closed", closed: "11:00", terminal: sim.TerminalClosed, outcome: sim.OutcomeAbandoned},
		{name: "merged without entering again", state: "merged", closed: "11:30", merged: "11:30", terminal: sim.TerminalMerged, outcome: sim.OutcomeAbandoned},
		{name: "a terminal state the record does not hold", terminal: sim.TerminalUnknown, outcome: sim.OutcomeOpen},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			id := capID(10, 1)
			pull := capPull(t, 10, "h10", capStay(t, "10:00", "10:02", "failed-checks"))
			pull.State, pull.Closed, pull.Merged = row.state, capMoment(t, row.closed), capMoment(t, row.merged)
			jobs := newCapJobs(10 * time.Minute)
			jobs.failed[id+"/s1/g1"] = true
			got := capRun(t, capWindow(t, pull), capOptions(jobs, capModel(0), capCopy(t, 10, 1, "h10", "10:00")))
			stay := capStayRecord(t, got, sim.EventQueueStayEnded, id+"/s1").Stay
			if !stay.Matched || stay.SourceTerminalState != row.terminal || stay.ReEntryAllowed {
				t.Errorf("the copy's removal was %+v; want a matched removal of a source %s, with no re-entry", *stay, row.terminal)
			}
			outcomes := capEvents(got, sim.EventCopyOutcome, id)
			if len(outcomes) != 1 || outcomes[0].Outcome.Outcome != row.outcome {
				t.Fatalf("the copy's outcomes were %+v; want one, %s", outcomes, row.outcome)
			}
			if entered := capEvents(got, sim.EventQueueEntered, id); len(entered) != 1 {
				t.Errorf("the copy entered %d times; want once, never again after its removal", len(entered))
			}
			if row.outcome == sim.OutcomeAbandoned {
				if evidence := outcomes[0].Outcome; evidence.TerminalState != row.terminal || !evidence.TerminalAt.Equal(capAt(t, row.closed)) ||
					!outcomes[0].At.Equal(capAt(t, "10:10:10")) {
					t.Errorf("the copy was abandoned at %s with the evidence %+v; want at its removal, 10:10:10, with the source %s at %s",
						outcomes[0].At, evidence, row.terminal, row.closed)
				}
				return
			}
			if stay.ReEntryOrigin != sim.ReEntryIncomplete || len(got.Capacity.Incomplete) != 1 || outcomes[0].Outcome.Reason == "" {
				t.Errorf("the copy of a source of unknown terminal state re-entered %s, the report names %q and its outcome %+v; want an incomplete re-entry, named",
					stay.ReEntryOrigin, got.Capacity.Incomplete, *outcomes[0].Outcome)
			}
		})
	}
}

// Each source class has its own fit, and the floor of thirty original waits applies to each class
// of each source class apart: a class of thirty draws from itself, and a class of twenty-nine from
// the pool of its own source class, never the other's, which is counted as a fallback. The waits
// of this_project are three minutes and those of rest four. The fit reads the record's own stays.
func TestEachSourceClassHasItsOwnFitAndFloor(t *testing.T) {
	t.Parallel()
	fits := func(thisProject, rest int) sim.ReEntryFits {
		return sim.ReEntryFits{capRepo: {
			sim.SourceThisProject: {
				raw.RemovalFailedChecks: slices.Repeat([]time.Duration{3 * time.Minute}, thisProject),
				raw.RemovalDequeued:     {3 * time.Minute},
			},
			sim.SourceRest: {
				raw.RemovalFailedChecks: slices.Repeat([]time.Duration{4 * time.Minute}, rest),
				raw.RemovalDequeued:     {4 * time.Minute},
			},
		}}
	}
	for _, row := range []struct {
		name     string
		other    bool
		fits     sim.ReEntryFits
		delay    time.Duration
		scope    string
		samples  int
		fallback int
	}{
		{name: "this_project with thirty", fits: fits(30, 29), delay: 3 * time.Minute, scope: sim.FitSourceClassRemoval, samples: 30},
		{name: "this_project with twenty-nine", fits: fits(29, 30), delay: 3 * time.Minute, scope: sim.FitSourceClassPooled, samples: 29, fallback: 1},
		{name: "rest with thirty", other: true, fits: fits(29, 30), delay: 4 * time.Minute, scope: sim.FitSourceClassRemoval, samples: 30},
		{name: "rest with twenty-nine", other: true, fits: fits(30, 29), delay: 4 * time.Minute, scope: sim.FitSourceClassPooled, samples: 29, fallback: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			id := capID(10, 1)
			pull := capPull(t, 10, "h10")
			pull.OtherProject = row.other
			jobs := newCapJobs(10 * time.Minute)
			jobs.failed[id+"/s1/g1"] = true
			opts := capOptions(jobs, capModel(0), capCopy(t, 10, 1, "h10", "10:00"))
			opts.Capacity.ReEntry = row.fits
			got := capRun(t, capWindow(t, pull), opts)
			stay := capStayRecord(t, got, sim.EventQueueStayEnded, id+"/s1").Stay
			if stay.Matched || stay.ReEntryOrigin != sim.ReEntryDrawn || stay.ReEntryDelay != row.delay || stay.FitScope != row.scope ||
				stay.ClassWaitSampleCount != row.samples || (stay.FallbackReason != "") != (row.fallback == 1) {
				t.Errorf("the copy's wait was drawn as %+v; want %s from %s of %d waits", *stay, row.delay, row.scope, row.samples)
			}
			if got.Capacity.ReEntry.Fallback != row.fallback {
				t.Errorf("the run counted %d fallback draws; want %d", got.Capacity.ReEntry.Fallback, row.fallback)
			}
			class := map[bool]sim.SourceClass{false: sim.SourceThisProject, true: sim.SourceRest}[row.other]
			if n := got.Capacity.ReEntry.Originals[capRepo][class][raw.RemovalFailedChecks]; n != row.samples {
				t.Errorf("the report counts %d original failed-checks waits of %s; want %d", n, class, row.samples)
			}
		})
	}
	t.Run("the fit reads the record's original stays", func(t *testing.T) {
		t.Parallel()
		other := capPull(t, 71, "h71", capStay(t, "09:00", "09:05", "conflict"), capStay(t, "09:06", "09:30", "merged"))
		other.OtherProject = true
		w := capWindow(t, capPull(t, 70, "h70", capStay(t, "09:00", "09:10", "failed-checks"), capStay(t, "09:25", "09:40", "merged")), other)
		got := sim.FitReEntry(w)
		want := sim.ReEntryFits{capRepo: {
			sim.SourceThisProject: {raw.RemovalFailedChecks: {15 * time.Minute}},
			sim.SourceRest:        {raw.RemovalConflict: {time.Minute}},
		}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("the fit of the record's stays is %v; want %v", got, want)
		}
	})
}

// A job's outcome is drawn by its identity alone, so it does not move with the conflict scenario:
// the scenarios answer the copies of one source apart, which changes which groups they build, and
// every job they share draws the same outcome in all three.
func TestJobDrawsDoNotMoveWithTheConflictScenario(t *testing.T) {
	t.Parallel()
	jobsOf := map[sim.CopyScenario]*capJobs{}
	var order []sim.CopyScenario
	jobs := func() *capJobs {
		made := newCapJobs(10 * time.Minute)
		made.draws = true
		scenario := []sim.CopyScenario{sim.CopyScenarioFitted, sim.CopyScenarioAllConflict, sim.CopyScenarioNoConflict}[len(order)]
		order = append(order, scenario)
		jobsOf[scenario] = made
		return made
	}
	runs := capScenarioRuns(t, capBoundsWindow(t), jobs,
		capCopy(t, 10, 1, "h10", "10:00"), capCopy(t, 10, 2, "h10", "10:00"), capCopy(t, 20, 1, "h20", "10:00:01"))
	differ := false
	for question, decision := range capDecisions(runs[sim.CopyScenarioAllConflict]) {
		if other, held := capDecisions(runs[sim.CopyScenarioNoConflict])[question]; held && other.Conflict != decision.Conflict {
			differ = true
		}
	}
	if !differ {
		t.Fatal("the bounds answered every question they share alike, so the scenarios run no different queue")
	}
	shared := 0
	for key, outcome := range jobsOf[sim.CopyScenarioFitted].outcomes {
		for _, scenario := range []sim.CopyScenario{sim.CopyScenarioAllConflict, sim.CopyScenarioNoConflict} {
			other, held := jobsOf[scenario].outcomes[key]
			if !held {
				continue
			}
			shared++
			if other != outcome {
				t.Errorf("the job %+v drew %t under the fitted scenario and %t under %s; a job's draw is keyed by its identity", key, outcome, other, scenario)
			}
		}
	}
	if shared == 0 {
		t.Errorf("the scenarios shared no job; the fitted run drew %v", jobsOf[sim.CopyScenarioFitted].outcomes)
	}
}

// capJumpWindow is the window of the jump rows: the copy of #20 arrives at 10:10 and the record
// shows its source leaving the queue at 10:30, before #10, which entered at 10:00 and left at
// 11:00. GitHub records no jump, so that exit order is the jump's evidence.
func capJumpWindow(t *testing.T) window.Window {
	t.Helper()
	return capWindow(t,
		capPull(t, 10, "h10", capStay(t, "10:00", "11:00", "merged")),
		capPull(t, 20, "h20", capStay(t, "10:10", "10:30", "merged")))
}

// capJumpCopies are the copies of the jump rows, one of each source at its ready second.
func capJumpCopies(t *testing.T) []sim.CapacityArrival {
	t.Helper()
	return []sim.CapacityArrival{capCopy(t, 10, 1, "h10", "10:00"), capCopy(t, 20, 1, "h20", "10:10")}
}

// Recorded-schedule mode plays the record's stays, and reads the jumps their exit order shows:
// the copy of #20 enters at 10:10 ahead of the copy of #10, which entered before it and left after
// it. The one jump is inferred, with no actor and no recorded moment, moved from the tail to the
// front at 10:10, with the two stays' recorded entries and exits as its evidence. This is the
// fixture run of the jump row of the event inventory.
func TestRecordedScheduleModeEmitsTheInferredJumps(t *testing.T) {
	t.Parallel()
	got := capRun(t, capJumpWindow(t), sim.Options{
		Admission: "main+cap=2", Merge: "github-queue", Priority: "rank", Seed: 1,
		Capacity: &sim.CapacityOptions{Mode: sim.ModeRecordedSchedule, Arrivals: capJumpCopies(t), Scenario: sim.CopyScenarioFitted},
	})
	if inference := got.Capacity.JumpInference; !inference.Enabled || inference.Reason != "" {
		t.Errorf("a recorded_schedule run read jumps %+v; want enabled", inference)
	}
	jumps := capEvents(got, sim.EventJump, "")
	if len(jumps) != 1 {
		t.Fatalf("the run made %d jumps; want one\n%s", len(jumps), capShow(got))
	}
	jump, record := jumps[0], jumps[0].Jump
	if jump.Copy != capID(20, 1) || !jump.At.Equal(capAt(t, "10:10")) || !jump.RecordedAt.IsZero() ||
		record.Stay != capID(20, 1)+"/s1" || record.Source != "inferred" || record.Actor != nil || record.RecordedAt != nil ||
		record.From != 1 || record.To != 0 || !record.StayEntered.Equal(capAt(t, "10:10")) || !record.StayExited.Equal(capAt(t, "10:30")) {
		t.Errorf("the jump was %+v of %+v; want the copy of #20's stay inferred at 10:10 from the tail to the front, with no actor or recorded moment", jump, *record)
	}
	if len(record.Evidence) != 1 || record.Evidence[0].Copy != capID(10, 1) ||
		!record.Evidence[0].RecordedEntered.Equal(capAt(t, "10:00")) || !record.Evidence[0].RecordedExited.Equal(capAt(t, "11:00")) {
		t.Errorf("the jump's evidence is %+v; want the copy of #10's stay, entered at 10:00 and left at 11:00", record.Evidence)
	}
}

// A recorded stay that begins in the second the stay before it ends is played, not lost: the
// source of #10 is removed at 10:05 and enters again at 10:05, and its recorded_schedule copy
// plays both stays, the second to its merge at 10:30.
func TestARecordedStayThatBeginsAsTheLastEndsIsPlayed(t *testing.T) {
	t.Parallel()
	w := capWindow(t, capPull(t, 10, "h10", capStay(t, "10:00", "10:05", "failed-checks"), capStay(t, "10:05", "10:30", "merged")))
	got := capRun(t, w, sim.Options{
		Admission: "main+cap=2", Merge: "github-queue", Priority: "rank", Seed: 1,
		Capacity: &sim.CapacityOptions{
			Mode: sim.ModeRecordedSchedule, Scenario: sim.CopyScenarioFitted,
			Arrivals: []sim.CapacityArrival{capCopy(t, 10, 1, "h10", "10:00")},
		},
	})
	id := capID(10, 1)
	if entered := capEvents(got, sim.EventQueueEntered, id); len(entered) != 2 || !entered[1].At.Equal(capAt(t, "10:05")) {
		t.Fatalf("the copy entered %d times; want twice, the second at 10:05\n%s", len(entered), capShow(got))
	}
	ended := capStayRecord(t, got, sim.EventQueueStayEnded, id+"/s2")
	if !ended.At.Equal(capAt(t, "10:30")) || ended.Stay.Reason != sim.OutcomeMerged {
		t.Errorf("the second stay ended %+v; want merged at 10:30\n%s", ended, capShow(got))
	}
	if len(got.Capacity.Incomplete) != 0 {
		t.Errorf("the run named %v incomplete; want none", got.Capacity.Incomplete)
	}
}

// The simulated modes read no jump: a copy has no recorded exit of its own. On the run's own
// records, each states the inference disabled with its reason and makes no jump, over the
// sources whose recorded exit order shows one.
func TestSimulatedModesStateJumpInferenceDisabled(t *testing.T) {
	t.Parallel()
	for _, mode := range []sim.CapacityMode{sim.ModeSimulatedHistorical, sim.ModeCandidate} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			opts := capOptions(newCapJobs(10*time.Minute), capModel(0), capJumpCopies(t)...)
			opts.Capacity.Mode = mode
			got := capRun(t, capJumpWindow(t), opts)
			inference := got.Capacity.JumpInference
			if got.Capacity.Mode != mode || inference.Enabled || !strings.Contains(inference.Reason, "no recorded exit") {
				t.Errorf("a %s run reads jumps %+v in mode %s; want disabled, with the reason that a copy has no recorded exit", mode, inference, got.Capacity.Mode)
			}
			if jumps := capEvents(got, sim.EventJump, ""); len(jumps) != 0 {
				t.Errorf("a %s run made the jumps %+v; want none", mode, jumps)
			}
		})
	}
}

// capFixture is the capacity run each forecast branch's disposition is read from — a copy that
// enters, fails its checks, leaves, comes back after its source's recorded gap and merges, and a
// copy of another source whose group is replaced and built again — with the same window run with a
// further copy, the job model of the first run, and the same copies played in recorded_schedule
// mode.
type capFixture struct {
	run      capResult
	more     capResult
	jobs     *capJobs
	recorded capResult
}

// capDispositionWindow is the fixture's window: ACME-1's pull request #10 was removed for failed
// checks at 10:05 and came back at 10:20, #20 stood in the queue from 10:01 to 10:03, and #60,
// which no copy is of, stood from 10:40 to 10:45.
func capDispositionWindow(t *testing.T) window.Window {
	t.Helper()
	ten := capPull(t, 10, "h10", capStay(t, "10:00", "10:05", "failed-checks"), capStay(t, "10:20", "10:30", "merged"))
	ten.Issue = "ACME-1"
	w := capWindow(t, ten, capPull(t, 20, "h20", capStay(t, "10:01", "10:03", "merged")), capPull(t, 60, "h60", capStay(t, "10:40", "10:45", "merged")))
	w.Issues["ACME-1"] = capIssue(t)
	return w
}

// capDispositionRuns runs the fixture.
func capDispositionRuns(t *testing.T) capFixture {
	t.Helper()
	jobs := func() *capJobs {
		made := newCapJobs(10 * time.Minute)
		made.failed[capID(10, 1)+"/s1/g1"] = true
		return made
	}
	f := capFixture{jobs: jobs()}
	f.run = capRun(t, capDispositionWindow(t), capOptions(f.jobs, capModel(0),
		capCopy(t, 10, 1, "h10", "10:00"), capCopy(t, 20, 1, "h20", "10:01")))
	f.more = capRun(t, capDispositionWindow(t), capOptions(jobs(), capModel(0),
		capCopy(t, 10, 1, "h10", "10:00"), capCopy(t, 10, 2, "h10", "10:00"), capCopy(t, 20, 1, "h20", "10:01")))
	f.recorded = capRun(t, capDispositionWindow(t), sim.Options{
		Admission: "main+cap=2", Merge: "github-queue", Priority: "rank", Seed: 1,
		Capacity: &sim.CapacityOptions{
			Mode: sim.ModeRecordedSchedule, Scenario: sim.CopyScenarioFitted,
			Arrivals: []sim.CapacityArrival{capCopy(t, 10, 1, "h10", "10:00"), capCopy(t, 20, 1, "h20", "10:01")},
		},
	})
	return f
}

// capTransition says whether a copy's stay ended at a transition of the queue that gives its
// cause, at the same moment: a merge of its group, a failed resolution of its group's checks, or a
// conflict decided of it.
func capTransition(got capResult, ended sim.CapacityEvent) bool {
	held := func(kind sim.CapacityEventKind, match func(sim.CapacityEvent) bool) bool {
		for _, ev := range got.Capacity.Events {
			if ev.Kind == kind && ev.Copy == ended.Copy && ev.At.Equal(ended.At) && match(ev) {
				return true
			}
		}
		return false
	}
	switch {
	case ended.Stay.Reason == sim.OutcomeMerged:
		return held(sim.EventGroupMerged, func(sim.CapacityEvent) bool { return true })
	case ended.Stay.RunCause == raw.RemovalFailedChecks:
		return held(sim.EventGroupChecksCompleted, func(ev sim.CapacityEvent) bool { return ev.Group.Outcome == "failed" })
	case ended.Stay.RunCause == raw.RemovalConflict:
		return held(sim.EventConflictEvaluated, func(ev sim.CapacityEvent) bool { return ev.Conflict.Conflict })
	}
	return false
}

// Each branch of the simulator on the forecast's lengths or the models of a group's run has a
// disposition under capacity mode, read from a capacity run that reaches it or shows it is not
// reached: a copy entering, leaving and entering again, and groups built, replaced and ended.
func TestEachForecastBranchHasACapacityDisposition(t *testing.T) {
	t.Parallel()
	f := capDispositionRuns(t)
	noForecastDraw := func(t *testing.T) {
		t.Helper()
		if len(f.run.Distributions) != 0 {
			t.Errorf("the capacity run drew from the forecast's models: %+v", f.run.Distributions)
		}
	}
	// A branch of an issue's work is not reached by a copy, which has no issue: the source's issue
	// runs the same with a further copy, and nothing is drawn from the forecast's models.
	issueWork := func(t *testing.T) {
		noForecastDraw(t)
		if !reflect.DeepEqual(f.run.Issues, f.more.Issues) {
			t.Errorf("the issues ran %+v with two copies and %+v with three; a copy touches no issue", f.run.Issues, f.more.Issues)
		}
		if f.run.Issues["ACME-1"].FirstStart.IsZero() {
			t.Error("the source's issue never started, so the fixture ran none of its work")
		}
	}
	// The run's own oracle of an issue's conflicts answers no question of a copy, which the
	// capacity path answers under its named reasons.
	copiesAnsweredApart := func(pair bool) func(t *testing.T) {
		return func(t *testing.T) {
			for _, decision := range f.run.Conflicts.Decisions {
				if decision.PullRequest <= 0 || decision.PullRequest == 10 || decision.PullRequest == 20 || decision.With == 10 || decision.With == 20 {
					t.Errorf("the issue's conflict oracle decided %+v, a question of a copy's source", decision)
				}
			}
			asked := 0
			for _, ev := range capEvents(f.run, sim.EventConflictEvaluated, "") {
				question := ev.Conflict
				if (question.Opposing != "") != pair || question.Reused {
					continue
				}
				asked++
				if question.Reason != sim.ReasonMissingBaseVerdict && question.Reason != sim.ReasonMissingPairVerdict &&
					question.Reason != sim.ReasonSameSourceCopy {
					t.Errorf("the capacity path answered %+v under no named reason", *question)
				}
			}
			if asked == 0 {
				t.Errorf("the capacity run asked no %s question of a copy\n%s", map[bool]string{false: "base", true: "pair"}[pair], capShow(f.run))
			}
		}
	}
	endsAtTransitions := func(t *testing.T) {
		noForecastDraw(t)
		ended := capEvents(f.run, sim.EventQueueStayEnded, "")
		if len(ended) < 3 {
			t.Fatalf("the copies ended %d stays; want the removal and both merges\n%s", len(ended), capShow(f.run))
		}
		for _, ev := range ended {
			if ev.Copy == "" {
				continue
			}
			if !capTransition(f.run, ev) {
				t.Errorf("the stay %s ended %s/%s at %s by no transition of the queue\n%s", ev.Stay.Stay, ev.Stay.Reason, ev.Stay.RunCause, ev.At, capShow(f.run))
			}
		}
	}
	groupsByJobs := func(t *testing.T) {
		noForecastDraw(t)
		created := capEvents(f.run, sim.EventGroupCreated, "")
		if len(created) < 3 || len(f.jobs.created) != len(created) {
			t.Fatalf("the queue created %d groups and the job model ran %d; want each group's jobs run\n%s", len(created), len(f.jobs.created), capShow(f.run))
		}
		for _, ev := range capEvents(f.run, sim.EventGroupChecksCompleted, "") {
			gave := slices.ContainsFunc(f.jobs.resolved, func(each capResolved) bool {
				return each.group == ev.Group.Group && each.at.Equal(ev.At) && each.passed == (ev.Group.Outcome == "passed")
			})
			if !gave {
				t.Errorf("the group %s completed %s at %s, which no job resolution gave", ev.Group.Group, ev.Group.Outcome, ev.At)
			}
		}
		for _, ev := range capEvents(f.run, sim.EventGroupMerged, "") {
			passed := slices.ContainsFunc(capEvents(f.run, sim.EventGroupChecksCompleted, ev.Copy), func(each sim.CapacityEvent) bool {
				return each.Group.Group == ev.Group.Group && each.Group.Outcome == "passed" && !each.At.After(ev.At)
			})
			if !passed {
				t.Errorf("the group %s merged at %s with no passed resolution of its jobs before", ev.Group.Group, ev.At)
			}
		}
	}
	reEntryRule := func(t *testing.T) {
		noForecastDraw(t)
		ended := capStayRecord(t, f.run, sim.EventQueueStayEnded, capID(10, 1)+"/s1")
		if ended.Stay.ReEntryOrigin != sim.ReEntryRecorded || ended.Stay.ReEntryDelay != 15*time.Minute {
			t.Errorf("the copy re-entered %s after %s; want the source's recorded gap of 15m", ended.Stay.ReEntryOrigin, ended.Stay.ReEntryDelay)
		}
		if again := capStayRecord(t, f.run, sim.EventQueueEntered, capID(10, 1)+"/s2"); !again.At.Equal(ended.At.Add(15 * time.Minute)) {
			t.Errorf("the copy entered again at %s; want 15m after its removal at %s", again.At, ended.At)
		}
	}
	ownDistributions := func(t *testing.T) {
		noForecastDraw(t)
		named := slices.ContainsFunc(f.run.Capacity.Distributions, func(each sim.Distribution) bool {
			return strings.Contains(each.From, "copy conflict model") && each.Draws > 0
		})
		if !named {
			t.Errorf("the capacity report names the distributions %+v; want its copy conflict model", f.run.Capacity.Distributions)
		}
	}
	sourceStaysNotRead := func(t *testing.T) {
		retained := f.run.Capacity.RetainedStays
		if len(retained) != 1 || retained[0].PullRequest != 60 || !retained[0].Entered.Equal(capAt(t, "10:40")) {
			t.Errorf("the run kept the recorded stays %+v; want #60's alone, no stay of a copied source", retained)
		}
	}
	jumpsOff := func(t *testing.T) {
		if inference := f.run.Capacity.JumpInference; inference.Enabled || inference.Reason == "" {
			t.Errorf("the simulated run reads jumps %+v; want it disabled with its reason", inference)
		}
		if jumps := capEvents(f.run, sim.EventJump, ""); len(jumps) != 0 {
			t.Errorf("the simulated run made the jumps %+v", jumps)
		}
		if jumps := capEvents(f.recorded, sim.EventJump, ""); len(jumps) == 0 || !f.recorded.Capacity.JumpInference.Enabled {
			t.Errorf("the same copies played in recorded_schedule mode made no jump; the fixture shows none to turn off\n%s", capShow(f.recorded))
		}
	}
	for _, row := range []struct {
		site  string
		check func(t *testing.T)
	}{
		{"conflict.go decideRead: an issue's conflict drawn from the models", copiesAnsweredApart(false)},
		{"conflict.go addsConflict: git := r.lengths == nil", copiesAnsweredApart(true)},
		{"conflictwork.go drawLoop: the loop drawn from the models' segments", issueWork},
		{"drawnwork.go dropRounds", issueWork},
		{"drawnwork.go drawLengths", issueWork},
		{"drawnwork.go drawAnswers", issueWork},
		{"run.go placeMarks", issueWork},
		{"windowstart.go: the state entered at the window's start", issueWork},
		{"runtimeline.go: the timeline of an issue out of the workflow", issueWork},
		{"drawnwork.go drawStay", endsAtTransitions},
		{"drawnwork.go drawRemoval", endsAtTransitions},
		{"run.go release: drawRemoval's call", endsAtTransitions},
		{"drawnwork.go drawGroupRun", groupsByJobs},
		{"run.go ask: Queue.Run", groupsByJobs},
		{"queue/github.go inputs.run: the models' group run", groupsByJobs},
		{"drawnwork.go reEnter", reEntryRule},
		{"drawnwork.go drawnSource", ownDistributions},
		{"run.go readQueues", sourceStaysNotRead},
		{"queue/github.go enter: jump inference under fifo with no models", jumpsOff},
	} {
		t.Run(row.site, func(t *testing.T) {
			t.Parallel()
			row.check(t)
		})
	}
}
