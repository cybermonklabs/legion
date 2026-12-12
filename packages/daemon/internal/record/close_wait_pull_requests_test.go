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
	const lines = "Pull requests\nacme/gadgets#8 (open), since 2026-12-05 09:00:00 UTC\n"
	if text := doc.PlainText(); !strings.Contains(text, lines) || strings.Contains(text, "Nothing holds the close now.") {
		t.Fatalf("close-wait.md of ACME-1 reads %q, want it to hold %q", text, lines)
	}
}
