//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/intake/stores"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Run(func() int { return testnats.Main(m) })) }

// freeAddress is a loopback address no program listens on as it returns.
func freeAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	address := listener.Addr().String()
	require.NoError(t, listener.Close())
	return address
}

// processorProcess starts the built processor with its settings on the NATS servers url
// (proctest.ProgramSettings), each of changes set in place of its own, and answers it and the base
// URL of its metrics port.
func processorProcess(t *testing.T, url string, changes map[string]string) (*cmdtest.Process, string) {
	t.Helper()
	settings := proctest.ProgramSettings(t, url)
	metrics := freeAddress(t)
	settings["ENVOY_INTAKE_METRICS_LISTEN"] = metrics
	settings["ENVOY_INTAKE_ADMIN_LISTEN"] = freeAddress(t)
	for name, value := range changes {
		settings[name] = value
	}
	command := exec.Command(cmdtest.Build(t, name))
	command.Env = proctest.Environ(settings)
	return cmdtest.Start(t, name, command), "http://" + metrics
}

// cliHealth is the processor's answer to GET path on its metrics port; 0 where none came.
func cliHealth(t *testing.T, base, path string) (int, listenerwire.Health) {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, base+path, nil)
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0, listenerwire.Health{}
	}
	defer response.Body.Close()
	var body listenerwire.Health
	require.NoError(t, json.NewDecoder(response.Body).Decode(&body))
	return response.StatusCode, body
}

// awaitCLIHealth waits until the processor answers GET path status, failing at once where it
// exits first.
func awaitCLIHealth(t *testing.T, process *cmdtest.Process, base, path string, status int) listenerwire.Health {
	t.Helper()
	return testwait.Until(t, "processor "+path+" to answer", func() (listenerwire.Health, bool) {
		select {
		case <-process.Exited:
			t.Fatalf("processor exited early: %s", process.Output.String())
		default:
		}
		code, body := cliHealth(t, base, path)
		return body, code == status
	})
}

// requireJSONLines requires every line the process wrote to be one JSON object (R19).
func requireJSONLines(t *testing.T, process *cmdtest.Process) {
	t.Helper()
	for line := range strings.Lines(process.Output.String()) {
		var record map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &record), "a line the processor wrote is no JSON: %s", line)
		require.NotNil(t, record, "a line the processor wrote is JSON null, not an object: %s", line)
	}
}

// --help writes the processor's usage, with each setting of its table and its rule, once, to
// standard output, and exits 0 with no setting given and no NATS server reached.
func TestBuiltProcessorHelpNamesItsSettings(t *testing.T) {
	t.Parallel()
	command := exec.Command(cmdtest.Build(t, name), "--help")
	command.Env = []string{}
	var out, errs bytes.Buffer
	command.Stdout, command.Stderr = &out, &errs
	require.NoError(t, command.Run())
	require.Equal(t, 1, strings.Count(out.String(), "usage: "+name))
	require.Empty(t, errs.String(), "--help writes its usage once, to standard output only")
	for _, row := range processor.Settings() {
		require.Contains(t, out.String(), "  "+row.Name+" ", "--help does not name %s", row.Name)
		require.Contains(t, out.String(), row.RuleText, "--help does not give %s's rule", row.Name)
	}
}

// An argument the processor takes none of is refused, exit 2, naming it, before it reads a
// setting.
func TestBuiltProcessorRefusesAnUnknownArgument(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"serve"}, {"--listen", ":8080"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Parallel()
			command := exec.Command(cmdtest.Build(t, name), args...)
			command.Env = []string{}
			var errs bytes.Buffer
			command.Stderr = &errs
			err := command.Run()
			exit, ok := err.(*exec.ExitError)
			require.True(t, ok, "the processor ran with %q: %v", args, err)
			require.Equal(t, 2, exit.ExitCode(), errs.String())
			require.Contains(t, errs.String(), strings.TrimLeft(args[0], "-"), "the refusal does not name the argument")
		})
	}
}

