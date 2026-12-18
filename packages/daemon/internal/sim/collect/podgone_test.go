package collect

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

func TestARefreshAcceptsTheUIDFencedPodEndObservations(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	const uid = "00000000-0000-4000-8000-000000000011"
	starts := strings.ReplaceAll(strings.Join(refreshPodLines, "\n")+"\n", refreshPod, uid)
	cfg := fixture.cfg
	cfg.Logs = append(slices.Clone(cfg.Logs), writeInput(t, t.TempDir(), "pods.jsonl", starts))
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	before := rawFiles(t, out)
	for _, name := range []string{
		"runtime-pod-replaced.json", "runtime-issue-pod-replaced.json", "supervise-pod-absent.json", "supervise-round-pod-replaced.json", "supervise-round-pod-replaced-earlier.json", "supervise-round-pod-gone.json", "supervise-round-pod-gone-earlier.json", "supervise-round-sandbox-pod-gone.json", "supervise-round-pod-lost-work.json", "supervise-round-pod-kept-volume.json", "supervise-round-pod-all-answered.json",
	} {
		cfg.Logs = append(cfg.Logs, filepath.Join("..", "raw", "testdata", "captured", "log", name))
	}
	cfg.Resume, cfg.RefreshLogs = true, true
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	pods := builtPods(t, out)
	if len(pods) != 1 || !pods[0].End.Equal(at(t, "2001-03-05T10:30:00Z")) {
		t.Errorf("refreshed pods = %+v; want the UID's lifetime to end at 10:30", pods)
	}
	after := rawFiles(t, out)
	if len(linesOf(after[raw.RawLogFile])) != len(linesOf(before[raw.RawLogFile]))+11 {
		t.Error("refresh did not retain all eleven pod-end observations")
	}
}
