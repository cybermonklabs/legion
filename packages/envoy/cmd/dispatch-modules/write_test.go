package main

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/testcheckout"
)

// realEnvoy is packages/envoy of this checkout, the checkout's own directory (testcheckout): under
// Bazel the runfiles tree holds only the files the target declares, each a link, and the notes'
// reader refuses a link. Of this package's targets only dispatch-modules_real_test holds the
// module's files, so a test that reads it is named in BUILD.bazel's REAL.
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
		read, err := readSections(lintFile, mustConfig(t, root))
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, r := range read.rules {
			names = append(names, r.Name)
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
		before, beforeConfig := outputs(t, root), mustConfig(t, root)
		putFiles(t, root, map[string]string{dispatchDir + "/asks/newtest/new_test.go": "package newtest\n"})
		mustWrite(t, root)
		if after := outputs(t, root); !maps.Equal(before, after) || string(mustConfig(t, root)) != string(beforeConfig) {
			t.Errorf("a first test file in asks/newtest changed write's outputs or lint's copy")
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
		if got, want := outputs(t, root), outputs(t, plain); !maps.Equal(got, want) || string(mustConfig(t, root)) != string(mustConfig(t, plain)) {
			t.Errorf("a claim internal/weborigin/dispatch_*_test.go changed write's outputs or lint's copy")
		}
		putFiles(t, root, map[string]string{tables.EnvoyTree + "/internal/weborigin/dispatch_first_test.go": "package weborigin\n"})
		mustWrite(t, root)
		if got, want := outputs(t, root), outputs(t, plain); !maps.Equal(got, want) || string(mustConfig(t, root)) != string(mustConfig(t, plain)) {
			t.Errorf("a first test file that the claim matches changed write's outputs or lint's copy")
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
			"internal/dispatch/asks internal/cipher/oauthwire dispatch-cipher-published-only INFRA-1",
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
}

// TestNoRuleOfTheRealNotesIsWrittenWithoutAFile reads the checkout's module (realEnvoy), so
// dispatch-modules_real_test runs it, the one target that holds the module's files;
// TestNoRuleIsWrittenWithoutAFile holds the same rules over fixture trees.
func TestNoRuleOfTheRealNotesIsWrittenWithoutAFile(t *testing.T) {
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
}

// theFillKeepsEveryLineOutsideItsMarkers holds, over a fixture tree whose lint file is lint, that
// lint's copy of the lint file, made by lintConfigOf, is the committed file with both sections
// filled, each line outside the markers as committed, that write leaves the committed file as it
// is, and that a second write changes nothing. byHand says that lint holds the rule written by
// hand, hand-written-before.
func theFillKeepsEveryLineOutsideItsMarkers(t *testing.T, lint string, byHand bool) {
	t.Helper()
	root := writeRepo(t, moduleRepo(map[string]*moduleSpec{
		"lib":  {nil, []string{dispatchDir + "/text"}},
		"asks": {[]string{"dispatch-lib"}, []string{dispatchDir + "/asks"}},
	}, map[string]string{
		fixtureLint:                   lint,
		fixtureBase:                   "internal/dispatch/text internal/dispatch/asks dispatch-module-order-lib INFRA-1\n",
		dispatchDir + "/asks/asks.go": "package asks\n",
		dispatchDir + "/text/text.go": "package text\n",
	}))
	rules := mustWrite(t, root)
	if got := outputs(t, root)[fixtureLint]; got != lint {
		t.Errorf("write changed the lint file:\n%s\nwant it as committed:\n%s", got, lint)
	}
	filled := string(mustConfig(t, root))
	if got, want := outsideMarkers(filled), outsideMarkers(lint); got != want {
		t.Errorf("the fill changed the lint file outside its markers:\n%s\nwant:\n%s", got, want)
	}
	sections, err := readSections(lintFile, []byte(filled))
	if err != nil {
		t.Fatal(err)
	}
	if len(sections.rules) == 0 || len(sections.exclusions) == 0 || filled == lint {
		t.Errorf("the fill printed %d rules and %d exclusions between the markers, want both sections filled", len(sections.rules), len(sections.exclusions))
	}
	if _, ok := rules["hand-written-before"]; byHand && !ok {
		t.Errorf("the rule written by hand is gone")
	}
	if _, ok := rules["stale-rule-that-the-fill-replaces"]; ok {
		t.Errorf("the fill kept a rule that the file held between its markers")
	}

	before := outputs(t, root)
	if status, stdout, stderr := runCommandOutput(t, root, "write"); status != 0 || stdout != "" {
		t.Errorf("a second write exits %d and says %q, %q; want 0 and nothing written", status, stdout, stderr)
	}
	if after := outputs(t, root); !maps.Equal(before, after) {
		t.Errorf("a second write changed its outputs")
	}
}

// TestTheFillKeepsEveryLineOutsideTheMarkersOfTheRealLintFile reads the checkout's lint file
// (realEnvoy), so dispatch-modules_real_test runs it, the one target that holds the module's files;
// TestTheFillKeepsEveryLineOutsideItsMarkers holds the same rules over files written by hand.
func TestTheFillKeepsEveryLineOutsideTheMarkersOfTheRealLintFile(t *testing.T) {
	t.Parallel()
	real, err := os.ReadFile(filepath.Join(realEnvoy(t), lintFile))
	if err != nil {
		t.Fatal(err)
	}
	theFillKeepsEveryLineOutsideItsMarkers(t, string(real), false)
}

func TestTheFillKeepsEveryLineOutsideItsMarkers(t *testing.T) {
	t.Parallel()
	withLine := strings.Replace(handLintFile, rulesSection.begin+"\n", rulesSection.begin+"\n        stale-rule-that-the-fill-replaces:\n          files: ['$all']\n", 1)
	for _, tc := range []struct {
		name, lint string
	}{{"a file written by hand", handLintFile}, {"a file with a rule between its markers", withLine}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			theFillKeepsEveryLineOutsideItsMarkers(t, tc.lint, true)
		})
	}
}

