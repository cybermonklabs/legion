package reviewround

import (
	"strings"
	"testing"
)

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
		{name: "the line of their own Ending writes", task: Ending(body, head, 7), body: body, sentences: "\n" + strings.TrimPrefix(Sentences(head, 7), " ")},
		{name: "the line of their own alone", task: Ending("", "", 4), body: "", sentences: strings.TrimPrefix(Sentences("", 4), " ")},
		{name: "the line glued to the text before it", task: body + strings.TrimPrefix(Sentences(head, 7), " ")},
		{name: "quoted words earlier and the daemon's pair at the end", task: quoted + Sentences("", 3), body: quoted,
			sentences: Sentences("", 3)},
		{name: "the commit's sentence alone at the end", task: body + CommitSentence(head), body: body, sentences: CommitSentence(head)},
		{name: "the commit's sentence and nothing else", task: CommitSentence(head), body: "", sentences: CommitSentence(head)},
		{name: "quoted words earlier and the commit's sentence at the end", task: quoted + CommitSentence(head), body: quoted,
			sentences: CommitSentence(head)},
		{name: "a review step's commit on its own line", task: CommitEnding(body, head), body: body, sentences: "\n" + strings.TrimPrefix(CommitSentence(head), " ")},
		{name: "a review step's line alone", task: CommitEnding("", head), body: "", sentences: strings.TrimPrefix(CommitSentence(head), " ")},
		{name: "a review step's line glued to the text", task: body + strings.TrimPrefix(CommitSentence(head), " ")},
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
