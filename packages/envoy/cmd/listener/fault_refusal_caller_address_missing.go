//go:build envoyharnessrefusal

package main

// The load harness's caller_address_missing fault (fault_refusal.go): a registration that names
// caller_address_missing is read as one from the load balancer's proxies, whose forwarded caller
// address the listener then requires, as an edge listener reads one: the harness reaches the
// listener from no address of Google's front ends.

import "net/http"

func init() {
	faultRefusalCallerAddressMissing = func(r *http.Request) bool { return faultRefusalNamed(r, refusedCallerAddressMissing) }
}
