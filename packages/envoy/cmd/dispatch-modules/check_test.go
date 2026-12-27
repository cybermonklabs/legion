package main

import (
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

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

type checkResult struct {
	args           []string
	status         int
	stdout, stderr string
}

func (r checkResult) String() string {
	return fmt.Sprintf("%v exits %d, stdout %q, stderr %q", r.args, r.status, r.stdout, r.stderr)
}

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

func warnings(stdout string) []string {
	var lines []string
	for line := range strings.Lines(stdout) {
		if strings.HasPrefix(line, "warning:") {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	return lines
}

func requirePasses(t *testing.T, r checkResult, want ...string) {
	t.Helper()
	got := warnings(r.stdout)
	slices.Sort(got)
	want = slices.Sorted(slices.Values(want))
	if r.status != 0 || r.stderr != "" || !slices.Equal(got, want) {
		t.Errorf("%s; want 0 with the warnings %q", r, want)
	}
}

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

func refusalHeader(file string, line int, rule, imported string) string {
	return fmt.Sprintf("%s:%d: the rule %s refuses the import of %s", file, line, rule, imported)
}

func requireRefusal(t *testing.T, result checkResult, file string, line int, rule, imported, module string, want ...string) {
	t.Helper()
	want = append(want, refusalHeader(file, line, rule, imported))
	if module != "" {
		want = append(want, "The module "+module+" holds the file (note "+tables.ArchitectureDir+"/dispatch-"+module+".md)")
	}
	requireFailure(t, result, want...)
}

func committedLine(s section) string {
	return fmt.Sprintf("%s: %s holds a line, and `go run ./cmd/dispatch-modules lint` fills that section in the copy it lints with", lintFile, s.name)
}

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

func swapLines(text string) string {
	lines := strings.SplitAfter(text, "\n")
	lines[0], lines[1] = lines[1], lines[0]
	return strings.Join(lines, "")
}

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
		name   string
		notes  func(map[string]*moduleSpec)
		order  bool
		after  func(*testing.T, string)
		want   []string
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
				dispatchDir+"/outbox/copyrule/zz.go", dispatchDir+"/outbox/copyrule", dispatchDir+"/outbox"), "check found 1 failure:\n"}},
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
		{name: "the list that the markers replace, kept", after: put(map[string]string{oldListFile: "./internal/dispatch/...\n"}),
			want: []string{oldListFile + ": no program reads it, since each pattern is a marker of " + lintPackagesDir}},
		{name: "a file that no module holds", after: put(map[string]string{dispatchDir + "/zzorphan/orphan.go": "package zzorphan\n"}),
			want: []string{"check found 1 failure:\n" + dispatchDir + "/zzorphan/orphan.go: no module holds the file"}},
		{name: "a Dispatch file that two notes claim by globs",
			notes: func(modules map[string]*moduleSpec) {
				addClaims("graph", dispatchDir+"/asks/part*.go")(modules)
				addClaims("posts", dispatchDir+"/asks/*art.go")(modules)
			},
			after: put(map[string]string{dispatchDir + "/asks/part.go": "package asks\n"}),
			want: []string{fmt.Sprintf("check found 1 failure:\n%s: %q is claimed by both dispatch-graph.md and dispatch-posts.md",
				dispatchDir+"/asks/part.go", dispatchDir+"/asks/part.go")}},
		{name: "a file outside Dispatch that two notes claim by globs",
			notes: func(modules map[string]*moduleSpec) {
				addClaims("asks", tables.EnvoyTree+"/internal/cistore/part*.go")(modules)
				addClaims("graph", tables.EnvoyTree+"/internal/cistore/*art.go")(modules)
			},
			after: put(map[string]string{tables.EnvoyTree + "/internal/cistore/part.go": "package cistore\n\nimport _ \"strings\"\n"}),
			want: []string{fmt.Sprintf("check found 1 failure:\n%s: %q is claimed by both dispatch-asks.md and dispatch-graph.md",
				tables.EnvoyTree+"/internal/cistore/part.go", tables.EnvoyTree+"/internal/cistore/part.go")}},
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
			exact         int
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

