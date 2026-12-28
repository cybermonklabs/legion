package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func init() {
	testerWalks = func(t *testing.T, listener *testerListener) {
		t.Helper()
		rig := expiryRigOn(t, listener.relayRig)
		listener.walk = func(t *testing.T) { t.Helper(); rig.pass(t, walkedAge) }
		listener.settle = func(t *testing.T) { t.Helper(); rig.awaitSearches(t) }
		listener.record = func(t *testing.T, sessionID string) string {
			t.Helper()
			record, found, err := rig.deps.known.Read(testwait.Context(t), sessionID)
			if err != nil || !found {
				return "none"
			}
			return string(mustJSON(t, record.Expiry))
		}
	}
}
