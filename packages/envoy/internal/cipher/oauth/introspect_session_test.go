package oauth

import (
	"bytes"
	"context"
	"reflect"
	"testing"

	"authelia.com/provider/oauth2"
	"authelia.com/provider/oauth2/compose"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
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

func TestAnActiveAnswerWithoutAReadableSessionHasZeroValidity(t *testing.T) {
	t.Parallel()
	strategy := &codeStrategy{HMACCoreStrategy: compose.NewOAuth2HMACStrategy(&oauth2.Config{GlobalSecret: bytes.Repeat([]byte{1}, 32)})}
	token, _, err := strategy.GenerateAccessToken(t.Context(), nil)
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
			provider := &Provider{strategy: strategy, oauth: checkedIntrospection{request: request}}
			answer, err := provider.IntrospectAs(t.Context(), token, sessionTestReader)
			want := oauthwire.Introspection{Active: true, ClientID: oauthwire.ExchangeClientID, Scope: "example", ValidFor: new(int64(0)), IssuedAt: 0}
			if err != nil || !reflect.DeepEqual(answer, want) {
				t.Fatalf("a successful library check with %s = %+v, %v, want %+v: no readable session can supply a mint time or authorize a duration", row.name, answer, err, want)
			}
		})
	}
}
