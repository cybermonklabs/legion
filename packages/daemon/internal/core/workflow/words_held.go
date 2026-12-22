package workflow

import (
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/core/jjrevset"
)

// Keep the topic spelling in lockstep with notify.RoleTopicPrefix for the review-stuck notice.
const roleTopicPrefix = "notifications.role."

// pullRequestAtAnotherHeadWords tells the worker to check GitHub before acting on the stored head.
func pullRequestAtAnotherHeadWords(issue, task string, row Row, pr PullRequest, builtIn, unread bool) string {
	which := issue
	if task != "" {
		which += " task " + task
	}
	words := fmt.Sprintf(NoticePullRequestMissing+": You completed %s's %s step at %s. The daemon records pull request #%d on %s %s at %s. "+
		"Check the live pull request head on GitHub. If the live head is %s, do not push again. Wait for the daemon to record it. "+
		"If the task remains held after the daemon's read, ask the operator to restart the daemon so it reads the open pull request again. "+
		"If the live head is newer and contains %s, fetch (`jj -R %s git fetch`), "+
		"stand on that head (`jj -R %s new %s`) and complete again at the live head.",
		which, row.Role, row.Commit, pr.Number, pr.Repo, pr.Branch, pr.Head, row.Commit, row.Commit,
		pr.WorkingCopy, pr.WorkingCopy, jjrevset.OneOriginShell(pr.Branch))
	if unread {
		words += fmt.Sprintf(" If the live head is older and does not contain %s, stand on the pushed work "+
			"and carry it with an empty commit (`jj -R %s new --no-edit --insert-after @- -m '%s: carry the pull request to the pushed commit'`). "+
			"Push that commit and complete again at it.", row.Commit, pr.WorkingCopy, issue)
	}
	if builtIn {
		words += " On a new completion, set `head` in the implementation report to the new commit."
	}
	return words + " If the work should not go on, ask the architect to decide the issue's phase."
}
