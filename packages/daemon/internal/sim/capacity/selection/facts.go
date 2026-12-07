package selection

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// Facts is what `legion-sim capacity inputs` prepares for selection with the clone, beside the
// collected facts: each run's provenance, each run's changed paths, the simulated workloads, the
// listing of `.github/workflows/` at each proven workflow revision and at the final head, and the
// provenance of each run a trace manifest named that is no run of the window's own, with
// workflow_input_digest, the SHA-256 of their canonical JSON. An input prepared before the listings
// or the traced runs' provenance were read holds none, and its digest is unchanged.
type Facts struct {
	Provenance          []Provenance        `json:"provenance"`
	Paths               []RunPaths          `json:"paths"`
	SimulatedWorkloads  map[string]Workload `json:"simulated_workloads"`
	WorkflowListings    []WorkflowListing   `json:"workflow_listings,omitempty"`
	TracedProvenance    []Provenance        `json:"traced_provenance,omitempty"`
	WorkflowInputDigest string              `json:"workflow_input_digest"`
}

// WorkflowsDir is the directory GitHub reads a repository's workflows from.
const WorkflowsDir = ".github/workflows/"

// WorkflowListing is the files of WorkflowsDir in one revision's tree as `git ls-tree` lists them,
// each by its path and blob, in path order: the workflows that revision holds, and no other. A
// revision the clone could not list has no file and says why.
type WorkflowListing struct {
	Files       []TreeFile `json:"files"`
	Revision    string     `json:"revision"`
	Unavailable string     `json:"unavailable,omitempty"`
}

// TreeFile is one file of a tree: its blob and its path.
type TreeFile struct {
	Blob string `json:"blob"`
	Path string `json:"path"`
}

// Validate holds a listing to its revision, a whole commit, and to its files: each a blob directly
// in WorkflowsDir, by a whole blob id, in path order and named once; an unread listing holds none
// and names its reason.
func (l WorkflowListing) Validate() error {
	if !isCommit(l.Revision) || l.Files == nil {
		return fmt.Errorf("a workflow listing names no whole revision or no files: %q", l.Revision)
	}
	if l.Unavailable != "" && len(l.Files) != 0 {
		return fmt.Errorf("the unread workflow listing of %s holds files", l.Revision)
	}
	for i, file := range l.Files {
		name, inside := strings.CutPrefix(file.Path, WorkflowsDir)
		if !inside || name == "" || strings.Contains(name, "/") || !isCommit(file.Blob) || i > 0 && l.Files[i-1].Path >= file.Path {
			return fmt.Errorf("the workflow listing of %s holds %q, which is no blob of %s in path order", l.Revision, file.Path, WorkflowsDir)
		}
	}
	return nil
}

// RunPaths is one run's changed paths as git read them in the clone, or why they are unread.
type RunPaths struct {
	Repository string   `json:"repository"`
	Run        int64    `json:"run"`
	Paths      []string `json:"paths"`
	Read       bool     `json:"read"`
	Gap        string   `json:"gap,omitempty"`
}

