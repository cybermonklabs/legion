package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The Lake project and modules.bzl, beside this package (its BUILD.bazel holds them in data).
const projectDir = ".."

// modules.bzl is what `leancores generate` writes from the project, as Gazelle's diff holds a
// BUILD.bazel to what Gazelle writes.
func TestModulesBzlIsWhatGenerateWrites(t *testing.T) {
	var out bytes.Buffer
	if err := runGenerate(&out, []string{"-check", projectDir, filepath.Join(projectDir, "modules.bzl")}); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
}

// The check fails on a stale file: here a module whose imports changed after the file was written.
func TestGenerateCheckRefusesAStaleFile(t *testing.T) {
	dir := writeProject(t, map[string]string{
		"Cores/A.lean":        "theorem a : True := trivial\n",
		"Cores/B.lean":        "import Cores.A\n",
		"entries/step-x.json": strings.Replace(stepEntry, `"archive": "Cores.A"`, `"archive": "Cores.B"`, 1),
	})
	out := filepath.Join(dir, "modules.bzl")
	if err := runGenerate(&bytes.Buffer{}, []string{dir, out}); err != nil {
		t.Fatal(err)
	}
	if err := runGenerate(&bytes.Buffer{}, []string{"-check", dir, out}); err != nil {
		t.Fatalf("a file generate just wrote: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Cores/B.lean"), []byte("theorem b : True := trivial\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var said bytes.Buffer
	if err := runGenerate(&said, []string{"-check", dir, out}); err == nil || !strings.Contains(said.String(), "run `go run ./internal/core/agentsession/lean/leancores generate`") {
		t.Fatalf("a stale file: %v, %q", err, said.String())
	}
}

func TestGenerateCheckRefusesDuplicateTheoremNames(t *testing.T) {
	const first = "entries/step-x.json"
	const second = "entries/step-y.json"
	other := strings.NewReplacer(`"step-x"`, `"step-y"`, `"name": "a"`, `"name": "b"`).Replace(stepEntry)
	for _, tc := range []struct {
		name, file, content, secondPlace string
	}{
		{
			"within a file", first,
			strings.Replace(stepEntry, `"test": "TestLean_a"}]`, `"test": "TestLean_a"}, {"name": "a", "module": "Cores.A", "test": "TestLean_a"}]`, 1),
			first + ":theorems[1]",
		},
		{
			"across files", second,
			strings.Replace(other, `"name": "b"`, `"name": "a"`, 1),
			second + ":theorems[0]",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeProject(t, map[string]string{"Cores/A.lean": "\n", first: stepEntry, second: other})
			out := filepath.Join(dir, "modules.bzl")
			check := []string{"-check", dir, out}
			if err := runGenerate(&bytes.Buffer{}, []string{dir, out}); err != nil {
				t.Fatal(err)
			}
			if err := runGenerate(&bytes.Buffer{}, check); err != nil {
				t.Fatalf("distinct theorem names: %v", err)
			}
			t.Log("generate -check accepted the fixture before introducing a duplicate")
			if err := os.WriteFile(filepath.Join(dir, tc.file), []byte(tc.content), 0o644); err != nil {
				t.Fatal(err)
			}
			err := runGenerate(&bytes.Buffer{}, check)
			if err == nil {
				t.Fatal("generate -check accepted duplicate theorem name a")
			}
			for _, want := range []string{`"a"`, first + ":theorems[0]", tc.secondPlace} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("duplicate diagnostic %q does not contain %q", err, want)
				}
			}
		})
	}
}

func TestReadProjectRefuses(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"an import with no file", map[string]string{"Cores/A.lean": "import Cores.Gone\n", "entries/step-x.json": stepEntry}, "Cores.A imports Cores.Gone, and Cores holds no file of it"},
		{"an entry of another id", map[string]string{"entries/step-a.json": strings.Replace(stepEntry, `"step-x"`, `"step-y"`, 1)}, `names its own file's id, "step-a"`},
		{"an entry without its shape", map[string]string{"entries/step-x.json": `{"id": "step-x", "limit": "5m"}`}, "it lacks lean.modules, lean.archive"},
		{"an entry module with no file", map[string]string{"entries/step-x.json": strings.Replace(stepEntry, `"Cores.A"`, `"Cores.Nope"`, 1)}, "step-x.json names the module Cores.Nope"},
		{"a theorem of a module the entry does not build", map[string]string{"Cores/B.lean": "\n", "entries/step-x.json": strings.Replace(stepEntry, `"module": "Cores.A"`, `"module": "Cores.B"`, 1)}, "names the module Cores.B, which none of the entry's lean.modules imports"},
		// The archive's imports are linked as objects; the test gets no .olean of them.
		{"a theorem of a module only the archive imports", map[string]string{"Cores/B.lean": "\n", "Cores/C.lean": "import Cores.B\n", "entries/step-x.json": strings.NewReplacer(`"archive": "Cores.A"`, `"archive": "Cores.C"`, `"module": "Cores.A"`, `"module": "Cores.B"`).Replace(stepEntry)}, "names the module Cores.B, which none of the entry's lean.modules imports"},
		{"no entry", nil, "no step entry"},
		{"a module nothing reaches", map[string]string{"Cores/B.lean": "\n", "entries/step-x.json": stepEntry}, "no step entry reaches the module Cores.B"},
	} {
		files := map[string]string{"Cores/A.lean": "\n"}
		for name, content := range tc.files {
			files[name] = content
		}
		if _, err := readProject(writeProject(t, files)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: readProject = %v, want an error saying %q", tc.name, err, tc.want)
		}
	}
}

