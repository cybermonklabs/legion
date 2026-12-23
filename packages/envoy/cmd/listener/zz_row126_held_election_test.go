//go:build odatrace

// Row 126's control (rows-md@v112:126): the listener start of
// TestAListenerStartKeepsAThreeCopyStreamsCopiesByteLimitAndIDAsItCorrectsTheStream, at its recorded
// subtest no_duplicate_window, run while the stream's first leader election is held past the bus's
// 36 s start hang guard (startHangGuard) and released well before the test's give-up. This file is
// an overlay of the control's two trees, never committed to the pull request.

package main

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// row126HeldElection is how long the control holds the stream's first leader election: past the
// start's 36 s hang guard, far inside forced-order.sh's 10 minutes.
const row126HeldElection = 45 * time.Second

// The create of the drifted stream is sent with two copies of its new Raft group held at their
// first vote request (testnats.VoteRequest), so the group elects no leader. The tree's own
// startListenerStream then starts on that stream. With the bus's 36 s guard the start fails at its
// error check with the guard's error before the hold ends; with the guard at the test's give-up it
// waits out the hold and corrects the stream as the recorded subtest requires.
func TestForcedOrderRow126AListenerStartWaitsOutAHeldFirstElection(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook), which one test of
	// the binary holds at a time.
	if ok, why := testnats.VoteRequest.Exists(); !ok {
		t.Skipf("nats-server %s has no %s: %s", natsserver.VERSION, testnats.VoteRequest, why)
	}
	var drift bustest.StreamDrift
	for _, d := range bustest.StreamDrifts() {
		if d.Name == "no duplicate window" {
			drift = d
		}
	}
	if drift.Change == nil {
		t.Fatal("bustest.StreamDrifts names no drift \"no duplicate window\"")
	}
	cluster := testnats.StartCluster(t, 3)
	hooks := testnats.Hook(t)
	t.Run(drift.Name, func(t *testing.T) {
		deployed := bustest.DeployedThreeCopyStream(drift.Change)
		newStream := testnats.Where("a new stream's Raft group", func(e testnats.Event) bool { return strings.HasPrefix(e.Group, "S-") })
		votes := []*testnats.Hold{hooks.Hold(testnats.VoteRequest, newStream), hooks.Hold(testnats.VoteRequest, newStream)}
		conn := testnats.Connect(t, cluster.URL())
		t.Cleanup(conn.Close)
		js, err := conn.JetStream(natsgo.MaxWait(2 * row126HeldElection))
		if err != nil {
			t.Fatalf("open JetStream: %v", err)
		}
		created := make(chan error, 1)
		go func() {
			_, err := js.AddStream(&deployed)
			created <- err
		}()
		group, copies := "", map[string]bool{}
		for _, vote := range votes {
			event := vote.Reached(t)
			t.Logf("held %s", event)
			if group != "" && event.Group != group {
				t.Fatalf("the holds parked votes of groups %s and %s, want the new stream's one group", group, event.Group)
			}
			group = event.Group
			copies[event.Server] = true
		}
		if len(copies) != len(votes) {
			t.Fatalf("the holds parked the copies of %s on %v, want %d members", group, copies, len(votes))
		}
		held := time.Now()
		t.Logf("FORCED row126-held-election: the first election of %s held on %d members for %s", group, len(copies), row126HeldElection)
		release := time.AfterFunc(row126HeldElection, func() {
			for _, vote := range votes {
				vote.Release()
			}
			fmt.Printf("row126: released the held votes of %s after %s\n", group, time.Since(held).Round(time.Millisecond))
		})
		t.Cleanup(func() { release.Stop() })

		startListenerStream(t, listenerSettings(t, cluster.URLs(), map[string]string{
			bus.ReplicasEnvVar:       "3",
			bus.StreamMaxBytesEnvVar: strconv.Itoa(bustest.StreamMaxBytes),
		}))
		t.Logf("the start returned %s after the hold began", time.Since(held).Round(time.Millisecond))
		if since := time.Since(held); since < row126HeldElection {
			t.Fatalf("the start returned %s after the hold began, before its release at %s: the hold did not hold it", since, row126HeldElection)
		}
		// The create is the row's setup, not what it checks: its own answer can be lost once the
		// start has moved the stream on, so the stream as the cluster holds it is what is read.
		select {
		case err := <-created:
			t.Logf("the held create answered: %v", err)
		default:
			t.Logf("the held create has no answer yet")
		}
		bustest.RequireKeptThreeCopyStream(t, deployed, testnats.AwaitSettledStream(t, cluster.JetStream(t), bus.Stream))
	})
}
