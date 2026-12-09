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
// job's run, the run's proven workflow revision ("" where the input does not prove it), in
// candidate mode the proof that its required content is the final workload's, and, for a bound
// trace, each request's part (Segment) and the job's state-driven steps as its collected steps
// record them.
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
	Segments  []Segment
	Steps     []StateStep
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
		if t.Status == TraceBound {
			t.segment(in)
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
		t.Reason = fmt.Sprintf("the capacity input holds no jobs of run %d (trace manifests come from the ci-reading.py bundle's --api-replay-traces-out export)", runID)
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
// first, then the window's own runs. Trace manifests come from the ci-reading.py bundle's
// --api-replay-traces-out export.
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

// CollectedJob is the job of repository with GitHub's numeric id the capacity input collected, of
// any run (jobOfRepository): the job a raw reference line's inventory_job_id names, whose
// started_at that line's inventory origin must be (task cr-compare).
func (in Inputs) CollectedJob(repository string, id int64) (raw.Job, bool) {
	r := in.Repositories[repository]
	if r == nil {
		return raw.Job{}, false
	}
	return jobOfRepository(r, id)
}

// TracedRun is the run of repository with id that a trace manifest names, as the capacity input
// collected it (tracedRun): the run whose head commit a trace's job executed at.
func (in Inputs) TracedRun(repository string, id int64) (raw.Run, bool) {
	r := in.Repositories[repository]
	if r == nil {
		return raw.Run{}, false
	}
	run, _, _ := tracedRun(r, id)
	if run == nil {
		return raw.Run{}, false
	}
	return *run, true
}

func startOf(job raw.Job) string {
	if job.Started == nil {
		return "null"
	}
	return stamp(*job.Started)
}

// provenWorkflowRevision is the exact workflow revision the selection facts prove for the run's
// attempt, or, for a run a trace manifest named that is no run of the window's own, for the run
// (its record is of one attempt, and every attempt runs its workflow at that revision); "" where
// they prove none.
func provenWorkflowRevision(facts *selection.Facts, run int64, attempt int) string {
	if facts == nil {
		return ""
	}
	i := slices.IndexFunc(facts.Provenance, func(p selection.Provenance) bool { return p.Run == run && p.Attempt == attempt })
	p := facts.Provenance
	if i < 0 {
		i, p = slices.IndexFunc(facts.TracedProvenance, func(p selection.Provenance) bool { return p.Run == run }), facts.TracedProvenance
	}
	if i < 0 || p[i].Status != selection.Exact || p[i].WorkflowRevision == nil {
		return ""
	}
	return p[i].WorkflowRevision.Commit
}

// contentProof is the workload proof of a bound candidate trace: the files its job reads at the
// final workload (jobContent: its workflow and each local workflow it is called through, each file
// of each local action its steps use, and each script a `run:` step invokes), each blob at the
// trace's execution revision (its run's head commit, which may be a pull request's merge commit or
// a queue's group commit) and at the final workload, from the input's source files and workflow
// listings. Physical head inequality alone is no mismatch; an invocation no literal path names, or
// a file the input does not hold at either revision, leaves the content unproved.
func contentProof(in Inputs, t BoundTrace, final string) ContentProof {
	proof := ContentProof{Execution: t.Run.HeadSHA, Final: final, Files: []ContentFile{}}
	r := in.Repositories[t.Job.Repository]
	blob := func(revision, path string) string { return blobAt(r, in.Selection[t.Job.Repository], revision, path) }
	paths, unresolved, why := jobContent(inputFiles{r: r, revision: final}, t.Run.Path, t.Job.JobKey)
	if why != "" {
		proof.Status, proof.Reason = ContentIncomplete, fmt.Sprintf("at the final workload %s, %s", final, why)
		return proof
	}
	for _, path := range paths {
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
	if len(unresolved) > 0 && proof.Status != ContentDiffers {
		proof.Status, proof.Reason = ContentIncomplete, fmt.Sprintf("at the final workload %s the job invokes what no literal path names, so its content is not proven: %s", final,
			strings.Join(unresolved, "; "))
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
