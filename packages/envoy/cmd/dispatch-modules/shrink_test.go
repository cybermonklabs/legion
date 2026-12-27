package main

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

func TestCheckBaseHoldsTheListsToShrink(t *testing.T) {
	t.Parallel()
	stays := "cmd/listener/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener\n"
	importAsks := "package main\n\nimport _ \"" + fixtureMod + "/internal/dispatch/asks\"\n"
	base := func(t *testing.T, edit func(root string)) (string, string) {
		t.Helper()
		return committedBase(t, crossingRepo(map[string]string{tables.EnvoyTree + "/cmd/listener/main_test.go": "internal/dispatch/asks"},
			map[string]string{fixtureCrossingList: stays}), edit)
	}
	against := checkAgainst
	addKit := func(t *testing.T, root string) {
		putFiles(t, root, map[string]string{
			fixtureKits: "internal/clock\ninternal/ctxlock\n",
			tables.EnvoyTree + "/internal/ctxlock/lock.go": "package ctxlock\n",
			dispatchDir + "/asks/lock_test.go":             "package asks\n\nimport _ \"" + fixtureMod + "/internal/ctxlock\"\n",
			tables.EnvoyTree + "/cmd/listener/lock.go":     "package main\n\nimport _ \"" + fixtureMod + "/internal/ctxlock\"\n",
		})
		mustWrite(t, root)
	}
	addLine := func(t *testing.T, root string) {
		putFiles(t, root, map[string]string{
			tables.EnvoyTree + "/cmd/listener/b_test.go": importAsks,
			fixtureCrossingList:                          stays + "cmd/listener/b_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener\n",
		})
		mustWrite(t, root)
	}

	t.Run("the base's own lists", func(t *testing.T) {
		t.Parallel()
		root, commit := base(t, nil)
		for _, result := range against(t, root, commit) {
			requirePasses(t, result)
		}
	})

	t.Run("a kit the base does not name", func(t *testing.T) {
		t.Parallel()
		root, commit := base(t, nil)
		addKit(t, root)
		for _, result := range against(t, root, commit) {
			requireFailure(t, result, kitsFile+": the base "+commit+" does not name the kit internal/ctxlock, and the list only shrinks: "+reachesRule+
				" allows Dispatch no kit that the base does not name")
		}
		check, exact := checkBoth(t, root)
		requirePasses(t, check)
		requirePasses(t, exact)
	})

	t.Run("a crossing line the base does not hold, with its import", func(t *testing.T) {
		t.Parallel()
		root, commit := base(t, nil)
		addLine(t, root)
		for _, result := range against(t, root, commit) {
			requireFailure(t, result, crossingListFile+": the base "+commit+" holds no line cmd/listener/b_test.go internal/dispatch/asks "+stayRule+
				" rm-cut-listener, and the list only shrinks: "+stayRule+" may let no import stand that the base's list does not")
		}
	})

	t.Run("a remover changed", func(t *testing.T) {
		t.Parallel()
		root, commit := base(t, nil)
		putFiles(t, root, map[string]string{fixtureCrossingList: strings.Replace(stays, "rm-cut-listener", "rm-cut-rest", 1)})
		mustWrite(t, root)
		for _, result := range against(t, root, commit) {
			requirePasses(t, result)
		}
	})

	t.Run("a kit and a line added where the base holds neither list", func(t *testing.T) {
		t.Parallel()
		root, commit := base(t, func(root string) { removeFiles(t, root, fixtureKits, fixtureCrossingList) })
		putFiles(t, root, map[string]string{fixtureKits: "internal/clock\n", fixtureCrossingList: stays})
		addKit(t, root)
		addLine(t, root)
		for _, result := range against(t, root, commit) {
			requirePasses(t, result)
		}
	})

	renamed := func(t *testing.T, mapped bool) (string, string) {
		t.Helper()
		root, commit := base(t, nil)
		renameMap(t, root, "cmd/listener", "cmd/listen")
		putFiles(t, root, map[string]string{fixtureCrossingList: strings.Replace(stays, "cmd/listener/", "cmd/listen/", 1)})
		if mapped {
			putFiles(t, root, map[string]string{"tools/moves/registry/20261220000000-listen/manifest.json": `{"id": "20261220000000-listen", "kind": "file_rename", ` +
				`"sources": ["packages/envoy/cmd/listener"], "destinations": ["packages/envoy/cmd/listen"], "writes": ["**"], "non_go_targets": ["` + fixtureCrossingList + `"]}`})
		}
		mustWrite(t, root)
		return root, commit
	}
	t.Run("a line whose importer a map that the head adds renames", func(t *testing.T) {
		t.Parallel()
		root, commit := renamed(t, true)
		for _, result := range against(t, root, commit) {
			requirePasses(t, result)
		}
	})

	t.Run("the same rename with no map", func(t *testing.T) {
		t.Parallel()
		root, commit := renamed(t, false)
		for _, result := range against(t, root, commit) {
			requireFailure(t, result, crossingListFile+": the base "+commit+" holds no line cmd/listen/main_test.go internal/dispatch/asks "+stayRule)
		}
	})

	t.Run("a base that names no commit", func(t *testing.T) {
		t.Parallel()
		root, _ := base(t, nil)
		args := []string{"check", "--base", "0000000000000000000000000000000000000000"}
		status, stdout, stderr := runCommandOutput(t, root, args...)
		requireFailure(t, checkResult{args, status, stdout, stderr}, "--base 0000000000000000000000000000000000000000 names no commit of the checkout")
	})
}

