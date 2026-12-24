package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

func TestWorkerReportsThePortItActuallyServes(t *testing.T) {
	binary := cmdtest.Build(t, "merge-window")
	cmd := exec.Command(binary)
	cmd.Env = []string{"MERGE_WINDOW_LISTEN=127.0.0.1:0", "MERGE_WINDOW_GIT_DIR=" + t.TempDir(), "MERGE_WINDOW_PARALLEL=1", "MERGE_WINDOW_GIT_DISK_GUARD=true"}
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

func TestWorkerRejectsInvalidGitDiskGuard(t *testing.T) {
	binary := cmdtest.Build(t, "merge-window")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary)
	cmd.Env = []string{"MERGE_WINDOW_LISTEN=127.0.0.1:0", "MERGE_WINDOW_GIT_DISK_GUARD=sometimes"}
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "MERGE_WINDOW_GIT_DISK_GUARD must be true or false") {
		t.Fatalf("invalid disk guard returned %v, output: %s", err, out)
	}
}
