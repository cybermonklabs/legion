package capacity

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// The states of a trace bound to a capacity input (BoundTrace.Status): bound to the collected job
// its binding names, where its selection rule lets it serve a job; incomplete, with why, where it
// cannot (an unbounded rule, a binding that names no inventory job, a run or jobs the input does
// not hold, or a candidate's content not proven); and refused, a candidate trace whose required
// content differs from the final workload's, which serves no instance.
const (
	TraceBound      = "bound"
	TraceIncomplete = "incomplete"
	TraceRefused    = "refused"
)

// TraceSet is a trace manifest and its bindings file, each with its SHA-256, and each trace bound
// to the collected job its binding names in a capacity input (BindTraces), in the manifest's order.
type TraceSet struct {
	Manifest       TraceManifest
	ManifestDigest string
	Bindings       TraceBindings
	BindingsDigest string
	Traces         []BoundTrace
}

// BoundTrace is one trace with what the capacity input says of its source job: the trace, its
// binding, its selection rule, its state with why, the collected job its binding names and that
// job's run, the run's proven workflow revision ("" where the input does not prove it), and, in
// candidate mode, the proof that its required content is the final workload's.
type BoundTrace struct {
	Job       TraceJob
	Binding   TraceBinding
	Rule      string
	Status    string
	Reason    string
	Inventory *raw.Job
	Run       *raw.Run
	Revision  string
	Content   *ContentProof
}

// ContentProof is a candidate trace's per-job workload proof: each file the job's run reads (its
// workflow, each script its steps run and each local action they use) with its blob at the trace's
// execution revision and at the final workload, and the proof's state: proven where every blob is
// the same, refused where one differs, and incomplete where one is not known at either revision.
type ContentProof struct {
	Execution string
	Final     string
	Files     []ContentFile
	Status    string
	Reason    string
}

// ContentFile is one file a candidate trace's job reads, with its blob at the trace's execution
// revision and at the final workload ("" where the input does not hold it).
type ContentFile struct {
	Path      string
	Execution string
	Final     string
}

// The states of a content proof.
const (
	ContentProven     = "proven"
	ContentDiffers    = "differs"
	ContentIncomplete = "incomplete"
)

// BindTraces binds each trace of m, whose bindings file is b, to the collected job its binding
// names in in, the capacity input of a run of workload (historical, or the candidate's final head
// commit). A binding names its job by GitHub's numeric job id (inventory_job_id), never by the job's
// name, and the recorder's UUID stays beside that id: a job the input holds of another run or another
// attempt than the trace's, a job not among the collected jobs of the trace's run attempt, a start
// that is not the collected started_at, a rendered name that is not the collected job's, a run of
// another workflow or event than the trace's, one recorder UUID bound to two jobs and one job bound
// to two traces are each refused. A binding that names no job (an ambiguous or no join), a run or
// jobs the input does not hold, and an unbounded rule leave that trace incomplete, never an invented
// identity. In candidate mode each bound trace's required content is held to the final workload's
// (ContentProof): different content refuses that trace alone, and unproved content leaves it
// incomplete. Many runs, attempts, job UUIDs and physical heads may meet in one manifest.
func BindTraces(in Inputs, m TraceManifest, manifestDigest string, b TraceBindings, bindingsDigest string, workload string) (TraceSet, error) {
	set := TraceSet{Manifest: m, ManifestDigest: manifestDigest, Bindings: b, BindingsDigest: bindingsDigest}
	uuids, claimed := map[string]string{}, map[string]string{}
	for _, job := range m.Jobs {
		t := BoundTrace{Job: job, Binding: b.bindingOf(job.TraceID)}
		var why string
		t.Rule, why = job.Rule()
		if err := t.bind(in); err != nil {
			return TraceSet{}, fmt.Errorf("trace %s: %w", job.TraceID, err)
		}
		if t.Inventory != nil {
			key := job.Repository + "#" + strconv.FormatInt(t.Inventory.ID, 10)
			if other, held := uuids[job.SourceJobInstanceID]; held && other != key {
				return TraceSet{}, fmt.Errorf("trace %s: the recorder's job %s is bound to inventory job %s here and to %s by another trace", job.TraceID,
					job.SourceJobInstanceID, key, other)
			}
			if other, held := claimed[key]; held {
				return TraceSet{}, fmt.Errorf("trace %s: inventory job %s is bound to trace %s as well", job.TraceID, key, other)
			}
			uuids[job.SourceJobInstanceID], claimed[key] = key, job.TraceID
		}
		if t.Status == TraceBound && t.Rule != SelectionSourceJob {
			t.Status, t.Reason = TraceIncomplete, why+": it has no usable origin"
		}
		if t.Status == TraceBound && workload != selection.WorkloadHistorical {
			proof := contentProof(in, t, workload)
			t.Content = &proof
			switch proof.Status {
			case ContentDiffers:
				t.Status, t.Reason = TraceRefused, proof.Reason
			case ContentIncomplete:
				t.Status, t.Reason = TraceIncomplete, proof.Reason
			}
		}
		set.Traces = append(set.Traces, t)
	}
	return set, nil
}

