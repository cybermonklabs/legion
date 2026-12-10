package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// legionSimBuildDir is where legionSimBuild puts the binary: a directory TestMain makes and
// removes.
var legionSimBuildDir string

// legionSimBuild builds this package's `legion-sim` once for the whole test binary and answers
// its path: the binary a caller runs, with no test code linked in, as cmd/legion's legionBuild
// builds `legion`. Every test that runs it only runs it, so one build serves them all. It builds
// in the checkout's directory of this package (testcheckout), since under Bazel the runfiles
// tree holds links, which go:embed refuses.
var legionSimBuild = sync.OnceValues(func() (string, error) {
	binary := filepath.Join(legionSimBuildDir, "legion-sim")
	dir, err := testcheckout.Find()
	if err != nil {
		return "", err
	}
	build := exec.Command("go", "build", "-o", binary, ".")
	build.Dir = dir
	if out, err := build.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build: %v\n%s", err, out)
	}
	return binary, nil
})

// buildLegionSim is legionSimBuild's binary, or the test's failure when it could not be built.
func buildLegionSim(t *testing.T) string {
	t.Helper()
	binary, err := legionSimBuild()
	if err != nil {
		t.Fatal(err)
	}
	return binary
}

func TestMain(m *testing.M) {
	os.Exit(runInABuildDirectory(m))
}

// runInABuildDirectory runs the package's tests with a directory for the one `legion-sim` they
// build (legionSimBuild), and removes it afterwards; a directory left behind turns a pass into 1.
func runInABuildDirectory(m *testing.M) int {
	dir, err := os.MkdirTemp("", "legion-sim-test-build")
	if err != nil {
		fmt.Fprintln(os.Stderr, "TestMain:", err)
		return 1
	}
	legionSimBuildDir = dir
	code := m.Run()
	if err := os.RemoveAll(dir); err != nil {
		fmt.Fprintln(os.Stderr, "TestMain:", err)
		if code == 0 {
			code = 1
		}
	}
	return code
}

// The built `legion-sim` keeps the rules every command line on cobra keeps (clitest's package
// documentation): help on every command, a usage error that exits 2 and reaches no server, flags
// read after a positional, and completion scripts each shell reads. legion-sim reaches no
// server, so the case points the proxies Go's HTTP client takes from the environment at the
// recorder, and a request a run made to any host would be counted. The commands are newRoot's
// own, cobra's help and completion left to clitest, so each command the tree gains is held here
// with no change to this test.
func TestLegionSimKeepsTheCommandLineRules(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	recorder := clitest.NewRecorder(t)
	visible, hidden := commandsOf(newRoot(io.Discard, io.Discard, sim.Rules))
	clitest.Conformance(t, binary, clitest.Case{
		Commands: visible,
		Hidden:   hidden,
		Env:      []string{"HTTP_PROXY=" + recorder.URL(), "HTTPS_PROXY=" + recorder.URL()},
		Server:   recorder,
	})
}

// commandsOf is every command of root by its words, split by Hidden, but cobra's own help and
// completion.
func commandsOf(root *cobra.Command) (visible, hidden [][]string) {
	var walk func(cmd *cobra.Command, words []string)
	walk = func(cmd *cobra.Command, words []string) {
		for _, child := range cmd.Commands() {
			if len(words) == 0 && (child.Name() == "help" || child.Name() == "completion") {
				continue
			}
			path := append(slices.Clone(words), child.Name())
			if child.Hidden {
				hidden = append(hidden, path)
			} else {
				visible = append(visible, path)
			}
			walk(child, path)
		}
	}
	walk(root, nil)
	return visible, hidden
}

