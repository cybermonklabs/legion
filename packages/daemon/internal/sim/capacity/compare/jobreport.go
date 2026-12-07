package compare

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// The units of the job report: a time difference in seconds, busy runner slots, and their product
// over a length of time.
const (
	UnitSeconds     = "s"
	UnitSlots       = "slots"
	UnitSlotSeconds = "slot-seconds"
)

// The measures of a paired job instance, each simulated less raw.
const (
	MeasureReady    = "ready"
	MeasureStart    = "start"
	MeasureEnd      = "effective end"
	MeasureWait     = "wait"
	MeasureDuration = "duration"
)

// JobReport is simulated historical mode's job report, R4's job-ready times, starts, ends, waits,
// durations and combined occupancy against independent raw Actions observations: each simulated job
// instance paired by its own identity with its raw counterpart, each instance with no counterpart
// and each raw job with no instance listed as unmatched with no counterpart made up for either, and
// both repositories' combined occupancy over the common intervals of the span. Every difference is
// a reported value: simulated historical mode fails none of them on its own.
type JobReport struct {
	Pairs       []JobPair
	Unmatched   []UnmatchedJob
	Occupancy   []OccupancyInterval
	SlotSeconds SlotSeconds
}

// JobPair is one simulated job instance and its raw counterpart, with their differences, simulated
// less raw: ready (the instance's job_ready against the raw job's created_at, the time GitHub queued
// it), start (job_started against started_at), effective end (job_ended's effective end against
// completed_at), wait (start less ready, on each side) and duration (effective end less start, on
// each side). A measure one side gives no moment for is left out and named in Missing.
type JobPair struct {
	Instance    InstanceIdentity
	Raw         RecordedJob
	Differences []TimeDifference
	Missing     []string
}

// Difference is the pair's difference of the measure named, and whether the pair has it.
func (p JobPair) Difference(measure string) (TimeDifference, bool) {
	i := slices.IndexFunc(p.Differences, func(d TimeDifference) bool { return d.Measure == measure })
	if i < 0 {
		return TimeDifference{}, false
	}
	return p.Differences[i], true
}

// InstanceIdentity is a simulated job instance's own identity, never its source job: its repository
// and instance, its copy, the event that started its run (the copy's n-th group, or the recorded
// event its run plays), its workflow path, rendered check name and matrix leg, and its run's attempt.
type InstanceIdentity struct {
	Repository string
	Instance   string
	Copy       string
	Event      string
	Workflow   string
	Name       string
	Matrix     []sim.MatrixValue
	Attempt    int
}

func (i InstanceIdentity) String() string {
	leg := ""
	for _, v := range i.Matrix {
		leg += fmt.Sprintf(" %s=%s", v.Key, v.Value)
	}
	return fmt.Sprintf("instance %s of %s (copy %q, %s, %s job %q%s, attempt %d)", i.Instance, i.Repository, i.Copy, i.Event, i.Workflow, i.Name, leg, i.Attempt)
}

// RecordedJob is a raw job, named by its repository, run, attempt and GitHub's job id, with its
// check name.
type RecordedJob struct {
	Repository string
	Run        int64
	Attempt    int
	Job        int64
	Name       string
}

func (j RecordedJob) String() string {
	return fmt.Sprintf("job %d (%s) of %s run %d attempt %d", j.Job, j.Name, j.Repository, j.Run, j.Attempt)
}

// TimeDifference is one difference of a pair: what it measures, each side's value as integer
// nanoseconds (an instant since the Unix epoch, or the length of a wait or a duration), and the
// simulated less the raw with its sign, stated in seconds (Unit).
type TimeDifference struct {
	Measure    string
	Raw        int64
	Simulated  int64
	Difference time.Duration
	Sign       string
	Unit       string
}

// UnmatchedJob is an instance with no raw counterpart (Instance), or a raw job with no instance
// (Raw), with why. No difference is computed for it.
type UnmatchedJob struct {
	Instance *InstanceIdentity
	Raw      *RecordedJob
	Reason   string
}