// A malformed setting stops the built processor's start, exit 2, naming the setting, before it
// listens or dials: each listen address with port 0 and with port 65536, a required setting
// absent, a pod token file that does not exist, a merge window App that is no App id, and a NATS
// seed that is no seed, whose refusal prints none of it. The control starts with its own settings
// and serves its health.
func TestBuiltProcessorRefusesAMalformedSetting(t *testing.T) {
	t.Parallel()
	const notASeed = "SUnot-a-seed-example"
	for _, row := range []struct {
		name, value string
		absent      bool
	}{
		{name: "ENVOY_INTAKE_METRICS_LISTEN", value: "127.0.0.1:0"},
		{name: "ENVOY_INTAKE_METRICS_LISTEN", value: "127.0.0.1:65536"},
		{name: "ENVOY_INTAKE_ADMIN_LISTEN", value: "127.0.0.1:0"},
		{name: "ENVOY_INTAKE_ADMIN_LISTEN", value: "127.0.0.1:65536"},
		{name: "DISPATCH_URL", absent: true},
		{name: "ENVOY_INTAKE_GITHUB_READ_PROFILE", absent: true},
		{name: processor.PodTokenFileSetting, absent: true},
		{name: processor.PodTokenFileSetting, value: "/nonexistent/envoy-intake-pod-token"},
		{name: "ENVOY_MERGE_WINDOW_APP_ID", value: "01"},
		{name: bus.NkeySeedEnvVar, value: notASeed},
	} {
		t.Run(row.name+"="+row.value, func(t *testing.T) {
			t.Parallel()
			settings := proctest.ProgramSettings(t, "nats://"+testport.Refused(t))
			if row.absent {
				delete(settings, row.name)
			} else {
				settings[row.name] = row.value
			}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, cmdtest.Build(t, name))
			command.Env = proctest.Environ(settings)
			var errs bytes.Buffer
			command.Stderr = &errs
			err := command.Run()
			exit, ok := err.(*exec.ExitError)
			require.True(t, ok, "the processor started with %s=%q: %v\n%s", row.name, row.value, err, errs.String())
			require.Equal(t, 2, exit.ExitCode(), errs.String())
			require.Contains(t, errs.String(), row.name)
			require.Contains(t, errs.String(), "processor settings refused")
			require.NotContains(t, errs.String(), notASeed, "the refusal prints the seed")
		})
	}
	t.Run("control: its own settings", func(t *testing.T) {
		t.Parallel()
		process, metrics := processorProcess(t, "nats://"+testport.Refused(t), nil)
		health := awaitCLIHealth(t, process, metrics, "/readyz", 503)
		require.Equal(t, listenerwire.HealthStarting, health.Status)
		require.NotContains(t, process.Output.String(), "settings refused")
	})
}

// The built processor serves its health from its start (R19): starting while it waits for NATS,
// with an Error naming what it waits for (/healthz 200, /readyz 503), and healthy once its stores
// are open and it runs (200, 200). It processes a delivery, and at SIGTERM answers degraded with
// its gate accepting failing (200, 503), drains and exits 0 within 30 seconds, every line it wrote
// one JSON object.
func TestBuiltProcessorCLIProcessesAndStops(t *testing.T) {
	t.Parallel()
	t.Run("starting", func(t *testing.T) {
		t.Parallel()
		process, metrics := processorProcess(t, "nats://"+testport.Refused(t), nil)
		health := awaitCLIHealth(t, process, metrics, "/readyz", 503)
		require.Equal(t, listenerwire.HealthStarting, health.Status)
		require.Contains(t, health.Error, "NATS")
		code, health := cliHealth(t, metrics, "/healthz")
		require.Equal(t, 200, code)
		require.Equal(t, listenerwire.HealthStarting, health.Status)
	})
	t.Run("ready, processes, stops", func(t *testing.T) {
		t.Parallel()
		rig := proctest.NewRig(t)
		receiver := rig.StartReceiver(t, intaketest.ReceiverSetup{})
		process, metrics := processorProcess(t, rig.URL, nil)
		awaitCLIHealth(t, process, metrics, "/readyz", 200)
		code, health := cliHealth(t, metrics, "/healthz")
		require.Equal(t, 200, code)
		require.Equal(t, listenerwire.HealthHealthy, health.Status)
		slack := []byte(`{"type":"event_callback","event_id":"cli-processor-slack","event":{"type":"app_mention","channel":"C123ABC456","user":"U061F7AUR","text":"hello","ts":"1515449522.000016"}}`)
		require.Equal(t, 200, intaketest.Send(t, intaketest.SlackRequest(t, receiver.URL(t, delivery.Slack), slack, time.Now())))
		testwait.Until(t, "the Slack event processed", func() (uint64, bool) {
			stored := rig.Stored(t)
			return stored, stored == 0
		})
		signalled := process.Terminate(t)
		health = awaitCLIHealth(t, process, metrics, "/readyz", 503)
		require.Equal(t, listenerwire.HealthDegraded, health.Status)
		require.Contains(t, health.Error, "accepting")
		process.WaitExit(t, "SIGTERM")
		require.Zero(t, process.Cmd.ProcessState.ExitCode(), process.Output.String())
		require.Less(t, time.Since(signalled), processor.DrainLimit)
		requireJSONLines(t, process)
		for _, line := range []string{processor.StartedLine, processor.ReadyLine, processor.StoppedLine} {
			require.Contains(t, process.Output.String(), line)
		}
	})
}

