package api

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

const personRowHoldColumns = `coalesce(people.held_since > people.signed_in_at, false),
	coalesce(people.held_earlier_sub, '') <> '', people.refresh_token is not null`

const personRowColumns = personRowHoldColumns + `, coalesce(now() - people.confirmed_at, interval '0'), now()`

func (s *server) personRowFacts(ctx context.Context, email string) (identity.RowFacts, error) {
	return personRowFactsOn(ctx, s.deps.Store.Pool, email)
}

func personRowFactsOn(ctx context.Context, q queryer, email string) (identity.RowFacts, error) {
	var facts identity.RowFacts
	if err := q.QueryRow(ctx, `select `+personRowColumns+` from (select) as asked left join people on people.email = $1`, email).
		Scan(&facts.Held, &facts.EarlierAccount, &facts.TokenStored, &facts.ConfirmedAge, &facts.ReadAt); err != nil {
		return identity.RowFacts{}, fmt.Errorf("read the people row of a credential's person: %w", err)
	}
	return facts, nil
}

func (s *server) holdsPeople() bool {
	if s.deps.Standing == nil {
		return false
	}
	rule, says := s.deps.Standing.(interface{ Holds() bool })
	return !says || rule.Holds()
}

// CONTROL ONLY, never merged: the hold check skips this one route, so the walk of every route
// with a held caller (held_route_walk_test.go) must fail and name it.
const holdSkippedRoute = "GET /api/v2/issues/{key}/runs/{run}/report"

func holdSkipped(ctx context.Context) bool {
	route, mounted := mountedRoute(ctx)
	return mounted && route.Method+" "+route.Pattern == holdSkippedRoute
}

func (s *server) personHold(ctx context.Context, email string, facts identity.RowFacts) (identity.Standing, error) {
	if holdSkipped(ctx) {
		return identity.Standing{}, nil
	}
	if answer, decided := identity.DecideFromRow(s.holdsPeople(), facts); decided {
		return answer, nil
	}
	answer, err := s.standing(ctx, email)
	if err != nil {
		return identity.Standing{}, identityUnavailable(err)
	}
	return answer, nil
}

func (s *server) recordedHold(ctx context.Context, email string) (identity.Standing, error) {
	if holdSkipped(ctx) {
		return identity.Standing{}, nil
	}
	if !s.holdsPeople() {
		return identity.Standing{}, nil
	}
	recorded, err := s.deps.IdentityCache.JoinHold(ctx, email, func(ctx context.Context) (identity.Standing, error) {
		facts, err := s.personRowFacts(ctx, email)
		if err != nil {
			return identity.Standing{}, err
		}
		recorded, _ := identity.DecideFromRow(true, identity.RowFacts{Held: facts.Held, EarlierAccount: facts.EarlierAccount, ReadAt: facts.ReadAt})
		return recorded, nil
	})
	if err != nil {
		return identity.Standing{}, identityUnavailable(err)
	}
	return recorded, nil
}

func heldRefusal(email string, standing identity.Standing) *apiError {
	switch standing.Rule {
	case identity.RuleEarlierAccount:
		return errorf(apicode.MembershipHeld,
			"another Google account signed in to %s while the earlier account's personal tokens, machine logins or broker access still work; an operator ends them (Dispatch's operator guide, 'When another Google account takes an address'), then the new account signs in again", email)
	case identity.RuleGrace:
		return errorf(apicode.MembershipHeld, "no refresh confirmed this token's owner in 24 hours; the token works again at the next confirmation")
	}
	return errorf(apicode.MembershipHeld,
		"this token's owner must sign in to Dispatch again: Google no longer confirms their sign-in, so the token is held until they do")
}

func identityUnavailable(err error) *apiError {
	slog.Warn("dispatch: whether a credential's person is held could not be read; the request is refused", "error", err)
	return errorf(apicode.IdentityUnavailable, "whether this token's owner is still confirmed by Google cannot be read now; try again in a minute")
}
