package main

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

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
		{name: "an unclaimed reader row imports Envoy",
			files: map[string]string{tables.EnvoyTree + "/internal/cistore/reader_request_bound_test.go": "package cistore\n\nimport _ \"" + own("internal/bus") + "\"\n"},
			want:  []string{noLine("internal/cistore/reader_request_bound_test.go", "internal/bus", reachesRule)}},
		{name: "a residual cistore file imports Dispatch",
			files: map[string]string{tables.EnvoyTree + "/internal/cistore/writer.go": "package cistore\n\nimport _ \"" + own("internal/dispatch/asks") + "\"\n"},
			want:  []string{noLine("internal/cistore/writer.go", "internal/dispatch/asks", stayRule)}},
		{name: "a Dispatch row still crosses into residual cistore",
			files: map[string]string{tables.EnvoyTree + "/internal/cistore/reader_extra.go": "package cistore\n\nimport _ \"" + own("internal/cistore") + "\"\n"},
			want:  []string{noLine("internal/cistore/reader_extra.go", "internal/cistore", reachesRule)}},
		{name: "the unclaimed readme guard imports Envoy",
			files: map[string]string{tables.EnvoyTree + "/cmd/dispatch-readme-guard/main.go": "package main\n\nimport _ \"" + own("internal/bus") + "\"\n"},
			want:  []string{noLine("cmd/dispatch-readme-guard/main.go", "internal/bus", reachesRule)}},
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
		files := crossingRepo(nil, map[string]string{fixtureKits: "internal/clock\ninternal/unowned\n"})
		files[tables.EnvoyTree+"/internal/unowned/unowned.go"] = "package unowned\n"
		root := writeRepo(t, files)
		mustWrite(t, root)
		check, exact := checkBoth(t, root)
		for _, result := range []checkResult{check, exact} {
			requireFailure(t, result, kitsFile+": the kit internal/unowned has importers in fewer than two products")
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
		"cmd/cipher", "cmd/cipherd", "cmd/cipher-helper", "cmd/cipher-devrelay", "cmd/cipher-refgen", "cmd/dev-oidc-issuer", "cmd/dev-proxy-stands",
		"agentloop",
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

func TestCrossingMovingFilePatternsLeaveResidualPackagesInEnvoy(t *testing.T) {
	t.Parallel()
	root := writeRepo(t, crossingRepo(nil, nil))
	fsys := os.DirFS(root)
	set, err := tables.ReadModules(fsys)
	if err != nil {
		t.Fatal(err)
	}
	pol, err := newPolicy(set, fsys, fixtureMod)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		file string
		want bool
	}{
		{"internal/cistore/verify_watch.go", true},
		{"internal/cistore/verify_watch_new_test.go", true},
		{"internal/cistore/verify_window_test.go", true},
		{"internal/cistore/marks.go", true},
		{"internal/cistore/marks_new_test.go", true},
		{"internal/cistore/reader_request_bound_test.go", true},
		{"internal/contracts/github_authority_event.go", true},
		{"internal/contracts/github_authority_event_new_test.go", true},
		{"internal/cistore/writer.go", false},
		{"internal/cistore/verify.go", false},
		{"internal/cistore/verify_window.go", false},
		{"internal/cistore/reader/reader.go", false},
		{"internal/contracts/contracts.go", false},
	} {
		t.Run(tc.file, func(t *testing.T) {
			file := tables.EnvoyTree + "/" + tc.file
			if got, err := pol.crossingDispatchFile(file); err != nil || got != tc.want {
				t.Fatalf("Dispatch membership of %s = %t, %v; want %t", file, got, err, tc.want)
			}
		})
	}
	for _, dir := range []string{"internal/cistore", "internal/contracts"} {
		if pol.crossingInternal(tables.EnvoyTree + "/" + dir) {
			t.Fatalf("file-level moving rows changed ownership of residual package %s", dir)
		}
	}
}

