package main

//ci:builds packages/daemon ./cmd/legion-sim TestTheReaderReadsTheRawDirectoryAsCollected runs the committed raw directory through build and capacity inputs before the independent reader

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
)

var builtSimulator = sync.OnceValues(func() (string, error) {
	p := filepath.Join(buildDirectory, "legion-sim-fixture")
	c := exec.Command("go", "build", "-p=1", "-ldflags", "-X main.linkedSimulatorCommit=fixture", "-o", p, "../legion-sim")
	b, e := c.CombinedOutput()
	if e != nil {
		return "", fmt.Errorf("build labelled fixture simulator: %w\n%s", e, b)
	}
	return p, nil
})

// collected is a scratch copy of the committed pre-deletion collector output, checked once with
// the real window builder and capacity-input writer and kept for the package's reader tests.
var collected struct {
	sync.Mutex
	raw string
}

func collectedRaw(t *testing.T) string {
	t.Helper()
	collected.Lock()
	defer collected.Unlock()
	if collected.raw == "" {
		collected.raw = collect(t)
	}
	return collected.raw
}

// collect copies the committed collector output into scratch, runs the real window builder and
// capacity-input writer on it, and keeps the raw directory beside the built reader. It runs no
// collection command and starts no HTTP server.
func collect(t *testing.T) string {
	f := fixtureOf(t, "recorded")
	bin, err := builtSimulator()
	if err != nil {
		t.Fatal(err)
	}
	invoke := func(args ...string) {
		t.Helper()
		c := exec.Command(bin, args...)
		b, e := c.CombinedOutput()
		if e != nil {
			t.Fatalf("%v: %v\n%s", args, e, b)
		}
	}
	scratch := f.path("collected-raw")
	if err := os.CopyFS(scratch, os.DirFS("testdata/writer/raw-collected")); err != nil {
		t.Fatal(err)
	}
	window := f.path("collected-window.json.gz")
	invoke("build", "--raw", scratch, "--out", window)
	clone := f.path("empty-clone")
	runner := fixturegit.Isolated(t, t.TempDir())
	runner.Run(f.dir, fixturegit.InitBare(clone, "main")...)
	input := f.path("collected-capacity.json.gz")
	invoke("capacity", "inputs", "--raw", scratch, "--window", window, "--git-dir", "cybermonklabs/legion="+clone, "--out", input)
	file, err := os.Open(input)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	z, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	var generated struct {
		Repositories map[string]struct {
			Jobs map[string][]struct {
				ID        int64  `json:"id"`
				Started   string `json:"started_at"`
				Completed string `json:"completed_at"`
			} `json:"jobs"`
			Traced map[string][]struct {
				ID        int64  `json:"id"`
				Started   string `json:"started_at"`
				Completed string `json:"completed_at"`
			} `json:"traced_jobs"`
		} `json:"repositories"`
	}
	if err := json.NewDecoder(z).Decode(&generated); err != nil {
		t.Fatal(err)
	}
	jobs := generated.Repositories["cybermonklabs/legion"].Traced["81001"]
	if len(jobs) != 2 || jobs[0].ID != 81101 || jobs[0].Started != "2026-12-06T10:02:15Z" || jobs[0].Completed != "2026-12-06T10:03:15Z" {
		t.Fatalf("collector/capacity source timing %v", jobs)
	}
	kept := filepath.Join(buildDirectory, "collected-raw")
	if err := os.CopyFS(kept, os.DirFS(scratch)); err != nil {
		t.Fatal(err)
	}
	return kept
}

func collectAndValidate(t *testing.T) {
	raw := collectedRaw(t)
	f := fixtureOf(t, "recorded")
	f.flags["--raw-dir"] = raw
	out, code := f.run()
	if code != 3 || !strings.Contains(out, `"raw_requests": 5`) {
		t.Fatalf("independent reader of committed raw directory through build and capacity inputs: exit %d\n%s", code, out)
	}
	t.Log("committed raw directory -> build -> capacity inputs -> built independent reader: source 81101 10:02:15Z..10:03:15Z; oh-my-pi reach 10:00Z..11:00Z; five independently accounted requests; product accounting integration incomplete")
}
