package main

import (
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/testcheckout"
)

// realEnvoy is packages/envoy of this checkout, the checkout's own directory (testcheckout): under
// Bazel the runfiles tree holds only the files the target declares, each a link, and the notes'
// reader refuses a link.
func realEnvoy(t testing.TB) string {
	t.Helper()
	return testcheckout.In(t, "../..")
}

func TestTwoOwnersInOnePackage(t *testing.T) {
	t.Parallel()
	const braced = "route_api_v2_issues_{key}_claim+put.go"
	alpha := dispatchDir + "/alpha"
	root := writeRepo(t, moduleRepo(map[string]*moduleSpec{
		"alpha": {nil, []string{alpha}},
		"beta":  {nil, []string{dispatchDir + "/beta", alpha + "/" + braced}},
		"gamma": {[]string{"dispatch-alpha"}, []string{dispatchDir + "/gamma"}},
		"delta": {[]string{"dispatch-beta"}, []string{dispatchDir + "/delta"}},
	}, map[string]string{
		alpha + "/a.go":             "package alpha\n",
		alpha + "/other.go":         "package alpha\n",
		alpha + "/" + braced:        "package alpha\n",
		dispatchDir + "/beta/b.go":  "package beta\n",
		dispatchDir + "/gamma/g.go": "package gamma\n",
		dispatchDir + "/delta/d.go": "package delta\n",
	}))
	rules := mustWrite(t, root)

	escaped := "**/" + alpha + `/route_api_v2_issues_\{key\}_claim+put.go`
	beta, alphaRule := rules[orderPrefix+"beta"], rules[orderPrefix+"alpha"]
	if !slices.Contains(beta.Files, escaped) {
		t.Errorf("%sbeta files = %v, want %s, its braces escaped", orderPrefix, beta.Files, escaped)
	}
	if !slices.Contains(alphaRule.Files, "!"+escaped) {
		t.Errorf("%salpha files = %v, want the same entry excluded, !%s", orderPrefix, alphaRule.Files, escaped)
	}
	betaRule, alphaCompiled := compiled(t, beta), compiled(t, alphaRule)
	for _, name := range []string{"a.go", "other.go", braced} {
		file := alpha + "/" + name
		if got, want := betaRule.matchesFile("/"+file), name == braced; got != want {
			t.Errorf("%sbeta matches %s: %v, want %v", orderPrefix, file, got, want)
		}
		if got, want := alphaCompiled.matchesFile("/"+file), name != braced; got != want {
			t.Errorf("%salpha matches %s: %v, want %v", orderPrefix, file, got, want)
		}
	}

	alphaPath, betaPath := fixtureMod+"/internal/dispatch/alpha$", fixtureMod+"/internal/dispatch/beta$"
	if got := entriesNaming(rules, alphaPath); !slices.Equal(got, []string{orderPrefix + "beta", orderPrefix + "delta"}) {
		t.Errorf("the rules that name %s are %v, want beta's and delta's, which may not import alpha, the package's module", alphaPath, got)
	}
	if got := entriesNaming(rules, betaPath); !slices.Equal(got, []string{orderPrefix + "alpha", orderPrefix + "gamma"}) {
		t.Errorf("the rules that name %s are %v, want alpha's and gamma's", betaPath, got)
	}
	for name, r := range rules {
		for _, entry := range slices.Concat(r.Deny, r.Allow) {
			if strings.Contains(entry, "route_api") {
				t.Errorf("%s names the file claim %s in a list; a file claim is in no deny or allow list", name, entry)
			}
		}
	}
}

// TestATreeEntryMatchesAsDepguardsGlobDoes holds the entries to what gobwas glob v0.2.3, which
// depguard compiles a files entry with, was measured to match: **/a/**.go matches each .go file at
// or below a, and an alternation is refused, since gobwas matches no file with **/a/{**/,}*.go.
func TestATreeEntryMatchesAsDepguardsGlobDoes(t *testing.T) {
	t.Parallel()
	entry := treeFiles(tables.EnvoyTree + "/a")
	tree := compiled(t, rule{Name: "tree", Files: []string{entry}})
	for file, want := range map[string]bool{
		"/r/" + tables.EnvoyTree + "/a/b.go":     true,
		"/r/" + tables.EnvoyTree + "/a/c/d/b.go": true,
		"/r/" + tables.EnvoyTree + "/ab/b.go":    false,
		"/r/" + tables.EnvoyTree + "/a/b.gox":    false,
	} {
		if got := tree.matchesFile(file); got != want {
			t.Errorf("%s matches %s: %v, want %v", entry, file, got, want)
		}
	}
	if _, err := compileRule(rule{Name: "alternation", Files: []string{"**/" + tables.EnvoyTree + "/a/{**/,}*.go"}}); err == nil {
		t.Error("compileRule reads the alternation {**/,}, which gobwas glob v0.2.3 matches to no file")
	}
}

