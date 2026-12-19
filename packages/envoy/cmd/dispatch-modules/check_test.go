package main

import (
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

// checkModules are the module notes of TestCheckNamesEachRefusedNoteSet's fixture: an order of
// eleven modules with no order problem.
func checkModules() map[string]*moduleSpec {
	domains := []string{"dispatch-lib", "dispatch-platform", "dispatch-projects", "dispatch-graph", "dispatch-asks", "dispatch-posts", "dispatch-deploys"}
	return map[string]*moduleSpec{
		"lib":      {nil, []string{dispatchDir + "/text", tables.WireRoot, tables.WireRoot + "/events"}},
		"platform": {[]string{"dispatch-lib"}, []string{dispatchDir + "/outbox", dispatchDir + "/accesslog"}},
		"projects": {[]string{"dispatch-lib", "dispatch-platform"}, []string{dispatchDir + "/access"}},
		"graph":    {[]string{"dispatch-lib"}, []string{dispatchDir + "/graphstore"}},
		"asks":     {[]string{"dispatch-lib", "dispatch-platform", "dispatch-graph"}, []string{dispatchDir + "/asks", tables.WireRoot + "/asks", tables.WireRoot + "/events/asks.go"}},
		"posts":    {[]string{"dispatch-asks"}, []string{dispatchDir + "/outbox/copyrule"}},
		"deploys":  {[]string{"dispatch-lib"}, []string{tables.EnvoyTree + "/internal/cistore/reader.go"}},
		"model":    {[]string{"dispatch-lib"}, []string{dispatchDir + "/model"}},
		"api":      {append([]string{"dispatch-model"}, domains...), []string{dispatchDir + "/api"}},
		"app":      {append([]string{"dispatch-model", "dispatch-api"}, domains...), []string{dispatchDir + "/app", tables.EnvoyTree + "/cmd/dispatch"}},
		"loadtest": {[]string{"dispatch-lib"}, []string{tables.EnvoyTree + "/loadtest"}},
	}
}

// checkFiles are the Go files and the baseline of that fixture: one package for each claim that
// is not a wire family or an events file, and access's baselined import of model. cmd/dispatch is
// there so that ./cmd/dispatch/..., which write always lists, covers a package.
func checkFiles() map[string]string {
	return map[string]string{
		dispatchDir + "/text/text.go":                     "package text\n",
		dispatchDir + "/text/origins.go":                  "package text\n",
		dispatchDir + "/outbox/outbox.go":                 "package outbox\n",
		dispatchDir + "/outbox/copyrule/copyrule.go":      "package copyrule\n",
		dispatchDir + "/accesslog/accesslog.go":           "package accesslog\n",
		dispatchDir + "/access/access.go":                 "package access\n\nimport _ \"" + fixtureMod + "/internal/dispatch/model\"\n",
		dispatchDir + "/graphstore/graphstore.go":         "package graphstore\n",
		dispatchDir + "/asks/asks.go":                     "package asks\n",
		dispatchDir + "/model/model.go":                   "package model\n",
		dispatchDir + "/api/api.go":                       "package api\n",
		dispatchDir + "/app/app.go":                       "package app\n",
		tables.EnvoyTree + "/cmd/dispatch/main.go":        "package main\n",
		tables.EnvoyTree + "/loadtest/loadtest.go":        "package loadtest\n",
		tables.EnvoyTree + "/internal/cistore/reader.go":  "package cistore\n",
		tables.EnvoyTree + "/internal/cistore/cistore.go": "package cistore\n",
		fixtureBase: "internal/dispatch/access internal/dispatch/model dispatch-module-order-projects INFRA-1\n",
	}
}

// checkResult is what check or check --exact gave.
type checkResult struct {
	args           []string
	status         int
	stdout, stderr string
}

func (r checkResult) String() string {
	return fmt.Sprintf("%v exits %d, stdout %q, stderr %q", r.args, r.status, r.stdout, r.stderr)
}

// checkBoth runs check and check --exact in the fixture, each in a goroutine of its own, and gives
// their results in that order. The two only read the tree: run takes the directory as an argument,
// runCheck writes no file and starts no process, and what they share is read-only but for stdTops'
// sync.OnceValues and the sync.Maps of scalar and globRegexp. runCommandOutput calls t.Helper alone,
// which any goroutine may call, and no t.Fatal, which only the test's goroutine may call (Go
// 1.27.3's testing (*common).FailNow).
func checkBoth(t *testing.T, root string) (checkResult, checkResult) {
	t.Helper()
	var results [2]checkResult
	var wg sync.WaitGroup
	for i, args := range [][]string{{"check"}, {"check", "--exact"}} {
		wg.Go(func() {
			status, stdout, stderr := runCommandOutput(t, root, args...)
			results[i] = checkResult{args, status, stdout, stderr}
		})
	}
	wg.Wait()
	return results[0], results[1]
}

// warnings gives the lines of stdout that start with "warning:".
func warnings(stdout string) []string {
	var lines []string
	for line := range strings.Lines(stdout) {
		if strings.HasPrefix(line, "warning:") {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	return lines
}

// requirePasses holds that a check result passed, with exactly the warnings want, in any order.
func requirePasses(t *testing.T, r checkResult, want ...string) {
	t.Helper()
	got := warnings(r.stdout)
	slices.Sort(got)
	want = slices.Sorted(slices.Values(want))
	if r.status != 0 || r.stderr != "" || !slices.Equal(got, want) {
		t.Errorf("%s; want 0 with the warnings %q", r, want)
	}
}

// requireFailure holds that a check result failed, naming each of want.
func requireFailure(t *testing.T, r checkResult, want ...string) {
	t.Helper()
	if r.status != 1 {
		t.Errorf("%s; want 1", r)
	}
	for _, w := range want {
		if !strings.Contains(r.stderr, w) {
			t.Errorf("%s; want the failure %q", r, w)
		}
	}
}

// committedLine is check's failure for a section of the lint file that holds a line.
func committedLine(s section) string {
	return fmt.Sprintf("%s: %s holds a line, and `go run ./cmd/dispatch-modules lint` fills that section in the copy it lints with", lintFile, s.name)
}

// editSections commits, between the fixture's markers, edit applied to the rules and the
// exclusions that lint fills there (mustConfig), printed as lint prints them.
func editSections(t *testing.T, root string, edit func(rules []rule, exclusions []exclusion) ([]rule, []exclusion)) {
	t.Helper()
	file := filepath.Join(root, filepath.FromSlash(fixtureLint))
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	read, err := readSections(lintFile, mustConfig(t, root))
	if err != nil {
		t.Fatal(err)
	}
	rules, exclusions := edit(read.rules, read.exclusions)
	data, err = fillSections(lintFile, data, rules, exclusions)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// editRule applies edit to the rule named name, which must be there.
func editRule(t *testing.T, name string, edit func(*rule)) func([]rule, []exclusion) ([]rule, []exclusion) {
	return func(rules []rule, exclusions []exclusion) ([]rule, []exclusion) {
		i := slices.IndexFunc(rules, func(r rule) bool { return r.Name == name })
		if i < 0 {
			t.Fatalf("the committed section holds no rule %s", name)
		}
		edit(&rules[i])
		return rules, exclusions
	}
}

// editText rewrites one file of the fixture.
func editText(t *testing.T, root, name string, edit func(string) string) {
	t.Helper()
	file := filepath.Join(root, filepath.FromSlash(name))
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(edit(string(data))), 0o644); err != nil {
		t.Fatal(err)
	}
}

// swapLines swaps the first two lines of a file's text.
func swapLines(text string) string {
	lines := strings.SplitAfter(text, "\n")
	lines[0], lines[1] = lines[1], lines[0]
	return strings.Join(lines, "")
}

// writePastRefusal writes write's outputs for the fixture's notes whatever their order problems,
// as the generator makes them past write's refusal.
func writePastRefusal(t *testing.T, root string) {
	t.Helper()
	repo, err := findRepository(filepath.Join(root, tables.EnvoyTree))
	if err != nil {
		t.Fatal(err)
	}
	set, err := tables.ReadModules(os.DirFS(repo.root))
	if err != nil {
		t.Fatal(err)
	}
	m, err := makeModel(repo, set)
	if err != nil {
		t.Fatal(err)
	}
	outputs, err := outputsOf(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := putOutputs(repo, outputs, io.Discard); err != nil {
		t.Fatal(err)
	}
}

func TestCheckNamesEachRefusedNoteSet(t *testing.T) {
	t.Parallel()
	own := fixtureMod + "/internal/dispatch/"
	addDeps := func(id string, deps ...string) func(map[string]*moduleSpec) {
		return func(modules map[string]*moduleSpec) { modules[id].deps = append(modules[id].deps, deps...) }
	}
	addClaims := func(id string, claims ...string) func(map[string]*moduleSpec) {
		return func(modules map[string]*moduleSpec) { modules[id].claims = append(modules[id].claims, claims...) }
	}
	put := func(files map[string]string) func(*testing.T, string) {
		return func(t *testing.T, root string) { putFiles(t, root, files) }
	}

	for _, tc := range []struct {
		name string
		// notes changes the notes after write ran over the fixture; order says that it gives the
		// notes an order problem or a load error, which write refuses too.
		notes func(map[string]*moduleSpec)
		order bool
		// after changes the tree or the committed outputs after write ran.
		after func(*testing.T, string)
		want  []string
		// absent is text that no failure of check may hold.
		absent string
	}{
		{name: "a depends_on cycle", notes: addDeps("asks", "dispatch-posts"), order: true,
			want: []string{"the depends_on edges of the module notes make a cycle: dispatch-asks -> dispatch-posts -> dispatch-asks"}},
		{name: "dispatch-lib names a module", notes: addDeps("lib", "dispatch-loadtest"), order: true,
			want: []string{"dispatch-lib.md: depends_on names the module note dispatch-loadtest, and lib imports no module"}},
		{name: "dispatch-platform names graph", notes: addDeps("platform", "dispatch-graph"), order: true, absent: "cycle",
			want: []string{"dispatch-platform.md: depends_on names the module note dispatch-graph, and platform imports no module but lib"}},
		{name: "a note other than app and api names model", notes: addDeps("asks", "dispatch-model"), order: true,
			want: []string{"dispatch-asks.md: the closure of asks holds model, by dispatch-asks -> dispatch-model"}},
		{name: "a file claim of platform inside a claim of posts inside a claim of platform",
			notes: addClaims("platform", dispatchDir+"/outbox/copyrule/zz.go"), order: true,
			after: put(map[string]string{dispatchDir + "/outbox/copyrule/zz.go": "package copyrule\n"}),
			want: []string{fmt.Sprintf("the claim %q (dispatch-platform.md) lies inside the claim %q (dispatch-posts.md), which lies inside the claim %q (dispatch-platform.md)",
				dispatchDir+"/outbox/copyrule/zz.go", dispatchDir+"/outbox/copyrule", dispatchDir+"/outbox")}},
		{name: "a claim of another module's family", notes: addClaims("asks", tables.WireRoot+"/posts"), order: true,
			want: []string{fmt.Sprintf("dispatch-asks.md: the claim %q is under %s", tables.WireRoot+"/posts", tables.WireRoot)}},
		{name: "asks claims events/issues.go", notes: addClaims("asks", tables.WireRoot+"/events/issues.go"), order: true,
			want: []string{fmt.Sprintf("dispatch-asks.md: the claim %q is under %s", tables.WireRoot+"/events/issues.go", tables.WireRoot)}},
		{name: "asks claims the events directory", notes: addClaims("asks", tables.WireRoot+"/events"), order: true,
			want: []string{fmt.Sprintf("%q is claimed by both dispatch-asks.md and dispatch-lib.md", tables.WireRoot+"/events")}},
		{name: "two notes on one path", order: true,
			after: put(map[string]string{tables.ArchitectureDir + "/dispatch-zztwo.md": noteText("dispatch-graph", nil, dispatchDir+"/asks")}),
			want:  []string{fmt.Sprintf("%q is claimed by both dispatch-asks.md and dispatch-zztwo.md", dispatchDir+"/asks")}},
		{name: "the lint file committed with its sections filled", after: func(t *testing.T, root string) {
			putFiles(t, root, map[string]string{fixtureLint: string(mustConfig(t, root))})
		}, want: []string{committedLine(rulesSection), committedLine(exclusionsSection)}},
		{name: "a list without the pattern of a package that no other line covers",
			after: func(t *testing.T, root string) {
				editList(t, root, func(text string) string { return strings.Replace(text, "./internal/cistore/...\n", "", 1) })
			},
			want: []string{tables.EnvoyTree + "/internal/cistore: the second list covers it and the first does not", "\nthe remedy: " + remedy}},
		{name: "the list that the markers replace, kept", after: put(map[string]string{tables.EnvoyTree + "/" + oldListFile: "./internal/dispatch/...\n"}),
			want: []string{oldListFile + ": no program reads it, since each pattern is a marker of " + lintPackagesDir}},
		{name: "a file that no module holds", after: put(map[string]string{dispatchDir + "/zzorphan/orphan.go": "package zzorphan\n"}),
			want: []string{dispatchDir + "/zzorphan/orphan.go: no module holds the file"}},
		{name: "a non-test file whose name starts with _", after: put(map[string]string{dispatchDir + "/asks/_part.go": "package asks\n"}),
			want: []string{dispatchDir + `/asks/_part.go: the Go file's name starts with "_"`}},
		{name: "a non-test file whose name starts with .", after: put(map[string]string{dispatchDir + "/asks/.part.go": "package asks\n"}),
			want: []string{dispatchDir + `/asks/.part.go: the Go file's name starts with "."`}},
		{name: `a non-test file that imports "C"`, after: put(map[string]string{dispatchDir + "/asks/zzcgo.go": "package asks\n\nimport \"C\"\n"}),
			want: []string{dispatchDir + `/asks/zzcgo.go: the Go file imports "C"`}},
		{name: "the markers of the rules section swapped", after: func(t *testing.T, root string) {
			editText(t, root, fixtureLint, strings.NewReplacer(rulesSection.begin, rulesSection.end, rulesSection.end, rulesSection.begin).Replace)
		}, want: []string{fmt.Sprintf("%s: the marker line %q comes before %q", lintFile, rulesSection.end, rulesSection.begin)}},
		{name: "the end marker of the exclusions section removed", after: func(t *testing.T, root string) {
			editText(t, root, fixtureLint, func(text string) string { return strings.Replace(text, exclusionsSection.end+"\n", "", 1) })
		}, want: []string{fmt.Sprintf("%s: the marker line %q is absent", lintFile, exclusionsSection.end)}},
		{name: "a rule written by hand with the name of a rule that lint fills in", after: func(t *testing.T, root string) {
			editText(t, root, fixtureLint, func(text string) string {
				return strings.Replace(text, "        hand-written-before:\n", "        "+orderPrefix+"lib:\n", 1)
			})
		}, want: []string{lintFile + " does not read as YAML once written", orderPrefix + "lib"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			modules := checkModules()
			root := writeRepo(t, moduleRepo(modules, checkFiles()))
			mustWrite(t, root)
			if tc.notes != nil {
				tc.notes(modules)
				putFiles(t, root, moduleNotes(modules))
			}
			if tc.after != nil {
				tc.after(t, root)
			}
			check, exact := checkBoth(t, root)
			for _, result := range []checkResult{check, exact} {
				requireFailure(t, result, tc.want...)
				if tc.absent != "" && strings.Contains(result.stderr, tc.absent) {
					t.Errorf("%s; want no failure that holds %q", result, tc.absent)
				}
			}
			if !tc.order {
				return
			}
			before := outputs(t, root)
			if status, stderr := runCommand(t, root, "write"); status != 1 || !strings.Contains(stderr, tc.want[0]) {
				t.Errorf("write exits %d: %s; want 1, naming %q", status, stderr, tc.want[0])
			}
			if after := outputs(t, root); !maps.Equal(before, after) {
				t.Errorf("a write that refused the notes changed its outputs")
			}
		})
	}

	t.Run("loadtest names app, with outputs made for those notes", func(t *testing.T) {
		t.Parallel()
		modules := checkModules()
		modules["loadtest"].deps = append(modules["loadtest"].deps, "dispatch-app")
		root := writeRepo(t, moduleRepo(modules, checkFiles()))
		writePastRefusal(t, root)
		want := []string{
			"dispatch-loadtest.md: the closure of loadtest holds app, by dispatch-loadtest -> dispatch-app; app is in no other module's closure",
			"dispatch-loadtest.md: the closure of loadtest holds api, by dispatch-loadtest -> dispatch-app -> dispatch-api; no module but app and api may import api or model",
			"dispatch-loadtest.md: the closure of loadtest holds model, by dispatch-loadtest -> dispatch-app -> dispatch-model; no module but app and api may import api or model",
		}
		check, exact := checkBoth(t, root)
		for _, result := range []checkResult{check, exact} {
			if wantErr := "dispatch-modules: check found 3 failures:\n" + strings.Join(want, "\n") + "\n"; result.status != 1 || result.stderr != wantErr {
				t.Errorf("%s; want 1 and the three paths of the order alone:\n%s", result, wantErr)
			}
		}
		if status, stderr := runCommand(t, root, "write"); status != 1 || !strings.Contains(stderr, want[0]) {
			t.Errorf("write exits %d: %s; want 1, naming %q", status, stderr, want[0])
		}
	})

	t.Run("a new package under a claimed path with no write run", func(t *testing.T) {
		t.Parallel()
		root := writeRepo(t, moduleRepo(checkModules(), checkFiles()))
		mustWrite(t, root)
		putFiles(t, root, map[string]string{dispatchDir + "/graphstore/zznew/zznew.go": "package zznew\n"})
		// No committed line names the package, so it needs no write: check passes, and lint's
		// copy holds the package's entry in each rule that write's model gives it.
		check, exact := checkBoth(t, root)
		requirePasses(t, check)
		requirePasses(t, exact)
		rules, _ := readConfig(t, root)
		entry := own + "graphstore/zznew$"
		if lacking := entriesNaming(rules, entry); len(lacking) < 2 {
			t.Errorf("lint's copy gives %s to %v; want the rules of the modules outside graph's closure", entry, lacking)
		}
	})

	t.Run("a new package of test support outside Dispatch with no write run", func(t *testing.T) {
		t.Parallel()
		files := checkFiles()
		files[tables.EnvoyTree+"/internal/oldtest/oldtest.go"] = "package oldtest\n"
		root := writeRepo(t, moduleRepo(checkModules(), files))
		mustWrite(t, root)
		putFiles(t, root, map[string]string{tables.EnvoyTree + "/internal/newtest/newtest.go": "package newtest\n"})
		check, _ := checkBoth(t, root)
		requirePasses(t, check)
		rules, _ := readConfig(t, root)
		if entry := fixtureMod + "/internal/newtest$"; !slices.Contains(rules[testSupportRule].Deny, entry) {
			t.Errorf("lint's copy gives %s the deny list %v; want %s in it", testSupportRule, rules[testSupportRule].Deny, entry)
		}
	})

	t.Run("outputs that write made", func(t *testing.T) {
		t.Parallel()
		root := writeRepo(t, moduleRepo(checkModules(), checkFiles()))
		mustWrite(t, root)
		base, baseExact := checkBoth(t, root)
		for _, result := range []checkResult{base, baseExact} {
			requirePasses(t, result)
		}

		for _, name := range []string{"_part_test.go", ".part_test.go", "zzcgo_test.go"} {
			t.Run("a test file "+name, func(t *testing.T) {
				t.Parallel()
				other := writeRepo(t, moduleRepo(checkModules(), checkFiles()))
				mustWrite(t, other)
				putFiles(t, other, map[string]string{dispatchDir + "/asks/" + name: "package asks\n\nimport \"C\"\n"})
				check, exact := checkBoth(t, other)
				if check.status != base.status || check.stdout != base.stdout || check.stderr != base.stderr || exact.status != 0 {
					t.Errorf("%s and %s; want check's result without it, %s", check, exact, base)
				}
			})
		}

		t.Run("a line that no import needs", func(t *testing.T) {
			t.Parallel()
			files := checkFiles()
			files[fixtureBase] += "internal/dispatch/text internal/dispatch/asks dispatch-module-order-lib INFRA-2\n"
			other := writeRepo(t, moduleRepo(checkModules(), files))
			mustWrite(t, other)
			check, exact := checkBoth(t, other)
			for _, result := range []checkResult{check, exact} {
				requirePasses(t, result, "warning: unused baseline line: "+baselineFile+": internal/dispatch/text internal/dispatch/asks dispatch-module-order-lib INFRA-2: no import needs it")
			}
		})

		for _, tc := range []struct {
			name, warning string
			edit          func(t *testing.T, root string)
			// exact is check --exact's status: a byte differs from write's but in the last row.
			exact int
		}{
			{"a committed pattern that covers no package",
				"warning: pattern of no package: " + lintPackagesDir + " holds ./internal/dispatch/zzgone/..., which covers no package that the lint must load",
				func(t *testing.T, root string) {
					editList(t, root, func(text string) string { return text + "./internal/dispatch/zzgone/...\n" })
				}, 1},
			{"a literal claim of an absent file", "warning: claim of no file: dispatch-asks.md claims " + dispatchDir + "/asks/zz_{key}.go, which names no file",
				func(t *testing.T, root string) {
					modules := checkModules()
					modules["asks"].claims = append(modules["asks"].claims, dispatchDir+"/asks/zz_{key}.go")
					putFiles(t, root, moduleNotes(modules))
					mustWrite(t, root)
				}, 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				other := writeRepo(t, moduleRepo(checkModules(), checkFiles()))
				mustWrite(t, other)
				tc.edit(t, other)
				check, exact := checkBoth(t, other)
				requirePasses(t, check, tc.warning)
				if got := warnings(exact.stdout); exact.status != tc.exact || !slices.Equal(got, []string{tc.warning}) {
					t.Errorf("%s; want %d and the one warning %q", exact, tc.exact, tc.warning)
				}
			})
		}

		for _, tc := range []struct {
			name, want string
			edit       func(t *testing.T, root string)
		}{
			{"a list with two lines swapped", lintPackagesDir + "/cmd--dispatch differs from the marker that write writes, which holds ./cmd/dispatch/...", func(t *testing.T, root string) {
				swapMarkers(t, root)
			}},
			{"a list without a pattern that another line covers", lintPackagesDir + "/internal--dispatch--asks, the marker of ./internal/dispatch/asks/... that write writes, is absent", func(t *testing.T, root string) {
				editList(t, root, func(text string) string {
					if !strings.Contains(text, "./internal/dispatch/asks/...\n") || !strings.Contains(text, "./internal/dispatch/...\n") {
						t.Fatalf("the list %q holds no ./internal/dispatch/asks/... under ./internal/dispatch/...", text)
					}
					return strings.Replace(text, "./internal/dispatch/asks/...\n", "", 1)
				})
			}},
			{"a baseline with two lines swapped", baselineFile + " differs from its lines sorted, as write writes it", func(t *testing.T, root string) {
				putFiles(t, root, map[string]string{
					dispatchDir + "/access/second.go": "package access\n\nimport _ \"" + own + "graphstore\"\n",
					fixtureBase:                       "internal/dispatch/access internal/dispatch/graphstore dispatch-module-order-projects INFRA-1\n" + checkFiles()[fixtureBase],
				})
				mustWrite(t, root)
				editText(t, root, fixtureBase, swapLines)
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				other := writeRepo(t, moduleRepo(checkModules(), checkFiles()))
				mustWrite(t, other)
				tc.edit(t, other)
				check, exact := checkBoth(t, other)
				requirePasses(t, check)
				if exact.status != 1 || !strings.Contains(exact.stderr, tc.want) || !strings.Contains(exact.stderr, "the remedy: "+remedy) {
					t.Errorf("%s; want 1, naming %q, and the remedy", exact, tc.want)
				}
			})
		}
	})
}

// TestCheckRefusesALineCommittedBetweenTheMarkers plants a line between each pair of markers of the
// fixture's lint file, whose sections lint fills in its copy, and holds that check and check
// --exact fail, naming that section alone; a blank line there passes.
func TestCheckRefusesALineCommittedBetweenTheMarkers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		section, other section
		line           string
	}{
		{"a rule between the rules markers", rulesSection, exclusionsSection, "        zz-committed-rule:\n          files: ['$all']\n"},
		{"a comment between the rules markers", rulesSection, exclusionsSection, "        # a note\n"},
		{"an exclusion between the exclusions markers", exclusionsSection, rulesSection, "      - linters: [depguard]\n        path: ^zz/[^/]+\\.go$\n        text: ^import 'zz'\n"},
		{"a comment between the exclusions markers", exclusionsSection, rulesSection, "      # a note\n"},
		{"a blank line between the rules markers", rulesSection, exclusionsSection, "\n"},
		{"a line of spaces between the exclusions markers", exclusionsSection, rulesSection, "      \n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := writeRepo(t, moduleRepo(checkModules(), checkFiles()))
			mustWrite(t, root)
			editText(t, root, fixtureLint, func(text string) string {
				i := strings.Index(text, tc.section.begin+"\n")
				if i < 0 {
					t.Fatalf("the fixture's lint file holds no line %q", tc.section.begin)
				}
				after := i + len(tc.section.begin) + 1
				return text[:after] + tc.line + text[after:]
			})
			check, exact := checkBoth(t, root)
			for _, result := range []checkResult{check, exact} {
				if strings.TrimSpace(tc.line) == "" {
					requirePasses(t, result)
					continue
				}
				requireFailure(t, result, committedLine(tc.section))
				if strings.Contains(result.stderr, committedLine(tc.other)) {
					t.Errorf("%s; want %s unnamed", result, tc.other.name)
				}
			}
		})
	}
}

