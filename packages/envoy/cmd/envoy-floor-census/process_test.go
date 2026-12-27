package main

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

var update = flag.Bool("update", false, "write testdata/served-series.txt from what the census serves now")

var servedSeriesFile = filepath.Join("testdata", "served-series.txt")

type process struct {
	logs   *logtest.Buffer
	url    string
	stop   context.CancelFunc
	exited chan int
}

func startProcess(t *testing.T, environment map[string]string) *process {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	p := &process{logs: &logtest.Buffer{}, stop: stop, exited: make(chan int, 1)}
	go func() { p.exited <- run(ctx, func(name string) string { return environment[name] }, p.logs) }()
	p.url = "http://" + testwait.Until(t, "the census to name the address it serves on", func() (string, bool) {
		line, found := logtest.LineWhere(logtest.JSONLines(t, p.logs.String()), func(line map[string]any) bool { return line["message"] == "floor census listening" })
		addr, _ := line["addr"].(string)
		return addr, found
	})
	return p
}

func (p *process) get(t *testing.T, path string) (int, string) {
	t.Helper()
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, p.url+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer of GET %s: %v", path, err)
	}
	return response.StatusCode, string(body)
}

func startReader(t *testing.T, server string) *process {
	t.Helper()
	return startProcess(t, readerEnvironmentOf(server))
}

func (p *process) requireStopped(t *testing.T) {
	t.Helper()
	p.stop()
	if code := testwait.Receive(t, "the stopped census to return", p.exited); code != 0 {
		t.Fatalf("the stopped census returned %d, want 0:\n%s", code, p.logs)
	}
}

func environmentOf(servers string) map[string]string {
	return map[string]string{
		"ENVOY_FLOOR_CENSUS_HUB":          testHub,
		"ENVOY_FLOOR_CENSUS_SERVERS":      servers,
		"ENVOY_FLOOR_CENSUS_METRICS_ADDR": testport.LoopbackIP().String() + ":0",
	}
}

func environmentThrough(readers string) map[string]string {
	environment := environmentOf("")
	environment["ENVOY_FLOOR_CENSUS_READERS"] = readers
	return environment
}

func readerEnvironmentOf(server string) map[string]string {
	return map[string]string{
		"ENVOY_FLOOR_CENSUS_SERVERS":     server,
		"ENVOY_FLOOR_CENSUS_READER_ADDR": testport.LoopbackIP().String() + ":0",
	}
}

// The census serves on /metrics exactly the series of its list, from its start and before any
// complete census, and says so with a last complete census at 0; it answers /healthz though it can
// read no server. With -update the test writes the file from what it read.
func TestTheFloorCensusServesEverySeriesOfItsList(t *testing.T) {
	t.Parallel()
	p := startProcess(t, environmentOf("http://"+testport.Refused(t)))
	if status, body := p.get(t, "/healthz"); status != http.StatusOK {
		t.Errorf("/healthz answered %d %q, want 200 while the process runs", status, body)
	}
	status, body := p.get(t, "/metrics")
	if status != http.StatusOK {
		t.Fatalf("/metrics answered %d: %s", status, body)
	}
	if want := `envoy_floor_census_last_complete_timestamp_seconds{hub="` + testHub + `"} 0`; !strings.Contains(body, want+"\n") {
		t.Errorf("/metrics serves no %s before a complete census:\n%s", want, body)
	}
	p.requireStopped(t)
	var served []string
	for line := range strings.Lines(body) {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "# TYPE ") {
			served = append(served, line)
		}
	}
	slices.Sort(served)
	if *update {
		if err := os.WriteFile(servedSeriesFile, []byte(strings.Join(served, "\n")+"\n"), 0o644); err != nil {
			t.Fatalf("write %s: %v", servedSeriesFile, err)
		}
		return
	}
	raw, err := os.ReadFile(servedSeriesFile)
	if err != nil {
		t.Fatalf("read %s (go test -run '^TestTheFloorCensusServesEverySeriesOfItsList$' ./cmd/envoy-floor-census/ -update writes it): %v", servedSeriesFile, err)
	}
	if listed := strings.Split(strings.TrimSpace(string(raw)), "\n"); !slices.Equal(listed, served) {
		t.Fatalf("the census's /metrics differs from %s (go test -run '^TestTheFloorCensusServesEverySeriesOfItsList$' ./cmd/envoy-floor-census/ -update writes it again):\nlisted:\n%s\nserved:\n%s",
			servedSeriesFile, strings.Join(listed, "\n"), strings.Join(served, "\n"))
	}
}

