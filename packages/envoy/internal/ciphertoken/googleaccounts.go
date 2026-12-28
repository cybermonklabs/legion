package ciphertoken

import (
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
		reader.ServiceAccount, reader.IAMCredentialsURL, reader.HTTP = account, g.IAMCredentialsURL, g.HTTP
		g.readers[account] = reader
	}
	g.mu.Unlock()
	return reader.mint()
}
