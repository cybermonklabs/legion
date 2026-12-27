//go:build twobuild

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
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

const (
	floorCensusHub  = "hub.example:4222"
	floorCensusPage = 1024
)

var floorCensusAddress = regexp.MustCompile(`"message":"floor census listening","addr":"([^"]+)"`)

type floorCensusListener struct {
	Kind       string `json:"kind"`
	User       string `json:"authorized_user"`
	Name       string `json:"name"`
	Marker     string `json:"marker"`
	Build      string `json:"build"`
	BelowFloor bool   `json:"below_floor"`
}

type floorCensusRecord struct {
	Hub      string    `json:"hub"`
	TakenAt  time.Time `json:"taken_at"`
	Complete bool      `json:"complete"`
	Servers  []struct {
		Server   string `json:"server"`
		ServerID string `json:"server_id"`
		Total    int    `json:"total"`
		Read     int    `json:"read"`
		Complete bool   `json:"complete"`
		Error    string `json:"error"`
	} `json:"servers"`
	Listeners []floorCensusListener `json:"listeners"`
	Callouts  []struct {
		Name  string `json:"name"`
		Build string `json:"build"`
	} `json:"callouts"`
}

type floorCensus struct {
	name    string
	process *cmdtest.Process
	url     string
}

func startFloorCensus(t *testing.T, binary, name string, settings ...string) floorCensus {
	t.Helper()
	cmd := exec.Command(binary)
	cmd.Env = settings
	process := cmdtest.Start(t, name, cmd)
	process.WaitForOutput(t, `"message":"floor census listening"`)
	return floorCensus{name: name, process: process, url: "http://" + floorCensusAddress.FindStringSubmatch(process.Output.String())[1]}
}

func (c floorCensus) records(t *testing.T) []floorCensusRecord {
	t.Helper()
	var records []floorCensusRecord
	for line := range strings.Lines(c.process.Output.Lines(`"message":"floor census","hub"`)) {
		if !strings.HasSuffix(line, "\n") {
			continue
		}
		var record floorCensusRecord
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("%s logged the record %q: %v", c.name, line, err)
		}
		records = append(records, record)
	}
	return records
}

func (c floorCensus) await(t *testing.T, what string, settled func(records []floorCensusRecord) bool) []floorCensusRecord {
	t.Helper()
	return testwait.Until(t, c.name+" to log "+what, func() ([]floorCensusRecord, bool) {
		records := c.records(t)
		return records, len(records) > 0 && settled(records)
	})
}

func floorCensusGet(t *testing.T, address string) string {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, address, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET %s: %v", address, err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("GET %s answered %s (%v):\n%s", address, response.Status, err, body)
	}
	return string(body)
}

func (c floorCensus) series(t *testing.T) map[string]float64 {
	t.Helper()
	series := map[string]float64{}
	for line := range strings.Lines(floorCensusGet(t, c.url+"/metrics")) {
		name, text, _ := strings.Cut(strings.TrimSpace(line), " ")
		if !strings.HasPrefix(name, "envoy_floor_census_") {
			continue
		}
		value, err := strconv.ParseFloat(text, 64)
		if err != nil {
			t.Fatalf("%s serves %q: %v", c.name, line, err)
		}
		series[name] = value
	}
	return series
}

func (c floorCensus) lastComplete(t *testing.T) float64 {
	t.Helper()
	return c.series(t)[fmt.Sprintf("envoy_floor_census_last_complete_timestamp_seconds{hub=%q}", floorCensusHub)]
}

