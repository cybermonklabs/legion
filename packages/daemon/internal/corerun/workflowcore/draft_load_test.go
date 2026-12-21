package workflowcore_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// draftFlow answers the three reads the loader's pullRequestOf asks of the engine, CommentReviews
// with comment; any other call panics on the nil Engine it embeds.
type draftFlow struct {
	workflowcore.Engine
	comment bool
}

func (draftFlow) WorkingCopyArg(record.Issue, string, claim.Agent) string { return "" }

func (draftFlow) HeadChecks(record.PullRequest) string { return "" }

func (f draftFlow) CommentReviews() bool { return f.comment }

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

// The loader gives the core each pull request with the project's review_on_github comment
// (workflowcore.Engine's CommentReviews), so a round the core finds stuck names the reviewer's
// verdict at its completion as what ends it, as the engine's own stuck notices do. Control: a
// project at approve gives each pull request with CommentReviews false.
func TestTheLoaderGivesTheProjectsCommentReviews(t *testing.T) {
	t.Parallel()
	for _, comment := range []bool{true, false} {
		c := workflowcore.New(nil, draftFlow{comment: comment})
		got := c.PullRequestOf(record.Issue{Key: "LEG-7"}, record.PullRequest{Repo: "o/r", Number: 9, State: record.PullRequestOpen, HeadSHA: "l1"})
		if got.CommentReviews != comment {
			t.Errorf("the loader gave o/r#9 of a project whose review_on_github comment is %t as %+v, want CommentReviews %t", comment, got, comment)
		}
	}
}
