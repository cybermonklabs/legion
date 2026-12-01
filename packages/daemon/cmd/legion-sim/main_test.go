package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/cobra"

	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// legionSimBuildDir is where legionSimBuild puts the binary: a directory TestMain makes and
// removes.
var legionSimBuildDir string

// legionSimBuild builds this package's `legion-sim` once for the whole test binary and answers
// its path: the binary a caller runs, with no test code linked in, as cmd/legion's legionBuild
// builds `legion`. Every test that runs it only runs it, so one build serves them all.
var legionSimBuild = sync.OnceValues(func() (string, error) {
	binary := filepath.Join(legionSimBuildDir, "legion-sim")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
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
// directory, writes the gzip-compressed format-1 window file, and prints its sha256 and byte size.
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