// `legion-sim rules` lists each kind, each rule a run can pick under its kind, and each parameter
// a rule takes under the rule. The built binary is read against sim.Rules, the registry it lists,
// so each rule a file of the simulator registers is held here with no change to this test. The
// command is also run in this process on a registry of the test's own that holds a rule of each
// kind, whatever sim.Rules holds.
func TestLegionSimListsEveryRuleByKindAndName(t *testing.T) {
	t.Parallel()
	t.Run("the binary's rules", func(t *testing.T) {
		t.Parallel()
		run := exec.Command(buildLegionSim(t), "rules")
		run.Dir, run.Env = t.TempDir(), []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
		var stdout, stderr bytes.Buffer
		run.Stdout, run.Stderr = &stdout, &stderr
		if err := run.Run(); err != nil || stderr.Len() > 0 {
			t.Fatalf("legion-sim rules: %v, stderr %q; want exit 0 and nothing on stderr", err, stderr.String())
		}
		requireEveryRuleListed(t, sim.Rules, stdout.String())
	})
	t.Run("a rule of each kind", func(t *testing.T) {
		t.Parallel()
		registry := sim.NewRegistry()
		for _, rule := range []struct {
			kind sim.Kind
			rule sim.Rule[struct{}]
		}{
			{sim.Admission, sim.Rule[struct{}]{Name: "cap-test", Doc: "starts issues up to a cap", Params: []sim.Param{
				{Name: "cap", Doc: "the most slots"}, {Name: "p0bound", Doc: "the most P0 slots past the cap"},
			}}},
			{sim.Admission, sim.Rule[struct{}]{Name: "all-test", Doc: "starts every issue"}},
			{sim.Merge, sim.Rule[struct{}]{Name: "newest-first-test", Doc: "merges the newest entry first", Params: []sim.Param{
				{Name: "merge", Doc: "the most entries a group merges"},
			}}},
			{sim.Priority, sim.Rule[struct{}]{Name: "reverse-rank-test", Doc: "orders the line by rank, last first"}},
		} {
			rule.rule.New = func(sim.Params) (struct{}, error) { return struct{}{}, nil }
			if err := sim.Register(registry, rule.kind, rule.rule); err != nil {
				t.Fatal(err)
			}
		}
		var stdout, stderr bytes.Buffer
		if code := run([]string{"rules"}, &stdout, &stderr, registry); code != 0 || stderr.Len() > 0 {
			t.Fatalf("legion-sim rules = %d, stderr %q; want 0 and nothing on stderr", code, stderr.String())
		}
		requireEveryRuleListed(t, registry, stdout.String())
	})
}

// requireEveryRuleListed fails t for each kind that out, what `legion-sim rules` printed, does
// not list, each rule of registry it does not list under the rule's kind, and each parameter of a
// rule it does not list under that rule.
func requireEveryRuleListed(t *testing.T, registry *sim.Registry, out string) {
	t.Helper()
	listed := listedRules(out)
	for _, kind := range sim.Kinds {
		rules, ok := listed[kind]
		if !ok {
			t.Errorf("legion-sim rules lists no kind %s:\n%s", kind, out)
			continue
		}
		for _, rule := range registry.Describe(kind) {
			params, ok := rules[rule.Name]
			if !ok {
				t.Errorf("legion-sim rules does not list the %s rule %s under %s:\n%s", kind, rule.Name, kind, out)
				continue
			}
			for _, param := range rule.Params {
				if !slices.Contains(params, param.Name) {
					t.Errorf("legion-sim rules does not list the parameter %s under the %s rule %s:\n%s", param.Name, kind, rule.Name, out)
				}
			}
		}
	}
}

// listedRules reads what `legion-sim rules` printed: a kind on a line of its own, each rule under
// it indented by two spaces and named before its ": ", and each parameter of the rule indented
// by four as `+<name>=<value>`. It answers each kind's rules, each with its parameters.
func listedRules(out string) map[sim.Kind]map[string][]string {
	listed := map[sim.Kind]map[string][]string{}
	var kind sim.Kind
	var rule string
	for line := range strings.Lines(out) {
		line = strings.TrimSuffix(line, "\n")
		switch {
		case strings.HasPrefix(line, "    +"):
			if name, _, ok := strings.Cut(strings.TrimPrefix(line, "    +"), "="); ok && listed[kind] != nil && rule != "" {
				listed[kind][rule] = append(listed[kind][rule], name)
			}
		case strings.HasPrefix(line, "  "):
			rule, _, _ = strings.Cut(strings.TrimPrefix(line, "  "), ": ")
			if listed[kind] != nil {
				listed[kind][rule] = nil
			}
		case line != "":
			kind, rule = sim.Kind(line), ""
			listed[kind] = map[string][]string{}
		}
	}
	return listed
}

// `legion-sim build --raw <dir> [--removal-reasons <file>] --out <file>` reads a raw window
// directory, writes the gzip-compressed window file of the format window.Format names, and prints
// its sha256 and byte size.
func TestLegionSimBuildWritesAWindowAndPrintsSha256AndSize(t *testing.T) {
	t.Parallel()
	rawDir := filepath.Join("..", "..", "internal", "sim", "raw", "testdata", "raw", "r2-complete")
	outFile := filepath.Join(t.TempDir(), "window.json.gz")

	cmd := exec.Command(buildLegionSim(t), "build", "--raw", rawDir, "--out", outFile)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil || stderr.Len() > 0 {
		t.Fatalf("legion-sim build: %v, stderr %q; want exit 0 and empty stderr", err, stderr.String())
	}

	gotSum, gotSize, err := window.SHA256(outFile)
	if err != nil {
		t.Fatalf("window.SHA256: %v", err)
	}
	out := stdout.String()
	if !strings.Contains(out, gotSum) || !strings.Contains(out, fmt.Sprintf("%d", gotSize)) {
		t.Fatalf("legion-sim build printed %q; want sha256 %s and size %d", out, gotSum, gotSize)
	}
	w, _, err := window.Read(outFile, gotSum)
	if err != nil {
		t.Fatalf("window.Read: %v", err)
	}
	if w.Project != "ACME" || w.Format != window.Format {
		t.Fatalf("built window has project=%q format=%d", w.Project, w.Format)
	}
}

