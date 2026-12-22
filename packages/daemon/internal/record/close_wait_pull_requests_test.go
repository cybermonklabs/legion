package record

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// A pull request of an issue's set that holds its close is a term of what the close waits for
// (dispatch://INFRA-5910 D4): with a fresh read that decides every check, the close still waits
// while one holds it, and close-wait.md names it under its own heading, with its hold and since,
// rather than saying that nothing holds the close.
//
// The fault it catches: a predicate that reads no pull request of the set, under which a passing
// read closes an issue whose linked pull request is still open, and a document that says nothing
// holds such a close.
func TestAPullRequestOfTheSetHoldsTheClose(t *testing.T) {
	t.Parallel()
	entered := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	answer, err := json.Marshal(CheckReadAnswer{Results: dispatch.IssueResults{Issue: "ACME-1"}})
	if err != nil {
		t.Fatal(err)
	}
	facts := CloseFacts{Repo: "acme/widgets", Merge: Merge{Number: 7, SHA: "c0ffee", Base: "main", Repo: "acme/widgets"}, Entered: entered,
		Read: &CheckRead{Issue: "ACME-1", ReadAt: entered.Add(time.Second), Answer: answer}}
	if wait := CloseWaitOf(facts); !wait.Done() {
		t.Fatalf("premise: with nothing of the set holding it the close waits for %+v, want nothing", wait)
	}
	held := []HeldPullRequest{{Repo: "acme/gadgets", Number: 8, Hold: PullRequestHoldOpen}}
	facts.PullRequests = held
	if wait := CloseWaitOf(facts); wait.Done() || !slices.Equal(wait.PullRequests, held) {
		t.Fatalf("with acme/gadgets#8 open the close waits for %+v, want acme/gadgets#8 and not done", wait)
	}

	stored, err := json.Marshal(StoredWait{Entered: entered, PullRequests: []WaitPullRequest{
		{Repo: "acme/gadgets", Number: 8, Hold: PullRequestHoldOpen, Since: entered},
	}})
	if err != nil {
		t.Fatal(err)
	}
	doc, err := CloseWaitDocument(Issue{Key: "ACME-1", CloseWait: stored})
	if err != nil {
		t.Fatal(err)
	}
	const line = "\n## Pull requests\n\n- acme/gadgets#8 (open), since 2026-12-05 09:00:00 UTC\n"
	if !strings.Contains(doc, line) || strings.Contains(doc, "Nothing holds the close now.") {
		t.Fatalf("close-wait.md of ACME-1 is %q, want it to hold %q", doc, line)
	}
}

func TestCloseTaskHeadProofBindsEachPartOfTheCurrentRead(t *testing.T) {
	t.Parallel()
	entered := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	open := CloseTaskHead{Task: "t", Repo: "acme/widgets", Number: 44, Head: "head-t", DefaultBranch: "main"}
	for _, tc := range []struct {
		name   string
		change func(*CloseTaskHead, *CheckRead)
		done   bool
	}{
		{name: "exact proof", done: true},
		{name: "another generation", change: func(_ *CloseTaskHead, read *CheckRead) { read.Generation++ }},
		{name: "another issue", change: func(_ *CloseTaskHead, read *CheckRead) { read.Issue = "ACME-2" }},
		{name: "not after entry", change: func(_ *CloseTaskHead, read *CheckRead) { read.ReadAt = entered }},
		{name: "failed read", change: func(_ *CloseTaskHead, read *CheckRead) { read.Failure = "upstream error" }},
		{name: "another task", change: func(h *CloseTaskHead, _ *CheckRead) { h.Task = "m" }},
		{name: "another repository", change: func(h *CloseTaskHead, _ *CheckRead) { h.Repo = "acme/other" }},
		{name: "another pull request", change: func(h *CloseTaskHead, _ *CheckRead) { h.Number++ }},
		{name: "another head", change: func(h *CloseTaskHead, _ *CheckRead) { h.Head = "old-t" }},
		{name: "another branch", change: func(h *CloseTaskHead, _ *CheckRead) { h.DefaultBranch = "release" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proof := open
			read := CheckRead{Issue: "ACME-1", Generation: 3, ReadAt: entered.Add(time.Second)}
			if tc.change != nil {
				tc.change(&proof, &read)
			}
			var err error
			read.Answer, err = json.Marshal(CheckReadAnswer{TaskHeadsOnDefault: []CloseTaskHead{proof}})
			if err != nil {
				t.Fatal(err)
			}
			wait := CloseWaitOf(CloseFacts{Issue: "ACME-1", Generation: 3, Entered: entered, Read: &read, OpenTaskHeads: []CloseTaskHead{open}})
			var want []CloseTaskHead
			if !tc.done {
				want = []CloseTaskHead{open}
			}
			if wait.Done() != tc.done || !slices.Equal(wait.UnmergedTaskHeads, want) {
				t.Fatalf("wait = %+v, want done %t and task-head holds %+v", wait, tc.done, want)
			}
		})
	}
}
