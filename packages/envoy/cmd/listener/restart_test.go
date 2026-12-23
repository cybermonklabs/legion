package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A NATS server restart leaves the listener following the interest registry, and a shutdown soon
// after one is still ordered. A restart loses the server's ephemeral consumers, each KV watcher's
// ordered consumer among them. nats.go replaces a lost ordered consumer only once it notices the
// missed heartbeats, up to twenty seconds later, so a watcher the reconnect does not replace keeps
// serving the cache it had while another listener's subscriptions go unseen, and a shutdown in
// that window deletes a consumer the server no longer has, which the watcher's end reports at WARN
// because the consumer is gone either way (kvwatch.Watcher.End, LEGION-278). Every ERROR line
// fails the test.
func TestListenerFollowsTheInterestRegistryAcrossNATSRestarts(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	listener := startListenerProcess(t, promptListenerBinary(t), uri, "restart-test")
	listener.waitHealthy(t)
	ctx := testwait.Context(t)

	writerSession := func(round int) string { return "ses_restart_writer_" + strconv.Itoa(round) }
	subscribe := func(round int) {
		writer := testnats.Connect(t, uri)
		registry, err := store.Open(t.Context(), writer)
		if err != nil {
			t.Fatalf("restart %d: open the interest registry as another listener: %v", round, err)
		}
		sessionID := writerSession(round)
		if _, err := registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "other-listener"}, []string{"notifications.agent." + sessionID}); err != nil {
			t.Fatalf("restart %d: subscribe through another listener: %v", round, err)
		}
		writer.Close()
		testwait.Until(t, "restart "+strconv.Itoa(round)+": the listener's interest cache to list the subscription another listener wrote", func() (bool, bool) {
			listed := listsInterest(t, ctx, listener.port, sessionID)
			return listed, listed
		})
	}
	subscribe(0)

	for restart := 1; restart <= 3; restart++ {
		server.Stop(t)
		server.Start(t)
		testwait.Until(t, "restart "+strconv.Itoa(restart)+": the listener to reconnect", func() (string, bool) {
			output := listener.Output.String()
			return output, strings.Count(output, "envoy nats reconnected") >= restart
		})

		kept := func() {
			for round := range restart {
				if id := writerSession(round); !listsInterest(t, ctx, listener.port, id) {
					t.Fatalf("restart %d: while its bucket was read again, the interest cache stopped listing %s, written before the restart", restart, id)
				}
			}
		}
		warmUp := interestWarmUp(t, listener, restart+1, kept)
		if warmUp["outcome"] != "completed" || warmUp["entries"] != float64(restart) || warmUp["delete_markers"] != float64(0) {
			t.Fatalf("restart %d: the interest cache's warm-up after the reconnect = %v, want a completed read of the whole bucket, its %d interests and no delete markers", restart, warmUp, restart)
		}
		kept()

		subscribe(restart)
	}

	listener.Terminate(t)
	listener.WaitExit(t, "SIGTERM")
	if !strings.Contains(listener.Output.String(), "envoy-listener shutdown complete") {
		t.Fatalf("the listener did not finish its ordered shutdown:\n%s", listener.Output.String())
	}
	for _, line := range strings.Split(listener.Output.String(), "\n") {
		if errorLine.MatchString(line) {
			t.Fatalf("NATS restarts and the shutdown after them logged an error: %s", line)
		}
	}
}

func interestWarmUp(t *testing.T, p *listenerProcess, n int, while func()) map[string]any {
	t.Helper()
	var warmUp map[string]any
	testwait.Until(t, "the listener's interest registry warm-up line "+strconv.Itoa(n), func() (string, bool) {
		while()
		output := p.Output.String()
		seen := 0
		for line := range strings.SplitSeq(output, "\n") {
			var record map[string]any
			if json.Unmarshal([]byte(line), &record) == nil && record["msg"] == "interest registry cache warm-up" {
				if seen++; seen == n {
					warmUp = record
					return "", true
				}
			}
		}
		return output, false
	})
	return warmUp
}

func listsInterest(t *testing.T, ctx context.Context, port int, sessionID string) bool {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(port)+"/v1/interests/", nil)
	if err != nil {
		t.Fatalf("interests request: %v", err)
	}
	request.Header.Set("Authorization", "Bearer "+listenerTestToken)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	var interests []store.Interest
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&interests) != nil {
		return false
	}
	for _, interest := range interests {
		if interest.SessionID == sessionID {
			return true
		}
	}
	return false
}
