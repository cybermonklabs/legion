package selection

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// DocumentVersion is the selection document's own schema_version.
const DocumentVersion = 1

// WorkloadHistorical is the --workload value of both historical modes, whose recorded events keep
// the selection GitHub recorded.
const WorkloadHistorical = "historical"

// recordedEvents are the events whose runs a selection document names.
var recordedEvents = []string{"pull_request", "merge_group", "push", "schedule", "workflow_dispatch", "workflow_run",
	"pull_request_review", "pull_request_target", "delete"}

// Document is `legion-sim capacity select`'s output: for each recorded event of the capacity
// input, its runs with their selected jobs, concurrency groups, the provenance each used and each
// incomplete selection with its reason.
type Document struct {
	CapacityInputDigest  string           `json:"capacity_input_digest"`
	Events               []EventSelection `json:"events"`
	SchemaVersion        int              `json:"schema_version"`
	SelectionInputDigest string           `json:"selection_input_digest"`
	Workload             string           `json:"workload"`
}

// EventSelection is one recorded event, the runs GitHub made of one delivery: its repository, name,
// head commit and branch and the second its runs were made in, and each run's selection.
type EventSelection struct {
	Repository string         `json:"repository"`
	Event      string         `json:"event"`
	HeadSHA    string         `json:"head_sha"`
	HeadBranch string         `json:"head_branch"`
	Created    time.Time      `json:"created"`
	Status     string         `json:"status"`
	Runs       []RunSelection `json:"runs"`
}

// RunSelection is one run of an event: in historical mode a recorded run, its provenance, the
// trigger check of its workflow at its proven revision, and three things kept apart: the jobs
// GitHub materialized (Recorded), whether the run ended cancelled (the lifecycle that can stop a
// later job being materialized), and, where its workflow at an exact revision starts it, the jobs
// its workflow logic selects (Selection) with whether they reproduce the materialized ones
// (Reproduced, from ReproduceRecorded; incomplete where it was not evaluated). In candidate mode a
// run is one workflow of the final head and its evaluated selection. Status is run, no_run,
// incomplete, or fault (a recorded run its proven workflow would not start).
type RunSelection struct {
	Run        int64            `json:"run"`
	Attempt    int              `json:"attempt"`
	Workflow   string           `json:"workflow"`
	Status     string           `json:"status"`
	Reason     string           `json:"reason,omitempty"`
	Provenance *Provenance      `json:"provenance"`
	Trigger    *TriggerDecision `json:"trigger"`
	Recorded   []string         `json:"recorded_jobs"`
	Cancelled  bool             `json:"cancelled"`
	Reproduced string           `json:"reproduced,omitempty"`
	Selection  *Selection       `json:"selection"`
}

// The answers of ReproduceRecorded: exact only where the selection is complete and selects
// exactly the jobs GitHub materialized; incomplete where a job is undecided, which never counts as
// a match; differs otherwise.
const (
	ReproducedExact      = "exact"
	ReproducedIncomplete = "incomplete"
	ReproducedDiffers    = "differs"
)

// ReasonMaterializationUnknown names a job of a run that ended cancelled which its workflow logic
// selects and GitHub did not materialize: the job had not started by the cancel, and the record
// cannot say whether the cancellation stopped its creation.
const ReasonMaterializationUnknown = "cancelled_job_materialization_unknown"

// materializationEvidence is the evidence the record lacks to decide such a job.
const materializationEvidence = "the record holds no time of the cancel against the completion of the job's needs, no actor of the cancel and no API request that made it"

// RecordedNames is the check name of each job a recorded attempt started: every job of it that
// was not skipped and that a runner label places, leaving out the checks a job posted itself.
func RecordedNames(jobs []raw.Job, attempt int) []string {
	names := []string{}
	for _, job := range jobs {
		if job.Attempt != attempt || len(job.Labels) == 0 {
			continue
		}
		if job.Conclusion != nil && *job.Conclusion == "skipped" {
			continue
		}
		names = append(names, job.Name)
	}
	slices.Sort(names)
	return names
}

