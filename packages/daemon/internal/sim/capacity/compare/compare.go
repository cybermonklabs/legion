package compare

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// The modes a stream is of, as event contract v19's header names them.
var (
	modeRecordedSchedule    = string(sim.ModeRecordedSchedule)
	modeSimulatedHistorical = string(sim.ModeSimulatedHistorical)
	modeCandidate           = string(sim.ModeCandidate)
)

// The groups of a stream report's rows.
const (
	GroupScheduling = "scheduling"
	GroupAPI        = "api"
)

// The verdicts of a row, a group and a mode: pass, fail and incomplete, which satisfies no passing
// check; and, of a row alone, reported, a difference the mode's rule names without failing it.
const (
	VerdictPass       = capacity.VerdictPass
	VerdictFail       = capacity.VerdictFail
	VerdictIncomplete = capacity.VerdictIncomplete
	VerdictReported   = "reported"
)

// The units of a row's values: integer epoch nanoseconds of an instant, a count of runs, of job
// instances or of requests, and a budget's units (requests, or points for graphql).
const (
	UnitNanoseconds = "ns"
	UnitRuns        = "runs"
	UnitJobs        = "jobs"
	UnitRequests    = "requests"
	UnitUnits       = "units"
)

// Observations is one export as the comparison reads it: a trace manifest, its bindings file and
// its raw reference file, each read by its own strict decoder (capacity.ReadTraceManifest,
// capacity.ReadTraceBindings, ReadReference) and held to one another (Pair).
type Observations struct {
	Manifest  capacity.TraceManifest
	Bindings  capacity.TraceBindings
	Reference Reference
}

// Pair holds a raw reference file to the trace manifest and bindings file of its export: its
// source_digest is the manifest's, and each line of a trace the manifest holds names that trace's
// repository, run, attempt and recorder job, and its binding's join, inventory job and inventory
// start. A line of a trace or a request the manifest does not hold is no refusal: the comparison
// names it, as a dropped event.
func Pair(m capacity.TraceManifest, b capacity.TraceBindings, r Reference) (Observations, error) {
	if r.Header.SourceDigest != m.SourceDigest {
		return Observations{}, fmt.Errorf("the raw reference was written from the observations %s, and its trace manifest from %s", r.Header.SourceDigest, m.SourceDigest)
	}
	traces := map[string]capacity.TraceJob{}
	for _, job := range m.Jobs {
		traces[job.TraceID] = job
	}
	bindings := map[string]capacity.TraceBinding{}
	for _, binding := range b.Jobs {
		bindings[binding.TraceID] = binding
	}
	for i, l := range r.Lines {
		job, held := traces[l.TraceID]
		if !held {
			continue
		}
		binding := bindings[l.TraceID]
		switch {
		case l.Repository != job.Repository || l.RunID != job.SourceRunID || l.RunAttempt != strconv.Itoa(job.SourceRunAttempt) ||
			l.JobInstanceID != job.SourceJobInstanceID:
			return Observations{}, fmt.Errorf("%s names %s run %s attempt %s and recorder job %s, and trace %s is of %s run %s attempt %d and recorder job %s",
				r.lineName(i), l.Repository, l.RunID, l.RunAttempt, l.JobInstanceID, job.TraceID, job.Repository, job.SourceRunID, job.SourceRunAttempt,
				job.SourceJobInstanceID)
		case l.Join != binding.Join || !equalString(l.InventoryJobID, binding.InventoryJobID):
			return Observations{}, fmt.Errorf("%s names the join %s and inventory job %s, and the binding of trace %s the join %s and inventory job %s",
				r.lineName(i), l.Join, orNull(l.InventoryJobID), job.TraceID, binding.Join, orNull(binding.InventoryJobID))
		case l.InventoryJobStartedAt != nil && binding.InventoryJobStartedAt != nil && !l.InventoryJobStartedAt.Equal(*binding.InventoryJobStartedAt):
			return Observations{}, fmt.Errorf("%s names I %s, and the binding of trace %s names %s", r.lineName(i), stamp(*l.InventoryJobStartedAt), job.TraceID,
				stamp(*binding.InventoryJobStartedAt))
		}
	}
	return Observations{Manifest: m, Bindings: b, Reference: r}, nil
}

