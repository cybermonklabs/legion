package main

import (
	"os"
	"path"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

func TestCheckRefusalLibPackageAdmissionStates(t *testing.T) {
	t.Parallel()
	libFile := dispatchDir + "/text/zz.go"
	movedFile := dispatchDir + "/asks/zz.go"
	for _, tc := range []struct {
		name, target, source, claim, held, note, prohibited, why string
		admitted                                                 bool
	}{
		{name: "an exact external note claim", target: "internal/external", source: "piece.go",
			claim: "internal/external", note: "external"},
		{name: "non-test source excluded by a build constraint", target: "internal/external", source: "ignored.go",
			claim: "internal/external", note: "external"},
		{name: "a parent note claim does not admit a child package", target: "internal/external/child", source: "piece.go",
			claim: "internal/external", prohibited: "external", why: "no note claims " + tables.EnvoyTree + "/internal/external/child by its own path"},
		{name: "an unclaimed package", target: "internal/unclaimed", source: "piece.go",
			why: "no note claims " + tables.EnvoyTree + "/internal/unclaimed by its own path"},
		{name: "a test-only target with an exact external claim", target: "internal/external", source: "piece_test.go",
			claim: "internal/external", prohibited: "external", why: "has only test Go files"},
		{name: "a test-only target held by app", target: "internal/held", source: "piece_test.go",
			held: "app", prohibited: "dispatch-app", why: "dispatch-app holds the imported package"},
		{name: "a test-only unclaimed target", target: "internal/unclaimed", source: "piece_test.go",
			why: "has only test Go files"},
		{name: "an unknown target", target: "internal/missing",
			why: "has no Go source package in the Envoy module"},
		{name: "a module-held importable target", target: "internal/held", source: "piece.go",
			held: "asks", prohibited: "dispatch-asks", why: "dispatch-asks"},
		{name: "an existing valid exact external allowance", target: "internal/external", source: "piece.go",
			claim: "internal/external", note: "external", admitted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			modules := map[string]*moduleSpec{
				"lib":  {nil, []string{dispatchDir + "/text"}},
				"asks": {[]string{"dispatch-lib"}, []string{dispatchDir + "/asks"}},
				"app":  {[]string{"dispatch-lib", "dispatch-asks"}, []string{dispatchDir + "/app", tables.EnvoyTree + "/cmd/dispatch"}},
			}
			target := tables.EnvoyTree + "/" + tc.target
			files := map[string]string{
				dispatchDir + "/text/text.go":              "package text\n",
				dispatchDir + "/asks/asks.go":              "package asks\n",
				dispatchDir + "/app/app.go":                "package app\n",
				tables.EnvoyTree + "/cmd/dispatch/main.go": "package main\n",
			}
			if tc.source != "" {
				source := "package piece\n"
				if tc.source == "ignored.go" {
					source = "//go:build ignore\n\n" + source
				}
				files[target+"/"+tc.source] = source
			}
			if tc.claim != "" {
				files[tables.ArchitectureDir+"/external.md"] = noteText("", nil, tables.EnvoyTree+"/"+tc.claim)
			}
			if tc.held != "" {
				modules[tc.held].claims = append(modules[tc.held].claims, target)
			}
			if tc.admitted {
				modules["lib"].deps = []string{tc.note}
			}
			root := writeRepo(t, moduleRepo(modules, files))
			mustWrite(t, root)
			imported := fixtureMod + "/" + tc.target
			code := "package text\n\nimport _ \"" + imported + "\"\n"
			putFiles(t, root, map[string]string{libFile: code})
			check, exact := checkBoth(t, root)
			if tc.admitted {
				requirePasses(t, check)
				requirePasses(t, exact)
				return
			}
			rule := libEnvoyRule
			if tc.held != "" && !strings.HasSuffix(tc.source, "_test.go") {
				rule = orderPrefix + "lib"
			}
			for _, result := range []checkResult{check, exact} {
				requireRefusal(t, result, libFile, 3, rule, imported, "lib", tc.why)
				if tc.note != "" {
					requireFailure(t, result, "add "+tc.note+" to depends_on in "+tables.ArchitectureDir+"/dispatch-lib.md")
				} else if strings.Contains(result.stderr, "to depends_on in") {
					t.Errorf("%s; want no dependency addition", result)
				}
				if tc.held != "" && strings.Contains(result.stderr, "no module holds") {
					t.Errorf("%s; %s holds the imported package", result, tc.held)
				}
				if tc.source == "" && strings.Contains(result.stderr, "only test Go files") {
					t.Errorf("%s; an unknown target is not a test-only package", result)
				}
				if strings.Contains(result.stderr, "pgx nor net/http") {
					t.Errorf("%s; a missing holder does not make this a pgx or net/http import", result)
				}
			}
			if tc.prohibited != "" {
				modules["lib"].deps = []string{tc.prohibited}
				putFiles(t, root, moduleNotes(modules))
				check, exact = checkBoth(t, root)
				if rule == libEnvoyRule {
					requireRefusal(t, check, libFile, 3, rule, imported, "lib")
					requireRefusal(t, exact, libFile, 3, rule, imported, "lib")
				} else {
					problem := "dispatch-lib.md: depends_on names the module note " + tc.prohibited + ", and lib imports no module"
					requireFailure(t, check, problem)
					requireFailure(t, exact, problem)
				}
				modules["lib"].deps = nil
			}
			if tc.note != "" {
				modules["lib"].deps = []string{tc.note}
			} else {
				removeFiles(t, root, libFile)
				putFiles(t, root, map[string]string{movedFile: strings.Replace(code, "package text", "package asks", 1)})
			}
			putFiles(t, root, moduleNotes(modules))
			check, exact = checkBoth(t, root)
			requirePasses(t, check)
			requirePasses(t, exact)
		})
	}
}

