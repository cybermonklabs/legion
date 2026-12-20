package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// cutRewatchCaches are the warm-up lines of the three caches the listener keeps. The reconnect
// after a cut rewatches every one of them (rewatchListenerKVWatchers), and each replacement writes
// one warm-up line, so all three say the caches came back. The cut is far shorter than any of their
// resume ages (the interest registry's and the role claims' 100 s, none for the session registry,
// whose bucket no program purges), so each replacement resumes after its copy's revision.
var cutRewatchCaches = []string{
	"interest registry cache warm-up",
	"role claims cache warm-up",
	"session registry cache warm-up",
}

// cutRewatchTimerReplies is silentCutMaxPingsOut + 1 (internal/bus/connect.go), the
// first timer tick on which nats.go can declare a connection stale.
const cutRewatchTimerReplies = 3

// A hub that stops answering runs every KV cache of the listener through kvwatch's replacement
// path, and a watcher a rewatch replaced is no operator's page. The listener declares such a hub
// lost when its pings go unanswered (bus.WithSilentCutDetection in listenerStreamOptions),
// and the reconnect that follows rewatches every cache. The freeze is what reaches this path now:
// on nats.go's default pings the same silence left the listener reading connected for four to six
// minutes, so no reconnect and no rewatch ran at all.
//
// The test checks the real listener binary:
//   - Its log has no main-client disconnect through the initial health check.
//   - Its log reports a main-client disconnect while the hub is frozen.
//   - Its log records a new warm-up for each of the three caches after the thaw.
//   - GET /v1/interests/ lists a marker written through another NATS connection after the thaw.
//   - The hub trace shows it answering at least three timer PINGs on the reconnected main
//     client, and the listener log has no further main-client disconnect.
//   - The listener log has no ERROR through those checks, including errors from replaced
//     watchers (kvwatch.Watcher.Start).
//
// This listener reaches one of the two branches of kvwatch.Watcher.Start: main opens its stores
// and waits out their warm-ups before it adds the reconnect hook, so a first start of this process
// always ends before a rewatch can replace it, and the ERROR it writes is a live cache's. The
// branch a rewatch replaced is pinned by the unit test of internal/kvwatch. What this test holds
// is the whole cut path, every cache's replacement included, to no ERROR at all.
func TestASilentCutRewatchesTheCachesWithNoErrorLine(t *testing.T) {
	t.Parallel()
	const instance = "cut-rewatch-pod"
	// The main client is named `envoy-listener <instance>` (connectListenerBus).
	const mainClient = "envoy-listener " + instance
	server, uri := testnats.StartConfig(t, "", []string{"-DV", "-js"}, true)
	listener := startListenerProcess(t, silentCutListenerBinary(t), uri, "cut-rewatch", "ENVOY_INSTANCE_ID="+instance)
	listener.waitHealthy(t)

	// This check covers startup through the first healthy response, not a full ping cycle.
	if line := disconnectLine(listener.Output.String(), mainClient); line != "" {
		t.Fatalf("the listener's main NATS client reported a disconnect before the freeze: %s", line)
	}

	thaw, output, _ := freezeUntilTheClientReportsTheCut(t, server, listener, instance)
	beforeThaw := len(output())
	beforeThawTrace := len(server.Log())
	thaw()

	// Every cache is rewatched on the reconnect, and each replacement's warm-up line says it resumed.
	for _, warmUp := range cutRewatchCaches {
		line := testwait.Until(t, fmt.Sprintf("the listener to log %q after the thaw", warmUp), func() (map[string]any, bool) {
			for logged := range strings.SplitSeq(output()[beforeThaw:], "\n") {
				var record map[string]any
				if json.Unmarshal([]byte(logged), &record) == nil && record["msg"] == warmUp {
					return record, true
				}
			}
			return nil, false
		})
		if line["outcome"] != "resumed" {
			t.Fatalf("after the thaw the listener logged %q as %v, want a read resumed after the copy's revision", warmUp, line)
		}
	}

	// The listener's cache follows the bucket again. Write a marker through a separate NATS
	// connection so only its watcher, not a local write-through, can make it visible to /v1.
	ctx := testwait.Context(t)
	writer := testnats.Connect(t, uri)
	t.Cleanup(writer.Close)
	js, err := jetstream.New(writer, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream for the independent writer: %v", err)
	}
	interests, err := js.KeyValue(ctx, bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket for the independent writer: %v", err)
	}
	const sessionID = "ses_cut_rewatch_writer"
	interest, err := json.Marshal(store.Interest{
		SessionID: sessionID,
		MachineID: "other-listener",
		Topics:    []string{contracts.LegacyAgentSubject(sessionID)},
		UpdatedAt: contracts.NowMillis(),
	})
	if err != nil {
		t.Fatalf("encode the interest marker: %v", err)
	}
	if _, err := interests.Put(ctx, sessionID, interest); err != nil {
		t.Fatalf("write the interest marker after the thaw: %v", err)
	}
	url := fmt.Sprintf("http://127.0.0.1:%d/v1/interests/", listener.port)
	testwait.Until(t, "the listener's cache to list the interest written after the thaw", func() (string, bool) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+listenerTestToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err.Error(), false
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			return resp.Status, false
		}
		var listed []store.Interest
		if err := json.NewDecoder(resp.Body).Decode(&listed); err != nil {
			return err.Error(), false
		}
		for _, item := range listed {
			if item.SessionID == sessionID {
				return "", true
			}
		}
		return fmt.Sprintf("%+v", listed), false
	})

	testwait.Until(t, "the hub to answer three timer PINGs on the reconnected main client", func() (int, bool) {
		// A false cut can stop the timer before the required replies arrive.
		if disconnectLine(output()[beforeThaw:], mainClient) != "" {
			return 0, true
		}
		replies := cutRewatchAnsweredTimerPings(server.Log()[beforeThawTrace:], mainClient)
		return replies, replies >= cutRewatchTimerReplies
	})
	if line := disconnectLine(output()[beforeThaw:], mainClient); line != "" {
		t.Fatalf("the listener's main NATS client reported a disconnect while the hub was answering: %s", line)
	}

	// Check the log through the marker read and the answered timer PINGs.
	for line := range strings.SplitSeq(output(), "\n") {
		if errorLine.MatchString(line) {
			t.Fatalf("a silent cut and its rewatch logged an error: %s", line)
		}
	}
}

