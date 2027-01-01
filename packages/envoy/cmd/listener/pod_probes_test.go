package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	natsgo "github.com/nats-io/nats.go"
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

func requireHubProbeRoutes(t *testing.T, probes map[string]listenerProbe, path string) {
	t.Helper()
	for name, want := range map[string]string{"startupProbe": "/livez", "livenessProbe": "/livez", "readinessProbe": "/healthz"} {
		if route, _ := hubProbeRoute(t, path, name, probes[name]); route != want {
			t.Fatalf("the %s of %s asks %s, want %s", name, path, route, want)
		}
	}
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

func hubInterestsServed(t *testing.T, listener *listenerProcess) (listed, sampled bool) {
	t.Helper()
	status, _ := callListener(t, listener.port, http.MethodGet, "/v1/interests/", "")
	code, scrape := do(t, mustRequest(t, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(listener.port)+"/metrics"))
	if code != http.StatusOK || !strings.Contains(scrape, "# TYPE envoy_active_interests gauge\n") {
		t.Fatalf("/metrics answered %d without the TYPE line of envoy_active_interests:\n%s", code, scrape)
	}
	for line := range strings.SplitSeq(scrape, "\n") {
		if strings.HasPrefix(line, "envoy_active_interests ") {
			sampled = true
		}
	}
	return status == http.StatusOK, sampled
}

func serveListRig(t *testing.T, rig *listRig) int {
	t.Helper()
	server := httptest.NewServer(rig.handler)
	t.Cleanup(server.Close)
	return server.Listener.Addr().(*net.TCPAddr).Port
}

func rigHealth(t *testing.T, rig *listRig) (int, string) {
	t.Helper()
	response := rig.get("/healthz")
	var body listenerwire.Health
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatalf("decode the /healthz answer (status %d): %v", response.StatusCode, err)
	}
	return response.StatusCode, body.Status
}

