package reviewround

import "strings"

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
	if !last || commit != none && !IsHead(commit) {
		return task, "", false
	}
	return task[:at], task[at:], true
}

func IsHead(commit string) bool {
	if len(commit) != 40 {
		return false
	}
	for _, c := range []byte(commit) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func Contract(head string, comment bool) string {
	read := "the head you read"
	if head != "" {
		read = "`" + head + "`"
	}
	if comment {
		return "\n\nLegion cannot complete a round in comment mode. Tell the architect and end the turn."
	}
	rules := "\n\n**Review head.** Review each named pull request at its recorded head, not the workspace head. Use `legion review-read` to inspect the recorded head and base of your own pull request. " +
		"Read the whole change if `Last reviewed commit` is `none` or not an ancestor of this head. " +
		"If an assigned head moves, tell the architect. Wait for the architect to assign the new head before reviewing it.\n\n" +
		"**Review verdict.** Only `APPROVE` and `REQUEST_CHANGES` decide a round. A `COMMENT` does not decide it. " +
		"In a round you decide, use `submit_review` with `event` `approve` or `request_changes`, `body` and each inline finding in `comments`. " +
		"For a linked or assigned pull request, name that pull request and the full head you read. " +
		"Legion posts as the review App at the recorded head for that pull request and records the review as yours. " +
		"Then call `handoff_complete` with your `review` handoff as `report`, its `head` " + read + ". "
	return rules +
		"If your pull request's current head is not " + read + ", end the turn without a review or completion. " +
		"If Legion relaunches you at a different head, use the head named in the new instructions."
}

const MovedHeadFix = "its architect assigns the head GitHub answers (assign_review), which retries the reviewer's claim"
