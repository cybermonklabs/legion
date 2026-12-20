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
	copyDir   = filepath.Join("..", "..", "lean", "Cores", "AgentSession")
	entryFile = filepath.Join("..", "..", "lean", "entries", "step-agentsession.json")
)

// The eight properties the plan names, each of which the entry must register.
var requiredTheorems = []string{
	"AgentSession.noSecondRun", "AgentSession.noEffectAfterLeaseLost", "AgentSession.checkpointKeepsPairs",
	"AgentSession.cancelKillsRunning", "AgentSession.ackAfterCommit", "AgentSession.noStaleWrite",
	"AgentSession.endsTurnAfterAllResults", "AgentSession.limitKillsRunning",
	"AgentSession.noLostInput",
}

var (
	sorryWord   = regexp.MustCompile(`\bsorry\b`)
	namespaceRe = regexp.MustCompile(`^namespace\s+(\S+)`)
	endRe       = regexp.MustCompile(`^end\s+(\S+)`)
	// A theorem line: attributes, then modifiers (group 1), then the name (group 2).
	theoremRe = regexp.MustCompile(`^(?:@\[[^\]]*\]\s*)*((?:(?:private|protected|nonrec|noncomputable)\s+)*)theorem\s+(\S+)`)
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
// TestLean_ test holds it to Lean's standard axioms), each registered name is declared, and the
// six properties are among them.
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
	for _, name := range requiredTheorems {
		if !slices.Contains(names, name) {
			t.Errorf("%s does not register %s", entryFile, name)
		}
	}
	if !t.Failed() {
		t.Logf("%d theorems declared and registered, no sorry", len(theorems))
	}
}
