package main

import (
	"io/fs"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

// The crossing rules hold the line between Dispatch's code and the code that stays in
// packages/envoy, in both directions and over test files too: dispatch-reaches-envoy-through-
// public-packages and dispatch-cipher-published-only over Dispatch's files, and
// dispatch-internal-from-dispatch-only over every other file of packages/envoy, infra/ included.
// write prints them into crossingFile, which a lint run with test files loaded reads, so that the
// module rules' settings in lintFile stay as they are.

// internalDir is packages/envoy/internal, the tree that Go keeps inside this repository's Go
// modules and that the crossing rules divide.
const internalDir = tables.EnvoyTree + "/internal"

// dispatchTrees are the trees under packages/envoy that are Dispatch's code whatever a note claims
// inside them: Dispatch's server, its commands and libraries, and the load test, which move to
// dispatch/ whole; and the code-rule analyzers and the test helpers only Dispatch's code imports,
// which move with it though no note claims them yet. Reading those as Dispatch's before a note
// claims them keeps that claim from turning their imports into new crossing lines, which the
// shrink-only list would refuse. The crossing rules read each that exists as Dispatch's, and its
// packages under internal/ as Dispatch's packages.
var dispatchTrees = []string{
	"internal/dispatch", "cmd/dispatch", "cmd/dispatch-seed", "cmd/dispatch-route-adopt", "cmd/spec-check", "cmd/architecture-check",
	"cmd/merge-window", "cmd/merge-window-replay", "cmd/ci-report", "dispatchblocks", "dispatchbody", "steprecord", "subjectforms",
	"going", "loadtest",
	"cmd/code-rules", "internal/lint", "internal/ordertest", "internal/runnerlog", "internal/stacktest", "internal/testbaseline",
}

// cipherTrees are Cipher's packages, as the crossing rules name them: internal/cipher,
// internal/ciphertoken and internal/cipherclient, each with the tree below it.
var cipherTrees = []string{internalDir + "/cipher", internalDir + "/ciphertoken", internalDir + "/cipherclient"}

// cipherEntries are the list entries of Cipher's packages, in the order of cipherTrees.
func (g *generator) cipherEntries() []string {
	var entries []string
	for _, tree := range cipherTrees {
		entries = append(entries, g.importPath(tree)+"$", g.importPath(tree)+"/")
	}
	return entries
}

// crossingEntry is a claim's files entry for the crossing rules: filesEntry's, and an entry for a
// file or glob claim of test files alone too, since the crossing rules read test files.
func crossingEntry(c tables.ModuleClaim) (string, bool) {
	if _, ok := tables.EnvoyRel(c.Path); !ok {
		return "", false
	}
	switch c.Kind {
	case tables.DirectoryClaim:
		if c.Path == tables.WireRoot {
			return packageFiles(c.Path), true
		}
		return treeFiles(c.Path), true
	case tables.GlobClaim:
		if !strings.HasSuffix(c.Path, ".go") {
			return "", false
		}
		return "**/" + c.Path, true
	default:
		if !strings.HasSuffix(c.Path, ".go") {
			return "", false
		}
		return "**/" + escapeGlob(c.Path), true
	}
}

// dispatchFiles are the files entries of Dispatch's code: crossingEntry of each module's claims, in
// the order of the modules and of their claims, then the tree of each of dispatchTrees that exists.
// A claim inside a tree keeps its own entry, so that a move map that takes its path out of the tree
// rewrites that entry, as write would write it, in a pull request that runs no write.
func (g *generator) dispatchFiles() []string {
	var files []string
	add := func(entry string) {
		if !slices.Contains(files, entry) {
			files = append(files, entry)
		}
	}
	for _, m := range g.modules {
		for _, c := range g.claims[m] {
			if entry, ok := crossingEntry(c); ok {
				add(entry)
			}
		}
	}
	for _, dir := range g.trees {
		add(treeFiles(dir))
	}
	return files
}

// existingTrees gives the directories of dispatchTrees that exist in fsys, repository-relative, in
// the list's order: what the generator and the policy read as Dispatch's trees.
func existingTrees(fsys fs.FS) []string {
	var dirs []string
	for _, tree := range dispatchTrees {
		dir := tables.EnvoyTree + "/" + tree
		if info, err := fs.Stat(fsys, dir); err == nil && info.IsDir() {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

// heldInternal are Dispatch's importable packages under internal/: each that a module holds, in the
// order of the modules and of their claims, then each of a tree of dispatchTrees, sorted.
func (g *generator) heldInternal() []string {
	var dirs []string
	for _, m := range g.modules {
		for _, dir := range g.held[m] {
			if under(dir, internalDir) {
				dirs = append(dirs, dir)
			}
		}
	}
	for _, dir := range slices.Sorted(maps.Keys(g.importable)) {
		if under(dir, internalDir) && !slices.Contains(dirs, dir) && slices.ContainsFunc(g.trees, func(tree string) bool { return under(dir, tree) }) {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

// reachesRule is dispatch-reaches-envoy-through-public-packages, over Dispatch's files: it denies
// every package under internal/ but those its allow list names, Dispatch's own (heldInternal, one
// exact entry each), each kit of kitsFile that is importable, and Cipher's,
// whose imports dispatch-cipher-published-only decides alone. lax lets each allow entry, longer
// than the deny prefix, win over it, and leaves every import outside internal/ allowed.
func (g *generator) reachesRule() (rule, bool) {
	files := g.dispatchFiles()
	if len(files) == 0 {
		return rule{}, false
	}
	var allow []string
	add := func(entry string) {
		if !slices.Contains(allow, entry) {
			allow = append(allow, entry)
		}
	}
	for _, dir := range g.heldInternal() {
		add(g.importPath(dir) + "$")
	}
	for _, kit := range g.kits {
		if g.importable[kit] {
			add(g.importPath(kit) + "$")
		}
	}
	for _, entry := range g.cipherEntries() {
		add(entry)
	}
	return rule{Name: reachesRule, ListMode: "lax", Files: files, Deny: []string{g.importPath(internalDir) + "/"}, Allow: allow}, true
}

// cipherRule is dispatch-cipher-published-only, over Dispatch's files: it denies Cipher's packages.
func (g *generator) cipherRule() (rule, bool) {
	files := g.dispatchFiles()
	if len(files) == 0 {
		return rule{}, false
	}
	return rule{Name: cipherRule, ListMode: "lax", Files: files, Deny: g.cipherEntries()}, true
}

// stayRule is dispatch-internal-from-dispatch-only, over every Go file of packages/envoy but
// Dispatch's: it denies each of Dispatch's importable packages under internal/ (heldInternal), one
// exact entry each. rules drops it where it denies none.
func (g *generator) stayRule() (rule, bool) {
	var deny []string
	for _, dir := range g.heldInternal() {
		deny = append(deny, g.importPath(dir)+"$")
	}
	files := []string{treeFiles(tables.EnvoyTree)}
	for _, entry := range g.dispatchFiles() {
		files = append(files, "!"+entry)
	}
	return rule{Name: stayRule, ListMode: "lax", Files: files, Deny: deny}, true
}

// crossingFiles gives every Go file that the crossing rules decide, sorted: each .go file under
// packages/envoy, test files and the module infra among them, but a file whose name starts with .
// or _, which go/build leaves out, and the files under testdata and under a directory whose name
// starts with ., which no import path can name. A directory whose name starts with _ is walked:
// go's ... wildcard leaves it out, so the lint never loads it, but a file that imports its package
// by path builds it. It reads no build constraint, so a file that only a tag no lint run sets
// builds, such as odatrace or race, is decided all the same.
func crossingFiles(fsys fs.FS) ([]string, error) {
	var files []string
	err := fs.WalkDir(fsys, tables.EnvoyTree, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		base := entry.Name()
		switch {
		case entry.IsDir() && name != tables.EnvoyTree && (strings.HasPrefix(base, ".") || base == "testdata"):
			return fs.SkipDir
		case !entry.IsDir() && strings.HasSuffix(base, ".go") && !strings.HasPrefix(base, ".") && !strings.HasPrefix(base, "_"):
			files = append(files, name)
		}
		return nil
	})
	return files, err
}
