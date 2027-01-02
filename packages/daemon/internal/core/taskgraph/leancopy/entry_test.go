package leancopy_test

import (
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const project = "../lean"

type leanEntry struct {
	Theorems []struct{ Name, Module, Test string }
	Faults   []struct {
		Kind, Module, Refutes, Witness, Test, Valid string
		ValidTest                                   string `json:"valid_test"`
	}
}

type leanTheorem struct{ module, test string }

func readEntry(t *testing.T) leanEntry {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(project, "entries", "step-taskgraph.json"))
	if err != nil {
		t.Fatal(err)
	}
	var entry leanEntry
	if err := json.Unmarshal(data, &entry); err != nil {
		t.Fatal(err)
	}
	return entry
}

func (e leanEntry) theorems() map[string]leanTheorem {
	named := make(map[string]leanTheorem)
	for _, theorem := range e.Theorems {
		named[theorem.Name] = leanTheorem{theorem.Module, theorem.Test}
	}
	for _, fault := range e.Faults {
		if fault.Kind == "lean" {
			named[fault.Witness] = leanTheorem{fault.Module, fault.Test}
			named[fault.Valid] = leanTheorem{fault.Module, fault.ValidTest}
		}
	}
	return named
}

var (
	namespaceLine = regexp.MustCompile(`(?m)^namespace (\S+)`)
	theoremLine   = regexp.MustCompile(`(?m)^(?:@\[[^\]]*\]\s*)*((?:(?:private|protected|nonrec|noncomputable)\s+)*)theorem\s+(\S+)`)
	unproved      = regexp.MustCompile(`\b(sorry|axiom|native_decide)\b`)
)

// The entry names each public theorem of the Lean project and no other, under the test TestLean
// runs it as, and each theorem about Decide is broken by a planted fault.
func TestEntryNamesEveryTheorem(t *testing.T) {
	entry := readEntry(t)
	declared := make(map[string]string)
	err := filepath.WalkDir(filepath.Join(project, "Cores"), func(file string, d fs.DirEntry, err error) error {
		if err != nil || filepath.Ext(file) != ".lean" {
			return err
		}
		src, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(project, file)
		if err != nil {
			return err
		}
		module := strings.ReplaceAll(strings.TrimSuffix(filepath.ToSlash(rel), ".lean"), "/", ".")
		if found := unproved.Find(src); found != nil {
			t.Errorf("%s uses %s", rel, found)
		}
		namespace := namespaceLine.FindSubmatch(src)
		for _, theorem := range theoremLine.FindAllSubmatch(src, -1) {
			if strings.Contains(string(theorem[1]), "private") {
				continue
			}
			if namespace == nil {
				t.Errorf("%s declares %s outside a namespace", rel, theorem[2])
				continue
			}
			declared[string(namespace[1])+"."+string(theorem[2])] = module
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	named := entry.theorems()
	for _, name := range slices.Sorted(maps.Keys(declared)) {
		want := leanTheorem{declared[name], "TestLean/" + strings.TrimPrefix(name, "TaskGraph.")}
		if got := named[name]; got != want {
			t.Errorf("the entry has %+v for %s, want %+v", got, name, want)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(named)) {
		if declared[name] == "" {
			t.Errorf("the entry names %s, and no Lean file declares it", name)
		}
	}
	broken := make(map[string]bool)
	for _, fault := range entry.Faults {
		if fault.Kind != "lean" {
			continue
		}
		broken[fault.Refutes] = true
		if want := "TaskGraph." + strings.TrimPrefix(fault.Witness[strings.LastIndex(fault.Witness, ".")+1:], "breaks_"); fault.Refutes != want {
			t.Errorf("%s refutes %s, and the entry says %s", fault.Witness, want, fault.Refutes)
		}
	}
	for _, theorem := range entry.Theorems {
		if !broken[theorem.Name] {
			t.Errorf("no planted fault breaks %s", theorem.Name)
		}
	}
}