// cutRewatchAnsweredTimerPings reads the hub's -DV trace after the thaw. Count only
// request/reply pairs on the same connection of the main client, which CONNECTs as name.
func cutRewatchAnsweredTimerPings(trace, name string) int {
	var mainCID string
	var pending, replies int
	for line := range strings.SplitSeq(trace, "\n") {
		if !strings.HasPrefix(line, "[TRC] ") {
			continue
		}
		_, client, ok := strings.Cut(line, " - cid:")
		if !ok {
			continue
		}
		cid, op, ok := strings.Cut(client, " - ")
		if !ok {
			continue
		}
		if connect, ok := strings.CutPrefix(op, "<<- [CONNECT "); ok {
			var info struct {
				Name string `json:"name"`
			}
			if json.Unmarshal([]byte(strings.TrimSuffix(connect, "]")), &info) == nil && info.Name == name {
				mainCID, pending, replies = cid, 0, 0
			}
		}
		if mainCID == "" || cid != mainCID {
			continue
		}
		// After CONNECT, the trace inserts a quoted client label before the operation.
		_, op, _ = strings.Cut(op, " - ")
		switch op {
		case "<<- [PING]":
			pending++
		case "->> [PONG]":
			if pending > 0 {
				pending--
				replies++
			}
		}
	}
	// The trace cannot distinguish timer PINGs from the handshake PING or the
	// Flush PING in nats.go's doReconnect. Exclude both from the count.
	return max(0, replies-2)
}
