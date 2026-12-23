//go:build multiprocess

package main

import (
	"fmt"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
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

	const sockets, perSocket = 200, docs.MaxAwarenessClientsPerSocketForTest
	kept := sockets * perSocket
	conns := make([]*gws.Conn, sockets)
	for i := range conns {
		conns[i] = dialTabSocket(t, pair.a, artifactID, fmt.Sprintf("tab%d", i))
	}
	tabState := func(uint64) string { return `{"user":{"name":"tab"}}` }
	announce := func(clock uint64) {
		for i, conn := range conns {
			first := uint64(700_000 + i*perSocket)
			if err := announceAwarenessClients(conn, artifactID, first, perSocket, clock, tabState); err != nil {
				t.Errorf("socket %d's announcement at clock %d: %v", i, clock, err)
			}
		}
	}
	announce(1)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for clock := uint64(2); ; clock++ {
			select {
			case <-stop:
				return
			case <-ticker.C:
				announce(clock)
			}
		}
	}()
	time.Sleep(time.Second)

	deadline := time.Now().Add(30 * time.Second)
	tracked := pair.a.roomCounters(t, artifactID).AwarenessClients
	for tracked < kept && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		tracked = pair.a.roomCounters(t, artifactID).AwarenessClients
	}
	if tracked < kept {
		t.Errorf("A's room tracks %d awareness client entries, want at least the %d clients %d sockets may hold (%d each): the room refused clients its own sockets are allowed",
			tracked, kept, sockets, perSocket)
	}

	alice := pair.openSyncedEditor(t, pair.a, "alice", artifactID, "x\n")
	if err := alice.SetAwareness(aliceAwarenessClient, cursorState("alice", 0)); err != nil {
		t.Fatalf("announce alice's cursor: %v", err)
	}
	if err := carol.WaitForAwareness(liveWithin, holdsState(aliceAwarenessClient, cursorState("alice", 0))); err != nil {
		t.Fatalf("carol on A did not see alice within %v: %v", liveWithin, err)
	}
	if err := bob.WaitForAwareness(liveWithin, holdsState(aliceAwarenessClient, cursorState("alice", 0))); err != nil {
		t.Fatalf("alice, who opened the document on A while %d sockets there each kept their %d awareness clients alive, was seen at once by carol on A but not by bob on B within %v (bob holds %d clients): A's room bound is below what the sockets it admits may hold, so it refuses her client id and never relays it",
			sockets, perSocket, liveWithin, len(bob.AwarenessStates()))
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