// If this test fails because it is brittle, delete it.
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
	refused := func(file string, line int, rule string) string {
		return refusalHeader(file, line, rule, fixtureMod+"/internal/dispatch/asks")
	}
	refusedByLib := func(file string, line int) string { return refused(file, line, "dispatch-module-order-lib") }
	for _, tc := range []struct {
		name    string
		files   map[string]string
		late    map[string]string
		noWrite bool
		status  int
		failure string
		warning string
	}{
		{name: "a refused import with no line", files: map[string]string{dispatchDir + "/text/import.go": "package text\n\n" + asks},
			status: 1, failure: refusedByLib(dispatchDir+"/text/import.go", 3)},
		{name: "a line with no import", files: map[string]string{fixtureBase: "internal/dispatch/text internal/dispatch/asks dispatch-module-order-lib INFRA-2\n"},
			warning: "warning: unused baseline line: " + baselineFile + ": internal/dispatch/text internal/dispatch/asks dispatch-module-order-lib INFRA-2: no import needs it"},
		{name: "a refused import under a //nolint:depguard comment",
			files:  map[string]string{dispatchDir + "/text/nolint.go": "package text\n\n" + strings.TrimSuffix(asks, "\n") + " //nolint:depguard\n"},
			status: 1, failure: refusedByLib(dispatchDir+"/text/nolint.go", 3)},
		{name: "a refused import in a generated file",
			files:  map[string]string{dispatchDir + "/text/zz_generated.go": "// Code generated by hand. DO NOT EDIT.\n\npackage text\n\n" + asks},
			status: 1, failure: refusedByLib(dispatchDir+"/text/zz_generated.go", 5)},
		{name: "a refused import in a file that a build constraint leaves out",
			files:  map[string]string{dispatchDir + "/text/ignored.go": "//go:build ignore\n\npackage text\n\n" + asks},
			status: 1, failure: refusedByLib(dispatchDir+"/text/ignored.go", 5)},
		{name: "a claimed command whose only file a build constraint leaves out",
			files:  map[string]string{tables.EnvoyTree + "/cmd/dispatch-example/main.go": "//go:build ignore\n\npackage main\n\n" + asks},
			status: 1, failure: refusedByLib(tables.EnvoyTree+"/cmd/dispatch-example/main.go", 5)},
		{name: "a non-test file in a directory whose name starts with _",
			late:   map[string]string{dispatchDir + "/asks/_child/p.go": "package child\n"},
			status: 1, failure: dispatchDir + `/asks/_child: the directory path has the element "_child", which starts with _`},
		{name: "a non-test file under an ignore line of go.mod",
			files:  map[string]string{tables.EnvoyTree + "/go.mod": "module " + fixtureMod + "\n\ngo 1.26\n\nignore ./internal/dispatch/asks/ignored\n"},
			late:   map[string]string{dispatchDir + "/asks/ignored/p.go": "package ignored\n"},
			status: 1, failure: dispatchDir + `/asks/ignored: the directory lies under the ignore line "./internal/dispatch/asks/ignored"`},
		{name: "a claimed file of a shared directory that a build constraint leaves out",
			files:  map[string]string{tables.EnvoyTree + "/internal/sharedpiece/part.go": "//go:build ignore\n\npackage sharedpiece\n\n" + asks},
			status: 1, failure: refused(tables.EnvoyTree+"/internal/sharedpiece/part.go", 5, "dispatch-module-order-deploys")},
		{name: "a line with three fields", noWrite: true, files: map[string]string{fixtureBase: "internal/dispatch/text internal/dispatch/asks INFRA-2\n"},
			status: 1, failure: baselineFile + ":1: a line has four fields"},
		{name: "a line with a rule of no form", noWrite: true, files: map[string]string{fixtureBase: "internal/dispatch/text internal/dispatch/asks dispatch-nothing INFRA-2\n"},
			status: 1, failure: baselineFile + ":1: the rule dispatch-nothing is of no form that write makes"},
		{name: "a line of an order rule of no module note", noWrite: true, files: map[string]string{fixtureBase: "internal/dispatch/text internal/dispatch/asks dispatch-module-order-zznote INFRA-2\n"},
			status: 1, failure: baselineFile + ":1: the rule dispatch-module-order-zznote names the module \"zznote\", which has no module note dispatch-zznote.md"},
		{name: "a line with a key that is no issue key", noWrite: true, files: map[string]string{fixtureBase: "internal/dispatch/text internal/dispatch/asks dispatch-module-order-lib infra-2\n"},
			status: 1, failure: baselineFile + `:1: the issue key "infra-2" is not <PROJECT>-<number>`},
		{name: "a line of net/http beside a directory net that holds no Go file",
			files: map[string]string{tables.EnvoyTree + "/net/README": "No Go file.\n", dispatchDir + "/text/import.go": "package text\n\nimport _ \"net/http\"\n",
				fixtureBase: "internal/dispatch/text net/http dispatch-module-order-lib INFRA-2\n"}},
		{name: "an import of net/http with no line beside a directory net that holds no Go file",
			files:  map[string]string{tables.EnvoyTree + "/net/README": "No Go file.\n", dispatchDir + "/text/import.go": "package text\n\nimport _ \"net/http\"\n"},
			status: 1, failure: refusalHeader(dispatchDir+"/text/import.go", 3, "dispatch-module-order-lib", "net/http")},
		{name: "a line of another import that the same rule refuses in the same package",
			files: map[string]string{dispatchDir + "/text/import.go": "package text\n\n" + asks + "import _ \"net/http\"\n",
				fixtureBase: "internal/dispatch/text internal/dispatch/asks dispatch-module-order-lib INFRA-2\n"},
			status: 1, failure: refusalHeader(dispatchDir+"/text/import.go", 4, "dispatch-module-order-lib", "net/http")},
		{name: "a line of one of two rules that refuse an import",
			files: map[string]string{tables.EnvoyTree + "/internal/clock/clocktest/c.go": "package clocktest\n",
				dispatchDir + "/text/import.go": "package text\n\nimport _ \"" + fixtureMod + "/internal/clock/clocktest\"\n",
				fixtureBase:                     "internal/dispatch/text internal/clock/clocktest " + testSupportRule + " INFRA-2\n"},
			status: 1, failure: refusalHeader(dispatchDir+"/text/import.go", 3, libEnvoyRule, fixtureMod+"/internal/clock/clocktest")},
		{name: "a line of one of two packages of a module that hold an import",
			files: map[string]string{dispatchDir + "/text/import.go": "package text\n\n" + asks,
				tables.EnvoyTree + "/cmd/dispatch/import.go": "package main\n\n" + asks,
				fixtureBase: "internal/dispatch/text internal/dispatch/asks dispatch-module-order-lib INFRA-2\n"},
			status: 1, failure: refusedByLib(tables.EnvoyTree+"/cmd/dispatch/import.go", 3)},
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

func TestCheckRefusalSaysWhereItIs(t *testing.T) {
	t.Parallel()
	file := dispatchDir + "/asks/import.go"
	imported := fixtureMod + "/dispatchwire/issues"
	edge := "set dispatch-issues: build in depends_on of " + tables.ArchitectureDir + "/dispatch-asks.md"
	line := "internal/dispatch/asks dispatchwire/issues dispatch-module-order-asks <ISSUE-KEY>"
	root := writeRepo(t, moduleRepo(baselineModules(), baselineFiles(map[string]string{
		tables.WireRoot + "/issues/issues.go": "package issues\n",
		file:                                  "package asks\n\nimport (\n\t\"strings\"\n\n\t_ \"" + imported + "\"\n)\n\nvar _ = strings.Cut\n",
	})))
	mustWrite(t, root)
	check, exact := checkBoth(t, root)
	for _, result := range []checkResult{check, exact} {
		requireRefusal(t, result, file, 6, orderPrefix+"asks", imported, "asks",
			line, tables.EnvoyTree+"/"+baselineFile, checkCommand)
		if fix, last := strings.Index(result.stderr, edge), strings.Index(result.stderr, line); fix < 0 || last < fix {
			t.Errorf("%s; want the fix %q before the baseline line %q", result, edge, line)
		}
	}
}

func TestCheckRefusalOffersOnlyAnEdgeTheOrderTakes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, module, file, imported, target, refused, moveTo string
		reached                                               bool
	}{
		{name: "an edge the order takes", module: "graph", file: dispatchDir + "/graphstore/zz.go", imported: "access", target: "projects", reached: true},
		{name: "a module edge of lib", module: "lib", file: dispatchDir + "/text/zz.go", imported: "graphstore", target: "graph",
			refused: "dispatch-lib.md: depends_on names the module note dispatch-graph, and lib imports no module",
			moveTo:  dispatchDir + "/asks/zz.go", reached: true},
		{name: "an edge of platform to a module but lib", module: "platform", file: dispatchDir + "/accesslog/zz.go", imported: "graphstore", target: "graph",
			refused: "dispatch-platform.md: depends_on names the module note dispatch-graph, and platform imports no module but lib",
			moveTo:  dispatchDir + "/asks/zz.go", reached: true},
		{name: "an edge that closes a cycle", module: "graph", file: dispatchDir + "/graphstore/zz.go", imported: "asks", target: "asks",
			refused: "the depends_on edges of the module notes make a cycle",
			moveTo:  dispatchDir + "/outbox/copyrule/zz.go", reached: true},
		{name: "an edge to model", module: "graph", file: dispatchDir + "/graphstore/zz.go", imported: "model", target: "model",
			refused: "no module but app and api may import api or model",
			moveTo:  dispatchDir + "/api/zz.go", reached: true},
		{name: "an edge to app, which no module reaches", module: "graph", file: dispatchDir + "/graphstore/zz.go", imported: "app", target: "app",
			refused: "app is in no other module's closure",
			moveTo:  tables.EnvoyTree + "/cmd/dispatch/zz.go"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			modules := checkModules()
			root := writeRepo(t, moduleRepo(modules, checkFiles()))
			mustWrite(t, root)
			imported := fixtureMod + "/internal/dispatch/" + tc.imported
			code := func(file string) map[string]string {
				return map[string]string{file: "package " + path.Base(path.Dir(file)) + "\n\nimport _ \"" + imported + "\"\n"}
			}
			putFiles(t, root, code(tc.file))
			edge := "set dispatch-" + tc.target + ": build in depends_on of " + tables.ArchitectureDir + "/dispatch-" + tc.module + ".md"
			move := "move the code that needs it into dispatch-" + tc.target
			reaches := "or into a module whose depends_on reaches it"
			status, stderr := runCommand(t, root, "check")
			requireRefusal(t, checkResult{status: status, stderr: stderr}, tc.file, 3, orderPrefix+tc.module, imported, tc.module, move)
			if strings.Contains(stderr, reaches) != tc.reached {
				t.Errorf("check: %s; want %q offered: %v", stderr, reaches, tc.reached)
			}
			if tc.refused == "" && !strings.Contains(stderr, edge) {
				t.Errorf("check: %s; want the fix %q", stderr, edge)
			}
			if tc.refused != "" {
				if strings.Contains(stderr, edge) || !strings.Contains(stderr, tc.refused) {
					t.Errorf("check: %s; want no fix %q, and the order's refusal of that edge, %q", stderr, edge, tc.refused)
				}
				if !strings.Contains(stderr, "adding dispatch-"+tc.target+" to depends_on would break the module order") {
					t.Errorf("check: %s; want the rejected edge described as a consequence of adding it", stderr)
				}
			}
			modules[tc.module].deps = append(modules[tc.module].deps, "dispatch-"+tc.target)
			putFiles(t, root, moduleNotes(modules))
			status, stderr = runCommand(t, root, "check")
			if tc.refused == "" {
				if status != 0 {
					t.Errorf("check with the offered edge exits %d: %s; want 0", status, stderr)
				}
				return
			}
			if status != 1 || !strings.Contains(stderr, tc.refused) {
				t.Errorf("check with the edge exits %d: %s; want 1, naming %q", status, stderr, tc.refused)
			}
			putFiles(t, root, moduleNotes(checkModules()))
			removeFiles(t, root, tc.file)
			putFiles(t, root, code(tc.moveTo))
			if status, stderr := runCommand(t, root, "check"); status != 0 {
				t.Errorf("check with the code moved to %s exits %d: %s; want 0", tc.moveTo, status, stderr)
			}
		})
	}
}

