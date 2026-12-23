package leancopy_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The copy's files and its entry, from this package's directory.
var (
	copyDir   = filepath.Join("..", "lean", "Cores")
	entryFile = filepath.Join("..", "lean", "entries", "step-agentsession.json")
)

func TestRegistryListsEveryTheorem(t *testing.T) {
	path := os.Getenv("LEGION_LEAN_REGISTRY")
	if path == "" {
		path = entryFile
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var entry struct {
		Theorems []struct {
			Name string `json:"name"`
		} `json:"theorems"`
	}
	if err := json.Unmarshal(data, &entry); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	want := []string{
		"AgentSession.noSecondRun", "AgentSession.noEffectAfterLeaseLost", "AgentSession.checkpointKeepsPairs",
		"AgentSession.cancelKillsRunning", "AgentSession.ackAfterCommit", "AgentSession.noStaleWrite",
		"AgentSession.endsTurnAfterAllResults", "AgentSession.limitKillsRunning", "AgentSession.noLostInput",
		"AgentSession.state_get_put", "AgentSession.event_get_put", "AgentSession.effect_get_put",
		"Codec.decode_encode", "Codec.getCount_putCount", "Codec.getU64_putU64", "Codec.getList_put",
		"Codec.int64_get_put", "Codec.bool_get_put", "Codec.string_get_put", "Codec.list_get_put",
	}
	counts := make(map[string]int, len(entry.Theorems))
	for _, th := range entry.Theorems {
		counts[th.Name]++
	}
	for _, full := range want {
		name := strings.TrimPrefix(full, "AgentSession.")
		switch counts[full] {
		case 0:
			t.Errorf("a listed theorem is not registered: %s", name)
		case 1:
		default:
			t.Errorf("a listed theorem is registered more than once: %s", name)
		}
		delete(counts, full)
	}
	for name := range counts {
		t.Errorf("an unlisted theorem is registered: %s", name)
	}
}

var (
	sorryWord   = regexp.MustCompile(`\bsorry\b`)
	namespaceRe = regexp.MustCompile(`^namespace\s+(\S+)`)
	endRe       = regexp.MustCompile(`^end\s+(\S+)`)
	// A theorem line: attributes, then modifiers (group 1), then the name (group 2).
	theoremRe = regexp.MustCompile(`^(?:@\[[^\]]*\]\s*)*((?:(?:private|protected|nonrec|noncomputable)\s+)*)theorem\s+(\S+)`)
	// A Go test function: its name is group 1.
	testFuncRe = regexp.MustCompile(`(?m)^func (Test\w+)\(t \*testing\.T\)`)
)

// registered is each theorem name the entry registers: its theorems, and each planted fault's
// witness and control.
func registered(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(entryFile)
	if err != nil {
		t.Fatal(err)
	}
	var entry struct {
		Theorems []struct {
			Name string `json:"name"`
		} `json:"theorems"`
		Faults []struct {
			Kind    string `json:"kind"`
			Witness string `json:"witness"`
			Valid   string `json:"valid"`
		} `json:"faults"`
	}
	if err := json.Unmarshal(data, &entry); err != nil {
		t.Fatalf("%s: %v", entryFile, err)
	}
	var names []string
	for _, th := range entry.Theorems {
		names = append(names, th.Name)
	}
	for _, f := range entry.Faults {
		if f.Kind == "lean" {
			names = append(names, f.Witness, f.Valid)
		}
	}
	return names
}

// namedTests is every Go test the entry names: the test of each theorem, and the witness and
// control tests of each planted fault. `leancores verdict` passes a named test only on a pass
// event of its own, so a name no test function carries fails the entry's gate in CI.
func namedTests(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(entryFile)
	if err != nil {
		t.Fatal(err)
	}
	var entry struct {
		Theorems []struct {
			Test string `json:"test"`
		} `json:"theorems"`
		Faults []struct {
			Kind      string `json:"kind"`
			Test      string `json:"test"`
			ValidTest string `json:"valid_test"`
		} `json:"faults"`
	}
	if err := json.Unmarshal(data, &entry); err != nil {
		t.Fatalf("%s: %v", entryFile, err)
	}
	var names []string
	for _, th := range entry.Theorems {
		names = append(names, th.Test)
	}
	for _, f := range entry.Faults {
		// A Go fault's own test refutes it; only a Lean fault has a separate control test.
		names = append(names, f.Test)
		if f.Kind == "lean" {
			names = append(names, f.ValidTest)
		}
	}
	return slices.Compact(slices.Sorted(slices.Values(names)))
}

// testFuncs is every test function this package's files declare.
func testFuncs(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range testFuncRe.FindAllStringSubmatch(string(data), -1) {
			names = append(names, m[1])
		}
	}
	return names
}

