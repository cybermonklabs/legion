package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

const testHub = "hub.example:4222"

const (
	buildA = "legion@aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	buildB = "legion@bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	buildC = "legion@cccccccccccccccccccccccccccccccccccccccc"
	buildD = "legion@dddddddddddddddddddddddddddddddddddddddd"
)

const brokerUser = "UBROKEREXAMPLE"

type answering func(w http.ResponseWriter, offset int, page map[string]any) (answered bool)

type hubPort struct {
	name, url string

	mu          sync.Mutex
	id          string
	connections []connection
	answer      answering
}

func startHubPort(t *testing.T, id string, connections ...connection) *hubPort {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for a hub server's monitoring port: %v", err)
	}
	p := &hubPort{name: listener.Addr().String(), url: "http://" + listener.Addr().String(), id: id, connections: connections}
	server := &http.Server{Handler: p, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return p
}

func (p *hubPort) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	query := r.URL.Query()
	if r.URL.Path != "/connz" || query.Get("auth") != "true" {
		http.Error(w, "want /connz?auth=true, got "+r.URL.String(), http.StatusNotFound)
		return
	}
	offset, _ := strconv.Atoi(query.Get("offset"))
	limit, _ := strconv.Atoi(query.Get("limit"))
	from := min(offset, len(p.connections))
	page := map[string]any{
		"server_id": p.id, "total": len(p.connections), "offset": offset, "limit": limit,
		"connections": append([]connection{}, p.connections[from:min(from+limit, len(p.connections))]...),
	}
	if p.answer != nil && p.answer(w, offset, page) {
		return
	}
	_ = json.NewEncoder(w).Encode(page)
}

func (p *hubPort) set(answer func(p *hubPort) answering, connections ...connection) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.connections, p.answer = connections, nil
	if answer != nil {
		p.answer = answer(p)
	}
}

type rig struct {
	*census
	registry *metrics.Registry
	logs     *logtest.Buffer
}

func newRig(pageLimit int, throughReaders bool, servers ...hubServer) *rig {
	r := &rig{registry: metrics.New(), logs: &logtest.Buffer{}}
	r.census = newCensus(settings{hub: testHub, servers: servers, throughReaders: throughReaders, interval: time.Hour},
		r.registry, slog.New(logging.NewCloudHandler(r.logs)))
	r.pages.pageLimit = pageLimit
	return r
}

func startPodReader(t *testing.T, pageLimit int, server hubServer) hubServer {
	t.Helper()
	pages := newConnzReader()
	pages.pageLimit = pageLimit
	reader := httptest.NewServer(podReader{server: server, pages: pages, logger: slog.New(slog.DiscardHandler)})
	t.Cleanup(reader.Close)
	return hubServer{name: strings.TrimPrefix(reader.URL, "http://"), url: reader.URL}
}

func (r *rig) series(t *testing.T, metric string) map[string]float64 {
	t.Helper()
	samples := map[string]float64{}
	for line := range strings.Lines(string(r.registry.Text(metric))) {
		if strings.HasPrefix(line, "#") {
			continue
		}
		name, text, _ := strings.Cut(strings.TrimSpace(line), " ")
		value, err := strconv.ParseFloat(text, 64)
		if err != nil {
			t.Fatalf("the series line %q has no value: %v", line, err)
		}
		samples[name] = value
	}
	return samples
}

func belowFloorSeries(build string) string {
	return fmt.Sprintf("envoy_floor_census_listener_below_floor{hub=%q,build=%q}", testHub, build)
}

func calloutSeries(build string) string {
	return fmt.Sprintf("envoy_floor_census_callout_build{hub=%q,build=%q}", testHub, build)
}

func (r *rig) requireSeries(t *testing.T, when, metric string, want map[string]float64) {
	t.Helper()
	if got := r.series(t, metric); !maps.Equal(got, want) {
		t.Fatalf("%s, %s reads %v, want %v\n%s", when, metric, got, want, r.logs)
	}
}

