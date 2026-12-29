//go:build odatrace

package main

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook), a process-wide CompareAndSwap that refuses a second test hooking the server at once.
func TestForcedOrderARepeatIsStoredThoughThePurgeRanAtTheCut(t *testing.T) {
	if ok, why := testnats.DedupeReset.Exists(); !ok {
		t.Skipf("nats-server %s has no %s: %s", natsserver.VERSION, testnats.DedupeReset, why)
	}
	rig, server := newSenderLimitRigOnServer(t, bus.WithKeepInterval(backgroundReadsHeld))
	hooks := testnats.Hook(t)
	js := rig.harness.client.JS()
	const sender = "ses_forced_forgotten_id"
	subject := "notifications.team.forced-forgotten-" + id.New()
	key := map[string]any{"idempotency_key": uuid.NewString()}

	first := held(t, rig.publishFrom(t, sender, subject, key))
	first.requireStatus(t, "the first publish", http.StatusOK)
	remembered := rig.publishFrom(t, sender, subject, key)
	remembered.requireStatus(t, "the repeat while the stream remembers the id", http.StatusOK)
	if !remembered.Duplicate || remembered.EventID != first.envelope.EventID {
		t.Fatalf("the repeat while the stream remembers the id answered %s, want the first copy's event %s as a duplicate",
			remembered.raw, first.envelope.EventID)
	}

	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	deployed := info.Config.Duplicates
	onTheStream := []testnats.Match{testnats.OnServer(server), testnats.Stream(bus.Stream),
		testnats.Where("under the deployed window "+deployed.String(), func(e testnats.Event) bool { return e.Window == deployed })}
	hold := hooks.Hold(testnats.DedupeReset, onTheStream...)

	cut := make(chan error, 1)
	go func() { cut <- cutTheDuplicateWindow(js, info.Config, forgottenIdWindow) }()
	reached := hold.Reached(t)
	purged := hooks.Await(t, testnats.DedupePurged, onTheStream...)
	if purged.Remembered == 0 {
		t.Fatalf("the purge at %s kept no id (%s): the cut was not held where a purge keeps the id under the window being replaced, so the closing wait would pass whatever the cut does",
			reached, purged)
	}
	hold.Release()
	if err := <-cut; err != nil {
		t.Fatal(err)
	}
	awaitARepeatStoredOnceForgotten(t, rig, sender, subject, key, first)
}