// OccupancyInterval is one common half-open interval [From, To) between consecutive change points of
// either side: each side's busy runner slots, and the simulated less the raw with its sign, in slots.
type OccupancyInterval struct {
	From, To   time.Time
	Raw        int
	Simulated  int
	Difference int
	Sign       string
	Unit       string
}

// SlotSeconds is the signed difference of the two sides' occupancy over the span, simulated less
// raw: the sum over the common intervals of each one's difference in slots times its length, held as
// slot-nanoseconds and stated in slot-seconds (Unit).
type SlotSeconds struct {
	Difference time.Duration
	Sign       string
	Unit       string
}

// JobReportOf is the job report of simulated historical stream s against the capacity input's raw
// jobs. An instance's raw counterpart is the recorded job of the same repository, the same
// counterpart event (for a run of the copy's n-th group, the n-th recorded merge group of the copy's
// source, as task cr-select matches them, selection.GroupCounterpart; for any other run, the
// recorded event its run plays, the copy's pull request event at its offset or an event source's
// own), that event's recorded run of the instance's workflow, the same attempt, and the same
// rendered check name, which carries the matrix leg. The instance's source job, its template, is no
// counterpart: copies may reuse one. At multiplicity one each raw job is the counterpart of at most
// one instance. An instance with no counterpart, and each raw job of a project repository's run
// created in the span that no instance pairs with, is unmatched.
func JobReportOf(in Inputs, s Stream) JobReport {
	var report JobReport
	sources := map[string]int{}
	for _, a := range s.Arrivals {
		sources[a.Copy] = a.PullRequest
	}
	ordinals, counted := map[string]int{}, map[string]int{}
	for _, g := range s.Groups {
		counted[g.Copy]++
		ordinals[g.Group] = counted[g.Copy]
	}
	runs := map[string]StreamRun{}
	for _, run := range s.Runs {
		runs[run.Repository+"\x00"+run.Attempt] = run
	}
	paired := map[jobKey]string{}
	for _, job := range s.Jobs {
		if job.Recorded || job.Attempt == "" {
			continue
		}
		run, held := runs[job.Repository+"\x00"+job.Attempt]
		identity := InstanceIdentity{Repository: job.Repository, Instance: job.Instance, Copy: job.Copy, Workflow: job.Workflow, Name: job.Name, Matrix: job.Matrix,
			Event: "an event the stream names no run of"}
		if held {
			identity.Attempt, identity.Event = run.Number, eventOf(run, ordinals)
		}
		counterpart, why := counterpartOf(in, job, run, held, sources, ordinals)
		if why != "" {
			report.Unmatched = append(report.Unmatched, UnmatchedJob{Instance: &identity, Reason: why})
			continue
		}
		key := jobKey{job.Repository, counterpart.ID}
		named := RecordedJob{Repository: job.Repository, Run: counterpart.RunID, Attempt: counterpart.Attempt, Job: counterpart.ID, Name: counterpart.Name}
		if other, taken := paired[key]; taken {
			report.Unmatched = append(report.Unmatched, UnmatchedJob{Instance: &identity,
				Reason: fmt.Sprintf("its counterpart, %s, is already instance %s's: at multiplicity one each raw job pairs with at most one instance", named, other)})
			continue
		}
		paired[key] = job.Instance
		report.Pairs = append(report.Pairs, pairOf(identity, named, counterpart, job))
	}
	within := func(t time.Time) bool { return !t.Before(s.From) && t.Before(s.End) }
	for _, repository := range projectRepositories(in) {
		r := in.Capacity.Repositories[repository]
		listed := map[int64]bool{}
		for _, run := range sortedRuns(r.Runs) {
			if listed[run.ID] || !within(run.Created) {
				continue
			}
			listed[run.ID] = true
			for _, job := range sortedJobs(r.Jobs[run.ID]) {
				if _, taken := paired[jobKey{repository, job.ID}]; taken {
					continue
				}
				report.Unmatched = append(report.Unmatched, UnmatchedJob{Raw: &RecordedJob{Repository: repository, Run: run.ID, Attempt: job.Attempt, Job: job.ID, Name: job.Name},
					Reason: fmt.Sprintf("no simulated instance stands for it: the stream built no run of %s on %s whose event is the counterpart of run %d's, or that run held no job of its name",
						run.Path, run.Event, run.ID)})
			}
		}
	}
	report.Occupancy, report.SlotSeconds = Occupancy(in, s)
	return report
}

