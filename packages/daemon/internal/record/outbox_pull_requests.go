package record

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

func repoOrIssues(repo, issueRepo string) string {
	if repo == "" {
		return issueRepo
	}
	return repo
}

type MergeQueueRead struct {
	Repo   string `json:"repo,omitempty"`
	Number int    `json:"number"`
	Head   string `json:"head"`
}

func (MergeQueueRead) OutboxKind() OutboxKind { return OutboxKindMergeQueueRead }

func (p MergeQueueRead) RepoOf(issueRepo string) string { return repoOrIssues(p.Repo, issueRepo) }

type MergeQueueRemoval struct {
	Repo   string `json:"repo,omitempty"`
	Number int    `json:"number"`
	Head   string `json:"head"`
	Unread bool   `json:"unread,omitempty"`
}

func (MergeQueueRemoval) OutboxKind() OutboxKind { return OutboxKindMergeQueueRemoval }

func (p MergeQueueRemoval) RepoOf(issueRepo string) string { return repoOrIssues(p.Repo, issueRepo) }

func (p MergeQueueRemoval) Message(issue, repo string) string {
	unread := ""
	if p.Unread {
		unread = " The daemon could not read the pull request from GitHub. So it does not know if GitHub merged it."
	}
	return fmt.Sprintf("%s: pull request %s#%d left the merge queue at head %s.%s"+
		" This message does not give the reason for the removal."+
		" Read the pull request and its removals on GitHub."+
		" Then act on what you read.",
		issue, repo, p.Number, p.Head, unread)
}

type ConflictConfirm struct {
	Repo        string    `json:"repo,omitempty"`
	Number      int       `json:"number"`
	Head        string    `json:"head"`
	FirstReadAt time.Time `json:"firstReadAt"`
}

func (ConflictConfirm) OutboxKind() OutboxKind { return OutboxKindConflictConfirm }

func (p ConflictConfirm) RepoOf(issueRepo string) string { return repoOrIssues(p.Repo, issueRepo) }

type MergeForwardStep string

const (
	MergeForwardAsk       MergeForwardStep = "ask"
	MergeForwardHold      MergeForwardStep = "hold"
	MergeForwardLanded    MergeForwardStep = "landed"
	MergeForwardReview    MergeForwardStep = "review"
	MergeForwardWithdrawn MergeForwardStep = "withdrawn"
)

func MergeForwardReaches(step MergeForwardStep, role claim.Role) bool {
	if (step == MergeForwardAsk || step == MergeForwardHold || step == MergeForwardLanded || step == MergeForwardWithdrawn) && claim.IsPlanRoleName(role) {
		return true
	}
	return slices.Contains(mergeForwardRoles[step], role)
}

func MergeForwardWorker(step MergeForwardStep, issue Issue, runs []Run, task string, at phase.Phase) (claim.Role, bool) {
	worker := issue.RunWorkerAt(runs, task, at)
	return worker, MergeForwardReaches(step, worker)
}

func OpenMergeForward(pr PullRequest) (MergeForward, bool) {
	asked := pr.MergeForward
	if pr.State != PullRequestOpen || asked == nil || asked.Head != pr.HeadSHA || asked.Landed != "" {
		return MergeForward{}, false
	}
	return *asked, true
}

func MergeForwardOwedAt(asked MergeForward, issue Issue, runs []Run, task string, at phase.Phase) bool {
	switch {
	case asked.Withdrawn:
		return false
	case asked.Asked() == claim.RoleMerger:
		return at == phase.Merging
	case asked.Own:
		return at == asked.Phase && issue.RunWorkerAt(runs, task, at) == asked.Asked()
	}
	return true
}

func OwedMergeForward(pr PullRequest, issue Issue, runs []Run, at phase.Phase) (MergeForward, bool) {
	asked, open := OpenMergeForward(pr)
	return asked, open && MergeForwardOwedAt(asked, issue, runs, pr.Task, at)
}

// the hold of each worker a move, a retry, a launch's ready or admission's owed-entry send
// starts (workflow's heldWorker, holdStartedWorker);
func MergeForwardHolds(pr *PullRequest, issue Issue, runs []Run, at phase.Phase, role claim.Role) bool {
	if pr == nil {
		return false
	}
	asked, owed := OwedMergeForward(*pr, issue, runs, at)
	if !owed {
		return false
	}
	worker, reaches := MergeForwardWorker(MergeForwardHold, issue, runs, pr.Task, at)
	return reaches && worker == role && role != asked.Asked()
}

func ConflictNotice(pr *PullRequest) string {
	return fmt.Sprintf("Pull request https://github.com/%s/pull/%d at %s conflicts with %s. No merge forward request is open.",
		pr.Repo, pr.Number, pr.HeadSHA, pr.Base)
}