// bind finds the collected job the trace's binding names, or says why it cannot, or refuses a
// binding that claims another job than the input holds.
func (t *BoundTrace) bind(in Inputs) error {
	job, binding := t.Job, t.Binding
	t.Status = TraceIncomplete
	if binding.InventoryJobID == nil {
		t.Reason = fmt.Sprintf("its inventory join is %s, so it names no inventory job and its time-based replay is unknown", binding.Join)
		return nil
	}
	id, _ := strconv.ParseInt(*binding.InventoryJobID, 10, 64)
	runID, _ := strconv.ParseInt(job.SourceRunID, 10, 64)
	r := in.Repositories[job.Repository]
	if r == nil {
		t.Reason = "the capacity input holds nothing of " + job.Repository
		return nil
	}
	run, jobs, held := tracedRun(r, runID)
	if !held {
		t.Reason = fmt.Sprintf("the capacity input holds no jobs of run %d (`legion-sim collect --trace-manifest` reads them)", runID)
		return nil
	}
	i := slices.IndexFunc(jobs, func(j raw.Job) bool { return j.ID == id })
	if i < 0 {
		if other, found := jobOfRepository(r, id); found {
			return fmt.Errorf("its binding names job %d of run %d, not of the trace's run %d", id, other.RunID, runID)
		}
		return fmt.Errorf("its binding names job %d, which is no job of run %d as collected", id, runID)
	}
	collected := jobs[i]
	switch {
	case collected.Attempt != job.SourceRunAttempt:
		return fmt.Errorf("its binding names job %d of run %d's attempt %d, not of the trace's attempt %d", id, runID, collected.Attempt, job.SourceRunAttempt)
	case binding.JobName != nil && *binding.JobName != collected.Name:
		return fmt.Errorf("its binding names job %d %q, and the collected job %d is %q", id, *binding.JobName, id, collected.Name)
	case binding.InventoryJobStartedAt != nil && (collected.Started == nil || !collected.Started.Equal(*binding.InventoryJobStartedAt)):
		return fmt.Errorf("its binding's inventory_job_started_at %s is not job %d's collected started_at %s", stamp(*binding.InventoryJobStartedAt), id,
			startOf(collected))
	case run != nil && (job.EventName != run.Event || job.WorkflowPath != run.Path && !strings.HasPrefix(job.WorkflowPath, run.Path+" ")):
		return fmt.Errorf("its run %d is %s's %s run, not the trace's %s %s", runID, run.Path, run.Event, job.WorkflowPath, job.EventName)
	}
	t.Inventory, t.Run = &collected, run
	switch {
	case run == nil:
		t.Reason = fmt.Sprintf("the capacity input holds run %d's jobs and not the run itself", runID)
		return nil
	case binding.InventoryJobStartedAt == nil || collected.Started == nil:
		t.Reason = fmt.Sprintf("job %d has no inventory start, so the trace has no origin", id)
		return nil
	}
	t.Revision = provenWorkflowRevision(in.Selection[job.Repository], runID, job.SourceRunAttempt)
	t.Status, t.Reason = TraceBound, ""
	return nil
}

// tracedRun is the run of r the trace manifest names, with its collected jobs: the traced runs
// first (`collect --trace-manifest`), then the window's own runs, which a census collection reads
// with the same listing.
func tracedRun(r *raw.CapacityRepository, id int64) (*raw.Run, []raw.Job, bool) {
	jobs, held := r.TracedJobs[id]
	if !held {
		jobs, held = r.Jobs[id]
	}
	for _, runs := range [][]raw.Run{r.TracedRuns, r.Runs} {
		if i := slices.IndexFunc(runs, func(run raw.Run) bool { return run.ID == id }); i >= 0 {
			run := runs[i]
			return &run, jobs, held
		}
	}
	return nil, jobs, held
}

// jobOfRepository is the collected job of r with id, of any run.
func jobOfRepository(r *raw.CapacityRepository, id int64) (raw.Job, bool) {
	for _, byRun := range []map[int64][]raw.Job{r.TracedJobs, r.Jobs} {
		for _, run := range slices.Sorted(maps.Keys(byRun)) {
			if i := slices.IndexFunc(byRun[run], func(j raw.Job) bool { return j.ID == id }); i >= 0 {
				return byRun[run][i], true
			}
		}
	}
	return raw.Job{}, false
}

