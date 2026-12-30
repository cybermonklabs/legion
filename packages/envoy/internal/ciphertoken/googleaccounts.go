package ciphertoken

import (
	"context"
	"errors"
	"net/http"
	"sync"
)

type GoogleAccounts struct {
	Audience          string
	IAMCredentialsURL string
	HTTP              *http.Client

	mu      sync.Mutex
	readers map[string]*GoogleAccount
}

var errNoAccount = errors.New("no service account to read the identity token of")

func (g *GoogleAccounts) Read(account string) (string, error) {
	return g.ReadWith(context.Background(), g.HTTP, account)
}

// ReadWith mints the account's identity token with the caller's request context and HTTP client.
func (g *GoogleAccounts) ReadWith(ctx context.Context, client *http.Client, account string) (string, error) {
	if account == "" {
		return "", errNoAccount
	}
	g.mu.Lock()
	reader, ok := g.readers[account]
	if !ok {
		if g.readers == nil {
			g.readers = map[string]*GoogleAccount{}
		}
		reader = NewGoogleAccount(g.Audience)
		reader.ServiceAccount, reader.IAMCredentialsURL = account, g.IAMCredentialsURL
		g.readers[account] = reader
	}
	g.mu.Unlock()
	return reader.mint(ctx, client)
}
