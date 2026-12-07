package selection

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// The proof statuses of a run's workflow revision (event contract, workflow_created): exact names
// one commit; content_proven and selection_determined name none and carry their bound; incomplete
// names its reason.
const (
	Exact               = "exact"
	ContentProven       = "content_proven"
	SelectionDetermined = "selection_determined"
	Incomplete          = "incomplete"
)

// The reasons a run's provenance is incomplete.
const (
	ReasonUnrecoverable = "workflow_revision_unrecoverable"
	ReasonAmbiguous     = "workflow_revision_ambiguous"
	ReasonBaseUnknown   = "base_branch_unknown"
	ReasonDisagree      = "sources_disagree"
	ReasonUnreadable    = "workflow_file_unreadable"
	ReasonSecondParent  = "second_parent_mismatch"
	ReasonNotDefault    = "not_on_default_branch"
	ReasonTargetTime    = "target_event_time_unknown"
)

// The captured sources a revision is read from.
const (
	SourceHeadSHA    = "head_sha"
	SourceReferenced = "referenced_workflows"
	SourceCheckout   = "checkout_log"
	SourceSibling    = "sibling_run"
	SourceMerge      = "merge_commit"
	SourceQueue      = "queue_branch"
	SourceActivity   = "activity"
	SourceSimulated  = "simulated"
)

// targetEventWindow is how long before a run's creation the record's event may lie for that event
// to be the one that made it: GitHub makes a run within seconds of its event.
const targetEventWindow = 5 * time.Minute

// Evidence is what a revision was read from: the referenced-workflows entry, the checkout log
// lines with the log's digest and job, the sibling runs, a merge commit's parents and where they
// were read, the activity entry, the queue branch, and whether a clone checked the commit.
type Evidence struct {
	Referenced   *raw.ReferencedWorkflow `json:"referenced,omitempty"`
	CheckoutJob  int64                   `json:"checkout_job,omitempty"`
	LogDigest    string                  `json:"log_digest,omitempty"`
	LogLines     []string                `json:"log_lines,omitempty"`
	SiblingRuns  []int64                 `json:"sibling_runs,omitempty"`
	Parents      []string                `json:"parents,omitempty"`
	ParentsFrom  string                  `json:"parents_from,omitempty"`
	Activity     *raw.Activity           `json:"activity,omitempty"`
	QueueBranch  string                  `json:"queue_branch,omitempty"`
	CloneChecked bool                    `json:"clone_checked,omitempty"`
}

// Revision is one of a run's revisions: its commit, the source it was read from and the
// evidence.
type Revision struct {
	Commit   string    `json:"commit"`
	Source   string    `json:"source"`
	Evidence *Evidence `json:"evidence"`
}

// Provenance is a recorded run's four revisions, kept apart: the workflow revision GitHub ran,
// the execution tree its github.sha names, the pull request head, and the event base; with a
// merge group's parent, the proof status and, for source (4), the proof itself. A run whose
// workflow revision no source yields is incomplete with its reason, and nothing reads the head's
// or today's workflow for it.
type Provenance struct {
	Repository       string    `json:"repository"`
	Run              int64     `json:"run"`
	Attempt          int       `json:"attempt"`
	Event            string    `json:"event"`
	Workflow         string    `json:"workflow"`
	Status           string    `json:"status"`
	Reason           string    `json:"reason,omitempty"`
	Detail           string    `json:"detail,omitempty"`
	PullRequest      int       `json:"pull_request,omitempty"`
	WorkflowRevision *Revision `json:"workflow_revision"`
	ExecutionTree    *Revision `json:"execution_tree"`
	PullRequestHead  *Revision `json:"pull_request_head"`
	EventBase        *Revision `json:"event_base"`
	GroupParent      *Revision `json:"group_parent"`
	Proof            *Proof    `json:"proof"`
}

func (p *Provenance) incomplete(reason, detail string) {
	p.Status, p.Reason, p.Detail = Incomplete, reason, detail
}

// Record is what proving a run reads: the repository and its default branch, every run (for
// siblings), the checkout lines kept per run, the activity record of every branch, the pull
// requests and their timelines, GitHub's commit reads, a clone (or nil), an event time the record
// states outright, and the evaluation of a source-(4) candidate's selection.
type Record struct {
	Repository    string
	DefaultBranch string
	Runs          []raw.Run
	CheckoutLogs  map[int64]raw.CheckoutLog
	Activity      []raw.Activity
	Pulls         map[int]raw.PullRequest
	Timelines     map[int][]raw.TimelineEvent
	Commits       map[string]Commit
	Git           Repository
	EventTimes    map[int64]time.Time
	Evaluate      func(run raw.Run, files Files, set InputSet) Selection
}

