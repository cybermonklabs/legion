//go:build envoyharnessrefusal

package main

// The load harness's tokens_opening fault (fault_refusal.go): a registration that presents a broker
// token and names tokens_opening is refused as one presented while the listener's broker token
// check is still opening, which main opens before the /v1 gate does, so no request reaches it.

import "net/http"

func init() {
	faultRefusalTokensOpening = func(r *http.Request) bool { return faultRefusalNamed(r, refusedTokensOpening) }
}
