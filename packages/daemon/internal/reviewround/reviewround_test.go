package reviewround

import (
	"strings"
	"testing"
)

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

func TestAHeadIsWholeInItsStoresObjectFormat(t *testing.T) {
	sha1 := strings.Repeat("0123456789abcdef", 2) + "01234567"
	sha256 := strings.Repeat("0123456789abcdef", 4)
	for _, tc := range []struct {
		format, commit string
		want           bool
	}{
		{"sha1", sha1, true},
		{"sha1", sha256, false},
		{"sha256", sha256, true},
		{"sha256", sha1, false},
		{"sha256", strings.ToUpper(sha256), false},
		{"sha256", sha256[:63] + "g", false},
	} {
		if got := IsHeadIn(tc.format, tc.commit); got != tc.want {
			t.Errorf("IsHeadIn(%s, %q) = %t, want %t", tc.format, tc.commit, got, tc.want)
		}
	}
	if IsHead(sha256) || !IsObjectID(sha1) || !IsObjectID(sha256) || IsObjectID(sha1[:39]) {
		t.Error("IsHead takes only a SHA-1 head, and IsObjectID takes a whole ID of either form")
	}
}