// eventOf names the event that started a stream run: the copy's n-th group, or the recorded event
// whose run it plays.
func eventOf(run StreamRun, ordinals map[string]int) string {
	switch {
	case run.Group != "":
		return fmt.Sprintf("the copy's group %d (%s)", ordinals[run.Group], run.Group)
	case run.SourceRun != 0:
		return fmt.Sprintf("the %s event of recorded run %d", run.Event, run.SourceRun)
	}
	return fmt.Sprintf("the %s event of run %s, which plays no recorded event", run.Event, run.Run)
}

// counterpartOf is the raw counterpart of an instance of run (JobReportOf), or why it has none.
func counterpartOf(in Inputs, job StreamJob, run StreamRun, held bool, sources, ordinals map[string]int) (raw.Job, string) {
	if !held {
		return raw.Job{}, fmt.Sprintf("the stream names no workflow run of its attempt %s, so its event is not known", job.Attempt)
	}
	r := in.Capacity.Repositories[job.Repository]
	if r == nil {
		return raw.Job{}, "the capacity input holds no record of " + job.Repository
	}
	var event []raw.Run
	if run.Group != "" {
		pull, copied := sources[run.Copy]
		ordinal := ordinals[run.Group]
		switch {
		case !copied:
			return raw.Job{}, fmt.Sprintf("the stream names no arrival of copy %q, so the recorded groups of its source are not known", run.Copy)
		case ordinal == 0:
			return raw.Job{}, fmt.Sprintf("the stream names no creation of group %s, so its ordinal among the copy's groups is not known", run.Group)
		}
		group, has := selection.GroupCounterpart(r.Runs, pull, ordinal)
		if !has {
			return raw.Job{}, fmt.Sprintf("its run is of the copy's group %d, and its source %s#%d had %d recorded merge groups: no recorded event is its counterpart", ordinal,
				job.Repository, pull, len(selection.RecordedGroups(r.Runs, pull)))
		}
		event = group.Runs
	} else {
		for _, recorded := range r.Runs {
			if recorded.ID == run.SourceRun {
				event = append(event, recorded)
			}
		}
		if len(event) == 0 {
			return raw.Job{}, fmt.Sprintf("its run plays no recorded run of %s (it names recorded run %d)", job.Repository, run.SourceRun)
		}
	}
	i := slices.IndexFunc(event, func(recorded raw.Run) bool { return recorded.Path == run.Workflow && recorded.Event == run.Event })
	if i < 0 {
		return raw.Job{}, fmt.Sprintf("its counterpart event's recorded runs hold none of %s on %s", run.Workflow, run.Event)
	}
	recorded := event[i]
	for _, candidate := range sortedJobs(r.Jobs[recorded.ID]) {
		if candidate.Attempt == run.Number && candidate.Name == job.Name {
			return candidate, ""
		}
	}
	return raw.Job{}, fmt.Sprintf("the recorded run %d attempt %d holds no job named %q: the recorded run did not have it", recorded.ID, run.Number, job.Name)
}

// pairOf is the pair of an instance and its raw counterpart, each of the five differences the two
// sides' moments give.
func pairOf(identity InstanceIdentity, named RecordedJob, counterpart raw.Job, job StreamJob) JobPair {
	pair := JobPair{Instance: identity, Raw: named}
	ns := func(t *time.Time) *int64 {
		if t == nil {
			return nil
		}
		return new(t.UnixNano())
	}
	span := func(from, to *int64) *int64 {
		if from == nil || to == nil {
			return nil
		}
		return new(*to - *from)
	}
	rawReady, rawStart, rawEnd := ns(counterpart.Created), ns(startOf(counterpart)), ns(counterpart.Completed)
	simReady, simStart, simEnd := ns(job.Ready), ns(job.Started), ns(job.Ended)
	for _, m := range []struct {
		measure        string
		raw, simulated *int64
	}{
		{MeasureReady, rawReady, simReady},
		{MeasureStart, rawStart, simStart},
		{MeasureEnd, rawEnd, simEnd},
		{MeasureWait, span(rawReady, rawStart), span(simReady, simStart)},
		{MeasureDuration, span(rawStart, rawEnd), span(simStart, simEnd)},
	} {
		if m.raw == nil || m.simulated == nil {
			pair.Missing = append(pair.Missing, m.measure)
			continue
		}
		d := *m.simulated - *m.raw
		pair.Differences = append(pair.Differences, TimeDifference{Measure: m.measure, Raw: *m.raw, Simulated: *m.simulated, Difference: time.Duration(d), Sign: signOf(d),
			Unit: UnitSeconds})
	}
	return pair
}