// Prove reads a recorded run's provenance from its captured sources, never from the head or
// today's workflow.
func Prove(run raw.Run, rec Record) Provenance {
	p := Provenance{Repository: rec.Repository, Run: run.ID, Attempt: run.Attempt, Event: run.Event, Workflow: run.Path}
	switch run.Event {
	case "push", "merge_group", "workflow_dispatch", "schedule", "workflow_run", "delete":
		proveHead(&p, run, rec)
	case "pull_request", "pull_request_review", "pull_request_target":
		provePull(&p, run, rec)
	default:
		p.incomplete(ReasonUnrecoverable, fmt.Sprintf("no source names the workflow revision of a %s run", run.Event))
	}
	return p
}

// proveHead reads a run whose head_sha is both its workflow revision and its execution tree,
// checking the commit in the clone, and for schedule, workflow_run and delete that it is on the
// default branch's first-parent history.
func proveHead(p *Provenance, run raw.Run, rec Record) {
	evidence := &Evidence{}
	p.WorkflowRevision = &Revision{Commit: run.HeadSHA, Source: SourceHeadSHA, Evidence: evidence}
	p.ExecutionTree = &Revision{Commit: run.HeadSHA, Source: SourceHeadSHA}
	p.Status = Exact
	if run.Event == "merge_group" && run.Group != nil {
		p.GroupParent = &Revision{Commit: run.Group.BaseSHA, Source: SourceQueue, Evidence: &Evidence{QueueBranch: run.HeadBranch}}
	}
	if run.Event == "push" {
		if entry, err := PushEntry(run, rec.Activity); err == nil && !zeroCommit(entry.Before) {
			p.EventBase = &Revision{Commit: entry.Before, Source: SourceActivity, Evidence: &Evidence{Activity: entry}}
		}
	}
	if rec.Git == nil {
		return
	}
	evidence.CloneChecked = true
	held, err := rec.Git.HasCommit(run.HeadSHA)
	if err != nil || !held {
		p.incomplete(ReasonUnrecoverable, fmt.Sprintf("the clone does not hold %s, the run's head_sha", run.HeadSHA))
		return
	}
	switch run.Event {
	case "schedule", "workflow_run", "delete":
		on, err := rec.Git.OnFirstParents(rec.DefaultBranch, run.HeadSHA)
		if err != nil || !on {
			p.incomplete(ReasonNotDefault, fmt.Sprintf("%s is not on %s's first-parent history", run.HeadSHA, rec.DefaultBranch))
		}
	}
}

var (
	mergeRef      = regexp.MustCompile(`^refs/pull/([0-9]+)/merge$`)
	fetchedRef    = regexp.MustCompile(`\+?([0-9a-f]{40}):refs/(remotes/pull/([0-9]+)/merge|remotes/origin/(\S+)|heads/(\S+))`)
	mergedAt      = regexp.MustCompile(`HEAD is now at ([0-9a-f]+) Merge ([0-9a-f]{40}) into ([0-9a-f]{40})`)
	checkedOutSHA = regexp.MustCompile(`(?:^|\s)([0-9a-f]{40})\s*$`)
)

// named is one source's claim of a commit, with the pull request number it names and the merge
// commit's parents where the source states them.
type named struct {
	commit   string
	source   string
	pull     int
	evidence *Evidence
	parents  []string
	disagree string
}

// referenced is source (1): the run's referenced-workflows entries of this repository whose ref is
// the event's, all naming one commit.
func referenced(run raw.Run, repository, defaultBranch string) named {
	target := run.Event == "pull_request_target"
	var found named
	for i := range run.ReferencedWorkflows {
		entry := run.ReferencedWorkflows[i]
		if !strings.HasPrefix(entry.Path, repository+"/") {
			continue
		}
		pull := 0
		if target {
			if entry.Ref != "refs/heads/"+defaultBranch {
				continue
			}
		} else {
			match := mergeRef.FindStringSubmatch(entry.Ref)
			if match == nil {
				continue
			}
			pull, _ = strconv.Atoi(match[1])
		}
		if found.commit != "" && found.commit != entry.SHA {
			found.disagree = fmt.Sprintf("the referenced workflows name %s and %s at %s", found.commit, entry.SHA, entry.Ref)
			return found
		}
		if found.commit == "" {
			e := entry
			found = named{commit: entry.SHA, source: SourceReferenced, pull: pull, evidence: &Evidence{Referenced: &e}}
		}
	}
	return found
}

