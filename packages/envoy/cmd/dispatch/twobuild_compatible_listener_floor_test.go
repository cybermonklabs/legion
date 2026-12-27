//go:build twobuild

package main

import (
	"io"
	"maps"
	"net/http"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

const previousBrokerBuildVariable = "DISPATCH_PREVIOUS_BROKER_BUILD"

const (
	activatedProbeAccount  = "system:serviceaccount:example-ns:example-activated"
	unmigratedProbeAccount = "system:serviceaccount:example-ns:example-unmigrated"
	activatedProbeUser     = "dispatch/activated"
	unmigratedProbeUser    = "dispatch/unmigrated"
)

var (
	brokerMetricsAddress = regexp.MustCompile(`"broker metrics listening"[^\n]*"addr":"([^"]+)"`)
	brokerRefusalCount   = regexp.MustCompile(`(?m)^broker_nats_callout_decisions_total\{[^}]*\breason="([^"]+)"[^}]*\} (\d+)$`)
)

func calloutRefusals(t *testing.T, broker *cmdtest.Process) map[string]int {
	t.Helper()
	address := brokerMetricsAddress.FindStringSubmatch(broker.Output.String())
	if address == nil {
		t.Fatalf("the broker names no metrics address:\n%s", broker.Output)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, "http://"+address[1]+"/metrics", nil)
	if err != nil {
		t.Fatalf("build the broker's scrape: %v", err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET the broker's /metrics: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("GET the broker's /metrics answered %s (%v):\n%s", response.Status, err, body)
	}
	refusals := map[string]int{}
	for _, sample := range brokerRefusalCount.FindAllStringSubmatch(string(body), -1) {
		count, err := strconv.Atoi(sample[2])
		if err != nil {
			t.Fatalf("read the count of %q: %v", sample[0], err)
		}
		refusals[sample[1]] += count
	}
	return refusals
}

func TestDispatchProbesTheListenerFloorAcrossTheCalloutsRelease(t *testing.T) {
	t.Parallel()
	previous, set := openForwardRepairBuild(t, previousBrokerBuildVariable, "envoy-broker")
	if !set {
		t.Skipf("%s is unset. Set it to a directory that holds envoy-broker, built from the commit before the callout's listener floor, and its COMMIT.",
			previousBrokerBuildVariable)
	}
	currentBroker := forwardRepairBrokerBinary(t)
	executable := currentTwoBuildExecutable(t)

	staticSeed, staticKey := testnats.User(t)
	staticGrant := natsgrant.Dispatch("static")
	rig := startForwardRepairHub(t, testnats.StaticUser{NKey: staticKey, Publish: staticGrant.Publish, Subscribe: staticGrant.Subscribe})
	const services = activatedProbeUser + "/*=" + activatedProbeAccount + " " + unmigratedProbeUser + "/*=" + unmigratedProbeAccount
	rig.startBroker(t, previous.executable.path, services)

	activated := storetest.OpenRelease1Mapping(t)
	storetest.ArmRelease1Mapping(t, activated)
	unmigrated := storetest.Open(t)

	dispatchSlots.reserve(t, 3)
	start := func(database *store.Store, credential, settings map[string]string) *dispatchProcess {
		t.Helper()
		env := maps.Clone(credential)
		maps.Copy(env, settings)
		process := executable.start(t, database.Pool.Config().ConnString(), dispatchOptions{
			NATSURL: rig.hub, SkipProvision: true, SigningKey: multiprocessSigningKey, Env: env,
		})
		waitTwoBuildHealthy(t, process)
		testwait.Until(t, "Dispatch to connect to the hub", func() (withOutput[healthBody], bool) {
			_, health := process.health(t)
			return readWith(health, process.Output), health.NATS != nil && *health.NATS
		})
		return process
	}
	activatedToken := map[string]string{natscred.ServiceTokenFileEnvVar: writeFile(t, "activated-token", rig.token(t, activatedProbeAccount))}
	everySecond := map[string]string{"DISPATCH_TEST_FLOOR_PROBE_INTERVAL": "1s"}

	withoutMigration := start(unmigrated,
		map[string]string{natscred.ServiceTokenFileEnvVar: writeFile(t, "unmigrated-token", rig.token(t, unmigratedProbeAccount))}, everySecond)
	asStaticUser := start(activated, map[string]string{natscred.NkeySeedEnvVar: staticSeed}, everySecond)
	requireSilentProcesses := func() {
		t.Helper()
		requireNoFloorProbeAdmitted(t, "the process on the unmigrated database", withoutMigration)
		requireNoFloorProbeAdmitted(t, "the static-user process", asStaticUser)
		for _, probe := range belowFloorConnections(t, rig.server) {
			if probe.User == unmigratedProbeUser || probe.User == staticKey {
				t.Fatalf("the hub took a below-floor connection of a process that must open none: %+v", probe)
			}
		}
	}

	atBoot := start(activated, activatedToken, nil)
	awaitFloorProbesAdmitted(t, atBoot, rig.hub, 1, func() { requireServing(t, atBoot, withoutMigration, asStaticUser) })
	stop(t, atBoot)
	releaseProcessExit(t, atBoot.Process, 0)

	probing := start(activated, activatedToken, everySecond)
	everyProcess := []*dispatchProcess{probing, withoutMigration, asStaticUser}
	awaitFloorProbesAdmitted(t, probing, rig.hub, 3, func() { requireServing(t, everyProcess...) })
	requireSilentProcesses()

	rig.broker.Terminate(t)
	rig.broker.WaitExit(t, "SIGTERM")
	rig.startBroker(t, currentBroker, services)

	probesAdmitted := func() int {
		total := 0
		for _, count := range admittedFloorProbes(t, probing) {
			total += count
		}
		return total
	}
	awaitRefusals := func(atLeast, admittedAtMost int) {
		t.Helper()
		waitUntil(t, time.Minute, "the callout with the floor to refuse "+strconv.Itoa(atLeast)+" probes as non-listener connections", func() bool {
			requireServing(t, everyProcess...)
			if admitted := probesAdmitted(); admitted > admittedAtMost {
				t.Fatalf("under the callout with the floor the admitted count rose to %d, want at most %d", admitted, admittedAtMost)
			}
			refusals := calloutRefusals(t, rig.broker)
			if count := refusals["listener_protocol_floor"]; count != 0 {
				t.Fatalf("the callout counted %d probes as listener floor refusals: %v", count, refusals)
			}
			return refusals["non_listener_protocol_floor"] >= atLeast
		})
	}
	awaitRefusals(1, probesAdmitted()+1)
	admitted := probesAdmitted()
	refused := calloutRefusals(t, rig.broker)["non_listener_protocol_floor"]
	awaitRefusals(refused+2, admitted)

	awaitFloorProbesClosed(t, rig.server)
	requireSilentProcesses()
}