// Occupancy is the combined occupancy of both sides over the span: on the raw side each job of
// every repository of the capacity input that ran (task cr-collect's rule, raw.Job.Ran), from its
// started_at to its completed_at; on the simulated side each job the stream started, from its start
// to its effective end, a competing repository's recorded job included; each clipped to the span,
// one still running at its end held to it. Over each common half-open interval between consecutive
// change points of either side it gives each side's busy slots and their difference, and over the
// span the difference in slot-seconds.
func Occupancy(in Inputs, s Stream) ([]OccupancyInterval, SlotSeconds) {
	from, end := s.From.UnixNano(), s.End.UnixNano()
	deltas := [2]map[int64]int{{}, {}}
	add := func(side int, start time.Time, stop *time.Time) {
		a, b := max(start.UnixNano(), from), end
		if stop != nil {
			b = min(stop.UnixNano(), end)
		}
		if b > a {
			deltas[side][a]++
			deltas[side][b]--
		}
	}
	for _, repository := range slices.Sorted(maps.Keys(in.Capacity.Repositories)) {
		r := in.Capacity.Repositories[repository]
		if r == nil {
			continue
		}
		for _, run := range slices.Sorted(maps.Keys(r.Jobs)) {
			for _, job := range r.Jobs[run] {
				if job.Ran() && job.Started != nil {
					add(0, *job.Started, job.Completed)
				}
			}
		}
	}
	for _, job := range s.Jobs {
		if job.Started != nil {
			add(1, *job.Started, job.Ended)
		}
	}
	points := slices.Sorted(maps.Keys(deltas[0]))
	for at := range deltas[1] {
		if _, held := deltas[0][at]; !held {
			points = append(points, at)
		}
	}
	slices.Sort(points)
	var intervals []OccupancyInterval
	var busy [2]int
	var slotNS int64
	for i, at := range points {
		busy[0], busy[1] = busy[0]+deltas[0][at], busy[1]+deltas[1][at]
		if i+1 == len(points) {
			break
		}
		next := points[i+1]
		d := busy[1] - busy[0]
		intervals = append(intervals, OccupancyInterval{From: time.Unix(0, at).UTC(), To: time.Unix(0, next).UTC(), Raw: busy[0], Simulated: busy[1], Difference: d,
			Sign: signOf(int64(d)), Unit: UnitSlots})
		slotNS += int64(d) * (next - at)
	}
	return intervals, SlotSeconds{Difference: time.Duration(slotNS), Sign: signOf(slotNS), Unit: UnitSlotSeconds}
}

// sortedRuns is runs in creation and id order.
func sortedRuns(runs []raw.Run) []raw.Run {
	out := slices.Clone(runs)
	slices.SortFunc(out, func(a, b raw.Run) int {
		return cmp.Or(a.Created.Compare(b.Created), cmp.Compare(a.ID, b.ID), cmp.Compare(a.Attempt, b.Attempt))
	})
	return out
}

// sortedJobs is jobs in attempt and id order.
func sortedJobs(jobs []raw.Job) []raw.Job {
	out := slices.Clone(jobs)
	slices.SortFunc(out, func(a, b raw.Job) int { return cmp.Or(cmp.Compare(a.Attempt, b.Attempt), cmp.Compare(a.ID, b.ID)) })
	return out
}