// A hub that serves private projects is read through a reader beside each server, so the test takes
// the census both ways and holds both to the same rows.
func TestTheFloorCensusReadsATwoServerHubUnderThePreviousCallout(t *testing.T) {
	t.Parallel()
	previous, set := openForwardRepairBuild(t, previousBrokerBuildVariable, "envoy-broker")
	if !set {
		t.Skipf("%s is unset. Set it to a directory that holds envoy-broker, built from the commit before the callout's listener floor and stamped with it, and its COMMIT.",
			previousBrokerBuildVariable)
	}
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-floor-census", Target: "../envoy-floor-census"})

	const (
		listenerAccount = "system:serviceaccount:example-ns:example-listener"
		webhookAccount  = "system:serviceaccount:example-ns:example-webhook-listener"
		edgeAccount     = "system:serviceaccount:example-ns:example-edge-listener"
		dispatchAccount = "system:serviceaccount:example-ns:example-dispatch"
		oldBuild        = "legion@aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		newBuild        = "legion@bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)
	keys := testnats.NewCalloutKeys(t)
	staticSeed, staticKey := testnats.User(t)
	staticGrant := natsgrant.Listener("example-static")
	cluster := testnats.StartClusterWithCallout(t, 2, keys, testnats.StaticUser{NKey: staticKey, Publish: staticGrant.Publish, Subscribe: staticGrant.Subscribe})
	issuer := oidctest.New(t)
	rig := &forwardRepairCallout{
		hub: cluster.URL(), keys: keys, databaseURL: storetest.Empty(t), issuer: issuer, signer: issuer.PublishKey(t, "signing-key"),
	}
	rig.startBroker(t, previous.executable.path, strings.Join([]string{
		"listener/example-hub/*=" + listenerAccount, "webhook-listener/example-webhook/*=" + webhookAccount,
		"edge-listener/example-edge/PRIV=" + edgeAccount, "dispatch/example-dispatch/*=" + dispatchAccount,
	}, " "))

	connect := func(server int, name string, credential nats.Option) {
		t.Helper()
		conn, err := testnats.AwaitConnectSeed(t, cluster.Servers[server].URL(), "", credential, nats.Name(name))
		if err != nil {
			t.Fatalf("connect %q: %v\n%s", name, err, rig.broker.Output)
		}
		t.Cleanup(conn.Close)
	}
	service := func(account string) nats.Option { return nats.UserInfo(natscred.ServiceUser, rig.token(t, account)) }
	static := testnats.SeedOption(t, staticSeed)
	connect(0, "envoy-listener pod-1 "+oldBuild, service(listenerAccount))
	connect(0, "envoy-listener pod-2 listener-protocol@1 "+newBuild, service(webhookAccount))
	connect(0, "envoy-listener static-host "+oldBuild, static)
	connect(1, "envoy-listener pod-3 "+belowFloorMarker+" "+oldBuild, service(edgeAccount))
	connect(1, "dispatch-pod "+oldBuild, service(dispatchAccount))
	for range floorCensusPage + 1 {
		connect(1, "omp-filler", static)
	}
	wantListeners := []floorCensusListener{
		{Kind: "listener", User: "listener/example-hub", Name: "envoy-listener pod-1 " + oldBuild, Marker: "none", Build: oldBuild, BelowFloor: true},
		{Kind: "webhook-listener", User: "webhook-listener/example-webhook", Name: "envoy-listener pod-2 listener-protocol@1 " + newBuild, Marker: "listener-protocol@1", Build: newBuild},
		{Kind: "edge-listener", User: "edge-listener/example-edge", Name: "envoy-listener pod-3 " + belowFloorMarker + " " + oldBuild, Marker: belowFloorMarker, Build: oldBuild, BelowFloor: true},
	}
	calloutBuild := "legion@" + strings.ToLower(previous.Commit)

	monitor, err := url.Parse(cluster.Servers[1].MonitorURL())
	if err != nil {
		t.Fatalf("parse the second server's monitoring address: %v", err)
	}
	var secondPageFails atomic.Bool
	secondServer := httputil.NewSingleHostReverseProxy(monitor)
	secondServer.ErrorHandler = func(http.ResponseWriter, *http.Request, error) { panic(http.ErrAbortHandler) }
	gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if secondPageFails.Load() && r.URL.Query().Get("offset") != "0" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		secondServer.ServeHTTP(w, r)
	}))
	t.Cleanup(gate.Close)

	monitors := []string{cluster.Servers[0].MonitorURL(), gate.URL}
	var processes []floorCensus
	var readers []string
	for i, monitor := range monitors {
		reader := startFloorCensus(t, binary, "the reader of server "+strconv.Itoa(i),
			"ENVOY_FLOOR_CENSUS_SERVERS="+monitor, "ENVOY_FLOOR_CENSUS_READER_ADDR=127.0.0.1:0")
		processes, readers = append(processes, reader), append(readers, reader.url)
	}
	var censuses []floorCensus
	for _, read := range []struct {
		name, setting string
		urls          []string
	}{
		{"the census of the monitoring ports", "ENVOY_FLOOR_CENSUS_SERVERS", monitors},
		{"the census through the readers", "ENVOY_FLOOR_CENSUS_READERS", readers},
	} {
		censuses = append(censuses, startFloorCensus(t, binary, read.name,
			"ENVOY_FLOOR_CENSUS_HUB="+floorCensusHub, read.setting+"="+strings.Join(read.urls, ","),
			"ENVOY_FLOOR_CENSUS_INTERVAL=1s", "ENVOY_FLOOR_CENSUS_METRICS_ADDR=127.0.0.1:0"))
	}
	processes = append(processes, censuses...)

	newestIsWhole := func(records []floorCensusRecord) bool { return records[len(records)-1].Complete }
	// A callout that moves off the stopped server has no user on the first until it is admitted there,
	// and the first server's read is incomplete meanwhile.
	newestMissesTheSecondAlone := func(records []floorCensusRecord) bool {
		servers := records[len(records)-1].Servers
		return len(servers) == 2 && servers[0].Complete && !servers[1].Complete
	}
	requireWhole := func(c floorCensus) {
		t.Helper()
		records := c.await(t, "a complete census", newestIsWhole)
		record := records[len(records)-1]
		if record.Hub != floorCensusHub || record.TakenAt.IsZero() || len(record.Servers) != 2 {
			t.Fatalf("%s logged %+v, want a time, the hub %s and its two servers", c.name, record, floorCensusHub)
		}
		for i, server := range record.Servers {
			if server.ServerID == "" || server.Total == 0 || server.Read != server.Total || server.Error != "" {
				t.Errorf("%s logged server %d as %+v, want its id, its total and as many connections read", c.name, i, server)
			}
		}
		if second := record.Servers[1]; second.Total <= floorCensusPage {
			t.Errorf("%s counts %d connections on the second server, want more than a page's %d", c.name, second.Total, floorCensusPage)
		}
		if !slices.Equal(record.Listeners, wantListeners) {
			t.Errorf("%s logged the listeners\n%+v\nwant\n%+v", c.name, record.Listeners, wantListeners)
		}
		if len(record.Callouts) == 0 {
			t.Errorf("%s logged no connection of the callout", c.name)
		}
		for _, callout := range record.Callouts {
			if callout.Build != calloutBuild || callout.Name != "envoy-broker-callout "+calloutBuild {
				t.Errorf("%s logged the callout's connection %+v, want build %s", c.name, callout, calloutBuild)
			}
		}
		series := c.series(t)
		delete(series, fmt.Sprintf("envoy_floor_census_last_complete_timestamp_seconds{hub=%q}", floorCensusHub))
		want := map[string]float64{
			fmt.Sprintf("envoy_floor_census_listener_below_floor{hub=%q,build=%q}", floorCensusHub, oldBuild): 2,
			fmt.Sprintf("envoy_floor_census_listener_below_floor{hub=%q,build=%q}", floorCensusHub, newBuild): 0,
			fmt.Sprintf("envoy_floor_census_callout_build{hub=%q,build=%q}", floorCensusHub, calloutBuild):    1,
		}
		if !maps.Equal(series, want) {
			t.Errorf("%s serves %v, want %v", c.name, series, want)
		}
	}
	requireStalled := func(c floorCensus, what string) {
		t.Helper()
		records := c.await(t, "a census that missed the second server alone once "+what, newestMissesTheSecondAlone)
		if missed := records[len(records)-1].Servers[1]; missed.Error == "" {
			t.Errorf("once %s, %s logged the second server %+v, want why it was not read", what, c.name, missed)
		}
		held, from := c.lastComplete(t), len(records)
		records = c.await(t, "two censuses more once "+what, func(records []floorCensusRecord) bool { return len(records) >= from+2 })
		if slices.ContainsFunc(records[from:], func(r floorCensusRecord) bool { return r.Complete }) {
			t.Errorf("once %s, %s took a census for complete:\n%+v", what, c.name, records[from:])
		}
		if after := c.lastComplete(t); after != held {
			t.Errorf("once %s, the last complete census of %s moved from %v to %v", what, c.name, held, after)
		}
		var whole time.Time
		for _, record := range records {
			if record.Complete {
				whole = record.TakenAt
			}
		}
		if want := float64(whole.UnixMilli()) / 1000; held != want {
			t.Errorf("once %s, %s serves the last complete census at %v, and its log holds it at %v", what, c.name, held, want)
		}
	}

	requireNamesNoOther := func(what, text string) {
		t.Helper()
		for _, other := range []string{"omp-filler", "static-host", staticKey, "dispatch-pod", "dispatch/example-dispatch"} {
			if strings.Contains(text, other) {
				t.Errorf("%s names %q, which is no listener's connection through the callout and not the callout's:\n%s", what, other, text)
			}
		}
	}

	for _, c := range censuses {
		requireWhole(c)
	}
	for i, reader := range readers {
		requireNamesNoOther("the answer of the reader of server "+strconv.Itoa(i), floorCensusGet(t, reader+"/connections"))
	}
	secondPageFails.Store(true)
	for _, c := range censuses {
		requireStalled(c, "the second server's second page fails")
	}
	secondPageFails.Store(false)
	for _, c := range censuses {
		requireWhole(c)
	}
	cluster.Servers[1].Stop(t)
	for _, c := range censuses {
		requireStalled(c, "the second server is stopped")
	}

	for _, p := range processes {
		requireNamesNoOther("the log of "+p.name, p.process.Output.String())
	}
}