// checkedOut is source (2): the checkout lines kept of one job of the run, where actions/checkout
// fetched the event's ref and logged the commit it checked out. A pull_request_target's workflow
// revision is the default branch's commit; no merge ref or head checkout stands for it.
func checkedOut(run raw.Run, rec Record) named {
	log, held := rec.CheckoutLogs[run.ID]
	if !held || log.Unavailable != "" {
		return named{}
	}
	target := run.Event == "pull_request_target"
	found := named{source: SourceCheckout, evidence: &Evidence{CheckoutJob: log.JobID, LogDigest: log.Digest, LogLines: slices.Clone(log.Lines)}}
	logged := ""
	for _, line := range log.Lines {
		if match := fetchedRef.FindStringSubmatch(line); match != nil {
			switch {
			case !target && match[3] != "":
				found.commit = match[1]
				found.pull, _ = strconv.Atoi(match[3])
			case target && (match[4] == rec.DefaultBranch || match[5] == rec.DefaultBranch):
				found.commit = match[1]
			}
			continue
		}
		if match := mergedAt.FindStringSubmatch(line); match != nil {
			found.parents = []string{match[3], match[2]}
			continue
		}
		if match := checkedOutSHA.FindStringSubmatch(line); match != nil {
			logged = match[1]
		}
	}
	if found.commit == "" || logged != "" && logged != found.commit {
		return named{}
	}
	return found
}

// ownSources is sources (1) and (2) of one run, which must agree where both name a commit.
func ownSources(run raw.Run, rec Record) named {
	first, second := referenced(run, rec.Repository, rec.DefaultBranch), checkedOut(run, rec)
	switch {
	case first.disagree != "":
		return first
	case first.commit != "" && second.commit != "" && first.commit != second.commit:
		return named{disagree: fmt.Sprintf("the referenced workflows name %s and the checkout lines %s", first.commit, second.commit)}
	case first.commit != "":
		if first.parents == nil && second.commit == first.commit {
			first.parents = second.parents
		}
		return first
	}
	return second
}

// siblings is source (3): the runs of the same event (its name, head_sha and creation second)
// whose own sources name a commit, all of them the same one.
func siblings(run raw.Run, rec Record) named {
	var found named
	var ids []int64
	for _, other := range rec.Runs {
		if other.ID == run.ID || other.Event != run.Event || other.HeadSHA != run.HeadSHA || !other.Created.Truncate(time.Second).Equal(run.Created.Truncate(time.Second)) {
			continue
		}
		own := ownSources(other, rec)
		if own.disagree != "" {
			return named{disagree: fmt.Sprintf("the sibling run %d: %s", other.ID, own.disagree)}
		}
		if own.commit == "" {
			continue
		}
		if found.commit != "" && found.commit != own.commit {
			return named{disagree: fmt.Sprintf("the sibling runs %d and %d name %s and %s", ids[0], other.ID, found.commit, own.commit)}
		}
		if found.commit == "" {
			found = own
			found.source = SourceSibling
		}
		ids = append(ids, other.ID)
	}
	if found.commit != "" {
		evidence := *found.evidence
		evidence.SiblingRuns = ids
		found.evidence = &evidence
	}
	return found
}

