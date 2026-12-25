package main

import (
	"maps"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

func TestCheckReadsEveryFileTheCrossingRulesDecide(t *testing.T) {
	t.Parallel()
	own := func(rel string) string { return fixtureMod + "/" + rel }
	noLine := func(file, imported, rule string) string {
		return crossingListFile + ": no line holds " + file + " " + imported + " " + rule + ": the rule " + rule + " refuses the import of " +
			own(imported) + " in " + tables.EnvoyTree + "/" + file
	}
	for _, tc := range []struct {
		name         string
		imports      map[string]string
		files        map[string]string
		lines        string
		want, absent []string
	}{
		{name: "a Dispatch file in a directory whose name starts with _ imports one of Envoy's packages",
			files: map[string]string{tables.EnvoyTree + "/cmd/spec-check/_x/x.go": "package x\n\nimport _ \"" + own("internal/bus") + "\"\n"},
			want:  []string{noLine("cmd/spec-check/_x/x.go", "internal/bus", reachesRule)}},
		{name: "a file of the code that stays in a directory whose name starts with _ imports a Dispatch package",
			files: map[string]string{tables.EnvoyTree + "/cmd/listener/_x/x.go": "package x\n\nimport _ \"" + own("internal/dispatch/asks") + "\"\n"},
			want:  []string{noLine("cmd/listener/_x/x.go", "internal/dispatch/asks", stayRule)}},
		{name: "a Dispatch file whose name starts with _, which Go leaves out, imports one of Envoy's packages",
			files: map[string]string{tables.EnvoyTree + "/cmd/spec-check/_x.go": "package main\n\nimport _ \"" + own("internal/bus") + "\"\n"}},
		{name: "a file of subjectforms, Dispatch's library though no note claims it, imports one of Envoy's packages",
			files: map[string]string{tables.EnvoyTree + "/subjectforms/subjectforms.go": "package subjectforms\n\nimport _ \"" + own("internal/bus") + "\"\n"},
			want:  []string{noLine("subjectforms/subjectforms.go", "internal/bus", reachesRule)}},
		{name: "a test file of a test-only package under internal/dispatch that no note claims imports one of Envoy's packages",
			files: map[string]string{dispatchDir + "/zzonly/zzonly_test.go": "package zzonly\n\nimport _ \"" + own("internal/bus") + "\"\n"},
			want:  []string{noLine("internal/dispatch/zzonly/zzonly_test.go", "internal/bus", reachesRule)}},
		{name: "a test file of the code that stays imports a Dispatch package",
			imports: map[string]string{tables.EnvoyTree + "/cmd/listener/main_test.go": "internal/dispatch/asks"},
			want:    []string{noLine("cmd/listener/main_test.go", "internal/dispatch/asks", stayRule)}},
		{name: "the same import with its line",
			imports: map[string]string{tables.EnvoyTree + "/cmd/listener/main_test.go": "internal/dispatch/asks"},
			lines:   "cmd/listener/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener\n"},
		{name: "a file of infra imports a Dispatch package",
			imports: map[string]string{tables.EnvoyTree + "/infra/core/core.go": "internal/dispatch/text"},
			want:    []string{noLine("infra/core/core.go", "internal/dispatch/text", stayRule)}},
		{name: "a Dispatch test file imports one of Envoy's packages",
			imports: map[string]string{dispatchDir + "/asks/asks_test.go": "internal/bus"},
			want:    []string{noLine("internal/dispatch/asks/asks_test.go", "internal/bus", reachesRule)}},
		{name: "a claimed test file beside a package no module holds imports one of Envoy's packages",
			imports: map[string]string{tables.EnvoyTree + "/internal/weborigin/dispatch_one_test.go": "internal/bus"},
			want:    []string{noLine("internal/weborigin/dispatch_one_test.go", "internal/bus", reachesRule)}},
		{name: "a command of Dispatch's that no note claims imports one of Envoy's packages",
			imports: map[string]string{tables.EnvoyTree + "/cmd/spec-check/main.go": "internal/bus"},
			want:    []string{noLine("cmd/spec-check/main.go", "internal/bus", reachesRule)}},
		{name: "a Dispatch test file imports one of Cipher's packages",
			imports: map[string]string{dispatchDir + "/asks/asks_test.go": "internal/cipher/oauthwire"},
			want:    []string{noLine("internal/dispatch/asks/asks_test.go", "internal/cipher/oauthwire", cipherRule)},
			absent:  []string{reachesRule}},
		{name: "a Dispatch test file imports another Dispatch package",
			imports: map[string]string{dispatchDir + "/asks/asks_test.go": "internal/dispatch/text"}},
		{name: "a Dispatch test file imports a kit",
			imports: map[string]string{dispatchDir + "/asks/asks_test.go": "internal/clock"}},
		{name: "a test file of the code that stays imports one of Envoy's packages",
			imports: map[string]string{tables.EnvoyTree + "/cmd/listener/main_test.go": "internal/bus"}},
		{name: "a file of internal/lint, Dispatch's though no note claims it, imports a Dispatch package",
			imports: map[string]string{tables.EnvoyTree + "/internal/lint/zz/zz.go": "internal/dispatch/text"}},
		{name: "a Dispatch test file imports a package of internal/lint",
			imports: map[string]string{dispatchDir + "/asks/asks_test.go": "internal/lint/zz"}},
		{name: "a file of cmd/code-rules, Dispatch's though no note claims it, imports one of Envoy's packages",
			imports: map[string]string{tables.EnvoyTree + "/cmd/code-rules/main.go": "internal/bus"},
			want:    []string{noLine("cmd/code-rules/main.go", "internal/bus", reachesRule)}},
		{name: "a test file of the code that stays imports a package of internal/lint",
			imports: map[string]string{tables.EnvoyTree + "/cmd/listener/main_test.go": "internal/lint/zz"},
			want:    []string{noLine("cmd/listener/main_test.go", "internal/lint/zz", stayRule)}},
		{name: "testsleep stays outside Dispatch",
			files: map[string]string{tables.EnvoyTree + "/internal/lint/testsleep/sleeplist/plant_test.go": "package main\n\nimport _ \"" + own("internal/dispatch/asks") + "\"\n"},
			want:  []string{noLine("internal/lint/testsleep/sleeplist/plant_test.go", "internal/dispatch/asks", stayRule)}},
		{name: "a darwin arm64 file imports Envoy",
			files: map[string]string{tables.EnvoyTree + "/cmd/spec-check/plant_darwin_arm64.go": "//go:build darwin && arm64\n\npackage main\n\nimport _ \"" + own("internal/bus") + "\"\n"},
			want:  []string{noLine("cmd/spec-check/plant_darwin_arm64.go", "internal/bus", reachesRule)}},
		{name: "an extra-tag-only file imports Envoy",
			files: map[string]string{tables.EnvoyTree + "/loadtest/plant.go": "//go:build crossing_extra\n\npackage loadtest\n\nimport _ \"" + own("internal/bus") + "\"\n"},
			want:  []string{noLine("loadtest/plant.go", "internal/bus", reachesRule)}},
		{name: "an odatrace-only file imports Dispatch",
			files: map[string]string{tables.EnvoyTree + "/infra/core/plant.go": "//go:build odatrace\n\npackage core\n\nimport _ \"" + own("internal/dispatch/text") + "\"\n"},
			want:  []string{noLine("infra/core/plant.go", "internal/dispatch/text", stayRule)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := crossingRepo(tc.imports, map[string]string{fixtureCrossingList: tc.lines})
			maps.Copy(repo, tc.files)
			root := writeRepo(t, repo)
			mustWrite(t, root)
			check, exact := checkBoth(t, root)
			for _, result := range []checkResult{check, exact} {
				if len(tc.want) == 0 {
					requirePasses(t, result)
					continue
				}
				requireFailure(t, result, tc.want...)
				for _, text := range tc.absent {
					if strings.Contains(result.stderr, text) {
						t.Errorf("%s; want no failure that holds %q", result, text)
					}
				}
			}
		})
	}

	t.Run("a crossing line whose import no longer stands", func(t *testing.T) {
		t.Parallel()
		line := "cmd/listener/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener"
		root := writeRepo(t, crossingRepo(nil, map[string]string{fixtureCrossingList: line + "\n"}))
		mustWrite(t, root)
		check, exact := checkBoth(t, root)
		for _, result := range []checkResult{check, exact} {
			requireFailure(t, result, crossingListFile+": "+line+": no import needs it, and the crossing list only shrinks: a change that removes the import deletes its line")
		}
	})

	t.Run("a kit that no file of Dispatch's code imports", func(t *testing.T) {
		t.Parallel()
		root := writeRepo(t, crossingRepo(nil, map[string]string{fixtureKits: "internal/bus\ninternal/clock\n"}))
		mustWrite(t, root)
		check, exact := checkBoth(t, root)
		for _, result := range []checkResult{check, exact} {
			requireFailure(t, result, kitsFile+": no file of Dispatch's code imports the kit internal/bus, and the kit list only shrinks: a change that removes the last import deletes the kit")
			if strings.Contains(result.stderr, "the kit internal/clock") {
				t.Errorf("%s; want internal/clock, which asks/clock.go imports, named nowhere", result)
			}
		}
	})

	t.Run("two files of one package on the list, and one file's line deleted", func(t *testing.T) {
		t.Parallel()
		lines := func(files ...string) string {
			var text string
			for _, file := range files {
				text += "cmd/listener/" + file + " internal/dispatch/asks " + stayRule + " rm-cut-listener\n"
			}
			return text
		}
		files := crossingRepo(map[string]string{tables.EnvoyTree + "/cmd/listener/main_test.go": "internal/dispatch/asks"},
			map[string]string{fixtureCrossingList: lines("a_test.go", "main_test.go")})
		files[tables.EnvoyTree+"/cmd/listener/a_test.go"] = "package main\n\nimport _ \"" + own("internal/dispatch/asks") + "\"\n"
		root := writeRepo(t, files)
		mustWrite(t, root)
		check, exact := checkBoth(t, root)
		requirePasses(t, check)
		requirePasses(t, exact)
		putFiles(t, root, map[string]string{fixtureCrossingList: lines("main_test.go")})
		mustWrite(t, root)
		check, exact = checkBoth(t, root)
		for _, result := range []checkResult{check, exact} {
			requireFailure(t, result, noLine("cmd/listener/a_test.go", "internal/dispatch/asks", stayRule))
			if strings.Contains(result.stderr, "main_test.go internal") {
				t.Errorf("%s; want main_test.go's import, which its line holds, named nowhere", result)
			}
		}
	})
}
