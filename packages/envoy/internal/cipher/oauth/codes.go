package oauth

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"

	"authelia.com/provider/oauth2"
	hoauth2 "authelia.com/provider/oauth2/handler/oauth2"
	"authelia.com/provider/oauth2/token/jose"
	"authelia.com/provider/oauth2/token/jwt"
	"authelia.com/provider/oauth2/x/errorsx"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
)

const userCodeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

func NewUserCode() (string, error) {
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	code := make([]byte, 0, 9)
	for i, b := range raw {
		if i == 4 {
			code = append(code, '-')
		}
		code = append(code, userCodeAlphabet[int(b)%len(userCodeAlphabet)])
	}
	return string(code), nil
}

func NormalizeUserCode(s string) string {
	s = strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(s))
	if len(s) != 8 {
		return s
	}
	return s[:4] + "-" + s[4:]
}

type codeStrategy struct {
	*hoauth2.HMACCoreStrategy
	store           *oauthstore.Store
	accessTokenNow  func() time.Time
	testNewUserCode func() (string, error)
}

func (s *codeStrategy) ValidateAccessToken(ctx context.Context, request oauth2.Requester, token string) error {
	if s.accessTokenNow == nil {
		return s.HMACCoreStrategy.ValidateAccessToken(ctx, request, token)
	}
	var expiry time.Time
	switch session := request.GetSession().(type) {
	case *oauth2.DefaultSession:
		expiry = session.ExpiresAt[oauth2.AccessToken]
	case *oauthstore.ExchangeSession:
		expiry = session.ExpiresAt[oauth2.AccessToken]
	default:
		expiry = session.GetExpiresAt(oauth2.AccessToken)
	}
	if expiry.IsZero() {
		expiry = request.GetRequestedAt().Add(s.Config.GetAccessTokenLifespan(ctx))
	}
	if expiry.Before(s.accessTokenNow().UTC()) {
		return errorsx.WithStack(oauth2.ErrTokenExpired.WithHintf("Access Token expired at '%s'.", expiry))
	}
	return s.Enigma.Validate(ctx, token)
}

var errNoJWT = errors.New("oauth: the broker's OAuth provider issues no JSON Web Tokens")

func (s *codeStrategy) Encode(context.Context, jwt.Claims, ...jwt.StrategyOpt) (string, string, error) {
	return "", "", errNoJWT
}

func (s *codeStrategy) Decrypt(context.Context, string, ...jwt.StrategyOpt) (string, string, *jose.JSONWebEncryption, error) {
	return "", "", nil, errNoJWT
}

func (s *codeStrategy) Decode(context.Context, string, ...jwt.StrategyOpt) (*jwt.Token, error) {
	return nil, errNoJWT
}

func (s *codeStrategy) Validate(context.Context, *jwt.Token, ...jwt.StrategyOpt) error {
	return errNoJWT
}

const userCodeAttempts = 8

func (s *codeStrategy) GenerateRFC8628UserCode(ctx context.Context) (string, string, error) {
	generate := NewUserCode
	if s.testNewUserCode != nil {
		generate = s.testNewUserCode
	}
	for range userCodeAttempts {
		code, err := generate()
		if err != nil {
			return "", "", err
		}
		signatures, err := s.userCodeSignatures(ctx, code)
		if err != nil {
			return "", "", err
		}
		free, err := s.store.ReserveUserCode(ctx, code, signatures)
		if err != nil {
			return "", "", err
		}
		if !free {
			continue
		}
		signature, err := s.RFC8628UserCodeSignature(ctx, code)
		if err != nil {
			return "", "", err
		}
		return code, signature, nil
	}
	return "", "", fmt.Errorf("oauth: each of %d user codes drawn in a row is already held by a stored device code, so the device authorization is refused rather than drawing more", userCodeAttempts)
}
