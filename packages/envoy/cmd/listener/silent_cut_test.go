package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const silentCutBound = 5 * time.Second

func disconnectLine(output, name string) string {
	field := "name=" + name
	if strings.ContainsRune(name, ' ') {
		field = "name=" + strconv.Quote(name)
	}
	for line := range strings.SplitSeq(output, "\n") {
		if _, fields, ok := strings.Cut(line, " INFO envoy nats disconnected "); ok &&
			strings.Contains(" "+fields+" ", " "+field+" ") && strings.Contains(fields, " error=") {
			return line
		}
	}
	return ""
}

// If this test fails because it is brittle, delete it.
func TestTheListenersNATSClientReportsASilentCutWithinSeconds(t *testing.T) {
	t.Parallel()
	const instance = "silent-cut-pod"
	server, uri := testnats.Start(t)
	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), uri, "silent-cut", "TZ=UTC", "ENVOY_INSTANCE_ID="+instance)
	listener.waitHealthy(t)

	beforeCut := silentCutProbeDate(t, listener)
	_, _, line := freezeUntilTheClientReportsTheCut(t, server, listener, instance)
	stamp, _, _ := strings.Cut(line, " INFO ")
	disconnectedAt, err := time.Parse("2006/01/02 15:04:05", stamp)
	if err != nil {
		t.Fatalf("read the listener's disconnect timestamp: %v (%q)", err, line)
	}
	if elapsed := disconnectedAt.Sub(beforeCut); elapsed < 0 || elapsed >= silentCutBound {
		t.Fatalf("the listener's clock reports the NATS disconnect %s after its pre-cut probe, want [0, %s): %s",
			elapsed, silentCutBound, line)
	}
}

func silentCutProbeDate(t *testing.T, listener *listenerProcess) time.Time {
	t.Helper()
	req, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet,
		fmt.Sprintf("http://127.0.0.1:%d/livez", listener.port), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("read the listener's pre-cut /livez response: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("pre-cut /livez status = %d, want 204", resp.StatusCode)
	}
	date, err := http.ParseTime(resp.Header.Get("Date"))
	if err != nil {
		t.Fatalf("read the listener's pre-cut /livez Date: %v", err)
	}
	return date
}

func freezeUntilTheClientReportsTheCut(t *testing.T, server *testnats.Server, listener *listenerProcess, instance string) (thaw func(), output func() string, disconnect string) {
	t.Helper()
	logged := len(listener.Output.String())
	output = func() string { return listener.Output.String()[logged:] }
	thaw = server.Freeze(t)
	t.Cleanup(thaw)
	name := "envoy-listener " + instance
	fact := "the listener's main NATS client (" + name + ") to log its disconnect during the silent cut"
	testwait.Until(t, fact, func() (string, bool) {
		logged := output()
		disconnect = disconnectLine(logged, name)
		if disconnect != "" {
			return "", true
		}
		select {
		case <-listener.Exited:
			t.Fatalf("the listener exited without reporting its main NATS client's disconnect during the silent cut:\n%s",
				listener.Output.String())
		default:
		}
		return logged, false
	})
	return thaw, output, disconnect
}

const cutRewatchTimerReplies = 3

func TestASilentCutRewatchesTheCachesWithNoErrorLine(t *testing.T) {
	t.Parallel()
	const instance = "cut-rewatch-pod"
	const mainClient = "envoy-listener " + instance
	server, uri := testnats.StartConfig(t, "", []string{"-DV", "-js"}, true)
	listener := startListenerProcess(t, silentCutListenerBinary(t), uri, "cut-rewatch", append([]string{"ENVOY_INSTANCE_ID=" + instance}, githubWebhookEnv...)...)
	listener.waitHealthy(t)

	if line := disconnectLine(listener.Output.String(), mainClient); line != "" {
		t.Fatalf("the listener's main NATS client reported a disconnect before the freeze: %s", line)
	}

	thaw, output, _ := freezeUntilTheClientReportsTheCut(t, server, listener, instance)
	beforeThaw := len(output())
	beforeThawTrace := len(server.Log())
	thaw()

	testwait.Until(t, "the listener to read its CI cache again after the thaw", func() (string, bool) {
		logged := output()[beforeThaw:]
		return logged, strings.Contains(logged, `"msg":"cistore cache warm-up"`)
	})
	listener.waitHealthy(t)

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
