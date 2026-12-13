package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/metrics/metricstest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testparallel"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Run(func() int { return testnats.Main(m) })) }

func TestEveryTestCallsParallelOrSaysWhyNot(t *testing.T) {
	t.Parallel()
	testparallel.Require(t, ".")
}

type bridgeProgram struct {
	process     *cmdtest.Process
	url, prefix string
	events      chan string
}

// The scripted MCP server answers initialization and resource reads, and sends a notification
// only when the test asks. The bridge's completed publish log is the work's completion barrier.
func startRecordedBridge(t *testing.T, uri string) *bridgeProgram {
	t.Helper()
	// The bridge is not a stream owner. Supply the stream its notification publish needs.
	owner, err := bus.ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatal(err)
	}
	owner.Close()
	events := make(chan string, 8)
	fake := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/sse" {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: endpoint\ndata: http://%s/message\n\n", r.Host)
			w.(http.Flusher).Flush()
			for {
				select {
				case message := <-events:
					fmt.Fprintf(w, "event: message\ndata: %s\n\n", message)
					w.(http.Flusher).Flush()
				case <-r.Context().Done():
					return
				}
			}
		}
		var request struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode MCP request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		result := `{}`
		if request.Method == "resources/read" {
			result = `{"contents":[{"uri":"demo://one","text":"the scripted resource"}]}`
		}
		if request.ID != 0 {
			events <- fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":%s}`, request.ID, result)
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	_ = fake.Listener.Close()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	fake.Listener = listener
	fake.Start()
	t.Cleanup(fake.Close)
	config := filepath.Join(t.TempDir(), "bridge.json")
	data := fmt.Sprintf(`{"servers":[{"name":"scripted","transport":"http","url":%q,"resources":["demo://one"],"source":"envoy","topic_template":"notifications.team.{name}","uri_pattern":"demo://(?P<name>.+)"}]}`, fake.URL)
	if err := os.WriteFile(config, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	binary := cmdtest.Build(t, "envoy-mcp")
	for {
		_, ports, err := testport.LoopbackPorts(1)
		if err != nil {
			t.Fatal(err)
		}
		port := ports[0]
		cmd := exec.Command(binary)
		cmd.Env = []string{"ENVOY_MACHINE_ID=jsapi-bridge", "NATS_URLS=" + uri, "ENVOY_MCP_CONFIG=" + config, "PORT=" + strconv.Itoa(port), "ENVOY_INBOX_PREFIX=_INBOX_jsapi_bridge"}
		process := cmdtest.Start(t, "the bridge", cmd)
		url := "http://127.0.0.1:" + strconv.Itoa(port)
		ready := testwait.Until(t, "the bridge HTTP server to answer or report a taken port", func() (bool, bool) {
			select {
			case <-process.Exited:
				if testport.AddressInUse(fmt.Errorf("%s", process.Output.String())) {
					return false, true
				}
				t.Fatalf("the bridge exited: %s", process.Output.String())
			default:
			}
			request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, url+"/healthz", nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err := http.DefaultClient.Do(request)
			if err != nil {
				return false, false
			}
			response.Body.Close()
			return response.StatusCode == http.StatusOK, response.StatusCode == http.StatusOK
		})
		if !ready {
			continue
		}
		t.Logf("inbox prefix _INBOX_jsapi_bridge; served port %d", port)
		return &bridgeProgram{process: process, url: url, prefix: "_INBOX_jsapi_bridge", events: events}
	}
}

func bridgeMetrics(t *testing.T, p *bridgeProgram) string {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, p.url+"/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("the bridge /metrics answered %d: %s", response.StatusCode, body)
	}
	return string(body)
}

