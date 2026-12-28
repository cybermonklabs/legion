package daemon

import (
	"github.com/sjawhar/legion/daemon/internal/intake"
)

func replayFactOfKind(kind string) intake.Fact {
	switch kind {
	case "dequeue":
		return intake.PullRequestDequeued{}
	case "close":
		return intake.PullRequestClosed{}
	case "merge":
		return intake.PullRequestMerged{}
	case "review":
		return intake.PullRequestReview{}
	}
	return nil
}
