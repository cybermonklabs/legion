//go:build unix

package natscallout

import (
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// hubServiceKinds are the kinds whose entry has a grant at the hub: every kind config declares
// (config.NATSServiceKinds) but session-move, whose entry this service refuses there
// (TestASessionMoveEntryIsRefusedAtTheHub).
func hubServiceKinds(t testing.TB) []config.NATSServiceKind {
	t.Helper()
	kinds := config.NATSServiceKinds()
	require.Contains(t, kinds, config.NATSSessionMove)
	kinds = slices.DeleteFunc(kinds, func(kind config.NATSServiceKind) bool { return kind == config.NATSSessionMove })
	require.NotEmpty(t, kinds)
	return kinds
}

// A session-move entry is read as a configured service and has no grant, so its client is refused in
// each phase of the hold, by a server of no layout step and of each one.
func TestASessionMoveEntryIsRefusedAtTheHub(t *testing.T) {
	t.Parallel()
	r := newPlacementRig(t, config.NATSSessionMove, config.NATSProbe)
	for _, phase := range operatorPhases {
		r.setPhase(t, phase)
		for _, tags := range [][]string{nil, {firstHoldTag}, {containmentTag}} {
			r.refusedAs(t, "open_direction", serviceOccupant(config.NATSSessionMove), tags...)
			_, _, refused := r.placed(t, serviceOccupant(config.NATSProbe), tags...)
			require.Nil(t, refused, "the probe beside it, under %s from a server tagged %q", phase, tags)
		}
	}
	require.Empty(t, admittedServiceGrants(t, config.NATSSessionMove, operatorPhases))
}

func TestTheMoveToolCannotConnectToTheHub(t *testing.T) {
	t.Parallel()
	const account = "system:serviceaccount:example-ns:example-session-move"
	services, err := config.ParseNATSServices("session-move/-/*="+account+" jsread/-/*="+jsreadAccount, boot.Settings{})
	require.NoError(t, err)
	hub := startJSReadHub(t, services)
	hub.connectsAs(t, jsreadAccount, natsgrant.JSReadInbox, "jsread/"+jsreadAccount)
	option, _ := natscred.Service(hourLong(account))
	nc, err := nats.Connect(hub.url, option, nats.NoReconnect(), nats.Timeout(5*time.Second))
	if err == nil {
		nc.Close()
	}
	require.ErrorIs(t, err, nats.ErrAuthorization, "the hub admitted the move tool")
	testwait.Eventually(t, "the move tool's refusal counted", func() bool {
		return refusedFor(t, hub.registry, "open_direction") == 1
	})
}