// Inputs is what the comparison of a stream reads beside it: the capacity input the run played,
// the historical workload's selection document (task cr-select), whose check of each recorded run
// against its proven workflow recorded-schedule mode holds, the recorded observations
// (`--recorded-observations`, its bindings and `--recorded-reference`; nil where none were given),
// the replay templates (`--traces`, its bindings and `--trace-reference`), and the background and
// limit manifests; the request inputs a capacity-purpose run was not given, whose api_projection
// is full all the same, so its API group is incomplete, naming each; whether the run is of a
// performance purpose given no request inputs, its api_projection not_requested, which leaves the
// report with no API group and no API claim; and, in candidate mode, the baseline and the final
// head's selection its differences are explained by (nil where none was given).
type Inputs struct {
	Capacity        capacity.Inputs
	Selection       selection.Document
	Recorded        *Observations
	Templates       Observations
	Background      capacity.BackgroundManifest
	Limits          capacity.LimitManifest
	MissingInputs   []string
	APINotRequested bool
	Candidate       *Candidate
}

// Report is the comparison of one stream: its mode, each group of rows, the mode's verdict (fail
// where any group fails, else incomplete where any group could not compare, else pass), the
// recorded-run counts of each repository's recorded evidence the mode evaluated or used, and, in
// simulated historical mode, the job report.
type Report struct {
	Mode      string
	Groups    []Group
	Verdict   string
	Revisions []RevisionCounts
	Jobs      *JobReport
}

// Group is one group of a report's rows, with its verdict: fail where any row fails, else
// incomplete where any row could not be compared, else pass.
type Group struct {
	Name    string `json:"name"`
	Rows    []Row  `json:"rows"`
	Verdict string `json:"verdict"`
}

// Row is one compared value: its class, its unit, the recorded value and the replayed value (each
// nil where there is none), their difference (replayed less recorded) with its sign (+, - or 0),
// the row's verdict, and why, which names each failing or uncompared value. A candidate-mode
// difference row also names the one kind of difference it is (ExplainedByImplementation,
// ExplainedByLoad or ExplainedByHistorical; "" for none), and its recorded value is the baseline's.
type Row struct {
	Class      string `json:"class"`
	Difference *int64 `json:"difference"`
	Kind       string `json:"kind"`
	Reason     string `json:"reason"`
	Recorded   *int64 `json:"recorded"`
	Replayed   *int64 `json:"replayed"`
	Sign       string `json:"sign"`
	Unit       string `json:"unit"`
	Verdict    string `json:"verdict"`
}

// Group is the report's group of name, and whether it holds one.
func (r Report) Group(name string) (Group, bool) {
	i := slices.IndexFunc(r.Groups, func(g Group) bool { return g.Name == name })
	if i < 0 {
		return Group{}, false
	}
	return r.Groups[i], true
}

// valueRow is a row of class in unit comparing recorded with replayed, its difference and sign
// set where both are given.
func valueRow(class, unit string, recorded, replayed *int64) Row {
	row := Row{Class: class, Unit: unit, Recorded: recorded, Replayed: replayed}
	if recorded != nil && replayed != nil {
		d := *replayed - *recorded
		row.Difference = &d
		row.Sign = signOf(d)
	}
	return row
}

func signOf(d int64) string {
	switch {
	case d > 0:
		return "+"
	case d < 0:
		return "-"
	}
	return "0"
}

// verdictOf is the verdict of rows: fail where any fails, else incomplete where any is, else pass.
func verdictOf(verdicts ...string) string {
	switch {
	case slices.Contains(verdicts, VerdictFail):
		return VerdictFail
	case slices.Contains(verdicts, VerdictIncomplete):
		return VerdictIncomplete
	}
	return VerdictPass
}

func (g *Group) settle() {
	verdicts := make([]string, len(g.Rows))
	for i, row := range g.Rows {
		verdicts[i] = row.Verdict
	}
	g.Verdict = verdictOf(verdicts...)
}

// Compare is the comparison of stream s with the raw record in: its scheduling, in recorded-schedule
// mode (RecordedScheduling), in simulated historical mode (HistoricalScheduling, beside its job
// report, JobReportOf) and in candidate mode (CandidateScheduling, its differences from the
// baseline explained); its intrinsic work in both simulated modes (Intrinsic); in every mode its
// API use (API), with candidate mode's explained differences and accounting check (CandidateAPI)
// where the run was given its request inputs, incomplete where a capacity run was not, and absent
// for a performance purpose's run given none (not_requested); and the recorded-run counts of the
// evidence its mode evaluated or used (RevisionCountsOf). It refuses a stream of no known mode and
// a raw reference line whose inventory origin is not the collected start of its job.
func Compare(in Inputs, s Stream) (Report, error) {
	if s.Mode != modeRecordedSchedule && s.Mode != modeSimulatedHistorical && s.Mode != modeCandidate {
		return Report{}, fmt.Errorf("the stream's mode %q is none of %s, %s and %s", s.Mode, modeRecordedSchedule, modeSimulatedHistorical, modeCandidate)
	}
	report := Report{Mode: s.Mode}
	switch s.Mode {
	case modeRecordedSchedule:
		report.Groups = append(report.Groups, RecordedScheduling(in, s))
	case modeSimulatedHistorical:
		jobs := JobReportOf(in, s)
		report.Groups = append(report.Groups, HistoricalScheduling(in, s))
		report.Jobs = &jobs
	default:
		report.Groups = append(report.Groups, CandidateScheduling(in, s))
	}
	if s.Mode != modeRecordedSchedule {
		report.Groups = append(report.Groups, Intrinsic(in, s))
	}
	if !in.APINotRequested {
		api, err := API(in, s)
		if err != nil {
			return Report{}, err
		}
		if s.Mode == modeCandidate && len(in.MissingInputs) == 0 {
			api.Rows = append(api.Rows, CandidateAPI(in, s)...)
			api.settle()
		}
		report.Groups = append(report.Groups, api)
	}
	verdicts := make([]string, len(report.Groups))
	for i, g := range report.Groups {
		verdicts[i] = g.Verdict
	}
	report.Verdict, report.Revisions = verdictOf(verdicts...), RevisionCountsOf(in, s)
	return report, nil
}

