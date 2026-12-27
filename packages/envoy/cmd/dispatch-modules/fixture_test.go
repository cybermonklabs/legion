package main

import (
	"bytes"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

const (
	dispatchDir         = tables.EnvoyTree + "/internal/dispatch"
	fixtureLint         = tables.EnvoyTree + "/" + lintTemplateFile
	fixtureBase         = tables.EnvoyTree + "/" + baselineFile
	fixtureMod          = "example.com/fixture"
	fixtureCrossingList = tables.EnvoyTree + "/" + crossingListFile
	fixtureKits         = tables.EnvoyTree + "/" + kitsFile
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
		fixtureCrossingList:                            "",
		fixtureKits:                                    "",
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
	names := []string{fixtureLint, fixtureBase, fixtureCrossingList, fixtureKits}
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

func removeFiles(t *testing.T, root string, names ...string) {
	t.Helper()
	for _, name := range names {
		if err := os.Remove(filepath.Join(root, filepath.FromSlash(name))); err != nil {
			t.Fatal(err)
		}
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			full := filepath.Join(root, filepath.FromSlash(dir))
			if entries, err := os.ReadDir(full); err != nil || len(entries) > 0 {
				break
			}
			if err := os.Remove(full); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "GIT_") }),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=Moves test", "GIT_AUTHOR_EMAIL=moves@example.com",
		"GIT_COMMITTER_NAME=Moves test", "GIT_COMMITTER_EMAIL=moves@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func claimPath(rel string) string { return dispatchDir + "/" + rel }

func carryModules() map[string]*moduleSpec {
	return map[string]*moduleSpec{
		"lib":      {nil, []string{claimPath("text"), tables.EnvoyTree + "/cmd/dispatch"}},
		"platform": {[]string{"dispatch-lib"}, []string{claimPath("outbox")}},
		"projects": {[]string{"dispatch-lib", "dispatch-platform"}, []string{claimPath("access")}},
		"identity": {[]string{"dispatch-lib", "dispatch-platform", "dispatch-projects"}, []string{claimPath("identity")}},
		"graph":    {[]string{"dispatch-lib", "dispatch-platform", "dispatch-projects"}, []string{claimPath("graphstore"), tables.WireRoot + "/graph"}},
		"asks":     {[]string{"dispatch-lib", "dispatch-platform", "dispatch-graph"}, []string{claimPath("asks")}},
		"deploys": {[]string{"dispatch-lib", "dispatch-platform"},
			[]string{claimPath("delivery"), tables.EnvoyTree + "/internal/cistore/reader.go", tables.EnvoyTree + "/internal/sharedpiece/part.go"}},
		"model": {[]string{"dispatch-lib"}, []string{claimPath("model")}},
		"api": {[]string{"dispatch-model", "dispatch-lib", "dispatch-platform", "dispatch-projects", "dispatch-identity", "dispatch-graph", "dispatch-asks", "dispatch-deploys"},
			[]string{claimPath("api")}},
	}
}

func carryFiles() map[string]string {
	return map[string]string{
		claimPath("text/text.go"):                            "package text\n",
		tables.EnvoyTree + "/cmd/dispatch/main.go":           "package main\n",
		claimPath("outbox/outbox.go"):                        "package outbox\n",
		claimPath("access/access.go"):                        "package access\n",
		claimPath("identity/identity.go"):                    "package identity\n",
		claimPath("graphstore/graphstore.go"):                "package graphstore\n",
		claimPath("asks/asks.go"):                            "package asks\n",
		claimPath("delivery/delivery.go"):                    "package delivery\n",
		tables.EnvoyTree + "/internal/cistore/reader.go":     "package cistore\n",
		tables.EnvoyTree + "/internal/cistore/cistore.go":    "package cistore\n",
		tables.EnvoyTree + "/internal/sharedpiece/part.go":   "package sharedpiece\n",
		tables.EnvoyTree + "/internal/sharedpiece/shared.go": "package sharedpiece\n",
		tables.EnvoyTree + "/internal/pglisten/pglisten.go":  "package pglisten\n",
		claimPath("model/model.go"):                          "package model\n",
		claimPath("api/api.go"):                              "package api\n",
	}
}

func carryBase(t *testing.T) string {
	t.Helper()
	root := writeRepo(t, moduleRepo(carryModules(), carryFiles()))
	mustWrite(t, root)
	_, exact := checkBoth(t, root)
	requirePasses(t, exact)
	return root
}

func prepare(t *testing.T, root, destination string) {
	t.Helper()
	putFiles(t, root, map[string]string{destination + "/doc.go": "package " + path.Base(destination) + "\n"})
	mustWrite(t, root)
}

func carry(t *testing.T, root string, put map[string]string, emptied ...string) {
	t.Helper()
	putFiles(t, root, put)
	removeFiles(t, root, emptied...)
}

func sharedPieceCarryHead(t *testing.T) string {
	t.Helper()
	root := carryBase(t)
	prepare(t, root, claimPath("delivery/zzpart"))
	carry(t, root, map[string]string{claimPath("delivery/zzpart/part.go"): "package zzpart\n\nfunc Part() {}\n"},
		tables.EnvoyTree+"/internal/sharedpiece/part.go")
	return root
}

func proofRepo(t *testing.T, modules map[string]*moduleSpec, files map[string]string) string {
	t.Helper()
	root := writeRepo(t, moduleRepo(modules, files))
	gitIn(t, root, "init", "-q")
	return root
}

func holding(lines []string, parts ...string) []string {
	return slices.DeleteFunc(slices.Clone(lines), func(line string) bool {
		return slices.ContainsFunc(parts, func(part string) bool { return !strings.Contains(line, part) })
	})
}
