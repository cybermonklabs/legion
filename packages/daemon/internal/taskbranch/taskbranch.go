// Package taskbranch chooses the branch that the brief of a task of Dispatch's task workflow
// assigns. The branch comes from the task's id, so it does not depend on the order in which the
// tasks of a plan start, and a task keeps the branch that its earlier launches, its imported
// placement or its pull request already hold.
package taskbranch

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

// Launch is what the daemon recorded of one launch of a task of the issue. Branch is nil until a
// brief names one and empty where the brief named the head branch of a pull request or is still to
// come although the launch has its process. A launch that
// takes over the process of a lost session has the branch of the launch before it from the start.
// RanBefore says that the launch ran before the daemon named branches, so its agent chose its branch.
type Launch struct {
	TaskKey   string
	Attempt   string
	Branch    *string
	RanBefore bool
}

// Choice is the branch a task's brief assigns: Branch, or the head branch of Pull. Earlier says
// that a launch of the task ran before the daemon named branches, so its work can be on a branch
// that its agent chose. Outside says that another issue's team runs the task, in its own working
// copy. After is the issue's earlier merge that a next change starts from, or nil.
type Choice struct {
	Branch  string
	Pull    *report.ResultPullRequest
	Earlier bool
	Outside bool
	After   *Merge
}

// Merge is a merged pull request of the issue: its repository and number, the branch it went into
// and its final head.
type Merge struct {
	Repository string
	Number     int
	Base, Head string
}

// EarlierMerge is the merge of the newest pull request that an attempt of an earlier plan of the
// issue reported and that merged with a known head. Where that pull request names no base, the
// base is the one defaultBranch answers. It is nil where no such merge or no base is known.
func EarlierMerge(snapshot dispatch.WorkflowSnapshot, defaultBranch func() (string, error)) (*Merge, error) {
	if snapshot.Plan == nil {
		return nil, nil
	}
	for _, attempt := range slices.Backward(snapshot.Attempts) {
		if attempt.PlanID == snapshot.Plan.ID || attempt.Report == nil || attempt.Report.PullRequest == nil {
			continue
		}
		reported := attempt.Report.PullRequest
		for _, pull := range snapshot.PullRequests {
			if pull.Number != reported.Number || !strings.EqualFold(pull.Repository, reported.Repository) ||
				pull.State != "merged" || !commitid.Valid(pull.Head) {
				continue
			}
			base := pull.Base
			if base == "" {
				var err error
				if base, err = defaultBranch(); err != nil || base == "" {
					return nil, err
				}
			}
			return &Merge{Repository: pull.Repository, Number: pull.Number, Base: base, Head: pull.Head}, nil
		}
	}
	return nil, nil
}

// Of is the branch the id of a task of issue gives in the plan of generation: legion/<KEY>.<slug>,
// with the generation after the slug from generation 2 on, so a later change of the issue does
// not reuse the branch of an earlier one.
func Of(issue, id string, generation int64) string {
	return claim.TaskBranchOfGive(issue, plan.TaskSlug(id), int(generation))
}

// ProducesWork reports whether a task pushes work that a pull request delivers.
func ProducesWork(task dispatch.WorkflowTask) bool {
	return report.IsProducerTask(task.Role, task.Type, task.Attests)
}

