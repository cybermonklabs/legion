package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/selection"
)

func leanFixture(t *testing.T) (Runner, selection.Model, *bytes.Buffer) {
	t.Helper()
	root := t.TempDir()
	var stdout bytes.Buffer
	r := Runner{Root: root, Stdout: &stdout, Stderr: io.Discard, InstallLean: func(context.Context, checker.Env, string) error { return nil }, Packages: func(context.Context, manifest.GoTest) (map[string][]string, error) { return nil, nil }}
	for name, contents := range map[string]string{"lean/lean-toolchain": "leanprover/lean4:test\n", "lean/README.md": "", "lean/Proofs.lean": "theorem T1 : True := by\n  trivial\ntheorem T2 : True := by trivial\n", "scripts/axioms.sh": ""} {
		file(t, root, name, contents)
	}
	m := selection.Model{Model: manifest.Model{ID: "airlock", Kind: "lean", Dir: "lean", Lean: manifest.Lean{Exe: "airlock-model", Proofs: "Proofs.lean", AxiomsScript: "scripts/axioms.sh", ExeEnv: "MODEL_EXE"},
		Properties: []manifest.Property{{Name: "T1", Theorem: "Airlock.T1"}, {Name: "T2", Theorem: "Airlock.T2"}},
		Depths:     map[string]manifest.Depth{"ci": {}},
	}}
	r.Capture = func(_ context.Context, c checker.Command) checker.Output { return lakeOutput(t, c) }
	return r, m, &stdout
}

func lakeOutput(t *testing.T, c checker.Command) checker.Output {
	t.Helper()
	if slices.Equal(c.Args, []string{"lake", "build"}) {
		file(t, c.Dir, ".lake/build/bin/airlock-model", "")
		return checker.Output{Text: "warning: Airlock/Proofs.lean: declaration uses 'sorry'\nBuild completed successfully.\n", Elapsed: new(1400 * time.Millisecond)}
	}
	if c.Args[0] != "bash" || !c.SplitStderr || !manifest.RegularFile(c.Args[1]) {
		t.Fatalf("unexpected axioms command: %+v", c)
	}
	return checker.Output{Text: "'Airlock.T1' depends on axioms: [sorryAx]\n", Code: 1}
}

func run(t *testing.T, r Runner, models []selection.Model, o Options, want int) {
	t.Helper()
	if got, err := r.Run(t.Context(), models, o); err != nil || got != want {
		t.Fatalf("status=%d want %d, err=%v", got, want, err)
	}
}

func contents(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type event struct {
	Package, Action, Test, Output string
	Elapsed                       *float64
}

func reportEvents(t *testing.T, path string) []event {
	t.Helper()
	var events []event
	for line := range strings.SplitSeq(strings.TrimSuffix(contents(t, path), "\n"), "\n") {
		var e event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		events = append(events, e)
	}
	return events
}

func TestBuildWithSorryDoesNotPassTheorem(t *testing.T) {
	r, m, stdout := leanFixture(t)
	m.Properties = m.Properties[:1]
	m.Stages = []string{"build"}
	o := Options{Depth: "ci", Report: filepath.Join(r.Root, "report.jsonl"), Summary: filepath.Join(r.Root, "summary.md")}
	var calls []string
	capture := r.Capture
	r.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		calls = append(calls, c.Args[0])
		return capture(ctx, c)
	}
	run(t, r, []selection.Model{m}, o, 0)
	if !slices.Equal(calls, []string{"lake"}) || !strings.Contains(stdout.String(), "PASS airlock T1 build") || !strings.Contains(contents(t, o.Summary), "`airlock` / `T1`: not decided by this run.") {
		t.Fatalf("%v %s", calls, stdout)
	}
	var actions []string
	for _, e := range reportEvents(t, o.Report) {
		if e.Test == "T1" {
			actions = append(actions, e.Action)
		}
	}
	if !slices.Equal(actions, []string{"run", "output", "output"}) {
		t.Fatal(actions)
	}
	m.Stages = append(m.Stages, "axioms")
	run(t, r, []selection.Model{m}, o, 1)
	if !strings.Contains(stdout.String(), "FAIL airlock T1 axioms: Airlock.T1 depends on additional axioms: sorryAx") || !slices.ContainsFunc(reportEvents(t, o.Report), func(e event) bool { return e.Test == "T1" && e.Action == "fail" }) {
		t.Fatal(stdout)
	}
}