// Digest is the SHA-256 of the facts' provenance, paths, workloads and listings as canonical JSON.
func (f Facts) Digest() (string, error) {
	copied := f
	copied.WorkflowInputDigest = ""
	data, err := json.Marshal(copied)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// RecordOf is the record a repository's collected facts give for proving its runs, with the clone
// and the selection input a source-(4) candidate's evaluation reads (either may be nil).
func RecordOf(repository string, r *raw.CapacityRepository, git Repository, input *SelectionInput) Record {
	rec := Record{Repository: repository, DefaultBranch: r.DefaultBranch, Runs: r.Runs, CheckoutLogs: r.CheckoutLogs,
		Activity: r.Activity, Pulls: r.Pulls, Timelines: r.Timelines, Git: git}
	if rec.DefaultBranch == "" {
		rec.DefaultBranch = "main"
	}
	rec.Evaluate = candidateEvaluator(rec, input)
	return rec
}

// candidateEvaluator evaluates one source-(4) input set of a recorded run: the run's event as the
// record holds it, over the candidate's own files, with the changes job's filters from the exact
// capture of that candidate (its run, attempt, input-set digest, merged tree and base tip) and the
// change measured from the merge base of its first tip and the head.
func candidateEvaluator(rec Record, input *SelectionInput) func(run raw.Run, files Files, set InputSet) Selection {
	return func(run raw.Run, files Files, set InputSet) Selection {
		ev := RecordedEvent(run, rec, Provenance{}, nil)
		ev.SHA = ""
		req := Request{Workflow: run.Path, Revision: set.Tree, Event: ev, Files: files, Referenced: run.ReferencedWorkflows}
		if req.Revision == "" && len(set.Tips) > 0 {
			req.Revision = set.Tips[0]
		}
		if set.Tree != "" && len(set.Tips) > 0 {
			tip := set.Tips[0]
			changes := &Changes{PathsGap: "no clone measures the candidate's change"}
			if rec.Git != nil {
				if base, held, err := rec.Git.MergeBase(tip, run.HeadSHA); err == nil && held {
					if paths, err := rec.Git.ChangedPaths(base, run.HeadSHA); err == nil {
						changes.Paths, changes.PathsRead, changes.PathsGap = paths, true, ""
					}
				}
			}
			changes.Resolve = func(string) (*Entry, error) {
				if input == nil {
					return nil, fmt.Errorf("no selection input holds the capture of candidate %s", set.Digest)
				}
				id, attempt, digest := run.ID, run.Attempt, set.Digest
				entry, err := input.Find(Need{Kind: NeedCandidate, Repository: rec.Repository, Run: &id, Attempt: &attempt,
					InputSet: &digest, Tree: set.Tree, Base: &tip})
				if err == nil {
					err = entry.Replayable()
				}
				return entry, err
			}
			req.Changes = changes
		}
		return Select(req)
	}
}

// PrepareFacts proves every run of a repository with the clone, reads each run's changed paths,
// adds to the repository's sources each workflow file a selection reads that the clone holds (each
// proven revision's workflow and local calls, and the final head's workflows), read at readAt,
// prepares the simulated workloads, and lists WorkflowsDir at each distinct exact workflow revision
// and at the final head (WorkflowListing), which says which workflows, and so which cancelling acts'
// jobs, each revision holds. It proves each run a trace manifest named too (proveTraced). Nothing
// missing is filled: it is named.
func PrepareFacts(repository string, r *raw.CapacityRepository, git Repository, input *SelectionInput, finalHead string, readAt time.Time) Facts {
	rec := RecordOf(repository, r, git, input)
	facts := Facts{Provenance: []Provenance{}, Paths: []RunPaths{}}
	reads := newSourceReads(repository, r, git, readAt)
	for _, run := range r.Runs {
		p := Prove(run, rec)
		facts.Provenance = append(facts.Provenance, p)
		if p.Status == Exact && p.WorkflowRevision != nil {
			reads.workflow(p.WorkflowRevision.Commit, run.Path)
		}
		facts.Paths = append(facts.Paths, runPaths(repository, run, rec, p))
	}
	facts.TracedProvenance = reads.proveTraced(rec)
	if finalHead != "" && git != nil {
		for _, path := range workflowPaths(r.Sources, r.Workflows) {
			reads.workflow(finalHead, path)
		}
	}
	facts.SimulatedWorkloads = PrepareWorkloads(facts.Provenance, finalHead, git)
	if git != nil {
		revisions := map[string]bool{}
		for _, p := range facts.Provenance {
			if p.Status == Exact && p.WorkflowRevision != nil {
				revisions[p.WorkflowRevision.Commit] = true
			}
		}
		if isCommit(finalHead) {
			revisions[finalHead] = true
		}
		for _, revision := range slices.Sorted(maps.Keys(revisions)) {
			facts.WorkflowListings = append(facts.WorkflowListings, listWorkflows(git, revision))
		}
	}
	facts.WorkflowInputDigest, _ = facts.Digest()
	return facts
}

// TracedFacts is the selection facts of a repository the collection read for a trace manifest
// alone, with no capacity reads of its own: the provenance of each run the manifest named
// (proveTraced), and nothing else.
func TracedFacts(repository string, r *raw.CapacityRepository, git Repository, readAt time.Time) Facts {
	facts := Facts{Provenance: []Provenance{}, Paths: []RunPaths{}, SimulatedWorkloads: map[string]Workload{}}
	facts.TracedProvenance = newSourceReads(repository, r, git, readAt).proveTraced(RecordOf(repository, r, git, nil))
	facts.WorkflowInputDigest, _ = facts.Digest()
	return facts
}

// sourceReads adds what a selection or a trace reads of a clone to a repository's sources, each
// file once, read at readAt.
type sourceReads struct {
	repository string
	r          *raw.CapacityRepository
	git        Repository
	readAt     time.Time
	held       map[string]bool
}

func newSourceReads(repository string, r *raw.CapacityRepository, git Repository, readAt time.Time) *sourceReads {
	s := &sourceReads{repository: repository, r: r, git: git, readAt: readAt, held: map[string]bool{}}
	for _, file := range r.Sources {
		s.held[file.Repository+"\x00"+file.Revision+"\x00"+file.Path] = true
	}
	return s
}

func (s *sourceReads) source(revision, path string) {
	key := s.repository + "\x00" + revision + "\x00" + path
	if s.held[key] || s.git == nil {
		return
	}
	s.held[key] = true
	s.r.Sources = append(s.r.Sources, ReadSource(s.git, s.repository, revision, path, s.readAt))
}

// workflow adds the workflow at path of revision and each local workflow it calls, transitively.
func (s *sourceReads) workflow(revision, path string) {
	queue := []string{path}
	seen := map[string]bool{}
	for len(queue) > 0 {
		next := queue[0]
		queue = queue[1:]
		if seen[next] {
			continue
		}
		seen[next] = true
		s.source(revision, next)
		data, err := SourceFiles(s.r.Sources).Workflow(s.repository, next, revision)
		if err != nil {
			continue
		}
		if w, err := ParseWorkflow(next, data); err == nil {
			queue = append(queue, w.CalledFiles()...)
		}
	}
}

// proveTraced proves each run a trace manifest named that is not one of the repository's own runs
// (raw.CapacityRepository.TracedRuns), as Prove proves a run, and adds its workflow and the local
// workflows it calls at its proven revision to the sources: the revision against which a traced
// job's step keys resolve. A run whose revision is not proven keeps its reason.
func (s *sourceReads) proveTraced(rec Record) []Provenance {
	var out []Provenance
	for _, run := range s.r.TracedRuns {
		if slices.ContainsFunc(s.r.Runs, func(own raw.Run) bool { return own.ID == run.ID }) {
			continue
		}
		p := Prove(run, rec)
		out = append(out, p)
		if p.Status == Exact && p.WorkflowRevision != nil {
			s.workflow(p.WorkflowRevision.Commit, run.Path)
		}
	}
	return out
}

// ReadSource is the source file the clone holds of path at revision, read at readAt: its blob and
// its content, or why it is unavailable ("absent" where the revision holds no such file).
func ReadSource(git Repository, repository, revision, path string, readAt time.Time) raw.SourceFile {
	file := raw.SourceFile{Repository: repository, Revision: revision, Path: path, Source: "clone", ReadAt: readAt.UTC()}
	blob, present, err := git.Blob(revision, path)
	switch {
	case err != nil:
		file.Unavailable = err.Error()
	case !present:
		file.Unavailable = "absent"
	default:
		data, err := git.Contents(blob)
		if err != nil {
			file.Unavailable = err.Error()
			break
		}
		file.Content, file.BlobSHA = new(string(data)), blob
	}
	return file
}

// listWorkflows is the listing of WorkflowsDir in revision's tree, as the clone answers it, or why
// the clone could not list it.
func listWorkflows(git Repository, revision string) WorkflowListing {
	l := WorkflowListing{Files: []TreeFile{}, Revision: revision}
	files, held, err := git.ListTree(revision, WorkflowsDir)
	switch {
	case err != nil:
		l.Unavailable = err.Error()
	case !held:
		l.Unavailable = "the clone holds no " + revision
	default:
		for _, path := range slices.Sorted(maps.Keys(files)) {
			l.Files = append(l.Files, TreeFile{Blob: files[path], Path: path})
		}
	}
	return l
}

// workflowPaths is every workflow path the repository's workflow listing and sources name.
func workflowPaths(sources []raw.SourceFile, workflows []raw.Workflow) []string {
	paths := map[string]bool{}
	for _, w := range workflows {
		if strings.HasPrefix(w.Path, ".github/workflows/") {
			paths[w.Path] = true
		}
	}
	for _, file := range sources {
		if strings.HasPrefix(file.Path, ".github/workflows/") {
			paths[file.Path] = true
		}
	}
	return slices.Sorted(maps.Keys(paths))
}

// runPaths reads a run's changed paths in the clone: a push's from its activity entry's before and
// after, a pull request event's from the merge base of its event base and head to the head, and a
// merge group's from its group parent to its head.
func runPaths(repository string, run raw.Run, rec Record, p Provenance) RunPaths {
	out := RunPaths{Repository: repository, Run: run.ID, Paths: []string{}}
	diff := func(from, to string) {
		if rec.Git == nil {
			out.Gap = "no clone answers git diff"
			return
		}
		paths, err := rec.Git.ChangedPaths(from, to)
		if err != nil {
			out.Gap = err.Error()
			return
		}
		out.Paths, out.Read = paths, true
	}
	switch run.Event {
	case "push":
		paths, read, gap := PushPaths(run, rec.Activity, rec.Git)
		if read {
			out.Paths, out.Read = paths, true
		}
		out.Gap = gap
	case "merge_group":
		if p.GroupParent != nil {
			diff(p.GroupParent.Commit, run.HeadSHA)
		}
	case "pull_request", "pull_request_review", "pull_request_target":
		if p.EventBase == nil || rec.Git == nil {
			out.Gap = "the event base is not proven, so the pull request's change is unmeasured"
			break
		}
		base, held, err := rec.Git.MergeBase(p.EventBase.Commit, run.HeadSHA)
		if err != nil || !held {
			out.Gap = fmt.Sprintf("%s and %s have no merge base in the clone", p.EventBase.Commit, run.HeadSHA)
			break
		}
		diff(base, run.HeadSHA)
	default:
		out.Gap = "a " + run.Event + " event has no changed paths a selection reads"
	}
	return out
}

// RecordedEvent is the event a recorded run was made by, as the record holds it: each value it
// does not hold is Unheld, never a guess.
func RecordedEvent(run raw.Run, rec Record, p Provenance, paths *RunPaths) Event {
	ev := Event{Repository: rec.Repository, Name: run.Event, RunID: strconv.FormatInt(run.ID, 10), Attempt: run.Attempt,
		Inputs: Unheld{What: "the dispatch's inputs"}}
	if p.ExecutionTree != nil {
		ev.SHA = p.ExecutionTree.Commit
	}
	payload := map[string]any{"repository": map[string]any{"default_branch": rec.DefaultBranch}}
	switch run.Event {
	case "push":
		ev.Ref, ev.Branch, ev.BranchRead = "refs/heads/"+run.HeadBranch, run.HeadBranch, true
	case "schedule", "workflow_dispatch":
		ev.Ref, ev.Branch, ev.BranchRead = "refs/heads/"+run.HeadBranch, run.HeadBranch, true
	case "merge_group":
		ev.Action, ev.Ref = "checks_requested", "refs/heads/"+run.HeadBranch
		if run.Group != nil {
			ev.Branch, ev.BranchRead = run.Group.Base, true
		}
		payload["merge_group"] = map[string]any{"head_sha": run.HeadSHA, "base_sha": Unheld{What: "the merge group's base_sha, which the run does not record"}}
	case "delete":
		ev.Ref = "refs/heads/" + rec.DefaultBranch
		payload["ref"], payload["ref_type"] = Unheld{What: "the deleted ref"}, Unheld{What: "the deleted ref's type"}
		if strings.HasPrefix(run.DisplayTitle, "gh-readonly-queue/") {
			payload["ref"], payload["ref_type"] = run.DisplayTitle, "branch"
		}
	case "workflow_run":
		ev.Ref, ev.Branch, ev.BranchRead = "refs/heads/"+rec.DefaultBranch, run.HeadBranch, true
		payload["workflow_run"] = Unheld{What: "the triggering run"}
	case "pull_request", "pull_request_review", "pull_request_target":
		pull, found := pullOf(run, rec)
		if branch, known := baseBranchAt(run, rec, pull, found); known {
			ev.Branch, ev.BranchRead = branch, true
		}
		if run.Event == "pull_request_target" {
			ev.Ref = "refs/heads/" + rec.DefaultBranch
		} else if pull != 0 {
			ev.Ref = "refs/pull/" + strconv.Itoa(pull) + "/merge"
		}
		action, label, review := recoverAction(run, rec, pull)
		ev.Action = action
		pr := map[string]any{
			"number":        Unheld{What: "the pull request's number"},
			"draft":         Unheld{What: "whether the pull request was a draft"},
			"labels":        Unheld{What: "the pull request's labels"},
			"head":          map[string]any{"repo": map[string]any{"id": Unheld{What: "the head repository's id"}}},
			"base":          map[string]any{"repo": map[string]any{"id": Unheld{What: "the base repository's id"}}},
			"changed_files": Unheld{What: "the pull request's changed files"},
			"additions":     Unheld{What: "the pull request's additions"},
			"deletions":     Unheld{What: "the pull request's deletions"},
		}
		if found {
			pr["number"] = float64(pull)
			if timeline, read := rec.Timelines[pull]; read {
				pr["draft"], pr["labels"] = stateAt(timeline, rec.Pulls[pull], run.Created)
			}
		}
		payload["pull_request"] = pr
		if label != "" {
			payload["label"] = map[string]any{"name": label}
		}
		if review != nil {
			payload["review"] = map[string]any{"state": review.State, "author_association": Unheld{What: "the review's author association"},
				"user": map[string]any{"type": review.ActorType}}
		}
	}
	if ev.Action != "" {
		payload["action"] = ev.Action
	}
	ev.Payload = payload
	if paths != nil {
		ev.Paths, ev.PathsRead, ev.PathsGap = paths.Paths, paths.Read, paths.Gap
	}
	return ev
}

// stateAt is whether a pull request was a draft and its labels at a moment, from its timeline:
// each label added and not removed by then, and its draft state as the last draft change before
// then left it, else its state at its opening (the final state where the timeline holds no
// change).
func stateAt(timeline []raw.TimelineEvent, pull raw.PullRequest, at time.Time) (any, any) {
	draft := any(Unheld{What: "whether the pull request was a draft at its opening"})
	changed := false
	labels := map[string]bool{}
	for _, event := range timeline {
		if event.At.After(at) {
			if !changed && (event.Kind == raw.EventReadyForReview || event.Kind == raw.EventConvertToDraft) {
				draft, changed = event.Kind == raw.EventReadyForReview, true
			}
			continue
		}
		switch event.Kind {
		case raw.EventLabeled:
			labels[event.Label] = true
		case raw.EventUnlabeled:
			delete(labels, event.Label)
		case raw.EventReadyForReview:
			draft, changed = false, true
		case raw.EventConvertToDraft:
			draft, changed = true, true
		}
	}
	if !changed {
		draft = pull.Draft
	}
	names := make([]any, 0, len(labels))
	for _, name := range slices.Sorted(maps.Keys(labels)) {
		names = append(names, map[string]any{"name": name})
	}
	return draft, names
}

// recoverAction is the activity type of a pull request event, from the record: the latest event
// of the pull request at or before the run's creation within targetEventWindow, read as the
// action it makes (a label as labeled with that label's name, a review as submitted, a head push
// as synchronize, the opening as opened). It is "" where the record holds none.
func recoverAction(run raw.Run, rec Record, pull int) (string, string, *raw.TimelineEvent) {
	type found struct {
		at     time.Time
		action string
		label  string
		review *raw.TimelineEvent
	}
	var best *found
	consider := func(f found) {
		if f.at.IsZero() || f.at.After(run.Created) || run.Created.Sub(f.at) > targetEventWindow {
			return
		}
		if best == nil || f.at.After(best.at) {
			best = &f
		}
	}
	if pull != 0 {
		if p, held := rec.Pulls[pull]; held {
			consider(found{at: p.Created, action: "opened"})
		}
		timeline := rec.Timelines[pull]
		for i := range timeline {
			event := &timeline[i]
			switch event.Kind {
			case raw.EventLabeled:
				consider(found{at: event.At, action: "labeled", label: event.Label})
			case raw.EventUnlabeled:
				consider(found{at: event.At, action: "unlabeled", label: event.Label})
			case raw.EventReadyForReview:
				consider(found{at: event.At, action: "ready_for_review"})
			case raw.EventConvertToDraft:
				consider(found{at: event.At, action: "converted_to_draft"})
			case raw.EventReviewed:
				if run.Event == "pull_request_review" {
					consider(found{at: event.At, action: "submitted", review: event})
				}
			}
		}
	}
	if push := headPush(run, rec.Activity); push != nil {
		consider(found{at: push.At, action: "synchronize"})
	}
	if best == nil {
		return "", "", nil
	}
	return best.action, best.label, best.review
}
