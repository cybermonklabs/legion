package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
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
	// written is the revision of each round's write, in round order.
	var written []uint64
	// subscribe writes an interest through another listener's registry and waits for this
	// listener's cache to list it, failing as round's write when it never does.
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
		js, err := writer.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("restart %d: jetstream: %v", round, err)
		}
		interests, err := js.KeyValue(bus.InterestBucket)
		if err != nil {
			t.Fatalf("restart %d: open the interest bucket: %v", round, err)
		}
		entry, err := interests.Get(sessionID)
		if err != nil {
			t.Fatalf("restart %d: read the subscription back: %v", round, err)
		}
		written = append(written, entry.Revision())
		writer.Close()
		testwait.Until(t, "restart "+strconv.Itoa(round)+": the listener's interest cache to list the subscription another listener wrote", func() (bool, bool) {
			listed := listsInterest(t, ctx, listener.port, sessionID)
			return listed, listed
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

		// The reconnect hook's Rewatch resumes after the revision the copy is complete through,
		// since each restart is far shorter than the interest registry's resume age, and nothing
		// empties the cache first (kvwatch.Cache): the copy keeps its rows through the resumed
		// read, which removes none (kvwatch.Copy.CompleteRead), so GET /v1/interests/, which
		// answers from the copy, lists every interest throughout: a re-read that emptied the cache
		// and refilled it would drop one. The resumed read replays only the writes at or past the
		// revision it resumes from, and that revision is past every write but the last one before
		// the restart: the copy listed that last write once its record was applied, and may stop
		// before it counted that record as applied, so the replay holds it at most. The write below
		// waits for the warm-up line, so it cannot land inside the read and be counted in it.
		kept := func() {
			for round := range restart {
				if id := writerSession(round); !listsInterest(t, ctx, listener.port, id) {
					t.Fatalf("restart %d: while its bucket was read again, the interest cache stopped listing %s, written before the restart", restart, id)
				}
			}
		}
		warmUp := interestWarmUp(t, listener, restart+1, kept)
		from, _ := warmUp["from_revision"].(float64)
		replayable := 0
		for _, revision := range written {
			if float64(revision) >= from {
				replayable++
			}
		}
		floor := float64(1)
		if restart >= 2 {
			floor = float64(written[restart-2] + 1)
		}
		if warmUp["outcome"] != "resumed" || from < floor || warmUp["entries"].(float64) > float64(replayable) || warmUp["delete_markers"] != float64(0) {
			t.Fatalf("restart %d: the interest cache's warm-up after the reconnect = %v, want a read resumed from revision %v or later, replaying at most the %d writes at or past it, with no delete markers (writes at %v)",
				restart, warmUp, floor, replayable, written)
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

// interestWarmUp waits for the listener's nth interest registry warm-up line (1 is its start's)
// and returns it, running while on every pass of the wait, which is how a caller checks what the
// cache answers while the read it waits for runs.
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

// listsInterest reports whether the listener's GET /v1/interests/, which answers from its cache,
// lists the session. The request carries ctx, the caller's testwait.Context.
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
