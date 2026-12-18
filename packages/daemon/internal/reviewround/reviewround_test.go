package reviewround

import (
	"strings"
	"testing"
)

// Split reads back only the sentences that end a task of a worker that reviews, and only at the
// task's very end: each pair Sentences writes for the reviewer and each one sentence
// CommitSentence writes alone for a review step of a role of the deployment comes off whole and
// leaves the text before it. A task whose earlier text quotes the words, as a retry's reason can,
// is cut at its own end where the daemon's sentences stand there, and not at all where they do
// not. Words of the same shape that the daemon never writes there (a commit that is no head, an
// entry with a leading zero or of zero, text after the last period, and the commit's sentence alone
// naming `none`, since the workflow writes it only for a commit) leave the task whole.
func TestSplitReadsOnlyTheSentencesTheDaemonWritesAtTheVeryEnd(t *testing.T) {
	const (
		head = "0123456789abcdef0123456789abcdef01234567"
		body = "Review the change. Issue: LEGION-208. Phase: reviewing."
	)
	quoted := body + " Reason: the architect quoted" + Sentences(head, 2) + " and asked again."
	for _, tc := range []struct {
		name      string
		task      string
		body      string
		sentences string
	}{
		{name: "a commit and an entry", task: body + Sentences(head, 7), body: body, sentences: Sentences(head, 7)},
		{name: "no commit and no entry", task: body + Sentences("", 0), body: body, sentences: Sentences("", 0)},
		{name: "no commit and an entry", task: body + Sentences("", 12), body: body, sentences: Sentences("", 12)},
		{name: "the two sentences alone", task: Sentences(head, 3), body: "", sentences: Sentences(head, 3)},
		{name: "quoted words earlier and the daemon's pair at the end", task: quoted + Sentences("", 3), body: quoted,
			sentences: Sentences("", 3)},
		{name: "the commit's sentence alone at the end", task: body + CommitSentence(head), body: body, sentences: CommitSentence(head)},
		{name: "the commit's sentence and nothing else", task: CommitSentence(head), body: "", sentences: CommitSentence(head)},
		{name: "quoted words earlier and the commit's sentence at the end", task: quoted + CommitSentence(head), body: quoted,
			sentences: CommitSentence(head)},
		{name: "text after the commit's sentence", task: body + CommitSentence(head) + "\n\nThe approved design changed."},
		{name: "the commit's sentence naming a commit that is no head", task: body + CommitSentence("abc1234")},
		{name: "the commit's sentence naming a commit in capitals", task: body + CommitSentence(strings.ToUpper(head))},
		{name: "the commit's sentence naming none", task: body + CommitSentence(none)},
		{name: "quoted words earlier and nothing at the end", task: quoted},
		{name: "text after the entry's period", task: body + Sentences(head, 7) + "\n\nThe approved design changed."},
		{name: "a commit that is no head", task: body + " " + CommitLabel + ": abc1234. " + EntryLabel + ": 7."},
		{name: "a commit in capitals", task: body + " " + CommitLabel + ": " + strings.ToUpper(head) + ". " + EntryLabel + ": 7."},
		{name: "an entry with a leading zero", task: body + " " + CommitLabel + ": none. " + EntryLabel + ": 07."},
		{name: "an entry of zero", task: body + " " + CommitLabel + ": none. " + EntryLabel + ": 0."},
		{name: "no period after the entry", task: body + " " + CommitLabel + ": none. " + EntryLabel + ": 7"},
		{name: "no task", task: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantBody, wantNamed := tc.body, tc.sentences != ""
			if !wantNamed {
				wantBody = tc.task
			}
			body, sentences, named := Split(tc.task)
			if body != wantBody || sentences != tc.sentences || named != wantNamed {
				t.Fatalf("Split(%q) = %q, %q, %t; want %q, %q, %t", tc.task, body, sentences, named, wantBody, tc.sentences, wantNamed)
			}
		})
	}
}

// GitHub spells a head as a whole commit id of the repository's object format: 40 lowercase
// hexadecimal characters in a SHA-1 repository, 64 in a SHA-256 one. Both are heads, and Split
// reads back the sentences each writes; a length between or beyond them, capitals, or another
// character is no head.
func TestAHeadIsAWholeCommitIdOfEitherObjectFormat(t *testing.T) {
	sha1, sha256 := strings.Repeat("0123456789abcdef", 3)[:40], strings.Repeat("0123456789abcdef", 4)
	for _, head := range []string{sha1, sha256} {
		if !IsHead(head) {
			t.Errorf("IsHead(%q) = false, want a head", head)
		}
		task := "Review the change." + Sentences(head, 4)
		if body, sentences, named := Split(task); body != "Review the change." || sentences != Sentences(head, 4) || !named {
			t.Errorf("Split(%q) = %q, %q, %t; want the two sentences off the body", task, body, sentences, named)
		}
	}
	for _, notHead := range []string{"", sha1[:39], sha1 + "0", sha256[:63], sha256 + "0", strings.ToUpper(sha256), sha256[:63] + "g"} {
		if IsHead(notHead) {
			t.Errorf("IsHead(%q) = true, want no head", notHead)
		}
	}
}
