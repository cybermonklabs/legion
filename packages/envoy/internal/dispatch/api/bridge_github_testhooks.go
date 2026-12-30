//go:build testhooks

package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/github"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

// What the tests of github alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var SameRoleHoldersForTest = sameRoleHolders

var ServerAskRewriteSideQuestionForTest = (*server).askRewriteSideQuestion

func ServerGithubSnippetsForTest(v *server) *core.GitHubSnippetFiles { return &v.GithubSnippets }

var ServerRunGitHubSnippetEvictionsForTest = func(apiMoveServer *server, arg0 context.Context, arg1 <-chan struct{}) {
	(&github.Server{Server: apiMoveServer.Server}).RunGitHubSnippetEvictions(arg0, arg1)
}

func SideAnswerAnswerForTest(v *sideAnswer) reviewer.Answer { return v.answer }

func SideAnswerMessageForTest(v *sideAnswer) string { return v.message }
