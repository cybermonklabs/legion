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

const (
	dispatchDir = tables.EnvoyTree + "/internal/dispatch"
	fixtureLint = tables.EnvoyTree + "/" + lintTemplateFile
	fixtureBase = tables.EnvoyTree + "/" + baselineFile
	fixtureMod  = "example.com/fixture"
)

var fixtureMarkers = tables.EnvoyTree + "/" + lintPackagesDir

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

type moduleSpec struct {
	deps   []string
	claims []string
}

func moduleRepo(modules map[string]*moduleSpec, files map[string]string) map[string]string {
	repo := fixture(files)
	maps.Copy(repo, moduleNotes(modules))
	return repo
}

func moduleNotes(modules map[string]*moduleSpec) map[string]string {
	notes := map[string]string{}
	for id, m := range modules {
		name, text := moduleNote(id, m.deps, m.claims...)
		notes[name] = text
	}
	return notes
}

func moduleNote(id string, dependsOn []string, claims ...string) (string, string) {
	return tables.ArchitectureDir + "/dispatch-" + id + ".md", noteText("dispatch-server", dependsOn, claims...)
}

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

func runCommand(t *testing.T, root string, args ...string) (int, string) {
	t.Helper()
	status, _, stderr := runCommandOutput(t, root, args...)
	return status, stderr
}

func runCommandOutput(t *testing.T, root string, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	status := run(filepath.Join(root, tables.EnvoyTree), args, &stdout, &stderr)
	return status, stdout.String(), stderr.String()
}

func mustWrite(t *testing.T, root string) map[string]rule {
	t.Helper()
	if status, stderr := runCommand(t, root, "write"); status != 0 {
		t.Fatalf("write exits %d: %s", status, stderr)
	}
	rules, _ := readConfig(t, root)
	return rules
}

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

func readConfig(t *testing.T, root string) (map[string]rule, []exclusion) {
	t.Helper()
	rules, exclusions, err := readLintFile(mustConfig(t, root))
	if err != nil {
		t.Fatal(err)
	}
	return rules, exclusions
}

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

func editList(t *testing.T, root string, edit func(string) string) {
	t.Helper()
	text := edit(listText(t, root))
	if err := os.RemoveAll(filepath.Join(root, filepath.FromSlash(fixtureMarkers))); err != nil {
		t.Fatal(err)
	}
	putFiles(t, root, markerFiles(t, listPatterns([]byte(text))...))
}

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

func listPatterns(data []byte) []string {
	var patterns []string
	for line := range strings.Lines(string(data)) {
		if line = strings.TrimSpace(line); line != "" {
			patterns = append(patterns, line)
		}
	}
	return patterns
}

func compiled(t *testing.T, r rule) compiledRule {
	t.Helper()
	c, err := compileRule(r)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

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