// The census takes one record at its start and one at each interval, of a server that it reads itself
// and of one that it reads through a reader, and a stop ends it with 0.
func TestTheFloorCensusIsTakenAtTheStartAndEveryInterval(t *testing.T) {
	t.Parallel()
	port := startHubPort(t, "SERVERONE", connection{CID: 1, User: brokerUser, Name: "envoy-broker-callout " + buildC})
	environment := environmentOf(port.url)
	environment["ENVOY_FLOOR_CENSUS_INTERVAL"] = "50ms"
	p := startProcess(t, environment)
	testwait.Until(t, "the census to be taken three times", func() (string, bool) {
		logged := p.logs.Lines(`"message":"floor census","hub"`)
		return logged, strings.Count(logged, "\n") >= 3
	})
	p.requireStopped(t)

	environment = environmentThrough(startReader(t, port.url).url)
	environment["ENVOY_FLOOR_CENSUS_INTERVAL"] = "1h"
	p = startProcess(t, environment)
	testwait.Until(t, "the census to be taken at the start of an hour's interval", func() (string, bool) {
		logged := p.logs.Lines(`"message":"floor census","hub"`)
		return p.logs.String(), strings.Count(logged, "\n") == 1 && strings.Contains(logged, `"complete":true`)
	})
	p.requireStopped(t)
}

func readerAnswer(t *testing.T, p *process) (serverAnswer, string) {
	t.Helper()
	status, body := p.get(t, "/connections")
	if status != http.StatusOK {
		t.Fatalf("the reader answered %d: %s", status, body)
	}
	decoder := json.NewDecoder(strings.NewReader(body))
	decoder.DisallowUnknownFields()
	var answer serverAnswer
	if err := decoder.Decode(&answer); err != nil {
		t.Fatalf("the reader's answer %s holds more than an answer's fields: %v", body, err)
	}
	return answer, body
}

// A reader answers its server's id, the total, how many connections it read, and the listeners' and
// the auth callout's connections. Of any other connection, a private project's among them, it answers
// nothing: no id, name, user, address or subject. It says when it could not read its server, serves
// nothing else of the monitoring port and no series, and a stop ends it with 0.
func TestAReaderAnswersNothingOfAConnectionThatARecordDoesNotName(t *testing.T) {
	t.Parallel()
	listener := connection{CID: 1, User: "webhook-listener/example", Name: "envoy-listener pod-1 " + buildA}
	callout := connection{CID: 3, User: brokerUser, Name: "envoy-broker-callout " + buildC}
	private := map[string]any{
		"cid": 47110815, "kind": "Client", "type": "nats", "ip": "192.0.2.77", "port": 51877,
		"name": "omp-ses_private @sjawhar/pi-envoy@21.0.0", "authorized_user": "session/ses_private", "account": "PRIVATEACCOUNT",
		"subscriptions_list": []string{"notifications.dispatch.PRIV.ses_private.>"},
	}
	static := map[string]any{"cid": 47110816, "name": "envoy-listener host-1 " + buildB, "authorized_user": "USTATICLISTENEREXAMPLE"}
	port := startHubPort(t, "SERVERONE")
	port.set(func(*hubPort) answering {
		return func(_ http.ResponseWriter, _ int, page map[string]any) bool {
			page["total"], page["connections"] = 4, []any{listener, callout, private, static}
			return false
		}
	})
	p := startReader(t, port.url)

	answer, body := readerAnswer(t, p)
	want := serverAnswer{ServerID: "SERVERONE", Total: 4, Read: 4, Connections: []connection{listener, callout}}
	if !reflect.DeepEqual(answer, want) {
		t.Errorf("the reader answered %+v, want %+v", answer, want)
	}
	for _, of := range []string{"4711081", "192.0.2.77", "51877", "private", "PRIV", "notifications", "static", "STATIC", "host-1", buildB} {
		if strings.Contains(body, of) {
			t.Errorf("the reader answered %q of a connection that no record names:\n%s", of, body)
		}
	}

	port.set(func(*hubPort) answering {
		return func(w http.ResponseWriter, _ int, _ map[string]any) bool {
			w.WriteHeader(http.StatusServiceUnavailable)
			return true
		}
	})
	if answer, body := readerAnswer(t, p); answer.Error == "" || answer.Read != 0 {
		t.Errorf("the reader answered %s of a server that it could not read, want it to say so", body)
	}

	for path, want := range map[string]int{
		"/healthz": http.StatusOK,
		"/connz":   http.StatusNotFound,
		"/subsz":   http.StatusNotFound,
		"/jsz":     http.StatusNotFound,
		"/varz":    http.StatusNotFound,
		"/metrics": http.StatusNotFound,
	} {
		if status, body := p.get(t, path); status != want {
			t.Errorf("the reader answered GET %s with %d %q, want %d", path, status, body, want)
		}
	}
	p.requireStopped(t)
}

