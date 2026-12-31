package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/listenerwire"
)

const startRuns = 20

// TestStartToFirstRequest measures parent R19 (4) for envoy session list: the time from exec to
// the fake listener's receipt of the first request, for envoy as the release builds it and for
// today's envoy ps (the script that ENVOY_R19_TODAY names, with its http-url beside it). Both read
// one envoy.json that names the listener and a literal token, and both print JSON, since the
// script's table needs column, which a build Job does not have. Each runs 20 times, interleaved
// and in alternating order, on this host, and the test logs both medians. It measures and holds
// no bound; without ENVOY_R19_TODAY it skips.
func TestStartToFirstRequest(t *testing.T) {
	today := os.Getenv("ENVOY_R19_TODAY")
	if today == "" {
		t.Skip("ENVOY_R19_TODAY names no script of today's envoy to measure against")
	}
	arrivals := make(chan time.Time, 1)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		select {
		case arrivals <- time.Now():
		default:
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(listenerwire.SessionsTotalHeader, "1")
		fmt.Fprint(w, `[{"session_id":"00000000-0000-4000-8000-000000000001","state":"live","machine_id":"host-a","host":"host-a","dir":"/work","port":9021,"title":"a session","capabilities":[],"topics":[],"roles":[],"updated_at":1767139200000,"last_seen":1767139200000,"delivery":"push"}]`)
	}))
	defer listener.Close()
	dir := t.TempDir()
	config := filepath.Join(dir, "envoy.json")
	if err := os.WriteFile(config, []byte(`{"envoy":{"enabled":true,"url":"`+listener.URL+`","token":"start-measure-token"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "TMPDIR=" + dir, "ENVOY_CONFIG_FILE=" + config}
	commands := []struct {
		name string
		argv []string
	}{
		{"envoy session list", []string{buildWithoutCgo(t, cmdtest.Command{Name: "envoy"}), "session", "list", "--json"}},
		{"today's envoy ps", []string{today, "ps", "--json"}},
	}
	took := make([][]time.Duration, len(commands))
	for run := range startRuns {
		for step := range commands {
			i := (step + run) % len(commands)
			took[i] = append(took[i], startToFirstRequest(t, commands[i].argv, env, arrivals))
		}
	}
	host, _ := os.Hostname()
	t.Logf("host %s, %s/%s, %d CPUs, listener %s", host, runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), listener.URL)
	for i, c := range commands {
		t.Logf("%s (%q): median %v of %d runs; runs in order %v", c.name, c.argv[1:], median(took[i]), len(took[i]), took[i])
	}
}

func startToFirstRequest(t *testing.T, argv, env []string, arrivals chan time.Time) time.Duration {
	t.Helper()
	select {
	case <-arrivals:
	default:
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = env
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	start := time.Now()
	if err := cmd.Run(); err != nil {
		t.Fatalf("%q: %v: %s", argv, err, out.String())
	}
	select {
	case at := <-arrivals:
		return at.Sub(start)
	default:
		t.Fatalf("%q sent the listener no request: %s", argv, out.String())
		return 0
	}
}

func median(durations []time.Duration) time.Duration {
	sorted := slices.Clone(durations)
	slices.Sort(sorted)
	n := len(sorted)
	if n%2 == 1 {
		return sorted[n/2]
	}
	return (sorted[n/2-1] + sorted[n/2]) / 2
}
