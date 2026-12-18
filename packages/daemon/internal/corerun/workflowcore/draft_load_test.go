package workflowcore_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// draftFlow answers the two reads the loader's pullRequestOf asks of the engine; any other call
// panics on the nil Engine it embeds.
type draftFlow struct{ workflowcore.Engine }

func (draftFlow) WorkingCopyArg(record.Issue, string) string { return "" }

func (draftFlow) HeadChecks(record.PullRequest) string { return "" }

// The loader gives the core each pull request with its draft flag (record.PullRequest.Draft), so
// the core leaves a linked draft out of the review round as the engine's mergesInRound does (LEGION
// 2026-12-17 23:05Z). Control: a pull request that is no draft is given as none.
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
