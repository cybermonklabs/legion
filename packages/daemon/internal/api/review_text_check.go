package api

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

// TextCheck checks a text before the daemon posts it: nil clears it, a *leakguard.Refusal refuses it, and any other error lets it go out unchecked.
type TextCheck func(ctx context.Context, text string) error

var errReviewTextCheckBound = errors.New("the review's leak check ran out of its bound")

func (s *server) checkReviewText(ctx context.Context, req ReviewSubmitRequest, repo string, number int) *leakguard.Refusal {
	if s.reviewTextCheck == nil {
		return nil
	}
	what := fmt.Sprintf("the review of %s#%d", repo, number)
	bound := leakguard.Deadline(os.Getenv)
	checking, cancel := context.WithTimeoutCause(ctx, bound, errReviewTextCheckBound)
	defer cancel()
	err := s.reviewTextCheck(checking, reviewText(req))
	var refusal *leakguard.Refusal
	switch {
	case err == nil:
		return nil
	case errors.As(err, &refusal):
		refusal.What = what
		return refusal
	case errors.Is(context.Cause(checking), errReviewTextCheckBound):
		err = &leakguard.SetupFailure{What: what, Why: leakguard.WhyDeadline(bound), Err: err}
	}
	why, told := leakguard.Unfinished(err)
	miss := leakguard.ReviewMiss(repo)
	s.log.Warn("api: a review went out unchecked: its leak check did not finish", "line", miss.Line(why), "mode", miss.Mode, "destination", repo, "pullRequest", number, "why", why)
	if !told {
		miss.Record(os.Getenv, s.now(), why)
	}
	return nil
}

func reviewText(req ReviewSubmitRequest) string {
	parts := make([]string, 0, 1+len(req.Comments))
	parts = append(parts, req.Body)
	for _, comment := range req.Comments {
		parts = append(parts, comment.Body)
	}
	return strings.Join(parts, "\n")
}
