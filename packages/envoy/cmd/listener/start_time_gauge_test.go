package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A listener serves its process's start on /metrics as envoy_listener_start_time_seconds, in Unix
// seconds, from the first scrape it answers, under its machine (label machine, its
// ENVOY_MACHINE_ID). A reader of two scrapes of a counter, as
// packages/envoy/scripts/legacy-subjects-gate.sh compares envoy_listener_legacy_subjects_total 72
// hours apart, holds the two to one process only while this sample stays the same; for a listener
// outside a cluster nothing else shows a restart, and its machine label is what holds the URL the
// operator gave to the machine it named. The sample lies between the moment before the test
// started the process and the moment its first answer arrived, and a second process started
// after the first answered reports a start no earlier than that answer. The gate's own test holds
// the reading side: a counter a restart reset, read through this sample, is caught where the pod's
// restart count stayed the same (legacy-subjects-gate.test.sh).
func TestTheStartTimeGaugeIsTheProcessStart(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	binary := cmdtest.Build(t, "envoy-listener")

	before := time.Now().Unix()
	first := startListenerProcess(t, binary, uri, "start-time-gauge-first")
	started, machine := startTimeSample(t, first)
	answered := time.Now().Unix()
	if started < before || started > answered {
		t.Fatalf("envoy_listener_start_time_seconds = %d, want the process start, between %d (before the process was started) and %d (its first answer)", started, before, answered)
	}
	if machine != "start-time-gauge-first" {
		t.Fatalf("envoy_listener_start_time_seconds names machine %q, want the listener's ENVOY_MACHINE_ID start-time-gauge-first", machine)
	}

	second := startListenerProcess(t, binary, uri, "start-time-gauge-second")
	if again, _ := startTimeSample(t, second); again < answered {
		t.Fatalf("the second process reports envoy_listener_start_time_seconds = %d, before %d, when the first had already answered: the sample is not its own process's start", again, answered)
	}
}

// A listener logs its old-form counter and its start-time gauge, as /metrics serves them, on a
// line of its own ("listener legacy subjects", attribute metrics) with the Unix second it read
// them at (attribute at), once as it starts and every minute after. legacy-subjects-gate.sh reads
// a listener in a cluster from that line of its pod's log: the operator who runs the gate may read
// each listener pod's log, and may not reach Dispatch's listener's /metrics (no pod proxy in that
// namespace, and a NetworkPolicy admitting its port from Dispatch's pods alone). The line's start
// sample is the one /metrics serves, and its counter is declared with its TYPE line, which the
// gate requires of a build that counts old-form names at all. The line carries the collector's
// metrics alone, the route counter and the relay-socket gauge among them from the first line, the
// gauge at 0 on a listener that holds no socket, as listener-retirement-reader.sh reads it.
func TestTheListenerLogsItsOldFormCounterAndStart(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	binary := cmdtest.Build(t, "envoy-listener")
	before := time.Now().Unix()
	listener := startListenerProcess(t, binary, uri, "legacy-subjects-log")
	scraped, machine := startTimeSample(t, listener)
	listener.WaitForOutput(t, `"msg":"`+legacySubjectsLogLine+`"`)

	type logLine struct {
		Msg     string `json:"msg"`
		At      int64  `json:"at"`
		Metrics string `json:"metrics"`
	}
	var logged []logLine
	for line := range strings.SplitSeq(listener.Output.String(), "\n") {
		var entry logLine
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Msg == legacySubjectsLogLine {
			logged = append(logged, entry)
		}
	}
	if len(logged) == 0 {
		t.Fatalf("no line of the listener's output is a JSON %q line:\n%s", legacySubjectsLogLine, listener.Output.String())
	}
	first := logged[0]
	if first.At < before || first.At > time.Now().Unix() {
		t.Fatalf("the line's at = %d, want the moment it was logged, between %d and now", first.At, before)
	}
	if !strings.Contains(first.Metrics, "# TYPE "+legacySubjectsMetric+" counter\n") {
		t.Fatalf("the line's metrics carry no TYPE line naming %s a counter:\n%s", legacySubjectsMetric, first.Metrics)
	}
	if fromLog, logMachine := oneStartTimeSample(t, first.Metrics); fromLog != scraped || logMachine != machine {
		t.Fatalf("the line's %s = %d under machine %q, want /metrics' %d under %q", startTimeMetric, fromLog, logMachine, scraped, machine)
	}
	for line := range strings.SplitSeq(strings.TrimSpace(first.Metrics), "\n") {
		if !slices.ContainsFunc(legacySubjectsLogMetrics, func(metric string) bool { return strings.Contains(line, metric) }) {
			t.Fatalf("the line's metrics carry %q, which is none of the collector's metrics %v", line, legacySubjectsLogMetrics)
		}
	}
	if !strings.Contains(first.Metrics, "\n"+relaySocketsMetric+" 0\n") || !strings.Contains(first.Metrics, "# TYPE "+listenerRequestsMetric+" counter\n") {
		t.Fatalf("the first line's metrics carry no %s at 0 and no TYPE line naming %s a counter, which every listener registers from its start:\n%s", relaySocketsMetric, listenerRequestsMetric, first.Metrics)
	}
}

