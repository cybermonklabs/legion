package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

func TestTheBaselineParserRefusesEachMalformedLine(t *testing.T) {
	t.Parallel()
	modules := map[string]bool{"lib": true, "asks": true}
	listFor := func(crossing bool) importList {
		if crossing {
			return crossingList
		}
		return baselineList
	}
	for _, tc := range []struct {
		name, text, want string
		// crossing says that the text is the crossing list's, and not the baseline's.
		crossing bool
	}{
		{name: "three fields", text: "internal/dispatch/asks internal/dispatch/api INFRA-1\n", want: "has 3"},
		{name: "five fields", text: "internal/dispatch/asks internal/dispatch/api dispatch-module-order-asks INFRA-1 extra\n", want: "has 5"},
		{name: "a blank line", text: "\n", want: "has 0"},
		{name: "a rule of no form write makes", text: "internal/dispatch/asks internal/dispatch/api dispatch-nothing INFRA-1\n", want: "the rule dispatch-nothing is of no form that write makes"},
		{name: "a use case with no name", text: "internal/dispatch/asks internal/dispatch/api dispatch-usecase- INFRA-1\n", want: "the rule dispatch-usecase- is of no form"},
		{name: "an order rule of no module note", text: "internal/dispatch/asks internal/dispatch/api dispatch-module-order-zz INFRA-1\n", want: "no module note dispatch-zz.md"},
		{name: "a contract rule of no module note", text: "internal/dispatch/asks internal/dispatch/api dispatch-contract-zz INFRA-1\n", want: "no module note dispatch-zz.md"},
		{name: "a key in lower case", text: "internal/dispatch/asks internal/dispatch/api dispatch-module-order-asks infra-1\n", want: `the remover "infra-1" is neither an issue key`},
		{name: "a key with no number", text: "internal/dispatch/asks internal/dispatch/api dispatch-module-order-asks INFRA\n", want: `the remover "INFRA" is neither`},
		{name: "a key with a leading zero", text: "internal/dispatch/asks internal/dispatch/api dispatch-module-order-asks INFRA-01\n", want: `the remover "INFRA-01" is neither`},
		{name: "a link for a key", text: "internal/dispatch/asks internal/dispatch/api dispatch-module-order-asks dispatch://INFRA-1\n", want: "is neither an issue key, <PROJECT>-<number>, nor a plan part's name"},
		{name: "a part name of one word", text: "internal/dispatch/asks internal/dispatch/api dispatch-module-order-asks rmcut\n", want: `the remover "rmcut" is neither`},
		{name: "a part name in capitals", text: "internal/dispatch/asks internal/dispatch/api dispatch-module-order-asks Rm-cut-rest\n", want: `the remover "Rm-cut-rest" is neither`},
		{name: "a part name joined by _", text: "internal/dispatch/asks internal/dispatch/api dispatch-module-order-asks rm_cut_rest\n", want: `the remover "rm_cut_rest" is neither`},
		{name: "a part name with an empty word", text: "internal/dispatch/asks internal/dispatch/api dispatch-module-order-asks rm--rest\n", want: `the remover "rm--rest" is neither`},
		{name: "a part name that ends in -", text: "internal/dispatch/asks internal/dispatch/api dispatch-module-order-asks rm-cut-\n", want: `the remover "rm-cut-" is neither`},
		{name: "two lines for one pair and rule", text: "internal/dispatch/asks internal/dispatch/api dispatch-module-order-asks INFRA-1\ninternal/dispatch/asks internal/dispatch/api dispatch-module-order-asks rm-cut-rest\n", want: "baseline.txt:2: line 1 names the same import"},
		{name: "a crossing rule in the baseline", text: "internal/dispatch/asks/asks.go internal/bus " + reachesRule + " rm-cut-rest\n", want: "the rule " + reachesRule + " is a crossing rule, whose lines are in " + crossingListFile},
		{name: "a file for a module rule's importer", text: "internal/dispatch/asks/asks.go internal/dispatch/api dispatch-module-order-asks INFRA-1\n", want: `the importer "internal/dispatch/asks/asks.go" is a Go file's path, and a line of a module rule names the importing package's directory`},
		{name: "a module rule in the crossing list", crossing: true, text: "internal/dispatch/asks/asks.go internal/dispatch/api dispatch-module-order-asks INFRA-1\n", want: "the rule dispatch-module-order-asks is no crossing rule"},
		{name: "a package for a crossing rule's importer", crossing: true, text: "internal/dispatch/asks internal/bus " + reachesRule + " rm-cut-rest\n", want: `the importer "internal/dispatch/asks" is no Go file's path, and a line of a crossing rule names the importing file`},
		{name: "two lines for one file, package and rule", crossing: true, text: "cmd/listener/a_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener\ncmd/listener/a_test.go internal/dispatch/asks " + stayRule + " rm-cut-rest\n", want: "baseline.txt:2: line 1 names the same import"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if lines, err := parseList("baseline.txt", []byte(tc.text), modules, listFor(tc.crossing)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("parseList(%q) = %v, %v; want an error with %q", tc.text, lines, err, tc.want)
			}
		})
	}

	for _, tc := range []struct {
		name     string
		crossing bool
		lines    []string
	}{
		{"every form write makes, in the baseline", false, []string{
			"internal/dispatch/text internal/dispatch/asks dispatch-module-order-lib INFRA-7487",
			"internal/dispatch/asks internal/dispatch/api dispatch-module-order-asks INFRA-7501",
			"internal/dispatch/asks internal/dispatch/api dispatch-contract-asks INFRA-7501",
			"internal/dispatch/usecases/group/op github.com/jackc/pgx/v5 dispatch-usecase-group-op INFRA-7500",
			"internal/dispatch/text internal/clock/clocktest dispatch-test-support-from-tests-only rm-cut-rest",
			"internal/dispatch/text internal/pglisten dispatch-lib-envoy-packages INFRA-7488",
			"dispatchwire/asks net/http dispatch-wire-families rm-cut-after-bus",
		}},
		{"every crossing rule, in the crossing list", true, []string{
			"loadtest/run.go internal/bus " + reachesRule + " rm-cut-after-bus",
			"loadtest/oauth_test.go internal/cipher/oauthwire " + cipherRule + " INFRA-6724",
			"infra/core/core.go internal/dispatch/text " + stayRule + " rm-cut-envoy-infra",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			text := strings.Join(tc.lines, "\n") + "\n"
			lines, err := parseList("baseline.txt", []byte(text), modules, listFor(tc.crossing))
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, line := range lines {
				got = append(got, line.String())
			}
			want := slices.Sorted(slices.Values(tc.lines))
			if !slices.Equal(got, want) {
				t.Errorf("parseList gives %v, want the same lines sorted: %v", got, want)
			}
			if formatted := string(formatBaseline(lines)); formatted != strings.Join(want, "\n")+"\n" {
				t.Errorf("formatBaseline gives %q", formatted)
			}
		})
	}

	t.Run("a malformed baseline fails write", func(t *testing.T) {
		t.Parallel()
		files := fixture(map[string]string{fixtureBase: "internal/dispatch/asks internal/dispatch/api INFRA-1\n"})
		root := writeRepo(t, files)
		if status, stderr := runCommand(t, root, "write"); status != 1 || !strings.Contains(stderr, baselineFile+":1:") {
			t.Errorf("write over a baseline line of three fields exits %d: %s; want 1, naming %s:1", status, stderr, baselineFile)
		}
	})

	t.Run("a malformed crossing list fails write", func(t *testing.T) {
		t.Parallel()
		files := fixture(map[string]string{fixtureCrossingList: "loadtest internal/bus " + reachesRule + " rm-cut-after-bus\n"})
		root := writeRepo(t, files)
		if status, stderr := runCommand(t, root, "write"); status != 1 || !strings.Contains(stderr, crossingListFile+":1:") {
			t.Errorf("write over a crossing line that names a package exits %d: %s; want 1, naming %s:1", status, stderr, crossingListFile)
		}
	})
}