type MergeForwardMessage struct {
	Role        claim.Role       `json:"role"`
	Step        MergeForwardStep `json:"step"`
	Head        string           `json:"head"`
	Landed      string           `json:"landed,omitempty"`
	Base        string           `json:"base"`
	Phase       phase.Phase      `json:"phase"`
	Repo        string           `json:"repo,omitempty"`
	PullRequest int              `json:"pullRequest"`
	Why         ConflictWhy      `json:"why,omitempty"`
	Checks      []string         `json:"checks,omitempty"`
	SentLaunch  uint64           `json:"sentLaunch,omitempty"`
	Claim       claim.Token      `json:"claim,omitempty"`
}

func (MergeForwardMessage) OutboxKind() OutboxKind { return OutboxKindMergeForward }

func (p MergeForwardMessage) RepoOf(issueRepo string) string { return repoOrIssues(p.Repo, issueRepo) }

func mergeForwardReason(why ConflictWhy, base string, checks []string) string {
	switch why {
	case ConflictMergeNext:
		return "The next step of the issue is the merge, and GitHub cannot merge a head that conflicts with its base."
	case ConflictRulesUnread:
		return fmt.Sprintf("The daemon could not read the rules of %s, so it cannot tell if every check that %s requires passed on this head.", base, base)
	case ConflictRequiresCurrent:
		return fmt.Sprintf("A ruleset of %s requires a pull request to be current with %s before it merges.", base, base)
	case ConflictCheckNotGreen:
		switch len(checks) {
		case 0:
			return fmt.Sprintf("This head conflicts with its base branch %s, and a check that %s requires has no pass on this head.", base, base)
		case 1:
			return fmt.Sprintf("This head conflicts with its base branch %s, and this check that %s requires has no pass on this head: %s.", base, base, strconv.Quote(checks[0]))
		}
		quoted := make([]string, len(checks))
		for i, name := range checks {
			quoted[i] = strconv.Quote(name)
		}
		return fmt.Sprintf("This head conflicts with its base branch %s, and each of these checks that %s requires has no pass on this head: %s.", base, base, strings.Join(quoted, ", "))
	}
	return ""
}

func (p MergeForwardMessage) MessageOf(issue string, pr PullRequest, reviews bool) string {
	pull := fmt.Sprintf("pull request %s#%d", pr.Repo, p.PullRequest)
	if pr.Linked && pr.Task == "" {
		switch p.Step {
		case MergeForwardAsk:
			own := ""
			if pr.MergeForward != nil && pr.MergeForward.Own && pr.MergeForward.Phase == p.Phase {
				own = fmt.Sprintf(" Your own assignment in %s stands, and so does its completion.", p.Phase)
			}
			return fmt.Sprintf("%s: %s at head %s conflicts with its base branch %s, and a second read of GitHub confirmed it."+
				" The issue stays in %s. %s"+
				" If you can update this linked branch, use a checkout of %s on branch %q at head %s."+
				" Coordinate with the checkout's owner and preserve its local edits."+
				" Merge %s from that repository into %q and push only %q to %s under its repository rules."+
				" If there is no matching checkout, tell the architect which repository and branch need the update."+
				" Write no handoff and make no completion for this forward merge.%s",
				issue, pull, p.Head, p.Base, p.Phase, mergeForwardReason(p.Why, p.Base, p.Checks),
				pr.Repo, pr.Branch, p.Head, p.Base, pr.Branch, pr.Branch, pr.Repo, own)
		case MergeForwardHold:
			return fmt.Sprintf("%s: %s at head %s conflicts with %s. %s The update is on branch %q in %s."+
				" The issue stays in %s. Wait for the daemon to report the new head before completing on this pull request.",
				issue, pull, p.Head, p.Base, mergeForwardReason(p.Why, p.Base, p.Checks), pr.Branch, pr.Repo, p.Phase)
		case MergeForwardLanded:
			return fmt.Sprintf("%s: %s on branch %q was updated from %s to %s. The issue stays in %s."+
				" Review the update on the linked pull request or in a matching checkout.",
				issue, pull, pr.Branch, p.Head, p.Landed, p.Phase)
		}
	}
	switch p.Step {
	case MergeForwardAsk:
		own := ""
		switch {
		case pr.MergeForward != nil && pr.MergeForward.Own && pr.MergeForward.Phase == p.Phase:
			own = fmt.Sprintf(" Your own assignment in %s stands, and so does its completion.", p.Phase)
		case p.Role == claim.RoleMerger:
			own = " The merge and its conflict are yours to resolve, as your role says." +
				" Your merge restarts no phase." + MergedHeadApproval("the new head your merge leaves") +
				" The repository's required checks and reviews still apply."
		}
		return fmt.Sprintf("%s: %s at head %s conflicts with its base branch %s, and a second read of GitHub confirmed it."+
			" The issue stays in %s. %s"+
			" Merge %s forward in the shared issue workspace, $LEGION_WORKSPACE."+
			" Coordinate workspace writes with the active phase worker through its role topic before changing the working copy."+
			" Preserve that worker's tracked and untracked local edits and evidence before the merge or a relaunch."+
			" Do not remove or restore another role's files."+
			" Merge as your role's text says for a forward merge, and push the issue branch."+
			" Write no handoff and make no completion for this forward merge.%s",
			issue, pull, p.Head, p.Base, p.Phase, mergeForwardReason(p.Why, p.Base, p.Checks), p.Base, own)
	case MergeForwardHold:
		where := fmt.Sprintf(" The agent of the task's implementation step is asked to merge %s forward in the issue workspace, $LEGION_WORKSPACE, which you share with it.", p.Base)
		stop, merger, keep := " Stop writing the workspace now.", "", " Keep your session and the jobs of your turn."
		switch {
		case p.Role == claim.RoleMerger:
			merger = " Do not merge the pull request, and do not put it in the merge queue."
		case reviews:
			where = fmt.Sprintf(" The agent of the task's implementation step is asked to merge %s forward in the shared issue workspace."+
				" The daemon starts your process again at the new head, on this session, before it tells you that head.", p.Base)
			stop = " Stop your review and workspace writes now, including your jobs' writes."
			keep = " Preserve your tracked and untracked local edits and evidence before the merge or relaunch." +
				" Tell the agent of the task's implementation step which paths you changed and where you saved them through its role topic." +
				" Your session is kept, but it does not preserve uncommitted files." +
				" The relaunch at the new head ends this process and the jobs of your turn."
		}
		return fmt.Sprintf("%s: %s at head %s conflicts with its base branch %s. %s%s"+
			" The issue stays in %s.%s%s"+
			" Do not complete your phase at head %s. Complete it at the new head that the daemon names.%s"+
			" The daemon tells you the new head when it lands."+
			" A result you recorded at head %s stays a result of head %s.",
			issue, pull, p.Head, p.Base, mergeForwardReason(p.Why, p.Base, p.Checks), where, p.Phase, stop, merger, p.Head, keep, p.Head, p.Head)
	case MergeForwardLanded:
		merge := ""
		if p.Role == claim.RoleMerger && p.Phase == phase.Merging {
			merge = MergedHeadApproval("head "+p.Landed) + " The repository's required checks and reviews still apply."
		}
		return fmt.Sprintf("%s: the merge of %s forward landed on %s. The old head is %s, and the new head is %s."+
			" The issue stays in %s. Read what changed since the old head: %s Then go on with your work at the new head.%s",
			issue, p.Base, pull, p.Head, p.Landed, p.Phase, p.readMerge(reviews), merge)
	case MergeForwardWithdrawn:
		return fmt.Sprintf("%s: the merge of %s forward onto head %s of %s is no longer your work."+
			" The issue stands in %s. Merge nothing for the merge-forward message about head %s, and push no merge of %s for it."+
			" The daemon asks the role whose merge it is when the next step needs the merge."+
			" Write no handoff and make no completion for this message.",
			issue, p.Base, p.Head, pull, p.Phase, p.Head, p.Base)
	default:
		return fmt.Sprintf("%s: the merge of %s forward landed on %s, and the issue stands in %s. The old head is %s, and the new head is %s.",
			issue, p.Base, pull, p.Phase, p.Head, p.Landed)
	}
}