func TestVerdict(t *testing.T) {
	e := entry{ID: "step-x"}
	e.Theorems = append(e.Theorems, struct {
		Name   string `json:"name"`
		Module string `json:"module"`
		Test   string `json:"test"`
	}{"a", "Cores.A", "TestLean_a"})
	e.Faults = append(e.Faults, struct {
		Kind      string `json:"kind"`
		Module    string `json:"module"`
		Test      string `json:"test"`
		ValidTest string `json:"valid_test"`
	}{"lean", "Cores.A", "TestLean_witness", "TestLean_control"})
	e.Go.Packages = []string{"./internal/core/x/..."}
	pkg := "packages/daemon/internal/core/x/leancopy"
	pass := func(test string) event { return event{Action: "pass", Package: pkg, Test: test} }
	all := []event{pass("TestLean_a"), pass("TestLean_witness"), pass("TestLean_control")}
	for _, tc := range []struct {
		name     string
		events   []event
		packages []string
		want     string
	}{
		{"every test passed", all, []string{pkg}, ""},
		{"a test failed", append(all, event{Action: "fail", Package: pkg, Test: "TestLean_a"}), []string{pkg}, "TestLean_a did not pass in entry step-x's tests (fail,pass)"},
		{"a test skipped", []event{{Action: "skip", Package: pkg, Test: "TestLean_a"}, pass("TestLean_witness"), pass("TestLean_control")}, []string{pkg}, "TestLean_a did not pass in entry step-x's tests (skip)"},
		{"a test is gone", all[1:], []string{pkg}, "TestLean_a did not pass in entry step-x's tests (no pass, fail or skip event)"},
		{"a package outside go.packages", append(all, event{Action: "pass", Package: "packages/daemon/internal/other", Test: "TestY"}), []string{pkg, "packages/daemon/internal/other"}, "packages/daemon/internal/other is none of entry step-x's go.packages"},
		{"a pattern without a binary", nil, nil, "go.packages names ./internal/core/x/..., and its target runs no binary of it"},
		{"a package that passed nothing", all, []string{pkg, "packages/daemon/internal/core/x/quiet"}, "packages/daemon/internal/core/x/quiet passed no test"},
	} {
		var out bytes.Buffer
		ok := verdict(&out, e, tc.events, tc.packages)
		if tc.want == "" {
			if !ok {
				t.Errorf("%s: verdict failed:\n%s", tc.name, out.String())
			}
			continue
		}
		if ok || !strings.Contains(out.String(), tc.want) {
			t.Errorf("%s: verdict = %v, want a failure saying %q:\n%s", tc.name, ok, tc.want, out.String())
		}
	}
}

func TestVerdictRequiresReplayPassFromFuzzPackage(t *testing.T) {
	const pkg = "packages/daemon/internal/core/x"
	const theorem = `{"Action":"pass","Package":"packages/daemon/internal/core/x","Test":"TestLean_a"}` + "\n"
	const pass = `{"Action":"pass","Package":"packages/daemon/internal/core/x","Test":"FuzzX/seed-one"}` + "\n"
	const skip = `{"Action":"skip","Package":"packages/daemon/internal/core/x","Test":"FuzzX/seed-one"}` + "\n"
	const log = `{"Action":"output","Package":"packages/daemon/internal/core/x","Test":"TestLean_a","Output":"--- PASS: FuzzX/seed-one (0.00s)\n"}` + "\n"
	for _, tc := range []struct {
		name, replay string
		pass         bool
	}{
		{"pass", pass, true},
		{"skip with pass-looking log", skip + log, false},
		{"pass in another package", strings.Replace(pass, pkg, pkg+"/other", 1), false},
		{"pass followed by skip", pass + skip, false},
		{"missing result", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeProject(t, map[string]string{"step-x.json": stepEntry, "events": theorem + tc.replay})
			var out bytes.Buffer
			err := runVerdict(&out, []string{filepath.Join(dir, "step-x.json"), filepath.Join(dir, "events"), pkg, "--replay", "seed-one"})
			if (err == nil) != tc.pass || (!tc.pass && !strings.Contains(out.String(), "FuzzX/seed-one did not pass")) {
				t.Fatalf("verdict = %v, want pass=%v; output:\n%s", err, tc.pass, out.String())
			}
		})
	}
}

func TestImportFence(t *testing.T) {
	dir := writeProject(t, map[string]string{
		"Cores/A.lean":        "",
		"Cores/Workflow.lean": "",
		"entries/step-x.json": stepEntry,
	})
	source := filepath.Join(dir, "Cores", "A.lean")
	// The imported file exists, so ordinary missing-module validation cannot catch this fault.
	if err := os.WriteFile(source, []byte("/- header -/\nimport Cores.Workflow\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readProject(dir); err == nil || !strings.Contains(err.Error(), "Cores.A imports forbidden module Cores.Workflow") {
		t.Fatalf("planted workflow import: got %v, want rejection by the import fence", err)
	}
	// Removing the import and the engine module leaves an admissible standalone project.
	if err := os.WriteFile(source, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "Cores", "Workflow.lean")); err != nil {
		t.Fatal(err)
	}
	if _, err := readProject(dir); err != nil {
		t.Fatalf("standalone project: %v", err)
	}
}

const stepEntry = `{
  "id": "step-x",
  "limit": "5m",
  "lean": {"modules": ["Cores.A"], "archive": "Cores.A"},
  "go": {"packages": ["./internal/core/x/..."], "fuzz": {"package": "./internal/core/x", "target": "FuzzX"}},
  "theorems": [{"name": "a", "module": "Cores.A", "test": "TestLean_a"}]
}`

// writeProject writes a fixture Lake project.
func writeProject(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}
