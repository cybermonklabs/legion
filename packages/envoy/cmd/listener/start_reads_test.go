package main

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAStartReadThatIsNotAnsweredWaits(t *testing.T) {
	t.Parallel()
	const stream = "ENVOY_CI_COPIES"
	uri := testnats.URL(t)
	relay := parttest.StartStallRelay(t, uri)
	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), relay.Relayed, "box-copies-unanswered", ciLaneListenerEnv("ENVOY_GITHUB_CI_COPIES=on")...)
	testwait.WithinPolling(t, testwait.Bounded(t, time.Hour, 30*time.Second), 200*time.Millisecond,
		"the start to wait for its copied buckets, which come before the read", func() bool {
			code, status, missing := healthzMissing(t, listener.port)
			return code == http.StatusServiceUnavailable && status == "waiting" && slices.Contains(missing, bus.CIStateBucket)
		})

	const subject = "$JS.API.STREAM.INFO." + stream
	relay.Stall(subject)
	listenertest.Provision(t, uri, nil)
	testwait.Next(t, "the start's read of "+stream+" to reach NATS", &relay.Swallowed, func(read string) bool { return read == subject })
	const line = "CI copies stream read failed; retrying"
	const while = "NATS left its read of " + stream + " unanswered"
	failures := func() []map[string]any {
		return parttest.Lines(listener.Output.String(), line, map[string]any{"level": "WARN", "stream": stream})
	}
	testwait.WithinPolling(t, testwait.Bounded(t, time.Hour, 30*time.Second), 200*time.Millisecond,
		fmt.Sprintf("the listener to log %q while %s", line, while), func() bool {
			requireLiveAndStarting(t, listener, while)
			return len(failures()) > 0
		})
	if record := failures()[0]; record["retry_in"] != "2s" {
		t.Fatalf("the unanswered read = %v, want retry_in 2s", record)
	}
	requireLiveAndStarting(t, listener, while)

	relay.Stall()
	listener.waitHealthy(t)
}