// TestAStandardLibraryEntryMatchesNoDottedImport holds a rule's lists to depguard v2.2.1's
// strInPrefixList: an entry with no . and no /, as $gostd expands to, matches no import that holds
// a dot, so $gostd's entry go allows no golang.org/x package.
func TestAStandardLibraryEntryMatchesNoDottedImport(t *testing.T) {
	t.Parallel()
	std := compiled(t, rule{Name: "std", ListMode: "strict", Files: []string{"**/*.go"}, Allow: []string{gostd, "github.com/zz/"}})
	for imp, want := range map[string]bool{
		"fmt":                        true,
		"net/http":                   true,
		"go/ast":                     true,
		"github.com/zz/kit":          true,
		"golang.org/x/sync/errgroup": false,
		"google.golang.org/grpc":     false,
		"gopkg.in/yaml.v3":           false,
		"github.com/other/kit":       false,
	} {
		if got := std.allows(imp); got != want {
			t.Errorf("a strict rule that allows %s and github.com/zz/ allows %s: %v, want %v", gostd, imp, got, want)
		}
	}
}

// TestARuleWithNoAllowEntryAllowsAsDepguardDoes holds a rule with deny entries and no allow entry
// to depguard v2.2.1's importAllowed: strict refuses every import, the standard library's and a
// third party's that no entry denies among them; original (also "") and lax refuse only a denied
// one.
func TestARuleWithNoAllowEntryAllowsAsDepguardDoes(t *testing.T) {
	t.Parallel()
	// Each import, and whether a deny entry matches it.
	imports := map[string]bool{"fmt": false, "net/http": true, "github.com/other/kit": false, "github.com/jackc/pgx/v5": true}
	for _, mode := range []string{"strict", "original", "", "lax"} {
		r := compiled(t, rule{Name: "empty-allow", ListMode: mode, Files: []string{"**/*.go"}, Deny: []string{"github.com/jackc/pgx/", "net/http$"}})
		for imp, denied := range imports {
			if got, want := r.allows(imp), mode != "strict" && !denied; got != want {
				t.Errorf("a rule of the list-mode %q with no allow entry that denies pgx and net/http allows %s: %v, want %v", mode, imp, got, want)
			}
		}
	}
}

func TestAModuleOwnsOnlyItsEventsFile(t *testing.T) {
	t.Parallel()
	events := tables.WireRoot + "/events"
	repo := func(eventsClaim string) map[string]string {
		return moduleRepo(map[string]*moduleSpec{
			"lib":        {nil, []string{tables.WireRoot, events}},
			"asks":       {[]string{"dispatch-lib"}, []string{dispatchDir + "/asks", tables.WireRoot + "/asks", eventsClaim}},
			"priorities": {[]string{"dispatch-lib"}, []string{tables.WireRoot + "/priorities", events + "/priorities.go"}},
			"solo":       {nil, []string{dispatchDir + "/solo"}},
		}, map[string]string{
			events + "/asks.go":                     "package events\n",
			events + "/issues.go":                   "package events\n",
			events + "/zz_closed_set_generated.go":  "// Code generated by the events generator. DO NOT EDIT.\n\npackage events\n",
			events + "/priorities.go":               "package events\n",
			tables.WireRoot + "/kit.go":             "package dispatchwire\n",
			tables.WireRoot + "/asks/asks.go":       "package asks\n",
			tables.WireRoot + "/zzother/zzother.go": "package zzother\n",
			dispatchDir + "/asks/asks.go":           "package asks\n",
			dispatchDir + "/solo/solo.go":           "package solo\n",
		})
	}
	root := writeRepo(t, repo(events+"/asks.go"))
	rules := mustWrite(t, root)

	entry := "**/" + events + "/asks.go"
	asks, lib, wire := rules[orderPrefix+"asks"], rules[orderPrefix+"lib"], rules[wireRule]
	if !slices.Contains(asks.Files, entry) || !slices.Contains(lib.Files, "!"+entry) || !slices.Contains(wire.Files, entry) {
		t.Errorf("files: asks %v, lib %v, wire %v; want %s in asks' and the wire rule's, and !%s in lib's", asks.Files, lib.Files, wire.Files, entry, entry)
	}
	for name, want := range map[string][3]bool{ // asks', lib's and the wire rule's
		"asks.go":                    {true, false, true},
		"issues.go":                  {false, true, false},
		"zz_closed_set_generated.go": {false, true, false},
	} {
		file := "/" + events + "/" + name
		got := [3]bool{compiled(t, asks).matchesFile(file), compiled(t, lib).matchesFile(file), compiled(t, wire).matchesFile(file)}
		if got != want {
			t.Errorf("%s matched by asks', lib's and the wire rule's files: %v, want %v", name, got, want)
		}
	}

	eventsPath := fixtureMod + "/dispatchwire/events$"
	if got := entriesNaming(rules, eventsPath); !slices.Equal(got, []string{libEnvoyRule, orderPrefix + "solo"}) {
		t.Errorf("the rules that name %s are %v, want only lib's allow list and solo's deny list: the package is lib's, whose directory holds it", eventsPath, got)
	}

	priorities, ok := rules[orderPrefix+"priorities"]
	if !ok || !slices.Contains(priorities.Files, "**/"+events+"/priorities.go") {
		t.Fatalf("%spriorities = %+v, %v; want a rule whose files name %s/priorities.go, the module's only source", orderPrefix, priorities, ok, events)
	}
	if !compiled(t, priorities).refuses(events+"/priorities.go", fixtureMod+"/dispatchwire/asks") {
		t.Errorf("%spriorities does not refuse an import of dispatchwire/asks in %s/priorities.go", orderPrefix, events)
	}
	if compiled(t, lib).refuses(events+"/priorities.go", fixtureMod+"/dispatchwire/asks") {
		t.Errorf("%slib decides %s/priorities.go, which priorities claims", orderPrefix, events)
	}

	t.Run("a package directly under dispatchwire that no module claims", func(t *testing.T) {
		// lib's claim of the root holds the root's own package, and a package below it only where lib
		// or the module of that name claims its directory.
		rootPath, zzother := fixtureMod+"/dispatchwire$", fixtureMod+"/dispatchwire/zzother$"
		if got := entriesNaming(rules, rootPath); !slices.Equal(got, []string{libEnvoyRule, orderPrefix + "solo", wireRule}) {
			t.Errorf("the rules that name %s are %v, want lib's allow list, solo's deny list and the wire rule's fixed allow entry: lib's claim of the root holds the root's package", rootPath, got)
		}
		if got := entriesNaming(rules, zzother); len(got) > 0 {
			t.Errorf("the rules that name %s are %v, want none: no module holds dispatchwire/zzother", zzother, got)
		}
		if file := tables.WireRoot + "/zzother/zzother.go"; compiled(t, lib).matchesFile("/" + file) {
			t.Errorf("%slib's files match %s, which no module holds", orderPrefix, file)
		}
	})

	for _, claim := range []string{events + "/issues.go", events} {
		other := writeRepo(t, repo(claim))
		before := outputs(t, other)
		if status, stderr := runCommand(t, other, "write"); status != 1 || !strings.Contains(stderr, claim) {
			t.Errorf("write with asks claiming %s exits %d: %s; want 1, naming the claim", claim, status, stderr)
		}
		if after := outputs(t, other); !maps.Equal(before, after) {
			t.Errorf("write with asks claiming %s changed its outputs", claim)
		}
		for _, args := range [][]string{{"check"}, {"check", "--exact"}} {
			if status, stderr := runCommand(t, other, args...); status != 1 || !strings.Contains(stderr, fmt.Sprintf("%q", claim)) {
				t.Errorf("%v with asks claiming %s exits %d: %s; want 1, naming the claim", args, claim, status, stderr)
			}
		}
	}
}

