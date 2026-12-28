package reviewround

import (
	"strings"

	"github.com/sjawhar/envoy/commitid"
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

// Verdict is a reviewer task's review verdict instructions: the GitHub review event it posts on
// each pull request its task names, by the project's review_on_github. The reviewer's startup
// prompt names no event, so each brief that names a pull request carries these.
func Verdict(comment bool) string {
	if comment {
		return "**Review verdict.** Post one review with `event` `COMMENT` on each pull request your task names, on the head your task names. A `COMMENT` decides no round."
	}
	return "**Review verdict.** Only `APPROVE` and `REQUEST_CHANGES` decide a round. A `COMMENT` does not decide it. " +
		"In a round you decide, post the review yourself on the head your task names, with `gh api repos/<o>/<r>/pulls/<n>/reviews`: `commit_id` the full commit you read, `event` `APPROVE` or `REQUEST_CHANGES`, `body` and each inline finding in `comments`. " +
		"Legion posts no review."
}

func Contract(head string, comment bool) string {
	if comment {
		return "\n\n" + Verdict(true)
	}
	read := "the head you read"
	if head != "" {
		read = "`" + head + "`"
	}
	rules := "\n\n**Review head.** Review each named pull request at its recorded head, not the workspace head. Use `legion review-read` to inspect the recorded head and base of your own pull request. " +
		"Read the whole change if `Last reviewed commit` is `none` or not an ancestor of this head. " +
		"If the head moves, tell the architect and keep the revision you read in your report.\n\n" +
		Verdict(false) + " " +
		"Then call `handoff_complete` with your `review` handoff as `report`, its `head` " + read + ". "
	return rules +
		"If your pull request's current head is not " + read + ", end the turn without a review or completion. " +
		"If Legion relaunches you at a different head, use the head named in the new instructions."
}
