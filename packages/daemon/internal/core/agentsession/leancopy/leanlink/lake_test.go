//go:build leancopy && cgo

package leanlink

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheoremsRefusesAnAxiomOutsideTheThree(t *testing.T) {
	th := &Theorems{Project: "testdata/axioms", Module: "Axioms", Names: []string{"proved", "classical", "unproved"}}
	ctx := testwait.Context(t)
	for _, name := range []string{"proved", "classical"} {
		if err := th.Verify(ctx, name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := th.Verify(ctx, "unproved"); err == nil || !strings.Contains(err.Error(), "sorryAx") {
		t.Errorf("unproved: got %v, want a refusal naming sorryAx", err)
	}
}

// Lean prints a name that ends in a prime with the prime inside the quotes, then the closing quote. Each
// such theorem still answers for its own axioms.
func TestTheoremsReadsAPrimedName(t *testing.T) {
	th := &Theorems{Project: "testdata/axioms", Module: "Axioms", Names: []string{"proved'", "unproved'"}}
	ctx := testwait.Context(t)
	if err := th.Verify(ctx, "proved'"); err != nil {
		t.Errorf("proved': %v", err)
	}
	if err := th.Verify(ctx, "unproved'"); err == nil || !strings.Contains(err.Error(), "sorryAx") {
		t.Errorf("unproved': got %v, want a refusal naming sorryAx", err)
	}
}

// Theorems that NewTheorems made for one project share one lake build and one Lean process, and each
// still answers for its own theorems.
func TestNewTheoremsShareOneLoad(t *testing.T) {
	proved := NewTheorems("testdata/axioms", "Axioms", "proved", "classical")
	unproved := NewTheorems("testdata/axioms", "Axioms", "unproved")
	ctx := testwait.Context(t)
	for _, name := range []string{"proved", "classical"} {
		if err := proved.Verify(ctx, name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := unproved.Verify(ctx, "unproved"); err == nil || !strings.Contains(err.Error(), "sorryAx") {
		t.Errorf("unproved: got %v, want a refusal naming sorryAx", err)
	}
	if err := proved.Verify(ctx, "unproved"); err == nil || !strings.Contains(err.Error(), "is not one of") {
		t.Errorf("proved answered for another Theorems' name: %v", err)
	}
	if proved.batch != unproved.batch || proved.batch.found.names == nil {
		t.Fatal("the two Theorems did not share one load")
	}
}

// Where Built holds, a Theorems reads the project's builds and starts no Lake: with lean alone on
// PATH it still answers for each theorem, and still refuses one that rests on sorryAx. The same
// PATH fails without LEGION_LEAN_BUILT, and with it naming another project, as the lake build then
// finds no lake: so the PATH does bite, and the variable covers the project it names alone.
func TestTheoremsReadABuiltProjectWithoutLake(t *testing.T) {
	// Built first, as each module's lean_module action builds it.
	t.Setenv("LEGION_LEAN_BUILT", "")
	ctx := testwait.Context(t)
	built := &Theorems{Project: "testdata/axioms", Module: "Axioms", Names: []string{"proved"}}
	if err := built.Verify(ctx, "proved"); err != nil {
		t.Fatal(err)
	}
	project, err := filepath.Abs("testdata/axioms")
	if err != nil {
		t.Fatal(err)
	}
	lean, err := exec.LookPath("lean")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.Symlink(lean, filepath.Join(bin, "lean")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if _, err := exec.LookPath("lake"); err == nil {
		t.Fatal("lake is still on PATH, so this test cannot show that no Lake starts")
	}

	for _, named := range []string{"", t.TempDir()} {
		t.Setenv("LEGION_LEAN_BUILT", named)
		control := &Theorems{Project: "testdata/axioms", Module: "Axioms", Names: []string{"proved"}}
		if err := control.Verify(ctx, "proved"); err == nil || !strings.Contains(err.Error(), "lake build") {
			t.Fatalf("LEGION_LEAN_BUILT=%q, no lake on PATH: got %v, want the lake build to fail", named, err)
		}
	}

	t.Setenv("LEGION_LEAN_BUILT", project)
	th := &Theorems{Project: "testdata/axioms", Module: "Axioms", Names: []string{"proved", "unproved"}}
	if err := th.Verify(ctx, "proved"); err != nil {
		t.Errorf("proved: %v", err)
	}
	if err := th.Verify(ctx, "unproved"); err == nil || !strings.Contains(err.Error(), "sorryAx") {
		t.Errorf("unproved: got %v, want a refusal naming sorryAx", err)
	}

	// A build the named project lacks is built, not read as missing: with Axioms.olean moved
	// aside, the check runs lake build, which finds no lake here.
	olean := filepath.Join(project, ".lake", "build", "lib", "lean", "Axioms.olean")
	if err := os.Rename(olean, olean+".aside"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Rename(olean+".aside", olean) })
	missing := &Theorems{Project: "testdata/axioms", Module: "Axioms", Names: []string{"proved"}}
	if err := missing.Verify(ctx, "proved"); err == nil || !strings.Contains(err.Error(), "lake build") {
		t.Errorf("Axioms.olean missing: got %v, want the check to run lake build", err)
	}
}

// unbuilt follows a module's imports through the project and finds the first module whose .olean
// the project lacks; a module with no source there is the toolchain's.
func TestUnbuiltFollowsImports(t *testing.T) {
	dir := t.TempDir()
	write := func(path, content string) {
		t.Helper()
		path = filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("P/A.lean", "-- a comment\nimport P.B\nimport Init.Data\n\n/-! doc -/\nimport P.Nope\n")
	write("P/B.lean", "import P.C\n")
	write("P/C.lean", "\n")
	write(".lake/build/lib/lean/P/A.olean", "")
	write(".lake/build/lib/lean/P/B.olean", "")
	if got, err := unbuilt(dir, []string{"P.A"}); err != nil || got != "P.C" {
		t.Fatalf("unbuilt = %q, %v; want P.C, which P.B imports and the project has no build of", got, err)
	}
	write(".lake/build/lib/lean/P/C.olean", "")
	if got, err := unbuilt(dir, []string{"P.A"}); err != nil || got != "" {
		t.Fatalf("unbuilt = %q, %v; want none: P.Nope follows the header, and Init.Data is the toolchain's", got, err)
	}
}
