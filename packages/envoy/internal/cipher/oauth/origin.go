package oauth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"authelia.com/provider/oauth2"

	"github.com/sjawhar/envoy/internal/awsoidc"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
)

func (p *Provider) platformOrigin(tokenType string, token map[string]any) (oauthstore.Origin, error) {
	switch tokenType {
	case oauthwire.SubjectTokenTypeKubernetes:
		kubernetes, _ := token["kubernetes.io"].(map[string]any)
		pod, _ := kubernetes["pod"].(map[string]any)
		uid, _ := pod["uid"].(string)
		return oauthstore.Origin{Pod: uid}, nil
	case oauthwire.SubjectTokenTypeGoogle, oauthwire.ActorTokenTypeMachine:
		issued, err := p.googleTokenTimes(token)
		if err != nil {
			return oauthstore.Origin{}, err
		}
		account, _ := token["email"].(string)
		if account == "" {
			return oauthstore.Origin{}, errors.New("the token names no account (email)")
		}
		return oauthstore.Origin{Account: account, Issued: issued.Unix()}, nil
	case oauthwire.SubjectTokenTypeAWS:
		role, err := awsoidc.RoleFromVerifiedClaims(token)
		if err != nil {
			return oauthstore.Origin{}, err
		}
		return oauthstore.Origin{Account: role.ARN, Issued: role.IssuedAt.Unix()}, nil
	case oauthwire.SubjectTokenTypePerson:
		return oauthstore.Origin{Own: oauthstore.OwnSignIn}, nil
	case oauthwire.SubjectTokenTypeGitHub, oauthwire.SubjectTokenTypeJWT:
		return oauthstore.Origin{Own: oauthstore.OwnWorkload}, nil
	}
	return oauthstore.Origin{}, fmt.Errorf("the token type %s names no pod, no account and no authority of its own", tokenType)
}

func (p *Provider) googleTokenTimes(token map[string]any) (issued time.Time, err error) {
	issued, named := numericDate(token, "iat")
	if !named {
		return time.Time{}, errors.New("the Google token names no issue time (iat)")
	}
	expires, named := numericDate(token, "exp")
	if !named {
		return time.Time{}, errors.New("the Google token names no expiry (exp)")
	}
	if issued.After(time.Now().Add(p.proofSkew)) {
		return time.Time{}, errors.New("the Google token's issue time (iat) is still to come")
	}
	if lives := expires.Sub(issued); lives > serviceends.GoogleTokenLife+p.proofSkew {
		return time.Time{}, fmt.Errorf("the Google token lives %s from its issue, and Google issues tokens for %s at most", lives, serviceends.GoogleTokenLife)
	}
	return issued, nil
}

const serviceEndedRefused = "The operator has ended the pod or the account that this trade comes from: trade from another pod, or with a token that was made since."

func (p *Provider) admitTrade(ctx context.Context, subjectTokenType string, session *oauthstore.ExchangeSession) error {
	origins := []serviceends.Origin{session.Origin.Platform()}
	if tt, _, _ := p.exchange.Registry.TokenType(subjectTokenType); tt.Actor != "" {
		acting, err := p.platformOrigin(tt.Actor, session.GetActorToken())
		if err != nil {
			return oauth2.ErrInvalidRequest.WithHintf("The actor token was refused: %s.", err).WithWrap(err).WithDebugError(err)
		}
		origins = append(origins, acting.Platform())
	}
	if err := p.store.Admit(ctx, origins...); err != nil {
		return refusedByEnd(err)
	}
	return nil
}

// refusedByEnd is the answer to a trade that err kept from being stored: a refusal where that is an end.
func refusedByEnd(err error) error {
	if errors.Is(err, serviceends.ErrEnded) {
		return refusedGrant(causeServiceEnded, oauth2.ErrInvalidGrant.WithHint(serviceEndedRefused).WithWrap(err).WithDebugError(err))
	}
	return oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
}
