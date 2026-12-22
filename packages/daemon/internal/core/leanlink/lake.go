//go:build leancopy && cgo

package leanlink

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The axioms a theorem of a copy may rest on: Lean's three standard axioms.
var standardAxioms = []string{"propext", "Classical.choice", "Quot.sound"}

// One line of `#print axioms` per name, which starts with the name in single quotes. The name is read up
// to the first quote followed by " depends" or " does" on its line, so a name that ends in a prime (Lean
// prints the prime, then the closing quote) or one Lean writes as «…» keeps its own text. The axiom list
// may wrap onto later lines.
var axiomsLine = regexp.MustCompile(`(?m)^'(.+?)' (?:depends on axioms: \[([^\]]*)\]|does not depend on any axioms)`)

// Theorems are the theorems of one Lean module of a copy, each with a Go test TestLean_<theorem>
// that Check runs. The first Check builds the module with lake build and prints the axioms of every
// theorem in one Lean process, under that Check's bound; each Check then reads its own. Made with
// NewTheorems, every Theorems of the same project in the test binary shares one lake build and one
// Lean process instead.
type Theorems struct {
	// Project is the Lake project's directory, relative to the test's package directory.
	Project string
	Module  string
	Names   []string

	once  sync.Once
	batch *batch
	found printed
}

// printed is what one Lean process printed: the axioms of each theorem by name, or why it printed
// nothing.
type printed struct {
	err   error
	names map[string][]string
}

type batch struct {
	mu      sync.Mutex
	members []*Theorems
	once    sync.Once
	found   printed
}

var batches sync.Map

// NewTheorems is a Theorems whose first Check loads, in one lake build and one Lean process, every
// Theorems that NewTheorems made for the same project, as package variables are all made before a
// test runs.
func NewTheorems(project, module string, names ...string) *Theorems {
	b, _ := batches.LoadOrStore(project, &batch{})
	th := &Theorems{Project: project, Module: module, Names: names, batch: b.(*batch)}
	th.batch.mu.Lock()
	th.batch.members = append(th.batch.members, th)
	th.batch.mu.Unlock()
	return th
}

// leanSpan is the span of the first Check's bound, which the lake build and the Lean process that
// prints the axioms run under: a run outside Bazel builds every module the batch names from source,
// which takes minutes. Under Bazel the modules are built already, and the run takes seconds.
const leanSpan = testwait.Span(30 * time.Minute)

// printAxioms builds modules with lake build in the Lake project at project, and prints the axioms of
// names in one Lean process that imports them all, each under ctx.
func printAxioms(ctx context.Context, project string, modules, names []string) printed {
	dir, err := filepath.Abs(project)
	if err != nil {
		return printed{err: err}
	}
	build := lake(ctx, dir, append([]string{"build"}, modules...)...)
	if out, err := build.CombinedOutput(); err != nil {
		return printed{err: fmt.Errorf("lake build %s: %w\n%s", strings.Join(modules, " "), err, out)}
	}
	var src strings.Builder
	for _, module := range modules {
		fmt.Fprintf(&src, "import %s\n", module)
	}
	for _, name := range names {
		fmt.Fprintf(&src, "#print axioms %s\n", name)
	}
	print := lake(ctx, dir, "env", "lean", "--stdin")
	print.Stdin = strings.NewReader(src.String())
	out, err := print.CombinedOutput()
	if err != nil {
		return printed{err: fmt.Errorf("#print axioms of %s: %w\n%s", strings.Join(modules, " "), err, out)}
	}
	found := printed{names: map[string][]string{}}
	for _, m := range axiomsLine.FindAllStringSubmatch(string(out), -1) {
		var list []string
		for _, axiom := range strings.Split(m[2], ",") {
			if axiom = strings.TrimSpace(axiom); axiom != "" {
				list = append(list, axiom)
			}
		}
		found.names[m[1]] = list
	}
	return found
}

// lake is the lake command args in the Lake project at dir, under ctx. It leads a process group of
// its own, and when ctx ends the whole group is killed, so no lean process lake started outlives
// it; one that still holds the output then is cut off a second later (WaitDelay), so the wait ends
// too.
func lake(ctx context.Context, dir string, args ...string) *exec.Cmd {
	command := exec.CommandContext(ctx, "lake", args...)
	command.Dir = dir
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error { return syscall.Kill(-command.Process.Pid, syscall.SIGKILL) }
	command.WaitDelay = time.Second
	return command
}

// printed is what the Lean process printed for th, run under ctx by the first call that asks for
// it; a later call waits for that run and reads what it printed.
func (th *Theorems) printed(ctx context.Context) printed {
	if th.batch == nil {
		th.once.Do(func() { th.found = printAxioms(ctx, th.Project, []string{th.Module}, th.Names) })
		return th.found
	}
	b := th.batch
	b.once.Do(func() {
		b.mu.Lock()
		var modules, names []string
		for _, member := range b.members {
			if !slices.Contains(modules, member.Module) {
				modules = append(modules, member.Module)
			}
			names = append(names, member.Names...)
		}
		b.mu.Unlock()
		b.found = printAxioms(ctx, th.Project, modules, names)
	})
	return b.found
}

// Verify is nil when the theorem name, one of Names, builds and rests only on Lean's three standard
// axioms. The first Verify of the Theorems, or of its batch, builds and prints under ctx.
func (th *Theorems) Verify(ctx context.Context, name string) error {
	if !slices.Contains(th.Names, name) {
		return fmt.Errorf("%s is not one of the theorems of %s", name, th.Module)
	}
	found := th.printed(ctx)
	if found.err != nil {
		return found.err
	}
	axioms, ok := found.names[name]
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

// Check fails t unless Verify passes, under testwait.Context with leanSpan.
func (th *Theorems) Check(t *testing.T, name string) {
	t.Helper()
	if err := th.Verify(testwait.Context(t, leanSpan), name); err != nil {
		t.Fatal(err)
	}
}
