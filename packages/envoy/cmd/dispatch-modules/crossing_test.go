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

	t.Run("a kit with no importing product", func(t *testing.T) {
		t.Parallel()
		root := writeRepo(t, crossingRepo(nil, map[string]string{fixtureKits: "internal/bus\ninternal/clock\n"}))
		mustWrite(t, root)
		check, exact := checkBoth(t, root)
		for _, result := range []checkResult{check, exact} {
			requireFailure(t, result, kitsFile+": the kit internal/bus has importers in fewer than two products")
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

func TestCrossingClassifiesCipherOwnedRoots(t *testing.T) {
	t.Parallel()
	for _, target := range []string{
		"internal/cipher", "internal/cipher/child",
		"internal/cipherclient", "internal/cipherclient/child",
		"internal/ciphertoken", "internal/ciphertoken/child",
		"internal/holdrecord", "internal/holdrecord/child",
		"internal/dpopproof", "internal/dpopproof/child",
		"internal/oauthrefusal", "internal/oauthrefusal/child",
		"internal/ratelimit", "internal/ratelimit/child",
	} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			for _, importer := range []string{"cmd/dispatch/main.go", "loadtest/plant.go"} {
				repo := crossingRepo(nil, map[string]string{fixtureCrossingList: importer + " " + target + " " + cipherRule + " rm-cut-rest\n"})
				repo[tables.EnvoyTree+"/"+importer] = "package main\n\nimport _ \"" + fixtureMod + "/" + target + "\"\n"
				root := writeRepo(t, repo)
				status, stdout, stderr := runCommandOutput(t, root, "check", "--crossing")
				requirePasses(t, checkResult{nil, status, stdout, stderr})
				putFiles(t, root, map[string]string{fixtureCrossingList: importer + " " + target + " " + reachesRule + " rm-cut-rest\n"})
				status, stdout, stderr = runCommandOutput(t, root, "check", "--crossing")
				requireFailure(t, checkResult{nil, status, stdout, stderr}, "no line holds "+importer+" "+target+" "+cipherRule)
			}
		})
	}
	for _, target := range []string{
		"internal/ciphertext", "internal/cipherclients", "internal/ciphertokens",
		"internal/holdrecords", "internal/dpopproofs", "internal/oauthrefusals",
		"internal/ratelimits",
	} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			root := writeRepo(t, crossingRepo(map[string]string{
				tables.EnvoyTree + "/cmd/dispatch/main.go": target,
			}, map[string]string{
				fixtureCrossingList: "cmd/dispatch/main.go " + target + " " + reachesRule + " rm-cut-rest\n",
			}))
			status, stdout, stderr := runCommandOutput(t, root, "check", "--crossing")
			requirePasses(t, checkResult{nil, status, stdout, stderr})
		})
	}
}

func TestKitsNeedTwoIndependentProductsNotDispatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		files []string
		want  string
	}{
		{"Cipher and Envoy", []string{"internal/cipher/helper/plant.go", "internal/session/plant.go"}, ""},
		{"Dispatch and Cipher", []string{"cmd/dispatch/main.go", "internal/cipher/helper/plant.go"}, ""},
		{"Dispatch and Envoy", []string{"cmd/dispatch/main.go", "cmd/listener/main.go"}, ""},
		{"Cipher alone", []string{"internal/cipher/helper/plant.go", "internal/cipherclient/plant.go"}, "fewer than two products"},
		{"Envoy alone", []string{"cmd/listener/main.go", "infra/core/core.go"}, "fewer than two products"},
		{"self test is not another product", []string{"internal/cipher/helper/plant.go", "internal/ctxlock/plant_test.go"}, "fewer than two products"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := crossingRepo(nil, map[string]string{fixtureKits: "internal/clock\ninternal/ctxlock\n"})
			repo[tables.EnvoyTree+"/internal/ctxlock/ctxlock.go"] = "package ctxlock\n"
			for _, file := range tc.files {
				repo[tables.EnvoyTree+"/"+file] = "package plant\n\nimport _ \"" + fixtureMod + "/internal/ctxlock\"\n"
			}
			root := writeRepo(t, repo)
			status, stdout, stderr := runCommandOutput(t, root, "check", "--crossing")
			result := checkResult{nil, status, stdout, stderr}
			if tc.want == "" {
				requirePasses(t, result)
			} else {
				requireFailure(t, result, "the kit internal/ctxlock has importers in "+tc.want)
			}
		})
	}
}