func TestCheckRefusalFixOfEachRulePasses(t *testing.T) {
	t.Parallel()
	own := func(rel string) string { return fixtureMod + "/" + rel }
	d := func(rel string) string { return own("internal/dispatch/" + rel) }
	file := func(pkg, imp string) string { return "package " + pkg + "\n\nimport _ \"" + imp + "\"\n" }
	modules := func() map[string]*moduleSpec {
		return map[string]*moduleSpec{
			"lib": {nil, []string{dispatchDir + "/text", tables.WireRoot, tables.WireRoot + "/events"}},
			"platform": {[]string{"dispatch-lib"}, []string{dispatchDir + "/outbox",
				dispatchDir + "/testlimits", dispatchDir + "/benchtime", tables.EnvoyTree + "/internal/tests3"}},
			"asks":     {[]string{"dispatch-lib", "dispatch-platform"}, []string{dispatchDir + "/asks", tables.WireRoot + "/asks", tables.WireRoot + "/events/asks.go"}},
			"usecases": {[]string{"dispatch-asks", "dispatch-lib", "dispatch-platform"}, []string{dispatchDir + "/usecases"}},
		}
	}
	files := map[string]string{
		tables.ArchitectureDir + "/pglisten.md":              "---\ntitle: Listen\npaths:\n  - '" + tables.EnvoyTree + "/internal/pglisten'\n---\nA note.\n",
		tables.EnvoyTree + "/internal/pglisten/pglisten.go":  "package pglisten\n",
		tables.EnvoyTree + "/internal/unclaimed/u.go":        "package unclaimed\n",
		tables.EnvoyTree + "/internal/cipher/oauthwire/o.go": "package oauthwire\n",
		tables.EnvoyTree + "/cipherpub/p.go":                 "package cipherpub\n",
		dispatchDir + "/text/text.go":                        "package text\n",
		dispatchDir + "/outbox/outbox.go":                    "package outbox\n",
		dispatchDir + "/outbox/outboxtest/outboxtest.go":     "package outboxtest\n",
		dispatchDir + "/testlimits/t.go":                     "package testlimits\n",
		dispatchDir + "/benchtime/b.go":                      "package benchtime\n",
		tables.EnvoyTree + "/internal/tests3/s.go":           "package tests3\n",
		dispatchDir + "/asks/asks.go":                        "package asks\n",
		dispatchDir + "/asks/contract/contract.go":           "package contract\n",
		tables.WireRoot + "/root.go":                         "package dispatchwire\n",
		tables.WireRoot + "/asks/asks.go":                    "package asks\n",
		tables.WireRoot + "/events/events.go":                "package events\n",
		tables.WireRoot + "/events/asks.go":                  "package events\n",
		dispatchDir + "/usecases/group/op/op.go":             "package op\n",
		dispatchDir + "/usecases/other/other.go":             "package other\n",
	}
	for _, tc := range []struct {
		name, rule, module, file, imported, fix string
		fixed                                   map[string]string
		dependsOn                               []string
	}{
		{name: "lib's net/http, which no module holds", rule: orderPrefix + "lib", module: "lib",
			file: dispatchDir + "/text/zz.go", imported: "net/http",
			fix: "move the code that needs it out of lib.", fixed: map[string]string{dispatchDir + "/asks/zz.go": file("asks", "net/http")}},
		{name: "lib's pgx, which no module holds", rule: orderPrefix + "lib", module: "lib",
			file: dispatchDir + "/text/zz.go", imported: "github.com/jackc/pgx/v5",
			fix: "move the code that needs it out of lib.", fixed: map[string]string{dispatchDir + "/asks/zz.go": file("asks", "github.com/jackc/pgx/v5")}},
		{name: "lib-envoy-packages, with a note that claims the package", rule: libEnvoyRule, module: "lib",
			file: dispatchDir + "/text/zz.go", imported: own("internal/pglisten"),
			fix: "set pglisten: build in depends_on of " + tables.ArchitectureDir + "/dispatch-lib.md", dependsOn: []string{"pglisten"}},
		{name: "lib-envoy-packages, with no note that claims the package", rule: libEnvoyRule, module: "lib",
			file: dispatchDir + "/text/zz.go", imported: own("internal/unclaimed"),
			fix:   "move the code that needs it out of lib, since no note claims " + tables.EnvoyTree + "/internal/unclaimed by its own path",
			fixed: map[string]string{dispatchDir + "/asks/zz.go": file("asks", own("internal/unclaimed"))}},
		{name: "contract", rule: contractPrefix + "asks", module: "asks",
			file: dispatchDir + "/asks/contract/zz.go", imported: "net/http",
			fix: "out of the contract package", fixed: map[string]string{dispatchDir + "/asks/zz.go": file("asks", "net/http")}},
		{name: "use case", rule: usecasePrefix + "group-op", module: "usecases",
			file: dispatchDir + "/usecases/group/op/zz.go", imported: "github.com/jackc/pgx/v5",
			fix: "out of the use case", fixed: map[string]string{dispatchDir + "/asks/zz.go": file("asks", "github.com/jackc/pgx/v5")}},
		{name: "wire families", rule: wireRule, module: "asks",
			file: tables.WireRoot + "/asks/zz.go", imported: "net/http",
			fix: "out of the wire family", fixed: map[string]string{dispatchDir + "/asks/zz.go": file("asks", "net/http")}},
		{name: "Cipher's published packages", rule: cipherRule, module: "asks",
			file: dispatchDir + "/asks/zz.go", imported: own("internal/cipher/oauthwire"),
			fix: "import the published package of Cipher", fixed: map[string]string{dispatchDir + "/asks/zz.go": file("asks", own("cipherpub"))}},
		{name: "test support from tests only", rule: testSupportRule, module: "asks",
			file: dispatchDir + "/asks/zz.go", imported: d("outbox/outboxtest"),
			fix: "move the import into a _test.go file", fixed: map[string]string{dispatchDir + "/asks/zz_test.go": file("asks", d("outbox/outboxtest"))}},
		{name: "test support that tables names by path, testlimits", rule: testSupportRule, module: "asks",
			file: dispatchDir + "/asks/zz.go", imported: d("testlimits"),
			fix: "move the import into a _test.go file", fixed: map[string]string{dispatchDir + "/asks/zz_test.go": file("asks", d("testlimits"))}},
		{name: "test support that tables names by path, benchtime", rule: testSupportRule, module: "asks",
			file: dispatchDir + "/asks/zz.go", imported: d("benchtime"),
			fix: "move the import into a _test.go file", fixed: map[string]string{dispatchDir + "/asks/zz_test.go": file("asks", d("benchtime"))}},
		{name: "test support that tables names by path, tests3", rule: testSupportRule, module: "asks",
			file: dispatchDir + "/asks/zz.go", imported: own("internal/tests3"),
			fix: "move the import into a _test.go file", fixed: map[string]string{dispatchDir + "/asks/zz_test.go": file("asks", own("internal/tests3"))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mods := modules()
			root := writeRepo(t, moduleRepo(mods, files))
			mustWrite(t, root)
			putFiles(t, root, map[string]string{tc.file: file(path.Base(path.Dir(tc.file)), tc.imported)})
			status, stderr := runCommand(t, root, "check")
			requireRefusal(t, checkResult{status: status, stderr: stderr}, tc.file, 3, tc.rule, tc.imported, tc.module, tc.fix)
			if tc.dependsOn == nil && strings.Contains(stderr, "in depends_on of") {
				t.Errorf("check: %s; want no depends_on edge offered", stderr)
			}
			if tc.fixed != nil {
				removeFiles(t, root, tc.file)
				putFiles(t, root, tc.fixed)
			}
			mods["lib"].deps = append(mods["lib"].deps, tc.dependsOn...)
			putFiles(t, root, moduleNotes(mods))
			if status, stderr := runCommand(t, root, "check"); status != 0 {
				t.Errorf("check with the fix applied exits %d: %s; want 0", status, stderr)
			}
		})
	}
}

