package oauth

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"

	hoauth2 "authelia.com/provider/oauth2/handler/oauth2"
	"authelia.com/provider/oauth2/token/jose"
	"authelia.com/provider/oauth2/token/jwt"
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

func (s *codeStrategy) GenerateRFC8628UserCode(ctx context.Context) (string, string, error) {
	code, err := NewUserCode()
	if err != nil {
		return "", "", err
	}
	signature, err := s.RFC8628UserCodeSignature(ctx, code)
	if err != nil {
		return "", "", err
	}
	return code, signature, nil
}
