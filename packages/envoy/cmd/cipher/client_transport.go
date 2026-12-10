// packages/envoy/cmd/cipher/client_transport.go
//
// The client's failures that are not the broker's answer (client.go): a call that did not
// complete (unreachableError) and an answer cut off after its headers (cutOffError), each
// brokercall's, under the names this command reads them by, and which of them a later call may
// cure (retryable).
package main

import (
	"errors"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/cipherclient/brokercall"
)

// errNothingSent is the cause of a call this client could not even build a request for
// (brokercall.ErrNothingSent).
var errNothingSent = brokercall.ErrNothingSent

// unreachableError is a broker call that did not complete, and cutOffError an answer lost after
// its headers came (brokercall).
type (
	unreachableError = brokercall.UnreachableError
	cutOffError      = brokercall.CutOffError
)

// withoutTypedID is err, the failure of a call whose path holds an id the person typed, with that
// id left out of the URL it prints (brokercall.WithoutTypedID).
func withoutTypedID(err error, route string) error { return brokercall.WithoutTypedID(err, route) }

// unreachable classifies a failed HTTP exchange, sending its reader to the layer that failed
// (brokercall.Unreachable).
func unreachable(base cipheraddr.Address, method, callURL string, err error) error {
	return brokercall.Unreachable(base, method, callURL, err)
}

// retryable reports whether a later call may get the answer err's call did not: the call went
// out and failed in transport (unreachable's classes), its answer was cut off after the headers
// came (*cutOffError), or the broker, or a front door before it, could not serve it just then —
// an outage (httpoutage.Is: any 5xx, a 408 or a 429), with the broker's envelope or without
// it (doStatus makes an *apiError of either). Any other refusal is the broker's answer, which the
// same call gets again, and a failure of the local signer (the helper's socket) is not the
// broker's at all.
func retryable(err error) bool {
	var unreached *unreachableError
	if errors.As(err, &unreached) {
		return !errors.Is(err, errNothingSent)
	}
	var refusal *apiError
	if errors.As(err, &refusal) {
		return httpoutage.Is(refusal.Status)
	}
	var cut *cutOffError
	return errors.As(err, &cut)
}
