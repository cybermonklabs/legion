package ciphertoken

import (
	"context"
	"net/http"

	"golang.org/x/oauth2"
)

func SetIntrospectionTransportForTest(v *Verifier, transport http.RoundTripper) {
	v.http.Transport = transport
}

func SetMetadataReadForTest(account *GoogleAccount, read func(context.Context, string) (string, error)) {
	account.metadataToken = read
}

func SetMintBearerForTest(account *GoogleAccount, bearer string) {
	account.accessOnce.Do(func() {
		account.access = oauth2.StaticTokenSource(&oauth2.Token{AccessToken: bearer})
	})
}
