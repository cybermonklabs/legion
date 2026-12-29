//go:build unix

package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func TestASessionThatAListenerServesStaysOnTheOldPathWhenNewOnesStartOnNative(t *testing.T) {
	t.Parallel()
	s := newPathStand(t)
	s.start(t, []string{offersNative})
	served := s.session(t, "ses_served")
	token := served.releasedToken(t, s.brokers[0])
	if got := s.storedPathOf(t, s.brokers[0], token); got != (storedPathAnswer{path: "none"}) {
		t.Fatalf("a listener that only asks is told %+v, want no path", got)
	}
	if got := s.storedPathOf(t, s.brokers[0], token, oauthwire.FormServesLegacy); got != (storedPathAnswer{path: "legacy"}) {
		t.Fatalf("a listener that serves a session without a path is told %+v, want legacy", got)
	}

	s.start(t, []string{offersNative, startsOnNative})
	served.admittedOn(t, s.brokers[0], "legacy").Close()

	fresh := s.session(t, "ses_not_served")
	token, path, problem := fresh.token(t, s.brokers[0])
	if path != "native" || problem != "" {
		t.Fatalf("a new session is told the path %q and the problem %q, want native", path, problem)
	}
	if got := s.storedPathOf(t, s.brokers[0], token, oauthwire.FormServesLegacy); got != (storedPathAnswer{path: "none", problem: "try_again"}) {
		t.Fatalf("a listener that would serve a session told native is told %+v, want no path and try_again", got)
	}
	fresh.admittedOn(t, s.brokers[0], "native").Close()
}