type loggedCensus struct {
	Message   string               `json:"message"`
	Severity  string               `json:"severity"`
	Hub       string               `json:"hub"`
	TakenAt   time.Time            `json:"taken_at"`
	Complete  bool                 `json:"complete"`
	Servers   []serverRead         `json:"servers"`
	Listeners []listenerConnection `json:"listeners"`
	Callouts  []calloutConnection  `json:"callouts"`
}

func (r *rig) lastRecord(t *testing.T) loggedCensus {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(r.logs.String()), "\n")
	var logged loggedCensus
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &logged); err != nil {
		t.Fatalf("the last log line %q is no census record: %v", lines[len(lines)-1], err)
	}
	return logged
}

var serverReads = []struct {
	name           string
	throughReaders bool
	of             func(t *testing.T, port *hubPort) hubServer
}{
	{"from its monitoring port", false, func(_ *testing.T, port *hubPort) hubServer { return hubServer{port.name, port.url} }},
	{"through the reader in its pod", true, func(t *testing.T, port *hubPort) hubServer {
		return startPodReader(t, 2, hubServer{port.name, port.url})
	}},
}

func requireNamesNone(t *testing.T, what, text string, others ...connection) {
	t.Helper()
	for _, other := range others {
		if strings.Contains(text, other.Name) || other.User != "" && strings.Contains(text, other.User) {
			t.Errorf("%s names the connection %q of user %q, which is no listener's and not the callout's:\n%s", what, other.Name, other.User, text)
		}
	}
}

// A complete census of a hub of several servers and pages counts each listener kind's connections
// below the floor by build, serves 0 for a build that is marked throughout, names every build of the
// callout, and logs the whole record. It counts no listener that connects as a static user, and
// names no connection but the callout's and the listeners' that pass it.
func TestACompleteCensusCountsListenersBelowTheFloorAndNamesTheCalloutsBuilds(t *testing.T) {
	t.Parallel()
	for _, read := range serverReads {
		t.Run(read.name, func(t *testing.T) {
			t.Parallel()
			marked := connection{CID: 3, User: "listener/example", Name: "envoy-listener pod-1 listener-protocol@1 " + buildA}
			unmarked := connection{CID: 5, User: "listener/example", Name: "envoy-role-lane " + buildB}
			below := connection{CID: 8, User: "webhook-listener/example", Name: "envoy-listener pod-2 listener-protocol@0 " + buildB}
			unnamed := connection{CID: 9, User: "edge-listener/example", Name: "envoy-listener pod-3"}
			service := connection{CID: 12, User: "dispatch/example", Name: "dispatch " + buildB}
			static := connection{CID: 14, User: "USTATICLISTENEREXAMPLE", Name: "envoy-listener host-1 " + buildB}
			session := connection{CID: 15, User: "session/ses_example", Name: "omp-ses_example @sjawhar/pi-envoy@21.0.0"}
			first := read.of(t, startHubPort(t, "SERVERONE", marked, unmarked, below, unnamed, service, static, session))
			oldCallout := connection{CID: 4, User: brokerUser, Name: "envoy-broker-callout " + buildC}
			private := connection{CID: 6, User: "edge-listener/example", Name: "envoy-listener pod-4 listener-protocol@2 " + buildA + " privacy-required"}
			newCallout := connection{CID: 7, User: brokerUser, Name: "envoy-broker-callout " + buildD}
			second := read.of(t, startHubPort(t, "SERVERTWO", oldCallout, private, newCallout))

			r := newRig(2, read.throughReaders, first, second)
			r.take(t.Context())

			r.requireSeries(t, "after a complete census", belowFloorMetric, map[string]float64{
				belowFloorSeries(buildA): 0, belowFloorSeries(buildB): 2, belowFloorSeries("none"): 1,
			})
			r.requireSeries(t, "after a complete census", calloutBuildMetric, map[string]float64{calloutSeries(buildC): 1, calloutSeries(buildD): 1})
			r.requireSeries(t, "after a complete census", lastCompleteMetric, map[string]float64{
				fmt.Sprintf("envoy_floor_census_last_complete_timestamp_seconds{hub=%q}", testHub): float64(r.lastComplete.UnixMilli()) / 1000,
			})

			got := r.lastRecord(t)
			if !got.TakenAt.Equal(r.lastComplete) {
				t.Errorf("the record was taken at %s, and the last complete census at %s", got.TakenAt, r.lastComplete)
			}
			got.TakenAt = time.Time{}
			want := loggedCensus{
				Message: "floor census", Severity: "WARNING", Hub: testHub, Complete: true,
				Servers: []serverRead{
					{Server: first.name, ServerID: "SERVERONE", Total: 7, Read: 7, Complete: true},
					{Server: second.name, ServerID: "SERVERTWO", Total: 3, Read: 3, Complete: true},
				},
				Listeners: []listenerConnection{
					{Server: first.name, CID: 3, Kind: "listener", User: marked.User, Name: marked.Name, Marker: "listener-protocol@1", Build: buildA},
					{Server: first.name, CID: 5, Kind: "listener", User: unmarked.User, Name: unmarked.Name, Marker: "none", Build: buildB, BelowFloor: true},
					{Server: first.name, CID: 8, Kind: "webhook-listener", User: below.User, Name: below.Name, Marker: "listener-protocol@0", Build: buildB, BelowFloor: true},
					{Server: first.name, CID: 9, Kind: "edge-listener", User: unnamed.User, Name: unnamed.Name, Marker: "none", Build: "none", BelowFloor: true},
					{Server: second.name, CID: 6, Kind: "edge-listener", User: private.User, Name: private.Name, Marker: "listener-protocol@2", Build: buildA},
				},
				Callouts: []calloutConnection{
					{Server: second.name, CID: 4, Name: oldCallout.Name, Build: buildC},
					{Server: second.name, CID: 7, Name: newCallout.Name, Build: buildD},
				},
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("the log holds the record\n%+v\nwant\n%+v", got, want)
			}
			requireNamesNone(t, "the record", r.logs.String(), service, static, session)
		})
	}
}

