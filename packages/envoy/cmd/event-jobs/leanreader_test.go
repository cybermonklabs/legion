package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/procgroup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const readerFixtures = "leanreader/testdata"

const readerWitness = "Witness.lean"

// readerNative is :leanreader_native, Reader.lean compiled with the r24 toolchain. Run by
// `lean --run`, the reader holds the addresses at which Lean maps its own imports, so a witness
// that imports Lean reads all of Init, Std and Lean again into memory: about 2 GB for each read.
// The compiled reader imports nothing of its own, so the witness's import maps them in place.
const readerNative = "leanreader/reader"

type readerDeclaration struct {
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	Const       string `json:"const"`
	Count       uint32 `json:"count"`
	SyntaxCount uint32 `json:"syntax_count"`
}

type readerAnswer struct {
	Version               int                 `json:"v"`
	File                  string              `json:"file"`
	Module                string              `json:"module"`
	HeaderErrors          int                 `json:"header_errors"`
	Errors                int                 `json:"errors"`
	Declarations          []readerDeclaration `json:"declarations"`
	CustomCommandTheorems []string            `json:"custom_command_theorems"`
	ImportMillis          int64               `json:"import_ms"`
	ElabMillis            int64               `json:"elab_ms"`
}

type readerOptions struct {
	File     string          `json:"file"`
	Module   string          `json:"module"`
	Options  json.RawMessage `json:"options"`
	LeanPath []string        `json:"lean_path"`
}

type leanOracleDeclaration struct {
	Name        string  `json:"name"`
	Kind        string  `json:"kind"`
	Const       string  `json:"const"`
	Count       *uint32 `json:"count"`
	HasSorry    *bool   `json:"has_sorry"`
	SyntaxCount *uint32 `json:"syntax_count"`
}

type leanOracleCase struct {
	Error                 bool                    `json:"error"`
	Declarations          []leanOracleDeclaration `json:"declarations"`
	CustomCommandTheorems []string                `json:"custom_command_theorems"`
}

const leanFixtureGroups = 24

func TestLeanReaderMatchesLean1(t *testing.T)  { testLeanFixtures(t, 0) }
func TestLeanReaderMatchesLean2(t *testing.T)  { testLeanFixtures(t, 1) }
func TestLeanReaderMatchesLean3(t *testing.T)  { testLeanFixtures(t, 2) }
func TestLeanReaderMatchesLean4(t *testing.T)  { testLeanFixtures(t, 3) }
func TestLeanReaderMatchesLean5(t *testing.T)  { testLeanFixtures(t, 4) }
func TestLeanReaderMatchesLean6(t *testing.T)  { testLeanFixtures(t, 5) }
func TestLeanReaderMatchesLean7(t *testing.T)  { testLeanFixtures(t, 6) }
func TestLeanReaderMatchesLean8(t *testing.T)  { testLeanFixtures(t, 7) }
func TestLeanReaderMatchesLean9(t *testing.T)  { testLeanFixtures(t, 8) }
func TestLeanReaderMatchesLean10(t *testing.T) { testLeanFixtures(t, 9) }
func TestLeanReaderMatchesLean11(t *testing.T) { testLeanFixtures(t, 10) }
func TestLeanReaderMatchesLean12(t *testing.T) { testLeanFixtures(t, 11) }
func TestLeanReaderMatchesLean13(t *testing.T) { testLeanFixtures(t, 12) }
func TestLeanReaderMatchesLean14(t *testing.T) { testLeanFixtures(t, 13) }
func TestLeanReaderMatchesLean15(t *testing.T) { testLeanFixtures(t, 14) }
func TestLeanReaderMatchesLean16(t *testing.T) { testLeanFixtures(t, 15) }
func TestLeanReaderMatchesLean17(t *testing.T) { testLeanFixtures(t, 16) }
func TestLeanReaderMatchesLean18(t *testing.T) { testLeanFixtures(t, 17) }
func TestLeanReaderMatchesLean19(t *testing.T) { testLeanFixtures(t, 18) }
func TestLeanReaderMatchesLean20(t *testing.T) { testLeanFixtures(t, 19) }
func TestLeanReaderMatchesLean21(t *testing.T) { testLeanFixtures(t, 20) }
func TestLeanReaderMatchesLean22(t *testing.T) { testLeanFixtures(t, 21) }
func TestLeanReaderMatchesLean23(t *testing.T) { testLeanFixtures(t, 22) }
func TestLeanReaderMatchesLean24(t *testing.T) { testLeanFixtures(t, 23) }

