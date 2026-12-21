package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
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
		"Cores/A.lean":          "theorem a : True := trivial\n",
		"Cores/B.lean":          "import Cores.A\n",
		"entries/models/b.json": `{"id": "b", "lean": {"modules": ["Cores.B"]}}`,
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
	if err := runGenerate(&said, []string{"-check", dir, out}); err == nil || !strings.Contains(said.String(), "run `go run ./internal/core/lean/leancores generate`") {
		t.Fatalf("a stale file: %v, %q", err, said.String())
	}
}

func TestHeaderImports(t *testing.T) {
	for _, tc := range []struct {
		name, src string
		want      []string
	}{
		{"none", "theorem t : True := trivial\n", nil},
		{"lines", "import Cores.A\nimport Cores.B.C\n\ndef x := 1\nimport Cores.Late\n", []string{"Cores.A", "Cores.B.C"}},
		{"comments", "-- a line\n/- a block /- nested -/ import Cores.Hidden -/\nimport Cores.A -- trailing\n/-! doc -/\n", []string{"Cores.A"}},
		{"guillemets", "import Cores.«weird name».X\n", []string{"Cores.«weird name».X"}},
		{"other library", "import Lean.Elab.Tactic\nimport Cores.A\n", []string{"Lean.Elab.Tactic", "Cores.A"}},
	} {
		got, err := headerImports(tc.src)
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: headerImports = %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
	if _, err := headerImports("module\npublic import Cores.A\n"); err == nil {
		t.Error("a module-system header was read")
	}
}

func TestReadProjectRefuses(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"an import with no file", map[string]string{"Cores/A.lean": "import Cores.Gone\n"}, "Cores.A imports Cores.Gone, and Cores holds no file of it"},
		{"an entry of another id", map[string]string{"entries/step-a.json": strings.Replace(stepEntry, `"step-x"`, `"step-y"`, 1)}, `names its own file's id, "step-a"`},
		{"an entry without its shape", map[string]string{"entries/step-x.json": `{"id": "step-x", "limit": "5m"}`}, "it lacks lean.modules, lean.archive"},
		{"an entry module with no file", map[string]string{"entries/step-x.json": strings.Replace(stepEntry, `"Cores.A"`, `"Cores.Nope"`, 1)}, "step-x.json names the module Cores.Nope"},
		{"a theorem of a module the entry does not build", map[string]string{"Cores/B.lean": "\n", "entries/step-x.json": strings.Replace(stepEntry, `"module": "Cores.A"`, `"module": "Cores.B"`, 1)}, "names the module Cores.B, which none of the entry's lean.modules imports"},
		// The archive's imports are linked as objects; the test gets no .olean of them.
		{"a theorem of a module only the archive imports", map[string]string{"Cores/B.lean": "\n", "Cores/C.lean": "import Cores.B\n", "entries/step-x.json": strings.NewReplacer(`"archive": "Cores.A"`, `"archive": "Cores.C"`, `"module": "Cores.A"`, `"module": "Cores.B"`).Replace(stepEntry)}, "names the module Cores.B, which none of the entry's lean.modules imports"},
		{"a model without modules", map[string]string{"entries/models/m.json": `{"id": "m"}`}, "a model entry has lean.modules"},
		{"a module nothing reaches", map[string]string{"Cores/B.lean": "\n"}, "no step entry, model entry or the harness reaches the module Cores.B"},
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

// Each root reaches a module, and so does an import of a module a root reaches.
func TestReadProjectTakesAModuleEachRootReaches(t *testing.T) {
	harness := `{"id": "harness", "lean": {"modules": ["Cores.A"], "archive": "Cores.B"}, "go": {"packages": ["./internal/core/x"]}}`
	for _, tc := range []struct {
		name  string
		files map[string]string
	}{
		{"an import", map[string]string{"Cores/A.lean": "import Cores.B\n"}},
		{"a step entry's lean.modules", map[string]string{"entries/step-x.json": strings.Replace(stepEntry, `"modules": ["Cores.A"]`, `"modules": ["Cores.A", "Cores.B"]`, 1)}},
		{"a step entry's lean.archive", map[string]string{"entries/step-x.json": strings.Replace(stepEntry, `"archive": "Cores.A"`, `"archive": "Cores.B"`, 1)}},
		{"a model entry", map[string]string{"entries/models/m.json": `{"id": "m", "lean": {"modules": ["Cores.B"]}}`}},
		{"the harness's lean.archive", map[string]string{"entries/harness/harness.json": harness}},
	} {
		files := map[string]string{"Cores/A.lean": "\n", "Cores/B.lean": "\n"}
		for name, content := range tc.files {
			files[name] = content
		}
		if _, err := readProject(writeProject(t, files)); err != nil {
			t.Errorf("%s: readProject = %v", tc.name, err)
		}
	}
}

func TestLimitSeconds(t *testing.T) {
	for limit, want := range map[string]int{"5m": 300, "1h30m": 5400, "45s": 45, "2m10s": 130} {
		if got, err := limitSeconds(limit); err != nil || got != want {
			t.Errorf("limitSeconds(%q) = %d, %v; want %d", limit, got, err, want)
		}
	}
	for _, limit := range []string{"", "5", "m", "5x", "0m"} {
		if _, err := limitSeconds(limit); err == nil {
			t.Errorf("limitSeconds(%q) read a limit", limit)
		}
	}
}

func TestVerdict(t *testing.T) {
	e := entry{ID: "step-x"}
	e.Theorems = append(e.Theorems, struct {
		Module string `json:"module"`
		Test   string `json:"test"`
	}{"Cores.A", "TestLean_a"})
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

const stepEntry = `{
  "id": "step-x",
  "limit": "5m",
  "lean": {"modules": ["Cores.A"], "archive": "Cores.A"},
  "go": {"packages": ["./internal/core/x/..."], "fuzz": {"package": "./internal/core/x", "target": "FuzzX"}},
  "theorems": [{"name": "a", "module": "Cores.A", "test": "TestLean_a"}]
}`

// writeProject writes a project of files, with the harness entry every project has.
func writeProject(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	harness := `{"id": "harness", "lean": {"modules": ["Cores.A"], "archive": "Cores.A"}, "go": {"packages": ["./internal/core/x"]}}`
	for name, content := range map[string]string{"entries/harness/harness.json": harness} {
		if _, ok := files[name]; !ok {
			files[name] = content
		}
	}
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
