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

const MovedHeadFix = "its architect assigns the head GitHub answers (assign_review), which retries the reviewer's claim"