func testLeanFixtures(t *testing.T, group int) {
	t.Helper()
	lean := readerToolchain(t, "LEAN_READER_R24")
	native := fixtureNativeReader(t)
	data, err := os.ReadFile(filepath.Join(readerFixtures, "expected.json"))
	if err != nil {
		t.Fatal(err)
	}
	var expected map[string]leanOracleCase
	if err := json.Unmarshal(data, &expected); err != nil {
		t.Fatal(err)
	}
	witnesses, err := filepath.Glob(filepath.Join(readerFixtures, "*", readerWitness))
	if err != nil || len(witnesses) < leanFixtureGroups || len(witnesses) != len(expected) {
		t.Fatalf("found %d fixture projects and %d oracle answers: %v", len(witnesses), len(expected), err)
	}
	for i, witness := range witnesses {
		name := filepath.Base(filepath.Dir(witness))
		want, ok := expected[name]
		if !ok {
			t.Fatalf("no oracle answer for %s", name)
		}
		if i%leanFixtureGroups != group {
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			project := stageLeanFixture(t, name)
			buildLeanFixtureImports(t, lean, project)
			got := runLeanReader(t, lean, native, project, readerWitness)
			if want.Error {
				if got.HeaderErrors+got.Errors == 0 || name == "LakeOptionAutoImplicit" && got.Errors == 0 {
					t.Errorf("Lean rejected the file, but the reader returned %d header and %d command errors", got.HeaderErrors, got.Errors)
				}
				return
			}
			assertLeanOracleAnswer(t, got, want)
		})
	}
}

func assertLeanOracleAnswer(t *testing.T, got readerAnswer, want leanOracleCase) {
	t.Helper()
	if got.HeaderErrors != 0 || got.Errors != 0 {
		t.Errorf("Lean compiled the file, but the reader returned %d header and %d command errors", got.HeaderErrors, got.Errors)
	}
	if !slices.Equal(slices.Sorted(slices.Values(got.CustomCommandTheorems)), want.CustomCommandTheorems) {
		t.Errorf("custom command theorems = %q, want %q", got.CustomCommandTheorems, want.CustomCommandTheorems)
	}
	byName := make(map[string]readerDeclaration, len(got.Declarations))
	for _, declaration := range got.Declarations {
		if _, duplicate := byName[declaration.Name]; duplicate {
			t.Errorf("duplicate declaration %q", declaration.Name)
		}
		byName[declaration.Name] = declaration
	}
	for _, expected := range want.Declarations {
		declaration, found := byName[expected.Name]
		if !found {
			t.Errorf("missing declaration %q", expected.Name)
			continue
		}
		delete(byName, expected.Name)
		if expected.Kind != "" && declaration.Kind != expected.Kind {
			t.Errorf("%s kind = %q, want %q", expected.Name, declaration.Kind, expected.Kind)
		}
		if declaration.Const != expected.Const {
			t.Errorf("%s constant kind = %q, want %q", expected.Name, declaration.Const, expected.Const)
		}
		if expected.Count != nil && declaration.Count != *expected.Count {
			t.Errorf("%s placeholder count = %d, want %d", expected.Name, declaration.Count, *expected.Count)
		}
		if expected.HasSorry != nil && (declaration.Count > 0) != *expected.HasSorry {
			t.Errorf("%s placeholder count = %d, want presence %t", expected.Name, declaration.Count, *expected.HasSorry)
		}
		if expected.SyntaxCount != nil && declaration.SyntaxCount != *expected.SyntaxCount {
			t.Errorf("%s syntax count = %d, want %d", expected.Name, declaration.SyntaxCount, *expected.SyntaxCount)
		}
	}
	if len(byName) != 0 {
		t.Errorf("unexpected declarations: %+v", byName)
	}
}

const r26HelpersOlean = "leanreader/r26/Helpers.olean"

var r26ImportAnswer = leanOracleCase{Declarations: []leanOracleDeclaration{{Name: "t", Kind: "theorem", Const: "thm", Count: new(uint32(1))}}}

