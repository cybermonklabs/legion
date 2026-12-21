package main

import (
	"context"
	"encoding/json"
	"fmt"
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
	// The prompt build redials within milliseconds of each restart rather than on nats.go's next
	// 1 s ReconnectWait (promptReconnectBuild); the row waits for each reconnect it reads.
	listener := startListenerProcess(t, promptListenerBinary(t), uri, "restart-test")
	listener.waitHealthy(t)
	// ctx is every request's here: a call the listener never answers ends where the waits give up.
	ctx := testwait.Context(t)

	// writerSession is the session a round's write subscribes.
	writerSession := func(round int) string { return "ses_restart_writer_" + strconv.Itoa(round) }
	// subscribe writes an interest through another listener's registry and waits for this
	// listener's cache to list it, failing as round's write when it never does.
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
	// One interest before the first restart, so the read after the reconnect has a row to keep: an
	// empty bucket's read keeps nothing and would prove nothing.
	subscribe(0)

	for restart := 1; restart <= 3; restart++ {
		server.Stop(t)
		server.Start(t)
		testwait.Until(t, "restart "+strconv.Itoa(restart)+": the listener to reconnect", func() (string, bool) {
			output := listener.Output.String()
			return output, strings.Count(output, "envoy nats reconnected") >= restart
		})

		// Every watcher a watch installs reads the whole bucket again, and nothing empties the
		// cache first (kvwatch.Cache): the reconnect hook's Rewatch does not resume after the last
		// revision applied, so its warm-up is a completed read holding every interest written so
		// far. The copy keeps its rows through that read and removes only what a completed read
		// found no evidence of (kvwatch.Copy's BeginRead and CompleteRead), so
		// GET /v1/interests/, which answers from the copy, lists every one of them throughout: a
		// re-read that emptied the cache and refilled it would drop one. The write below waits for
		// the warm-up line, so it cannot land inside the read and be counted in it.
		// An answer that drops a row fails at once, whenever it comes. Only a read that fails at
		// or after the give-up is handed back: inside the warm-up wait it ends that pass unmet,
		// so the wait names its give-up.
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

// interestWarmUp waits for the listener's nth interest registry warm-up line (1 is its start's)
// and returns it, running while on every pass of the wait, which is how a caller checks what the
// cache answers while the read it waits for runs. An error from while ends that pass unmet, so it
// is what the wait names if it gives up.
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

// listsInterest reports whether the listener's GET /v1/interests/, which answers from its cache,
// lists the session, or the error of a call that got no such answer: a failed request, a status
// other than 200 or a body that does not decode. The request carries ctx, the caller's
// testwait.Context.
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
