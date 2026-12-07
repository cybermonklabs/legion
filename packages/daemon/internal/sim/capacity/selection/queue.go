package selection

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// ReasonAggregateCapture names a selection that needs a merge group's tree and generator capture
// built from several entries: no preparation of either is decided, so the selection is incomplete
// rather than read from a stand-in tree or another capture.
const ReasonAggregateCapture = "aggregate_group_capture_unresolved"

// ReasonMergeConflict names a queue-created event's own tree, or a copy's reversed base, that git
// does not build cleanly.
const ReasonMergeConflict = "merge_conflict"

// ReasonBaseAtReady names a queue-created event whose base commit at the source's ready second the
// activity record does not hold.
const ReasonBaseAtReady = "base_at_ready_unknown"

// TipAt is the commit branch's tip was at a moment: the `after` of the last activity entry at or
// before that second that moved it, and false where none did or a deletion left it absent.
func TipAt(activity []raw.Activity, branch string, at time.Time) (string, bool) {
	tips, started := baseTips(activity, branch, at, at)
	if !started || len(tips) == 0 {
		return "", false
	}
	tip := tips[len(tips)-1].Commit
	return tip, tip != ""
}

// BaseAtStep is what a changes job's edited-migrations-base.sh answers in a simulated run: the
// merge base of the head with the base branch as its base step fetches it, at that step's own
// simulated time, so a base branch that moved after the group was made is read where it stood
// when the step ran.
func BaseAtStep(git Repository, head string, tipAt func(time.Time) (string, bool), at time.Time) func() (string, error) {
	return func() (string, error) {
		tip, held := tipAt(at)
		if !held {
			return "", fmt.Errorf("the base branch has no tip at %s", at.Format(time.RFC3339Nano))
		}
		base, held, err := git.MergeBase(head, tip)
		if err != nil {
			return "", err
		}
		if !held {
			return "", fmt.Errorf("%s and %s have no merge base", head, tip)
		}
		return base, nil
	}
}

// RecordedGroup is one recorded merge group of a source: its queue branch and its runs.
type RecordedGroup struct {
	Branch string
	Runs   []raw.Run
}

// RecordedGroups is each recorded merge group of a pull request in the order GitHub made them: the
// merge_group runs whose queue branch names it (gh-readonly-queue/<base>/pr-<n>-…), one group per
// branch.
func RecordedGroups(runs []raw.Run, pull int) []RecordedGroup {
	byBranch := map[string]int{}
	var groups []RecordedGroup
	for _, run := range runs {
		if run.Event != "merge_group" || run.Group == nil || run.Group.PullRequest != pull {
			continue
		}
		at, held := byBranch[run.HeadBranch]
		if !held {
			at = len(groups)
			byBranch[run.HeadBranch] = at
			groups = append(groups, RecordedGroup{Branch: run.HeadBranch})
		}
		groups[at].Runs = append(groups[at].Runs, run)
	}
	first := func(g RecordedGroup) time.Time {
		earliest := g.Runs[0].Created
		for _, run := range g.Runs[1:] {
			if run.Created.Before(earliest) {
				earliest = run.Created
			}
		}
		return earliest
	}
	for i := range groups {
		slices.SortFunc(groups[i].Runs, compareRuns)
	}
	slices.SortStableFunc(groups, func(a, b RecordedGroup) int { return first(a).Compare(first(b)) })
	return groups
}

func compareRuns(a, b raw.Run) int {
	if c := a.Created.Compare(b.Created); c != 0 {
		return c
	}
	return cmp.Compare(a.ID, b.ID)
}

// GroupCounterpart is the recorded merge group a copy's ordinal-th simulated group takes: its
// source's ordinal-th recorded group, as re-entry is matched by ordinal; false where the source
// had fewer.
func GroupCounterpart(runs []raw.Run, pull, ordinal int) (RecordedGroup, bool) {
	groups := RecordedGroups(runs, pull)
	if ordinal < 1 || ordinal > len(groups) {
		return RecordedGroup{}, false
	}
	return groups[ordinal-1], true
}