// startTimeSample scrapes listener's /metrics until it answers 200, through the shared wait
// (testwait), each request under its context, failing the test at once when the listener exits
// first, and returns its one envoy_listener_start_time_seconds sample and the machine it names,
// failing the test when the scrape carries none, more than one, or one that is not a whole number
// under one machine label.
func startTimeSample(t *testing.T, listener *listenerProcess) (int64, string) {
	t.Helper()
	url := "http://127.0.0.1:" + strconv.Itoa(listener.port) + "/metrics"
	ctx := testwait.Context(t)
	var scrape string
	testwait.Until(t, "GET "+url+" to answer 200", func() (string, bool) {
		select {
		case <-listener.Exited:
			t.Fatalf("the listener exited before GET %s answered 200:\n%s", url, listener.Output.String())
		default:
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			t.Fatalf("make the request GET %s: %v", url, err)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return err.Error(), false
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil || response.StatusCode != http.StatusOK {
			return fmt.Sprintf("%d, reading the body: %v", response.StatusCode, err), false
		}
		scrape = string(body)
		return "200", true
	})
	return oneStartTimeSample(t, scrape)
}

// oneStartTimeSample reads scrape's one envoy_listener_start_time_seconds sample, with its TYPE
// line naming it a gauge, and the machine its one label names.
func oneStartTimeSample(t *testing.T, scrape string) (int64, string) {
	t.Helper()
	const name = "envoy_listener_start_time_seconds"
	if !strings.Contains(scrape, "# TYPE "+name+" gauge\n") {
		t.Fatalf("/metrics carries no TYPE line naming %s a gauge:\n%s", name, scrape)
	}
	sample := regexp.MustCompile(`^` + name + `\{machine="([^"\\]*)"\} (\S+)$`)
	var samples [][]string
	for line := range strings.SplitSeq(scrape, "\n") {
		if strings.HasPrefix(line, name+" ") || strings.HasPrefix(line, name+"{") {
			match := sample.FindStringSubmatch(line)
			if match == nil {
				t.Fatalf("%s's sample %q names no machine in its one label", name, line)
			}
			samples = append(samples, match)
		}
	}
	if len(samples) != 1 {
		t.Fatalf("/metrics carries %d samples of %s, want 1:\n%s", len(samples), name, scrape)
	}
	value, err := strconv.ParseInt(samples[0][2], 10, 64)
	if err != nil {
		t.Fatalf("%s = %q, want a whole number of seconds: %v", name, samples[0][2], err)
	}
	return value, samples[0][1]
}
