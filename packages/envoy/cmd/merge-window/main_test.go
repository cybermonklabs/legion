package main

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

func TestWorkerReportsThePortItActuallyServes(t *testing.T) {
	binary := cmdtest.Build(t, "merge-window")
	cmd := exec.Command(binary)
	cmd.Env = []string{"MERGE_WINDOW_LISTEN=127.0.0.1:0", "MERGE_WINDOW_GIT_DIR=" + t.TempDir(), "MERGE_WINDOW_PARALLEL=1"}
	process := cmdtest.Start(t, "conflict worker", cmd)
	var address string
	testwait.Until(t, "the worker's listening address", func() (string, bool) {
		for line := range strings.SplitSeq(process.Output.String(), "\n") {
			var entry struct{ Message, Address string }
			if json.Unmarshal([]byte(line), &entry) == nil && entry.Message == "merge window: the worker serves" {
				address = entry.Address
				return line, true
			}
		}
		return process.Output.String(), false
	})
	_, port, err := net.SplitHostPort(address)
	if err != nil || port == "0" || port == "" {
		t.Fatalf("worker reported %q, want its bound nonzero port: %v", address, err)
	}
	response, err := http.Get("http://" + address + "/livez")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("worker /livez: %s", response.Status)
	}
	process.Terminate(t)
	process.WaitExit(t, "SIGTERM")
}

// A plain-http origin carries each request's fetch token in the clear, so the worker refuses one
// whose host is not loopback before it listens.
func TestWorkerRefusesAPlainHTTPOriginOffLoopback(t *testing.T) {
	t.Setenv("MERGE_WINDOW_LISTEN", "127.0.0.1:0")
	t.Setenv("MERGE_WINDOW_GIT_DIR", t.TempDir())
	for _, origin := range []string{"http://github.com", "http://10.0.0.7:8080"} {
		t.Setenv("MERGE_WINDOW_ORIGIN", origin)
		if err := run(); err == nil || !strings.Contains(err.Error(), "loopback") {
			t.Fatalf("origin %s: %v, want a refusal naming loopback", origin, err)
		}
	}
}
