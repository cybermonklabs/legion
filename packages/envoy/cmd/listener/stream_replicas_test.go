package main

import (
	"errors"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestADefaultListenerOnASingleServerCreatesEverythingAtOneCopyAndItsNextStartWritesNothing(t *testing.T) {
	t.Parallel()
	const machineID = "replicas-default"
	uri := testnats.URL(t)
	binary := cmdtest.Build(t, "envoy-listener")
	broker := ciphertokentest.NewStubBroker(t)
	listenertest.Provision(t, uri, nil)
	streams := []string{bus.Stream, "KV_" + bus.LegionAgentBucket, "KV_" + bus.MergeStateBucket, "KV_" + bus.DPoPProofBucket}

	bustest.RequireFirstStartAtOneCopyAndNoSecondWrite(t, uri, streams, func() {
		t.Helper()
		listener := startListenerProcess(t, binary, uri, machineID, append(brokerProcessEnv(t, broker),
			"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET=replicas-secret", "ENVOY_REVIEWER_APP_ID=1")...)
		listener.waitHealthy(t)
		listener.WaitForOutput(t, "listener merge state ready")
		listener.Terminate(t)
		listener.WaitExit(t, "SIGTERM")
	})
}

func TestAListenerStartKeepsAThreeCopyStreamsCopiesByteLimitAndIDAsItCorrectsTheStream(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	js := cluster.JetStream(t)
	for _, drift := range bustest.StreamDrifts() {
		t.Run(drift.Name, func(t *testing.T) {
			if err := js.DeleteStream(bus.Stream); err != nil && !errors.Is(err, natsgo.ErrStreamNotFound) {
				t.Fatalf("delete the stream the drift before this one left: %v", err)
			}
			deployed := bustest.DeployedThreeCopyStream(drift.Change)
			cluster.CreateStream(t, deployed)
			before := testnats.AwaitSettledStream(t, js, bus.Stream).Config

			options := listenerConnectOptions(config.Service{NATSReplicas: 3, StreamMaxBytes: bustest.StreamMaxBytes}, "replicas-test")
			client, err := bus.ConnectOwningStream(cluster.URLs(), append(options, parttest.StartGuard(t))...)
			if err != nil {
				t.Fatalf("start the listener's stream: %v", err)
			}
			t.Cleanup(client.Close)

			bustest.RequireKeptThreeCopyStream(t, before, testnats.AwaitSettledStream(t, js, bus.Stream))
		})
	}
}