func roleRunsAs(role claim.Role, p phase.Phase) bool {
	if at, ok := pods.RunPhase(PlaceStep, role); ok && at == p {
		return true
	}
	return p == phase.Retro && role == PlaceRole(PlaceRetro, PlanStep{}) || p == phase.Merging && role == PlaceRole(PlaceMerge, PlanStep{})
}

func (p MergeForwardMessage) readMerge(reviews bool) string {
	if reviews {
		return fmt.Sprintf("use ordinary Git after the relaunch at recorded head %s."+
			" Read `git diff %s %s` and, for a base merge, `git show --remerge-diff %s`."+
			" Name the recorded base, head and range in your evidence."+
			" Distinguish recorded-commit reads from local edits and name the source commit and edits for builds, tests and debugging.",
			p.Landed, p.Head, p.Landed, p.Landed)
	}
	return fmt.Sprintf("for a merge of the base, `git show --remerge-diff %s` shows how the merge resolved the conflict,"+
		" and `git diff --stat %s^1 %s` lists the files the base brought in; for any other new head, run `git diff %s %s`.",
		p.Landed, p.Landed, p.Landed, p.Head, p.Landed)
}

func MergedHeadApproval(head string) string {
	return " Merge the pull request at " + head + ", or put it in the merge queue there, once the checks that the repository requires pass." +
		" Ask no new review."
}

type PullRequestLinkRead struct {
	Repo    string `json:"repo"`
	Number  int    `json:"number"`
	Cleared bool   `json:"cleared,omitempty"`
}

func (PullRequestLinkRead) OutboxKind() OutboxKind { return OutboxKindPullRequestLinkRead }

type PullRequestBranchRead struct {
	Generation uint64   `json:"generation"`
	Repo       string   `json:"repo"`
	Number     int      `json:"number"`
	Branches   []string `json:"branches"`
}

func (PullRequestBranchRead) OutboxKind() OutboxKind { return OutboxKindPullRequestBranchRead }
