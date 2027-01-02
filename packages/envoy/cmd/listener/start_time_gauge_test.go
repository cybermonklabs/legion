package main

import (
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