func TestLeanOnlyDoesNotInstallQuint(t *testing.T) {
	r, m, stdout := leanFixture(t)
	m.Stages = []string{"build"}
	r.Tools = func(context.Context, string, bool, io.Writer) (map[string]string, error) {
		t.Fatal("installed Quint")
		return nil, nil
	}
	calls := 0
	r.Capture = func(_ context.Context, c checker.Command) checker.Output {
		calls++
		if c.Env["PATH"] != os.Getenv("PATH") {
			t.Fatal(c.Env["PATH"])
		}
		return lakeOutput(t, c)
	}
	run(t, r, []selection.Model{m}, Options{Depth: "ci"}, 0)
	if calls != 1 || !strings.Contains(stdout.String(), "PASS airlock T1 build") {
		t.Fatalf("%d %s", calls, stdout)
	}
}

func TestFailedQuintInstallDoesNotStopLean(t *testing.T) {
	r, m, stdout := leanFixture(t)
	m.Stages = []string{"build", "axioms", "go-tests"}
	q := selection.Model{Model: manifest.Model{ID: "fixture", Kind: "quint", Properties: []manifest.Property{{Name: "lockAgrees", GoTest: "replay"}},
		Depths: map[string]manifest.Depth{"ci": {Simulate: &manifest.Search{}}},
	}, Stages: []string{"go-tests"}}
	installs := 0
	r.Tools = func(_ context.Context, root string, java bool, _ io.Writer) (map[string]string, error) {
		installs++
		if root != r.Root || java {
			t.Fatalf("root %s, java %t", root, java)
		}
		return nil, errors.New("could not install Quint")
	}
	var calls []string
	r.Capture = func(_ context.Context, c checker.Command) checker.Output {
		calls = append(calls, c.Args[0])
		if c.Args[0] == "lake" {
			return lakeOutput(t, c)
		}
		return checker.Output{Text: "'Airlock.T1' does not depend on any axioms\n'Airlock.T2' does not depend on any axioms\n", Elapsed: new(1400 * time.Millisecond)}
	}
	o := Options{Depth: "ci", Report: filepath.Join(r.Root, "report.jsonl")}
	run(t, r, []selection.Model{q, m}, o, 1)
	var rows []string
	for line := range strings.SplitSeq(stdout.String(), "\n") {
		label, _, _ := strings.Cut(line, ": ")
		if strings.HasPrefix(line, "PASS ") || strings.HasPrefix(line, "NORESULT ") {
			rows = append(rows, label)
			if strings.HasPrefix(line, "PASS ") && !strings.Contains(line, "time=1.4s]") {
				t.Fatal(line)
			}
		}
	}
	want := []string{"NORESULT fixture tools", "NORESULT fixture lockAgrees go-tests", "PASS airlock T1 build", "PASS airlock T2 build", "PASS airlock T1 axioms", "PASS airlock T2 axioms"}
	if installs != 1 || !slices.Equal(rows, want) || !slices.Equal(calls, []string{"lake", "bash"}) || !strings.Contains(stdout.String(), "- `airlock`: 2.8s total checker time.") {
		t.Fatalf("installs=%d calls=%v\n%s", installs, calls, stdout)
	}
	var passes []string
	var ok bool
	for _, e := range reportEvents(t, o.Report) {
		if e.Package != "models:airlock" {
			continue
		}
		if e.Action == "pass" {
			if e.Elapsed == nil || *e.Elapsed != 2.8 {
				t.Fatalf("%+v", e)
			}
			passes = append(passes, e.Test)
		}
		ok = ok || e.Output == "ok  \tmodels:airlock\t2.800s\n"
	}
	if !ok || !slices.Equal(passes, []string{"T1", "T2", ""}) {
		t.Fatalf("passes: %v", passes)
	}
}

