//go:build envoyharnessrefusal

package main

// The load harness's consumer_limit fault (fault_refusal.go): a registration that names
// consumer_limit is refused as one whose consumer the stream had no room for, before its store
// work, which a running listener's own raise of the stream's max_consumers keeps any run from.

import "net/http"

func init() {
	faultRefusalConsumerLimit = func(r *http.Request, sessionID string) *deliveryRefusal {
		if !faultRefusalNamed(r, refusedConsumerLimit) {
			return nil
		}
		return consumerLimitRefusal(sessionID)
	}
}
