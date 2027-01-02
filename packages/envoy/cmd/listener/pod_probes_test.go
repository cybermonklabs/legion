package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
)

const hubListenerLoopback = "http://127.0.0.1:9020"

type listenerProbe struct {
	Exec *struct {
		Command []string `json:"command"`
	} `json:"exec"`
}

func hubProbes(t *testing.T) (map[string]listenerProbe, string) {
	t.Helper()
	const path = "../../infra/gcp/testdata/clustered-hub-listener-pod.golden"
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var pod struct {
		Spec struct {
			Containers []struct {
				Name                                        string
				StartupProbe, LivenessProbe, ReadinessProbe *listenerProbe
			}
		}
	}
	if err := json.Unmarshal(raw, &pod); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	for _, c := range pod.Spec.Containers {
		if c.Name != "listener" {
			continue
		}
		probes := make(map[string]listenerProbe, 3)
		for name, probe := range map[string]*listenerProbe{"startupProbe": c.StartupProbe, "livenessProbe": c.LivenessProbe, "readinessProbe": c.ReadinessProbe} {
			if probe == nil || probe.Exec == nil || len(probe.Exec.Command) == 0 {
				t.Fatalf("container %s in %s has no %s.exec command", c.Name, path, name)
			}
			probes[name] = *probe
		}
		return probes, path
	}
	t.Fatalf("%s has no listener container", path)
	return nil, ""
}

func hubProbeRoute(t *testing.T, path, name string, probe listenerProbe) (string, int) {
	t.Helper()
	at := -1
	for i, arg := range probe.Exec.Command {
		if !strings.HasPrefix(arg, hubListenerLoopback+"/") {
			continue
		}
		if at >= 0 {
			t.Fatalf("the %s of %s, %q, names %s in more than one argument", name, path, probe.Exec.Command, hubListenerLoopback)
		}
		at = i
	}
	if at < 0 {
		t.Fatalf("the %s of %s, %q, asks no route of %s", name, path, probe.Exec.Command, hubListenerLoopback)
	}
	return strings.TrimPrefix(probe.Exec.Command[at], hubListenerLoopback), at
}

func runHubProbe(t *testing.T, path, name string, probe listenerProbe, port int) (int, string) {
	t.Helper()
	route, at := hubProbeRoute(t, path, name, probe)
	command := slices.Clone(probe.Exec.Command)
	command[at] = "http://127.0.0.1:" + strconv.Itoa(port) + route
	if _, err := exec.LookPath(command[0]); err != nil {
		t.Fatalf("%s, which the %s of %s runs, is not on PATH; the listener's image carries it, and this test fails rather than skips", command[0], name, path)
	}
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatalf("run the %s %q: %v", name, command, err)
		}
		return exit.ExitCode(), stderr.String()
	}
	return 0, stderr.String()
}

const curlHTTPError = 22

const hubProbeWindow = 60

// A listener whose NATS refuses its start stays up and not ready for as long as the refusal lasts
// (the start rule, README.md "Start: what ends it and what it waits out"), and the probes of the
// pod gcp:ClusteredNatsHub renders, read out of its golden, never restart it. The NATS grant here
// refuses the copied CI state bucket. Through more than hubProbeWindow runs of each probe, the
// startup and liveness probes, curl -sS of /livez, exit 0 at every run, so the kubelet never counts
// a failure toward a restart, and the readiness probe exits 22 at every run, so the pod stays out
// of its Service; the process never exits. The window is compressed:
// the runs follow one another instead of coming 10 s apart, which changes nothing a run answers,
// since /livez answers 204 without reading NATS from the listener's first answer on and /healthz
// answers 503 "starting" until the start completes, whenever it is asked.
func TestHubListenerProbesNeverRestartAListenerWhoseNATSRefusesItsStart(t *testing.T) {
	t.Parallel()
	probes, path := hubProbes(t)

	seed, public := testnats.User(t)
	server, uri := testnats.StartConfig(t, testnats.GrantedUsersConfig(testnats.StaticUser{
		NKey: public, Publish: []string{">"}, Subscribe: []string{">"},
	}), []string{"-js"}, false)
	env := []string{"NATS_NKEY_SEED=" + seed}
	listenertest.Provision(t, uri, env)
	if err := server.Reload(t, bucketDeniedConfig(public, bus.CIStateBucket)); err != nil {
		t.Fatalf("refuse the CI state bucket after provisioning: %v", err)
	}
	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), uri, "box-hub-refused", append(env, githubWebhookEnv...)...)
	listener.WaitForOutput(t, "envoy-listener listening")
	awaitRefusedBucketNamed(t, listener, bus.CIStateBucket, "the NATS grant refused its "+bus.CIStateBucket+" bucket")

	runs := 0
	for deadline := time.Now().Add(60 * time.Second); runs <= hubProbeWindow; runs++ {
		if time.Now().After(deadline) {
			t.Fatalf("within 60 s the probes ran %d times while the NATS grant refused %s, want more than %d runs:\n%s",
				runs, bus.CIStateBucket, hubProbeWindow, listener.Output.String())
		}
		select {
		case <-listener.Exited:
			t.Fatalf("the listener exited while the NATS grant refused its %s bucket, at probe run %d:\n%s", bus.CIStateBucket, runs+1, listener.Output.String())
		default:
		}
		for _, name := range []string{"startupProbe", "livenessProbe"} {
			if status, stderr := runHubProbe(t, path, name, probes[name], listener.port); status != 0 {
				t.Fatalf("the %s of %s exits %d at run %d while the NATS grant refuses the start (stderr %q), want 0: a failure counts toward the container's restart:\n%s",
					name, path, status, runs+1, stderr, listener.Output.String())
			}
		}
		if status, stderr := runHubProbe(t, path, "readinessProbe", probes["readinessProbe"], listener.port); status != curlHTTPError {
			t.Fatalf("the readiness probe of %s exits %d at run %d while the NATS grant refuses the start (stderr %q), want %d:\n%s",
				path, status, runs+1, stderr, curlHTTPError, listener.Output.String())
		}
	}
	t.Logf("%d runs of each probe of %s while the grant refused the %s bucket: startup and liveness passed at each, readiness failed at each", runs, path, bus.CIStateBucket)
}