// Every test the entry names is a test function of this package. The same check fails on an entry
// that names a test nobody wrote.
func TestEntryNamesOnlyTestsThatExist(t *testing.T) {
	funcs := testFuncs(t)
	if len(funcs) == 0 {
		t.Fatal("UNKNOWN: no test function was found in this package, so the check saw nothing")
	}
	named := namedTests(t)
	if len(named) == 0 {
		t.Fatalf("UNKNOWN: %s names no test, so the check saw nothing", entryFile)
	}
	for _, name := range named {
		if name == "" {
			t.Errorf("%s has a theorem or fault with no test name", entryFile)
			continue
		}
		// A name may address a subtest; the function is the part before the first slash.
		if fn, _, _ := strings.Cut(name, "/"); !slices.Contains(funcs, fn) {
			t.Errorf("%s names the test %s, and this package declares no such function", entryFile, name)
		}
	}
	// The control: a name nobody wrote must be caught by the same comparison.
	if slices.Contains(funcs, "TestNoSuchFunctionExists") {
		t.Fatal("the control name is a test function of this package, so the check cannot fail")
	}
	if !t.Failed() {
		t.Logf("%d tests named by the entry, all declared among %d test functions; the control name is caught",
			len(named), len(funcs))
	}
}

// declared is each theorem the copy's files declare, by its full name, and each file that holds
// sorry. A private theorem is a lemma of its module: it is no claim of its own, and the axioms check
// of each registered theorem that uses it covers it.
func declared(t *testing.T) (theorems []string, sorries []string) {
	t.Helper()
	files := 0
	err := filepath.WalkDir(copyDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(path) != ".lean" {
			return err
		}
		files++
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if sorryWord.Match(src) {
			sorries = append(sorries, path)
		}
		var namespaces []string
		for line := range strings.Lines(string(src)) {
			line = strings.TrimSpace(line)
			if m := namespaceRe.FindStringSubmatch(line); m != nil {
				namespaces = append(namespaces, m[1])
			} else if m := endRe.FindStringSubmatch(line); m != nil && len(namespaces) > 0 &&
				namespaces[len(namespaces)-1] == m[1] {
				namespaces = namespaces[:len(namespaces)-1]
			} else if m := theoremRe.FindStringSubmatch(line); m != nil && !strings.Contains(m[1], "private") {
				theorems = append(theorems, strings.Join(append(slices.Clone(namespaces), m[2]), "."))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files == 0 {
		t.Fatalf("UNKNOWN: %s holds no .lean file, so nothing was checked", copyDir)
	}
	return theorems, sorries
}

// The Lean copy holds no sorry, every theorem it declares is registered in its entry (so its
// TestLean_ test holds it to Lean's standard axioms), and every registered name is declared.
func TestCopyHoldsNoSorryAndRegistersEveryTheorem(t *testing.T) {
	theorems, sorries := declared(t)
	for _, file := range sorries {
		t.Errorf("%s holds sorry", file)
	}
	names := registered(t)
	for _, th := range theorems {
		if !slices.Contains(names, th) {
			t.Errorf("the copy declares the theorem %s, and %s does not register it", th, entryFile)
		}
	}
	for _, name := range names {
		if !slices.Contains(theorems, name) {
			t.Errorf("%s registers %s, and the copy declares no such theorem", entryFile, name)
		}
	}
	if !t.Failed() {
		t.Logf("%d theorems declared and registered, no sorry", len(theorems))
	}
}