func TestListProblemsNameEachRuleThatDepguardMisreads(t *testing.T) {
	t.Parallel()
	under := func(name, list string) string {
		return "the rule " + name + ": the entry example.com/b/c$ of its " + list + " list sorts under its prefix entry example.com/b/, so depguard stops testing the prefix for each import that sorts after the entry"
	}
	for _, tc := range []struct {
		name string
		r    rule
		want []string
	}{
		{"a rule with a positive files entry and exact and prefix entries apart", rule{Name: "apart", Files: []string{"**/a/*.go", "!$test"},
			Deny: []string{"example.com/a$", "example.com/b/"}, Allow: []string{"example.com/c$"}}, nil},
		{"a rule whose files are ! entries alone", rule{Name: "negative", Files: []string{"!$test", "!**/a/*.go"}},
			[]string{"the rule negative has no positive files entry, and depguard matches such a rule to every file"}},
		{"an exact deny entry under a prefix entry of its list", rule{Name: "deny", Files: []string{"**/a/*.go"}, Deny: []string{"example.com/b/", "example.com/b/c$"}},
			[]string{under("deny", "deny")}},
		{"an exact allow entry under a prefix entry of its list", rule{Name: "allow", Files: []string{"**/a/*.go"}, Allow: []string{"example.com/b/", "example.com/b/c$"}},
			[]string{under("allow", "allow")}},
		{"an exact entry under a prefix entry of the other list", rule{Name: "across", Files: []string{"**/a/*.go"}, Deny: []string{"example.com/b/"}, Allow: []string{"example.com/b/c$"}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got []string
			for _, err := range listProblems(tc.r) {
				got = append(got, err.Error())
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("listProblems(%+v) = %q, want %q", tc.r, got, tc.want)
			}
		})
	}
}

func TestWriteKeepsOneMarkerForEachLintPattern(t *testing.T) {
	t.Parallel()
	root := writeRepo(t, moduleRepo(checkModules(), checkFiles()))
	mustWrite(t, root)
	markers := func(t *testing.T) map[string]string {
		t.Helper()
		got := outputs(t, root)
		delete(got, fixtureLint)
		delete(got, fixtureBase)
		return got
	}
	written, err := tables.LintPackages(root)
	if err != nil {
		t.Fatal(err)
	}
	want := markerFiles(t, written...)
	if got := markers(t); len(want) < 4 || !maps.Equal(got, want) {
		t.Fatalf("write's markers are %v, want one for each pattern of LintPackages, named by the pattern: %v", got, want)
	}

	gone, asks := lintPackagesDir+"/internal--dispatch--zzgone", lintPackagesDir+"/internal--dispatch--asks"
	putFiles(t, root, map[string]string{
		tables.EnvoyTree + "/" + gone: "./internal/dispatch/zzgone/...\n",
		tables.EnvoyTree + "/" + asks: "./internal/dispatch/zzother/...\n",
	})
	_, exact := checkBoth(t, root)
	requireFailure(t, exact, gone+" is a marker that write does not write",
		asks+" differs from the marker that write writes, which holds ./internal/dispatch/asks/...", "the remedy: "+remedy)
	status, stdout, stderr := runCommandOutput(t, root, "write")
	if w := "wrote " + asks + "\nremoved " + gone + "\n"; status != 0 || stdout != w {
		t.Errorf("write exits %d, says %q, %q; want 0 and %q", status, stdout, stderr, w)
	}
	if got := markers(t); !maps.Equal(got, want) {
		t.Errorf("the markers after write are %v, want %v", got, want)
	}
	_, exact = checkBoth(t, root)
	requirePasses(t, exact)

	t.Run("two patterns whose markers have one name", func(t *testing.T) {
		t.Parallel()
		if markers, err := lintMarkers([]string{"./internal/a--b/...", "./internal/a/b/..."}); err == nil || !strings.Contains(err.Error(), lintPackagesDir+"/internal--a--b") {
			t.Errorf("lintMarkers = %v, %v; want an error that names the marker %s/internal--a--b", markers, err, lintPackagesDir)
		}
	})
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
		{"an argument to check but --exact", "", []string{"check", "--fast"}, 2, "check takes no argument but --exact"},
		{"an argument to patterns", "", []string{"patterns", "extra"}, 2, "patterns takes no argument"},
		{"an argument to lint but --exact and --golangci-lint", "", []string{"lint", "extra"}, 2, "lint takes no argument but --exact and --golangci-lint <path>"},
		{"--golangci-lint with no path", "", []string{"lint", "--golangci-lint"}, 2, "lint takes no argument but --exact and --golangci-lint <path>"},
		{"--golangci-lint= with no path", "", []string{"lint", "--golangci-lint="}, 2, "lint takes no argument but --exact and --golangci-lint <path>"},
		{"--exact twice", "", []string{"lint", "--exact", "--exact"}, 2, "lint takes no argument but --exact and --golangci-lint <path>"},
		{"build-golangci-lint with no path", "", []string{"build-golangci-lint"}, 2, "build-golangci-lint takes the path of the executable to build"},
		{"build-golangci-lint with two paths", "", []string{"build-golangci-lint", "a", "b"}, 2, "build-golangci-lint takes the path of the executable to build"},
		{"lint without go.mod", tables.EnvoyTree + "/go.mod", []string{"lint"}, 1, "go.mod is absent"},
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