func stageR26Import(t *testing.T) (project, leanPath string) {
	t.Helper()
	project = stageLeanFixture(t, "ImportedSorryAxTerm")
	const r26Pin = "theorem-labs/lean4:v4.36-r26-507b0038b9\n"
	if err := os.WriteFile(filepath.Join(project, "lean-toolchain"), []byte(r26Pin), 0o600); err != nil {
		t.Fatal(err)
	}
	leanPath = filepath.Join(project, ".lake", "build", "lib", "lean")
	if err := os.MkdirAll(leanPath, 0o700); err != nil {
		t.Fatal(err)
	}
	helpers := filepath.Join(leanPath, "Helpers.olean")
	if os.Getenv("TEST_SRCDIR") == "" {
		r26 := readerToolchain(t, "LEAN_READER_R26")
		build := fixtureLeanCommand(t, r26, project, r26, "-o", helpers, "Helpers.lean")
		if output, err := build.CombinedOutput(); err != nil {
			t.Fatalf("compile the r26 import: %v\n%s", err, output)
		}
		return project, leanPath
	}
	olean, err := os.ReadFile(r26HelpersOlean)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(helpers, olean, 0o600); err != nil {
		t.Fatal(err)
	}
	return project, leanPath
}

func TestLeanReaderToolchainImportMatching(t *testing.T) {
	r26 := readerToolchain(t, "LEAN_READER_R26")
	project, _ := stageR26Import(t)
	assertLeanOracleAnswer(t, runLeanReader(t, r26, "", project, readerWitness), r26ImportAnswer)
}

func TestLeanReaderToolchainImportDifferent(t *testing.T) {
	r24 := readerToolchain(t, "LEAN_READER_R24")
	project, leanPath := stageR26Import(t)
	cmd := fixtureLeanCommand(t, r24, project, r24, readerWitness)
	cmd.Env = append(cmd.Env, "LEAN_PATH="+leanPath)
	start := time.Now()
	output, err := cmd.CombinedOutput()
	t.Logf("r24 compiler: %.2f s", time.Since(start).Seconds())
	got := runLeanReader(t, r24, "", project, readerWitness)
	if err != nil {
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 || !bytes.Contains(output, []byte("incompatible header")) {
			t.Fatalf("r24 compiler did not report a toolchain mismatch: %v\n%s", err, output)
		}
		if got.HeaderErrors == 0 {
			t.Errorf("r24 reader accepted an import that the r24 compiler refused: %s", output)
		}
		return
	}
	t.Log("The r24 compiler accepted this r26-built import.")
	assertLeanOracleAnswer(t, got, r26ImportAnswer)
}

func readerToolchain(t *testing.T, variable string) string {
	t.Helper()
	lean := os.Getenv(variable)
	if lean == "" {
		if os.Getenv("TEST_SRCDIR") != "" {
			t.Fatalf("Bazel did not supply %s", variable)
		}
		t.Skipf("set %s to the pinned bin/lean or run the Bazel target", variable)
	}
	if !filepath.IsAbs(lean) {
		t.Fatalf("%s must be an absolute path to bin/lean, got %q", variable, lean)
	}
	return lean
}

// fixtureNativeReader returns the absolute path of readerNative, which Bazel supplies to the
// fixture parts, or "" outside Bazel, where the fixtures run Reader.lean with `lean --run`.
func fixtureNativeReader(t *testing.T) string {
	t.Helper()
	if os.Getenv("TEST_SRCDIR") == "" {
		return ""
	}
	native, err := filepath.Abs(readerNative)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(native); err != nil {
		t.Fatalf("Bazel did not supply the compiled reader: %v", err)
	}
	return native
}

func stageLeanFixture(t *testing.T, name string) string {
	t.Helper()
	root := t.TempDir()
	project := filepath.Join(root, name)
	copyLeanFixture(t, filepath.Join(readerFixtures, name), project)
	if name == "BatteriesLemma" || name == "BatteriesLemmaOff" {
		copyLeanFixture(t, filepath.Join(readerFixtures, "batteries"), filepath.Join(root, "batteries"))
	}
	return project
}

func copyLeanFixture(t *testing.T, source, destination string) {
	t.Helper()
	err := fs.WalkDir(os.DirFS(source), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == ".lake" {
				return fs.SkipDir
			}
			return os.Mkdir(filepath.Join(destination, path), 0o700)
		}
		if entry.Name() == "lake-manifest.json" {
			return nil
		}
		contents, err := os.ReadFile(filepath.Join(source, path))
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(destination, path), contents, 0o600)
	})
	if err != nil {
		t.Fatalf("copy fixture %s: %v", source, err)
	}
}

func buildLeanFixtureImports(t *testing.T, lean, project string) {
	t.Helper()
	var target string
	switch filepath.Base(project) {
	case "BatteriesLemma", "BatteriesLemmaOff":
		target = "+Batteries.Tactic.Lemma:olean"
	case "StopMacro":
		target = "+Bridge:olean"
	case "DotMacroImported":
		target = "+Grammar:olean"
	case "InterpolationThroughImports":
		target = "+InterpSay:olean"
	default:
		if _, err := os.Stat(filepath.Join(project, "Helpers.lean")); os.IsNotExist(err) {
			return
		} else if err != nil {
			t.Fatal(err)
		}
		target = "+Helpers:olean"
	}
	lake := filepath.Join(filepath.Dir(lean), "lake")
	cmd := fixtureLeanCommand(t, lean, project, lake, "build", target)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fixture import %s: %v\n%s", target, err, output)
	}
}