// A census that did not read every connection of every server is incomplete, whatever it missed, on
// a server it reads directly and on one it reads through a reader: it moves no last-complete time,
// clears nothing the last complete census found, still raises what it did find, and logs the server
// it could not read and why, with no connection of another kind. The next complete census replaces
// it all.
func TestAnIncompleteCensusIsNeverACleanOne(t *testing.T) {
	t.Parallel()
	answered := func(body string) answering {
		return func(w http.ResponseWriter, _ int, _ map[string]any) bool {
			_, _ = w.Write([]byte(body))
			return true
		}
	}
	refusedFrom := func(from int) answering {
		return func(w http.ResponseWriter, offset int, _ map[string]any) bool {
			if offset >= from {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
			return false
		}
	}
	changed := func(from int, change func(page map[string]any)) answering {
		return func(_ http.ResponseWriter, offset int, page map[string]any) bool {
			if offset >= from {
				change(page)
			}
			return false
		}
	}
	for _, row := range []struct {
		name   string
		answer func(p *hubPort) answering
	}{
		{"the server drops the request", func(*hubPort) answering {
			return func(http.ResponseWriter, int, map[string]any) bool { panic(http.ErrAbortHandler) }
		}},
		{"the server refuses the request", func(*hubPort) answering { return refusedFrom(0) }},
		{"the server refuses a later page", func(*hubPort) answering { return refusedFrom(1) }},
		{"the answer is no JSON", func(*hubPort) answering { return answered("<html>") }},
		{"the answer is another program's", func(*hubPort) answering { return answered("{}") }},
		{"a page answers another offset", func(*hubPort) answering {
			return changed(1, func(page map[string]any) { page["offset"] = 0 })
		}},
		{"a page lists one connection twice", func(*hubPort) answering {
			return changed(1, func(page map[string]any) {
				listed := page["connections"].([]connection)
				page["connections"] = []connection{listed[0], listed[0]}
			})
		}},
		{"the list ends before its total", func(*hubPort) answering {
			return changed(0, func(page map[string]any) { page["total"] = 9 })
		}},
		{"the list passes its total", func(*hubPort) answering {
			return changed(0, func(page map[string]any) { page["total"] = 1 })
		}},
		{"a connection closes between two pages", func(p *hubPort) answering {
			return func(_ http.ResponseWriter, offset int, _ map[string]any) bool {
				if offset == 0 {
					p.connections = p.connections[1:]
				}
				return false
			}
		}},
		{"the server restarts between two pages", func(*hubPort) answering {
			return changed(1, func(page map[string]any) { page["server_id"] = "SERVERTWORESTARTED" })
		}},
		{"two settings reach one server", func(*hubPort) answering {
			return changed(0, func(page map[string]any) { page["server_id"] = "SERVERONE" })
		}},
		{"a connection names no user", func(p *hubPort) answering {
			p.connections[1].User = ""
			return nil
		}},
	} {
		for _, through := range serverReads {
			t.Run(row.name+"/"+through.name, func(t *testing.T) {
				t.Parallel()
				markedLane := connection{CID: 2, User: "listener/example", Name: "envoy-role-lane listener-protocol@1 " + buildD}
				callout := connection{CID: 3, User: brokerUser, Name: "envoy-broker-callout " + buildC}
				old := connection{CID: 4, User: "listener/example", Name: "envoy-listener pod-1 " + buildA}
				other := connection{CID: 1, User: "dispatch/example", Name: "dispatch-pod-1"}
				others := []connection{{CID: 5, User: "dispatch/example", Name: "dispatch-pod-2"}, {CID: 6, User: "dispatch/example", Name: "dispatch-pod-3"}}
				readPort := startHubPort(t, "SERVERONE", other)
				missedPort := startHubPort(t, "SERVERTWO", markedLane, callout, old)
				r := newRig(2, through.throughReaders, through.of(t, readPort), through.of(t, missedPort))
				r.take(t.Context())
				complete := r.lastComplete
				if complete.IsZero() {
					t.Fatalf("the first census is incomplete, and its hub is whole:\n%s", r.logs)
				}
				r.requireSeries(t, "after the complete census", belowFloorMetric, map[string]float64{belowFloorSeries(buildA): 1, belowFloorSeries(buildD): 0})
				served := r.series(t, lastCompleteMetric)

				readPort.set(nil, connection{CID: 7, User: "listener/example", Name: "envoy-listener pod-2 " + buildB})
				missedPort.set(row.answer, markedLane, others[0], others[1])
				r.take(t.Context())

				if !r.lastComplete.Equal(complete) || !maps.Equal(r.series(t, lastCompleteMetric), served) {
					t.Errorf("an incomplete census moved the last complete one from %s to %s", complete, r.lastComplete)
				}
				r.requireSeries(t, "after an incomplete census", belowFloorMetric, map[string]float64{
					belowFloorSeries(buildA): 1, belowFloorSeries(buildB): 1, belowFloorSeries(buildD): 0,
				})
				r.requireSeries(t, "after an incomplete census", calloutBuildMetric, map[string]float64{calloutSeries(buildC): 1})
				logged := r.lastRecord(t)
				if logged.Complete || logged.Severity != "WARNING" || len(logged.Servers) != 2 || !logged.Servers[0].Complete ||
					logged.Servers[1].Complete || logged.Servers[1].Error == "" {
					t.Errorf("the log holds %+v, want an incomplete census whose second server says why it was not read", logged)
				}
				requireNamesNone(t, "the log", r.logs.String(), append(others, other)...)

				readPort.set(nil, connection{CID: 8, User: brokerUser, Name: "envoy-broker-callout " + buildD})
				missedPort.set(nil, connection{CID: 9, User: "listener/example", Name: "envoy-listener pod-3 listener-protocol@1 " + buildD})
				r.take(t.Context())
				if !r.lastComplete.After(complete) {
					t.Errorf("a complete census after an incomplete one left the last complete one at %s:\n%s", complete, r.logs)
				}
				r.requireSeries(t, "after the next complete census", belowFloorMetric, map[string]float64{belowFloorSeries(buildD): 0})
				r.requireSeries(t, "after the next complete census", calloutBuildMetric, map[string]float64{calloutSeries(buildD): 1})
				if logged := r.lastRecord(t); !logged.Complete || logged.Severity != "INFO" {
					t.Errorf("the log holds %+v, want a complete census with nothing below the floor at INFO", logged)
				}
			})
		}
	}
}

// A reader that read less than its server counts, or that does not answer as a reader, leaves the
// census incomplete, whatever it says of itself.
func TestAReaderThatDidNotReadItsServerLeavesTheCensusIncomplete(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, body string
		status     int
	}{
		{"it says that a page failed", `{"server_id":"SERVERTWO","total":3,"read":3,"error":"the page at offset 2: EOF","connections":[]}`, http.StatusOK},
		{"it read fewer than the total", `{"server_id":"SERVERTWO","total":3,"read":2,"connections":[]}`, http.StatusOK},
		{"the answer is another program's", `{}`, http.StatusOK},
		{"the answer is no JSON", `<html>`, http.StatusOK},
		{"it refuses the request", `{"server_id":"SERVERTWO","total":3,"read":3,"connections":[]}`, http.StatusServiceUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reader := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(row.status)
				_, _ = w.Write([]byte(row.body))
			}))
			t.Cleanup(reader.Close)
			r := newRig(2, true, hubServer{"hub-0.example:7778", reader.URL})
			r.take(t.Context())
			if logged := r.lastRecord(t); logged.Complete || logged.Servers[0].Complete || logged.Servers[0].Error == "" {
				t.Errorf("the log holds %+v, want an incomplete census that says why", logged)
			}
			if !r.lastComplete.IsZero() {
				t.Errorf("the census moved its last complete time to %s", r.lastComplete)
			}
		})
	}
}