// provePull reads a pull_request, pull_request_review or pull_request_target run: its head_sha is
// the pull request head, and its workflow revision comes from sources (1) to (3) in order, then
// from the proof over every possible base (4).
func provePull(p *Provenance, run raw.Run, rec Record) {
	p.PullRequestHead = &Revision{Commit: run.HeadSHA, Source: SourceHeadSHA}
	target := run.Event == "pull_request_target"
	claim := ownSources(run, rec)
	if claim.disagree == "" && claim.commit == "" {
		claim = siblings(run, rec)
	}
	if claim.disagree != "" {
		p.incomplete(ReasonDisagree, claim.disagree)
		return
	}
	if claim.commit == "" {
		proveBound(p, run, rec)
		return
	}
	p.PullRequest = claim.pull
	if target {
		pull, _ := pullOf(run, rec)
		at, known := targetEventTime(run, rec, pull)
		if !known {
			p.incomplete(ReasonTargetTime, fmt.Sprintf("the record holds no event of run %d at or before %s", run.ID, run.Created.Format(time.RFC3339)))
			return
		}
		tips, started := baseTips(rec.Activity, rec.DefaultBranch, at, run.Created)
		if !started || !slices.ContainsFunc(tips, func(t Tip) bool { return t.Commit == claim.commit }) {
			p.incomplete(ReasonNotDefault, fmt.Sprintf("%s is no tip of %s from the event at %s to the run's creation", claim.commit, rec.DefaultBranch, at.Format(time.RFC3339)))
			return
		}
		p.WorkflowRevision = &Revision{Commit: claim.commit, Source: claim.source, Evidence: claim.evidence}
		p.ExecutionTree = &Revision{Commit: claim.commit, Source: claim.source}
		p.Status = Exact
		return
	}
	parents, from := claim.parents, "checkout_merge_line"
	if commit, held := rec.Commits[claim.commit]; held {
		parents, from = commit.Parents, "commit_read"
	} else if rec.Git != nil {
		if read, err := rec.Git.Parents(claim.commit); err == nil {
			parents, from = read, "clone"
		}
	}
	if parents == nil {
		p.incomplete(ReasonUnrecoverable, fmt.Sprintf("no commit read, clone or checkout line gives the parents of the merge commit %s", claim.commit))
		return
	}
	if len(parents) != 2 || parents[1] != run.HeadSHA {
		p.incomplete(ReasonSecondParent, fmt.Sprintf("the merge commit %s has the parents %s, whose second is not the head %s", claim.commit, strings.Join(parents, ", "), run.HeadSHA))
		return
	}
	evidence := *claim.evidence
	evidence.Parents, evidence.ParentsFrom = parents, from
	p.WorkflowRevision = &Revision{Commit: claim.commit, Source: claim.source, Evidence: &evidence}
	p.ExecutionTree = &Revision{Commit: claim.commit, Source: claim.source}
	p.EventBase = &Revision{Commit: parents[0], Source: SourceMerge, Evidence: &Evidence{Parents: parents, ParentsFrom: from}}
	p.Status = Exact
}

// proveBound is source (4): with no commit named, the selection is proven over every base GitHub
// could have merged the head onto, or for pull_request_target every default-branch tip in force
// from the event, and names no commit.
func proveBound(p *Provenance, run raw.Run, rec Record) {
	req := BoundRequest{Repository: rec.Repository, Run: run, Workflow: run.Path, Head: run.HeadSHA, Closes: run.Created,
		Activity: rec.Activity, Git: rec.Git}
	if rec.Evaluate != nil {
		req.Evaluate = func(files Files, set InputSet) Selection { return rec.Evaluate(run, files, set) }
	}
	pull, found := pullOf(run, rec)
	p.PullRequest = pull
	if run.Event == "pull_request_target" {
		at, known := targetEventTime(run, rec, pull)
		if !known {
			p.incomplete(ReasonTargetTime, fmt.Sprintf("the record holds no event of run %d at or before %s", run.ID, run.Created.Format(time.RFC3339)))
			return
		}
		req.Kind, req.Branch, req.Opens, req.OpensBy = BoundDefaultBranch, rec.DefaultBranch, at, OpensAtEvent
	} else {
		branch, known := baseBranchAt(run, rec, pull, found)
		if !known {
			p.incomplete(ReasonBaseUnknown, fmt.Sprintf("the run keeps no pull request, and the base of pull request %d at %s is not known", pull, run.Created.Format(time.RFC3339)))
			return
		}
		req.Kind, req.Branch = BoundMergeRef, branch
		if push := headPush(run, rec.Activity); push != nil {
			req.Opens, req.OpensBy, req.OpenedBy = push.At, OpensAtHeadPush, push
		} else {
			req.OpensBy = OpensAtForkPoint
		}
	}
	proof := ProveBound(req)
	p.Proof = &proof
	p.Status = proof.Status
	if proof.Status == Incomplete {
		p.Reason, p.Detail = proof.Reason, proof.Detail
	}
}

