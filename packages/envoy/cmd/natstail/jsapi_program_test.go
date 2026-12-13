package main

import (
	"fmt"
	"io"
	"net/http"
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

type tailProgram struct {
	process *cmdtest.Process
	url     string
}

// The first printed envelope proves the core subscription is serving and the constructor's
// requests finished. Count two leaves the process open until the test sends the final envelope.
func startRecordedTail(t *testing.T, uri string, server *testnats.Server) *tailProgram {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "legion"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "legion", "envoy.json"), []byte(fmt.Sprintf(`{"envoy":{"natsUrls":[%q]}}`, uri)), 0o600); err != nil {
		t.Fatal(err)
	}
	binary := cmdtest.Build(t, "natstail")
	cmd := exec.Command(binary, "-subject", "notifications.team.jsapi", "-count", "2", "-timeout", "2m")
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "XDG_CONFIG_HOME=" + dir, "ENVOY_INBOX_PREFIX=_INBOX_jsapi_tail", "ENVOY_METRICS_ADDR=" + testport.LoopbackIP().String() + ":0"}
	process := cmdtest.Start(t, "the tail", cmd)
	waitForNATSSubscription(t, testwait.Context(t), server, "notifications.team.jsapi")
	publisher := testnats.Connect(t, uri)
	if err := publisher.Publish("notifications.team.jsapi", []byte(`{"event_id":"first"}`)); err != nil {
		t.Fatal(err)
	}
	if err := publisher.Flush(); err != nil {
		t.Fatal(err)
	}
	process.WaitForOutput(t, `{"event_id":"first"}`)
	var address string
	for line := range strings.Lines(process.Output.String()) {
		if _, rest, ok := strings.Cut(line, "metrics listening on "); ok {
			address = strings.TrimSpace(rest)
		}
	}
	if address == "" {
		t.Fatalf("the serving tail opened no metrics endpoint:\n%s", process.Output.String())
	}
	t.Logf("inbox prefix _INBOX_jsapi_tail; served address %s", address)
	return &tailProgram{process: process, url: "http://" + address}
}

func tailMetrics(t *testing.T, p *tailProgram) string {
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
		t.Fatalf("tail /metrics answered %d: %s", response.StatusCode, body)
	}
	return string(body)
}

func TestTheTailCountsEveryJetStreamAPIRequestTheServerSaw(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	recorder := testnats.RecordJSAPI(t, uri, "_INBOX_jsapi_tail")
	p := startRecordedTail(t, uri, server)
	startup := listenertest.MustAPICut(t, tailMetrics(t, p))
	listenertest.RequireExactAPIDelta(t, "the tail's one scripted startup lookup of an absent stream", listenertest.APIAtStart(startup), startup, map[string]uint64{
		"A STREAM.INFO sdk none": 1, "R STREAM.INFO sdk none 10059": 1, "O stream_subjects api coded_error 10059": 1,
	})
	var previous [3]int64
	var before int64
	var previousTime float64
	var lifetime string
	for cut := range 2 {
		body := tailMetrics(t, p)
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
		if a == 0 || at == 0 || a-r != b {
			t.Fatalf("missing or invalid tail cut: A=%d R=%d B=%d at=%v", a, r, b, at)
		}
		current := strings.Join(identity, "\n")
		if !valid || len(identity) != 5 || (lifetime != "" && lifetime != current) {
			t.Fatalf("missing, invalid or changed tail lifetime: %q -> %q", lifetime, current)
		}
		lifetime = current
		if err := recorder.Flush(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
		seen := int64(recorder.Counts()["_INBOX_jsapi_tail"])
		if r > seen || seen > a {
			t.Fatalf("cut %d: answers %d <= recorder %d <= A-F %d failed", cut, r, seen, a)
		}
		if cut == 1 {
			lower, upper := max(int64(0), r-previous[1]-previous[2]), previous[2]+a-previous[0]
			if seen-before < lower || seen-before > upper || upper != r-previous[1]+b || at <= previousTime {
				t.Fatalf("endpoint bounds %d <= recorder delta %d <= %d failed", lower, seen-before, upper)
			}
			t.Logf("B0=%d B1=%d dA=%d dR=%d dF=0; %d <= recorder delta %d <= %d; elapsed %.6fs", previous[2], b, a-previous[0], r-previous[1], lower, seen-before, upper, at-previousTime)
		}
		previous, before, previousTime = [3]int64{a, r, b}, seen, at
	}
	listenertest.RequireExactAPIDelta(t, "core envelopes cause no JetStream API request or operation", startup, listenertest.MustAPICut(t, tailMetrics(t, p)), map[string]uint64{})
	finishRecordedTail(t, p, uri)
}

func finishRecordedTail(t *testing.T, p *tailProgram, uri string) {
	t.Helper()
	publisher := testnats.Connect(t, uri)
	if err := publisher.Publish("notifications.team.jsapi", []byte(`{"event_id":"last"}`)); err != nil {
		t.Fatal(err)
	}
	if err := publisher.Flush(); err != nil {
		t.Fatal(err)
	}
	p.process.WaitExit(t, "its second envelope")
	if p.process.Cmd.ProcessState.ExitCode() != 0 {
		t.Fatalf("tail failed: %s", p.process.Output.String())
	}
}

var tailBankSeries = []string{
	"# TYPE envoy_jetstream_api_answers_total counter", "# TYPE envoy_jetstream_api_attempts_total counter",
	"# TYPE envoy_jetstream_api_cut_timestamp_seconds gauge", "# TYPE envoy_jetstream_api_cut_valid gauge",
	"# TYPE envoy_jetstream_api_lifetime_id gauge", "# TYPE envoy_jetstream_api_lifetime_start_seconds gauge",
	"# TYPE envoy_jetstream_api_raw_refusals_total counter", "# TYPE envoy_jetstream_api_unresolved_balance gauge",
	"# TYPE envoy_jetstream_operation_outcomes_total counter",
}

func TestEveryNewTailSeriesTakesItsLabelsFromAListOrKeepsThemWhole(t *testing.T) {
	t.Parallel()
	registry, _ := newTailMetrics()
	var rows []metricstest.Row
	for _, declaration := range tailBankSeries {
		rows = append(rows, metricstest.Row{Name: strings.Fields(declaration)[2]})
	}
	if err := metricstest.CheckLabels(registry, rows...); err != nil {
		t.Fatalf("the tail's registered label inventory: %v", err)
	}
	server, uri := testnats.Start(t)
	p := startRecordedTail(t, uri, server)
	body := tailMetrics(t, p)
	for _, declaration := range tailBankSeries {
		if strings.Count(body, declaration+"\n") != 1 {
			t.Errorf("the tail must serve exactly one %s", declaration)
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
	finishRecordedTail(t, p, uri)
}

func TestTheTailServesEverySeriesOfItsList(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	p := startRecordedTail(t, uri, server)
	var served []string
	for line := range strings.Lines(tailMetrics(t, p)) {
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
		t.Fatalf("tail served series differ from testdata/served-series.txt:\n%s", strings.Join(served, "\n"))
	}
	finishRecordedTail(t, p, uri)
}
