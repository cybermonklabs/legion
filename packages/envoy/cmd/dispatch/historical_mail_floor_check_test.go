package main

import (
	"bytes"
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// check-historical-mail-floor, run under exactly Dispatch's grant, exits 0 with the floor answered
// while the way back's floor-only process, envoy-listener serve-historical-mail-floor under exactly
// the cluster listener's grant, serves, and names that process as the responder, and exits 3 naming
// no responders before it starts and after it stops.
func TestTheHistoricalMailFloorCheckExitsZeroOnlyWhileAFloorOnlyProcessServes(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	const machine = "floor-check"
	listenerSeed, listenerPublic := testnats.User(t)
	dispatchSeed, dispatchPublic := testnats.User(t)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: listenerPublic, Grant: grantOf(natsgrant.Listener(machine, natslayout.StoreAccountWords()))},
		testnats.GrantedUser{Public: dispatchPublic, Grant: grantOf(natsgrant.Dispatch(machine, natslayout.StoreAccountWords()))},
	)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := jetstream.New(admin)
	require.NoError(t, err)
	_, err = js.CreateStream(ctx, jetstream.StreamConfig{
		Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Storage: jetstream.FileStorage,
		Retention: jetstream.LimitsPolicy, Metadata: map[string]string{bus.StreamIDMetadataKey: "floor-check-fixture"},
	})
	require.NoError(t, err)
	custody := bustest.Client(t, server.AdminURL, bus.WithEnvironment(testnats.SeedOnly("")))
	listed, err := custody.ServeControllerDelivery(ctx, func(_ context.Context, operation string, _ []byte) bus.ControllerDeliveryAnswer {
		if operation != bus.ControllerHistoricalMailListOperation {
			return bus.ControllerDeliveryAnswer{Error: "unexpected operation " + operation}
		}
		return bus.ControllerDeliveryAnswer{Value: []byte(`{"rows":[],"total":0}`)}
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = listed.Unsubscribe() })
	env := bootEnvironment(map[string]string{"NATS_URLS": server.URL(), "NATS_NKEY_SEED": dispatchSeed})
	check := func(t *testing.T, want int, says string) {
		t.Helper()
		var out, stderr bytes.Buffer
		code := runSubcommand(ctx, []string{"check-historical-mail-floor"}, env, &out, &stderr)
		require.Equal(t, want, code, "stdout %q, stderr %q", out.String(), stderr.String())
		require.Contains(t, out.String()+stderr.String(), says)
	}

	check(t, 3, "no responders")
	floor := exec.Command(cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-listener", Dir: "../listener"}), "serve-historical-mail-floor")
	floor.Dir = t.TempDir()
	floor.Env = []string{"NATS_URLS=" + server.URL(), "NATS_NKEY_SEED=" + listenerSeed, "ENVOY_MACHINE_ID=" + machine}
	process := cmdtest.Start(t, "the floor-only process", floor)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the output of the floor-only process:\n%s", process.Output.String())
		}
	})
	testwait.Until(t, "the floor-only process's ready line", func() (string, bool) {
		select {
		case <-process.Exited:
			return "the floor-only process exited:\n" + process.Output.String(), true
		default:
		}
		return process.Output.String(), strings.Contains(process.Output.String(), "historical mailbox floor ready")
	})
	require.Contains(t, process.Output.String(), "historical mailbox floor ready", "the floor-only process exited before its ready line")

	check(t, 0, "historical mailbox floor answered, source unsnapshotted, responder "+bus.HistoricalMailFloorSnapshotResponder)
	process.Terminate(t)
	process.WaitExit(t, "SIGTERM")
	check(t, 3, "no responders")
}