func TestNoRuleIsWrittenWithoutAFile(t *testing.T) {
	t.Parallel()
	usecases := dispatchDir + "/usecases"
	base := func(extra map[string]string) map[string]string {
		files := moduleRepo(map[string]*moduleSpec{
			"lib":    {nil, []string{dispatchDir + "/text"}},
			"asks":   {[]string{"dispatch-lib"}, []string{dispatchDir + "/asks"}},
			"issues": {[]string{"dispatch-lib"}, []string{tables.WireRoot + "/issues", tables.WireRoot + "/events/issues.go"}},
			"lone":   {nil, []string{dispatchDir + "/lone"}},
		}, map[string]string{
			dispatchDir + "/asks/asks.go":                         "package asks\n",
			dispatchDir + "/lone/lone_test.go":                    "package lone\n",
			dispatchDir + "/text/text.go":                         "package text\n",
			tables.EnvoyTree + "/internal/weborigin/weborigin.go": "package weborigin\n",
		})
		maps.Copy(files, extra)
		return files
	}
	usecaseNote := moduleNotes(map[string]*moduleSpec{"usecases": {[]string{"dispatch-asks"}, []string{usecases}}})

	t.Run("a module with no package and an absent family", func(t *testing.T) {
		t.Parallel()
		root := writeRepo(t, base(nil))
		rules := mustWrite(t, root)
		if _, ok := rules[orderPrefix+"issues"]; ok {
			t.Errorf("issues, which claims only an absent family and events file, gets %sissues", orderPrefix)
		}
		if family := "**/" + tables.WireRoot + "/issues/**.go"; !slices.Contains(rules[wireRule].Files, family) {
			t.Errorf("%s files = %v, want issues' absent family %s", wireRule, rules[wireRule].Files, family)
		}
		for name, r := range rules {
			if !slices.ContainsFunc(r.Files, func(entry string) bool { return !strings.HasPrefix(entry, "!") }) {
				t.Errorf("%s has no positive files entry: %v", name, r.Files)
			}
		}
	})

	t.Run("a module whose closure holds every other module that holds a package", func(t *testing.T) {
		t.Parallel()
		root := writeRepo(t, moduleRepo(map[string]*moduleSpec{
			"lib":  {nil, []string{dispatchDir + "/text", tables.EnvoyTree + "/cmd/dispatch"}},
			"asks": {[]string{"dispatch-lib"}, []string{dispatchDir + "/asks"}},
		}, map[string]string{
			dispatchDir + "/text/text.go":              "package text\n",
			dispatchDir + "/asks/asks.go":              "package asks\n",
			tables.EnvoyTree + "/cmd/dispatch/main.go": "package main\n",
		}))
		mustWrite(t, root)
		var names []string
		for _, name := range []string{fixtureLint, fixtureCrossing} {
			data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
			if err != nil {
				t.Fatal(err)
			}
			read, err := readSections(path.Base(name), data)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range read.rules {
				names = append(names, r.Name)
			}
		}
		slices.Sort(names)
		// asks' closure holds lib, the one other module that holds a package, so its order rule would
		// deny nothing; and no package of test support exists to deny.
		if !slices.Contains(names, orderPrefix+"lib") || slices.Contains(names, orderPrefix+"asks") || slices.Contains(names, testSupportRule) {
			t.Errorf("write makes the rules %v; want %slib, and neither %sasks nor %s, which would deny nothing", names, orderPrefix, orderPrefix, testSupportRule)
		}
		fsys := os.DirFS(root)
		set, err := tables.ReadModules(fsys)
		if err != nil {
			t.Fatal(err)
		}
		pol, err := newPolicy(set, fsys, fixtureMod)
		if err != nil {
			t.Fatal(err)
		}
		if got := pol.Rules(); !slices.Equal(got, names) {
			t.Errorf("Rules() = %v, want the rules that write makes, %v", got, names)
		}
		check, exact := checkBoth(t, root)
		requirePasses(t, check)
		requirePasses(t, exact)
	})

	t.Run("a directory of test files alone", func(t *testing.T) {
		t.Parallel()
		root := writeRepo(t, base(nil))
		rules := mustWrite(t, root)
		lone := fixtureMod + "/internal/dispatch/lone$"
		if _, ok := rules[orderPrefix+"lone"]; ok {
			t.Errorf("lone, whose only directory holds test files alone, gets %slone", orderPrefix)
		}
		if got := entriesNaming(rules, lone); len(got) > 0 {
			t.Errorf("%v name %s, a directory of test files alone", got, lone)
		}
		putFiles(t, root, map[string]string{dispatchDir + "/lone/lone.go": "package lone\n"})
		rules = mustWrite(t, root)
		if _, ok := rules[orderPrefix+"lone"]; !ok {
			t.Errorf("lone's first non-test file gives no %slone", orderPrefix)
		}
		if got := entriesNaming(rules, lone); !slices.Equal(got, []string{libEnvoyRule, orderPrefix + "asks", orderPrefix + "lib"}) {
			t.Errorf("after lone's first non-test file, the rules that name %s are %v, want lib's allow list and asks' and lib's deny lists", lone, got)
		}
	})

	t.Run("a new directory of test support", func(t *testing.T) {
		t.Parallel()
		root := writeRepo(t, base(nil))
		mustWrite(t, root)
		before := outputs(t, root)
		putFiles(t, root, map[string]string{dispatchDir + "/asks/newtest/new_test.go": "package newtest\n"})
		mustWrite(t, root)
		if after := outputs(t, root); !maps.Equal(before, after) {
			t.Errorf("a first test file in asks/newtest changed write's outputs")
		}
		putFiles(t, root, map[string]string{dispatchDir + "/asks/newtest/newtest.go": "package newtest\n"})
		rules := mustWrite(t, root)
		if entry := fixtureMod + "/internal/dispatch/asks/newtest$"; !slices.Contains(rules[testSupportRule].Deny, entry) {
			t.Errorf("%s deny = %v, want %s after asks/newtest's first non-test file", testSupportRule, rules[testSupportRule].Deny, entry)
		}
	})

	t.Run("a glob claim of test files beside a shared package", func(t *testing.T) {
		t.Parallel()
		plain := writeRepo(t, base(nil))
		mustWrite(t, plain)
		claimed := base(nil)
		maps.Copy(claimed, moduleNotes(map[string]*moduleSpec{
			"asks": {[]string{"dispatch-lib"}, []string{dispatchDir + "/asks", tables.EnvoyTree + "/internal/weborigin/dispatch_*_test.go"}},
		}))
		root := writeRepo(t, claimed)
		mustWrite(t, root)
		// The module rules read no test file, so their outputs stay as they are; the crossing
		// rules read the claimed test files as Dispatch's.
		entry := "**/" + tables.EnvoyTree + "/internal/weborigin/dispatch_*_test.go"
		for _, state := range []string{"with no file that the claim matches", "with a first test file that the claim matches"} {
			got, want := outputs(t, root), outputs(t, plain)
			delete(got, fixtureCrossing)
			delete(want, fixtureCrossing)
			if !maps.Equal(got, want) {
				t.Errorf("%s, a claim internal/weborigin/dispatch_*_test.go changed write's outputs but %s", state, crossingFile)
			}
			crossing, _ := readFixtureFile(t, root, fixtureCrossing)
			if !slices.Contains(crossing[reachesRule].Files, entry) || !slices.Contains(crossing[cipherRule].Files, entry) || !slices.Contains(crossing[stayRule].Files, "!"+entry) {
				t.Errorf("%s, the crossing rules' files are %v, %v and %v; want %s in the first two and !%s in %s", state,
					crossing[reachesRule].Files, crossing[cipherRule].Files, crossing[stayRule].Files, entry, entry, stayRule)
			}
			putFiles(t, root, map[string]string{tables.EnvoyTree + "/internal/weborigin/dispatch_first_test.go": "package weborigin\n"})
			mustWrite(t, root)
		}
	})

	t.Run("use cases", func(t *testing.T) {
		t.Parallel()
		files := base(map[string]string{usecases + "/group/op/op.go": "package op\n"})
		maps.Copy(files, usecaseNote)
		rules := mustWrite(t, writeRepo(t, files))
		if got := ruleNames(rules, usecasePrefix); !slices.Equal(got, []string{usecasePrefix + "group-op"}) {
			t.Errorf("use-case rules = %v, want %sgroup-op", got, usecasePrefix)
		}

		files = base(map[string]string{usecases + "/a-b/ab.go": "package ab\n", usecases + "/a/b/b.go": "package b\n"})
		maps.Copy(files, usecaseNote)
		status, stderr := runCommand(t, writeRepo(t, files), "write")
		if status != 1 || !strings.Contains(stderr, usecases+"/a-b") || !strings.Contains(stderr, usecases+"/a/b") {
			t.Errorf("write with use cases a-b and a/b exits %d: %s; want 1, naming both", status, stderr)
		}
	})

	t.Run("a baseline out of order", func(t *testing.T) {
		t.Parallel()
		lines := []string{
			"internal/dispatch/text internal/dispatch/asks dispatch-module-order-lib INFRA-2",
			"internal/dispatch/asks internal/weborigin dispatch-module-order-asks INFRA-1",
		}
		root := writeRepo(t, base(map[string]string{fixtureBase: lines[0] + "\n" + lines[1] + "\n"}))
		mustWrite(t, root)
		if got, want := outputs(t, root)[fixtureBase], lines[1]+"\n"+lines[0]+"\n"; got != want {
			t.Errorf("the baseline after write is %q, want %q", got, want)
		}
	})

	t.Run("an entry under a fixed prefix", func(t *testing.T) {
		t.Parallel()
		files := base(nil)
		files[tables.EnvoyTree+"/go.mod"] = "module github.com/jackc/pgx/zzfixture\n\ngo 1.26\n"
		status, stderr := runCommand(t, writeRepo(t, files), "write")
		if entry := "github.com/jackc/pgx/zzfixture/internal/dispatch/asks$"; status != 1 || !strings.Contains(stderr, entry) || !strings.Contains(stderr, "prefix entry github.com/jackc/pgx/,") || !strings.Contains(stderr, orderPrefix+"lib") {
			t.Errorf("write over the module github.com/jackc/pgx/zzfixture exits %d: %s; want 1, naming %s, github.com/jackc/pgx/ and %slib", status, stderr, entry, orderPrefix)
		}
	})

	t.Run("the real notes", func(t *testing.T) {
		t.Parallel()
		repo, err := findRepository(realEnvoy(t))
		if err != nil {
			t.Fatal(err)
		}
		m, err := buildModel(repo)
		if err != nil {
			t.Fatal(err)
		}
		own := repo.modulePath + "/"
		fixed := []string{"github.com/jackc/pgx/", "net/http$", "net/http/"}
		for _, r := range m.Rules {
			if !strings.HasPrefix(r.Name, orderPrefix) && r.Name != libEnvoyRule {
				continue
			}
			if strings.HasPrefix(r.Name, orderPrefix) && len(r.Allow) > 0 {
				t.Errorf("%s has an allow list: %v", r.Name, r.Allow)
			}
			entries := r.Deny
			if r.Name == libEnvoyRule {
				entries = r.Allow
			}
			var others []string
			for _, entry := range entries {
				rel, ok := strings.CutPrefix(entry, own)
				if !ok {
					others = append(others, entry)
					continue
				}
				dir, exact := strings.CutSuffix(rel, "$")
				if !exact || !importable(filepath.Join(repo.envoy, filepath.FromSlash(dir))) {
					t.Errorf("%s holds %s, which is not one exact entry for an importable package", r.Name, entry)
				}
			}
			var want []string
			if r.Name == orderPrefix+"lib" {
				want = fixed
			}
			if !slices.Equal(others, want) {
				t.Errorf("%s holds the entries %v outside %s, want %v", r.Name, others, own, want)
			}
		}
		// The wire rule allows the root kit by a fixed entry, dispatchwire$; every other rule names a
		// package of this Go module only where it is importable.
		for _, absent := range []string{"dispatchwire$", "dispatchwire/blocks$", "dispatchwire/doctree$", "internal/dispatch/cmd/seed-issue-shape$"} {
			for _, r := range m.Rules {
				if r.Name != wireRule && (slices.Contains(r.Deny, own+absent) || slices.Contains(r.Allow, own+absent)) {
					t.Errorf("%s names %s%s, which holds no importable package", r.Name, own, absent)
				}
			}
		}
	})
}