// runLeanReader reads file in project with the reader compiled at native, or with Reader.lean run
// by `lean --run` when native is "". The compiled reader uses the libraries of toolchain, which
// must be the toolchain that compiled it.
func runLeanReader(t *testing.T, toolchain, native, project, file string) readerAnswer {
	t.Helper()
	command, reader, how := native, []string{}, "compiled reader"
	if native == "" {
		source := os.Getenv("LEAN_READER_SOURCE")
		if source == "" {
			source = filepath.Join("leanreader", "Reader.lean")
		}
		source, err := filepath.Abs(source)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(source); err != nil {
			t.Fatal(err)
		}
		command, reader, how = toolchain, []string{"--run", source}, "lean --run"
	}
	readerCommand := func(args ...string) *exec.Cmd {
		cmd := fixtureLeanCommand(t, toolchain, project, command, slices.Concat(reader, args)...)
		if native != "" {
			sysroot := filepath.Dir(filepath.Dir(toolchain))
			cmd.Env = append(cmd.Env, "LD_LIBRARY_PATH="+filepath.Join(sysroot, "lib", "lean")+":"+filepath.Join(sysroot, "lib"))
		}
		return cmd
	}
	optionsCmd := readerCommand("options", project, file)
	var options readerOptions
	optionsStart := time.Now()
	readFixtureJSON(t, optionsCmd, &options)
	optionsTook := time.Since(optionsStart)
	if options.File != file || options.Module == "" || len(options.Options) == 0 || options.Options[0] != '{' || options.LeanPath == nil {
		t.Fatalf("invalid reader options for %s: %+v", file, options)
	}
	cmd := readerCommand("read", file, options.Module, string(options.Options))
	cmd.Env = append(cmd.Env, "LEAN_PATH="+strings.Join(options.LeanPath, string(os.PathListSeparator)))
	var answer readerAnswer
	readStart := time.Now()
	readFixtureJSON(t, cmd, &answer)
	t.Logf("reader with %s (%s): options %.2f s, read %.2f s (import %d ms, elaboration %d ms)", filepath.Base(filepath.Dir(filepath.Dir(toolchain))), how,
		optionsTook.Seconds(), time.Since(readStart).Seconds(), answer.ImportMillis, answer.ElabMillis)
	module := strings.ReplaceAll(strings.TrimSuffix(file, ".lean"), "/", ".")
	if answer.Version != 1 || answer.File != file || answer.Module != module || answer.HeaderErrors < 0 || answer.Errors < 0 || answer.Declarations == nil || answer.CustomCommandTheorems == nil {
		t.Fatalf("invalid reader answer for %s: %+v", file, answer)
	}
	return answer
}

func fixtureLeanCommand(t *testing.T, lean, project, command string, args ...string) *exec.Cmd {
	t.Helper()
	ctx := t.Context()
	if deadline, bounded := t.Deadline(); bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-testwait.CleanupShare()))
		t.Cleanup(cancel)
	}
	cmd := exec.CommandContext(ctx, command, args...)
	procgroup.Prepare(cmd)
	cmd.Dir = project
	cmd.Env = []string{
		"PATH=" + filepath.Dir(lean) + ":/usr/bin:/bin",
		"HOME=" + filepath.Dir(project),
		"TMPDIR=" + filepath.Dir(project),
	}
	return cmd
}

func readFixtureJSON(t *testing.T, cmd *exec.Cmd, result any) {
	t.Helper()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	start := time.Now()
	output, err := cmd.Output()
	if err != nil {
		cut := ""
		if deadline, bounded := t.Deadline(); bounded && !time.Now().Before(deadline.Add(-testwait.CleanupShare())) {
			cut = ", returned at or after the Lean deadline (the test binary's deadline less testwait.CleanupShare)"
		}
		t.Fatalf("%v: %v after %.2f s%s\n%s\n%s", cmd.Args, err, time.Since(start).Seconds(), cut, output, &stderr)
	}
	if err := json.Unmarshal(output, result); err != nil {
		t.Fatalf("%v: invalid JSON: %v\n%s\n%s", cmd.Args, err, output, &stderr)
	}
}