func TestLegionSimBuildRequiresAndChecksItsReleaseRecordDigest(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	record := filepath.Join(dir, "releases.json")
	content := []byte(`{"format":1,"project":"ACME","applies":[],"boots":[],"gaps":[],"spans":[]}`)
	if err := os.WriteFile(record, content, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(content))
	rawDir := filepath.Join("..", "..", "internal", "sim", "raw", "testdata", "raw", "r2-complete")
	for _, row := range []struct {
		name  string
		flags []string
		want  string
	}{
		{"missing digest", []string{"--release-record", record}, "required together"},
		{"missing file", []string{"--release-record-sha256", digest}, "required together"},
		{"mismatch", []string{"--release-record", record, "--release-record-sha256", strings.Repeat("0", 64)}, "SHA-256 mismatch"},
		{"recorded digest", []string{"--release-record", record, "--release-record-sha256", digest}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "window.json.gz")
			var stdout bytes.Buffer
			cmd := newBuildCommand(&stdout)
			cmd.SetArgs(append([]string{"--raw", rawDir, "--out", out}, row.flags...))
			err := cmd.Execute()
			if row.want != "" {
				if err == nil || !strings.Contains(err.Error(), row.want) {
					t.Fatalf("build error = %v; want %q", err, row.want)
				}
				if _, statErr := os.Stat(out); !os.IsNotExist(statErr) {
					t.Fatalf("refused record wrote a window: %v", statErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			w, _, err := window.Read(out, "")
			if err != nil || w.RawFiles["release-record"] != digest {
				t.Fatalf("release record digest = %q, read error = %v; want %s", w.RawFiles["release-record"], err, digest)
			}
		})
	}
}

// `legion-sim run --window <file> --admission <rule> --merge <rule> --priority <rule> --seed <n>`
// runs one window under one rule of each kind picked by name and prints what became of each of
// its issues; with --json it writes the run's result as a value that reads back as one. The
// window of testdata holds two issues that reach the line at the same moment and plan for two
// hours each, so a cap of one makes the second wait for the first's slot and a cap of two does
// not: the rule the caller names decides what the command prints. Its record closes each issue
// as its planning ends, since a run gives an issue's slot back and counts it done only at an
// exit its record shows (the change of e9c740e4): the record of window.json shows none, so its
// first issue would hold its slot to the window's end.
func TestLegionSimRunRunsAWindowUnderTheRulesItIsGiven(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	for _, row := range []struct {
		name      string
		admission string
		want      map[string]string
	}{
		{
			name: "a cap of one", admission: "main+cap=1",
			want: map[string]string{"ACME-1": "2001-03-05T10:00:00Z", "ACME-2": "2001-03-05T12:00:00Z"},
		},
		{
			name: "a cap of two", admission: "main+cap=2",
			want: map[string]string{"ACME-1": "2001-03-05T10:00:00Z", "ACME-2": "2001-03-05T10:00:00Z"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			args := []string{
				"run", "--window", filepath.Join("testdata", "closed-window.json"),
				"--admission", row.admission, "--merge", "recorded", "--priority", "rank", "--seed", "1",
			}
			text := runLegionSim(t, binary, args...)
			for key, start := range row.want {
				if line := key + ": started " + start; !strings.Contains(text, line) {
					t.Errorf("legion-sim run printed\n%s\nwant a line %q", text, line)
				}
			}
			if !strings.Contains(text, "admission: "+row.admission) || !strings.Contains(text, "seed: 1") {
				t.Errorf("legion-sim run printed\n%s\nwant the rule %s and the seed it was given", text, row.admission)
			}

			var result sim.Result
			if err := json.Unmarshal([]byte(runLegionSim(t, binary, append(args, "--json")...)), &result); err != nil {
				t.Fatalf("legion-sim run --json: %v", err)
			}
			for key, start := range row.want {
				if got := result.Issues[key].FirstStart.UTC().Format(time.RFC3339); got != start {
					t.Errorf("%s started at %s in the run's JSON; want %s", key, got, start)
				}
			}
			if result.Rules[sim.Admission] != row.admission || result.Seed != 1 {
				t.Errorf("the run's JSON names the rules %v and the seed %d; want %s and 1", result.Rules, result.Seed, row.admission)
			}
		})
	}
}

// runLegionSim runs the built command with args and answers what it wrote, failing t for a run
// that does not exit 0 or that writes anything on stderr.
func runLegionSim(t *testing.T, binary string, args ...string) string {
	t.Helper()
	cmd := exec.Command(binary, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil || stderr.Len() > 0 {
		t.Fatalf("legion-sim %s: %v, stderr %q; want exit 0 and empty stderr", strings.Join(args, " "), err, stderr.String())
	}
	return stdout.String()
}