// pullOf is the pull request a run is of: the one it keeps, else the one pull request whose head
// branch it ran on, open at its creation.
func pullOf(run raw.Run, rec Record) (int, bool) {
	if len(run.PullRequestRefs) > 0 {
		return run.PullRequestRefs[0].Number, true
	}
	var matched []int
	for number, pull := range rec.Pulls {
		if pull.HeadRef == run.HeadBranch && !pull.Created.After(run.Created) &&
			(pull.Closed.IsZero() || !pull.Closed.Before(run.Created.Add(-targetEventWindow))) {
			matched = append(matched, number)
		}
	}
	if len(matched) != 1 {
		return 0, false
	}
	return matched[0], true
}

// baseBranchAt is a merge-ref run's base branch at its event: the one its pull_requests keep,
// else the pull request's current base where no base change follows the run's creation.
func baseBranchAt(run raw.Run, rec Record, pull int, found bool) (string, bool) {
	for _, pr := range run.PullRequestRefs {
		if pr.Base.Ref != "" {
			return pr.Base.Ref, true
		}
	}
	if !found {
		return "", false
	}
	current, held := rec.Pulls[pull]
	timeline, read := rec.Timelines[pull]
	if !held || !read || current.BaseRef == "" {
		return "", false
	}
	for _, event := range timeline {
		if (event.Kind == raw.EventBaseChanged || event.Kind == raw.EventAutomaticBaseChange) && event.At.After(run.Created) {
			return "", false
		}
	}
	return current.BaseRef, true
}

// headPush is the head branch's activity entry that pushed the run's head_sha, the latest at or
// before the run's creation.
func headPush(run raw.Run, activity []raw.Activity) *raw.Activity {
	var found *raw.Activity
	for i := range activity {
		a := &activity[i]
		if a.Ref != "refs/heads/"+run.HeadBranch || a.After != run.HeadSHA || a.At.After(run.Created) {
			continue
		}
		if found == nil || a.At.After(found.At) {
			found = a
		}
	}
	return found
}

// targetEventTime is the time of the event that made a pull_request_target run, from its
// captured evidence: a time the record states for the run, else the latest event of its pull
// request the record holds at or before the run's creation and within targetEventWindow of it (the
// pull request's opening, a label, a draft change, a review, a force push, or a push of its head).
// The head push is evidence only where it is the event; it is never the bound's lower end.
func targetEventTime(run raw.Run, rec Record, pull int) (time.Time, bool) {
	if at, held := rec.EventTimes[run.ID]; held {
		return at, true
	}
	var best time.Time
	found := false
	consider := func(at time.Time) {
		if at.IsZero() || at.After(run.Created) || run.Created.Sub(at) > targetEventWindow {
			return
		}
		if !found || at.After(best) {
			best, found = at, true
		}
	}
	if pull != 0 {
		if p, held := rec.Pulls[pull]; held {
			consider(p.Created)
		}
		for _, event := range rec.Timelines[pull] {
			switch event.Kind {
			case raw.EventLabeled, raw.EventUnlabeled, raw.EventReadyForReview, raw.EventConvertToDraft, raw.EventForcePushed, raw.EventReviewed:
				consider(event.At)
			}
		}
	}
	if push := headPush(run, rec.Activity); push != nil {
		consider(push.At)
	}
	return best, found
}

// PushEntry is the activity record's entry for a push run: on its head branch, with its head_sha
// as `after`. The check suite's `before` is no source: GitHub writes all zeros there for every push
// to the base branch.
func PushEntry(run raw.Run, activity []raw.Activity) (*raw.Activity, error) {
	found := headPush(run, activity)
	if found == nil {
		return nil, fmt.Errorf("the activity record holds no entry of %s whose after is %s", run.HeadBranch, run.HeadSHA)
	}
	return found, nil
}

// PushPaths is a push run's changed paths, git diff --name-only before..after of its activity
// entry, measured whole however many commits it pushed. A push that created its branch, and one
// the record lacks, has no such paths, and its paths decision is incomplete, never a fault.
func PushPaths(run raw.Run, activity []raw.Activity, git Repository) ([]string, bool, string) {
	entry, err := PushEntry(run, activity)
	if err != nil {
		return nil, false, err.Error()
	}
	if zeroCommit(entry.Before) {
		return nil, false, fmt.Sprintf("branch_creation: the push of %s created %s, so it has no before to measure from", entry.After, run.HeadBranch)
	}
	if git == nil {
		return nil, false, "no clone answers git diff for the push"
	}
	paths, err := git.ChangedPaths(entry.Before, entry.After)
	if err != nil {
		return nil, false, err.Error()
	}
	return paths, true, ""
}

func zeroCommit(sha string) bool { return sha != "" && strings.Trim(sha, "0") == "" }
