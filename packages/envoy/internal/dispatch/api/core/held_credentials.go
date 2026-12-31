package core

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

const personRowHoldColumns = `coalesce(people.held_since > people.signed_in_at, false),
	coalesce(people.held_earlier_sub, '') <> '', people.refresh_token is not null`

const PersonRowColumns = personRowHoldColumns + `, coalesce(now() - people.confirmed_at, interval '0'), now()`

func (s *Server) PersonRowFacts(ctx context.Context, email string) (identity.RowFacts, error) {
	return personRowFactsOn(ctx, s.Deps.Store.Pool, email)
}

func personRowFactsOn(ctx context.Context, q Queryer, email string) (identity.RowFacts, error) {
	var facts identity.RowFacts
	if err := q.QueryRow(ctx, `select `+PersonRowColumns+` from (select) as asked left join people on people.email = $1`, email).
		Scan(&facts.Held, &facts.EarlierAccount, &facts.TokenStored, &facts.ConfirmedAge, &facts.ReadAt); err != nil {
		return identity.RowFacts{}, fmt.Errorf("read the people row of a credential's person: %w", err)
	}
	return facts, nil
}

func (s *Server) HoldsPeople() bool {
	if s.Deps.Standing == nil {
		return false
	}
	rule, says := s.Deps.Standing.(interface{ Holds() bool })
	return !says || rule.Holds()
}

func (s *Server) PersonHold(ctx context.Context, email string, facts identity.RowFacts) (identity.Standing, error) {
	if answer, decided := identity.DecideFromRow(s.HoldsPeople(), facts); decided {
		return answer, nil
	}
	answer, err := s.Standing(ctx, email)
	if err != nil {
		return identity.Standing{}, IdentityUnavailable(err)
	}
	return answer, nil
}

func (s *Server) recordedHold(ctx context.Context, email string) (identity.Standing, error) {
	if !s.HoldsPeople() {
		return identity.Standing{}, nil
	}
	recorded, err := s.Deps.IdentityCache.JoinHold(ctx, email, func(ctx context.Context) (identity.Standing, error) {
		facts, err := s.PersonRowFacts(ctx, email)
		if err != nil {
			return identity.Standing{}, err
		}
		recorded, _ := identity.DecideFromRow(true, identity.RowFacts{Held: facts.Held, EarlierAccount: facts.EarlierAccount, ReadAt: facts.ReadAt})
		return recorded, nil
	})
	if err != nil {
		return identity.Standing{}, IdentityUnavailable(err)
	}
	return recorded, nil
}

func PersonHeldRefusal(email string, Standing identity.Standing) *apicode.Refused {
	switch Standing.Rule {
	case identity.RuleEarlierAccount:
		return Errorf(apicode.MembershipHeld,
			"another Google account signed in to %s while the earlier account's personal tokens, machine logins or broker access still work; an operator ends them (Dispatch's operator guide, 'When another Google account takes an address'), then the new account signs in again", email)
	case identity.RuleGrace:
		return Errorf(apicode.MembershipHeld, "no refresh confirmed this token's owner in 24 hours; the token works again at the next confirmation")
	}
	return Errorf(apicode.MembershipHeld,
		"this token's owner must sign in to Dispatch again: Google no longer confirms their sign-in, so the token is held until they do")
}

func IdentityUnavailable(err error) *apicode.Refused {
	slog.Warn("dispatch: whether a credential's person is held could not be read; the request is refused", "error", err)
	return Errorf(apicode.IdentityUnavailable, "whether this token's owner is still confirmed by Google cannot be read now; try again in a minute")
}