// recordedResults is each job of a recorded attempt that a runner label places, by its check
// name, with the conclusion GitHub recorded (Request.Results).
func recordedResults(jobs []raw.Job, attempt int) map[string]string {
	results := map[string]string{}
	for _, job := range jobs {
		if job.Attempt != attempt || len(job.Labels) == 0 || job.Conclusion == nil {
			continue
		}
		results[job.Name] = *job.Conclusion
	}
	return results
}

// ReproduceRecorded evaluates a recorded run's workflow (req: the workflow at its proven
// revision, the run's event, files, changes and referenced workflows) with the conclusions the
// run's attempt recorded and whether it ended cancelled, and sets the jobs its workflow logic
// selects beside the jobs GitHub materialized in that attempt. A cancellation can stop a later
// job being materialized: in a run that ended cancelled, a selected job GitHub did not
// materialize had not started by the cancel, and the record cannot say whether the cancel
// stopped it, so that job is incomplete (ReasonMaterializationUnknown, naming the evidence the
// record lacks), never inferred either way. The answer is exact only for a complete selection
// whose jobs are the materialized ones.
func ReproduceRecorded(req Request, run raw.Run, jobs []raw.Job) (Selection, string) {
	req.Results, req.Cancelled = recordedResults(jobs, run.Attempt), run.Conclusion == "cancelled"
	sel := Select(req)
	materialized := RecordedNames(jobs, run.Attempt)
	if req.Cancelled {
		for i := range sel.Jobs {
			job := &sel.Jobs[i]
			if job.Status != JobSelected || job.Calls != "" || slices.Contains(materialized, job.Name) {
				continue
			}
			job.Status, job.Reason = JobIncomplete, ReasonMaterializationUnknown
			sel.Incomplete = append(sel.Incomplete, Gap{Subject: job.Name, Reason: ReasonMaterializationUnknown, Missing: materializationEvidence})
			sel.Status = StatusIncomplete
		}
	}
	selected := sel.Names()
	slices.Sort(selected)
	switch {
	case sel.Status == StatusIncomplete:
		return sel, ReproducedIncomplete
	case sel.Status == StatusRun && slices.Equal(selected, materialized):
		return sel, ReproducedExact
	}
	return sel, ReproducedDiffers
}

// CheckRecorded checks a recorded run against the workflow file at its proven revision: whether
// that file starts a run for the run's event. An unproven revision is incomplete, never a fault,
// and no other revision's file is read for it.
func CheckRecorded(run raw.Run, p Provenance, ev Event, files Files) RunSelection {
	out := RunSelection{Run: run.ID, Attempt: run.Attempt, Workflow: run.Path, Provenance: &p}
	if p.Status != Exact {
		out.Status, out.Reason = StatusIncomplete, cmp.Or(p.Reason, "the revision is "+p.Status+", which names no commit")
		if p.Status == ContentProven || p.Status == SelectionDetermined {
			out.Status, out.Reason = StatusRun, "every candidate of the bound starts the same selection ("+p.Status+")"
		}
		return out
	}
	w, err := readWorkflow(files, p.Repository, run.Path, p.WorkflowRevision.Commit)
	if err != nil {
		out.Status, out.Reason = StatusIncomplete, ReasonUnreadable+": "+err.Error()
		return out
	}
	decision := w.Starts(ev.trigger())
	out.Trigger = &decision
	switch {
	case decision.Incomplete != "":
		out.Status, out.Reason = StatusIncomplete, decision.Incomplete
	case decision.Starts:
		out.Status = StatusRun
	default:
		out.Status, out.Reason = StatusFault, fmt.Sprintf("run %d: %s at %s would not start it: %s", run.ID, run.Path, p.WorkflowRevision.Commit, decision.Reason)
	}
	return out
}

