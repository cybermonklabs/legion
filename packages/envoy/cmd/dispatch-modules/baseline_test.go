package main

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

func TestTheBaselineParserRefusesEachMalformedLine(t *testing.T) {
	t.Parallel()
	modules := map[string]bool{"lib": true, "asks": true}
	for _, tc := range []struct {
		name, text, want string
	}{
		{"three fields", "internal/dispatch/asks internal/dispatch/api INFRA-1\n", "has 3"},
		{"five fields", "internal/dispatch/asks internal/dispatch/api dispatch-module-order-asks INFRA-1 extra\n", "has 5"},
		{"a blank line", "\n", "has 0"},
		{"a rule of no form write makes", "internal/dispatch/asks internal/dispatch/api dispatch-nothing INFRA-1\n", "the rule dispatch-nothing is of no form that write makes"},
		{"a use case with no name", "internal/dispatch/asks internal/dispatch/api dispatch-usecase- INFRA-1\n", "the rule dispatch-usecase- is of no form"},
		{"an order rule of no module note", "internal/dispatch/asks internal/dispatch/api dispatch-module-order-zz INFRA-1\n", "no module note dispatch-zz.md"},
		{"a contract rule of no module note", "internal/dispatch/asks internal/dispatch/api dispatch-contract-zz INFRA-1\n", "no module note dispatch-zz.md"},
		{"a key in lower case", "internal/dispatch/asks internal/dispatch/api dispatch-module-order-asks infra-1\n", `the issue key "infra-1" is not <PROJECT>-<number>`},
		{"a key with no number", "internal/dispatch/asks internal/dispatch/api dispatch-module-order-asks INFRA\n", `the issue key "INFRA" is not`},
		{"a key with a leading zero", "internal/dispatch/asks internal/dispatch/api dispatch-module-order-asks INFRA-01\n", `the issue key "INFRA-01" is not`},
		{"a link for a key", "internal/dispatch/asks internal/dispatch/api dispatch-module-order-asks dispatch://INFRA-1\n", "is not <PROJECT>-<number>"},
		{"two lines for one pair and rule", "internal/dispatch/asks internal/dispatch/api dispatch-module-order-asks INFRA-1\ninternal/dispatch/asks internal/dispatch/api dispatch-module-order-asks INFRA-2\n", "baseline.txt:2: line 1 names the same import"},
		{"a crossing rule in the module baseline", "loadtest internal/cipher/oauthwire dispatch-cipher-published-only INFRA-1\n", "belongs in " + crossingListFile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if lines, err := parseBaseline("baseline.txt", []byte(tc.text), modules); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("parseBaseline(%q) = %v, %v; want an error with %q", tc.text, lines, err, tc.want)
			}
		})
	}

	t.Run("every form write makes", func(t *testing.T) {
		t.Parallel()
		text := strings.Join([]string{
			"internal/dispatch/text internal/dispatch/asks dispatch-module-order-lib INFRA-7487",
			"internal/dispatch/asks internal/dispatch/api dispatch-module-order-asks INFRA-7501",
			"internal/dispatch/asks internal/dispatch/api dispatch-contract-asks INFRA-7501",
			"internal/dispatch/usecases/group/op github.com/jackc/pgx/v5 dispatch-usecase-group-op INFRA-7500",
			"internal/dispatch/text internal/clock/clocktest dispatch-test-support-from-tests-only INFRA-7487",
			"internal/dispatch/text internal/pglisten dispatch-lib-envoy-packages INFRA-7488",
			"dispatchwire/asks net/http dispatch-wire-families INFRA-7104",
		}, "\n") + "\n"
		lines, err := parseBaseline("baseline.txt", []byte(text), modules)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, line := range lines {
			got = append(got, line.String())
		}
		want := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("parseBaseline gives %v, want the same lines sorted: %v", got, want)
		}
		if formatted := string(formatBaseline(lines)); formatted != strings.Join(want, "\n")+"\n" {
			t.Errorf("formatBaseline gives %q", formatted)
		}
	})

	t.Run("a malformed baseline fails write", func(t *testing.T) {
		t.Parallel()
		files := fixture(map[string]string{fixtureBase: "internal/dispatch/asks internal/dispatch/api INFRA-1\n"})
		root := writeRepo(t, files)
		if status, stderr := runCommand(t, root, "write"); status != 1 || !strings.Contains(stderr, baselineFile+":1:") {
			t.Errorf("write over a baseline line of three fields exits %d: %s; want 1, naming %s:1", status, stderr, baselineFile)
		}
	})
}

