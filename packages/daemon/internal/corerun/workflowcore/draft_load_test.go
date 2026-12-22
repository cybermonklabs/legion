package workflowcore_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type draftFlow struct{ workflowcore.Engine }

func (draftFlow) WorkingCopyArg(record.Issue, string) string { return "" }

func (draftFlow) HeadChecks(record.PullRequest) string { return "" }

// The loader gives the core each pull request with its draft flag (record.PullRequest.Draft), so
// the core leaves a linked draft out of the review round as the engine's mergesInRound does.
// Control: a pull request that is no draft is given as none.
func TestTheLoaderGivesThePullRequestsDraftFlag(t *testing.T) {
	t.Parallel()
	c := workflowcore.New(nil, draftFlow{})
	for _, draft := range []bool{true, false} {
		got := c.PullRequestOf(record.Issue{Key: "LEG-7"},
			record.PullRequest{Repo: "o/r", Number: 9, State: record.PullRequestOpen, HeadSHA: "l1", Draft: draft})
		if got.Draft != draft || got.Repo != "o/r" || got.Number != 9 || got.Head != "l1" {
			t.Errorf("the loader gave o/r#9 (draft %t) as %+v, want o/r#9 at l1 with Draft %t", draft, got, draft)
		}
	}
}

func TestTheLoaderIgnoresLegacyReviewOrder(t *testing.T) {
	t.Parallel()
	c := workflowcore.New(nil, draftFlow{})
	issue := record.Issue{Key: "LEG-7"}
	pr := record.PullRequest{Repo: "o/r", Number: 9, State: record.PullRequestOpen, HeadSHA: "l1"}
	want := c.PullRequestOf(issue, pr)
	pr.ReviewSeen = record.ReviewOrder{ID: 91, SubmittedAt: time.Unix(1, 0)}
	if got := c.PullRequestOf(issue, pr); !reflect.DeepEqual(got, want) {
		t.Fatalf("legacy review order changed the loaded pull request: got %+v, want %+v", got, want)
	}
}
