package oauth

import (
	"context"
	"net/http"
	"net/url"

	"authelia.com/provider/oauth2"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

const authMethodNone = "none"

type exchangeClientAuth struct {
	store    *oauthstore.Store
	delegate oauth2.ClientAuthenticationStrategy
}

func newExchangeClientAuth(store *oauthstore.Store, config *oauth2.Config) *exchangeClientAuth {
	return &exchangeClientAuth{
		store:    store,
		delegate: &oauth2.DefaultClientAuthenticationStrategy{Store: store, Config: config},
	}
}

func (s *exchangeClientAuth) AuthenticateClient(ctx context.Context, r *http.Request, form url.Values, strategy oauth2.EndpointClientAuthStrategy) (oauth2.Client, string, error) {
	if !credentialLessExchange(r, form) && !credentialLessRevocation(r, form, strategy) {
		return s.delegate.AuthenticateClient(ctx, r, form, strategy)
	}
	client, err := s.store.GetClient(ctx, oauthwire.ExchangeClientID)
	if err != nil {
		return nil, "", oauth2.ErrInvalidClient.WithWrap(err).WithDebugError(err)
	}
	return client, authMethodNone, nil
}

func credentialLessExchange(r *http.Request, form url.Values) bool {
	return form.Get("grant_type") == string(oauth2.GrantTypeTokenExchange) && namesTheExchangeClientWithoutCredential(r, form)
}

func credentialLessRevocation(r *http.Request, form url.Values, strategy oauth2.EndpointClientAuthStrategy) bool {
	if _, ok := strategy.(*oauth2.RevocationEndpointClientAuthStrategy); !ok {
		return false
	}
	return namesTheExchangeClientWithoutCredential(r, form)
}

func namesTheExchangeClientWithoutCredential(r *http.Request, form url.Values) bool {
	if r == nil || r.Header.Get("Authorization") != "" {
		return false
	}
	if form.Get("client_id") != oauthwire.ExchangeClientID {
		return false
	}
	return form.Get("client_secret") == "" && form.Get("client_assertion") == "" && form.Get("client_assertion_type") == ""
}
