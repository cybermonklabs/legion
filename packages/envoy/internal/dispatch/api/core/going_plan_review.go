package core

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

func (s *Server) OwnGoingSignInStands(ctx context.Context, q Queryer, signIn GoingGrant) error {
	defer AuthTimeOf(ctx).Span()()
	return s.GoingSignInStands(ctx, q, signIn, true, CurrentGoingHold, CurrentGoingMembership)
}

func (s *Server) ConfirmGoingSignInOn(ctx context.Context, q Queryer, grant GoingGrant) error {
	if grant.Kind == GoingGrantSignIn {
		if err := s.OwnGoingSignInStands(ctx, q, grant); err != nil {
			return EndedSignInRefusal(err, "your sign-in ended")
		}
	}
	return nil
}

// endedSignInRefusal refuses the plan with message where err, from a check of a credential, says that the
// credential no longer stands or that its sign-in has to be confirmed first. Any other err is a check that
// failed, which says nothing about the credential, so a retry has to run it again.
func EndedSignInRefusal(err error, message string) error {
	if goingApprovalDenied(err) || errors.Is(err, identity.ErrSignInUnavailable) {
		return Errorf(apicode.GoingPlanChanged, "%s", message)
	}
	return err
}

func goingRowRefusal(code, message string) json.RawMessage {
	body, _ := json.Marshal(struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}{code, message})
	return body
}
