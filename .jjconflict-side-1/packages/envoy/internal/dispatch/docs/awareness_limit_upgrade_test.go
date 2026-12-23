package docs

import (
	"encoding/json"
	"strings"
	"testing"
)

// The per-socket bound holds on a real websocket upgrade, not only on a connection a test hands
// the filter: a socket that announces ten awareness clients reaches the other readers of its room,
// on its own process and on the other, as maxAwarenessClientsPerSocket of them. gorilla reads an
// upgraded connection through the buffered reader the hijack returns. The gorilla this module's
// go.mod requires resets that reader onto the connection the hijack returns, which
// awarenessLimitWriter's Hijack makes the filter, after it resets the reader onto the filter
// itself, so every frame the socket sends passes through the filter.
func TestADocumentSocketHoldsItsAwarenessBoundThroughARealUpgrade(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	runAwareness(t, pair.taskA)
	runAwareness(t, pair.taskB)
	carol := pair.openReader(t, pair.serverA, "carol")
	bob := pair.openReader(t, pair.serverB, "bob")
	mallory := pair.openReader(t, pair.serverA, "mallory")

	const announced = 10
	for client := uint64(500_000); client < 500_000+announced; client++ {
		if err := mallory.SetAwareness(client, map[string]any{"user": map[string]any{"name": "mallory"}}); err != nil {
			t.Fatalf("announce client %d: %v", client, err)
		}
	}
	if err := mallory.SetAwareness(500_000, map[string]any{"user": map[string]any{"name": "mallory, last"}}); err != nil {
		t.Fatalf("announce client 500000's last state: %v", err)
	}
	last := func(states map[uint64]json.RawMessage) bool {
		return strings.Contains(string(states[500_000]), "mallory, last")
	}
	if err := carol.WaitForAwareness(roomWait(t), last); err != nil {
		t.Fatalf("carol on task A never saw the socket's last state: %v", err)
	}
	if err := bob.WaitForAwareness(roomWait(t), last); err != nil {
		t.Fatalf("bob on task B never saw the socket's last state: %v", err)
	}
	onA, onB := 0, 0
	for client := range carol.AwarenessStates() {
		if client >= 500_000 && client < 500_000+announced {
			onA++
		}
	}
	for client := range bob.AwarenessStates() {
		if client >= 500_000 && client < 500_000+announced {
			onB++
		}
	}
	if onA > maxAwarenessClientsPerSocket || onB > maxAwarenessClientsPerSocket {
		t.Fatalf("one document socket announced %d awareness clients and carol on task A holds %d of them, bob on task B %d; want at most %d each (maxAwarenessClientsPerSocket): the filter never read the socket's frames",
			announced, onA, onB, maxAwarenessClientsPerSocket)
	}
	if onA == 0 {
		t.Fatalf("carol on task A holds none of the socket's clients, so the socket's awareness never reached its room")
	}
}
