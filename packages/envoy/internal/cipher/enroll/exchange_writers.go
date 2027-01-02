package enroll

import (
	"context"
	"errors"
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
)

func (s *Service) MachineCredentials() oauth.MachineCredentials {
	return func(ctx context.Context, cred oauth.MachineCredential) (string, error) {
		tx, ok := oauthstore.TxFrom(ctx)
		if !ok {
			return "", errors.New("broker: a machine's launcher credential is minted in the exchange's transaction")
		}
		id, err := s.IssueTokenLoginTx(ctx, tx, TokenLogin{
			Subject:      cred.Subject,
			Service:      cred.Service,
			Host:         cred.Host,
			Operator:     cred.Operator,
			TokenExpires: cred.Expires,
			Thumbprint:   cred.Thumbprint,
			JWK:          cred.JWK,
			Expires:      cred.Expires,
		})
		if KeyHeld(err) {
			return "", fmt.Errorf("%w: %v", oauth.ErrMachineKeyTaken, err)
		}
		if errors.Is(err, ErrKeyBindsReadToken) {
			return "", fmt.Errorf("%w: %v", oauth.ErrMachineKeyBindsReadToken, err)
		}
		if err != nil {
			return "", err
		}
		return id.String(), nil
	}
}

func (s *Service) PersonSignIns(endUnrecorded bool) oauth.PersonSignIns {
	return func(ctx context.Context, in oauth.PersonSignIn) (oauth.SignInState, error) {
		tx, ok := oauthstore.TxFrom(ctx)
		if !ok {
			return oauth.SignInState{}, errors.New("broker: a person's sign-in is recorded in the exchange's transaction")
		}
		state, err := s.RecordPersonSignIn(ctx, tx, store.SignInTrade{
			Person: in.Person, Thumbprint: in.Thumbprint, MachineAccount: in.Machine,
			Account:       store.IssuerSubject{Issuer: in.Issuer, Subject: in.Subject},
			EndUnrecorded: endUnrecorded,
			AskApprove:    in.AskApprove,
			NewCode:       oauth.NewUserCode,
		}, in.CredentialSubject)
		switch {
		case errors.Is(err, store.ErrSubjectReplaced):
			return oauth.SignInState{}, fmt.Errorf("%w: %v", oauth.ErrSignInSubjectReplaced, err)
		case errors.Is(err, store.ErrSignInRevoked):
			return oauth.SignInState{}, fmt.Errorf("%w: %v", oauth.ErrSignInRevoked, err)
		case errors.Is(err, store.ErrSignInMachineChanged):
			return oauth.SignInState{}, fmt.Errorf("%w: %v", oauth.ErrSignInMachineChanged, err)
		case errors.Is(err, store.ErrSignInSubjectChanged):
			return oauth.SignInState{}, fmt.Errorf("%w: %v", oauth.ErrSignInSubjectChanged, err)
		case errors.Is(err, store.ErrApproveNeedsNewSignIn):
			return oauth.SignInState{}, fmt.Errorf("%w: %v", oauth.ErrApproveNeedsNewSignIn, err)
		case err != nil:
			return oauth.SignInState{}, err
		}
		answer := oauth.SignInState{Approve: state.Approve}
		if state.Request != nil {
			answer.Request = &oauth.ApproveRequest{State: state.Request.State}
			if state.Request.Code != "" {
				answer.Request.Code = state.Request.Code
				answer.Request.ExpiresAt = state.Request.ExpiresAt
			}
		}
		return answer, nil
	}
}