// MergeCounterpart is the recorded push runs a simulated merge takes: those of the source's merge
// commit on the base branch.
func MergeCounterpart(runs []raw.Run, branch, mergeCommit string) []raw.Run {
	var out []raw.Run
	for _, run := range runs {
		if run.Event == "push" && run.HeadBranch == branch && run.HeadSHA == mergeCommit {
			out = append(out, run)
		}
	}
	slices.SortFunc(out, compareRuns)
	return out
}

// DeleteCounterpart is the recorded delete runs a simulated group's branch deletion takes: those
// titled with the source group's queue branch (merge-group-removed.yaml titles each run with the
// deleted ref).
func DeleteCounterpart(runs []raw.Run, queueBranch string) []raw.Run {
	var out []raw.Run
	for _, run := range runs {
		if run.Event == "delete" && run.DisplayTitle == queueBranch {
			out = append(out, run)
		}
	}
	slices.SortFunc(out, compareRuns)
	return out
}

// chainWindow bounds how soon after its parent's last update a workflow_run child is made for the
// record to join the two: GitHub makes the child as the parent completes.
const chainWindow = 10 * time.Minute

// ChainCounterpart is the recorded workflow_run children a chain after a replayed parent takes:
// the workflow_run runs of the parent's head commit and branch made as the parent completed.
func ChainCounterpart(runs []raw.Run, parent raw.Run) []raw.Run {
	var out []raw.Run
	for _, run := range runs {
		if run.Event != "workflow_run" || run.HeadSHA != parent.HeadSHA || run.HeadBranch != parent.HeadBranch {
			continue
		}
		if run.Created.Before(parent.Updated.Add(-time.Minute)) || run.Created.After(parent.Updated.Add(chainWindow)) {
			continue
		}
		out = append(out, run)
	}
	slices.SortFunc(out, compareRuns)
	return out
}

// Counterpart is one recorded run a queue-created event takes, checked against its own proven
// workflow revision: a run whose file at that revision would not start on the event is no run, so
// a trigger removed from the historical workflows removes its runs; an unproven revision is
// incomplete.
type Counterpart struct {
	Run        int64           `json:"run"`
	Workflow   string          `json:"workflow"`
	Provenance Provenance      `json:"provenance"`
	Trigger    TriggerDecision `json:"trigger"`
	Status     string          `json:"status"`
	Reason     string          `json:"reason,omitempty"`
}

// TakeCounterparts checks each counterpart run against the workflow at its proven revision for the
// simulated event.
func TakeCounterparts(runs []raw.Run, event Event, rec Record, files Files) []Counterpart {
	out := make([]Counterpart, 0, len(runs))
	for _, run := range runs {
		c := Counterpart{Run: run.ID, Workflow: run.Path, Provenance: Prove(run, rec)}
		switch {
		case c.Provenance.Status != Exact:
			c.Status, c.Reason = StatusIncomplete, c.Provenance.Reason
			if c.Reason == "" {
				c.Reason = "the counterpart's workflow revision is " + c.Provenance.Status + ", which names no commit"
			}
		default:
			w, err := readWorkflow(files, rec.Repository, run.Path, c.Provenance.WorkflowRevision.Commit)
			if err != nil {
				c.Status, c.Reason = StatusIncomplete, ReasonUnreadable+": "+err.Error()
				break
			}
			c.Trigger = w.Starts(event.trigger())
			switch {
			case c.Trigger.Incomplete != "":
				c.Status, c.Reason = StatusIncomplete, c.Trigger.Incomplete
			case c.Trigger.Starts:
				c.Status = StatusRun
			default:
				c.Status, c.Reason = StatusNoRun, c.Trigger.Reason
			}
		}
		out = append(out, c)
	}
	return out
}