func TestCrossingFilesRefusesOnlyEligibleGoSymlinks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		file string
		want bool
	}{
		{"linked.go", true},
		{"_dir/linked_test.go", true},
		{"infra/linked.go", true},
		{"_linked.go", false},
		{".linked.go", false},
		{".hidden/linked.go", false},
		{"testdata/linked.go", false},
		{"node_modules/linked.go", false},
		{"linked.txt", false},
	} {
		t.Run(tc.file, func(t *testing.T) {
			file := tables.EnvoyTree + "/" + tc.file
			_, err := crossingFiles(fstest.MapFS{file: &fstest.MapFile{Mode: fs.ModeSymlink, Data: []byte("target")}})
			if tc.want {
				if err == nil || !strings.Contains(err.Error(), file) || !strings.Contains(err.Error(), "symbolic link") {
					t.Fatalf("crossingFiles = %v; want a refusal naming eligible Go symbolic link %s", err, file)
				}
			} else if err != nil {
				t.Fatalf("excluded link blocked crossing scan: %v", err)
			}
		})
	}
}

func TestNativeCrossingRefusesHeadGoSymlinks(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"bootstrap", "head without map", "head with map"} {
		for _, file := range []string{tables.EnvoyTree + "/cmd/listener/linked.go", "tools/link.go", "tools/_fixtures/link.go"} {
			t.Run(route+"/"+file, func(t *testing.T) {
				t.Parallel()
				var edit func(string)
				if route == "bootstrap" {
					edit = func(root string) { removeFiles(t, root, fixtureCrossingList, fixtureKits) }
				}
				files := crossingRepo(nil, nil)
				if route == "head with map" {
					files["marker"] = "marker\n"
				}
				root, base := committedBase(t, files, edit)
				putFiles(t, root, map[string]string{fixtureCrossingList: "", fixtureKits: "internal/clock\n"})
				if route == "head with map" {
					removeFiles(t, root, "marker")
					putFiles(t, root, map[string]string{"moved-marker": "marker\n"})
					putMove(t, root, "20261227000003-head-link", map[string]any{
						"kind": "file_rename", "sources": []string{"marker"}, "destinations": []string{"moved-marker"},
					})
				}
				putSymlink(t, root, file, "main.go")
				commitMoveHead(t, root)
				for _, mode := range []string{"head", "merged-range"} {
					args := []string{"check", "--crossing", "--base", base}
					status, stdout, stderr := runRegistryModeCommand(t, root, mode, args...)
					result := checkResult{args, status, stdout, stderr}
					if file == "tools/_fixtures/link.go" {
						requirePasses(t, result)
					} else {
						requireFailure(t, result, strconv.Quote(file), "symbolic link")
					}
				}
				if file == tables.EnvoyTree+"/cmd/listener/linked.go" {
					status, stdout, stderr := runCommandOutput(t, root, "check", "--crossing")
					requireFailure(t, checkResult{nil, status, stdout, stderr}, strconv.Quote(file), "symbolic link")
				}
			})
		}
	}
}

func TestNativeCrossingRefusesNonRegularAddedMapInputs(t *testing.T) {
	t.Parallel()
	for _, bootstrap := range []bool{false, true} {
		for _, name := range []string{"link.go", "link.txt"} {
			t.Run(strconv.FormatBool(bootstrap)+"/"+name, func(t *testing.T) {
				t.Parallel()
				var edit func(string)
				if bootstrap {
					edit = func(root string) { removeFiles(t, root, crossingBasePaths...) }
				}
				root, base := committedBase(t, crossingRepo(nil, nil), edit)
				const id = "20261227000000-map-link"
				putMove(t, root, id, map[string]any{"kind": "file_rename", "sources": []string{"marker"}, "destinations": []string{"moved-marker"}})
				file := movesRegistry + "/" + id + "/" + name
				putSymlink(t, root, file, "manifest.json")
				commitMoveHead(t, root)
				for _, mode := range []string{"head", "merged-range"} {
					args := []string{"check", "--crossing", "--base", base}
					status, stdout, stderr := runRegistryModeCommand(t, root, mode, args...)
					requireFailure(t, checkResult{args, status, stdout, stderr}, strconv.Quote(file), "newly added move map")
				}
			})
		}
	}
}