func TestCheckRefusalSuppressesDependencyAdviceForInvalidOrder(t *testing.T) {
	t.Parallel()
	for _, external := range []bool{false, true} {
		name := "a module edge"
		if external {
			name = "an exact external note addition"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			modules := checkModules()
			files := checkFiles()
			for _, id := range []string{"zza", "zzb"} {
				modules[id] = &moduleSpec{claims: []string{dispatchDir + "/" + id}}
				files[dispatchDir+"/"+id+"/p.go"] = "package " + id + "\n"
			}
			modules["zza"].deps = []string{"dispatch-zzb"}
			modules["zzb"].deps = []string{"dispatch-zza"}
			file, module, rule := dispatchDir+"/graphstore/zz.go", "graph", orderPrefix+"graph"
			imported, dependency := fixtureMod+"/internal/dispatch/access", "dispatch-projects"
			if external {
				file, module, rule = dispatchDir+"/text/zz.go", "lib", libEnvoyRule
				imported, dependency = fixtureMod+"/internal/external", "external"
				files[tables.EnvoyTree+"/internal/external/p.go"] = "package external\n"
				files[tables.ArchitectureDir+"/external.md"] = noteText("", nil, tables.EnvoyTree+"/internal/external")
			}
			files[file] = "package " + path.Base(path.Dir(file)) + "\n\nimport _ \"" + imported + "\"\n"
			root := writeRepo(t, moduleRepo(modules, files))
			writePastRefusal(t, root)
			check, exact := checkBoth(t, root)
			for _, result := range []checkResult{check, exact} {
				requireRefusal(t, result, file, 3, rule, imported, module,
					"the depends_on edges of the module notes make a cycle", "the current depends_on order is invalid")
				if strings.Contains(result.stderr, "to depends_on in") {
					t.Errorf("%s; want no dependency addition while the current order is invalid", result)
				}
			}
			modules["zza"].deps = nil
			putFiles(t, root, moduleNotes(modules))
			check, exact = checkBoth(t, root)
			edge := "add " + dependency + " to depends_on in " + tables.ArchitectureDir + "/dispatch-" + module + ".md"
			requireRefusal(t, check, file, 3, rule, imported, module, edge)
			requireRefusal(t, exact, file, 3, rule, imported, module, edge)
			modules[module].deps = append(modules[module].deps, dependency)
			putFiles(t, root, moduleNotes(modules))
			check, exact = checkBoth(t, root)
			requirePasses(t, check)
			requirePasses(t, exact)
		})
	}
}

func TestCheckRefusalPreservesOwnershipErrors(t *testing.T) {
	t.Parallel()
	file := dispatchDir + "/orphan/part.go"
	for _, tc := range []struct {
		name, first, second string
	}{
		{name: "an exact claim overlapping a glob", first: file, second: dispatchDir + "/orphan/*.go"},
		{name: "two overlapping globs", first: dispatchDir + "/orphan/part*.go", second: dispatchDir + "/orphan/*art.go"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			modules := map[string]*moduleSpec{
				"lib":   {nil, []string{dispatchDir + "/text"}},
				"asks":  {[]string{"dispatch-lib"}, []string{dispatchDir + "/asks"}},
				"graph": {[]string{"dispatch-lib"}, []string{dispatchDir + "/graphstore"}},
			}
			files := map[string]string{
				dispatchDir + "/text/text.go":             "package text\n",
				dispatchDir + "/asks/asks.go":             "package asks\n",
				dispatchDir + "/graphstore/graphstore.go": "package graphstore\n",
			}
			root := writeRepo(t, moduleRepo(modules, files))
			mustWrite(t, root)
			imported, rule := fixtureMod+"/internal/cipher/oauthwire", cipherRule
			want := "is claimed by both dispatch-asks.md and dispatch-graph.md"
			modules["asks"].claims = append(modules["asks"].claims, tc.first)
			modules["graph"].claims = append(modules["graph"].claims, tc.second)
			putFiles(t, root, map[string]string{file: "package orphan\n\nimport _ \"" + imported + "\"\n"})
			putFiles(t, root, moduleNotes(modules))
			writePastRefusal(t, root)
			check, exact := checkBoth(t, root)
			for _, result := range []checkResult{check, exact} {
				requireRefusal(t, result, file, 3, rule, imported, "", want)
				header := refusalHeader(file, 3, rule, imported)
				at := strings.Index(result.stderr, header)
				if at < 0 {
					continue
				}
				diagnostic := result.stderr[at:]
				if !strings.Contains(diagnostic, "module ownership") || !strings.Contains(diagnostic, want) {
					t.Errorf("%s; want the ownership error kept inside the import refusal", result)
				}
				for _, invented := range []string{"dispatch-.md", "The module ", "To fix it", "to depends_on in"} {
					if strings.Contains(diagnostic, invented) {
						t.Errorf("%s; unresolved ownership must not invent %q", result, invented)
					}
				}
			}
		})
	}
}

