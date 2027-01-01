package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go/jetstream"
)

var cutRewatchCaches = []string{
	"interest registry cache warm-up",
	"role claims cache warm-up",
	"session registry cache warm-up",
}

const cutRewatchTimerReplies = 3

func TestASilentCutRewatchesTheCachesWithNoErrorLine(t *testing.T) {
	t.Parallel()
	const instance = "cut-rewatch-pod"
	mainClient := listenerConnectionName(instance, noSettings)
	server, uri := testnats.StartConfig(t, "", []string{"-DV", "-js"}, true)
	listener := startListenerProcess(t, silentCutListenerBinary(t), uri, "cut-rewatch", "ENVOY_INSTANCE_ID="+instance)
	listener.waitHealthy(t)

	if line := disconnectLine(listener.Output.String(), mainClient); line != "" {
		t.Fatalf("the listener's main NATS client reported a disconnect before the freeze: %s", line)
	}

	thaw, output, _ := freezeUntilTheClientReportsTheCut(t, server, listener, instance)
	beforeThaw := len(output())
	beforeThawTrace := len(server.Log())
	thaw()

	for _, warmUp := range cutRewatchCaches {
		testwait.Until(t, fmt.Sprintf("the listener to log %q after the thaw", warmUp), func() (string, bool) {
			logged := output()[beforeThaw:]
			return logged, strings.Contains(logged, `"msg":"`+warmUp+`"`)
		})
	}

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
		if disconnectLine(output()[beforeThaw:], mainClient) != "" {
			return 0, true
		}
		replies := cutRewatchAnsweredTimerPings(server.Log()[beforeThawTrace:], mainClient)
		return replies, replies >= cutRewatchTimerReplies
	})
	if line := disconnectLine(output()[beforeThaw:], mainClient); line != "" {
		t.Fatalf("the listener's main NATS client reported a disconnect while the hub was answering: %s", line)
	}

	for line := range strings.SplitSeq(output(), "\n") {
		if errorLine.MatchString(line) {
			t.Fatalf("a silent cut and its rewatch logged an error: %s", line)
		}
	}
}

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
	return max(0, replies-2)
}