func committedBase(t *testing.T, repo map[string]string, edit func(root string)) (string, string) {
	t.Helper()
	root := writeRepo(t, repo)
	mustWrite(t, root)
	if edit != nil {
		edit(root)
	}
	gitIn(t, root, "init", "-q")
	gitIn(t, root, "add", "-A")
	gitIn(t, root, "commit", "-q", "-m", "the base")
	return root, strings.TrimSpace(gitIn(t, root, "rev-parse", "HEAD"))
}

func checkAgainst(t *testing.T, root, commit string) []checkResult {
	t.Helper()
	return checkAgainstMode(t, root, commit, "head")
}

func checkAgainstMode(t *testing.T, root, commit, mode string) []checkResult {
	t.Helper()
	var results []checkResult
	state := stagedGitBaseMode(t, root, commit, mode)
	for _, args := range [][]string{{"check", "--base", commit}, {"check", "--exact", "--base", commit}, {"staged crossing", state}, {"staged crossing exact", state}} {
		var status int
		var stdout, stderr string
		if strings.HasPrefix(args[0], "staged crossing") {
			status, stdout, stderr = runStagedCheck(t, root, state, strings.HasSuffix(args[0], "exact"))
		} else if mode == "head" {
			status, stdout, stderr = runCommandOutput(t, root, args...)
		} else {
			status, stdout, stderr = runRegistryModeCommand(t, root, mode, args...)
		}
		stderr = strings.ReplaceAll(stderr, "staged dispatch_crossing_base", commit)
		results = append(results, checkResult{args, status, stdout, stderr})
	}
	return results
}

func runRegistryModeCommand(t *testing.T, root, mode string, args ...string) (int, string, string) {
	t.Helper()
	ensureProvenanceFixture(t)
	head := strings.TrimSpace(gitIn(t, root, "rev-parse", "HEAD"))
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	commandArgs := slices.Concat([]string{"-test.run=^TestRegistryModeCommand$", "--", root}, args)
	stdout, stderr, status, err := command(root, []string{"DISPATCH_MODULES_MODE_TEST=1", "REGISTRY_MODE=" + mode, "REGISTRY_HEAD_SHA=" + head}, executable, commandArgs...)
	if err != nil {
		t.Fatal(err)
	}
	return status, string(stdout), string(stderr)
}

func TestRegistryModeCommand(t *testing.T) {
	if os.Getenv("DISPATCH_MODULES_MODE_TEST") != "1" {
		return
	}
	start := slices.Index(os.Args, "--")
	os.Exit(run(filepath.Join(os.Args[start+1], tables.EnvoyTree), os.Args[start+2:], os.Stdout, os.Stderr))
}