// baselineModules are the module notes of the fixtures of check's baseline and parsing tests: lib
// also holds two commands, deploys holds only a claimed file of a shared directory outside the
// walk's roots, and issues holds no package.
func baselineModules() map[string]*moduleSpec {
	return map[string]*moduleSpec{
		"lib":     {nil, []string{dispatchDir + "/text", tables.EnvoyTree + "/cmd/dispatch", tables.EnvoyTree + "/cmd/dispatch-example"}},
		"asks":    {[]string{"dispatch-lib"}, []string{dispatchDir + "/asks"}},
		"deploys": {[]string{"dispatch-lib"}, []string{tables.EnvoyTree + "/internal/sharedpiece/part.go"}},
		"issues":  {[]string{"dispatch-lib"}, []string{tables.WireRoot + "/issues"}},
	}
}

func baselineFiles(extra map[string]string) map[string]string {
	files := map[string]string{
		dispatchDir + "/text/text.go":              "package text\n",
		dispatchDir + "/asks/asks.go":              "package asks\n",
		tables.EnvoyTree + "/cmd/dispatch/main.go": "package main\n",
	}
	maps.Copy(files, extra)
	return files
}

func TestCheckHoldsTheBaselineToTheRefusedImports(t *testing.T) {
	t.Parallel()
	asks := `import _ "` + fixtureMod + `/internal/dispatch/asks"` + "\n"
	refusedByLib := func(file string) string {
		return "no line holds internal/dispatch/text internal/dispatch/asks dispatch-module-order-lib: the rule dispatch-module-order-lib refuses the import of " +
			fixtureMod + "/internal/dispatch/asks in " + file
	}
	for _, tc := range []struct {
		name  string
		files map[string]string
		// late are written after write ran, as a file that write refuses is.
		late    map[string]string
		noWrite bool
		status  int
		failure string
		warning string
	}{
		{name: "a refused import with no line", files: map[string]string{dispatchDir + "/text/import.go": "package text\n\n" + asks},
			status: 1, failure: refusedByLib(dispatchDir + "/text/import.go")},
		{name: "a line with no import", files: map[string]string{fixtureBase: "internal/dispatch/text internal/dispatch/asks dispatch-module-order-lib INFRA-2\n"},
			warning: "warning: unused baseline line: " + baselineFile + ": internal/dispatch/text internal/dispatch/asks dispatch-module-order-lib INFRA-2: no import needs it"},
		{name: "a refused import under a //nolint:depguard comment",
			files:  map[string]string{dispatchDir + "/text/nolint.go": "package text\n\n" + strings.TrimSuffix(asks, "\n") + " //nolint:depguard\n"},
			status: 1, failure: refusedByLib(dispatchDir + "/text/nolint.go")},
		{name: "a refused import in a generated file",
			files:  map[string]string{dispatchDir + "/text/zz_generated.go": "// Code generated by hand. DO NOT EDIT.\n\npackage text\n\n" + asks},
			status: 1, failure: refusedByLib(dispatchDir + "/text/zz_generated.go")},
		{name: "a refused import in a file that a build constraint leaves out",
			files:  map[string]string{dispatchDir + "/text/ignored.go": "//go:build ignore\n\npackage text\n\n" + asks},
			status: 1, failure: refusedByLib(dispatchDir + "/text/ignored.go")},
		{name: "a claimed command whose only file a build constraint leaves out",
			files:  map[string]string{tables.EnvoyTree + "/cmd/dispatch-example/main.go": "//go:build ignore\n\npackage main\n\n" + asks},
			status: 1, failure: "no line holds cmd/dispatch-example internal/dispatch/asks dispatch-module-order-lib: the rule dispatch-module-order-lib refuses the import of " +
				fixtureMod + "/internal/dispatch/asks in " + tables.EnvoyTree + "/cmd/dispatch-example/main.go"},
		{name: "a non-test file in a directory whose name starts with _",
			late:   map[string]string{dispatchDir + "/asks/_child/p.go": "package child\n"},
			status: 1, failure: dispatchDir + `/asks/_child: the directory path has the element "_child", which starts with _`},
		{name: "a non-test file under an ignore line of go.mod",
			files:  map[string]string{tables.EnvoyTree + "/go.mod": "module " + fixtureMod + "\n\ngo 1.26\n\nignore ./internal/dispatch/asks/ignored\n"},
			late:   map[string]string{dispatchDir + "/asks/ignored/p.go": "package ignored\n"},
			status: 1, failure: dispatchDir + `/asks/ignored: the directory lies under the ignore line "./internal/dispatch/asks/ignored"`},
		{name: "a claimed file of a shared directory that a build constraint leaves out",
			files:  map[string]string{tables.EnvoyTree + "/internal/sharedpiece/part.go": "//go:build ignore\n\npackage sharedpiece\n\n" + asks},
			status: 1, failure: "no line holds internal/sharedpiece internal/dispatch/asks dispatch-module-order-deploys: the rule dispatch-module-order-deploys refuses the import of " +
				fixtureMod + "/internal/dispatch/asks in " + tables.EnvoyTree + "/internal/sharedpiece/part.go"},
		{name: "a line with three fields", noWrite: true, files: map[string]string{fixtureBase: "internal/dispatch/text internal/dispatch/asks INFRA-2\n"},
			status: 1, failure: baselineFile + ":1: a line has four fields"},
		{name: "a line with a rule of no form", noWrite: true, files: map[string]string{fixtureBase: "internal/dispatch/text internal/dispatch/asks dispatch-nothing INFRA-2\n"},
			status: 1, failure: baselineFile + ":1: the rule dispatch-nothing is of no form that write makes"},
		{name: "a line of an order rule of no module note", noWrite: true, files: map[string]string{fixtureBase: "internal/dispatch/text internal/dispatch/asks dispatch-module-order-zznote INFRA-2\n"},
			status: 1, failure: baselineFile + ":1: the rule dispatch-module-order-zznote names the module \"zznote\", which has no module note dispatch-zznote.md"},
		{name: "a line with a key that is no issue key", noWrite: true, files: map[string]string{fixtureBase: "internal/dispatch/text internal/dispatch/asks dispatch-module-order-lib infra-2\n"},
			status: 1, failure: baselineFile + `:1: the issue key "infra-2" is not <PROJECT>-<number>`},
		{name: "a line of the order rule of a module that holds no package",
			files:   map[string]string{fixtureBase: "internal/dispatch/asks internal/dispatch/text dispatch-module-order-issues INFRA-3\n"},
			warning: "warning: unused baseline line: " + baselineFile + ": internal/dispatch/asks internal/dispatch/text dispatch-module-order-issues INFRA-3: write makes no rule dispatch-module-order-issues"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := writeRepo(t, moduleRepo(baselineModules(), baselineFiles(tc.files)))
			if !tc.noWrite {
				mustWrite(t, root)
			}
			putFiles(t, root, tc.late)
			check, exact := checkBoth(t, root)
			for _, result := range []checkResult{check, exact} {
				if result.status != tc.status {
					t.Errorf("%s; want %d", result, tc.status)
				}
				if got := warnings(result.stdout); tc.warning != "" && !slices.Equal(got, []string{tc.warning}) || tc.warning == "" && len(got) > 0 {
					t.Errorf("%s; want the warnings %q", result, tc.warning)
				}
				if tc.failure == "" {
					continue
				}
				// A file added after write ran also lacks its entries: the first step names it first.
				lines := strings.Split(result.stderr, "\n")
				if tc.late != nil && (len(lines) < 2 || !strings.Contains(lines[1], tc.failure)) {
					t.Errorf("%s; want the first failure %q", result, tc.failure)
				}
				if tc.late == nil && (!strings.HasPrefix(result.stderr, "dispatch-modules: check found 1 failure:\n") || !strings.Contains(result.stderr, tc.failure)) {
					t.Errorf("%s; want the one failure %q", result, tc.failure)
				}
			}
		})
	}
}

