package cipherclient

import (
	"context"
	"fmt"
	"net/http"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/googleidentity"
)

// AccountIdentity is the Google identity token of the service account Account for Audience, with
// its email, that IAM Credentials' generateIdToken at IAMCredentialsURL (empty:
// DefaultIAMCredentialsURL) mints when Access, this machine's own access token, asks for it. It is
// the one place a named account's identity token is minted: an account session trades it at the
// broker, and ciphertoken.GoogleAccount holds it for a service that presents it.
type AccountIdentity struct {
	Account           string
	Audience          string
	IAMCredentialsURL string
	HTTP              *http.Client
	Access            oauth2.TokenSource
}

// MachineAccess is this machine's own access token as its metadata server gives it, held until it
// nears its expiry: the credential an AccountIdentity spends.
func MachineAccess() oauth2.TokenSource {
	return oauth2.ReuseTokenSource(nil, googleidentity.AccessTokenSource())
}

// Token mints the identity token. Both the read of the access token and the mint end with ctx.
func (a *AccountIdentity) Token(ctx context.Context) (string, string, error) {
	access, err := a.accessToken(ctx)
	if err != nil {
		return "", "", fmt.Errorf("read this machine's own access token, which mints the identity token of %s: %w", a.Account, err)
	}
	token, err := generateIDToken(ctx, a.HTTP, a.IAMCredentialsURL, a.Account, a.Account, a.Audience, access)
	if err != nil {
		return "", "", err
	}
	return token, oauthwire.SubjectTokenTypeGoogle, nil
}

// Describe names the account whose identity token Token mints.
func (a *AccountIdentity) Describe() string {
	return "the Google identity token of " + a.Account
}

func (a *AccountIdentity) accessToken(ctx context.Context) (string, error) {
	type answer struct {
		token *oauth2.Token
		err   error
	}
	answered := make(chan answer, 1)
	go func() {
		token, err := a.Access.Token()
		answered <- answer{token, err}
	}()
	select {
	case got := <-answered:
		if got.err != nil {
			return "", got.err
		}
		return got.token.AccessToken, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}
