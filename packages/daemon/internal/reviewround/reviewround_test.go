package reviewround

import (
	"strings"
	"testing"
)

// Split reads back only the sentence that ends a task of a worker that reviews, and only at the
// task's very end: the one RoundSentence writes for the reviewer, naming a head or `none`, and the
// one CommitSentence writes for a review step of a role of the deployment come off whole and leave
// the text before them. A task whose earlier text quotes the words, as a retry's reason can, is cut
// at its own end where the daemon's sentence stands there, and not at all where it does not. Words
// of the same shape that the daemon never writes there (a commit that is no head or in capitals,
// text after the last period) leave the task whole.
func TestSplitReadsOnlyTheSentenceTheDaemonWritesAtTheVeryEnd(t *testing.T) {
	const (
		head = "0123456789abcdef0123456789abcdef01234567"
		body = "Review the change. Issue: LEGION-208. Phase: reviewing."
	)
	quoted := body + " Reason: the architect quoted" + RoundSentence(head) + " and asked again."
	for _, tc := range []struct {
		name     string
		task     string
		body     string
		sentence string
	}{
		{name: "the reviewer's sentence naming a commit", task: body + RoundSentence(head), body: body, sentence: RoundSentence(head)},
		{name: "the reviewer's sentence naming no commit", task: body + RoundSentence(""), body: body, sentence: RoundSentence("")},
		{name: "the reviewer's sentence alone", task: RoundSentence(head), body: "", sentence: RoundSentence(head)},
		{name: "quoted words earlier and the daemon's sentence at the end", task: quoted + RoundSentence(""), body: quoted,
			sentence: RoundSentence("")},
		{name: "the commit's sentence alone at the end", task: body + CommitSentence(head), body: body, sentence: CommitSentence(head)},
		{name: "text after the commit's sentence", task: body + CommitSentence(head) + "\n\nThe approved design changed."},
		{name: "the commit's sentence naming a commit that is no head", task: body + CommitSentence("abc1234")},
		{name: "the commit's sentence naming a commit in capitals", task: body + CommitSentence(strings.ToUpper(head))},
		{name: "no period after the commit", task: body + " " + CommitLabel + ": none"},
		{name: "quoted words earlier and nothing at the end", task: quoted},
		{name: "no task", task: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantBody, wantNamed := tc.body, tc.sentence != ""
			if !wantNamed {
				wantBody = tc.task
			}
			body, sentence, named := Split(tc.task)
			if body != wantBody || sentence != tc.sentence || named != wantNamed {
				t.Fatalf("Split(%q) = %q, %q, %t; want %q, %q, %t", tc.task, body, sentence, named, wantBody, tc.sentence, wantNamed)
			}
		})
	}
}

// A task of a SHA-256 repository names its commits in 64 digits, and Split reads the sentence that
// names one off the task's end as it reads a SHA-1 task's: the reviewer's and the commit's alone.
// A commit one digit short of a format or one past it is no commit, so its sentence leaves the
// task whole.
func TestSplitReadsASentenceThatNamesASHA256Commit(t *testing.T) {
	const body = "Review the change. Issue: LEGION-208. Phase: reviewing."
	head := strings.Repeat("0123456789abcdef", 4)
	for _, tc := range []struct {
		name     string
		task     string
		sentence string
	}{
		{name: "the reviewer's sentence", task: body + RoundSentence(head), sentence: RoundSentence(head)},
		{name: "the commit's sentence", task: body + CommitSentence(head), sentence: CommitSentence(head)},
		{name: "the reviewer's sentence naming 63 digits", task: body + RoundSentence(head[:63])},
		{name: "the commit's sentence naming 65 digits", task: body + CommitSentence(head+"0")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantBody, wantNamed := body, tc.sentence != ""
			if !wantNamed {
				wantBody = tc.task
			}
			got, sentence, named := Split(tc.task)
			if got != wantBody || sentence != tc.sentence || named != wantNamed {
				t.Fatalf("Split(%q) = %q, %q, %t; want %q, %q, %t", tc.task, got, sentence, named, wantBody, tc.sentence, wantNamed)
			}
		})
	}
}