func startOf(job raw.Job) string {
	if job.Started == nil {
		return "null"
	}
	return stamp(*job.Started)
}

// provenWorkflowRevision is the exact workflow revision the selection facts prove for the run's
// attempt, "" where they prove none.
func provenWorkflowRevision(facts *selection.Facts, run int64, attempt int) string {
	if facts == nil {
		return ""
	}
	i := slices.IndexFunc(facts.Provenance, func(p selection.Provenance) bool { return p.Run == run && p.Attempt == attempt })
	if i < 0 || facts.Provenance[i].Status != selection.Exact || facts.Provenance[i].WorkflowRevision == nil {
		return ""
	}
	return facts.Provenance[i].WorkflowRevision.Commit
}

// scriptPath is a repository-relative path of a script a step's run text names.
var scriptPath = regexp.MustCompile(`(?:^|[\s"'=(])(?:\./)?((?:[A-Za-z0-9_.-]+/)+[A-Za-z0-9_.-]+\.(?:sh|bash|py|js|mjs|cjs|ts|rb|pl))\b`)

// contentProof is the workload proof of a bound candidate trace: the files its job reads, read
// from the job's workflow at the final workload (its workflow file, each script a step's run text
// names and the action file of each local action a step uses), each blob at the trace's execution
// revision (its run's head commit, which may be a pull request's merge commit or a queue's group
// commit) and at the final workload, from the input's source files and workflow listings. Physical
// head inequality alone is no mismatch.
func contentProof(in Inputs, t BoundTrace, final string) ContentProof {
	proof := ContentProof{Execution: t.Run.HeadSHA, Final: final, Files: []ContentFile{}}
	r := in.Repositories[t.Job.Repository]
	blob := func(revision, path string) string { return blobAt(r, in.Selection[t.Job.Repository], revision, path) }
	paths := []string{t.Run.Path}
	content, held := sourceContent(r, final, t.Run.Path)
	if !held {
		proof.Status, proof.Reason = ContentIncomplete, fmt.Sprintf("the capacity input holds no %s at the final workload %s, so which files the job reads is not known", t.Run.Path, final)
		return proof
	}
	workflow, err := selection.ParseWorkflow(t.Run.Path, []byte(content))
	if err != nil {
		proof.Status, proof.Reason = ContentIncomplete, fmt.Sprintf("the final workload's %s does not parse: %v", t.Run.Path, err)
		return proof
	}
	key := t.Job.JobKey
	if _, after, nested := strings.Cut(key, " / "); nested {
		key = after
	}
	i := slices.IndexFunc(workflow.Jobs, func(j *selection.Job) bool { return j.Key == key })
	if i < 0 {
		proof.Status, proof.Reason = ContentIncomplete, fmt.Sprintf("the final workload's %s has no job %s", t.Run.Path, t.Job.JobKey)
		return proof
	}
	for _, step := range workflow.Jobs[i].Steps {
		for _, match := range scriptPath.FindAllStringSubmatch(step.Run, -1) {
			paths = append(paths, match[1])
		}
		if dir, local := strings.CutPrefix(step.Uses, "./"); local {
			action := strings.TrimSuffix(dir, "/") + "/action.yml"
			if blob(final, action) == "" {
				action = strings.TrimSuffix(dir, "/") + "/action.yaml"
			}
			paths = append(paths, action)
		}
	}
	slices.Sort(paths)
	for _, path := range slices.Compact(paths) {
		f := ContentFile{Path: path, Execution: blob(proof.Execution, path), Final: blob(final, path)}
		proof.Files = append(proof.Files, f)
		switch {
		case f.Execution == "" || f.Final == "":
			if proof.Status == "" {
				proof.Status, proof.Reason = ContentIncomplete, fmt.Sprintf("the blob of %s at the execution revision %s or the final workload %s is not known, so its content is not proven",
					path, proof.Execution, final)
			}
		case f.Execution != f.Final:
			proof.Status, proof.Reason = ContentDiffers, fmt.Sprintf("%s is blob %s at the execution revision %s and %s at the final workload %s, so the trace is no trace of the candidate's job",
				path, f.Execution, proof.Execution, f.Final, final)
		}
	}
	if proof.Status == "" {
		proof.Status = ContentProven
	}
	return proof
}

