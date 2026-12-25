//go:build natslive

package testnats

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCatchupMemberProcess(t *testing.T) {
	if !IsCatchupMemberProcess() {
		return
	}
	if err := ServeCatchupMemberProcess(); err != nil {
		t.Fatal(err)
	}
}

func TestEachMemberProcessReportsItsOwnCPUAndStoresUnderDevShm(t *testing.T) {
	cluster := StartCatchupCluster(t, CatchupClusterConfig{
		ResponseThreshold: time.Minute,
		StoreRoom:         8 << 20,
		MemberProcesses:   true,
	})
	seen := map[int]bool{os.Getpid(): true}
	members := cluster.MemberProcessInfo()
	if len(members) != 3 {
		t.Fatalf("member processes = %d, want 3", len(members))
	}
	for _, member := range members {
		if member.PID <= 0 || seen[member.PID] {
			t.Fatalf("member %s shares process %d with its parent or another member", member.Name, member.PID)
		}
		seen[member.PID] = true
		relative, err := filepath.Rel(memoryRoot, member.StoreDir)
		if err != nil || relative == ".." || strings.HasPrefix(relative, "../") {
			t.Fatalf("member %s store %s is outside %s: %v", member.Name, member.StoreDir, memoryRoot, err)
		}
		if err := memoryFilesystem(member.StoreDir); err != nil {
			t.Fatalf("member %s store: %v", member.Name, err)
		}
		request, err := http.NewRequestWithContext(Context(t), http.MethodGet, member.MetricsURL, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body, readErr := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if readErr != nil || response.StatusCode != http.StatusOK {
			t.Fatalf("member %s metrics: %s: %v", member.Name, response.Status, readErr)
		}
		found := false
		for _, line := range strings.Split(string(body), "\n") {
			if value, ok := strings.CutPrefix(line, "process_cpu_seconds_total "); ok {
				cpu, err := strconv.ParseFloat(value, 64)
				if err != nil || cpu < 0 {
					t.Fatalf("member %s CPU %q: %v", member.Name, value, err)
				}
				found = true
			}
		}
		if !found {
			t.Fatalf("member %s exports no process_cpu_seconds_total: %s", member.Name, body)
		}
	}
	free, err := memoryFree(memoryRoot)
	if err != nil {
		t.Fatal(err)
	}
	refused := &fatalRecorder{TB: t}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		StartCatchupCluster(refused, CatchupClusterConfig{
			ResponseThreshold: time.Minute,
			StoreRoom:         free + 1<<40,
			MemberProcesses:   true,
		})
	}()
	testwait.Receive(t, "the oversized process cluster to be refused", ended)
	if !strings.Contains(refused.message, memoryRoot) || !strings.Contains(refused.message, "bytes free") {
		t.Fatalf("oversized process cluster refusal = %q", refused.message)
	}
}