// TestHubListenerIsReadyOnlyOnceItsV1Serves ties the readiness probe gcp:ClusteredNatsHub renders
// for this command's pod to this listener: the probe's command, read out of the pod's golden, is
// run against the listener's own port in place of the pod's 9020.
//
// A listener started before its NATS answers: while NATS is away the start waits for it, /v1 stays
// closed, so GET /v1/interests/ answers the refilling 503 and /metrics carries
// envoy_active_interests' HELP and TYPE lines and no sample, and the probe exits 22, curl -f's
// status for the 503 "starting" /healthz answers: the pod is not Ready, so its Service sends it
// nothing and the rolling update keeps the old pod serving. Once NATS answers, the probe passes,
// and at its first pass GET /v1/interests/ answers 200 and the scrape carries the sample, since
// main publishes what /healthz reads only after openV1Routes.
//
// A listener whose /v1 is open before its interest copy has completed a first read, as the start
// leaves it when its 30 s wait for the interest watcher runs out or that watcher's first scan timed
// out: with that read held (newListRig), GET /v1/interests/<session_id> answers 200 from the bucket,
// so /v1 is open, while the list answers the refilling 503 and /metrics has no sample, and the
// probe exits 22, /healthz answering 503 "starting"; once the read completes the list answers 200
// and the probe passes. The readiness probe holds both gates, not a startup probe such as a scrape
// of /metrics with 60 failures allowed, because a listener whose NATS refuses or does not answer
// at its start stays up and not ready for as long as that lasts, which such a startup probe would
// end with a restart every ten minutes
// (TestHubListenerProbesNeverRestartAListenerWhoseNATSRefusesItsStart).
func TestHubListenerIsReadyOnlyOnceItsV1Serves(t *testing.T) {
	t.Parallel()
	probes, path := hubProbes(t)
	requireHubProbeRoutes(t, probes, path)
	ready := probes["readinessProbe"]

	t.Run("NATS away at the start", func(t *testing.T) {
		server, uri := testnats.Start(t)
		listenertest.Provision(t, uri, nil)
		server.Stop(t)
		listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), uri, "box-hub-ready")
		listener.WaitForOutput(t, "envoy-listener listening")
		if status, stderr := runHubProbe(t, path, "readinessProbe", ready, listener.port); status != curlHTTPError {
			t.Fatalf("the readiness probe of %s exits %d while NATS is away (stderr %q), want %d:\n%s", path, status, stderr, curlHTTPError, listener.Output.String())
		}
		if listed, sampled := hubInterestsServed(t, listener); listed || sampled {
			t.Fatalf("while NATS is away GET /v1/interests/ answered 200 (%v) or /metrics has the envoy_active_interests sample (%v), want neither", listed, sampled)
		}
		select {
		case <-listener.Exited:
			t.Fatalf("the listener exited while NATS was away:\n%s", listener.Output.String())
		default:
		}

		server.Start(t)
		var status int
		if !testwait.Holds(30*time.Second, 100*time.Millisecond, func() bool {
			var stderr string
			status, stderr = runHubProbe(t, path, "readinessProbe", ready, listener.port)
			if status == 0 {
				return true
			}
			if status != curlHTTPError {
				t.Fatalf("the readiness probe of %s exits %d (stderr %q) after NATS answered, want %d until it passes:\n%s", path, status, stderr, curlHTTPError, listener.Output.String())
			}
			return false
		}) {
			t.Fatalf("the readiness probe of %s still exits %d 30 s after NATS answered:\n%s", path, status, listener.Output.String())
		}
		if listed, sampled := hubInterestsServed(t, listener); !listed || !sampled {
			t.Fatalf("at the readiness probe's first pass GET /v1/interests/ answered 200: %v, and /metrics has the envoy_active_interests sample: %v; want both", listed, sampled)
		}
	})

	t.Run("the interest copy's first read held", func(t *testing.T) {
		const gauge, sessionID = "envoy_active_interests", "ses_hub_first_read"
		held, release := newRelease(t)
		rig := newListRig(t, listRigOptions{release: map[string]<-chan struct{}{"interest": held}, receiving: "box-hub-first-read"})
		rig.register(t, sessionID)
		port := serveListRig(t, rig)
		if response := rig.get("/v1/interests/" + sessionID); response.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(response.Body)
			t.Fatalf("GET /v1/interests/%s answered %d %s while the interest copy's first read is held, want 200: /v1 is open", sessionID, response.StatusCode, body)
		}
		assertListRefilling(t, rig.get("/v1/interests/"))
		rig.assertNoSample(t, gauge)
		if status, stderr := runHubProbe(t, path, "readinessProbe", ready, port); status != curlHTTPError {
			code, word := rigHealth(t, rig)
			t.Fatalf("the readiness probe of %s exits %d while /v1 is open and the interest copy's first read is held (stderr %q, /healthz %d %q), want %d", path, status, stderr, code, word, curlHTTPError)
		}
		if code, word := rigHealth(t, rig); code != http.StatusServiceUnavailable || word != listenerwire.HealthStarting {
			t.Fatalf("/healthz answered %d %q while the interest copy's first read is held, want 503 %q", code, word, listenerwire.HealthStarting)
		}

		release()
		waitFor(t, "GET /v1/interests/ to answer 200 once the interest copy's first read completed", func() bool {
			return rig.get("/v1/interests/").StatusCode == http.StatusOK
		})
		rig.assertSample(t, gauge, 1)
		if status, stderr := runHubProbe(t, path, "readinessProbe", ready, port); status != 0 {
			code, word := rigHealth(t, rig)
			t.Fatalf("the readiness probe of %s exits %d once the interest copy's first read completed (stderr %q, /healthz %d %q), want 0", path, status, stderr, code, word)
		}
	})
}

type heldRewatch struct {
	kvCache
	release <-chan struct{}
}

