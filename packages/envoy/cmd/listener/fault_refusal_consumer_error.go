//go:build envoyharnessrefusal

package main

// The load harness's consumer_error fault (fault_refusal.go): a registration that names
// consumer_error is refused as one whose session consumer could not be read or created for a
// reason no other cause names, before its store work.

import "net/http"

func init() {
	faultRefusalConsumerError = func(r *http.Request, sessionID string) *deliveryRefusal {
		if !faultRefusalNamed(r, refusedConsumerError) {
			return nil
		}
		return &deliveryRefusal{
			status: http.StatusServiceUnavailable,
			Error:  "the session consumer of " + sessionID + " could not be read or created: the load harness's fault build refuses it",
			Reason: refusedConsumerError,
		}
	}
}