// runClass is a (workflow, event) class of one repository's runs.
type runClass struct {
	repository, workflow, event string
}

func (c runClass) String() string {
	return fmt.Sprintf("runs of %s %s on %s", c.repository, c.workflow, c.event)
}

// jobKey is a recorded job by its repository and GitHub's numeric id.
type jobKey struct {
	repository string
	id         int64
}

// RecordedScheduling is recorded-schedule mode's scheduling group, the stream's runs and jobs
// against the capacity input's raw runs and jobs over the stream's span [From, End), every
// repository's: for each (workflow, event) class of a repository, the count of runs created in the
// span on each side; for each run of a project repository the span plays, the check of the run
// against the workflow at its proven revision the selection document holds, a run that workflow
// would not start failing and a run whose revision is not proven incomplete; and for each raw job of
// those runs, its ready (created_at), start (started_at, for a job that ran) and end (completed_at)
// in the span against the stream's instance of it at the same instant. Any difference fails, and
// so does an instance the record holds no job of.
func RecordedScheduling(in Inputs, s Stream) Group {
	g := Group{Name: GroupScheduling}
	checked := checksOf(in.Selection)
	within := func(t time.Time) bool { return !t.Before(s.From) && t.Before(s.End) }
	recorded, replayed := map[runClass]int64{}, map[runClass]int64{}
	var triggers []Row
	var rawJobs []jobKey
	held := map[jobKey]raw.Job{}
	for _, repository := range slices.Sorted(maps.Keys(in.Capacity.Repositories)) {
		r := in.Capacity.Repositories[repository]
		if r == nil {
			continue
		}
		project := r.Coverage != nil && !r.Coverage.OccupancyOnly
		runs := slices.Clone(r.Runs)
		slices.SortFunc(runs, func(a, b raw.Run) int { return cmp.Or(a.Created.Compare(b.Created), cmp.Compare(a.ID, b.ID)) })
		for _, run := range runs {
			jobs := slices.Clone(r.Jobs[run.ID])
			slices.SortFunc(jobs, func(a, b raw.Job) int { return cmp.Or(cmp.Compare(a.Attempt, b.Attempt), cmp.Compare(a.ID, b.ID)) })
			if !played(run, jobs, s.From, s.End) {
				continue
			}
			if within(run.Created) {
				recorded[runClass{repository, run.Path, run.Event}]++
			}
			if project {
				triggers = append(triggers, triggerRow(repository, run, checked[repository]))
			}
			for _, job := range jobs {
				key := jobKey{repository, job.ID}
				rawJobs, held[key] = append(rawJobs, key), job
			}
		}
	}
	for _, run := range s.Runs {
		if within(run.At) {
			replayed[runClass{run.Repository, run.Workflow, run.Event}]++
		}
	}
	classes := slices.Collect(maps.Keys(recorded))
	for class := range replayed {
		if _, both := recorded[class]; !both {
			classes = append(classes, class)
		}
	}
	slices.SortFunc(classes, func(a, b runClass) int {
		return cmp.Or(strings.Compare(a.repository, b.repository), strings.Compare(a.workflow, b.workflow), strings.Compare(a.event, b.event))
	})
	for _, class := range classes {
		row := valueRow(class.String(), UnitRuns, new(recorded[class]), new(replayed[class]))
		row.Verdict = VerdictPass
		if recorded[class] != replayed[class] {
			row.Verdict, row.Reason = VerdictFail, fmt.Sprintf("the record created %d of them in the span, and the stream %d", recorded[class], replayed[class])
		}
		g.Rows = append(g.Rows, row)
	}
	g.Rows = append(g.Rows, triggers...)
	instances := map[jobKey]int{}
	for i, job := range s.Jobs {
		if job.Source != nil {
			instances[jobKey{job.Repository, job.Source.JobID}] = i
		}
	}
	matched := map[int]bool{}
	for _, key := range rawJobs {
		job := held[key]
		i, found := instances[key]
		var instance *StreamJob
		if found {
			instance, matched[i] = &s.Jobs[i], true
		}
		g.Rows = append(g.Rows, jobRows(key, job, instance, within)...)
	}
	for i, job := range s.Jobs {
		if matched[i] {
			continue
		}
		row := Row{Class: fmt.Sprintf("job instance %s of %s", job.Instance, job.Repository), Verdict: VerdictFail,
			Reason: "the stream ran it, and the record holds no job of its source in the span: a recorded-schedule stream plays only the record's jobs"}
		if job.Source != nil {
			row.Reason = fmt.Sprintf("the stream ran it from job %d of run %d attempt %d, which is no raw job of a run the span plays", job.Source.JobID, job.Source.RunID,
				job.Source.RunAttempt)
		}
		g.Rows = append(g.Rows, row)
	}
	g.settle()
	return g
}

