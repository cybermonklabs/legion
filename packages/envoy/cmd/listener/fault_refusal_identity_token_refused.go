//go:build envoyharnessrefusal

package main

// The load harness's identity_token_refused fault (fault_refusal.go): a registration whose bearer is
// an identity token and that names identity_token_refused is refused as the verifier refuses a
// token it judged, before the listener reads its issuer: the harness serves no issuer whose keys
// would let a verifier judge a token.

import (
	"errors"
	"net/http"
)

func init() {
	faultRefusalIdentityToken = func(r *http.Request) error {
		if !faultRefusalNamed(r, refusedIdentityToken) {
			return nil
		}
		return errors.New("identity token refused: the load harness's fault build refuses it")
	}
}
