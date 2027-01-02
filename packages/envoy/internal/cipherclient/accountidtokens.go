package cipherclient

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/ctxlock"
	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/redirects"
)

const idTokenMargin = 5 * time.Minute

// AccountIDTokensConfig names the service account whose Google ID tokens AccountIDTokens mints, the
// audience of each token, the IAM Credentials origin (DefaultIAMCredentialsURL when empty) and the
// HTTP client of the calls (http.DefaultClient when nil).
type AccountIDTokensConfig struct {
	Account           string
	Audience          string
	IAMCredentialsURL string
	HTTP              *http.Client
}

// AccountIDTokens mints the Google ID tokens of one service account for one audience the way an
// account session mints its own for the broker: this machine's own access token calls IAM
// Credentials' generateIdToken on the account. It keeps a token until five minutes before the end
// its exp claim names, and keeps none whose end it cannot read.
type AccountIDTokens struct {
	identity accountIdentity
	now      func() time.Time

	mu    ctxlock.Mutex
	token string
	until time.Time
}

// NewAccountIDTokens refuses a config that names no account or no audience.
func NewAccountIDTokens(cfg AccountIDTokensConfig) (*AccountIDTokens, error) {
	account, audience := strings.TrimSpace(cfg.Account), strings.TrimSpace(cfg.Audience)
	switch {
	case account == "":
		return nil, errors.New("cipherclient: an identity token source names no account")
	case audience == "":
		return nil, errors.New("cipherclient: an identity token source names no audience")
	}
	client := cfg.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	return &AccountIDTokens{
		identity: accountIdentity{account: account, audience: audience, iamURL: cfg.IAMCredentialsURL, http: redirects.Refused(client),
			access: oauth2.ReuseTokenSource(nil, googleidentity.AccessTokenSource())},
		now: time.Now,
	}, nil
}

// Token gives an ID token of the account for the audience: the kept one while it lasts, else a new one.
func (t *AccountIDTokens) Token(ctx context.Context) (string, error) {
	if err := t.mu.LockContext(ctx); err != nil {
		return "", err
	}
	defer t.mu.Unlock()
	if t.token != "" && t.now().Before(t.until) {
		return t.token, nil
	}
	t.token, t.until = "", time.Time{}
	token, _, err := t.identity.Token(ctx)
	if err != nil {
		return "", err
	}
	if end, ok := idTokenEnd(token); ok {
		t.token, t.until = token, end.Add(-idTokenMargin)
	}
	return token, nil
}

func idTokenEnd(token string) (time.Time, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, false
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if json.Unmarshal(payload, &claims) != nil || claims.Exp <= 0 {
		return time.Time{}, false
	}
	return time.Unix(claims.Exp, 0), true
}