// played says whether the span [from, end) plays a raw run: created in it, or created before it
// with a job that completed in it or never.
func played(run raw.Run, jobs []raw.Job, from, end time.Time) bool {
	if !run.Created.Before(end) {
		return false
	}
	if !run.Created.Before(from) {
		return true
	}
	return slices.ContainsFunc(jobs, func(job raw.Job) bool { return job.Completed == nil || !job.Completed.Before(from) })
}

// triggerRow is the row of a project repository's recorded run's check against the workflow at
// its proven revision, as the selection document holds it.
func triggerRow(repository string, run raw.Run, checked map[int64]selection.RunSelection) Row {
	row := Row{Class: fmt.Sprintf("run %d of %s (%s on %s) against its proven workflow revision", run.ID, repository, run.Path, run.Event)}
	check, held := checked[run.ID]
	switch {
	case !held:
		row.Verdict, row.Reason = VerdictIncomplete, "the selection document holds no check of the run against its proven workflow revision"
	case check.Status == selection.StatusRun:
		row.Verdict = VerdictPass
	case check.Status == selection.StatusFault:
		row.Verdict, row.Reason = VerdictFail, "the workflow at its proven revision would not start it: "+check.Reason
	default:
		row.Verdict, row.Reason = VerdictIncomplete, checkReason(check)
	}
	return row
}

// jobRows are the rows of one raw job's ready, start and end against the stream's instance of it
// (nil where the stream ran none): each moment the record gives in the span, at its raw instant,
// and each the stream gives that the record does not.
func jobRows(key jobKey, job raw.Job, instance *StreamJob, within func(time.Time) bool) []Row {
	moments := []struct {
		name     string
		recorded *time.Time
		replayed func(*StreamJob) *time.Time
	}{
		{"ready (created_at)", job.Created, func(j *StreamJob) *time.Time { return j.Ready }},
		{"start (started_at)", startOf(job), func(j *StreamJob) *time.Time { return j.Started }},
		{"end (completed_at)", job.Completed, func(j *StreamJob) *time.Time { return j.Ended }},
	}
	var rows []Row
	for _, m := range moments {
		var recorded, replayed *int64
		if m.recorded != nil && within(*m.recorded) {
			recorded = new(m.recorded.UnixNano())
		}
		if instance != nil {
			if at := m.replayed(instance); at != nil {
				replayed = new(at.UnixNano())
			}
		}
		if recorded == nil && replayed == nil {
			continue
		}
		row := valueRow(fmt.Sprintf("job %d of %s run %d attempt %d %s", key.id, key.repository, job.RunID, job.Attempt, m.name), UnitNanoseconds, recorded, replayed)
		switch {
		case recorded == nil:
			row.Verdict, row.Reason = VerdictFail, "the stream gives it at "+stamp(time.Unix(0, *replayed))+", and the record gives none in the span"
		case replayed == nil:
			row.Verdict, row.Reason = VerdictFail, "the record gives it at "+stamp(time.Unix(0, *recorded))+", and the stream gives none"
		case *recorded != *replayed:
			row.Verdict, row.Reason = VerdictFail, fmt.Sprintf("the stream gives it at %s, and the record at %s", stamp(time.Unix(0, *replayed)),
				stamp(time.Unix(0, *recorded)))
		default:
			row.Verdict = VerdictPass
		}
		rows = append(rows, row)
	}
	return rows
}

// startOf is the start of a raw job that ran (task cr-collect's rule, raw.Job.Ran), nil for a job
// that did not, which takes no runner.
func startOf(job raw.Job) *time.Time {
	if !job.Ran() {
		return nil
	}
	return job.Started
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func orNull(s *string) string {
	if s == nil {
		return "null"
	}
	return *s
}
