//go:build multiprocess

package main

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
)

func TestAReaderSurvivesAnAwarenessFlood(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		stays bool
	}{
		{"tab disconnects", false},
		{"tab stays connected", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dispatchSlots.reserve(t, 2)
			pair := startPair(t, nil)
			project := uniqueProjectKey(t, "FLD")
			pair.a.createProject(t, project, "Awareness flood")
			_, artifactID := pair.a.createIssueIn(t, project, "Flooded", "x")
			bob := pair.openSyncedEditor(t, pair.b, "bob", artifactID, "x\n")
			carol := pair.openSyncedEditor(t, pair.a, "carol", artifactID, "x\n")

			flood := dialTabSocket(t, pair.a, artifactID, "mallory")
			const first, invented = 500_000, 2048
			states := inventedState(first)
			if err := announceAwarenessClients(flood, artifactID, first, invented, 1, states); err != nil {
				t.Fatalf("send the flooding frame: %v", err)
			}
			awaitAwareness(t, bob, "the first client from the flood on the other process", holdsState(first, json.RawMessage(states(first))))
			if !row.stays {
				if err := flood.Close(); err != nil {
					t.Fatalf("close the flooding tab: %v", err)
				}
				awaitAwareness(t, bob, "the flooding tab's removal on the other process", func(received map[uint64]json.RawMessage) bool {
					_, present := received[first]
					return !present
				})
			}

			alice := pair.openSyncedEditor(t, pair.a, "alice", artifactID, "x\n")
			state := cursorState("alice", 0)
			if err := alice.SetAwareness(aliceAwarenessClient, state); err != nil {
				t.Fatalf("announce Alice's cursor: %v", err)
			}
			awaitAwareness(t, carol, "Alice's cursor on the process she joined", holdsState(aliceAwarenessClient, state))
			awaitAwareness(t, bob, "Alice's cursor on the other process", holdsState(aliceAwarenessClient, state))
			_, stillPresent := bob.AwarenessStates()[first]
			if stillPresent != row.stays {
				t.Errorf("flooded client visible after Alice joined = %t, want %t", stillPresent, row.stays)
			}
		})
	}
}

func awaitAwareness(t *testing.T, peer *docstest.Peer, what string, has func(map[uint64]json.RawMessage) bool) {
	t.Helper()
	if err := peer.AwaitAwareness(t, has); err != nil {
		t.Fatalf("wait for %s: %v", what, err)
	}
}

func inventedState(first uint64) func(client uint64) string {
	return func(client uint64) string {
		return fmt.Sprintf(`{"user":{"name":"invented %d"}}`, client-first)
	}
}

func legionPlanted404() {
	x := 404
	x = x // planted 404
	_ = x
}
