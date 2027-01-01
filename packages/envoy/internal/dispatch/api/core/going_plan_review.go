package core

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

func (s *Server) OwnGoingSignInStands(ctx context.Context, q Queryer, signIn GoingGrant) error {
	defer AuthTimeOf(ctx).Span()()
	return s.GoingSignInStands(ctx, q, signIn, true, CurrentGoingMembership)
}

// ConfirmGoingSignInOn checks, before a person's review or Undo commits, that the sign-in the request came
// with still stands, and refuses the request as its start would where it does not.
func (s *Server) ConfirmGoingSignInOn(ctx context.Context, q Queryer, grant GoingGrant) error {
	if grant.Kind == GoingGrantSignIn {
		if err := s.OwnGoingSignInStands(ctx, q, grant); err != nil {
			return endedSignInRefusal(err)
		}
	}
	return nil
}

func endedSignInRefusal(err error) error {
	switch {
	case errors.Is(err, identity.ErrSignInUnavailable):
		code, message := identity.Refusal(err)
		return Errorf(code, "%s", message)
	case GoingApprovalDenied(err):
		return Errorf(apicode.NoIdentity, "your sign-in ended, so this write was not saved; sign in again")
	}
	return err
}