func TestCheckParsesEachNonTestFile(t *testing.T) {
	t.Parallel()
	modules := func() map[string]*moduleSpec {
		return map[string]*moduleSpec{
			"lib":  {nil, []string{dispatchDir + "/text", tables.EnvoyTree + "/cmd/dispatch"}},
			"asks": {[]string{"dispatch-lib"}, []string{dispatchDir + "/asks"}},
		}
	}
	asks := "import _ \"" + fixtureMod + "/internal/dispatch/asks\"\n"
	files := func(extra map[string]string) map[string]string {
		return baselineFiles(extra)
	}
	passes := func(t *testing.T, root string) {
		t.Helper()
		check, exact := checkBoth(t, root)
		for _, result := range []checkResult{check, exact} {
			requirePasses(t, result)
		}
	}

	t.Run("a directory whose only file a build constraint leaves out", func(t *testing.T) {
		t.Parallel()
		only := map[string]string{dispatchDir + "/text/only/only.go": "//go:build ignore\n\npackage only\n\n" + asks}
		root := writeRepo(t, moduleRepo(modules(), files(only)))
		mustWrite(t, root)
		status, stderr := runCommand(t, root, "check")
		if want := "no line holds internal/dispatch/text/only internal/dispatch/asks dispatch-module-order-lib"; status != 1 || !strings.Contains(stderr, want) || !strings.Contains(stderr, dispatchDir+"/text/only/only.go") {
			t.Errorf("check exits %d: %s; want 1, naming %s and its file", status, stderr, want)
		}
		only[fixtureBase] = "internal/dispatch/text/only internal/dispatch/asks dispatch-module-order-lib INFRA-1\n"
		root = writeRepo(t, moduleRepo(modules(), files(only)))
		mustWrite(t, root)
		passes(t, root)
	})

	t.Run("a test file of an unrelated package", func(t *testing.T) {
		t.Parallel()
		plain := writeRepo(t, moduleRepo(modules(), files(nil)))
		mustWrite(t, plain)
		passes(t, plain)
		root := writeRepo(t, moduleRepo(modules(), files(map[string]string{dispatchDir + "/asks/zz_test.go": "package unrelated\n"})))
		mustWrite(t, root)
		passes(t, root)
	})

	t.Run("a test file's refused import", func(t *testing.T) {
		t.Parallel()
		root := writeRepo(t, moduleRepo(modules(), files(map[string]string{dispatchDir + "/text/text_test.go": "package text\n\n" + asks})))
		mustWrite(t, root)
		passes(t, root)
	})

	t.Run("a non-test file that does not parse", func(t *testing.T) {
		t.Parallel()
		root := writeRepo(t, moduleRepo(modules(), files(nil)))
		mustWrite(t, root)
		putFiles(t, root, map[string]string{dispatchDir + "/asks/broken.go": "package asks\n\nimport (\n"})
		check, exact := checkBoth(t, root)
		for _, result := range []checkResult{check, exact} {
			requireFailure(t, result, dispatchDir+"/asks/broken.go: the Go file does not parse")
		}
	})

	t.Run("two packages that import each other", func(t *testing.T) {
		t.Parallel()
		root := writeRepo(t, moduleRepo(modules(), files(map[string]string{
			dispatchDir + "/text/text.go": "package text\n\n" + asks,
			dispatchDir + "/asks/asks.go": "package asks\n\nimport _ \"" + fixtureMod + "/internal/dispatch/text\"\n",
			fixtureBase:                   "internal/dispatch/text internal/dispatch/asks dispatch-module-order-lib INFRA-1\n",
		})))
		mustWrite(t, root)
		passes(t, root)
	})
}
