package main

import (
	"maps"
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
	// addKit names internal/bus a kit, with a Dispatch file that imports it, beside internal/clock.
	addKit := func(t *testing.T, root string) {
		putFiles(t, root, map[string]string{
			fixtureKits:                       "internal/bus\ninternal/clock\n",
			dispatchDir + "/asks/bus_test.go": "package asks\n\nimport _ \"" + fixtureMod + "/internal/bus\"\n",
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
		for _, result := range checkAgainst(t, root, commit) {
			requirePasses(t, result)
		}
	})

	t.Run("a kit the base does not name", func(t *testing.T) {
		t.Parallel()
		root, commit := base(t, nil)
		addKit(t, root)
		for _, result := range checkAgainst(t, root, commit) {
			requireFailure(t, result, kitsFile+": the base "+commit+" does not name the kit internal/bus, and the list only shrinks: "+reachesRule+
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
		for _, result := range checkAgainst(t, root, commit) {
			requireFailure(t, result, crossingListFile+": the base "+commit+" holds no line cmd/listener/b_test.go internal/dispatch/asks "+stayRule+
				" rm-cut-listener, and the list only shrinks: "+stayRule+" may let no import stand that the base's list does not")
		}
	})

	t.Run("a remover changed", func(t *testing.T) {
		t.Parallel()
		root, commit := base(t, nil)
		putFiles(t, root, map[string]string{fixtureCrossingList: strings.Replace(stays, "rm-cut-listener", "rm-cut-rest", 1)})
		mustWrite(t, root)
		for _, result := range checkAgainst(t, root, commit) {
			requirePasses(t, result)
		}
	})

	t.Run("a kit and a line added where the base holds neither list", func(t *testing.T) {
		t.Parallel()
		root, commit := base(t, func(root string) { removeFiles(t, root, fixtureKits, fixtureCrossingList) })
		putFiles(t, root, map[string]string{fixtureKits: "internal/clock\n", fixtureCrossingList: stays})
		addKit(t, root)
		addLine(t, root)
		for _, result := range checkAgainst(t, root, commit) {
			requirePasses(t, result)
		}
	})

	renamed := func(t *testing.T, mapped bool) (string, string) {
		t.Helper()
		root, commit := base(t, nil)
		renameMap(t, root, "cmd/listener", "cmd/listen")
		putFiles(t, root, map[string]string{fixtureCrossingList: strings.Replace(stays, "cmd/listener/", "cmd/listen/", 1)})
		if mapped {
			putFiles(t, root, moveManifest(fileRename, []string{"cmd/listener"}, []string{"cmd/listen"}, []string{crossingListFile}))
		}
		mustWrite(t, root)
		return root, commit
	}
	t.Run("a line whose importer a map that the head adds renames", func(t *testing.T) {
		t.Parallel()
		root, commit := renamed(t, true)
		for _, result := range checkAgainst(t, root, commit) {
			requirePasses(t, result)
		}
	})

	t.Run("the same rename with no map", func(t *testing.T) {
		t.Parallel()
		root, commit := renamed(t, false)
		for _, result := range checkAgainst(t, root, commit) {
			requireFailure(t, result, crossingListFile+": the base "+commit+" holds no line cmd/listen/main_test.go internal/dispatch/asks "+stayRule)
		}
	})

	t.Run("a base that names no commit", func(t *testing.T) {
		t.Parallel()
		root, _ := base(t, nil)
		for _, result := range checkAgainst(t, root, "0000000000000000000000000000000000000000") {
			requireFailure(t, result, "--base 0000000000000000000000000000000000000000 names no commit of the checkout")
		}
	})
}

// committedBase writes repo, runs write, applies edit to the tree where it is not nil, and commits
// the tree as a new git repository's first commit, the base of a check --base; it returns the root
// and the commit.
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

// checkAgainst runs check and check --exact in root, each with --base commit.
func checkAgainst(t *testing.T, root, commit string) []checkResult {
	t.Helper()
	var results []checkResult
	for _, args := range [][]string{{"check", "--base", commit}, {"check", "--exact", "--base", commit}} {
		status, stdout, stderr := runCommandOutput(t, root, args...)
		results = append(results, checkResult{args, status, stdout, stderr})
	}
	return results
}

// carryMap is the registry directory of the move map that a test's head adds.
const carryMap = "tools/moves/registry/20261220000000-zzcarry"

// moveManifest is the manifest of a move map of kind that the head's registry adds, in carryMap: it
// pairs sources with destinations by index and names targets among its non_go_targets, each a path
// under packages/envoy.
func moveManifest(kind moveKind, sources, destinations, targets []string) map[string]string {
	quoted := func(rels []string) string {
		paths := []string{}
		for _, rel := range rels {
			paths = append(paths, `"`+tables.EnvoyTree+"/"+rel+`"`)
		}
		return "[" + strings.Join(paths, ", ") + "]"
	}
	return map[string]string{carryMap + "/manifest.json": `{"id": "20261220000000-zzcarry", "kind": "` + string(kind) +
		`", "sources": ` + quoted(sources) + `, "destinations": ` + quoted(destinations) + `, "non_go_targets": ` + quoted(targets) + `}`}
}

func TestCheckBaseExemptsOnlyWhatACarriedMapRewrites(t *testing.T) {
	t.Parallel()
	listener := "cmd/listener/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener\n"
	importOf := func(rel string) string { return "import _ \"" + fixtureMod + "/" + rel + "\"\n" }
	envoy := func(rel string) string { return tables.EnvoyTree + "/" + rel }
	crossing, kits := []string{crossingListFile}, []string{kitsFile}
	// splitListener leaves main_test.go as a file_split of it does: its import in an entry file
	// under cmd/listener/split, and the crossing line of that entry.
	splitListener := func(t *testing.T, root string) {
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
		imports map[string]string // the base's imports beside main_test.go's of asks
		lines   string            // the base's crossing lines beside main_test.go's
		head    func(t *testing.T, root string)
		move    map[string]string // the head's move map, none where nil
		failure string            // the failure of the head's check, none where empty
	}{
		{name: "a line whose importer a file_split writes into an entry file", head: splitListener,
			move: moveManifest(fileSplit, []string{"cmd/listener/main_test.go"}, []string{"cmd/listener/split"}, crossing)},
		{name: "a line whose imported package a directory file_rename moves", head: renameAsks,
			move: moveManifest(fileRename, []string{"internal/dispatch/asks"}, []string{"internal/dispatch/questions"}, crossing)},
		{name: "a line whose importer and imported package one map moves",
			head: func(t *testing.T, root string) { renameListener(t, root); renameAsks(t, root) },
			move: moveManifest(fileRename, []string{"cmd/listener", "internal/dispatch/asks"}, []string{"cmd/listen", "internal/dispatch/questions"}, crossing)},
		{name: "a line whose importer a go_decl_extract's declarations land in",
			imports: map[string]string{envoy("internal/weborigin/weborigin.go"): "internal/dispatch/asks"},
			lines:   "internal/weborigin/weborigin.go internal/dispatch/asks " + stayRule + " rm-cut-rest\n",
			head: func(t *testing.T, root string) {
				putFiles(t, root, map[string]string{
					envoy("internal/weborigin/weborigin.go"):   "package weborigin\n",
					envoy("internal/originwire/originwire.go"): "package originwire\n\n" + importOf("internal/dispatch/asks"),
					fixtureCrossingList:                        listener + "internal/originwire/originwire.go internal/dispatch/asks " + stayRule + " rm-cut-rest\n",
				})
			},
			move: moveManifest(goDeclExtract, []string{"internal/weborigin"}, []string{"internal/originwire/originwire.go"}, crossing)},
		{name: "a line whose imported package a go_decl_extract's declarations leave",
			head: func(t *testing.T, root string) {
				putFiles(t, root, map[string]string{
					envoy("cmd/listener/main_test.go"): "package main\n\n" + importOf("internal/dispatch/text"),
					dispatchDir + "/text/moved.go":     "package text\n",
					fixtureCrossingList:                "cmd/listener/main_test.go internal/dispatch/text " + stayRule + " rm-cut-listener\n",
				})
			},
			move: moveManifest(goDeclExtract, []string{"internal/dispatch/asks"}, []string{"internal/dispatch/text/moved.go"}, crossing)},
		{name: "the file_split by a map that does not name crossing.txt", head: splitListener,
			move:    moveManifest(fileSplit, []string{"cmd/listener/main_test.go"}, []string{"cmd/listener/split"}, kits),
			failure: noLine("cmd/listener/split/one_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener")},
		{name: "the directory file_rename of the imported package by a map that does not name crossing.txt", head: renameAsks,
			move:    moveManifest(fileRename, []string{"internal/dispatch/asks"}, []string{"internal/dispatch/questions"}, nil),
			failure: noLine("cmd/listener/main_test.go internal/dispatch/questions " + stayRule + " rm-cut-listener")},
		{name: "a file_rename of the importer by a map that does not name crossing.txt", head: renameListener,
			move:    moveManifest(fileRename, []string{"cmd/listener"}, []string{"cmd/listen"}, nil),
			failure: noLine("cmd/listen/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener")},
		{name: "a line rewritten to a path no pair names",
			head: func(t *testing.T, root string) {
				removeFiles(t, root, envoy("cmd/listener/main_test.go"))
				putFiles(t, root, map[string]string{
					envoy("cmd/other/main_test.go"): "package main\n\n" + importOf("internal/dispatch/asks"),
					fixtureCrossingList:             "cmd/other/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener\n",
				})
			},
			move:    moveManifest(fileRename, []string{"cmd/listener"}, []string{"cmd/listen"}, crossing),
			failure: noLine("cmd/other/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener")},
		{name: "a line a map rewrites, with its remover changed",
			head: func(t *testing.T, root string) {
				renameListener(t, root)
				putFiles(t, root, map[string]string{fixtureCrossingList: "cmd/listen/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-rest\n"})
			},
			move:    moveManifest(fileRename, []string{"cmd/listener"}, []string{"cmd/listen"}, crossing),
			failure: noLine("cmd/listen/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-rest")},
		{name: "a kit that a file_rename moves", head: renameClock,
			move: moveManifest(fileRename, []string{"internal/clock"}, []string{"internal/timekit"}, kits)},
		{name: "the kit's rename by a map that does not name shared-kits.txt", head: renameClock,
			move:    moveManifest(fileRename, []string{"internal/clock"}, []string{"internal/timekit"}, crossing),
			failure: noKit},
		{name: "the kit's rename with no map", head: renameClock, failure: noKit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			imports := map[string]string{envoy("cmd/listener/main_test.go"): "internal/dispatch/asks"}
			maps.Copy(imports, tc.imports)
			root, commit := committedBase(t, crossingRepo(imports, map[string]string{fixtureCrossingList: listener + tc.lines}), nil)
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

func TestCheckBaseRefusesAMoveMapThatIsNoMap(t *testing.T) {
	t.Parallel()
	listener := "cmd/listener/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener\n"
	manifest := carryMap + "/manifest.json"
	// mapOf is a manifest that renames cmd/listener with kind, sources and destinations as given,
	// each JSON, and names the crossing list among its non_go_targets.
	mapOf := func(kind, sources, destinations string) string {
		return `{"id": "20261220000000-zzcarry", "kind": ` + kind + `, "sources": ` + sources + `, "destinations": ` + destinations +
			`, "non_go_targets": ["` + fixtureCrossingList + `"]}`
	}
	listenerDir, listenDir := `["`+tables.EnvoyTree+`/cmd/listener"]`, `["`+tables.EnvoyTree+`/cmd/listen"]`
	for _, tc := range []struct {
		name, manifest string
		want           []string // what the failure names beside the manifest
	}{
		{"a file_rename with a source that no destination pairs",
			mapOf(`"file_rename"`, `["`+tables.EnvoyTree+`/cmd/listener", "`+tables.EnvoyTree+`/cmd/other"]`, listenDir), []string{"2 sources and 1 destinations"}},
		{"a kind that the move tool does not know", mapOf(`"file_move"`, listenerDir, listenDir), []string{`"file_move"`}},
		{"a source that is no clean path", mapOf(`"file_rename"`, `["`+tables.EnvoyTree+`/cmd/../cmd/listener"]`, listenDir),
			[]string{`"` + tables.EnvoyTree + `/cmd/../cmd/listener"`}},
		{"a destination outside the repository", mapOf(`"file_rename"`, listenerDir, `["../cmd/listen"]`), []string{`"../cmd/listen"`}},
		{"a go_decl_extract with no destination", mapOf(`"go_decl_extract"`, listenerDir, `[]`), []string{"destinations"}},
		{"a file_split of two files",
			mapOf(`"file_split"`, `["`+tables.EnvoyTree+`/cmd/listener/main_test.go", "`+tables.EnvoyTree+`/cmd/listener/main.go"]`, listenDir), []string{"file_split"}},
		{"a manifest that is no JSON object", `["file_rename"]`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, commit := committedBase(t, crossingRepo(map[string]string{tables.EnvoyTree + "/cmd/listener/main_test.go": "internal/dispatch/asks"},
				map[string]string{fixtureCrossingList: listener}), nil)
			renameMap(t, root, "cmd/listener", "cmd/listen")
			putFiles(t, root, map[string]string{manifest: tc.manifest})
			for _, result := range checkAgainst(t, root, commit) {
				requireFailure(t, result, append([]string{"read the move maps that the head adds to the base " + commit + ": " + manifest}, tc.want...)...)
			}
		})
	}
}
