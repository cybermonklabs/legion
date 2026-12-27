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
		"AgentSession.stopInv", "AgentSession.stopAfterWork", "AgentSession.refusedStopRetries",
		"AgentSession.noStaleEvidence", "AgentSession.noWorkWhileStopping", "AgentSession.noCompactWhileStopping",
		"AgentSession.inputStartsIdleSession", "AgentSession.continuesAfterStop",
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
	theoremRe   = regexp.MustCompile(`^(?:@\[[^\]]*\]\s*)*((?:(?:private|protected|nonrec|noncomputable)\s+)*)theorem\s+(\S+)`)
	testFuncRe  = regexp.MustCompile(`(?m)^func (Test\w+)\(t \*testing\.T\)`)
)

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
		names = append(names, f.Test)
		if f.Kind == "lean" {
			names = append(names, f.ValidTest)
		}
	}
	return slices.Compact(slices.Sorted(slices.Values(names)))
}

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
		if fn, _, _ := strings.Cut(name, "/"); !slices.Contains(funcs, fn) {
			t.Errorf("%s names the test %s, and this package declares no such function", entryFile, name)
		}
	}
	if slices.Contains(funcs, "TestNoSuchFunctionExists") {
		t.Fatal("the control name is a test function of this package, so the check cannot fail")
	}
	if !t.Failed() {
		t.Logf("%d tests named by the entry, all declared among %d test functions; the control name is caught",
			len(named), len(funcs))
	}
}

const lemmaNamespace = "AgentSession.Lemmas."

var lemmaDir = filepath.Join(copyDir, "AgentSession", "Proofs", "Lemmas")

func declared(t *testing.T) (theorems, lemmas, misplaced, sorries []string) {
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
				name := strings.Join(append(slices.Clone(namespaces), m[2]), ".")
				switch {
				case !strings.HasPrefix(name, lemmaNamespace):
					theorems = append(theorems, name)
				case filepath.Dir(path) == lemmaDir:
					lemmas = append(lemmas, name)
				default:
					misplaced = append(misplaced, path+": "+name)
				}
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
	return theorems, lemmas, misplaced, sorries
}

func TestCopyHoldsNoSorryAndRegistersEveryTheorem(t *testing.T) {
	theorems, lemmas, misplaced, sorries := declared(t)
	for _, entry := range misplaced {
		t.Errorf("%s: a theorem in %s outside %s", entry, lemmaNamespace, lemmaDir)
	}
	if len(lemmas) == 0 {
		t.Errorf("UNKNOWN: %s holds no shared lemma, so the namespace rule was not exercised", lemmaDir)
	}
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
		if strings.HasPrefix(name, lemmaNamespace) {
			t.Errorf("%s registers the shared lemma %s as a theorem", entryFile, name)
		} else if !slices.Contains(theorems, name) {
			t.Errorf("%s registers %s, and the copy declares no such theorem", entryFile, name)
		}
	}
	if !t.Failed() {
		t.Logf("%d theorems declared and registered, no sorry", len(theorems))
	}
}
