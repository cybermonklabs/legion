//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

// NewRUMIntake answers the origin of a RUM intake that accepts every batch until the test ends.
func NewRUMIntake(t *testing.T) url.URL {
	t.Helper()
	intake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusAccepted) }))
	t.Cleanup(intake.Close)
	return RUMIntakeAt(t, intake.URL)
}

// RUMIntakeAt is the intake at origin, or none where origin is empty.
func RUMIntakeAt(t *testing.T, origin string) url.URL {
	t.Helper()
	at, err := url.Parse(origin)
	if err != nil {
		t.Fatalf("read the address of the RUM intake: %v", err)
	}
	return *at
}