func TestCheckRuntimeEdgePermitsNoImport(t *testing.T) {
	t.Parallel()
	file, imported := dispatchDir+"/asks/zz.go", fixtureMod+"/internal/dispatch/graphstore"
	modules := baselineModules()
	modules["asks"].deps = append(modules["asks"].deps, "dispatch-graph")
	modules["graph"] = &moduleSpec{[]string{"dispatch-lib"}, []string{dispatchDir + "/graphstore"}}
	files := moduleRepo(modules, baselineFiles(map[string]string{
		dispatchDir + "/graphstore/graphstore.go": "package graphstore\n",
		file: "package asks\n\nimport _ \"" + imported + "\"\n",
	}))
	note := tables.ArchitectureDir + "/dispatch-asks.md"
	build := files[note]
	files[note] = strings.Replace(build, "dispatch-graph: build", "dispatch-graph: runtime", 1)
	root := writeRepo(t, files)
	mustWrite(t, root)
	check, _ := checkBoth(t, root)
	requireRefusal(t, check, file, 3, orderPrefix+"asks", imported, "asks", "set dispatch-graph: build in depends_on of "+note)
	putFiles(t, root, map[string]string{note: build})
	check, _ = checkBoth(t, root)
	requirePasses(t, check)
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
		if want := dispatchDir + "/text/only/only.go:5: the rule dispatch-module-order-lib refuses the import of " + fixtureMod + "/internal/dispatch/asks"; status != 1 || !strings.Contains(stderr, want) {
			t.Errorf("check exits %d: %s; want 1, naming %s", status, stderr, want)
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