func TestKitImportersIncludeAllCipherRoots(t *testing.T) {
	t.Parallel()
	for _, tree := range []string{
		"internal/cipher", "internal/cipherclient", "internal/ciphertoken",
		"internal/holdrecord", "internal/dpopproof", "internal/oauthrefusal",
		"internal/ratelimit",
		"cmd/cipher", "cmd/cipherd", "cmd/cipher-helper", "cmd/cipher-devrelay", "cmd/cipher-refgen",
		"cipheraddr", "cipherappops", "cipherclient", "cipheroauth", "ciphertest", "cipherwire",
	} {
		t.Run(tree, func(t *testing.T) {
			t.Parallel()
			for _, suffix := range []string{"/plant.go", "/child/plant.go"} {
				repo := crossingRepo(nil, map[string]string{fixtureKits: "internal/clock\ninternal/ctxlock\n"})
				repo[tables.EnvoyTree+"/internal/ctxlock/ctxlock.go"] = "package ctxlock\n"
				repo[tables.EnvoyTree+"/internal/session/plant.go"] = "package session\n\nimport _ \"" + fixtureMod + "/internal/ctxlock\"\n"
				repo[tables.EnvoyTree+"/"+tree+suffix] = "package plant\n\nimport _ \"" + fixtureMod + "/internal/ctxlock\"\n"
				root := writeRepo(t, repo)
				status, stdout, stderr := runCommandOutput(t, root, "check", "--crossing")
				requirePasses(t, checkResult{nil, status, stdout, stderr})
			}
		})
	}
}

func TestCipherOwnedPackagesCannotBecomeKits(t *testing.T) {
	t.Parallel()
	for _, kit := range []string{"internal/holdrecord", "internal/dpopproof", "internal/oauthrefusal", "internal/ratelimit", "internal/ratelimit/child"} {
		t.Run(kit, func(t *testing.T) {
			t.Parallel()
			repo := crossingRepo(nil, map[string]string{fixtureKits: "internal/clock\n" + kit + "\n"})
			repo[tables.EnvoyTree+"/"+kit+"/plant.go"] = "package plant\n"
			repo[tables.EnvoyTree+"/cmd/listener/main.go"] = "package main\n\nimport _ \"" + fixtureMod + "/" + kit + "\"\n"
			repo[tables.EnvoyTree+"/internal/cipher/helper/plant.go"] = "package helper\n\nimport _ \"" + fixtureMod + "/" + kit + "\"\n"
			root := writeRepo(t, repo)
			status, stdout, stderr := runCommandOutput(t, root, "check", "--crossing")
			requireFailure(t, checkResult{nil, status, stdout, stderr}, "the kit "+kit+" is product-owned")
		})
	}
}

func TestCrossingClassifiesSignedrecordAsEnvoy(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"internal/bus/signedrecord", "internal/bus/signedrecord/child"} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			for _, importer := range []string{"cmd/dispatch/main.go", "loadtest/plant.go"} {
				repo := crossingRepo(nil, map[string]string{fixtureCrossingList: importer + " " + target + " " + reachesRule + " rm-cut-rest\n"})
				repo[tables.EnvoyTree+"/"+importer] = "package main\n\nimport _ \"" + fixtureMod + "/" + target + "\"\n"
				root := writeRepo(t, repo)
				status, stdout, stderr := runCommandOutput(t, root, "check", "--crossing")
				requirePasses(t, checkResult{nil, status, stdout, stderr})
				putFiles(t, root, map[string]string{fixtureCrossingList: importer + " " + target + " " + cipherRule + " rm-cut-rest\n"})
				status, stdout, stderr = runCommandOutput(t, root, "check", "--crossing")
				requireFailure(t, checkResult{nil, status, stdout, stderr}, "no line holds "+importer+" "+target+" "+reachesRule)
			}
		})
	}
}

func TestSignedrecordImportersCountAsEnvoy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		other string
		want  string
	}{
		{"Cipher supplies a second product", "internal/cipher/helper/plant.go", ""},
		{"Envoy remains one product", "internal/session/plant.go", "fewer than two products"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, tree := range []string{"internal/bus/signedrecord", "internal/bus/signedrecord/child"} {
				repo := crossingRepo(nil, map[string]string{fixtureKits: "internal/clock\ninternal/ctxlock\n"})
				repo[tables.EnvoyTree+"/internal/ctxlock/ctxlock.go"] = "package ctxlock\n"
				repo[tables.EnvoyTree+"/"+tree+"/plant.go"] = "package plant\n\nimport _ \"" + fixtureMod + "/internal/ctxlock\"\n"
				repo[tables.EnvoyTree+"/"+tc.other] = "package plant\n\nimport _ \"" + fixtureMod + "/internal/ctxlock\"\n"
				root := writeRepo(t, repo)
				status, stdout, stderr := runCommandOutput(t, root, "check", "--crossing")
				result := checkResult{nil, status, stdout, stderr}
				if tc.want == "" {
					requirePasses(t, result)
				} else {
					requireFailure(t, result, "the kit internal/ctxlock has importers in "+tc.want)
				}
			}
		})
	}
}