// The census reads a real nats-server's monitoring port, over more than one page, as it reads the
// fakes of the tests above, and counts no listener whose user is the public key of a static user.
func TestTheCensusReadsARealHubServer(t *testing.T) {
	t.Parallel()
	staticSeed, staticKey := testnats.User(t)
	server, uri := testnats.StartConfig(t, `authorization { users = [
  {user: "listener/example", password: "example"}
  {user: "broker", password: "example"}
  {nkey: "`+staticKey+`"}
] }`, []string{"-js"}, false)
	for _, client := range []struct {
		name       string
		credential natsgo.Option
	}{
		{"envoy-listener pod-1 listener-protocol@1 " + buildA, natsgo.UserInfo("listener/example", "example")},
		{"envoy-listener pod-2 " + buildB, natsgo.UserInfo("listener/example", "example")},
		{"envoy-broker-callout " + buildC, natsgo.UserInfo("broker", "example")},
		{"envoy-listener host-1 " + buildB, testnats.SeedOption(t, staticSeed)},
	} {
		conn, err := natsgo.Connect(uri, client.credential, natsgo.Name(client.name), natsgo.NoReconnect())
		if err != nil {
			t.Fatalf("connect %q: %v", client.name, err)
		}
		t.Cleanup(conn.Close)
	}

	r := newRig(2, false, hubServer{"hub-0.example:8222", server.MonitorURL()})
	logged := testwait.Until(t, "a complete census of the server's four connections", func() (loggedCensus, bool) {
		r.take(t.Context())
		logged := r.lastRecord(t)
		return logged, logged.Complete && logged.Servers[0].Total == 4
	})
	if read := logged.Servers[0].Read; read != 4 {
		t.Errorf("the census read %d of the server's four connections, two to a page", read)
	}
	r.requireSeries(t, "after a census of a real server", belowFloorMetric, map[string]float64{belowFloorSeries(buildA): 0, belowFloorSeries(buildB): 1})
	r.requireSeries(t, "after a census of a real server", calloutBuildMetric, map[string]float64{calloutSeries(buildC): 1})
	requireNamesNone(t, "the record", r.logs.String(), connection{User: staticKey, Name: "envoy-listener host-1"})
}