// crossingRepo is the fixture of the crossing rules: lib and asks, asks with a claim of test files
// alone beside a package no module holds; a command of Dispatch's that no note claims; a kit, which asks' clock.go
// imports; Envoy's bus; one of Cipher's packages; a command of the code that stays, with a test
// file; and the module infra. Each other Go file imports the package that imports names for it, and
// lists are written over the fixture's. lib claims cmd/dispatch, so that ./cmd/dispatch/..., which
// write always lists, covers a package.
func crossingRepo(imports map[string]string, lists map[string]string) map[string]string {
	repo := moduleRepo(map[string]*moduleSpec{
		"lib":  {nil, []string{dispatchDir + "/text", tables.EnvoyTree + "/cmd/dispatch"}},
		"asks": {[]string{"dispatch-lib"}, []string{dispatchDir + "/asks", tables.EnvoyTree + "/internal/weborigin/dispatch_*_test.go"}},
	}, map[string]string{
		fixtureKits:                        "internal/clock\n",
		tables.EnvoyTree + "/infra/go.mod": "module " + fixtureMod + "/infra\n\ngo 1.26\n",
	})
	for file, pkg := range map[string]string{
		tables.EnvoyTree + "/cmd/dispatch/main.go":                    "main",
		tables.EnvoyTree + "/cmd/code-rules/main.go":                  "main",
		tables.EnvoyTree + "/internal/lint/zz/zz.go":                  "zz",
		dispatchDir + "/text/text.go":                                 "text",
		dispatchDir + "/asks/asks.go":                                 "asks",
		dispatchDir + "/asks/asks_test.go":                            "asks",
		tables.EnvoyTree + "/internal/weborigin/weborigin.go":         "weborigin",
		tables.EnvoyTree + "/internal/weborigin/dispatch_one_test.go": "weborigin",
		tables.EnvoyTree + "/cmd/spec-check/main.go":                  "main",
		tables.EnvoyTree + "/internal/bus/bus.go":                     "bus",
		tables.EnvoyTree + "/internal/clock/clock.go":                 "clock",
		tables.EnvoyTree + "/internal/cipher/oauthwire/oauthwire.go":  "oauthwire",
		tables.EnvoyTree + "/cmd/listener/main.go":                    "main",
		tables.EnvoyTree + "/cmd/listener/main_test.go":               "main",
		tables.EnvoyTree + "/infra/core/core.go":                      "core",
	} {
		text := "package " + pkg + "\n"
		if imp, ok := imports[file]; ok {
			text += "\nimport _ \"" + fixtureMod + "/" + imp + "\"\n"
		}
		repo[file] = text
	}
	repo[dispatchDir+"/asks/clock.go"] = "package asks\n\nimport _ \"" + fixtureMod + "/internal/clock\"\n"
	maps.Copy(repo, lists)
	return repo
}