// Choose names the branch of attempt from the launches recorded for the tasks of its issue, in
// this order: the branch its confirmed placement names (a task imported from the daemon's step
// engine, whose branch that engine gave), the head branch of the pull request its placement
// assigns, the branch an earlier launch of the task was placed on by that import, the head branch
// of the open pull request an earlier attempt of the task reported, the first branch recorded for
// a launch of the task in this plan, and last the branch its id gives. The id decides the last
// one, so two tasks get the same branches in either start order. Where another task of the issue
// recorded that branch or was imported on it, as after a rename gave a new task the old task's id,
// the branch comes from the task's key instead.
func Choose(snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt, placement report.Placement, launches []Launch) Choice {
	issue := snapshot.Issue
	outside := attempt.TeamIssue != "" && attempt.TeamIssue != issue
	if issueBranch(issue, placement.PlaceKey) {
		return Choice{Branch: placement.PlaceKey, Outside: outside}
	}
	if placement.PullRequest != 0 {
		return Choice{Pull: &report.ResultPullRequest{Repository: placement.Repository, Number: placement.PullRequest}, Outside: outside}
	}
	ours := map[string]bool{attempt.ID: true}
	task := []dispatch.WorkflowAttempt{attempt}
	for _, other := range snapshot.Attempts {
		if other.ID != attempt.ID && other.TaskKey == attempt.TaskKey && other.PlanID == attempt.PlanID {
			task = append(task, other)
			ours[other.ID] = true
		}
	}
	for _, other := range task {
		for _, prior := range other.Launches {
			if prior.Placement != nil && issueBranch(issue, prior.Placement.PlaceKey) {
				return Choice{Branch: prior.Placement.PlaceKey, Outside: outside}
			}
		}
	}
	for i := len(task) - 1; i >= 1; i-- {
		if r := task[i].Report; r != nil && r.PullRequest != nil && openPull(snapshot, *r.PullRequest) {
			return Choice{Pull: &report.ResultPullRequest{Repository: r.PullRequest.Repository, Number: r.PullRequest.Number}, Outside: outside}
		}
	}
	c := Choice{Outside: outside}
	taken := map[string]bool{}
	for _, l := range launches {
		switch {
		case l.TaskKey != attempt.TaskKey:
			if l.Branch != nil && *l.Branch != "" {
				taken[*l.Branch] = true
			}
		case ours[l.Attempt]:
			c.Earlier = c.Earlier || l.RanBefore
		}
	}
	for _, other := range snapshot.Attempts {
		for _, prior := range other.Launches {
			if other.TaskKey != attempt.TaskKey && prior.Placement != nil && issueBranch(issue, prior.Placement.PlaceKey) {
				taken[prior.Placement.PlaceKey] = true
			}
		}
	}
	for _, l := range launches {
		if l.TaskKey == attempt.TaskKey && ours[l.Attempt] && l.Branch != nil && *l.Branch != "" {
			c.Branch = *l.Branch
			return c
		}
	}
	var generation int64
	if snapshot.Plan != nil {
		generation = snapshot.Plan.Generation
	}
	c.Branch = Of(issue, cmp.Or(attempt.Definition.ID, attempt.Task), generation)
	if taken[c.Branch] {
		c.Branch = Of(issue, attempt.TaskKey, generation)
	}
	return c
}

func openPull(snapshot dispatch.WorkflowSnapshot, pull report.ResultPullRequest) bool {
	if pull.MergeCommit != "" {
		return false
	}
	for _, known := range snapshot.PullRequests {
		if known.Number == pull.Number && strings.EqualFold(known.Repository, pull.Repository) {
			return known.State == "open"
		}
	}
	return true
}

func issueBranch(issue, name string) bool {
	key, ok := claim.BranchIssue(name)
	return ok && key == issue
}

// OwnCopy reports whether the brief sends the agent to the branch's own working copy: a branch the
// daemon names, for a task of the issue placed in the issue's working copy. A task that ran before
// the daemon named branches stays in the working copy its agent used, which can hold its pushed
// work.
func (c Choice) OwnCopy(placement report.Placement) bool {
	return c.Pull == nil && !c.Earlier && !c.Outside && (placement.Workspace == "" || placement.Workspace == "issue")
}

// Brief is the text that tells the agent its branch. Where the placement names no revision, the
// branch of a next change starts from the earlier merge (After).
func (c Choice) Brief(placement report.Placement) string {
	if c.Pull != nil {
		return "Your task's branch is the head branch of " + c.Pull.Repository + "#" + strconv.Itoa(c.Pull.Number) + "."
	}
	text := "Your task's branch is `" + c.Branch + "`."
	if c.OwnCopy(placement) {
		command := shellprefix.LegionProgram + " working-copy --branch " + shellprefix.Word(c.Branch)
		var merge string
		switch m := c.After; {
		case placement.Revision != "":
			command += " --from " + placement.Revision
		case m != nil:
			text += " This change starts from the merge of " + m.Repository + "#" + strconv.Itoa(m.Number) + " into `" + m.Base + "`, whose final head is " + m.Head + "."
			command += " --base " + shellprefix.Word(m.Base) + " --merged-head " + m.Head
			merge = " If it says that branch " + m.Base + " on origin holds commits that " + c.Branch + " does not hold, merge origin's `" + m.Base + "` into the branch before your first edit."
		}
		text += " Before your first edit, run `" + command + "` and work in the directory that it prints." + merge
	}
	if c.Earlier {
		text += " If your working copy already holds commits of this task that you pushed to another branch, stay on that branch instead."
	}
	return text
}
