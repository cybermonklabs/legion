//go:build leancopy && cgo

package leanlink

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
)

// The axioms a theorem of a copy may rest on: Lean's three standard axioms.
var standardAxioms = []string{"propext", "Classical.choice", "Quot.sound"}

var axiomsLine = regexp.MustCompile(`'([^']+)' (?:depends on axioms: \[([^\]]*)\]|does not depend on any axioms)`)

// Theorems are the theorems of one Lean module of a copy, each with a Go test TestLean_<theorem>
// that Check runs. The first Check builds the module with lake build and prints the axioms of every
// theorem in one Lean process; each Check then reads its own.
type Theorems struct {
	// Project is the Lake project's directory, relative to the test's package directory.
	Project string
	Module  string
	Names   []string

	once   sync.Once
	err    error
	axioms map[string][]string
}

func (th *Theorems) load() {
	dir, err := filepath.Abs(th.Project)
	if err != nil {
		th.err = err
		return
	}
	build := exec.Command("lake", "build", th.Module)
	build.Dir = dir
	if out, err := build.CombinedOutput(); err != nil {
		th.err = fmt.Errorf("lake build %s: %w\n%s", th.Module, err, out)
		return
	}
	var src strings.Builder
	fmt.Fprintf(&src, "import %s\n", th.Module)
	for _, name := range th.Names {
		fmt.Fprintf(&src, "#print axioms %s\n", name)
	}
	print := exec.Command("lake", "env", "lean", "--stdin")
	print.Dir = dir
	print.Stdin = strings.NewReader(src.String())
	out, err := print.CombinedOutput()
	if err != nil {
		th.err = fmt.Errorf("#print axioms of %s: %w\n%s", th.Module, err, out)
		return
	}
	th.axioms = map[string][]string{}
	for _, m := range axiomsLine.FindAllStringSubmatch(string(out), -1) {
		var axioms []string
		for _, axiom := range strings.Split(m[2], ",") {
			if axiom = strings.TrimSpace(axiom); axiom != "" {
				axioms = append(axioms, axiom)
			}
		}
		th.axioms[m[1]] = axioms
	}
}

// Verify is nil when the theorem name, one of Names, builds and rests only on Lean's three standard
// axioms.
func (th *Theorems) Verify(name string) error {
	if !slices.Contains(th.Names, name) {
		return fmt.Errorf("%s is not one of the theorems of %s", name, th.Module)
	}
	th.once.Do(th.load)
	if th.err != nil {
		return th.err
	}
	axioms, ok := th.axioms[name]
	if !ok {
		return fmt.Errorf("#print axioms printed no line for %s", name)
	}
	for _, axiom := range axioms {
		if !slices.Contains(standardAxioms, axiom) {
			return fmt.Errorf("%s rests on %s, which is not one of %v", name, axiom, standardAxioms)
		}
	}
	return nil
}

// Check fails t unless Verify passes.
func (th *Theorems) Check(t *testing.T, name string) {
	t.Helper()
	if err := th.Verify(name); err != nil {
		t.Fatal(err)
	}
}
