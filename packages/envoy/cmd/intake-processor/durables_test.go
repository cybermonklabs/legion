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
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/held"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/testnats"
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

// Canonical provisioning can add unrelated fixed consumers, so fixture counts cannot attribute creation.
func TestNeitherProgramMakesADurableOrAConsumerOnTheDeliveryStream(t *testing.T) {
	t.Parallel()
	rig := proctest.NewRig(t)
	provisioned := accountDurables(t, rig.Conn)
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

	require.Equal(t, provisioned, accountDurables(t, rig.Conn), "the account's durables are other than those the rig made before the programs started")
}

// The legacy listings hide request errors, so two incomplete snapshots could otherwise match.
func accountDurables(t *testing.T, conn *natsgo.Conn) []string {
	t.Helper()
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	require.NoError(t, err)
	ctx := testnats.Context(t)
	names := js.StreamNames(ctx)
	var streams []string
	for name := range names.Name() {
		streams = append(streams, name)
	}
	require.NoError(t, names.Err(), "list the account's streams")
	var durables []string
	for _, name := range streams {
		stream, err := js.Stream(ctx, name)
		require.NoError(t, err, "read the stream %s", name)
		consumers := stream.ListConsumers(ctx)
		for info := range consumers.Info() {
			if info.Config.Durable != "" {
				durables = append(durables, name+" "+info.Name)
			}
		}
		require.NoError(t, consumers.Err(), "list the consumers of %s", name)
	}
	slices.Sort(durables)
	return durables
}