// sourceContent is the bytes the input holds of path at revision.
func sourceContent(r *raw.CapacityRepository, revision, path string) (string, bool) {
	for _, f := range r.Sources {
		if f.Revision == revision && f.Path == path && f.Content != nil {
			return *f.Content, true
		}
	}
	return "", false
}

// blobAt is the blob the input holds of path at revision: a source file read there, else the
// revision's workflow listing; "" where it holds neither.
func blobAt(r *raw.CapacityRepository, facts *selection.Facts, revision, path string) string {
	for _, f := range r.Sources {
		if f.Revision == revision && f.Path == path && f.Content != nil {
			return f.BlobSHA
		}
	}
	if facts != nil {
		for _, listing := range facts.WorkflowListings {
			if listing.Revision != revision {
				continue
			}
			if i := slices.IndexFunc(listing.Files, func(f selection.TreeFile) bool { return f.Path == path }); i >= 0 {
				return listing.Files[i].Blob
			}
		}
	}
	return ""
}

// traceOf is the trace of the set bound to the collected job of repository with that run, attempt
// and job id.
func (s TraceSet) traceOf(repository string, run int64, attempt int, job int64) (BoundTrace, bool) {
	for _, t := range s.Traces {
		if t.Job.Repository == repository && t.Inventory != nil && t.Inventory.RunID == run && t.Inventory.Attempt == attempt && t.Inventory.ID == job {
			return t, true
		}
	}
	return BoundTrace{}, false
}

// TracedInstance is one job instance a capacity run played, as trace placement reads it: its
// identity, its repository, the recorded source job it stands for (in recorded-schedule mode the
// recorded job itself, in a simulated mode the source job its intrinsic work came from), the
// revision its run ran at ("" where the run names none), its start on the run's clock, and the
// effective stop of an instance a cancel stopped (nil where none did).
type TracedInstance struct {
	Instance   string
	Repository string
	RunID      int64
	RunAttempt int
	JobID      int64
	Revision   string
	Start      time.Time
	Stop       *time.Time
}

// PlacedRequest is one traced request on the run's clock: its trace and sequence, its start, its
// response (nil where the trace has none, which stays unknown), and the request as the trace holds
// it, with its charge and budget.
type PlacedRequest struct {
	TraceID    string
	RequestSeq int64
	At         time.Time
	ResponseAt *time.Time
	Request    TraceRequest
}

// The states of an instance's trace contribution.
const (
	ContributionComplete   = "complete"
	ContributionIncomplete = "incomplete"
)

// TraceContribution is one instance's traced requests: the trace that serves it ("" where none
// does), complete or incomplete with each reason, its requests placed on the run's clock, the
// requests of its trace left unplaced because their time is unknown (an unbounded trace, a request
// with no offset), and the requests not generated because they fall after the instance's
// effective stop.
type TraceContribution struct {
	Instance   string
	Repository string
	TraceID    string
	Status     string
	Reasons    []string
	Requests   []PlacedRequest
	Unplaced   int
	AfterStop  int
}

