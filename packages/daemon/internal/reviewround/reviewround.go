package reviewround

import (
	"strings"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

const CommitLabel = "Last reviewed commit"

const LaunchHeadLabel = "Recorded review head"

const anotherAgentLabel = "Commit another agent's review read"

func AnotherAgentsSentence(commit string) string {
	if commit == "" {
		return ""
	}
	return " " + anotherAgentLabel + ": " + commit + "."
}

const none = "none"

func RoundSentence(commit string) string {
	if commit == "" {
		commit = none
	}
	return CommitSentence(commit)
}

func CommitSentence(commit string) string {
	return " " + CommitLabel + ": " + commit + "."
}

func Split(task string) (body, sentence string, named bool) {
	label := " " + CommitLabel + ": "
	at := strings.LastIndex(task, label)
	if at < 0 {
		return task, "", false
	}
	commit, last := strings.CutSuffix(task[at+len(label):], ".")
	if !last || commit != none && !commitid.Valid(commit) {
		return task, "", false
	}
	return task[:at], task[at:], true
}

func Contract(head string, comment bool) string {
	if comment {
		return ""
	}
	read := "the head you read"
	if head != "" {
		read = "`" + head + "`"
	}
	rules := "\n\n**Review head.** Review each named pull request at its recorded head, not the workspace head. Use `" + shellprefix.LegionProgram + " review-read` to inspect the recorded head and base of your own pull request. " +
		"Read the whole change if `Last reviewed commit` is `none` or not an ancestor of this head. " +
		"If you pushed a permitted cleanup commit in this retained round, wait for Legion to record it on the pull request, then continue at that head under your existing assignment without a new brief. " +
		"Read that cleanup commit and its diff from the original head in the task's working copy. " +
		"If the head moves for any other reason, tell the architect and keep the revision you read in your report.\n\n" +
		"**Review verdict.** Only `APPROVE` and `REQUEST_CHANGES` decide a round. A `COMMENT` does not decide it. " +
		"In a round you decide, post the review yourself on the head your task names or on the cleanup head you pushed and Legion recorded for this round. Use `gh api repos/<o>/<r>/pulls/<n>/reviews` with `commit_id` the full commit you read, `event` `APPROVE` or `REQUEST_CHANGES`, `body` and each inline finding in `comments`. " +
		"Legion posts no review. " +
		"Unless you reviewed the cleanup head, call `handoff_complete` with your `review` handoff as `report`, its `head` " + read + ". For a review at the recorded cleanup head, call the same operation with that commit in `head`. "
	return rules +
		"If the current pull request head is neither " + read + " nor a permitted cleanup commit you pushed in this retained round, end the turn without a review or completion. " +
		"If Legion relaunches you at a different head, use the head named in the new instructions."
}
