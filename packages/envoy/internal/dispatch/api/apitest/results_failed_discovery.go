//go:build testhooks

package apitest

import (
	"fmt"
	"net/http"
)

const StandInInstallation = 77

type DiscoveryAnswer struct {
	Status int
	header map[string]string
	Body   string
}

func (a DiscoveryAnswer) Write(w http.ResponseWriter) {
	for name, value := range a.header {
		w.Header().Set(name, value)
	}
	w.WriteHeader(a.Status)
	fmt.Fprint(w, a.Body)
}

var (
	DiscoveryRateLimited = DiscoveryAnswer{
		Status: http.StatusForbidden,
		header: map[string]string{"X-RateLimit-Remaining": "0", "Retry-After": "60"},
		Body:   fmt.Sprintf(`{"message":"API rate limit exceeded for installation ID %d."}`, StandInInstallation),
	}
)
