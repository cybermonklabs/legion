package main

import (
	"os/exec"
	"reflect"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
)

// A listener whose environment still carries the settings of the retired owning mode starts and
// serves: ENVOY_NATS_REPLICAS, ENVOY_STREAM_MAX_BYTES and ENVOY_SESSION_MAX_AGE, each at a value
// the listener's own parsers once refused, and ENVOY_STREAMS_OPERATOR_MADE=1. Each is logged
// exactly once, by name, as set and ignored (warnRetiredSettings), and none changes a store: the
// notification stream and the session bucket carry, after the start, the configuration the
// provisioning step gave them before it. Without the retirement the first value refused the start.
func TestARetiredOwningSettingIsLoggedOnceAndChangesNothing(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	provisionListenerServer(t, uri, nil)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	stores := []string{bus.Stream, "KV_" + bus.SessionBucket}
	configs := func() []natsgo.StreamConfig {
		t.Helper()
		var read []natsgo.StreamConfig
		for _, stream := range stores {
			info, err := js.StreamInfo(stream)
			if err != nil {
				t.Fatalf("read %s: %v", stream, err)
			}
			read = append(read, info.Config)
		}
		return read
	}
	before := configs()
	retired := map[string]string{
		bus.ReplicasEnvVar:            "6",
		bus.StreamMaxBytesEnvVar:      "10GB",
		bus.SessionMaxAgeEnvVar:       "90",
		bus.StreamsOperatorMadeEnvVar: "1",
	}
	var env []string
	for name, value := range retired {
		env = append(env, name+"="+value)
	}
	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), uri, "retired-env-"+id.New(), env...)
	listener.waitHealthy(t)

	output := listener.Output.String()
	for name := range retired {
		if warnings := strings.Count(output, name+" is set and ignored"); warnings != 1 {
			t.Errorf("the listener logged %d warnings naming %s as set and ignored, want exactly one:\n%s", warnings, name, output)
		}
	}
	if after := configs(); !reflect.DeepEqual(after, before) {
		t.Fatalf("the stores after the listener's start = %+v, want the configuration the provisioning step gave them, %+v", after, before)
	}
}

// ENVOY_STREAMS_OPERATOR_MADE=0 asked a start to make and change its streams, the owning mode no
// build runs, so the listener refuses its start naming the variable, before any NATS connect and
// serving nothing (bus.CheckStreamsOperatorMade); a value that names no mode is refused naming the
// variable and the value. Nothing listens at NATS_URLS, so a start that went on would end on the
// connect instead, naming no setting.
func TestStreamsOperatorMadeZeroRefusesTheStart(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")
	for value, want := range map[string]string{
		"0":   bus.StreamsOperatorMadeEnvVar + "=0",
		"yes": `invalid ` + bus.StreamsOperatorMadeEnvVar + ` "yes"`,
	} {
		t.Run(value, func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command(binary)
			cmd.Env = []string{
				"PORT=0",
				"ENVOY_LISTEN_HOST=127.0.0.1",
				"ENVOY_MACHINE_ID=operator-made-" + value,
				"NATS_URLS=nats://127.0.0.1:1",
				"ENVOY_API_TOKEN=" + listenerTestToken,
				bus.StreamsOperatorMadeEnvVar + "=" + value,
			}
			process := refusedStart(t, cmd)
			if output := process.Output.String(); !strings.Contains(output, want) {
				t.Fatalf("the refused start did not name %q:\n%s", want, output)
			}
		})
	}
}