func TestSummaryWithoutFileFollowsResults(t *testing.T) {
	r, m, stdout := leanFixture(t)
	m.Stages = []string{"build"}
	run(t, r, []selection.Model{m}, Options{Depth: "ci"}, 0)
	// The shape, not the numbers: a loaded runner can start the stage a second or more in, and
	// the controlled-clock tests check the offsets themselves.
	summary := regexp.MustCompile("\n## Formal models\n\n- `airlock`: 1\\.4s total checker time\\.\n  - stage build, \\+\\d+\\.\\ds to \\+\\d+\\.\\ds \\(\\d+\\.\\ds wall\\)\n  - build: 1\\.4s, \\+\\d+\\.\\ds to \\+\\d+\\.\\ds \\(\\d+\\.\\ds wall\\)\n- `airlock` / `T1`: not decided by this run\\.")
	if !strings.HasPrefix(stdout.String(), "PASS airlock T1 build: ") || !summary.MatchString(stdout.String()) {
		t.Fatal(stdout)
	}
	if _, err := os.Stat(filepath.Join(r.Root, "summary.md")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestSummaryCountsBuildWhenOnlyAxiomsSelected(t *testing.T) {
	r, m, stdout := leanFixture(t)
	m.Stages = []string{"axioms"}
	m.Properties = m.Properties[:1]
	run(t, r, []selection.Model{m}, Options{Depth: "ci"}, 1)
	if strings.Contains(stdout.String(), "PASS airlock T1 build:") || !strings.Contains(stdout.String(), "  - stage build and axioms, +") || !strings.Contains(stdout.String(), "  - build: 1.4s, +") {
		t.Fatal(stdout)
	}
}

func fuzzFixture(r Runner, m *selection.Model, t *testing.T) {
	t.Helper()
	m.Properties = []manifest.Property{{Name: "agrees", GoTest: "comparison"}}
	m.Stages = []string{"fuzz"}
	m.Depths = map[string]manifest.Depth{"ci": {Fuzz: "3s"}}
	m.GoTests = []manifest.GoTest{{Name: "comparison", Module: "lean", Package: ".", Run: "^TestComparison$", Fuzz: "FuzzComparison"}}
	file(t, r.Root, "lean/go.mod", "go 1.27.3\n")
}

func TestFuzzStageDecidesItsGoProperty(t *testing.T) {
	for _, test := range []struct {
		action string
		status int
	}{{"pass", 0}, {"fail", 1}} {
		t.Run(test.action, func(t *testing.T) {
			r, m, stdout := leanFixture(t)
			workers := distinctCPUs(t)
			fuzzFixture(r, &m, t)
			m.GoTests[0].Tags = []string{"integration", "lean"}
			m.GoTests[0].Postgres = true
			t.Setenv("LEGION_TEST_PG_DSN", "test-dsn")
			m.Depths["ci"] = manifest.Depth{Limit: "1m", Fuzz: "3s", Seeds: []string{"1", "42"}, Cases: "7"}
			m.Inputs = []manifest.Input{{Use: "go-test-data", Depth: "ci", Path: "lean/input"}}
			m.Faults = []manifest.Fault{{Name: "example-fault", Patch: "lean/fault.patch", Violates: "agrees"}}
			file(t, r.Root, "lean/input", "")
			cache := t.TempDir()
			corpus := filepath.Join("fuzz", goPackage, "FuzzComparison")
			file(t, cache, filepath.Join(corpus, "entry"), "abc")
			const pattern = "^FuzzComparison$"
			text := goEvents("FuzzComparison", test.action)
			var calls [][]string
			var checkDeadline time.Time
			r.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				deadline, ok := ctx.Deadline()
				if !ok || !checkDeadline.IsZero() && !checkDeadline.Equal(deadline) {
					t.Fatalf("check %v did not share the model deadline: %v", c.Args, deadline)
				}
				checkDeadline = deadline
				calls = append(calls, c.Args)
				if c.Args[0] == "lake" {
					return lakeOutput(t, c)
				}
				if c.Env["LEGION_TEST_PG_DSN"] != "test-dsn" || !manifest.RegularFile(c.Env["MODEL_EXE"]) || c.Env["LEGION_MODEL_INPUTS"] != filepath.Join(c.Dir, "input") || c.Env["LEGION_MODEL_SEEDS"] != "1,42" || c.Env["LEGION_MODEL_CASES"] != "7" {
					t.Fatalf("env: %+v", c.Env)
				}
				if (c.Env["GOMAXPROCS"] == workers) != (c.Args[1] == "test") {
					t.Fatalf("%v ran with GOMAXPROCS=%q: only the fuzz run gets the %s CPUs the process may use", c.Args, c.Env["GOMAXPROCS"], workers)
				}
				switch c.Args[1] {
				case "list":
					return checker.Output{Text: goPackage + "\n", Elapsed: new(250 * time.Millisecond)}
				case "env":
					return checker.Output{Text: cache + "\n", Elapsed: new(250 * time.Millisecond)}
				case "test":
					if c.Timeout != checker.Timeout+3*time.Second || !c.SplitStderr {
						t.Fatalf("test command: %+v", c)
					}
					return checker.Output{Text: text, Code: test.status, Elapsed: new(3500 * time.Millisecond)}
				default:
					t.Fatalf("unplanned command %v", c.Args)
					return checker.Output{}
				}
			}
			o := Options{Depth: "ci", EnforceLimit: true, Report: filepath.Join(r.Root, "report.jsonl")}
			run(t, r, []selection.Model{m}, o, test.status)
			want := [][]string{{"lake", "build"}, {"go", "list", "-tags", "integration,lean", "-f", "{{.ImportPath}}", "."}, {"go", "env", "GOCACHE"}, {"go", "test", "-tags", "integration,lean", "-trimpath", "-count=1", "-json", "-run", pattern, "-fuzz", pattern, "-fuzztime", "3s", "-timeout=0", "-parallel", workers, "."}}
			if !slices.EqualFunc(calls, want, slices.Equal[[]string, string]) {
				t.Fatalf("%v, want %v", calls, want)
			}
			bounds := "run=" + pattern + " cases=7 fuzztime=3s"
			if !strings.Contains(stdout.String(), "Go fuzz corpus: "+filepath.Join(cache, corpus)+" (1 entries, 3 bytes)") || !strings.Contains(stdout.String(), "  - fuzz ("+bounds+"): 4.0s") || strings.Contains(stdout.String(), "All selected checks passed.") != (test.status == 0) {
				t.Fatal(stdout)
			}
			if !strings.HasSuffix(contents(t, o.Report), text) {
				t.Fatal("baseline events changed")
			}
			var end []string
			for _, e := range reportEvents(t, o.Report) {
				if e.Package != "models:airlock" {
					continue
				}
				if strings.Contains(e.Output, "agrees fuzz:") && (!strings.HasPrefix(e.Output, strings.ToUpper(test.action)+" airlock agrees fuzz:") || !strings.Contains(e.Output, "bounds="+bounds) || !strings.Contains(e.Output, "time=4.0s]")) {
					t.Fatalf("verdict: %s", e.Output)
				}
				if e.Action == test.action {
					want := 4.0
					if e.Test == "" {
						want = 5.4
					}
					if e.Elapsed == nil || *e.Elapsed != want {
						t.Fatalf("%+v", e)
					}
					end = append(end, e.Test)
				}
			}
			if !slices.Equal(end, []string{"agrees", ""}) {
				t.Fatalf("terminal events %v", end)
			}
		})
	}
}

func TestPostgresFuzzWithoutDSNDoesNotStartGo(t *testing.T) {
	r, m, stdout := leanFixture(t)
	fuzzFixture(r, &m, t)
	m.GoTests[0].Postgres = true
	t.Setenv("LEGION_TEST_PG_DSN", "")
	t.Setenv("DISPATCH_TEST_DATABASE_URL", "")
	r.Packages = func(context.Context, manifest.GoTest) (map[string][]string, error) {
		t.Fatal("listed Go dependencies without a DSN")
		return nil, nil
	}
	var calls [][]string
	r.Capture = func(_ context.Context, c checker.Command) checker.Output {
		calls = append(calls, c.Args)
		return lakeOutput(t, c)
	}
	run(t, r, []selection.Model{m}, Options{Depth: "ci"}, 1)
	if len(calls) != 1 || !slices.Equal(calls[0], []string{"lake", "build"}) ||
		!strings.Contains(stdout.String(), "NORESULT airlock agrees fuzz: PostgreSQL test requires LEGION_TEST_PG_DSN") {
		t.Fatalf("calls %v:\n%s", calls, stdout)
	}
}

func TestFuzzStageSkipsPlainGoProperty(t *testing.T) {
	for _, both := range []bool{true, false} {
		r, m, stdout := leanFixture(t)
		fuzzFixture(r, &m, t)
		m.GoTests[0].Run = "^FuzzComparison$"
		m.GoTests = append(m.GoTests, manifest.GoTest{Name: "plain", Module: "lean", Package: ".", Run: "^TestComparison$"})
		m.Properties = append(m.Properties, manifest.Property{Name: "plain", GoTest: "plain"})
		if both {
			m.Stages = []string{"build", "axioms", "go-tests", "fuzz"}
		}
		cache := t.TempDir()
		r.Capture = func(_ context.Context, c checker.Command) checker.Output {
			if c.Args[0] == "lake" {
				return lakeOutput(t, c)
			}
			switch c.Args[1] {
			case "list":
				return checker.Output{Text: goPackage + "\n"}
			case "env":
				return checker.Output{Text: cache + "\n"}
			case "test":
				name := strings.Trim(c.Args[slices.Index(c.Args, "-run")+1], "^$")
				if name == "TestComparison" && slices.Contains(c.Args, "-fuzz") {
					t.Fatal(c.Args)
				}
				return checker.Output{Text: goEvents(name, "pass")}
			default:
				t.Fatal(c.Args)
				return checker.Output{}
			}
		}
		run(t, r, []selection.Model{m}, Options{Depth: "ci"}, 0)
		var labels []string
		for line := range strings.SplitSeq(stdout.String(), "\n") {
			if !strings.HasPrefix(line, "PASS ") && !strings.HasPrefix(line, "FAIL ") && !strings.HasPrefix(line, "NORESULT ") {
				continue
			}
			label, _, _ := strings.Cut(line, ": ")
			if strings.HasSuffix(label, " go-tests") || strings.HasSuffix(label, " fuzz") {
				labels = append(labels, label)
			}
		}
		var want []string
		if both {
			want = append(want, "PASS airlock agrees go-tests", "PASS airlock plain go-tests")
		}
		want = append(want, "PASS airlock agrees fuzz")
		if !slices.Equal(labels, want) || strings.Contains(stdout.String(), "NORESULT") {
			t.Fatalf("Go row labels = %v, want %v\n%s", labels, want, stdout)
		}
	}
}

func TestFuzzCopiesNewInputsBeforeRemovingTheScratchTree(t *testing.T) {
	for _, report := range []bool{true, false} {
		r, m, stdout := leanFixture(t)
		fuzzFixture(r, &m, t)
		m.GoTests[0].Package = "checks"
		const relative = "checks/testdata/fuzz/FuzzComparison"
		file(t, r.Root, filepath.Join("lean", relative, "seed"), "seed")
		tmp, cache := t.TempDir(), t.TempDir()
		t.Setenv("TMPDIR", tmp)
		inputs := map[string]string{"first": "go test fuzz v1\nstring(\"first\")\n", "second": "go test fuzz v1\nstring(\"second\")\n"}
		var checked string
		r.Capture = func(_ context.Context, c checker.Command) checker.Output {
			if c.Args[0] == "lake" {
				return lakeOutput(t, c)
			}
			switch c.Args[1] {
			case "list":
				return checker.Output{Text: goPackage + "\n"}
			case "env":
				return checker.Output{Text: cache + "\n"}
			case "test":
				if !slices.Contains(c.Args, "-fuzz") || c.Args[len(c.Args)-1] != "./checks" || contents(t, filepath.Join(c.Dir, relative, "seed")) != "seed" {
					t.Fatal(c.Args)
				}
				for name, text := range inputs {
					file(t, c.Dir, filepath.Join(relative, name), text)
				}
				checked = filepath.Join(c.Dir, relative)
				return checker.Output{Text: goEvents("FuzzComparison", "fail"), Code: 1}
			default:
				t.Fatal(c.Args)
				return checker.Output{}
			}
		}
		o, parent := Options{Depth: "ci"}, tmp
		if report {
			parent = t.TempDir()
			o.Report = filepath.Join(parent, "report.jsonl")
		}
		run(t, r, []selection.Model{m}, o, 1)
		if _, err := os.Stat(checked); checked == "" || !os.IsNotExist(err) {
			t.Fatalf("scratch tree remained: %s %v", checked, err)
		}
		matches, err := filepath.Glob(filepath.Join(parent, "legion-models-fuzz-*"))
		if err != nil || len(matches) != 1 {
			t.Fatalf("saved: %v %v", matches, err)
		}
		for name, text := range inputs {
			path := filepath.Join(matches[0], name)
			if contents(t, path) != text || !strings.Contains(stdout.String(), "failing fuzz input: "+path) || report && !strings.Contains(contents(t, o.Report), "failing fuzz input: "+path) {
				t.Fatalf("missing %s: %s", path, stdout)
			}
		}
		if _, err := os.Stat(filepath.Join(matches[0], "seed")); !os.IsNotExist(err) {
			t.Fatal("saved original seed")
		}
	}
}

func TestSuccessfulExitWithProofErrorIsNoResult(t *testing.T) {
	r, m, stdout := leanFixture(t)
	m.Properties = m.Properties[:1]
	m.Stages = []string{"build"}
	r.Capture = func(_ context.Context, c checker.Command) checker.Output {
		return checker.Output{Text: "error: Proofs.lean:2:2: unsolved goals\n", Elapsed: new(2 * time.Second)}
	}
	run(t, r, []selection.Model{m}, Options{Depth: "ci"}, 1)
	if !strings.Contains(stdout.String(), "NORESULT airlock T1 build: build failed in T1") || !strings.Contains(stdout.String(), "time=2.0s]") {
		t.Fatal(stdout)
	}
}
