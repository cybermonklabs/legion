package main

import (
	"bytes"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

// The paths of a fixture repository, from its root.
const (
	dispatchDir = tables.EnvoyTree + "/internal/dispatch"
	fixtureLint = tables.EnvoyTree + "/" + lintFile
	fixtureBase = tables.EnvoyTree + "/" + baselineFile
	fixtureMod  = "example.com/fixture"
)

// fixtureMarkers is the fixture's directory of lint package markers, from its root.
var fixtureMarkers = tables.EnvoyTree + "/" + lintPackagesDir

// handLintFile is a lint file with rules and exclusions written by hand before and after each pair
// of markers, and nothing between them, as the lint file is committed.
var handLintFile = `version: "2"
linters:
  default: none
  enable: [depguard, forbidigo]
  settings:
    depguard:
      rules:
        hand-written-before:
          files: ['$all']
          deny:
            - pkg: example.com/forbidden
              desc: written by hand
        ` + rulesSection.begin + `
        ` + rulesSection.end + `
    forbidigo:
      forbid:
        - pattern: ^fmt\.Print
  exclusions:
    rules:
      - path: ^hand\.go$
        linters: [depguard]
        text: ^import 'example\.com/forbidden'
      ` + exclusionsSection.begin + `
      ` + exclusionsSection.end + `
      - path: ^after\.go$
        linters: [forbidigo]
issues:
  max-same-issues: 0
`

// fixture is a repository with dispatch-server.md, packages/envoy/go.mod of the module
// example.com/fixture, the lint file, an empty baseline, no lint package marker, and files added.
func fixture(files map[string]string) map[string]string {
	repo := map[string]string{
		tables.ArchitectureDir + "/dispatch-server.md": "---\ntitle: Dispatch server\n---\nDispatch.\n",
		tables.EnvoyTree + "/go.mod":                   "module " + fixtureMod + "\n\ngo 1.26\n",
		fixtureLint:                                    handLintFile,
		fixtureBase:                                    "",
	}
	for name, data := range files {
		repo[name] = data
	}
	return repo
}

// moduleSpec is one module note of a fixture: its depends_on and its claims.
type moduleSpec struct {
	deps   []string
	claims []string
}

// moduleRepo is a fixture repository with the module notes and the files.
func moduleRepo(modules map[string]*moduleSpec, files map[string]string) map[string]string {
	repo := fixture(files)
	maps.Copy(repo, moduleNotes(modules))
	return repo
}

// moduleNotes are the module notes' files alone, to write over a fixture's notes.
func moduleNotes(modules map[string]*moduleSpec) map[string]string {
	notes := map[string]string{}
	for id, m := range modules {
		name, text := moduleNote(id, m.deps, m.claims...)
		notes[name] = text
	}
	return notes
}

// moduleNote is the note dispatch-<id>.md of a module, with its depends_on and claims.
func moduleNote(id string, dependsOn []string, claims ...string) (string, string) {
	return tables.ArchitectureDir + "/dispatch-" + id + ".md", noteText("dispatch-server", dependsOn, claims...)
}

// noteText is a note's file with its parent, depends_on and claims, each depends_on edge a build
// edge.
func noteText(parent string, dependsOn []string, claims ...string) string {
	text := "---\nparent: " + parent + "\n"
	if len(dependsOn) > 0 {
		text += "depends_on: {" + strings.Join(dependsOn, ": build, ") + ": build}\n"
	}
	text += "paths:\n"
	for _, name := range claims {
		text += "  - '" + name + "'\n"
	}
	return text + "---\nA note.\n"
}

// writeRepo writes a fixture repository under a directory of the test's and returns its root.
func writeRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	putFiles(t, root, files)
	return root
}

func putFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, data := range files {
		if err := putFile(root, name, data); err != nil {
			t.Fatal(err)
		}
	}
}

// runCommand runs the command line from the fixture's packages/envoy and returns its exit status
// and its standard error.
func runCommand(t *testing.T, root string, args ...string) (int, string) {
	t.Helper()
	status, _, stderr := runCommandOutput(t, root, args...)
	return status, stderr
}

// runCommandOutput runs the command line from the fixture's packages/envoy and returns its exit
// status, its standard output and its standard error.
func runCommandOutput(t *testing.T, root string, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	status := run(filepath.Join(root, tables.EnvoyTree), args, &stdout, &stderr)
	return status, stdout.String(), stderr.String()
}

// mustWrite runs write in the fixture, fails the test where it fails, and returns the rules that
// lint fills in its copy of the lint file, by name.
func mustWrite(t *testing.T, root string) map[string]rule {
	t.Helper()
	if status, stderr := runCommand(t, root, "write"); status != 0 {
		t.Fatalf("write exits %d: %s", status, stderr)
	}
	rules, _ := readConfig(t, root)
	return rules
}

