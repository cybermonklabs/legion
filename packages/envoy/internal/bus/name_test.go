package bus_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestWithNameNamesEveryConnectionTheClientDials(t *testing.T) {
	t.Parallel()
	logs := captureBusLogs()
	srv, uri := testnats.Start(t)
	connections := serverConnections(t, srv)

	named, err := bus.Connect([]string{uri}, bus.WithName("dispatch-intake"), bus.WithLogger(logs.logger))
	if err != nil {
		t.Fatalf("connect a named client: %v", err)
	}
	t.Cleanup(named.Close)
	unnamed, err := bus.Connect([]string{uri}, bus.WithLogger(logs.logger))
	if err != nil {
		t.Fatalf("connect an unnamed client: %v", err)
	}
	t.Cleanup(unnamed.Close)

	listed := connections()
	first := listed["dispatch-intake"]
	if len(first) != 1 || len(listed["envoy"]) != 1 {
		t.Fatalf("the server lists %v, want one connection named dispatch-intake and one named envoy", listed)
	}

	named.Conn.Close()
	testwait.UntilPolling(t, 100*time.Millisecond, fmt.Sprintf("the server to list a new connection named dispatch-intake after the client replaced connection %d (the last read is what it listed)", first[0]), func() (map[string][]uint64, bool) {
		listed := connections()
		replaced := listed["dispatch-intake"]
		return listed, len(replaced) == 1 && replaced[0] != first[0]
	})

	for _, message := range []string{"envoy nats connection closed", "envoy nats recovery successful"} {
		testwait.UntilPolling(t, 100*time.Millisecond, fmt.Sprintf("a %q record with name dispatch-intake (the last read is every record)", message), func() (string, bool) {
			return logs.String(), loggedWithName(logs, message, "dispatch-intake")
		})
	}
}

func loggedWithName(logs *busLogs, msg, name string) bool {
	for _, line := range logs.lines() {
		var record struct{ Msg, Name string }
		if json.Unmarshal([]byte(line), &record) == nil && record.Msg == msg && record.Name == name {
			return true
		}
	}
	return false
}

func serverConnections(t *testing.T, srv *testnats.Server) func() map[string][]uint64 {
	t.Helper()
	return func() map[string][]uint64 {
		t.Helper()
		endpoint := srv.MonitorURL() + "/connz"
		response, err := http.Get(endpoint)
		if err != nil {
			t.Fatalf("read %s: %v", endpoint, err)
		}
		defer response.Body.Close()
		var connz struct {
			Connections []struct {
				CID  uint64 `json:"cid"`
				Name string `json:"name"`
			} `json:"connections"`
		}
		if err := json.NewDecoder(response.Body).Decode(&connz); err != nil {
			t.Fatalf("decode the connections: %v", err)
		}
		byName := map[string][]uint64{}
		for _, connection := range connz.Connections {
			byName[connection.Name] = append(byName[connection.Name], connection.CID)
		}
		for name := range byName {
			slices.Sort(byName[name])
		}
		return byName
	}
}
