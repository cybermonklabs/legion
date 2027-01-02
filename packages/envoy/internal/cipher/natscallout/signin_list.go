package natscallout

import (
	"context"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/signinlist"
)

// onTheSignInList refuses a session of which a record stands on the sign-in service's list of ends, and each
// session while the list does not count as read. A session that gets in is out again once that time is over,
// so one that nobody can end any more does not stay.
func onTheSignInList(ctx context.Context, deps Deps, req Request, answer oauthwire.Introspection, decision Decision) (Decision, error) {
	if deps.SignInList == nil {
		return decision, nil
	}
	standing, err := signInStanding(ctx, deps, sessionRecords(answer, ""))
	switch {
	case err != nil:
		return Decision{}, refuse(labelLoginDatabase, "whether the sign-in service has ended this session's sign-in cannot be read").because(err)
	case standing.Ended:
		return Decision{}, refuse(labelSignInEnded, "sign-in ended: the sign-in service has ended the token, or what it rests on")
	case standing.Left <= 0:
		return Decision{}, refuse(labelSignInListOld, "sign-in unchecked: the sign-in service has not confirmed its list of ends in the last ten minutes, or the list does not go on from where it was applied")
	}
	until := req.Received.Add(standing.Left)
	if token := decision.Expires.Add(-signinlist.Margin); token.Before(until) {
		until = token
	}
	if !until.After(req.Received) {
		return Decision{}, refuse(labelTokenNotLive, "the login has no time left")
	}
	decision.Expires = until
	return decision, nil
}

// endedOnTheSignInList is for a login by a platform's token, which does not rest on a sign-in at the service.
// So it does not ask whether the list counts as read.
func endedOnTheSignInList(ctx context.Context, deps Deps, records []record) (ended bool, unread error) {
	if deps.SignInList == nil {
		return false, nil
	}
	standing, err := signInStanding(ctx, deps, records)
	return standing.Ended && err == nil, err
}

func signInStanding(ctx context.Context, deps Deps, records []record) (signinlist.Standing, error) {
	asked := make([]signinlist.Record, len(records))
	for i, one := range records {
		asked[i] = signinlist.Record{Kind: one.kind, ID: one.id}
	}
	ctx, cancel := deps.clock().WithTimeout(ctx, endLimit)
	defer cancel()
	reading := deps.Metrics.Reading(ctx, ReadEnd)
	standing, err := deps.SignInList(ctx, asked)
	reading(ReadOK, err)
	return standing, err
}