// eventKey is the delivery a run was made by: its event, head commit and branch, and second.
type eventKey struct {
	event, head, branch string
	created             time.Time
}

// SelectRecorded is the selection of every recorded event of the given repositories. With
// workload "historical" each recorded run keeps the jobs GitHub recorded, checked against its
// proven workflow; with a commit, each event is evaluated over that commit's workflows, the
// candidate's final head, which no recorded run of it exists for. facts are each repository's
// prepared facts (provenance and changed paths) and input the generator runs the changes job reads.
func SelectRecorded(repositories map[string]*raw.CapacityRepository, facts map[string]*Facts, input SelectionInput, workload string) (Document, error) {
	doc := Document{SchemaVersion: DocumentVersion, Workload: workload, Events: []EventSelection{}}
	candidate := workload != WorkloadHistorical
	if candidate && !isCommit(workload) {
		return Document{}, fmt.Errorf("--workload %q is neither historical nor a whole commit", workload)
	}
	for _, repository := range slices.Sorted(maps.Keys(repositories)) {
		r := repositories[repository]
		if r == nil || r.Coverage == nil || r.Coverage.OccupancyOnly {
			continue
		}
		prepared := facts[repository]
		if prepared == nil {
			return Document{}, fmt.Errorf("the capacity input holds no prepared selection facts of %s: run `capacity inputs` with its clone", repository)
		}
		rec := RecordOf(repository, r, nil, &input)
		provenance := map[int64]Provenance{}
		for _, p := range prepared.Provenance {
			provenance[p.Run] = p
		}
		paths := map[int64]*RunPaths{}
		for i := range prepared.Paths {
			paths[prepared.Paths[i].Run] = &prepared.Paths[i]
		}
		files := SourceFiles(r.Sources)
		events := map[eventKey]*EventSelection{}
		evaluated := map[eventKey]bool{}
		for _, run := range r.Runs {
			if !slices.Contains(recordedEvents, run.Event) {
				continue
			}
			key := eventKey{run.Event, run.HeadSHA, run.HeadBranch, run.Created.Truncate(time.Second)}
			es := events[key]
			if es == nil {
				es = &EventSelection{Repository: repository, Event: run.Event, HeadSHA: run.HeadSHA, HeadBranch: run.HeadBranch, Created: key.created, Runs: []RunSelection{}}
				events[key] = es
			}
			p, held := provenance[run.ID]
			if !held {
				p = Provenance{Repository: repository, Run: run.ID, Attempt: run.Attempt, Event: run.Event, Workflow: run.Path}
				p.incomplete(ReasonUnrecoverable, "the capacity input holds no provenance of the run")
			}
			ev := RecordedEvent(run, rec, p, paths[run.ID])
			if !candidate {
				checked := CheckRecorded(run, p, ev, files)
				checked.Recorded = RecordedNames(r.Jobs[run.ID], run.Attempt)
				checked.Cancelled = run.Conclusion == "cancelled"
				checked.Reproduced = ReproducedIncomplete
				if checked.Status == StatusRun && p.Status == Exact {
					sel, reproduced := ReproduceRecorded(Request{Workflow: run.Path, Revision: p.WorkflowRevision.Commit, Event: ev, Files: files,
						Changes: recordedChanges(repository, run, ev, input), Referenced: run.ReferencedWorkflows}, run, r.Jobs[run.ID])
					checked.Selection, checked.Reproduced = &sel, reproduced
				}
				es.Runs = append(es.Runs, checked)
				continue
			}
			if evaluated[key] {
				continue
			}
			evaluated[key] = true
			// The candidate's own run of this delivery: its first attempt, whose id and commit no
			// record holds.
			ev.Attempt, ev.RunID, ev.SHA = 1, "", ""
			for _, path := range workflowPaths(r.Sources, r.Workflows) {
				sel := Select(Request{Workflow: path, Revision: workload, Event: ev, Files: files,
					Changes: candidateChanges(repository, workload, ev, input)})
				if sel.Status == StatusNoRun {
					continue
				}
				es.Runs = append(es.Runs, RunSelection{Workflow: path, Status: sel.Status, Reason: gapsText(sel.Incomplete), Selection: &sel})
			}
		}
		keys := slices.Collect(maps.Keys(events))
		slices.SortFunc(keys, func(a, b eventKey) int {
			if c := a.created.Compare(b.created); c != 0 {
				return c
			}
			return cmp.Or(strings.Compare(a.event, b.event), strings.Compare(a.head, b.head), strings.Compare(a.branch, b.branch))
		})
		for _, key := range keys {
			es := events[key]
			es.Status = StatusRun
			for _, run := range es.Runs {
				switch {
				case run.Status == StatusFault:
					es.Status = StatusFault
				case run.Status == StatusIncomplete && es.Status != StatusFault:
					es.Status = StatusIncomplete
				}
			}
			doc.Events = append(doc.Events, *es)
		}
	}
	return doc, nil
}

