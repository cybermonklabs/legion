//go:build multiprocess

package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// serveIntakeReceiverMode starts envoy-intake-receiver on a NATS of its own whose intake stores are
// made before the recorder starts, so the recorder holds only the receiver's requests, and returns
// once /readyz answers 200, after its store checks. Its inbox prefix is no setting but
// bus.IntakeReceiverInbox, so the row reads that prefix in place of its own.
func serveIntakeReceiverMode(t *testing.T, _ string) servedMode {
	_, natsURL := testnats.Start(t)
	intaketest.MakeStores(t, testnats.Connect(t, natsURL))
	recorder := testnats.RecordJSAPI(t, natsURL, bus.IntakeReceiverInbox)
	receiver := startIntakeReceiver(t, natsURL, intaketest.GitHubSecret, intaketest.SlackSecret)
	t.Logf("envoy-intake-receiver: inbox prefix %s; served metrics %s", bus.IntakeReceiverInbox, receiver.observed)
	return servedMode{scrape: func() string { return receiver.metrics(t) }, finish: func() { receiver.stop(t) },
		recorder: recorder, prefix: bus.IntakeReceiverInbox}
}
