package api

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

var roundReportKeys = []string{"updateState", "wake"}

func roundReportServed(t *testing.T, body []byte) (carried map[string]int, views int) {
	t.Helper()
	carried = map[string]int{}
	for _, view := range claimViews(t, body) {
		views++
		for _, key := range roundReportKeys {
			if _, holds := view[key]; holds {
				carried[key]++
			}
		}
	}
	return carried, views
}

func TestTheStateRouteServesAPodItsPluginContractsRoundReport(t *testing.T) {
	t.Parallel()
	full := stateFrom(t, populatedState(t), "192.0.2.1:41000", podClaims(DaemonAPIVersion()))
	wantCarried, wantViews := roundReportServed(t, full)
	if _, carried := lowestServed(t, full); !carried {
		t.Fatalf("the fixture's state %s reports no lowest plugin contract; this test proves nothing", full)
	}
	for _, key := range roundReportKeys {
		if wantCarried[key] == 0 {
			t.Fatalf("no claim view of the fixture's state %s carries %q; this test proves nothing", full, key)
		}
	}

	for _, tc := range []struct {
		name   string
		remote string
		claims []supervise.Claim
	}{
		{name: "a pod at this contract", remote: statePodAddr + ":41000", claims: podClaims(DaemonAPIVersion())},
		{name: "a pod whose claims record no contract", remote: statePodAddr + ":41000", claims: podClaims(0)},
		{name: "a caller in no pod", remote: "192.0.2.1:41000", claims: podClaims(ServingFloor)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := stateFrom(t, populatedState(t), tc.remote, tc.claims)
			carried, views := roundReportServed(t, body)
			if views != wantViews {
				t.Fatalf("the state %s carries %d claim views, want %d", body, views, wantViews)
			}
			if _, reports := lowestServed(t, body); !reports {
				t.Errorf("the state %s reports no lowest plugin contract, want the daemon's own body", body)
			}
			for _, key := range roundReportKeys {
				if carried[key] != wantCarried[key] {
					t.Errorf("%d claim views of %s carry %q, want %d", carried[key], body, key, wantCarried[key])
				}
			}
		})
	}

	floor := stateStating(t, stateServer(t, populatedState(t), podClaims(ServingFloor)), "192.0.2.1:41000", ServingFloor)
	if _, reports := lowestServed(t, floor); !reports {
		t.Errorf("the state served at the floor %s reports no lowest plugin contract, want it: every contract from the floor reads it", floor)
	}
	carried, _ := roundReportServed(t, floor)
	for _, key := range roundReportKeys {
		if carried[key] == 0 {
			t.Errorf("no claim view of the state served at the floor carries %q, want the round report every contract from the floor reads: %s", key, floor)
		}
	}
}
