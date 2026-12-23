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
	var rules string
	if comment {
		rules = "\n\nSubmit each review as a `COMMENT`, which decides nothing: the verdict of your `handoff_complete` decides your round. " +
			"In a round you decide, submit each review with the `legion` tool's `submit_review`: `event` `comment`, `body`, every inline finding in `comments`, and the pull request where it is not your task's own. " +
			"Legion posts it as the review App at the head it recorded for that pull request, and records that the review is yours. " +
			"Then call `handoff_complete` with your `review` handoff as `report`, its `head` " + read + ", your verdict, `approve` or `changes`, and `commit` set to " + read + ". "
	} else {
		rules = "\n\nOnly an `APPROVE` or a `REQUEST_CHANGES` review decides your round: a `COMMENT` decides nothing. " +
			"In a round you decide, submit each review with the `legion` tool's `submit_review`: `event` `approve` or `request_changes`, `body`, every inline finding in `comments`, and the pull request where it is not your task's own. " +
			"Legion posts it as the review App at the head it recorded for that pull request, and records that the review is yours. " +
			"Then call `handoff_complete` with your `review` handoff as `report`, its `head` " + read + ". "
	}
	return rules +
		"Where your pull request's head is no longer " + read + ", end the turn with no review and no completion. " +
		"Where Legion starts your process again at another head, the paragraph it gives you then names that head."
}

const MovedHeadFix = "its architect assigns the head GitHub answers (assign_review), which retries the reviewer's claim"