// mustConfig gives the fixture's lint file with its sections filled as lint fills its copy
// (lintConfigOf over write's model), and fails the test where the model or the fill fails.
func mustConfig(t *testing.T, root string) []byte {
	t.Helper()
	repo, err := findRepository(filepath.Join(root, tables.EnvoyTree))
	if err != nil {
		t.Fatal(err)
	}
	m, err := buildModel(repo)
	if err != nil {
		t.Fatal(err)
	}
	data, err := lintConfigOf(repo, m)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// readConfig reads back the rules, by name, and the depguard exclusions of the lint file that lint
// fills in the fixture (mustConfig).
func readConfig(t *testing.T, root string) (map[string]rule, []exclusion) {
	t.Helper()
	rules, exclusions, err := readLintFile(mustConfig(t, root))
	if err != nil {
		t.Fatal(err)
	}
	return rules, exclusions
}

// outputs returns the bytes of the files that write writes or must leave as they are in the
// fixture, by their names from its root: the lint file, which write leaves as committed, the
// baseline and each file of the marker directory.
func outputs(t *testing.T, root string) map[string]string {
	t.Helper()
	names := []string{fixtureLint, fixtureBase}
	entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(fixtureMarkers)))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	for _, entry := range entries {
		names = append(names, fixtureMarkers+"/"+entry.Name())
	}
	read := map[string]string{}
	for _, name := range names {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		read[name] = string(data)
	}
	return read
}

// listText is the patterns that the fixture's markers hold, sorted, one on each line: the list
// that the markers make.
func listText(t *testing.T, root string) string {
	t.Helper()
	patterns, err := tables.ReadLintPackages(os.DirFS(root))
	if err != nil {
		t.Fatal(err)
	}
	if len(patterns) == 0 {
		return ""
	}
	return strings.Join(patterns, "\n") + "\n"
}

// markerFiles are the fixture's marker files for patterns, by their names from its root, each named
// as write names it.
func markerFiles(t *testing.T, patterns ...string) map[string]string {
	t.Helper()
	files := map[string]string{}
	for _, pattern := range patterns {
		name, err := tables.LintMarker(pattern)
		if err != nil {
			t.Fatal(err)
		}
		files[fixtureMarkers+"/"+name] = pattern + "\n"
	}
	return files
}

// editList replaces the fixture's markers with a marker for each line of edit applied to the list
// that they make (listText).
func editList(t *testing.T, root string, edit func(string) string) {
	t.Helper()
	text := edit(listText(t, root))
	if err := os.RemoveAll(filepath.Join(root, filepath.FromSlash(fixtureMarkers))); err != nil {
		t.Fatal(err)
	}
	putFiles(t, root, markerFiles(t, listPatterns([]byte(text))...))
}

// swapMarkers swaps the bytes of the fixture's first two markers, in their names' order, so that
// each holds the other's pattern.
func swapMarkers(t *testing.T, root string) {
	t.Helper()
	dir := filepath.Join(root, filepath.FromSlash(fixtureMarkers))
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) < 2 {
		t.Fatalf("the fixture's markers are %v, %v; want two at least", entries, err)
	}
	first, second := filepath.Join(dir, entries[0].Name()), filepath.Join(dir, entries[1].Name())
	a, errA := os.ReadFile(first)
	b, errB := os.ReadFile(second)
	if err := errors.Join(errA, errB); err != nil {
		t.Fatal(err)
	}
	putFiles(t, root, map[string]string{
		fixtureMarkers + "/" + entries[0].Name(): string(b),
		fixtureMarkers + "/" + entries[1].Name(): string(a),
	})
}

// listPatterns reads the lines of a text that hold anything, each trimmed: the patterns of a list,
// or a baseline's lines.
func listPatterns(data []byte) []string {
	var patterns []string
	for line := range strings.Lines(string(data)) {
		if line = strings.TrimSpace(line); line != "" {
			patterns = append(patterns, line)
		}
	}
	return patterns
}

// compiled compiles a rule as depguard reads it.
func compiled(t *testing.T, r rule) compiledRule {
	t.Helper()
	c, err := compileRule(r)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// ruleNames gives the names of the rules that start with prefix, sorted.
func ruleNames(rules map[string]rule, prefix string) []string {
	var names []string
	for name := range rules {
		if strings.HasPrefix(name, prefix) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// entriesNaming gives the rules whose deny or allow list holds entry.
func entriesNaming(rules map[string]rule, entry string) []string {
	var names []string
	for name, r := range rules {
		if slices.Contains(r.Deny, entry) || slices.Contains(r.Allow, entry) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}
