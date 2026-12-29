package main

import (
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

func listenerConnections(instance string) []string {
	return []string{
		"envoy-listener " + instance,
		"envoy-listener-legacy " + instance,
		"envoy-listener-roleclaims " + instance,
		"envoy-listener-cistate " + instance,
	}
}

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
	_, _, lines := freezeUntilTheConnectionsReportTheCut(t, server, listener, listenerConnections(instance))
	for _, line := range lines {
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

func freezeUntilTheConnectionsReportTheCut(t *testing.T, server *testnats.Server, listener *listenerProcess, names []string) (thaw func(), output func() string, disconnects []string) {
	t.Helper()
	logged := len(listener.Output.String())
	output = func() string { return listener.Output.String()[logged:] }
	thaw = server.Freeze(t)
	t.Cleanup(thaw)
	for _, name := range names {
		testwait.Until(t, "the listener's NATS connection "+name+" to log its disconnect during the silent cut", func() (string, bool) {
			logged := output()
			if line := disconnectLine(logged, name); line != "" {
				disconnects = append(disconnects, line)
				return "", true
			}
			select {
			case <-listener.Exited:
				t.Fatalf("the listener exited without reporting the disconnect of %s during the silent cut:\n%s", name, listener.Output.String())
			default:
			}
			return logged, false
		})
	}
	return thaw, output, disconnects
}
