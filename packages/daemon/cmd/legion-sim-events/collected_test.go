package main

//ci:builds packages/daemon ./cmd/legion-sim TestTheReaderReadsTheRawDirectoryAsCollected runs the collector, window builder and capacity-input writer against the shared fake GitHub

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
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

// collected is the raw directory the actual collector writes from the shared fake GitHub, once
// for the package's tests; a failed collection is not kept, so the next test collects again.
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

// collect runs the real collector, window builder and capacity-input writer against the shared
// fake GitHub, serving the writer fixture's controlled run and job pages and the shared captured
// hold job pages, and keeps the raw directory beside the built reader.
func collect(t *testing.T) string {
	f := fixtureOf(t, "recorded")
	bin, err := builtSimulator()
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string]string{
		"/repos/cybermonklabs/legion/actions/runs/81001":        "capacity/cybermonklabs__legion/traced-runs/81001.json",
		"/repos/cybermonklabs/legion/actions/runs/81002":        "capacity/cybermonklabs__legion/traced-runs/81002.json",
		"/repos/cybermonklabs/legion/actions/runs/81001/jobs":   "capacity/cybermonklabs__legion/traced-jobs/81001.jsonl",
		"/repos/cybermonklabs/legion/actions/runs/81002/jobs":   "capacity/cybermonklabs__legion/traced-jobs/81002.jsonl",
		"/repos/cybermonklabs/oh-my-pi/actions/runs":            "capacity/cybermonklabs__oh-my-pi/runs.jsonl",
		"/repos/cybermonklabs/oh-my-pi/actions/runs/91001/jobs": "capacity/cybermonklabs__oh-my-pi/jobs/91001.jsonl",
	}
	holdRoutes, holdManifest := holdCollection(t, f)
	github := githubtest.Server(t, githubtest.Spec{Token: "controlled-test-token", Handle: func(w http.ResponseWriter, r *http.Request) {
		if pages, ok := holdRoutes[r.URL.Path]; ok {
			page := 1
			if value := r.URL.Query().Get("page"); value != "" {
				page, _ = strconv.Atoi(value)
			}
			if page < 1 || page > len(pages) {
				githubtest.Unexpected(t, w, r)
				return
			}
			if page < len(pages) {
				w.Header().Set("Link", fmt.Sprintf("<http://%s%s?filter=all&per_page=100&page=%d>; rel=\"next\"", r.Host, r.URL.Path, page+1))
			}
			w.Write(pages[page-1])
			return
		}
		if p, ok := paths[r.URL.Path]; ok {
			b, err := os.ReadFile(f.path("raw/" + p))
			if err != nil {
				t.Error(err)
				w.WriteHeader(500)
				return
			}
			w.Write(b)
			return
		}
		githubtest.Unexpected(t, w, r)
	}})
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/events/log":
			io.WriteString(w, "[]")
		case "/api/v1/issues":
			io.WriteString(w, `{"issues":[],"limit":250,"offset":0,"total":0}`)
		default:
			t.Errorf("unexpected test Dispatch read %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(dispatch.Close)
	token := f.path("controlled-dispatch-token")
	if err := os.WriteFile(token, []byte("controlled-test-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The collector reads the controlled test value from the variable --github-token-env names, as
	// cmd/legion-sim's collector tests set theirs.
	t.Setenv("EVENTS_TEST_GITHUB_TOKEN", "controlled-test-token")
	invoke := func(args ...string) string {
		t.Helper()
		c := exec.Command(bin, args...)
		b, e := c.CombinedOutput()
		if e != nil {
			t.Fatalf("%v: %v\n%s", args, e, b)
		}
		return string(b)
	}
	fresh := f.path("collected-raw")
	invoke("collect", "--project", "ACME", "--from", "2026-12-06T10:00:00Z", "--to", "2026-12-06T11:00:00Z", "--tick-interval", "1m", "--collector", "fixture", "--dispatch-url", dispatch.URL, "--dispatch-token-file", token, "--dispatch-proxy-socket", "", "--github-api", github, "--github-token-env", "EVENTS_TEST_GITHUB_TOKEN", "--github-rate", "0", "--github-reserve", "0", "--log", f.path("raw/log.jsonl"), "--occupancy-repository", "cybermonklabs/oh-my-pi", "--trace-manifest", f.path("inputs/traces.json"), "--trace-manifest", holdManifest, "--part", "2026-12-06T10:00:00Z,legion-v20.42.5,4803fa099a4d9cf439f8814daa4d8f76bdf4ff65,legion-v20.42.5", "--out", fresh)
	window := f.path("collected-window.json.gz")
	invoke("build", "--raw", fresh, "--out", window)
	clone := f.path("empty-clone")
	runner := fixturegit.Isolated(t, t.TempDir())
	runner.Run(f.dir, fixturegit.InitBare(clone, "main")...)
	input := f.path("collected-capacity.json.gz")
	invoke("capacity", "inputs", "--raw", fresh, "--window", window, "--git-dir", "cybermonklabs/legion="+clone, "--out", input)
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
	if err := os.CopyFS(kept, os.DirFS(fresh)); err != nil {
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
		t.Fatalf("independent reader of actual fresh collection: exit %d\n%s", code, out)
	}
	t.Log("real collect -> build -> capacity inputs -> built independent reader: source 81101 10:02:15Z..10:03:15Z; oh-my-pi reach 10:00Z..11:00Z; five independently accounted requests; product accounting integration incomplete")
}