// Place puts each instance's trace on the run's clock under mode: the trace bound to the
// instance's source job (selected by its source binding, never by a job's name, and never the
// cheapest of several). In recorded-schedule mode each request starts at the collected started_at
// of the job the trace's inventory_job_id names plus its offset_ns, and its response at that origin
// plus its response_offset_ns; in a simulated mode the same offsets are rebased onto the instance's
// own start. Offsets keep their sign and their nanoseconds, and a request with no response keeps
// none. A request that starts after an instance's effective stop is not generated; one already
// started keeps its observed or unknown response. An instance with no trace, a trace that is
// incomplete or refused, and a request with no offset make that instance's contribution incomplete,
// naming it, and the other instances are placed all the same. A trace whose run's proven revision is
// not the revision the instance's run ran at is refused.
func (s TraceSet) Place(mode string, instances []TracedInstance) ([]TraceContribution, error) {
	out := make([]TraceContribution, 0, len(instances))
	for _, inst := range instances {
		c := TraceContribution{Instance: inst.Instance, Repository: inst.Repository, Status: ContributionComplete, Requests: []PlacedRequest{}}
		source := fmt.Sprintf("job %d of run %d attempt %d", inst.JobID, inst.RunID, inst.RunAttempt)
		t, found := s.traceOf(inst.Repository, inst.RunID, inst.RunAttempt, inst.JobID)
		if !found {
			c.Status, c.Reasons = ContributionIncomplete, []string{fmt.Sprintf("instance %s: no trace of its source %s", inst.Instance, source)}
			out = append(out, c)
			continue
		}
		c.TraceID = t.Job.TraceID
		if t.Status != TraceBound {
			c.Status, c.Unplaced = ContributionIncomplete, len(t.Job.Requests)
			c.Reasons = []string{fmt.Sprintf("instance %s: trace %s of its source %s is %s: %s", inst.Instance, t.Job.TraceID, source, t.Status, t.Reason)}
			out = append(out, c)
			continue
		}
		if mode != modeRecordedSchedule && t.Revision != "" && inst.Revision != "" && t.Revision != inst.Revision {
			return nil, fmt.Errorf("instance %s runs at revision %s, and trace %s of its source %s was recorded at proven revision %s", inst.Instance, inst.Revision,
				t.Job.TraceID, source, t.Revision)
		}
		origin := inst.Start
		if mode == modeRecordedSchedule {
			origin = *t.Inventory.Started
		}
		requests := slices.Clone(t.Job.Requests)
		slices.SortFunc(requests, func(a, b TraceRequest) int { return cmp.Compare(a.RequestSeq, b.RequestSeq) })
		for _, r := range requests {
			if r.OffsetNS == nil {
				c.Status, c.Unplaced = ContributionIncomplete, c.Unplaced+1
				c.Reasons = append(c.Reasons, fmt.Sprintf("instance %s: request %d of trace %s has no offset, so its time is unknown", inst.Instance, r.RequestSeq, t.Job.TraceID))
				continue
			}
			at := origin.Add(time.Duration(*r.OffsetNS))
			if inst.Stop != nil && at.After(*inst.Stop) {
				c.AfterStop++
				continue
			}
			p := PlacedRequest{TraceID: t.Job.TraceID, RequestSeq: r.RequestSeq, At: at, Request: r}
			if r.ResponseOffsetNS != nil {
				response := origin.Add(time.Duration(*r.ResponseOffsetNS))
				p.ResponseAt = &response
			}
			c.Requests = append(c.Requests, p)
		}
		out = append(out, c)
	}
	return out, nil
}

// forceCancelRoute is the route of GitHub's force-cancel of a run, with the run id or the
// recorder's placeholder for it.
var forceCancelRoute = regexp.MustCompile(`^/?repos/[^/]+/[^/]+/actions/runs/([^/]+)/force-cancel$`)

// CancelCallTime is the time the trace set gives the force-cancel call an actor job made on the run
// target, and how: the collected started_at of the job the trace's inventory_job_id names plus the
// offset_ns of the earliest POST force-cancel call that names target (or, where the recorder wrote
// the route with a placeholder, of the job's one force-cancel call). It gives none, with why, where
// the set holds no trace of the actor job, the trace is not bound (an unbounded rule, a binding
// that names no job), or no one call of the trace is the call on target.
func (s TraceSet) CancelCallTime(repository string, actor raw.Job, target int64) (time.Time, string, bool) {
	t, found := s.traceOf(repository, actor.RunID, actor.Attempt, actor.ID)
	switch {
	case !found:
		return time.Time{}, fmt.Sprintf("the trace manifest holds no trace bound to job %d", actor.ID), false
	case t.Status != TraceBound:
		return time.Time{}, fmt.Sprintf("trace %s of job %d is %s: %s", t.Job.TraceID, actor.ID, t.Status, t.Reason), false
	}
	var named, placeholders []TraceRequest
	for _, r := range t.Job.Requests {
		match := forceCancelRoute.FindStringSubmatch(r.Route)
		if r.Method != "POST" || match == nil {
			continue
		}
		if id, err := strconv.ParseInt(match[1], 10, 64); err == nil {
			if id == target {
				named = append(named, r)
			}
			continue
		}
		placeholders = append(placeholders, r)
	}
	slices.SortFunc(named, func(a, b TraceRequest) int { return cmp.Compare(a.RequestSeq, b.RequestSeq) })
	var call TraceRequest
	switch {
	case len(named) > 0:
		call = named[0]
	case len(placeholders) == 1:
		call = placeholders[0]
	default:
		return time.Time{}, fmt.Sprintf("trace %s holds no one force-cancel call of run %d", t.Job.TraceID, target), false
	}
	if call.OffsetNS == nil {
		return time.Time{}, fmt.Sprintf("trace %s's force-cancel call %d has no offset", t.Job.TraceID, call.RequestSeq), false
	}
	at := t.Inventory.Started.Add(time.Duration(*call.OffsetNS)).UTC()
	return at, fmt.Sprintf("the force-cancel call's own time, request %d of trace %s: job %d's collected started_at %s plus its offset_ns %d", call.RequestSeq,
		t.Job.TraceID, actor.ID, stamp(*t.Inventory.Started), *call.OffsetNS), true
}
