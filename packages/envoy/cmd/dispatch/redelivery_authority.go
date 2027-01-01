package main

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/redeliver"
)

type redeliveryAuthority struct {
	hook     string
	appID    int64
	limits   *ratelimit.Store
	attempts *githubreads.Attempts
	// report reports each App limit the listener's sweep forwards, once recorded, in the App's
	// github_rate message (githubapp.AppLimitReport); nil reports none.
	report func(limitstate.Limit)
	// calls counts the GitHub calls and holds the listener's sweep reports on Dispatch's GitHub
	// rate counter (bus.RedeliveryCalls); nil counts none.
	calls *redeliveryCallCounter
}

// admitScopes are the limits an admit reads: the sweep's own backoff, and the App's limits under
// both of the names main's redelivery command read before an App call (githubapp.AppScope, and
// githubapp.AppIDScope for the configured App). A scheduled sweep on main read the first two only;
// reading the configured App's scope too can only hold a sweep that GitHub would refuse.
func (a redeliveryAuthority) admitScopes() []string {
	scopes := []string{ratelimit.RedeliveryScope(a.hook), githubapp.AppScope}
	if a.appID > 0 {
		scopes = append(scopes, githubapp.AppIDScope(a.appID))
	}
	return scopes
}

func (a redeliveryAuthority) handle(ctx context.Context, request bus.DispatchRedeliveryRequest) (bus.DispatchRedeliveryAnswer, error) {
	answer := bus.DispatchRedeliveryAnswer{}
	if request.Hook != a.hook {
		return answer, errors.New("the request names a different webhook redelivery hook")
	}
	switch request.Operation {
	case bus.RedeliveryAdmit:
		held, found, err := a.limits.InForce(ctx, a.admitScopes()...)
		if err != nil || !found {
			return answer, err
		}
		answer.Held, answer.Wait, answer.Until = true, held.Wait, held.Until
		return answer, nil
	case bus.RedeliveryHold:
		if request.Until.IsZero() {
			return answer, errors.New("the App hold has no deadline")
		}
		// The later of the sweep's wait and GitHub's reset on Dispatch's clock, which main's
		// Dispatch held the App for (redeliver.AppHoldWait).
		wait := redeliver.AppHoldWait(request.Wait, request.Reset, time.Now())
		return answer, recordAppHold(ctx, a.limits, request.Primary, wait, a.report)
	case bus.RedeliveryAttempt:
		return answer, a.recordAttempt(ctx, request)
	case bus.RedeliveryCalls:
		return answer, a.calls.count(ctx, a.hook, request)
	default:
		return answer, errors.New("unknown webhook redelivery operation")
	}
}

// recordAttempt records the listener's sweep's read of GitHub as Dispatch's own loops record theirs
// (githubreads.Finish): the server's log keeps the failure's words in the line of a failed read,
// and GET /healthz reads only the sentence of its kind. A kind this release does not know is read
// as a failure of no known kind.
func (a redeliveryAuthority) recordAttempt(ctx context.Context, request bus.DispatchRedeliveryRequest) error {
	noted, attempt := githubreads.Begin(ctx, githubreads.WebhookRedelivery)
	githubreads.NoteSent(noted)
	if request.Failed {
		kind := githubreads.Kind(request.Kind)
		if (githubreads.Failure{Kind: kind}).Public() == "" {
			kind = ""
		}
		githubreads.NoteFailure(noted, githubreads.OfKind(kind, errors.New(request.Cause)))
	}
	var recorded error
	githubreads.Finish(ctx, attempt, func(ctx context.Context, read githubreads.Read, succeeded bool, failure githubreads.Failure) error {
		recorded = a.attempts.Record(ctx, read, succeeded, failure)
		return recorded
	}, nil)
	return recorded
}

// recordAppHold holds the App's calls in Dispatch's ledger (githubapp.AppScope) for wait on
// Dispatch's clock, under GitHub's primary REST limit or its secondary limit, as Dispatch's App
// client records a limited answer: the whole wait GitHub gave, as main's Dispatch recorded it when
// it ran the sweep (githubapp's recordRESTLimit). A wait that has run out holds nothing. It hands
// report the limit it recorded, for the App's github_rate message (githubapp.AppLimitReport), as
// main's sweep's client reported the limit it recorded; a nil report reports nothing.
func recordAppHold(ctx context.Context, limits *ratelimit.Store, primary bool, wait time.Duration, report func(limitstate.Limit)) error {
	if wait <= 0 {
		return nil
	}
	write, cause := limits.Record, githubrate.CauseSecondaryLimit
	if primary {
		write, cause = limits.RecordRESTPrimary, githubrate.CausePrimaryLimit
	}
	recorded, err := write(ctx, githubapp.AppScope, wait, cause)
	if err != nil {
		return err
	}
	if report != nil {
		report(recorded)
	}
	return nil
}
