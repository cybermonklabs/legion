//go:build unix

package main

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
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

// A session whose entry leaves the hub out is served by the listener that the entry names, on legacy,
// also once new sessions start on native, and the hub refuses its token. When the entry names the hub
// too, the session's next token says legacy and the hub lets it in there.
func TestASessionThatOnlyAListenerMayServeIsOnTheOldPathWhenItsEntryNamesTheHub(t *testing.T) {
	t.Parallel()
	const binding = "BROKER_EXCHANGE_INTROSPECTORS=" + podAccount + "=" + listenerAccount
	s := newPathStand(t)
	s.start(t, []string{offersNative, startsOnNative, binding})
	away := s.session(t, "ses_away")
	token, path, problem := away.token(t, s.brokers[0])
	if path != "legacy" || problem != "" {
		t.Fatalf("a session that the hub does not take is told the path %q and the problem %q, want legacy", path, problem)
	}
	if got := s.storedPathOf(t, s.brokers[0], token, oauthwire.FormServesLegacy); got != (storedPathAnswer{path: "legacy"}) {
		t.Fatalf("the listener that serves it is told %+v, want legacy", got)
	}
	away.refused(t, token, "while its entry leaves the hub out")

	s.start(t, []string{offersNative, startsOnNative, binding + ",nats"})
	away.admittedOn(t, s.brokers[0], "legacy").Close()
	s.session(t, "ses_new").admittedOn(t, s.brokers[0], "native").Close()
}
