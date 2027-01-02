package supervise

import (
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// MergingTask is the text of a merger's task. The end of the task's text says how it reports the merge.
func MergingTask(task, issue string, comment bool) string {
	freshReview := "After pushing a base merge, ask the reviewer for a fresh review of the new head only if the repository requires it or the pull request holds changes that the earlier review did not cover. " +
		"If you resolved a conflict by hand, give the architect the pull request and the head, and wait for a passing review of that resolution before you enqueue or submit the head. "
	if comment {
		freshReview = ""
	}
	return task + "\n\nRead GitHub for each assigned pull request. " +
		"Read it in the same turn after a direct merge or when asked to check a possibly missed merge. " +
		"If GitHub confirms the merge, report it as the end of this text says.\n\n" +
		"If Dispatch says that your task was replaced or stopped, read `dispatch steps --issue " + issue + "`. " +
		"End the turn if it shows that the task has passed or ended. Otherwise tell the architect.\n\n" +
		"For an open pull request, read its head, base rules, checks and queue. " +
		"Apply the repository's and deployment's routing instructions before choosing a merge route. Follow their checks and refusals before any native GitHub operation. " +
		"Tell the architect if the change cannot build or run without another change or if only a person can give a required review.\n\n" +
		"If the base requires the merge window's check, `Legion merge order` or `merge-window`, read the latest `Legion merge order` run for the head from the required App, or any App if none is named. " +
		"Only where that read succeeds and finds no `Legion merge order` run, read the latest `merge-window` run the same way. " +
		"If the read fails or the check has not passed, wait to merge. Only a completed run whose conclusion is `success` has passed. A head with no run of either name has not passed, so it waits. An advisory check adds no gate. " +
		"The window's check, `merge-bot`, and `Dispatch verification` are merge checks. A hold, skipped check, draft run, or `ci-ok` that says the merge window prevented testing gives no CI failure to diagnose. " +
		"Diagnose genuine required CI failures even while a merge check holds the head. " +
		"Leave queued entries in place. If an entry stays `UNMERGEABLE` on a merge group, tell the architect once with its pull request, head, base commit and state. " +
		"Wait for the next event of that entry. If GitHub holds a clean entry `UNMERGEABLE` with no merge group, take it out and enter it again, once for each head. " +
		"Confirm a reported base conflict with `git merge-tree` before treating it as a conflict.\n\n" +
		"A head that left the queue goes in again only in the cases below, whatever the enqueue steps later in this task or in a repository role file say. " +
		"Before you enter it again, read its removals on GitHub and your own `dispatch comment`s on the issue. " +
		"A clean entry that GitHub held `UNMERGEABLE` with no merge group goes in again once for each head, as above. " +
		"After a removal for a merge conflict, merge the base forward where `git merge-tree` shows a conflict with its tip. Otherwise make the one further enqueue of that head. " +
		"After a removal for a failed check that the deciding job's log shows was not the entry's fault, enter the same head again once for that removal, and at most twice for the same deciding job and failure sign. " +
		"At the third such removal, enter nothing, post a `dispatch comment` on the issue that names the three removals' `RemovedFromMergeQueueEvent` ids, the deciding job and the failure sign, and tell the architect once. Later such removals of that head get no entry either. " +
		"Record each removal you act on in a `dispatch comment` on the issue that names its `RemovedFromMergeQueueEvent` id, so a second notice of that removal enters nothing.\n\n" +
		"If the base requires `merge-bot`, let Dispatch's merge bot merge it. For a GitHub stack, read the rule on its trunk. " +
		"Do not merge, enqueue or submit it through another route. Wait for GitHub to report the head merged, not for a `merge-bot` run. " +
		"Where the base also requires the window's check, a read of it that has not passed holds the head on this route too: keep the wait, and return nothing for it. " +
		"End that wait to diagnose a genuine required CI failure or a staging failure the bot attributes to this head. " +
		"Read the bot's issue comment or the failed CI job's log.\n\n" +
		"If no repository or deployment route applies and this is a GitHub stack, merge one pull request at a time. Let each lower pull request merge through its owner first. " +
		"If a lower pull request has no active owner, ask the architect to resume that work or take yours off the stack. " +
		"When none below is open, use GitHub's `unstack`. Tell the architect which pull requests it removed, then read the pull request again.\n\n" +
		"If the repository or deployment names an alternative route for this base, use that route. Bind the submission to the exact head. " +
		"Do not fall back to a native call if that route refuses. Wait for the next event of the route or the head until GitHub confirms the merge. " +
		"If a native merge queue applies and the routing instructions permit enqueueing, call `enqueuePullRequest` with `expectedHeadOid` set to that head. " +
		"If `squash_merge_commit_message` is `PR_BODY`, first put `Dispatch: " + issue + "` in the pull request body. " +
		"After GitHub accepts an enqueue, wait for the next event of the queue entry.\n\n" +
		"If direct merging applies and the routing instructions permit it, use `gh pr merge --match-head-commit <head>` with the head you read. Do not enable auto-merge or bypass a rule. " +
		"Use the pull request title and number as the subject and an empty body. " +
		"Read the repository's allowed methods and the base's `allowed_merge_methods`. Exclude merge commits under `required_linear_history`. " +
		"On the default branch, prefer squash, then merge commit, then rebase. " +
		"On other bases, prefer a merge commit first to preserve ancestry. If no method is allowed, tell the architect.\n\n" +
		"Before pushing a base merge, check the merged tree. " +
		freshReview +
		"If a required CI check also fails on the base, fix it in a separate pull request against the base from a branch of your tree. " +
		"Link that pull request to no issue. Send its link to the architect to merge. Wait for the architect to confirm the merge. " +
		"If a failure the code did not cause (a lost runner, a full runner disk, a network or GitHub API error) repeats after the one allowed retry, send both logs to the architect."
}

func MergerRulesApply(role claim.Role, at phase.Phase) bool {
	return role == claim.RoleMerger && (at == phase.Merging || at == "")
}
