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
		received := time.Now()
		if request.Until.IsZero() {
			return answer, errors.New("the App hold has no deadline")
		}
		// For the wait the sweep had left when it sent the hold, less the time since this request
		// came, from when Dispatch records it on the database's clock, as main's Dispatch recorded
		// the wait at the refusal; its end the answer hands back for the sweep to keep (Recorded).
		// The sweep measures the wait as its client read it at the refusal, no longer than
		// GitHub's wait as GitHub's clock reads it where GitHub sent its Date (redeliver's
		// appLimitWait), less the time since the sweep met the limit on its monotonic clock, so no
		// offset between two clocks moves the hold but the clock limit (redeliver.AppHoldEnd): B2,
		// 0 refused App-JWT requests an hour on a correct clock. Where GitHub sent no Date but
		// named an end, or the sweep is of an earlier build that forwards every end GitHub named,
		// until that end plus a second on the database's clock (B2b); and until the end Dispatch
		// recorded for the limit before, where the sweep hands one.
		carried := redeliver.CarriedAppHold{
			Primary: request.Primary, At: request.Start, Until: request.Until, Wait: request.Wait, Measured: received,
		}
		switch {
		case !request.Stated.IsZero():
			carried.End, carried.Wait, carried.Measured = redeliver.AppHoldEnd(request.Stated), 0, time.Time{}
		case !request.Recorded.IsZero():
			carried.End, carried.Wait, carried.Measured = request.Recorded, 0, time.Time{}
		}
		record, err := recordAppHold(ctx, a.limits, carried, a.report)
		answer.Recorded = record.end
		return answer, err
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

// recordAppHold holds the App's calls in Dispatch's ledger (githubapp.AppScope) for an App limit
// the listener's sweep met, under GitHub's primary REST limit or its secondary limit, as Dispatch's
// App client records a limited answer: until carried.End, as a moment held on the database's clock
// (ratelimit.Store.RecordUntil), where the carry hands one (an end a record computed before, or
// the end GitHub named with no Date, redeliver.AppHoldEnd); or else for what is left of
// carried.Wait, from now on the database's clock, as main's Dispatch recorded the wait when it
// ran the sweep (githubapp's recordRESTLimit). What is left is Wait less the time since Measured,
// on this process's monotonic clock, taken as the record begins; the record is bounded by
// githubapp.LimitRecordTimeout, so its statement's now() comes at most that long after, and the
// end at most that long late, never early (F1, redeliver.CarriedAppHold.Wait). Every write keeps a
// later end already recorded. It hands report the limit, for the App's github_rate message
// (githubapp.AppLimitReport), as main's sweep's client reported the limit it recorded at the
// refusal; a nil report reports nothing. Where the row holds, report gets the row, as main's did.
// A limit that has run out is still written, which holds nothing, and report gets it as the sweep
// met it, from its start to its end on the sweep's clock, so that a limit Dispatch learns of late
// keeps the start and end it had at the refusal, where main reported it, and so its hold ID
// (limitstate.HoldOf names a hold by its start); main read them on the database's clock. A limit
// with no start (an earlier build) is reported as begun at its end. For a limit with no End it
// answers the end it recorded on the database's clock, which a limit left owed keeps, so that every
// later record of it holds until that end (redeliver.CarryAppHolds); and for every limit the wait
// the database had left on it at the record (appHoldRecord).
func recordAppHold(ctx context.Context, limits *ratelimit.Store, carried redeliver.CarriedAppHold, report func(limitstate.Limit)) (appHoldRecord, error) {
	cause := githubrate.CauseSecondaryLimit
	if carried.Primary {
		cause = githubrate.CausePrimaryLimit
	}
	ctx, cancel := context.WithTimeout(ctx, githubapp.LimitRecordTimeout)
	defer cancel()
	wait := carried.Wait
	if !carried.Measured.IsZero() {
		wait -= time.Since(carried.Measured)
	}
	var recorded limitstate.Limit
	var err error
	switch {
	case !carried.End.IsZero() && carried.Primary:
		recorded, err = limits.RecordRESTPrimaryUntil(ctx, githubapp.AppScope, carried.End, cause)
	case !carried.End.IsZero():
		recorded, err = limits.RecordUntil(ctx, githubapp.AppScope, carried.End, cause)
	case carried.Primary:
		recorded, err = limits.RecordRESTPrimary(ctx, githubapp.AppScope, wait, cause)
	default:
		recorded, err = limits.Record(ctx, githubapp.AppScope, wait, cause)
	}
	if err != nil {
		return appHoldRecord{}, err
	}
	// The row's end and its wait come from one statement's now() (ratelimit's columns), so the
	// database's now at the record is the one less the other.
	record := appHoldRecord{left: wait}
	if carried.End.IsZero() {
		record.end = recorded.Until
	} else {
		record.left = carried.End.Sub(recorded.Until.Add(-recorded.Wait))
	}
	switch {
	case report == nil:
	case recorded.Wait > 0:
		report(recorded)
	default:
		start := carried.At
		if start.IsZero() || start.After(carried.Until) {
			start = carried.Until
		}
		report(limitstate.Limit{Scope: githubapp.AppScope, Until: carried.Until, StartedAt: start, Cause: cause, RESTOnly: carried.Primary})
	}
	return record, nil
}

// appHoldRecord is what recordAppHold recorded. end is, for a limit with no End, the end it
// recorded on the database's clock; zero for a limit with an End. left is how long the database
// holds the carried limit from its now() at the record: its End less that now, or what was left of
// its Wait as the record began, which a process holds from when its record began, on its own
// monotonic clock (listenerAppHolds.recorded). A later end the row already held holds the App as
// long as it does.
type appHoldRecord struct {
	end  time.Time
	left time.Duration
}
