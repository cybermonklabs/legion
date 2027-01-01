package main

import "testing"

// TestBrokerBaseURLDropsEverySlashItEndsIn: one extra slash must not leave this half of the client
// building `//v1/...` where the other half builds `/v1/...`. A proof's target URI is the URL the
// caller built, so a path the broker's own mux then cleans no longer matches the proof, and the
// call is refused naming the credential rather than the URL an operator could fix.
//
//nolint:paralleltest // it sets environment variables of the whole process (t.Setenv at brokerbase_test.go:27).
func TestBrokerBaseURLDropsEverySlashItEndsIn(t *testing.T) {
	const want = "https://secrets.internal.example"
	for _, given := range []string{
		want,
		want + "/",
		want + "//",
		want + "///",
	} {
		t.Setenv(brokerURLVar, given)
		if got := brokerBaseURL().Raw(); got != want {
			t.Errorf("brokerBaseURL().Raw() with %s=%q = %q, want %q", brokerURLVar, given, got, want)
		}
	}
}
