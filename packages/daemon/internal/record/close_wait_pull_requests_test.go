package record

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
)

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