// candidateChanges is the changes job's input for an event in candidate mode: the event's changed
// paths and the final head's own generator run (base kind self). A copy reads its own run by base
// kind through CopyNeed, which the queue's replay supplies.
func candidateChanges(repository, head string, ev Event, input SelectionInput) *Changes {
	self := head
	return &Changes{Paths: ev.Paths, PathsRead: ev.PathsRead, PathsGap: ev.PathsGap, RecordedBase: &self,
		Resolve: func(string) (*Entry, error) {
			entry, err := input.Find(Need{Kind: NeedFinalHead, Repository: repository, Tree: head, Base: &self})
			if err == nil {
				err = entry.Replayable()
			}
			return entry, err
		}}
}

// recordedChanges is the changes job's input for a recorded run in historical mode: the run's
// changed paths and, where the selection input holds it, the generator capture of the run's own
// changes job (the recorded_run entry of that run at its execution tree, of the latest attempt up
// to the run's, since a re-run keeps a changes job that passed), whose base is the one that job's
// log named. Without that entry no selection input answers the run's filters, and every job that
// reads them is incomplete.
func recordedChanges(repository string, run raw.Run, ev Event, input SelectionInput) *Changes {
	changes := &Changes{Paths: ev.Paths, PathsRead: ev.PathsRead, PathsGap: ev.PathsGap}
	var found *Entry
	var attempt int
	for i := range input.Entries {
		record, err := input.Entries[i].Record()
		if err != nil || record.Need == nil {
			continue
		}
		need := record.Need
		if need.Kind != NeedRecorded || need.Repository != repository || need.Run == nil || *need.Run != run.ID ||
			need.Attempt == nil || *need.Attempt > run.Attempt || need.Tree != ev.SHA {
			continue
		}
		if found == nil || *need.Attempt > attempt {
			found, attempt, changes.RecordedBase = &input.Entries[i], *need.Attempt, record.BaseCommit
		}
	}
	if found != nil {
		changes.Resolve = func(string) (*Entry, error) { return found, nil }
	}
	return changes
}

func gapsText(gaps []Gap) string {
	parts := make([]string, len(gaps))
	for i, gap := range gaps {
		parts[i] = gap.Subject + ": " + gap.Reason
	}
	return strings.Join(parts, "; ")
}

// WriteDocument writes the document as indented JSON through window.WriteFile's atomic
// replacement and answers its SHA-256.
func WriteDocument(path string, doc Document) (string, error) {
	if doc.SchemaVersion != DocumentVersion || doc.Events == nil {
		return "", errors.New("selection document: no schema version or events")
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(doc); err != nil {
		return "", err
	}
	data := out.Bytes()
	sum := sha256.Sum256(data)
	err := window.WriteFile("selection document", path, func(file io.Writer) error {
		_, err := file.Write(data)
		return err
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(sum[:]), nil
}