func TestCrossingDiagnosticsQuoteControlBytePaths(t *testing.T) {
	t.Parallel()
	const relative = "linked\x1b[31m.go"
	file := tables.EnvoyTree + "/" + relative
	_, err := crossingFiles(fstest.MapFS{file: &fstest.MapFile{Mode: fs.ModeSymlink, Data: []byte("target")}})
	if err == nil || !strings.Contains(err.Error(), strconv.Quote(file)) || strings.Contains(err.Error(), "\x1b") {
		t.Fatalf("crossingFiles control-byte path refusal = %q; want the path quoted without a raw escape byte", err)
	}
	root, base := committedBase(t, crossingRepo(nil, nil), nil)
	const link = "tools/" + relative
	putSymlink(t, root, link, "target")
	commitMoveHead(t, root)
	status, stdout, stderr := runCommandOutput(t, root, "check", "--crossing", "--base", base)
	requireFailure(t, checkResult{nil, status, stdout, stderr}, strconv.Quote(link), "symbolic link")
	if strings.Contains(stderr, "\x1b") {
		t.Fatalf("native check printed an unquoted escape byte: %q", stderr)
	}
}

func TestCheckModesKeepExactListChecks(t *testing.T) {
	t.Parallel()
	root := writeRepo(t, crossingRepo(map[string]string{
		tables.EnvoyTree + "/cmd/listener/main_test.go": "internal/dispatch/asks",
		tables.EnvoyTree + "/cmd/listener/main.go":      "internal/dispatch/asks",
	}, map[string]string{fixtureCrossingList: "cmd/listener/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-rest\ncmd/listener/main.go internal/dispatch/asks " + stayRule + " rm-cut-rest\n"}))
	mustWrite(t, root)
	editText(t, root, fixtureCrossingList, swapLines)
	repo, err := findRepository(filepath.Join(root, tables.EnvoyTree))
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []checkMode{checkAll, checkModule, checkCrossing} {
		var stdout strings.Builder
		if _, err := checkWithOptions(repo, checkOptions{mode: mode}, &stdout); err != nil {
			t.Fatalf("non-exact mode %d rejected sorted-equivalent lists: %v", mode, err)
		}
		_, err := checkWithOptions(repo, checkOptions{mode: mode, exact: true}, &stdout)
		if err == nil || !strings.Contains(err.Error(), crossingListFile+" differs from its lines sorted") {
			t.Fatalf("exact mode %d = %v; want unsorted crossing-list refusal", mode, err)
		}
	}
}

func TestEnvoyOwnedPackagesCannotBecomeKits(t *testing.T) {
	t.Parallel()
	for _, tree := range []string{
		"bus", "kvwatch", "kvchunk", "session", "store", "legionagents", "cistore", "webhook",
		"mcpbridge", "dedupe", "roles", "ghrename", "routing", "verify", "config",
	} {
		t.Run(tree, func(t *testing.T) {
			t.Parallel()
			for _, suffix := range []string{"", "/child"} {
				kit := "internal/" + tree + suffix
				files := crossingRepo(nil, map[string]string{fixtureKits: "internal/clock\n" + kit + "\n"})
				files[tables.EnvoyTree+"/"+kit+"/plant.go"] = "package plant\n"
				files[tables.EnvoyTree+"/cmd/dispatch/main.go"] = "package main\n\nimport _ \"" + fixtureMod + "/" + kit + "\"\n"
				files[tables.EnvoyTree+"/internal/cipher/helper/plant.go"] = "package helper\n\nimport _ \"" + fixtureMod + "/" + kit + "\"\n"
				root := writeRepo(t, files)
				status, stdout, stderr := runCommandOutput(t, root, "check", "--crossing")
				requireFailure(t, checkResult{nil, status, stdout, stderr}, "the kit "+kit+" is product-owned")
			}
		})
	}
}