// A second SIGTERM ends the processor at once, with a nonzero exit (R19): during its drain,
// which a NATS server that stopped answering holds; and during its start, where the first signal
// already ends a start that holds nothing within a second.
func TestBuiltProcessorSecondSignalEndsBootAndDrain(t *testing.T) {
	// Not parallel: it reads the one-second bound of a real process's exit.
	t.Run("boot", func(t *testing.T) {
		process, metrics := processorProcess(t, "nats://"+testport.Refused(t), nil)
		awaitCLIHealth(t, process, metrics, "/readyz", 503)
		first := process.Terminate(t)
		process.WaitExit(t, "the first signal during the start")
		require.Less(t, time.Since(first), time.Second, "the first signal during the start did not end it at once")
	})
	t.Run("drain", func(t *testing.T) {
		server, url := testnats.Start(t)
		proctest.NewRigOn(t, url, 1)
		process, metrics := processorProcess(t, url, nil)
		awaitCLIHealth(t, process, metrics, "/readyz", 200)
		resume := server.Freeze(t)
		defer resume()
		process.Terminate(t)
		health := awaitCLIHealth(t, process, metrics, "/readyz", 503)
		require.Equal(t, listenerwire.HealthDegraded, health.Status)
		second := time.Now()
		require.NoError(t, process.Cmd.Process.Signal(syscall.SIGTERM))
		process.WaitExit(t, "the second signal")
		require.NotZero(t, process.Cmd.ProcessState.ExitCode())
		require.Less(t, time.Since(second), time.Second)
	})
}

// The processor refuses to start, naming the store, while a store or a durable it uses is absent,
// and makes none (R3; the processor's rows of TestEachProgramRefusesToStartWithoutItsStores, here
// through the built program): one row for each store and durable of the declaration, the pending
// stream, its durable and the pending body store among them, and the CI fold's bucket
// envoy_ci_state. The control starts beside every store.
func TestEachProgramRefusesToStartWithoutItsStores(t *testing.T) {
	t.Parallel()
	type absent struct{ name, stream, kind string }
	var rows []absent
	for _, store := range stores.Declared(1) {
		switch {
		case store.Stream != nil:
			rows = append(rows, absent{name: store.Name, stream: store.Name, kind: "stream"})
			for _, durable := range store.Consumers {
				rows = append(rows, absent{name: durable.Durable, stream: store.Name, kind: "durable"})
			}
		case store.KeyValue != nil:
			rows = append(rows, absent{name: store.Name, stream: "KV_" + store.Name, kind: "bucket"})
		case store.Object != nil:
			rows = append(rows, absent{name: store.Name, stream: "OBJ_" + store.Name, kind: "object store"})
		}
	}
	rows = append(rows, absent{name: bus.CIStateBucket, stream: "KV_" + bus.CIStateBucket, kind: "bucket"})
	for _, durable := range []string{bus.IntakeGitHubDurable, bus.IntakeSlackDurable, bus.IntakeCIPendingDurable} {
		require.True(t, slices.ContainsFunc(rows, func(row absent) bool { return row.name == durable }), "no row for the durable %s", durable)
	}
	for _, row := range rows {
		t.Run(row.name+" absent", func(t *testing.T) {
			t.Parallel()
			rig := proctest.NewRig(t)
			if row.kind == "durable" {
				require.NoError(t, rig.JS.DeleteConsumer(row.stream, row.name))
			} else {
				require.NoError(t, rig.JS.DeleteStream(row.stream))
			}
			process, _ := processorProcess(t, rig.URL, nil)
			process.WaitExit(t, "the refusal of an absent "+row.kind)
			require.Equal(t, 1, process.Cmd.ProcessState.ExitCode(), process.Output.String())
			require.Contains(t, process.Output.String(), row.name)
			require.Contains(t, process.Output.String(), "processor start failed")
			if row.kind == "durable" {
				_, err := rig.JS.ConsumerInfo(row.stream, row.name)
				require.ErrorIs(t, err, natsgo.ErrConsumerNotFound, "the processor made the durable %s", row.name)
			} else {
				_, err := rig.JS.StreamInfo(row.stream)
				require.ErrorIs(t, err, natsgo.ErrStreamNotFound, "the processor made the %s %s", row.kind, row.name)
			}
		})
	}
	t.Run("control: every store present", func(t *testing.T) {
		t.Parallel()
		rig := proctest.NewRig(t)
		process, metrics := processorProcess(t, rig.URL, nil)
		awaitCLIHealth(t, process, metrics, "/readyz", 200)
	})
}
