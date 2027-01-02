//go:build testhooks

package api

import (
	apicontext "context"
	"time"

	apiasks "github.com/sjawhar/envoy/internal/dispatch/api/asks"
	apireviewer "github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

// What the tests of github alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ServerAskRewriteSideQuestionForTest = func(s *server, ctx apicontext.Context, waiting apicontext.Context, run apiasks.AskRewriteRun, subject apireviewer.Subject, deadline time.Time) <-chan apiasks.SideAnswer {
	answers, _ := apiasks.Of(s.Server).AskRewriteSideQuestion(ctx, waiting, run, subject, deadline)
	return answers
}
