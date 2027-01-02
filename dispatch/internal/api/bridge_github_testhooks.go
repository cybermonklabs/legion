//go:build testhooks

package api

import (
	"context"
	apicontext "context"
	"time"

	apiasks "github.com/cybermonklabs/legion/dispatch/internal/api/asks"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/github"
	"github.com/cybermonklabs/legion/dispatch/internal/duty"
	apireviewer "github.com/cybermonklabs/legion/dispatch/internal/reviewer"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

// What the tests of github alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ServerAskRewriteSideQuestionForTest = func(s *server, ctx apicontext.Context, waiting apicontext.Context, run apiasks.AskRewriteRun, subject apireviewer.Subject, deadline time.Time) <-chan apiasks.SideAnswer {
	answers, _ := apiasks.Of(s.Server).AskRewriteSideQuestion(ctx, waiting, run, subject, deadline)
	return answers
}

func ServerGithubSnippetsForTest(v *server) *core.GitHubSnippetFiles { return &v.GithubSnippets }

var ServerRunGitHubSnippetEvictionsForTest = func(s *server, arg0 context.Context, arg1 <-chan struct{}) {
	(&github.Server{Server: s.Server}).RunGitHubSnippetEvictions(arg0, arg1)
}

func ServerGitHubSnippetEvictionsForTest(v *server, wake <-chan struct{}, c clock.Clock) duty.WokenLoop {
	return github.GitHubSnippetEvictionsForTest(&github.Server{Server: v.Server}, v.Deps.Store.Pool, wake, c)
}