func TestTheCrossingRulesFromASmallNoteSet(t *testing.T) {
	t.Parallel()
	root := writeRepo(t, crossingRepo(nil, nil))
	boundaries := mustWrite(t, root)
	for _, name := range []string{reachesRule, cipherRule, stayRule} {
		if _, ok := boundaries[name]; ok {
			t.Errorf("%s holds the crossing rule %s, which %s holds", lintFile, name, crossingFile)
		}
	}
	for _, name := range []string{orderPrefix + "asks", testSupportRule} {
		if r, ok := boundaries[name]; ok && !slices.Contains(r.Files, "!$test") {
			t.Errorf("%s files = %v, want !$test: a module rule reads no test file", name, r.Files)
		}
	}
	rules, _ := readFixtureFile(t, root, fixtureCrossing)
	own := func(rel string) string { return fixtureMod + "/" + rel }
	dispatchFiles := []string{
		"**/" + dispatchDir + "/asks/**.go",
		"**/" + tables.EnvoyTree + "/internal/weborigin/dispatch_*_test.go",
		"**/" + dispatchDir + "/text/**.go",
		"**/" + tables.EnvoyTree + "/cmd/dispatch/**.go",
		"**/" + dispatchDir + "/**.go",
		"**/" + tables.EnvoyTree + "/cmd/spec-check/**.go",
		"**/" + tables.EnvoyTree + "/cmd/code-rules/**.go",
		"**/" + tables.EnvoyTree + "/internal/lint/**.go",
	}
	cipher := []string{own("internal/cipher$"), own("internal/cipher/"), own("internal/ciphertoken$"), own("internal/ciphertoken/"), own("internal/cipherclient$"), own("internal/cipherclient/")}
	stayFiles := []string{"**/" + tables.EnvoyTree + "/**.go"}
	for _, entry := range dispatchFiles {
		stayFiles = append(stayFiles, "!"+entry)
	}
	held := []string{own("internal/dispatch/asks$"), own("internal/dispatch/text$"), own("internal/lint/zz$")}
	for _, want := range []rule{
		{Name: reachesRule, ListMode: "lax", Files: dispatchFiles, Deny: []string{own("internal/")},
			Allow: append(append(slices.Clone(held), own("internal/clock$")), cipher...)},
		{Name: cipherRule, ListMode: "lax", Files: dispatchFiles, Deny: cipher},
		{Name: stayRule, ListMode: "lax", Files: stayFiles, Deny: held},
	} {
		got, ok := rules[want.Name]
		if !ok || got.ListMode != want.ListMode || !slices.Equal(got.Files, want.Files) || !slices.Equal(got.Deny, want.Deny) || !slices.Equal(got.Allow, want.Allow) {
			t.Errorf("%s in %s is %+v, %v; want %+v", want.Name, crossingFile, got, ok, want)
		}
	}
	if len(rules) != 3 {
		t.Errorf("%s holds the rules %v, want the three crossing rules alone", crossingFile, slices.Sorted(maps.Keys(rules)))
	}

	reaches, cipherOnly, stay := compiled(t, rules[reachesRule]), compiled(t, rules[cipherRule]), compiled(t, rules[stayRule])
	for _, tc := range []struct {
		file string
		// dispatch says that the file is Dispatch's code, which the first two rules read and the
		// stay rule does not.
		dispatch bool
	}{
		{dispatchDir + "/asks/asks_test.go", true},
		{dispatchDir + "/text/text.go", true},
		{dispatchDir + "/zzonly/zzonly_test.go", true},
		{tables.EnvoyTree + "/internal/weborigin/dispatch_one_test.go", true},
		{tables.EnvoyTree + "/cmd/spec-check/main.go", true},
		{tables.EnvoyTree + "/cmd/code-rules/main.go", true},
		{tables.EnvoyTree + "/internal/lint/zz/zz.go", true},
		{tables.EnvoyTree + "/internal/weborigin/weborigin.go", false},
		{tables.EnvoyTree + "/cmd/listener/main_test.go", false},
		{tables.EnvoyTree + "/infra/core/core.go", false},
	} {
		file := "/" + tc.file
		if reaches.matchesFile(file) != tc.dispatch || cipherOnly.matchesFile(file) != tc.dispatch || stay.matchesFile(file) == tc.dispatch {
			t.Errorf("%s: matched by %s %v, %s %v, %s %v; want %v, %v and %v", tc.file, reachesRule, reaches.matchesFile(file),
				cipherRule, cipherOnly.matchesFile(file), stayRule, stay.matchesFile(file), tc.dispatch, tc.dispatch, !tc.dispatch)
		}
	}
	for _, tc := range []struct {
		r          compiledRule
		file, imp  string
		refusedNow bool
	}{
		{reaches, dispatchDir + "/asks/asks_test.go", own("internal/bus"), true},
		{reaches, dispatchDir + "/asks/asks_test.go", own("internal/dispatch/text"), false},
		{reaches, dispatchDir + "/asks/asks_test.go", own("internal/lint/zz"), false},
		{stay, tables.EnvoyTree + "/cmd/listener/main_test.go", own("internal/lint/zz"), true},
		{reaches, dispatchDir + "/asks/asks_test.go", own("internal/clock"), false},
		{reaches, dispatchDir + "/asks/asks_test.go", own("internal/cipher/oauthwire"), false},
		{reaches, dispatchDir + "/asks/asks_test.go", own("internal/cipherclient"), false},
		{reaches, dispatchDir + "/asks/asks_test.go", own("internal/cipherclient/accountsessiontest"), false},
		{cipherOnly, dispatchDir + "/asks/asks_test.go", own("internal/cipherclient/accountsessiontest"), true},
		{reaches, dispatchDir + "/asks/asks_test.go", own("dispatchwire"), false},
		{cipherOnly, dispatchDir + "/asks/asks_test.go", own("internal/cipherclient"), true},
		{cipherOnly, dispatchDir + "/asks/asks_test.go", own("internal/ciphertoken/ciphertokentest"), true},
		{stay, tables.EnvoyTree + "/infra/core/core.go", own("internal/dispatch/text"), true},
		{stay, tables.EnvoyTree + "/cmd/listener/main_test.go", own("internal/dispatch/asks"), true},
		{stay, tables.EnvoyTree + "/cmd/listener/main_test.go", own("internal/bus"), false},
	} {
		if got := tc.r.refuses(tc.file, tc.imp); got != tc.refusedNow {
			t.Errorf("%s refuses %s in %s: %v, want %v", tc.r.name, tc.imp, tc.file, got, tc.refusedNow)
		}
	}
}

