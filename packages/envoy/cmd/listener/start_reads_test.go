package main

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAStartReadThatIsNotAnsweredWaits(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, machineID, stream, line string
		env                           []string
	}{
		{name: "the server's time", machineID: "box-time-unanswered", stream: "ENVOY_NOTIFICATIONS",
			line: "notification stream read failed; retrying"},
		{name: "the CI copies stream's identity", machineID: "box-copies-unanswered", stream: "ENVOY_CI_COPIES",
			line: "CI copies stream read failed; retrying", env: ciLaneListenerEnv("ENVOY_GITHUB_CI_COPIES=on")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			relay := startSubjectStallRelay(t, uri)
			listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), relay.relayed, row.machineID, row.env...)
			testwait.WithinPolling(t, testwait.Bounded(t, time.Hour, 30*time.Second), 200*time.Millisecond,
				"the start to wait for its copied buckets, which come before the read", func() bool {
					code, status, missing := healthzMissing(t, listener.port)
					return code == http.StatusServiceUnavailable && status == "waiting" && slices.Contains(missing, bus.SessionBucket)
				})

			subject := "$JS.API.STREAM.INFO." + row.stream
			relay.stall(subject)
			listenertest.Provision(t, uri, nil)
			testwait.Next(t, "the start's read of "+row.stream+" to reach NATS", &relay.swallowed, func(read string) bool { return read == subject })
			while := "NATS left its read of " + row.stream + " unanswered"
			failures := func() []map[string]any {
				return linesIn(listener.Output.String(), row.line, map[string]any{"level": "WARN", "stream": row.stream})
			}
			testwait.WithinPolling(t, testwait.Bounded(t, time.Hour, 30*time.Second), 200*time.Millisecond,
				fmt.Sprintf("the listener to log %q while %s", row.line, while), func() bool {
					requireLiveAndStarting(t, listener, while)
					return len(failures()) > 0
				})
			if record := failures()[0]; record["retry_in"] != "2s" {
				t.Fatalf("the unanswered read = %v, want retry_in 2s", record)
			}
			requireLiveAndStarting(t, listener, while)

			relay.stall()
			listener.waitHealthy(t)
		})
	}
}

func TestACICopiesIdentityReadTheGrantRefusesIsNamedAndTriedAgain(t *testing.T) {
	t.Parallel()
	const subject = "$JS.API.STREAM.INFO.ENVOY_CI_COPIES"
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, ">")
	logs := &cmdtest.LockedBuffer{}
	logger := logging.NewWithWriter("test-machine", logs)
	client, err := bus.Connect([]string{grant.URL}, bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithLogger(logger.Slog()))
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	grant.Grant(t, "$JS.API.INFO")

	done := make(chan *ciCopyEpoch, 1)
	go func() { done <- openCICopyEpoch(t.Context(), client, logger, nil) }()
	refusals := testwait.Until(t, "the start to name the refused read twice", func() ([]map[string]any, bool) {
		found := linesIn(logs.String(), "CI copies stream refused by the NATS grant; retrying", map[string]any{
			"level": "ERROR", "stream": "ENVOY_CI_COPIES", "subject": subject, "grant": webhookListenerGrant,
		})
		return found, len(found) >= 2
	})
	for i, wait := range []string{"1s", "2s"} {
		if record := refusals[i]; record["retry_in"] != wait || !strings.Contains(fmt.Sprint(record["error"]), "Permissions Violation") {
			t.Fatalf("refusal %d = %v, want retry_in %s and the server's violation", i+1, record, wait)
		}
	}
	grant.Grant(t, subject)
	if _, ok := testwait.Within(done, 30*time.Second); !ok {
		t.Fatalf("the start did not go on within 30 s of the grant that allows its read:\n%s", logs.String())
	}
}
