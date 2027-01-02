package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestListenerFollowsTheInterestRegistryAcrossNATSRestarts(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	js, err := admin.JetStream()
	if err := errors.Join(err, bustest.ProvisionPrivateProjects(js, 1), bustest.MarkPrivateProjectsSynced(js)); err != nil {
		t.Fatalf("give the listener a list of private projects: %v", err)
	}
	admin.Close()
	listener := startListenerProcess(t, heldInterestScanListenerBinary(t), uri, "restart-test")
	listener.waitHealthy(t)
	ctx := testwait.Context(t)

	writerSession := func(round int) string { return "ses_restart_writer_" + strconv.Itoa(round) }
	subscribe := func(round int) {
		writer := testnats.Connect(t, uri)
		registry, err := store.Open(t.Context(), writer)
		if err != nil {
			t.Fatalf("restart %d: open the interest registry as another listener: %v", round, err)
		}
		t.Cleanup(registry.StopWatch)
		sessionID := writerSession(round)
		if _, err := registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "other-listener"}, []string{"notifications.agent." + sessionID}); err != nil {
			t.Fatalf("restart %d: subscribe through another listener: %v", round, err)
		}
		writer.Close()
		testwait.Until(t, "restart "+strconv.Itoa(round)+": the listener's interest cache to list the subscription another listener wrote", func() (string, bool) {
			listed, err := listsInterest(t, ctx, listener.port, sessionID)
			if err != nil {
				return "the last read failed: " + err.Error(), false
			}
			return "the last answer did not list " + sessionID, listed
		})
	}
	subscribe(0)

	for restart := 1; restart <= 3; restart++ {
		server.Stop(t)
		server.Start(t)
		testwait.Until(t, "restart "+strconv.Itoa(restart)+": the listener to reconnect", func() (string, bool) {
			output := listener.Output.String()
			return output, mainClientReconnects(output) >= restart
		})

		kept := func() error {
			for round := range restart {
				id := writerSession(round)
				listed, err := listsInterest(t, ctx, listener.port, id)
				if err != nil {
					if testwait.PastGiveUp(ctx) {
						return fmt.Errorf("the read of the interest cache for %s had no answer by the give-up: %w", id, err)
					}
					t.Fatalf("restart %d: read the interest cache for %s: %v", restart, id, err)
				}
				if !listed {
					t.Fatalf("restart %d: while its bucket was read again, the interest cache stopped listing %s, written before the restart", restart, id)
				}
			}
			return nil
		}
		warmUp := interestWarmUp(t, listener, restart+1, kept)
		if warmUp["outcome"] != "completed" || warmUp["entries"] != float64(restart) || warmUp["delete_markers"] != float64(0) {
			t.Fatalf("restart %d: the interest cache's warm-up after the reconnect = %v, want a completed read of the whole bucket, its %d interests and no delete markers", restart, warmUp, restart)
		}
		if err := kept(); err != nil {
			t.Fatalf("restart %d: after the warm-up, %v", restart, err)
		}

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

func interestWarmUp(t *testing.T, p *listenerProcess, n int, while func() error) map[string]any {
	t.Helper()
	var warmUp map[string]any
	testwait.Until(t, "the listener's interest registry warm-up line "+strconv.Itoa(n), func() (string, bool) {
		if err := while(); err != nil {
			return err.Error(), false
		}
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

var mainClientReconnectLine = regexp.MustCompile(`envoy nats reconnected name=(envoy |"envoy-listener )`)

func mainClientReconnects(output string) int {
	return len(mainClientReconnectLine.FindAllStringIndex(output, -1))
}

func listsInterest(t *testing.T, ctx context.Context, port int, sessionID string) (bool, error) {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(port)+"/v1/interests/", nil)
	if err != nil {
		t.Fatalf("interests request: %v", err)
	}
	request.Header.Set("Authorization", "Bearer "+listenerTestToken)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return false, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return false, fmt.Errorf("GET /v1/interests/ answered %d", response.StatusCode)
	}
	var interests []store.Interest
	if err := json.NewDecoder(response.Body).Decode(&interests); err != nil {
		return false, fmt.Errorf("decode GET /v1/interests/'s answer: %w", err)
	}
	for _, interest := range interests {
		if interest.SessionID == sessionID {
			return true, nil
		}
	}
	return false, nil
}
