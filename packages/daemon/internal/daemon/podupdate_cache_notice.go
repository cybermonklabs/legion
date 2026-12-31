package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type podOpeningHold struct {
	pod   string
	since time.Time
	told  map[podOpeningHoldAnswer]struct{}
}

type podOpeningHoldAnswer struct {
	cause  string
	detail string
}

const (
	openingNeedsCache = "the replacement needs a ready repository cache"
	openingNeedsRepo  = "the daemon cannot read the replacement repository"
)

// podOpeningNoticeDelay lets a short wait at a round's opening pass: the controller hears only of
// one that lasts.
const podOpeningNoticeDelay = 30 * time.Minute

func (s *supervision) tellPodOpeningHeld(ctx context.Context, issue, pod string, drift runtime.DriftReasons, cause string, wait error, clock roundClock) {
	if s.plan.enqueue == nil {
		return
	}
	hold := s.podOpeningHolds[issue]
	if hold == nil || hold.pod != pod {
		hold = &podOpeningHold{pod: pod, since: clock.now}
		if s.podOpeningHolds == nil {
			s.podOpeningHolds = make(map[string]*podOpeningHold)
		}
		s.podOpeningHolds[issue] = hold
	}
	if clock.now.Sub(hold.since) < podOpeningNoticeDelay {
		return
	}
	answer := podOpeningHoldAnswer{cause: cause, detail: readError(wait)}
	if _, told := hold.told[answer]; told {
		return
	}
	notice := record.ControllerNotice{Kind: record.PodWaitHeldNotice, Reason: fmt.Sprintf(
		"Pod %s of %s has breaking drift (%v). Its update round has not opened because %s: %s.",
		pod, issue, drift.Kinds(), answer.cause, answer.detail,
	)}
	written, err := s.plan.enqueue(ctx, issue, notice)
	if err != nil && ctx.Err() == nil {
		s.log.Error("supervise: tell the controller why this issue's update round has not opened", "issue", issue, "pod", pod, "cause", cause, "error", err)
	}
	if !written || err != nil {
		return
	}
	if hold.told == nil {
		hold.told = make(map[podOpeningHoldAnswer]struct{})
	}
	hold.told[answer] = struct{}{}
}

func (s *supervision) finishPodOpeningHolds(ctx context.Context, issues map[string][]supervise.Claim) {
	if ctx.Err() != nil {
		return
	}
	for issue := range s.podOpeningHolds {
		if _, present := issues[issue]; !present {
			delete(s.podOpeningHolds, issue)
		}
	}
}

func readError(failed error) string {
	return farSideQuoted(failed.Error())
}
