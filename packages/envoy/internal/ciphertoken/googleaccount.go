package ciphertoken

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/redirects"
)

const GoogleAccountMintTimeout = 10 * time.Second

type GoogleAccount struct {
	Audience          string
	ServiceAccount    string
	IAMCredentialsURL string
	HTTP              *http.Client
	MintTimeout       time.Duration

	metadataToken func(context.Context, string) (string, error)

	heldToken
	flight     singleflight.Group
	accessOnce sync.Once
	access     oauth2.TokenSource
}

func NewGoogleAccount(audience string) *GoogleAccount {
	return &GoogleAccount{Audience: audience, MintTimeout: GoogleAccountMintTimeout}
}

func (g *GoogleAccount) Read() (string, error) {
	return g.ReadContext(context.Background())
}

// ReadContext returns the held identity token, or the token of the one read that every caller
// waiting for it shares. A caller whose ctx ends stops waiting, and the read goes on for the others.
func (g *GoogleAccount) ReadContext(ctx context.Context) (string, error) {
	if token, held := g.current(); held {
		return token, nil
	}
	flight := g.flight.DoChan(g.Audience, func() (any, error) { return g.renew() })
	select {
	case answer := <-flight:
		if answer.Err != nil {
			return "", answer.Err
		}
		return answer.Val.(string), nil
	case <-ctx.Done():
		return "", fmt.Errorf("brokertoken: wait for the Google identity token for %s: %w", g.Audience, ctx.Err())
	}
}

func (g *GoogleAccount) renew() (string, error) {
	if token, held := g.current(); held {
		return token, nil
	}
	token, err := g.read()
	if err != nil {
		return "", err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.keepLocked(token); err != nil {
		return "", fmt.Errorf("brokertoken: read the Google identity token for %s: %w", g.Audience, err)
	}
	return token, nil
}

func (g *GoogleAccount) read() (string, error) {
	if g.ServiceAccount != "" {
		return g.mint()
	}
	read := g.metadataToken
	if read == nil {
		read = googleidentity.Token
	}
	token, err := read(context.Background(), g.Audience)
	if err != nil {
		return "", fmt.Errorf("brokertoken: read this machine's Google identity token for %s: %w", g.Audience, err)
	}
	return token, nil
}

func (g *GoogleAccount) mint() (string, error) {
	token, err := g.generateIDToken()
	if err != nil {
		return "", fmt.Errorf("brokertoken: mint the Google identity token of %s for %s at IAM Service Account Credentials: %w", g.ServiceAccount, g.Audience, err)
	}
	return token, nil
}

func (g *GoogleAccount) generateIDToken() (string, error) {
	bound := g.MintTimeout
	if bound <= 0 {
		bound = GoogleAccountMintTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	g.accessOnce.Do(func() { g.access = cipherclient.MachineAccess() })
	identity := &cipherclient.AccountIdentity{
		Account: g.ServiceAccount, Audience: g.Audience, IAMCredentialsURL: g.IAMCredentialsURL,
		HTTP: redirects.Refused(cmp.Or(g.HTTP, http.DefaultClient)), Access: g.access,
	}
	token, _, err := identity.Token(ctx)
	return token, err
}