func TestEachLineSExclusionGoesToTheFileOfItsRule(t *testing.T) {
	t.Parallel()
	root := writeRepo(t, crossingRepo(map[string]string{
		dispatchDir + "/text/text.go":            "internal/dispatch/asks",
		tables.EnvoyTree + "/infra/core/core.go": "internal/dispatch/text",
	}, map[string]string{
		fixtureBase:         "internal/dispatch/text internal/dispatch/asks dispatch-module-order-lib INFRA-1\n",
		fixtureCrossingList: "infra/core/core.go internal/dispatch/text " + stayRule + " rm-cut-envoy-infra\n",
	}))
	mustWrite(t, root)
	_, boundaries := readFixtureLint(t, root)
	_, crossing := readFixtureFile(t, root, fixtureCrossing)
	order := exclusion{Path: `^internal/dispatch/text/[^/]+\.go$`, Text: `^import 'example\.com/fixture/internal/dispatch/asks' is not allowed from list 'dispatch-module-order-lib'`}
	stays := exclusion{Path: `^infra/core/core\.go$`, Text: `^import 'example\.com/fixture/internal/dispatch/text' is not allowed from list '` + stayRule + `'`}
	if want := []exclusion{{Path: `^hand\.go$`, Text: `^import 'example\.com/forbidden'`}, order}; !slices.Equal(boundaries, want) {
		t.Errorf("the exclusions of %s are %v, want the hand-written one and the baseline line's, %v", lintFile, boundaries, want)
	}
	if want := []exclusion{stays}; !slices.Equal(crossing, want) {
		t.Errorf("the exclusions of %s are %v, want the crossing line's alone, %v", crossingFile, crossing, want)
	}
	check, exact := checkBoth(t, root)
	requirePasses(t, check)
	requirePasses(t, exact)
}

