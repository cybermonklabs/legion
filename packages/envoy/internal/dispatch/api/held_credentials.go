package api

// held_credentials.go is how a credential's check reads whether its person is held: Google
// refused their sign-in, no refresh confirmed them in 24 hours, their stored refresh token does not
// open, or another Google account signed in to their address while the earlier account's access
// lasts (identity.HoldRule). A held person's personal token and broker token are refused 401
// MEMBERSHIP_HELD, their open sockets close, and they decide no machine login; a hold revokes
// nothing, so each credential works again once the hold ends.

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

// personRowColumns is what a credential's check reads of its person's people row
// (identity.RowFacts), people being that row on the nullable side of a left join: the recorded
// hold, whether another account's sign-in recorded it, whether a refresh token is stored, the
// confirmation's age, and the read's time, the last two on the database's clock. A stored token is
// not opened here: only Standing tells one that does not open (identity.RowFacts.Unopenable).
const personRowColumns = `coalesce(people.held_since > people.signed_in_at, false),
	coalesce(people.held_earlier_sub, '') <> '', people.refresh_token is not null,
	coalesce(now() - people.confirmed_at, interval '0'), now()`

// personRowFacts reads email's people row as a credential's check reads it (personRowColumns), the
// address spelled as people.email holds it. An address with no row reads as no hold and no token.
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

// holdsPeople is whether this server holds anyone: it has a standing reader (Deps.Standing) whose
// sign-in rule holds people. A check that reads its person's row itself decides from it under
// this, as Standing's own first step does (identity.DecideFromRow), and reads no recorded hold where
// it is false.
func (s *server) holdsPeople() bool {
	if s.deps.Standing == nil {
		return false
	}
	rule, says := s.deps.Standing.(interface{ Holds() bool })
	return !says || rule.Holds()
}

// personHold is whether email's person is held, from facts, what a credential's check read of
// their people row: decided from those facts where they can say (identity.DecideFromRow, under
// holdsPeople), and asked of Standing only where a refresh must answer, for a confirmation older
// than identity.MembershipMaxAge. A failure to read it is 503 IDENTITY_UNAVAILABLE, never not held.
func (s *server) personHold(ctx context.Context, email string, facts identity.RowFacts) (identity.Standing, error) {
	if answer, decided := identity.DecideFromRow(s.holdsPeople(), facts); decided {
		return answer, nil
	}
	answer, err := s.standing(ctx, email)
	if err != nil {
		return identity.Standing{}, identityUnavailable(err)
	}
	return answer, nil
}

// recordedHold reads or reuses the hold an address records, without refreshing Google.
// The same cache's ForgetLogin invalidates the hold on this process after a hold write.
func (s *server) recordedHold(ctx context.Context, email string) (identity.Standing, error) {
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

// heldRefusal is the 401 MEMBERSHIP_HELD a credential of email's person gets while standing holds
// them, in the words of what ends the hold: an operator's end of the earlier account's access and
// a new sign-in, after another Google account's sign-in to the address; the next confirmation,
// under the 24-hour rule; and a sign-in to Dispatch, for every other hold.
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

// identityUnavailable is the 503 IDENTITY_UNAVAILABLE a credential gets while whether its person
// is held cannot be read. The answer carries no cause, so the line carries it.
func identityUnavailable(err error) *apiError {
	slog.Warn("dispatch: whether a credential's person is held could not be read; the request is refused", "error", err)
	return errorf(apicode.IdentityUnavailable, "whether this token's owner is still confirmed by Google cannot be read now; try again in a minute")
}