func TestTheKitListRefusesEachMalformedLine(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, text, want string }{
		{"a blank line", "internal/clock\n\n", "shared-kits.txt:2: a line holds one package path under packages/envoy's internal/"},
		{"two fields", "internal/clock internal/fold\n", "shared-kits.txt:1: a line holds one package path"},
		{"a path outside internal/", "going\n", `shared-kits.txt:1: "going" is no package path under packages/envoy's internal/`},
		{"internal/ itself", "internal\n", `shared-kits.txt:1: "internal" is no package path`},
		{"a path with ..", "internal/../going\n", `shared-kits.txt:1: "internal/../going" is no package path`},
		{"a path with a trailing /", "internal/clock/\n", `shared-kits.txt:1: "internal/clock/" is no package path`},
		{"a name twice", "internal/clock\ninternal/clock\n", "shared-kits.txt:2: line 1 names the kit internal/clock"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if kits, err := parseKits("shared-kits.txt", []byte(tc.text)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("parseKits(%q) = %v, %v; want an error with %q", tc.text, kits, err, tc.want)
			}
		})
	}
	t.Run("a list out of order", func(t *testing.T) {
		t.Parallel()
		kits, err := parseKits("shared-kits.txt", []byte("internal/testpg/testdb\ninternal/clock\ninternal/clock/clocktest\n"))
		if want := []string{"internal/clock", "internal/clock/clocktest", "internal/testpg/testdb"}; err != nil || !slices.Equal(kits, want) {
			t.Errorf("parseKits gives %v, %v; want %v, sorted", kits, err, want)
		}
		if got := string(formatKits(kits)); got != "internal/clock\ninternal/clock/clocktest\ninternal/testpg/testdb\n" {
			t.Errorf("formatKits gives %q", got)
		}
	})
}