func (c heldRewatch) Rewatch(ctx context.Context, conn *natsgo.Conn) error {
	select {
	case <-c.release:
		return c.kvCache.Rewatch(ctx, conn)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// A pod that has been Ready stays Ready while its interest copy reads its bucket again: only the
// copy's first read gates /healthz (firstReadiness). The NATS server goes away and comes back, as
// a blip does to every pod of the machine at once; the copy stops following its bucket at the
// disconnect and is past its stale bound when NATS answers again, and the reconnect hook's read of
// the interest bucket is held (heldRewatch). Through the outage /healthz answers 503, as it does
// whenever NATS does not answer its flush. Once NATS answers, /healthz answers 200, never
// "starting", and the readiness probe gcp:ClusteredNatsHub renders, read out of the pod's golden,
// exits 0, while GET /v1/interests/ answers its own refilling 503 with no envoy_active_interests
// sample. Once the read completes the list answers 200 with every session, and the probe still
// passes. Readiness that followed the copy at all times would leave the machine's Service with no
// endpoints after such a blip, and every route would fail, not only the list.
func TestAReadyListenerStaysReadyWhileItsInterestCopyReadsAgainAfterAReconnect(t *testing.T) {
	t.Parallel()
	probes, path := hubProbes(t)
	requireHubProbeRoutes(t, probes, path)
	ready := probes["readinessProbe"]
	const gauge = "envoy_active_interests"

	held, release := newRelease(t)
	rig := newListRig(t, listRigOptions{receiving: "box-hub-reread", hookCaches: func(caches []listenerCache) []listenerCache {
		hooked := slices.Clone(caches)
		for i, c := range hooked {
			if c.name == "interest" {
				hooked[i].cache = heldRewatch{kvCache: c.cache, release: held}
			}
		}
		return hooked
	}})
	ids := []string{"ses_reread_a", "ses_reread_b"}
	rig.seed(t, ids...)
	port := serveListRig(t, rig)
	if status, stderr := runHubProbe(t, path, "readinessProbe", ready, port); status != 0 {
		code, word := rigHealth(t, rig)
		t.Fatalf("the readiness probe of %s exits %d once the interest copy has been read (stderr %q, /healthz %d %q), want 0", path, status, stderr, code, word)
	}

	rig.server.Stop(t)
	rig.awaitDisconnect(t)
	rig.clock.Advance(staleBound + time.Second)
	if code, word := rigHealth(t, rig); code != http.StatusServiceUnavailable {
		t.Fatalf("/healthz answered %d %q while NATS is away, want 503: the flush fails", code, word)
	}
	rig.server.Start(t)

	var code int
	var word string
	if !testwait.Holds(30*time.Second, 100*time.Millisecond, func() bool {
		code, word = rigHealth(t, rig)
		if word == listenerwire.HealthStarting {
			t.Fatalf("/healthz answered %d %q after NATS answered again while the pod's interest copy reads its bucket again, want no \"starting\": only the copy's first read gates readiness", code, word)
		}
		if code != http.StatusOK {
			return false
		}
		status, _ := runHubProbe(t, path, "readinessProbe", ready, port)
		return status == 0
	}) {
		t.Fatalf("30 s after NATS answered again /healthz still answers %d %q, want 200 and the readiness probe of %s passing", code, word, path)
	}
	assertListRefilling(t, rig.get("/v1/interests/"))
	rig.assertNoSample(t, gauge)

	release()
	waitFor(t, "GET /v1/interests/ to answer 200 once the reconnect's read of the interest bucket completed", func() bool {
		return rig.get("/v1/interests/").StatusCode == http.StatusOK
	})
	if got := rig.interestIDs(t); !slices.Equal(got, ids) {
		t.Fatalf("GET /v1/interests/ lists %v once the read completed, want %v", got, ids)
	}
	if status, stderr := runHubProbe(t, path, "readinessProbe", ready, port); status != 0 {
		code, word := rigHealth(t, rig)
		t.Fatalf("the readiness probe of %s exits %d once the interest copy's read completed (stderr %q, /healthz %d %q), want 0", path, status, stderr, code, word)
	}
}

const hubProbeWindow = 60

// A listener whose NATS refuses its start stays up and not ready for as long as the refusal lasts
// (the start rule, README.md "Start: what ends it and what it waits out"), and the probes of the
// pod gcp:ClusteredNatsHub renders, read out of its golden, never restart it. The NATS grant here
// refuses the copied session bucket. Through more than hubProbeWindow runs of each probe, the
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
	if err := server.Reload(t, bucketDeniedConfig(public, bus.SessionBucket)); err != nil {
		t.Fatalf("refuse the session bucket after provisioning: %v", err)
	}
	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), uri, "box-hub-refused", env...)
	listener.WaitForOutput(t, "envoy-listener listening")
	awaitRefusedBucketNamed(t, listener, bus.SessionBucket, "the NATS grant refused its "+bus.SessionBucket+" bucket")

	runs := 0
	for deadline := time.Now().Add(60 * time.Second); runs <= hubProbeWindow; runs++ {
		if time.Now().After(deadline) {
			t.Fatalf("within 60 s the probes ran %d times while the NATS grant refused %s, want more than %d runs:\n%s",
				runs, bus.SessionBucket, hubProbeWindow, listener.Output.String())
		}
		select {
		case <-listener.Exited:
			t.Fatalf("the listener exited while the NATS grant refused its %s bucket, at probe run %d:\n%s", bus.SessionBucket, runs+1, listener.Output.String())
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
	t.Logf("%d runs of each probe of %s while the grant refused the %s bucket: startup and liveness passed at each, readiness failed at each", runs, path, bus.SessionBucket)
}
