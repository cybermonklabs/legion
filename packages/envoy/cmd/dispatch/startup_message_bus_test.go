package main

import (
	"context"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatsstream"
)

// The boot's bus connections: a send through the outbox's connection is answered under
// natsgrant.DispatchOutboxInbox of ENVOY_MACHINE_ID, and one through Dispatch's other publishing connection under nats.go's
// _INBOX., so the outbox's answers come where no session's grant publishes while the watches and
// the rest keep their inboxes. Each row reads the reply subject of its send as the server carries
// it, and its send is acknowledged.
func TestOnlyTheOutboxsConnectionTakesDispatchsInbox(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	admin := testnats.Connect(t, url)
	t.Cleanup(admin.Close)
	sends, err := admin.SubscribeSync(contracts.LegacyDispatchIssueSubject("T-1", ">"))
	if err != nil {
		t.Fatal(err)
	}
	if err := admin.Flush(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	state := &startupState{ctx: ctx, cancel: cancel, env: envGetter(nil), boot: bootConfig{MachineID: "host.example"},
		envoyConfig: &config.EnvoyConfig{Envoy: config.EnvoySection{NatsURLs: []string{url}}}}
	closeStream, closeNATS := state.connectMessageBus()
	t.Cleanup(func() {
		cancel()
		closeStream()
		closeNATS()
	})
	for _, row := range []struct {
		name   string
		client *bus.Client
		prefix string
	}{
		{"the outbox's connection", state.outboxClient.Client, natsgrant.DispatchOutboxInbox("host.example") + "."},
		{"Dispatch's publishing connection", state.natsClient, natsgo.InboxPrefix},
	} {
		testwait.Until(t, row.name+" connected", func() (bool, bool) { return true, row.client.Connected() })
		item := contracts.Envelope{EventID: row.name, DedupeKey: row.name, Source: "dispatch", SourceEventID: row.name,
			Topic: contracts.LegacyDispatchIssueSubject("T-1", "message.created"), Payload: `{}`}
		if err := testwait.Receive(t, row.name+"'s acknowledged send", row.client.WindowUntil(nil).PublishAsync(item)); err != nil {
			t.Fatalf("%s: send: %v", row.name, err)
		}
		msg, err := sends.NextMsgWithContext(testnats.Context(t))
		if err != nil {
			t.Fatalf("%s: read the send: %v", row.name, err)
		}
		if !strings.HasPrefix(msg.Reply, row.prefix) {
			t.Errorf("%s's send is answered on %q, want a reply subject under %q", row.name, msg.Reply, row.prefix)
		}
	}
}
