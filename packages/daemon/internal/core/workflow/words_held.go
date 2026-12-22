package workflow

import (
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/core/jjrevset"
)

// roleTopicPrefix is notify.RoleTopicPrefix: the topic of one claim, which a notice names for the
// architect to publish to.
const roleTopicPrefix = "notifications.role."

// The stored head alone cannot say whether GitHub missed a push. Ask the owner to check the live head first.
func pullRequestAtAnotherHeadWords(issue, task string, row Row, pr PullRequest, worker string, builtIn, unread bool) string {
	which := issue
	if task != "" {
		which += " task " + task
	}
	words := fmt.Sprintf("%s's %s completed at %s, and its pull request #%d on %s %s is open at %s as the daemon records it. "+
		"Check the live pull request head on GitHub. If the live head is %s, do not push again. Wait for the daemon to record it. "+
		"If the task remains held, ask the operator to restart the daemon so it reads the open pull request again. "+
		"If the live head is newer and contains %s, tell the step's worker (envoy_publish to `%s%s`) to fetch (`jj -R %s git fetch`), "+
		"stand on that head (`jj -R %s new %s`) and complete again at the live head.",
		which, row.Role, row.Commit, pr.Number, pr.Repo, pr.Branch, pr.Head, row.Commit, row.Commit,
		roleTopicPrefix, worker, pr.WorkingCopy, pr.WorkingCopy, jjrevset.OneOriginShell(pr.Branch))
	if unread {
		words += fmt.Sprintf(" If the live head is older and does not contain %s, tell the same worker to stand on the pushed work "+
			"and carry it with an empty commit (`jj -R %s new --no-edit --insert-after @- -m '%s: carry the pull request to the pushed commit'`). "+
			"Push that commit and complete again at it.", row.Commit, pr.WorkingCopy, issue)
	}
	if builtIn {
		words += " On a new completion, set `head` in the implementation report to the new commit."
	}
	return words + " When the work should not go on, decide the issue's phase as for a pull request closed without merging."
}