// The census refuses, by name, each setting it cannot use, and repeats no credential a URL holds.
func TestTheFloorCensusRefusesASettingItCannotUse(t *testing.T) {
	t.Parallel()
	const secret = "example-secret"
	for _, row := range []struct {
		name           string
		environment    func(servers string) map[string]string
		setting, value string
	}{
		{"no hub", environmentOf, "ENVOY_FLOOR_CENSUS_HUB", ""},
		{"a hub with a scheme", environmentOf, "ENVOY_FLOOR_CENSUS_HUB", "nats://hub.example:4222"},
		{"a hub with a credential", environmentOf, "ENVOY_FLOOR_CENSUS_HUB", "user:" + secret + "@hub.example:4222"},
		{"two hubs", environmentOf, "ENVOY_FLOOR_CENSUS_HUB", "hub-0.example:4222,hub-1.example:4222"},
		{"no server", environmentOf, "ENVOY_FLOOR_CENSUS_SERVERS", ""},
		{"a server with no scheme", environmentOf, "ENVOY_FLOOR_CENSUS_SERVERS", "hub-0.example:8222"},
		{"a server with a credential", environmentOf, "ENVOY_FLOOR_CENSUS_SERVERS", "http://user:" + secret + "@hub-0.example:8222"},
		{"a server with a path", environmentOf, "ENVOY_FLOOR_CENSUS_SERVERS", "http://hub-0.example:8222/connz"},
		{"an empty server beside others", environmentOf, "ENVOY_FLOOR_CENSUS_SERVERS", "http://hub-0.example:8222,,http://hub-2.example:8222"},
		{"one server twice", environmentOf, "ENVOY_FLOOR_CENSUS_SERVERS", "http://hub-0.example:8222,http://hub-0.example:8222/"},
		{"servers beside readers", environmentOf, "ENVOY_FLOOR_CENSUS_READERS", "http://hub-0.example:7778"},
		{"a reader's address with a path", environmentThrough, "ENVOY_FLOOR_CENSUS_READERS", "http://hub-0.example:7778/connections"},
		{"an interval of 0", environmentOf, "ENVOY_FLOOR_CENSUS_INTERVAL", "0s"},
		{"an interval that is no duration", environmentOf, "ENVOY_FLOOR_CENSUS_INTERVAL", "five minutes"},
		{"no address", environmentOf, "ENVOY_FLOOR_CENSUS_METRICS_ADDR", ""},
		{"a reader of two servers", readerEnvironmentOf, "ENVOY_FLOOR_CENSUS_SERVERS", "http://hub-0.example:8222,http://hub-1.example:8222"},
		{"a reader of another reader", readerEnvironmentOf, "ENVOY_FLOOR_CENSUS_READERS", "http://hub-0.example:7778"},
		{"a reader that is a census too", readerEnvironmentOf, "ENVOY_FLOOR_CENSUS_METRICS_ADDR", "127.0.0.1:0"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			environment := row.environment("http://" + testport.Refused(t))
			environment[row.setting] = row.value
			logs := &logtest.Buffer{}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if code := run(ctx, func(name string) string { return environment[name] }, logs); code != 2 {
				t.Errorf("the census returned %d, want 2", code)
			}
			if logged := logs.String(); !strings.Contains(logged, row.setting) || strings.Contains(logged, secret) {
				t.Errorf("the refusal %q must name %s and repeat no credential", logged, row.setting)
			}
		})
	}
}
