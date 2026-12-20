//go:build leancopy && cgo

package leanlink

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheoremsRefusesAnAxiomOutsideTheThree(t *testing.T) {
	th := &Theorems{Project: "testdata/axioms", Module: "Axioms", Names: []string{"proved", "classical", "unproved"}}
	for _, name := range []string{"proved", "classical"} {
		if err := th.Verify(name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := th.Verify("unproved"); err == nil || !strings.Contains(err.Error(), "sorryAx") {
		t.Errorf("unproved: got %v, want a refusal naming sorryAx", err)
	}
}

// Lean prints a name that ends in a prime with the prime inside the quotes, then the closing quote. Each
// such theorem still answers for its own axioms.
func TestTheoremsReadsAPrimedName(t *testing.T) {
	th := &Theorems{Project: "testdata/axioms", Module: "Axioms", Names: []string{"proved'", "unproved'"}}
	if err := th.Verify("proved'"); err != nil {
		t.Errorf("proved': %v", err)
	}
	if err := th.Verify("unproved'"); err == nil || !strings.Contains(err.Error(), "sorryAx") {
		t.Errorf("unproved': got %v, want a refusal naming sorryAx", err)
	}
}

// Theorems that NewTheorems made for one project share one lake build and one Lean process, and each
// still answers for its own theorems.
func TestNewTheoremsShareOneLoad(t *testing.T) {
	proved := NewTheorems("testdata/axioms", "Axioms", "proved", "classical")
	unproved := NewTheorems("testdata/axioms", "Axioms", "unproved")
	for _, name := range []string{"proved", "classical"} {
		if err := proved.Verify(name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := unproved.Verify("unproved"); err == nil || !strings.Contains(err.Error(), "sorryAx") {
		t.Errorf("unproved: got %v, want a refusal naming sorryAx", err)
	}
	if err := proved.Verify("unproved"); err == nil || !strings.Contains(err.Error(), "is not one of") {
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
	built := &Theorems{Project: "testdata/axioms", Module: "Axioms", Names: []string{"proved"}}
	if err := built.Verify("proved"); err != nil {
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
		if err := control.Verify("proved"); err == nil || !strings.Contains(err.Error(), "lake build") {
			t.Fatalf("LEGION_LEAN_BUILT=%q, no lake on PATH: got %v, want the lake build to fail", named, err)
		}
	}

	t.Setenv("LEGION_LEAN_BUILT", project)
	th := &Theorems{Project: "testdata/axioms", Module: "Axioms", Names: []string{"proved", "unproved"}}
	if err := th.Verify("proved"); err != nil {
		t.Errorf("proved: %v", err)
	}
	if err := th.Verify("unproved"); err == nil || !strings.Contains(err.Error(), "sorryAx") {
		t.Errorf("unproved: got %v, want a refusal naming sorryAx", err)
	}
}