// OwnTree is the tree a queue-created event with no recorded counterpart tests: the source head
// merged onto the base-branch commit in force at its ready second, committed locally, with the
// event base that commit. Its generator need is an `event` run at that tree.
type OwnTree struct {
	Base   string `json:"base"`
	Head   string `json:"head"`
	Tree   string `json:"tree"`
	Commit string `json:"commit"`
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

// Need is the generator run the own tree's selection reads.
func (t OwnTree) Need(repository string) Need {
	base := t.Base
	return Need{Kind: NeedNoCounterpart, Repository: repository, Tree: t.Commit, Base: &base}
}

// BuildOwnTree builds a queue-created event's own tree in the clone (git merge-tree --write-tree,
// then git commit-tree). heads is the group's entries, the event's own last: a group of several
// entries needs an aggregate tree and capture whose preparation is not decided, and is incomplete.
func BuildOwnTree(git Repository, activity []raw.Activity, branch string, heads []string, ready time.Time) OwnTree {
	if len(heads) != 1 {
		return OwnTree{Status: StatusIncomplete, Reason: fmt.Sprintf("%s: a group of %d entries", ReasonAggregateCapture, len(heads))}
	}
	out := OwnTree{Head: heads[0]}
	base, held := TipAt(activity, branch, ready)
	if !held {
		out.Status, out.Reason = StatusIncomplete, fmt.Sprintf("%s: the record holds no tip of %s at %s", ReasonBaseAtReady, branch, ready.Format(time.RFC3339))
		return out
	}
	out.Base = base
	tree, clean, err := git.MergeTree(base, out.Head)
	switch {
	case err != nil:
		out.Status, out.Reason = StatusIncomplete, err.Error()
		return out
	case !clean:
		out.Status, out.Reason = StatusIncomplete, fmt.Sprintf("%s: %s does not merge cleanly onto %s", ReasonMergeConflict, out.Head, base)
		return out
	}
	commit, err := git.CommitTree(tree, []string{base, out.Head}, fmt.Sprintf("Merge %s into %s", out.Head, base), ready)
	if err != nil {
		out.Status, out.Reason = StatusIncomplete, err.Error()
		return out
	}
	out.Tree, out.Commit, out.Status = tree, commit, StatusRun
	return out
}

// resolutionFile is a file the generator computes the base tree's filters for wherever it is
// changed (ci-filters-generate.sh's own rule): a tsconfig, a package.json or a bunfig.toml.
var resolutionFile = regexp.MustCompile(`(^|/)(tsconfig[^/]*\.json|package\.json|bunfig\.toml)$`)

// CopyReadsEvent says whether a candidate copy reads an `event` generator run, and the paths that
// make it: those of its source's change the final head's computed inputs list holds, and every
// resolution file it changes. A copy whose change touches none reads the final head's `self` run,
// since a run of its own would write the same filters.
func CopyReadsEvent(sourcePaths, computedInputs []string) (bool, []string) {
	inputs := map[string]bool{}
	for _, path := range computedInputs {
		inputs[path] = true
	}
	var touched []string
	for _, path := range sourcePaths {
		if inputs[path] || resolutionFile.MatchString(path) {
			touched = append(touched, path)
		}
	}
	slices.Sort(touched)
	return len(touched) > 0, slices.Compact(touched)
}

// CopyNeed is the generator run a candidate copy reads: the final head's self run, or the event
// run against the final head with the source's change reversed (git diff <merge base>..<source
// head> applied in reverse and committed locally). A reverse that does not apply is incomplete.
func CopyNeed(git Repository, repository, finalHead, mergeBase, sourceHead string, sourcePaths, computedInputs []string, at time.Time) (Need, string) {
	self := finalHead
	if event, _ := CopyReadsEvent(sourcePaths, computedInputs); !event {
		return Need{Kind: NeedFinalHead, Repository: repository, Tree: finalHead, Base: &self}, ""
	}
	reversed, applied, err := git.ReverseApply(finalHead, mergeBase, sourceHead, fmt.Sprintf("Reverse %s..%s", mergeBase, sourceHead), at)
	switch {
	case err != nil:
		return Need{}, err.Error()
	case !applied:
		return Need{}, fmt.Sprintf("%s: the change %s..%s does not reverse onto %s", ReasonMergeConflict, mergeBase, sourceHead, finalHead)
	}
	return Need{Kind: NeedCopy, Repository: repository, Tree: finalHead, Base: &reversed}, ""
}
