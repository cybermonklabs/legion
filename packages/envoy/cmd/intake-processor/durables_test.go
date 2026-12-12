//go:build unix

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/held"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/intake/stores"
	"github.com/sjawhar/envoy/internal/testwait"
)

// receiverName is the receiver's binary, as its image holds it.
const receiverName = "envoy-intake-receiver"

// consumerCreated is the subject of the advisory the server publishes for each consumer made on
// the account: $JS.EVENT.ADVISORY.CONSUMER.CREATED.<stream>.<consumer>.
const consumerCreated = "$JS.EVENT.ADVISORY.CONSUMER.CREATED."

// receiverProcess starts the built receiver (cmd/intake-receiver) on the NATS servers url, and
// answers it and the base URL of its public routes.
func receiverProcess(t *testing.T, url string) (*cmdtest.Process, string, string) {
	t.Helper()
	public, metrics := freeAddress(t), freeAddress(t)
	command := exec.Command(cmdtest.BuildCommand(t, cmdtest.Command{Name: receiverName, Dir: "../intake-receiver"}))
	command.Env = []string{
		"ENVOY_GITHUB_WEBHOOK_SECRET=" + intaketest.GitHubSecret, "ENVOY_SLACK_SIGNING_SECRET=" + intaketest.SlackSecret,
		"NATS_URLS=" + url, "ENVOY_INTAKE_LISTEN=" + public, "ENVOY_INTAKE_METRICS_LISTEN=" + metrics,
	}
	return cmdtest.Start(t, receiverName, command), "http://" + public, "http://" + metrics
}

// Neither program makes a durable consumer, nor any consumer on the delivery stream (R3): the
// built receiver and the built processor run on the stores the test made from the declaration,
// the receiver storing a GitHub delivery whose body goes to the body store and a Slack event, the
// processor processing both, listing a held record its timer tries, reclaiming and restarting.
// The test reads every consumer-created advisory of the account, and fails on any consumer of the
// delivery stream, any consumer on a stream that keeps its messages other than by its limits, and
// any durable left on the account but the three the test made.
func TestNeitherProgramMakesADurableOrAConsumerOnTheDeliveryStream(t *testing.T) {
	t.Parallel()
	rig := proctest.NewRig(t)
	var made []string
	for _, store := range stores.Declared(1) {
		if store.Stream != nil {
			for _, durable := range store.Consumers {
				made = append(made, store.Name+" "+durable.Durable)
			}
		}
	}
	slices.Sort(made)
	require.Len(t, made, 3, "the declaration's durables: %q", made)
	advisories, err := rig.Conn.SubscribeSync(consumerCreated + ">")
	require.NoError(t, err)
	defer func() { _ = advisories.Unsubscribe() }()
	require.NoError(t, rig.Conn.Flush())

	kv, err := bus.OpenKeyValue(t.Context(), rig.Conn, rig.JS, bus.IntakeHeldBucket)
	require.NoError(t, err)
	store, err := held.Open(kv, clock.Real())
	require.NoError(t, err)
	written, err := store.Hold(t.Context(), intaketest.Delivery(delivery.Slack, "Ev-held-before-the-start", []byte(`{"type":"event_callback","event_id":"Ev-held-before-the-start"}`)), "refused")
	require.NoError(t, err)
	require.True(t, written)

	receiver, public, receiverMetrics := receiverProcess(t, rig.URL)
	awaitCLIHealth(t, receiver, receiverMetrics, "/readyz", 200)
	running, metrics := processorProcess(t, rig.URL, nil)
	awaitCLIHealth(t, running, metrics, "/readyz", 200)
	large := bytes.Repeat([]byte("x"), delivery.InlineLimit+64<<10)
	body, err := json.Marshal(map[string]any{"ref": "refs/heads/main", "intake_test_padding": string(large)})
	require.NoError(t, err)
	require.Equal(t, 200, intaketest.Send(t, intaketest.GitHubRequest(t, public+"/webhook/github", "push", "neither-github", body, nil)))
	slack := []byte(`{"type":"event_callback","event_id":"neither-slack","event":{"type":"app_mention","channel":"C123ABC456","user":"U061F7AUR","text":"hello","ts":"1515449522.000016"}}`)
	require.Equal(t, 200, intaketest.Send(t, intaketest.SlackRequest(t, public+"/webhook/slack", slack, time.Now())))
	testwait.Until(t, "both deliveries processed and their object deleted", func() (string, bool) {
		stored, objects := rig.Stored(t), rig.Objects(t)
		return strings.Join(objects, ","), stored == 0 && len(objects) == 0
	})
	testwait.Until(t, "the held record tried and published", func() ([]string, bool) {
		keys := rig.HeldKeys(t)
		return keys, len(keys) == 0
	})

	running.Terminate(t)
	running.WaitExit(t, "SIGTERM")
	require.Zero(t, running.Cmd.ProcessState.ExitCode(), running.Output.String())
	restarted, metrics := processorProcess(t, rig.URL, nil)
	awaitCLIHealth(t, restarted, metrics, "/readyz", 200)
	restarted.Terminate(t)
	restarted.WaitExit(t, "SIGTERM")
	receiver.Terminate(t)
	receiver.WaitExit(t, "SIGTERM")
	require.NoError(t, rig.Conn.Flush())

	var created []string
	for {
		msg, err := advisories.NextMsg(100 * time.Millisecond)
		if errors.Is(err, natsgo.ErrTimeout) {
			break
		}
		require.NoError(t, err)
		var advisory struct{ Stream, Consumer string }
		require.NoError(t, json.Unmarshal(msg.Data, &advisory), "an advisory that is no consumer action: %s", msg.Data)
		created = append(created, advisory.Stream+" "+advisory.Consumer)
		require.NotEqual(t, bus.IntakeDeliveriesStream, advisory.Stream, "a program made the consumer %s on the delivery stream", advisory.Consumer)
		info, err := rig.JS.StreamInfo(advisory.Stream)
		require.NoError(t, err)
		require.Equal(t, natsgo.LimitsPolicy, info.Config.Retention, "a program made the consumer %s on %s, which keeps its messages by %s", advisory.Consumer, advisory.Stream, info.Config.Retention)
		if consumer, err := rig.JS.ConsumerInfo(advisory.Stream, advisory.Consumer); err == nil {
			require.Empty(t, consumer.Config.Durable, "a program made the durable %s on %s", advisory.Consumer, advisory.Stream)
		}
	}
	require.NotEmpty(t, created, "the programs made no consumer at all: the advisories were not read")
	t.Logf("consumers the programs made: %q", created)

	var durables []string
	for stream := range rig.JS.StreamNames() {
		for name := range rig.JS.ConsumerNames(stream) {
			info, err := rig.JS.ConsumerInfo(stream, name)
			if errors.Is(err, natsgo.ErrConsumerNotFound) {
				continue
			}
			require.NoError(t, err)
			if info.Config.Durable != "" {
				durables = append(durables, stream+" "+name)
			}
		}
	}
	slices.Sort(durables)
	require.Equal(t, made, durables, "the account's durables are other than the three the test made")
}