func TestCheckBaseExemptsOnlyWhatACarriedMapRewrites(t *testing.T) {
	t.Parallel()
	listener := "cmd/listener/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener\n"
	importOf := func(rel string) string { return "import _ \"" + fixtureMod + "/" + rel + "\"\n" }
	envoy := func(rel string) string { return tables.EnvoyTree + "/" + rel }
	move := func(kind string, sources, destinations, targets []string) map[string]string {
		quoted := func(rels []string) string {
			paths := []string{}
			for _, rel := range rels {
				paths = append(paths, `"`+envoy(rel)+`"`)
			}
			return "[" + strings.Join(paths, ", ") + "]"
		}
		return map[string]string{"tools/moves/registry/20261220000000-zzcarry/manifest.json": `{"id": "20261220000000-zzcarry", "kind": "` + kind +
			`", "sources": ` + quoted(sources) + `, "destinations": ` + quoted(destinations) + `, "writes": ["**"], "non_go_targets": ` + quoted(targets) + `}`}
	}
	crossing, kits := []string{crossingListFile}, []string{kitsFile}
	splitListener := func(t *testing.T, root string) {
		records := map[string]string{
			envoy("cmd/listener/main_test.go"):      "package main\n",
			envoy("cmd/listener/split/one_test.go"): "package split\n\n" + importOf("internal/dispatch/asks"),
		}
		putSplitMove(t, root, "20261220000000-zzcarry", envoy("cmd/listener/main_test.go"), envoy("cmd/listener/split"), records, []string{fixtureCrossingList})
		putFiles(t, root, map[string]string{
			envoy("cmd/listener/main_test.go"):      "package main\n",
			envoy("cmd/listener/split/one_test.go"): "package split\n\n" + importOf("internal/dispatch/asks"),
			fixtureCrossingList:                     "cmd/listener/split/one_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener\n",
		})
	}
	renameAsks := func(t *testing.T, root string) {
		renameMap(t, root, "internal/dispatch/asks", "internal/dispatch/questions")
	}
	renameListener := func(t *testing.T, root string) { renameMap(t, root, "cmd/listener", "cmd/listen") }
	renameClock := func(t *testing.T, root string) { renameMap(t, root, "internal/clock", "internal/timekit") }
	noLine := func(line string) string { return "holds no line " + line + ", and the list only shrinks" }
	noKit := "does not name the kit internal/timekit, and the list only shrinks"
	for _, tc := range []struct {
		name    string
		imports map[string]string
		lines   string
		base    map[string]string
		head    func(t *testing.T, root string)
		move    map[string]string
		failure string
	}{
		{name: "a line whose importer a file_split writes into an entry file", head: splitListener},
		{name: "a line whose imported package a directory file_rename moves", head: renameAsks,
			move: move("file_rename", []string{"internal/dispatch/asks"}, []string{"internal/dispatch/questions"}, crossing)},
		{name: "a line whose importer and imported package one map moves",
			head: func(t *testing.T, root string) { renameListener(t, root); renameAsks(t, root) },
			move: move("file_rename", []string{"cmd/listener", "internal/dispatch/asks"}, []string{"cmd/listen", "internal/dispatch/questions"}, crossing)},
		{name: "a line whose imported package a go_decl_extract's declarations leave",
			base: map[string]string{
				dispatchDir + "/asks/asks.go":      "package asks\n\nfunc Moved() int { return 0 }\n",
				envoy("cmd/listener/main_test.go"): "package main\n\nimport \"" + fixtureMod + "/internal/dispatch/asks\"\n\nvar _ = asks.Moved()\n",
			},
			head: func(t *testing.T, root string) {
				putMove(t, root, "20261220000000-zzcarry", map[string]any{
					"kind": "go_decl_extract", "sources": []string{envoy("internal/dispatch/asks")},
					"destinations":   []string{envoy("internal/dispatch/text/moved.go")},
					"source_package": fixtureMod + "/internal/dispatch/asks", "dest_package": fixtureMod + "/internal/dispatch/text",
					"funcs": []string{"Moved"}, "non_go_targets": []string{fixtureCrossingList},
				})
				putFiles(t, root, map[string]string{
					envoy("cmd/listener/main_test.go"): "package main\n\nimport \"" + fixtureMod + "/internal/dispatch/text\"\n\nvar _ = text.Moved()\n",
					dispatchDir + "/asks/asks.go":      "package asks\n",
					dispatchDir + "/text/moved.go":     "package text\n\nfunc Moved() int { return 0 }\n",
					fixtureCrossingList:                "cmd/listener/main_test.go internal/dispatch/text " + stayRule + " rm-cut-listener\n",
				})
			}},
		{name: "the file_split by a map that does not name crossing.txt",
			head: func(t *testing.T, root string) {
				splitListener(t, root)
				editText(t, root, movesRegistry+"/20261220000000-zzcarry/manifest.json", func(text string) string {
					return strings.ReplaceAll(text, fixtureCrossingList, fixtureKits)
				})
			},
			failure: noLine("cmd/listener/split/one_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener")},
		{name: "the directory file_rename of the imported package by a map that does not name crossing.txt", head: renameAsks,
			move:    move("file_rename", []string{"internal/dispatch/asks"}, []string{"internal/dispatch/questions"}, nil),
			failure: noLine("cmd/listener/main_test.go internal/dispatch/questions " + stayRule + " rm-cut-listener")},
		{name: "a file_rename of the importer by a map that does not name crossing.txt", head: renameListener,
			move:    move("file_rename", []string{"cmd/listener"}, []string{"cmd/listen"}, nil),
			failure: noLine("cmd/listen/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener")},
		{name: "a directory non_go_target authorizes no list", head: renameListener,
			move:    move("file_rename", []string{"cmd/listener"}, []string{"cmd/listen"}, []string{"cmd/dispatch-modules"}),
			failure: noLine("cmd/listen/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener")},
		{name: "a glob non_go_target authorizes no list", head: renameListener,
			move:    move("file_rename", []string{"cmd/listener"}, []string{"cmd/listen"}, []string{"cmd/dispatch-modules/*.txt"}),
			failure: noLine("cmd/listen/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener")},
		{name: "a line rewritten to a path no pair names",
			head: func(t *testing.T, root string) {
				removeFiles(t, root, envoy("cmd/listener/main_test.go"))
				putFiles(t, root, map[string]string{
					envoy("cmd/other/main_test.go"): "package main\n\n" + importOf("internal/dispatch/asks"),
					fixtureCrossingList:             "cmd/other/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener\n",
				})
			},
			move:    move("file_rename", []string{"cmd/listener"}, []string{"cmd/listen"}, crossing),
			failure: noLine("cmd/other/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener")},
		{name: "a line a map rewrites, with its remover changed",
			head: func(t *testing.T, root string) {
				renameListener(t, root)
				putFiles(t, root, map[string]string{fixtureCrossingList: "cmd/listen/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-rest\n"})
			},
			move: move("file_rename", []string{"cmd/listener"}, []string{"cmd/listen"}, crossing)},
		{name: "a kit that a file_rename moves", head: renameClock,
			move: move("file_rename", []string{"internal/clock"}, []string{"internal/timekit"}, kits)},
		{name: "the kit's rename by a map that does not name shared-kits.txt", head: renameClock,
			move:    move("file_rename", []string{"internal/clock"}, []string{"internal/timekit"}, crossing),
			failure: noKit},
		{name: "the kit's rename with no map", head: renameClock, failure: noKit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			imports := map[string]string{envoy("cmd/listener/main_test.go"): "internal/dispatch/asks"}
			maps.Copy(imports, tc.imports)
			files := crossingRepo(imports, map[string]string{fixtureCrossingList: listener + tc.lines})
			maps.Copy(files, tc.base)
			root, commit := committedBase(t, files, nil)
			tc.head(t, root)
			if tc.move != nil {
				putFiles(t, root, tc.move)
			}
			mustWrite(t, root)
			for _, result := range checkAgainst(t, root, commit) {
				if tc.failure == "" {
					requirePasses(t, result)
				} else {
					requireFailure(t, result, tc.failure)
				}
			}
		})
	}
}