func TestABaselineLineMatchesOnlyItsImport(t *testing.T) {
	t.Parallel()
	type checked struct {
		line      baselineLine
		exclusion exclusion
		// importPath is the imported package's import path.
		importPath string
	}
	var rows []checked

	repo, err := findRepository(realEnvoy(t))
	if err != nil {
		t.Fatal(err)
	}
	real, err := buildModel(repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(real.Exclusions) != len(real.Baseline) || len(real.CrossingExclusions) != len(real.Crossing) {
		t.Fatalf("the real baseline has %d lines and the crossing list %d, and write makes %d and %d exclusions",
			len(real.Baseline), len(real.Crossing), len(real.Exclusions), len(real.CrossingExclusions))
	}
	for i, line := range real.Baseline {
		rows = append(rows, checked{line, real.Exclusions[i], importPathOf(repo, line.Imported)})
	}
	for i, line := range real.Crossing {
		rows = append(rows, checked{line, real.CrossingExclusions[i], importPathOf(repo, line.Imported)})
	}

	root := writeRepo(t, moduleRepo(map[string]*moduleSpec{
		"lib":    {nil, []string{dispatchDir + "/text"}},
		"github": {[]string{"dispatch-lib"}, []string{dispatchDir + "/githubapi"}},
		"api":    {[]string{"dispatch-lib", "dispatch-github"}, []string{dispatchDir + "/api"}},
	}, map[string]string{
		fixtureBase: strings.Join([]string{
			"internal/dispatch/githubapi internal/dispatch/api dispatch-module-order-github INFRA-7487",
			"internal/dispatch/text github.com/jackc/pgx/v5 dispatch-module-order-lib INFRA-7488",
		}, "\n") + "\n",
		fixtureCrossingList:                                  "internal/dispatch/githubapi/githubapi.go internal/cipher/oauthwire dispatch-cipher-published-only INFRA-7329\n",
		dispatchDir + "/api/api.go":                          "package api\n",
		dispatchDir + "/githubapi/githubapi.go":              "package githubapi\n",
		dispatchDir + "/text/text.go":                        "package text\n",
		tables.EnvoyTree + "/internal/cipher/oauthwire/o.go": "package oauthwire\n",
	}))
	mustWrite(t, root)
	_, exclusions := readFixtureLint(t, root)
	_, crossingExclusions := readFixtureFile(t, root, fixtureCrossing)
	fixtureRepo, err := findRepository(root + "/" + tables.EnvoyTree)
	if err != nil {
		t.Fatal(err)
	}
	fixtureModel, err := buildModel(fixtureRepo)
	if err != nil {
		t.Fatal(err)
	}
	if len(exclusions) != 3 || !slices.Equal(exclusions[1:], fixtureModel.Exclusions) {
		t.Fatalf("the fixture's lint file holds the depguard exclusions %v, want the hand-written one and then %v", exclusions, fixtureModel.Exclusions)
	}
	if len(crossingExclusions) != 1 || !slices.Equal(crossingExclusions, fixtureModel.CrossingExclusions) {
		t.Fatalf("the fixture's crossing file holds the depguard exclusions %v, want %v", crossingExclusions, fixtureModel.CrossingExclusions)
	}
	for i, line := range fixtureModel.Crossing {
		rows = append(rows, checked{line, fixtureModel.CrossingExclusions[i], importPathOf(fixtureRepo, line.Imported)})
	}
	for i, line := range fixtureModel.Baseline {
		rows = append(rows, checked{line, fixtureModel.Exclusions[i], importPathOf(fixtureRepo, line.Imported)})
	}
	if got := rows[len(rows)-1].exclusion.Text; got != `^import 'github\.com/jackc/pgx/v5' is not allowed from list 'dispatch-module-order-lib'` {
		t.Errorf("the exclusion text of an import outside this Go module is %s", got)
	}

	for _, row := range rows {
		path, text := regexp.MustCompile(row.exclusion.Path), regexp.MustCompile(row.exclusion.Text)
		// A module rule's line holds its package's own files, and a crossing rule's its file alone.
		files := map[string]bool{
			row.line.Importer + "/x.go":            true,
			row.line.Importer + "/below/x.go":      false,
			row.line.Importer + "zz/x.go":          false,
			"other/" + row.line.Importer + "/x.go": false,
			row.line.Importer + "/x.go.orig":       false,
		}
		if listOf(row.line.Rule) == crossingList {
			dir := filepath.Dir(row.line.Importer)
			files = map[string]bool{
				row.line.Importer:                                      true,
				dir + "/zzother.go":                                    false,
				"other/" + row.line.Importer:                           false,
				row.line.Importer + ".orig":                            false,
				dir + "/below/zzother_test.go":                         false,
				strings.TrimSuffix(row.line.Importer, ".go") + "zz.go": false,
			}
		}
		for file, want := range files {
			if got := path.MatchString(file); got != want {
				t.Errorf("%s: path %s matches %s: %v, want %v", row.line, row.exclusion.Path, file, got, want)
			}
		}
		otherRule := cipherRule
		if row.line.Rule == cipherRule {
			otherRule = testSupportRule
		}
		for message, want := range map[string]bool{
			depguardMessage(row.importPath, row.line.Rule):              true,
			depguardMessage(row.importPath, row.line.Rule) + ": a desc": true,
			// A path no package holds, so no line of the real baseline names it.
			depguardMessage("github.com/sjawhar/envoy/internal/dispatch/nolinenamesthis", row.line.Rule): false,
			depguardMessage(row.importPath, otherRule):                                                   false,
			depguardMessage(row.importPath+"code", row.line.Rule):                                        false,
			depguardMessage(row.importPath+"/below", row.line.Rule):                                      false,
		} {
			if got := text.MatchString(message); got != want {
				t.Errorf("%s: text %s matches %q: %v, want %v", row.line, row.exclusion.Text, message, got, want)
			}
		}
	}
}

// importPathOf gives the import path of a baseline line's imported package: a directory of
// packages/envoy is a package of its Go module, and any other path is an import path as written.
func importPathOf(repo repository, imported string) string {
	if info, err := os.Stat(filepath.Join(repo.envoy, filepath.FromSlash(imported))); err == nil && info.IsDir() {
		return repo.modulePath + "/" + imported
	}
	return imported
}