func TestCheckRefusalUsesPhysicalPosition(t *testing.T) {
	t.Parallel()
	file := dispatchDir + "/asks/import.go"
	imported := fixtureMod + "/dispatchwire/issues"
	root := writeRepo(t, moduleRepo(baselineModules(), baselineFiles(map[string]string{
		tables.WireRoot + "/issues/issues.go": "package issues\n",
		file:                                  "package asks\n\n//line logical.go:701\nimport _ \"" + imported + "\"\n",
	})))
	mustWrite(t, root)
	check, exact := checkBoth(t, root)
	for _, result := range []checkResult{check, exact} {
		requireRefusal(t, result, file, 4, orderPrefix+"asks", imported, "asks",
			"internal/dispatch/asks dispatchwire/issues dispatch-module-order-asks <ISSUE-KEY>")
		if strings.Contains(result.stderr, file+":701:") || strings.Contains(result.stderr, "logical.go:701:") {
			t.Errorf("%s; want the physical import line rather than the //line position", result)
		}
	}
	putFiles(t, root, map[string]string{fixtureBase: "internal/dispatch/asks dispatchwire/issues dispatch-module-order-asks INFRA-1\n"})
	check, exact = checkBoth(t, root)
	requirePasses(t, check)
	requirePasses(t, exact)
}

func TestCheckRefusalPreservesAbsentOwnership(t *testing.T) {
	t.Parallel()
	file := dispatchDir + "/orphan/part.go"
	imported, rule := "example.com/forbidden", "unknown-rule"
	root := writeRepo(t, moduleRepo(baselineModules(), baselineFiles(map[string]string{
		file: "package orphan\n\nimport _ \"" + imported + "\"\n",
	})))
	set, err := tables.ReadModules(os.DirFS(root))
	if err != nil {
		t.Fatal(err)
	}
	pol, err := newPolicy(set, os.DirFS(root), fixtureMod)
	if err != nil {
		t.Fatal(err)
	}
	c := &checker{repo: repository{modulePath: fixtureMod}}
	diagnostic := c.refusal(pol, file, fileImport{path: imported, line: 3}, "internal/dispatch/orphan", rule)
	if !strings.Contains(diagnostic, refusalHeader(file, 3, rule, imported)) ||
		!strings.Contains(diagnostic, "module ownership: no module holds the file") {
		t.Errorf("the refusal is %q; want the file, line, import, rule and absent ownership", diagnostic)
	}
	for _, invented := range []string{"dispatch-.md", "The module ", "To fix it", "to depends_on in"} {
		if strings.Contains(diagnostic, invented) {
			t.Errorf("the refusal is %q; absent ownership must not invent %q", diagnostic, invented)
		}
	}
}

func TestCheckRefusalUnknownRuleDoesNotClaimTestSupport(t *testing.T) {
	t.Parallel()
	file := dispatchDir + "/asks/zz.go"
	imported, rule := "example.com/forbidden", "unknown-rule"
	root := writeRepo(t, moduleRepo(baselineModules(), baselineFiles(map[string]string{
		file: "package asks\n\nimport _ \"" + imported + "\"\n",
	})))
	set, err := tables.ReadModules(os.DirFS(root))
	if err != nil {
		t.Fatal(err)
	}
	pol, err := newPolicy(set, os.DirFS(root), fixtureMod)
	if err != nil {
		t.Fatal(err)
	}
	c := &checker{repo: repository{modulePath: fixtureMod}}
	diagnostic := c.refusal(pol, file, fileImport{path: imported, line: 3}, "internal/dispatch/asks", rule)
	if !strings.Contains(diagnostic, refusalHeader(file, 3, rule, imported)) ||
		!strings.Contains(diagnostic, "denied by this rule's import list") {
		t.Errorf("the refusal is %q; want the unknown rule's import-list explanation", diagnostic)
	}
	for _, wrong := range []string{"only a test imports", "_test.go", "to depends_on in"} {
		if strings.Contains(diagnostic, wrong) {
			t.Errorf("the refusal is %q; an unknown rule must not claim %q", diagnostic, wrong)
		}
	}
}
