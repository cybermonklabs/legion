//go:build multiprocess

package main

import (
	"fmt"
	"testing"

	gws "github.com/gorilla/websocket"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAReaderJoiningWhileManySocketsFillTheirBoundsIsSeenOnTheOtherProcess(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, nil)
	project := uniqueProjectKey(t, "MNY")
	pair.a.createProject(t, project, "Many sockets")
	_, artifactID := pair.a.createIssueIn(t, project, "Many sockets", "x")
	bob := pair.openSyncedEditor(t, pair.b, "bob", artifactID, "x\n")
	carol := pair.openSyncedEditor(t, pair.a, "carol", artifactID, "x\n")

	const (
		sockets, perSocket = 200, 4
		kept               = sockets * perSocket
	)
	conns := make([]*gws.Conn, sockets)
	for i := range conns {
		conns[i] = dialTabSocket(t, pair.a, artifactID, fmt.Sprintf("tab%d", i))
	}
	tabState := func(uint64) string { return `{"user":{"name":"tab"}}` }
	for i, conn := range conns {
		first := uint64(700_000 + i*perSocket)
		if err := announceAwarenessClients(conn, artifactID, first, perSocket, 1, tabState); err != nil {
			t.Fatalf("socket %d's announcement: %v", i, err)
		}
	}
	for _, p := range []*dispatchProcess{pair.a, pair.b} {
		testwait.Until(t, pair.name(p)+" to hold the announced clients", func() (int, bool) {
			tracked := p.roomCounters(t, artifactID).AwarenessClients
			return tracked, tracked >= kept
		})
	}

	alice := pair.openSyncedEditor(t, pair.a, "alice", artifactID, "x\n")
	if err := alice.SetAwareness(aliceAwarenessClient, cursorState("alice", 0)); err != nil {
		t.Fatalf("announce alice's cursor: %v", err)
	}
	awaitAwareness(t, carol, "Alice's cursor on the saturated process", holdsState(aliceAwarenessClient, cursorState("alice", 0)))
	awaitAwareness(t, bob, "Alice's cursor relayed to the other process", holdsState(aliceAwarenessClient, cursorState("alice", 0)))
	received := bob.AwarenessStates()
	for client := uint64(700_000); client < 700_000+kept; client++ {
		if _, live := received[client]; !live {
			t.Fatalf("client %d was not live on the second process when Alice arrived", client)
		}
	}

	for _, process := range []*dispatchProcess{pair.a, pair.b} {
		held := process.roomCounters(t, artifactID).AwarenessClients
		if held > docs.MaxAwarenessClientsPerRoomForTest {
			t.Errorf("%s's room tracks %d awareness client entries, want at most the room's bound of %d",
				pair.name(process), held, docs.MaxAwarenessClientsPerRoomForTest)
		}
		t.Logf("%s's room tracks %d awareness client entries (bound %d)", pair.name(process), held, docs.MaxAwarenessClientsPerRoomForTest)
	}
}

func legionPlanted405() {
	x := 405
	x = x // planted 405
	_ = x
}
