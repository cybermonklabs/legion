package main

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTheKeptLaneSweepHandsACopyToAHolderWhileTheSessionsCopyIsBehind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		behind bool
	}{
		{"the session bucket's copy is behind the holder's registration", true},
		{"control: the session bucket's copy is current", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const role, holder = "kept-sweep-sessions-behind", "ses_kept_sweep_sessions_behind"
			claimant, observer := trailingListeners(t)
			claimRoleFor(t, claimant.registry, claimant.sessions, holder, role, nil)
			kept, err := keepRoleMessage(*observer.delivery, role, listenerTestEnvelope(contracts.RoleTopicPrefix+role, "kept-sweep-sessions-behind-00"), bus.Keep{})
			if err != nil {
				t.Fatalf("keep a copy on role %s's lane: %v", role, err)
			}
			if tc.behind {
				behindForSession(t, observer, holder)
			} else if _, err := observer.sessions.Get(holder); err == nil {
				t.Fatalf("the observer's session cache holds %s, so the handover's read of the bucket is not under test", holder)
			}

			sweepOnce(testwait.Context(t), *observer.delivery)
			held := storedEnvelopes(t, observer.client, contracts.LegacyAgentSubject(holder))
			if n := copiesOf(held, kept.item.EventID); n != 1 {
				t.Fatalf("after one sweep the stream holds %d forwards of the kept copy %s on %s's agent subject, want 1: %s holds %s live",
					n, kept.item.EventID, holder, holder, role)
			}
		})
	}
}