func TestWriteKeepsEveryLineOutsideItsMarkers(t *testing.T) {
	t.Parallel()
	real := map[string]string{}
	for _, l := range lists {
		data, err := os.ReadFile(filepath.Join(realEnvoy(t), l.lint))
		if err != nil {
			t.Fatal(err)
		}
		real[l.lint] = string(data)
	}
	for _, tc := range []struct {
		name string
		// file is the fixture's lint file that the case writes, and lint its text.
		file, lint string
	}{
		{"a file written by hand", fixtureLint, handLintFile},
		{"a crossing file written by hand", fixtureCrossing, handCrossingFile},
		{tables.EnvoyTree + "/" + lintFile, fixtureLint, real[lintFile]},
		{tables.EnvoyTree + "/" + crossingFile, fixtureCrossing, real[crossingFile]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := writeRepo(t, moduleRepo(map[string]*moduleSpec{
				"lib":  {nil, []string{dispatchDir + "/text"}},
				"asks": {[]string{"dispatch-lib"}, []string{dispatchDir + "/asks"}},
			}, map[string]string{
				tc.file:                       tc.lint,
				fixtureBase:                   "internal/dispatch/text internal/dispatch/asks dispatch-module-order-lib INFRA-1\n",
				fixtureCrossingList:           "internal/dispatch/asks/asks_test.go internal/bus " + reachesRule + " rm-cut-after-bus\n",
				dispatchDir + "/asks/asks.go": "package asks\n",
				dispatchDir + "/text/text.go": "package text\n",
			}))
			mustWrite(t, root)
			rules, _ := readFixtureFile(t, root, tc.file)
			written := outputs(t, root)[tc.file]
			if got, want := outsideMarkers(written), outsideMarkers(tc.lint); got != want {
				t.Errorf("write changed the lint file outside its markers:\n%s\nwant:\n%s", got, want)
			}
			sections, err := readSections(path.Base(tc.file), []byte(written))
			if err != nil {
				t.Fatal(err)
			}
			if len(sections.rules) == 0 || len(sections.exclusions) == 0 || written == tc.lint {
				t.Errorf("write printed %d rules and %d exclusions between the markers, want both sections filled", len(sections.rules), len(sections.exclusions))
			}
			if _, ok := rules["hand-written-before"]; tc.lint == handLintFile && !ok {
				t.Errorf("the rule written by hand is gone")
			}
			if _, ok := rules["stale-rule-that-write-replaces"]; ok {
				t.Errorf("write kept a rule between its markers")
			}

			before := outputs(t, root)
			if status, stdout, stderr := runCommandOutput(t, root, "write"); status != 0 || stdout != "" {
				t.Errorf("a second write exits %d and says %q, %q; want 0 and nothing written", status, stdout, stderr)
			}
			if after := outputs(t, root); !maps.Equal(before, after) {
				t.Errorf("a second write changed its outputs")
			}
		})
	}

	for _, marker := range []string{rulesSection.begin, rulesSection.end, exclusionsSection.begin, exclusionsSection.end} {
		t.Run("without "+marker, func(t *testing.T) {
			t.Parallel()
			var kept []string
			for line := range strings.Lines(handLintFile) {
				if strings.TrimSpace(line) != marker {
					kept = append(kept, line)
				}
			}
			files := fixture(map[string]string{fixtureLint: strings.Join(kept, "")})
			root := writeRepo(t, files)
			before := outputs(t, root)
			status, stderr := runCommand(t, root, "write")
			if status != 1 || !strings.Contains(stderr, lintFile) || !strings.Contains(stderr, marker) || !strings.Contains(stderr, "absent") {
				t.Errorf("write exits %d: %s; want 1, naming %s and the absent marker %q", status, stderr, lintFile, marker)
			}
			if after := outputs(t, root); !maps.Equal(before, after) {
				t.Errorf("a write that failed changed its outputs")
			}
		})
	}
}

