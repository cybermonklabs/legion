package main

import (
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
)

// startMonitored starts one server named name in this process, with its monitoring port, and
// returns its client URL and monitoring URL.
func startMonitored(t *testing.T, name string) (string, string) {
	t.Helper()
	server, err := natsserver.NewServer(&natsserver.Options{
		ServerName: name, Host: "127.0.0.1", Port: natsserver.RANDOM_PORT,
		HTTPHost: "127.0.0.1", HTTPPort: natsserver.RANDOM_PORT, NoLog: true, NoSigs: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	go server.Start()
	t.Cleanup(server.Shutdown)
	if !server.ReadyForConnections(30 * time.Second) {
		t.Fatalf("server %s is not ready", name)
	}
	return server.ClientURL(), "http://" + server.MonitorAddr().String()
}

// The program reads each -monitors server's /varz, connects to -servers, and refuses to measure when
// the server it connected to is none of those it read: -monitors that name another cluster would
// make it print a build that is not the one it measures.
func TestTheMeasuredServerMustBeAmongTheMonitoredOnes(t *testing.T) {
	measuredURL, measuredMonitor := startMonitored(t, "measured")
	_, otherMonitor := startMonitored(t, "other")
	nc, err := nats.Connect(measuredURL)
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	for _, row := range []struct {
		name     string
		monitors []string
		refused  bool
	}{
		{"-monitors names another cluster", []string{otherMonitor}, true},
		{"-monitors names the measured server", []string{otherMonitor, measuredMonitor}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			var builds []build
			for _, monitor := range row.monitors {
				b, err := readBuild(monitor)
				if err != nil {
					t.Fatal(err)
				}
				builds = append(builds, b)
			}
			err := measuredAmong(nc.ConnectedServerName(), builds)
			if row.refused != (err != nil) {
				t.Fatalf("measuredAmong(%q, %v) = %v; want refused %t", nc.ConnectedServerName(), builds, err, row.refused)
			}
			if row.refused && !strings.Contains(err.Error(), `"measured"`) {
				t.Fatalf("the refusal %q does not name the measured server", err)
			}
		})
	}
}

// A binary built without VCS stamping reports no git commit in /varz, and the printed line says why.
func TestABuildWithoutAGitCommitSaysWhy(t *testing.T) {
	line := build{Monitor: "http://m:8222", Name: "n", Version: "2.15.4"}.String()
	if !strings.Contains(line, "git commit none (a binary built without VCS stamping") {
		t.Fatalf("line = %q", line)
	}
}
