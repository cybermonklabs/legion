package testnats

import (
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestMain(m *testing.M) { os.Exit(Main(m)) }

// fatalRecorder is t with Fatalf recorded and the goroutine ended, as t.Fatalf does.
type fatalRecorder struct {
	testing.TB
	message string
}

func (f *fatalRecorder) Fatalf(format string, args ...any) {
	f.message = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

// StartContainer's readiness wait for a server with nkey users refuses a server that admits a
// client with no credential: such a server enforces no nkey users, and every refusal a test
// expects of it would pass for the wrong reason. The shared server, which asks for no credential,
// stands in for one.
func TestTheNkeyReadinessWaitRefusesAServerThatAdmitsAnyone(t *testing.T) {
	url := URL(t)
	wait := &fatalRecorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		answering(wait, url)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the readiness wait is still waiting on a server that admits anyone")
	}
	if want := "admitted a client with no credential"; !strings.Contains(wait.message, want) {
		t.Errorf("the readiness wait ended with %q, want it to say %q", wait.message, want)
	}
}

// The external pool's servers are the lists a JetStream service gives, in order and with a
// monitoring URL's trailing slash dropped, or, with neither list set, the one server a host names;
// with no variable set, half a pair, lists of different lengths or an empty entry, it is an error
// naming the variables. Not parallel: it sets the variables URL reads, which no other test may
// read meanwhile.
func TestExternalServersReadsTheListsOrTheOneServer(t *testing.T) {
	cases := []struct {
		name                         string
		urls, monitors, url, monitor string
		want                         []endpoint
		refusal                      string
	}{
		{name: "lists", urls: "nats://127.0.0.1:1,nats://127.0.0.1:2", monitors: "http://127.0.0.1:3/,http://127.0.0.1:4", url: "nats://127.0.0.1:9", monitor: "http://127.0.0.1:9",
			want: []endpoint{{"nats://127.0.0.1:1", "http://127.0.0.1:3"}, {"nats://127.0.0.1:2", "http://127.0.0.1:4"}}},
		{name: "one server", url: "nats://127.0.0.1:5", monitor: "http://127.0.0.1:6/",
			want: []endpoint{{"nats://127.0.0.1:5", "http://127.0.0.1:6"}}},
		{name: "none", refusal: "name the nats_jetstream service"},
		{name: "half a pair", url: "nats://127.0.0.1:5", refusal: "LEGION_TEST_NATS_URL and LEGION_TEST_NATS_MONITOR_URL must name the same NATS servers"},
		{name: "half the lists", urls: "nats://127.0.0.1:1", refusal: "LEGION_TEST_NATS_URLS and LEGION_TEST_NATS_MONITOR_URLS must name the same NATS servers"},
		{name: "lengths", urls: "nats://127.0.0.1:1,nats://127.0.0.1:2", monitors: "http://127.0.0.1:3", refusal: "must name the same NATS servers"},
		{name: "empty entry", urls: "nats://127.0.0.1:1,", monitors: "http://127.0.0.1:3,http://127.0.0.1:4", refusal: "must name the same NATS servers"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv(externalURLsEnv, c.urls)
			t.Setenv(externalMonitorsEnv, c.monitors)
			t.Setenv(externalURLEnv, c.url)
			t.Setenv(externalMonitorEnv, c.monitor)
			got, err := externalServers()
			if c.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), c.refusal) {
					t.Fatalf("externalServers() = %v, %v; want an error saying %q", got, err, c.refusal)
				}
				return
			}
			if err != nil || !slices.Equal(got, c.want) {
				t.Fatalf("externalServers() = %v, %v; want %v", got, err, c.want)
			}
		})
	}
}