func TestTheCommandsRefuseBadUsageAndARunOutsidePackagesEnvoy(t *testing.T) {
	t.Parallel()
	root := writeRepo(t, fixture(nil))
	for _, tc := range []struct {
		name   string
		remove string
		args   []string
		status int
		want   string
	}{
		{"no go.mod", tables.EnvoyTree + "/go.mod", []string{"write"}, 1, "go.mod is absent"},
		{"no notes", tables.ArchitectureDir, []string{"write"}, 1, "../../.dispatch/architecture is absent"},
		{"no command", "", nil, 2, "no command"},
		{"an unknown command", "", []string{"zzunknown"}, 2, `unknown command "zzunknown"`},
		{"an argument to write", "", []string{"write", "extra"}, 2, "write takes no argument"},
		{"an argument to check but --exact and --base", "", []string{"check", "--fast"}, 2, "check takes --exact and --base <commit>, each once"},
		{"--base with no commit", "", []string{"check", "--exact", "--base"}, 2, "check takes --exact and --base <commit>, each once"},
		{"an argument to patterns", "", []string{"patterns", "extra"}, 2, "patterns takes no argument"},
		{"check without go.mod", tables.EnvoyTree + "/go.mod", []string{"check"}, 1, "go.mod is absent"},
		{"patterns without notes", tables.ArchitectureDir, []string{"patterns"}, 1, "../../.dispatch/architecture is absent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := root
			if tc.remove != "" {
				dir = writeRepo(t, fixture(nil))
				if err := os.RemoveAll(filepath.Join(dir, filepath.FromSlash(tc.remove))); err != nil {
					t.Fatal(err)
				}
			}
			if status, stderr := runCommand(t, dir, tc.args...); status != tc.status || !strings.Contains(stderr, tc.want) {
				t.Errorf("dispatch-modules %v exits %d: %s; want %d, saying %s", tc.args, status, stderr, tc.status, tc.want)
			}
		})
	}
}

// outsideMarkers gives a lint file with the lines between each pair of markers left out.
func outsideMarkers(text string) string {
	var b strings.Builder
	inside := false
	for line := range strings.Lines(text) {
		switch strings.TrimSpace(line) {
		case rulesSection.begin, exclusionsSection.begin:
			inside = true
			b.WriteString(line)
			continue
		case rulesSection.end, exclusionsSection.end:
			inside = false
		}
		if !inside {
			b.WriteString(line)
		}
	}
	return b.String()
}

// importable says whether dir holds a non-test .go file, so that Go can import it.
func importable(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(entries, func(entry os.DirEntry) bool { return !entry.IsDir() && tables.IsNonTestGo(entry.Name()) })
}
