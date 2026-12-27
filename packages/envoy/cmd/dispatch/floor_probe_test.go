package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

const belowFloorMarker = "listener-protocol@0"

var admittedFloorProbe = regexp.MustCompile(`(?m)^envoy_dispatch_listener_floor_probes_admitted_total\{hub="([^"]*)"\} (\d+)$`)

func admittedFloorProbes(t *testing.T, process *dispatchProcess) map[string]int {
	t.Helper()
	admitted := map[string]int{}
	for _, sample := range admittedFloorProbe.FindAllStringSubmatch(scrapeMetrics(t, process), -1) {
		count, err := strconv.Atoi(sample[2])
		if err != nil {
			t.Fatalf("read the count of %q: %v", sample[0], err)
		}
		admitted[sample[1]] = count
	}
	return admitted
}

func requireNoFloorProbeAdmitted(t *testing.T, which string, process *dispatchProcess) {
	t.Helper()
	for hub, count := range admittedFloorProbes(t, process) {
		if count != 0 {
			t.Fatalf("%s counted %d admitted floor probes of hub %s, want none:\n%s", which, count, hub, process.Output)
		}
	}
}

func awaitFloorProbesAdmitted(t *testing.T, process *dispatchProcess, natsURL string, atLeast int, meanwhile func()) {
	t.Helper()
	hub := strings.TrimPrefix(natsURL, "nats://")
	waitUntil(t, time.Minute, fmt.Sprintf("Dispatch to count %d admitted floor probes of hub %s", atLeast, hub), func() bool {
		meanwhile()
		return admittedFloorProbes(t, process)[hub] >= atLeast
	})
}

type markedConnection struct {
	Name string     `json:"name"`
	User string     `json:"authorized_user"`
	Stop *time.Time `json:"stop"`
}

func belowFloorConnections(t *testing.T, server *testnats.Server) []markedConnection {
	t.Helper()
	endpoint := server.MonitorURL() + "/connz?state=all&auth=1&limit=65536"
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, endpoint, nil)
	if err != nil {
		t.Fatalf("build the connection listing: %v", err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET %s: %v", endpoint, err)
	}
	defer func() { _ = response.Body.Close() }()
	var listing struct {
		Connections []markedConnection `json:"connections"`
	}
	if err := json.NewDecoder(response.Body).Decode(&listing); err != nil {
		t.Fatalf("decode %s: %v", endpoint, err)
	}
	return slices.DeleteFunc(listing.Connections, func(connection markedConnection) bool {
		return !slices.Contains(strings.Fields(connection.Name), belowFloorMarker)
	})
}

func awaitFloorProbesClosed(t *testing.T, server *testnats.Server) {
	t.Helper()
	waitUntil(t, time.Minute, "every floor probe's connection to close", func() bool {
		return !slices.ContainsFunc(belowFloorConnections(t, server), func(connection markedConnection) bool {
			return connection.Stop == nil
		})
	})
}

func requireServing(t *testing.T, processes ...*dispatchProcess) {
	t.Helper()
	for _, process := range processes {
		requireReadyz(t, process.url(""), 10*time.Second)
		if status, health := process.health(t); status != http.StatusOK || !health.OK {
			t.Fatalf("/healthz = %d %+v, want 200 and ok:\n%s", status, health, process.Output)
		}
	}
}

func TestAServingDispatchProbesTheListenerFloorOnceRelease1IsArmed(t *testing.T) {
	t.Parallel()
	database := storetest.OpenRelease1Mapping(t)
	server, natsURL := multiprocessNATS(t)
	dispatchSlots.reserve(t, 2)
	start := func(credential map[string]string) *dispatchProcess {
		t.Helper()
		env := map[string]string{"DISPATCH_TEST_FLOOR_PROBE_INTERVAL": "100ms"}
		maps.Copy(env, credential)
		process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
			NATSURL: natsURL, SkipProvision: true, SigningKey: multiprocessSigningKey, Env: env,
		})
		process.waitHealthy(t)
		return process
	}
	service := start(map[string]string{natscred.ServiceTokenFileEnvVar: writeFile(t, "nats-token", "example-service-token")})
	anonymous := start(nil)

	testwait.Span(t, 2*time.Second, "twenty probe intervals in which a process that probes before the arm would connect")
	if probes := belowFloorConnections(t, server); len(probes) != 0 {
		t.Fatalf("before release 1's arm the hub took below-floor connections %+v, want none", probes)
	}
	if count, served := admittedFloorProbes(t, service)[strings.TrimPrefix(natsURL, "nats://")]; !served || count != 0 {
		t.Errorf("before release 1's arm the hub's series is served %t at %d, want served at 0, so that the first admission is an increase", served, count)
	}

	storetest.ArmRelease1Mapping(t, database)
	awaitFloorProbesAdmitted(t, service, natsURL, 3, func() { requireServing(t, service, anonymous) })
	awaitFloorProbesClosed(t, server)
	requireNoFloorProbeAdmitted(t, "the process with no service token", anonymous)
	for _, probe := range belowFloorConnections(t, server) {
		if probe.User != natscred.ServiceUser {
			t.Fatalf("a process that presents no service token opened the below-floor connection %+v", probe)
		}
	}
}