func TestABaselineLineMatchesOnlyItsImport(t *testing.T) {
	t.Parallel()
	message := func(importPath, rule string) string {
		return "import '" + importPath + "' is not allowed from list '" + rule + "'"
	}
	lines := []struct {
		importer, importPath, rule string
	}{
		{"internal/dispatch/githubapi", fixtureMod + "/internal/dispatch/api", orderPrefix + "github"},
		{"internal/dispatch/githubapi", fixtureMod + "/internal/dispatch/model", libEnvoyRule},
		{"internal/dispatch/text", "github.com/jackc/pgx/v5", orderPrefix + "lib"},
	}
	root := writeRepo(t, moduleRepo(map[string]*moduleSpec{
		"lib":    {nil, []string{dispatchDir + "/text"}},
		"github": {[]string{"dispatch-lib"}, []string{dispatchDir + "/githubapi"}},
		"api":    {[]string{"dispatch-lib", "dispatch-github"}, []string{dispatchDir + "/api"}},
	}, map[string]string{
		fixtureBase: strings.Join([]string{
			"internal/dispatch/githubapi internal/dispatch/api dispatch-module-order-github INFRA-7487",
			"internal/dispatch/githubapi internal/dispatch/model dispatch-lib-envoy-packages INFRA-7488",
			"internal/dispatch/text github.com/jackc/pgx/v5 dispatch-module-order-lib INFRA-7488",
		}, "\n") + "\n",
		dispatchDir + "/api/api.go":                          "package api\n",
		dispatchDir + "/githubapi/githubapi.go":              "package githubapi\n",
		dispatchDir + "/text/text.go":                        "package text\n",
		tables.EnvoyTree + "/internal/cipher/oauthwire/o.go": "package oauthwire\n",
	}))
	mustWrite(t, root)
	_, exclusions := readConfig(t, root)
	var compiledList []compiledExclusion
	for _, e := range exclusions {
		compiledList = append(compiledList, compiledExclusion{regexp.MustCompile(e.Path), regexp.MustCompile(e.Text)})
	}
	dropped := func(file, msg string) bool {
		return slices.ContainsFunc(compiledList, func(e compiledExclusion) bool { return e.path.MatchString(file) && e.text.MatchString(msg) })
	}

	for _, line := range lines {
		otherRule := cipherRule
		for _, tc := range []struct {
			file, msg string
			want      bool
		}{
			{line.importer + "/x.go", message(line.importPath, line.rule), true},
			{line.importer + "/x.go", message(line.importPath, line.rule) + ": a desc", true},
			{line.importer + "/below/x.go", message(line.importPath, line.rule), false},
			{line.importer + "zz/x.go", message(line.importPath, line.rule), false},
			{"other/" + line.importer + "/x.go", message(line.importPath, line.rule), false},
			{line.importer + "/x.go.orig", message(line.importPath, line.rule), false},
			{line.importer + "/x.go", message(fixtureMod+"/internal/dispatch/nolinenamesthis", line.rule), false},
			{line.importer + "/x.go", message(line.importPath, otherRule), false},
			{line.importer + "/x.go", message(line.importPath+"code", line.rule), false},
			{line.importer + "/x.go", message(line.importPath+"/below", line.rule), false},
		} {
			if got := dropped(tc.file, tc.msg); got != tc.want {
				t.Errorf("the exclusions %v drop %q in %s: %v, want %v", exclusions, tc.msg, tc.file, got, tc.want)
			}
		}
	}
}

func TestBaselineRuleFormsExcludeCrossingRules(t *testing.T) {
	t.Parallel()
	for _, rule := range []string{cipherRule, reachesRule, stayRule} {
		if err := ruleForm(rule, nil); err == nil {
			t.Errorf("module baseline accepted crossing rule %s", rule)
		}
	}
}

func TestABaselineCrossingRuleIsOneError(t *testing.T) {
	t.Parallel()
	for _, rule := range []string{cipherRule, reachesRule, stayRule} {
		text := "loadtest internal/cipher/oauthwire " + rule + " INFRA-1\n"
		_, err := parseBaseline("baseline.txt", []byte(text), nil)
		if err == nil || strings.Count(err.Error(), "baseline.txt:1:") != 1 || !strings.Contains(err.Error(), "belongs in "+crossingListFile) {
			t.Errorf("parseBaseline(%q) = %v; want one error that the crossing rule belongs in %s", text, err, crossingListFile)
		}
	}
}
