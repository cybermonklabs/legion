//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-3663
package main

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

type redeliveryAuthority struct {
	hook     string
	limits   *ratelimit.Store
	attempts *githubreads.Attempts
}

func (a redeliveryAuthority) handle(ctx context.Context, request bus.DispatchRedeliveryRequest) (bus.DispatchRedeliveryAnswer, error) {
	answer := bus.DispatchRedeliveryAnswer{}
	if request.Hook != a.hook {
		return answer, errors.New("the request names a different webhook redelivery hook")
	}
	switch request.Operation {
	case bus.RedeliveryAdmit:
		held, _, err := a.limits.InForce(ctx, ratelimit.RedeliveryScope(a.hook), githubapp.AppScope)
		answer.Until = held.Until
		return answer, err
	case bus.RedeliveryHold:
		if request.Until.IsZero() {
			return answer, errors.New("the App hold has no deadline")
		}
		wait := time.Until(request.Until)
		if wait <= 0 {
			return answer, nil
		}
		if request.Primary {
			_, err := a.limits.RecordRESTPrimary(ctx, githubapp.AppScope, wait, githubrate.CausePrimaryLimit)
			return answer, err
		}
		_, err := a.limits.Record(ctx, githubapp.AppScope, wait, githubrate.CauseSecondaryLimit)
		return answer, err
	case bus.RedeliveryAttempt:
		return answer, a.attempts.Record(ctx, githubreads.WebhookRedelivery, !request.Failed, githubreads.Cause(request.Cause))
	default:
		return answer, errors.New("unknown webhook redelivery operation")
	}
}
