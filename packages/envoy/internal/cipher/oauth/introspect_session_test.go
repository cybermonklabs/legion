package oauth

import (
	"context"
	"reflect"
	"testing"

	"authelia.com/provider/oauth2"
	"authelia.com/provider/oauth2/compose"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/testpool"
)

// sessionTestReader is the reader this file's test reads a token back as. The library's check
// below answers a session that records no binding, so any reader reads it.
var sessionTestReader = identity.Account{Kind: "kubernetes", Address: "system:serviceaccount:example-ns:example-reader"}

// checkedIntrospection supplies the library's successful token check with a session shape the
// database hydrator normally repairs. The provider's HMAC check still verifies a real token.
// This exercises the early active return without changing production storage or its validation.
type checkedIntrospection struct {
	oauth2.Provider
	request oauth2.AccessRequester
}

func (c checkedIntrospection) IntrospectToken(context.Context, string, oauth2.TokenUse, oauth2.Session, ...string) (oauth2.TokenUse, oauth2.AccessRequester, error) {
	return oauth2.AccessToken, c.request, nil
}

// TestAnActiveAnswerWithoutAReadableSessionHasZeroValidity runs on a store with a real ring, since
// Introspect pins the ring before the library checks the token, and the strategy that minted the
// token reads the same ring through the same context-backed getters.
func TestAnActiveAnswerWithoutAReadableSessionHasZeroValidity(t *testing.T) {
	t.Parallel()
	pool, err := testpool.NewPool(t.Context(), storetest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	store := oauthstore.New(pool)
	if _, err := store.Secret(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, err := store.PinIssuer(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	strategy := &codeStrategy{HMACCoreStrategy: compose.NewOAuth2HMACStrategy(&issuerConfig{&oauth2.Config{}}), store: store}
	token, _, err := strategy.GenerateAccessToken(ctx, nil)
	if err != nil {
		t.Fatal("generate a token for the library's successful check")
	}
	for _, row := range []struct {
		name    string
		session oauth2.Session
	}{
		{"a default session rather than an exchange session", &oauth2.DefaultSession{}},
		{"an exchange session with no default session", &oauthstore.ExchangeSession{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			request := oauth2.NewAccessRequest(row.session)
			request.Client = &oauth2.DefaultClient{ID: oauthwire.ExchangeClientID}
			request.GrantedScope = oauth2.Arguments{"example"}
			provider := &Provider{strategy: strategy, store: store, oauth: checkedIntrospection{request: request}}
			answer, err := provider.IntrospectAs(t.Context(), token, sessionTestReader)
			want := oauthwire.Introspection{Active: true, ClientID: oauthwire.ExchangeClientID, Scope: "example", ValidFor: new(int64(0))}
			if err != nil || !reflect.DeepEqual(answer, want) {
				t.Fatalf("a successful library check with %s = %+v, %v, want %+v: no readable expiry can authorize a duration", row.name, answer, err, want)
			}
		})
	}
}