// The constructor's stream request is already in the first cut, before the bridge is ready.
// A scripted MCP notification completes at the publish log, not after a quiet interval.
func TestTheBridgeCountsEveryJetStreamAPIRequestTheServerSaw(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	recorder := testnats.RecordJSAPI(t, uri, "_INBOX_jsapi_bridge")
	p := startRecordedBridge(t, uri)
	startup := listenertest.MustAPICut(t, bridgeMetrics(t, p))
	listenertest.RequireExactAPIDelta(t, "the bridge's one scripted startup stream lookup", listenertest.APIAtStart(startup), startup, map[string]uint64{
		"A STREAM.INFO sdk none": 1, "R STREAM.INFO sdk none none": 1, "O stream_subjects api success none": 1,
	})
	var lifetime string
	read := func() (int64, int64, int64, float64) {
		t.Helper()
		body := bridgeMetrics(t, p)
		var a, r, b int64
		var at float64
		var identity []string
		valid := false
		for line := range strings.Lines(body) {
			fields := strings.Fields(line)
			if len(fields) != 2 || strings.HasPrefix(line, "#") {
				continue
			}
			value, err := strconv.ParseFloat(fields[1], 64)
			if err != nil {
				t.Fatal(err)
			}
			name, _, _ := strings.Cut(fields[0], "{")
			switch name {
			case bus.JetStreamAPIAttemptsMetric:
				a += int64(value)
			case bus.JetStreamAPIAnswersMetric:
				r += int64(value)
			case bus.JetStreamAPIRawRefusalsMetric:
				if value != 0 {
					t.Fatalf("unexpected raw refusal: %s", line)
				}
			case bus.JetStreamAPIBalanceMetric:
				b += int64(value)
			case bus.JetStreamAPICutTimestampMetric:
				at = value
			case bus.JetStreamAPICutValidMetric:
				valid = value == 1
			case "envoy_jetstream_api_lifetime_id", "envoy_jetstream_api_lifetime_start_seconds":
				identity = append(identity, line)
			}
		}
		if at == 0 || a == 0 || a-r != b {
			t.Fatalf("missing or invalid bridge cut: A=%d R=%d B=%d at=%v", a, r, b, at)
		}
		current := strings.Join(identity, "\n")
		if !valid || len(identity) != 5 || (lifetime != "" && lifetime != current) {
			t.Fatalf("missing, invalid or changed bridge lifetime: %q -> %q", lifetime, current)
		}
		lifetime = current
		return a, r, b, at
	}
	a0, r0, b0, t0 := read()
	if err := recorder.Flush(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	s0 := int64(recorder.Counts()[p.prefix])
	if r0 > s0 || s0 > a0 {
		t.Fatalf("startup: answers %d <= recorder %d <= A-F %d failed", r0, s0, a0)
	}
	p.events <- `{"jsonrpc":"2.0","method":"notifications/resources/updated","params":{"uri":"demo://one"}}`
	p.process.WaitForOutput(t, "published to notifications.team.one")
	a1, r1, b1, t1 := read()
	listenertest.RequireExactAPIDelta(t, "one scripted MCP resource notification", startup, listenertest.MustAPICut(t, bridgeMetrics(t, p)), map[string]uint64{
		"O stored_publish publish success none": 1,
	})
	if err := recorder.Flush(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	s1 := int64(recorder.Counts()[p.prefix])
	lower, upper := max(int64(0), r1-r0-b0), b0+a1-a0
	if r1 > s1 || s1 > a1 || s1-s0 < lower || s1-s0 > upper || upper != r1-r0+b1 || t1 <= t0 {
		t.Fatalf("endpoint bounds %d <= recorder delta %d <= %d failed: A %d->%d R %d->%d B %d->%d", lower, s1-s0, upper, a0, a1, r0, r1, b0, b1)
	}
	t.Logf("B0=%d B1=%d dA=%d dR=%d dF=0; %d <= recorder delta %d <= %d; elapsed %.6fs", b0, b1, a1-a0, r1-r0, lower, s1-s0, upper, t1-t0)
	p.process.Terminate(t)
	p.process.WaitExit(t, "SIGTERM")
}

var bridgeBankSeries = []string{
	"# TYPE envoy_jetstream_api_answers_total counter", "# TYPE envoy_jetstream_api_attempts_total counter",
	"# TYPE envoy_jetstream_api_cut_timestamp_seconds gauge", "# TYPE envoy_jetstream_api_cut_valid gauge",
	"# TYPE envoy_jetstream_api_lifetime_id gauge", "# TYPE envoy_jetstream_api_lifetime_start_seconds gauge",
	"# TYPE envoy_jetstream_api_raw_refusals_total counter", "# TYPE envoy_jetstream_api_unresolved_balance gauge",
	"# TYPE envoy_jetstream_operation_outcomes_total counter",
}

// The runtime inventory also checks every observed label name against its fixed schema; no
// subject, inbox, session or process id can appear as a new label on this surface.
func TestEveryNewBridgeSeriesTakesItsLabelsFromAListOrKeepsThemWhole(t *testing.T) {
	t.Parallel()
	registry, _ := newBridgeMetrics()
	var rows []metricstest.Row
	for _, declaration := range bridgeBankSeries {
		rows = append(rows, metricstest.Row{Name: strings.Fields(declaration)[2]})
	}
	if err := metricstest.CheckLabels(registry, rows...); err != nil {
		t.Fatalf("the bridge's registered label inventory: %v", err)
	}
	p := startRecordedBridge(t, testnats.URL(t))
	body := bridgeMetrics(t, p)
	for _, declaration := range bridgeBankSeries {
		if strings.Count(body, declaration+"\n") != 1 {
			t.Errorf("the bridge must serve exactly one %s", declaration)
		}
	}
	for line := range strings.Lines(body) {
		if strings.HasPrefix(line, "#") {
			continue
		}
		_, labels, ok := strings.Cut(line, "{")
		if !ok {
			continue
		}
		labels, _, _ = strings.Cut(labels, "}")
		for _, label := range strings.Split(labels, ",") {
			name, _, _ := strings.Cut(label, "=")
			if !slices.Contains([]string{"family", "origin", "caller", "code", "cause", "kind", "outcome", "part"}, name) {
				t.Errorf("unlisted runtime label %s", label)
			}
		}
	}
	p.process.Terminate(t)
	p.process.WaitExit(t, "SIGTERM")
}

func TestTheBridgeServesEverySeriesOfItsList(t *testing.T) {
	t.Parallel()
	p := startRecordedBridge(t, testnats.URL(t))
	var served []string
	for line := range strings.Lines(bridgeMetrics(t, p)) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "# TYPE ") {
			served = append(served, line)
		}
	}
	slices.Sort(served)
	raw, err := os.ReadFile(filepath.Join("testdata", "served-series.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(served, "\n")+"\n" != string(raw) {
		t.Fatalf("bridge served series differ from testdata/served-series.txt:\n%s", strings.Join(served, "\n"))
	}
	p.process.Terminate(t)
	p.process.WaitExit(t, "SIGTERM")
}
