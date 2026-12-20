package main

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

// carryArg names carryMap as write --carry takes it, from packages/envoy.
const carryArg = "../../" + carryMap

// applyRename applies to the fixture at root the file_rename of packages/envoy/<from> to <to> as
// renameMap does, and leaves the crossing list and the kit list as they were, as the move tool
// leaves them for a map that names them among its non_go_targets: their lines name paths under
// packages/envoy, which are neither the map's source paths nor their import paths.
func applyRename(t *testing.T, root, from, to string) {
	t.Helper()
	lists := map[string]string{}
	for _, name := range []string{fixtureCrossingList, fixtureKits} {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		lists[name] = string(data)
	}
	renameMap(t, root, from, to)
	putFiles(t, root, lists)
}

// goFile is a Go file of package pkg that imports each of rels, packages of the fixture's module.
func goFile(pkg string, rels ...string) string {
	text := "package " + pkg + "\n"
	for _, rel := range rels {
		text += "\nimport _ \"" + fixtureMod + "/" + rel + "\"\n"
	}
	return text
}

func TestWriteCarryRewritesTheListsForItsMap(t *testing.T) {
	t.Parallel()
	listener := "cmd/listener/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener\n"
	weborigin := "internal/weborigin/weborigin.go internal/dispatch/asks " + stayRule + " rm-cut-rest\n"
	originwire := "internal/originwire/originwire.go internal/dispatch/asks " + stayRule + " rm-cut-rest\n"
	envoy := func(rel string) string { return tables.EnvoyTree + "/" + rel }
	crossing, kits := []string{crossingListFile}, []string{kitsFile}
	splitMap := moveManifest(fileSplit, []string{"cmd/listener/main_test.go"}, []string{"cmd/listener/split"}, crossing)
	extractMap := moveManifest(goDeclExtract, []string{"internal/weborigin"}, []string{"internal/originwire/originwire.go"}, crossing)
	for _, tc := range []struct {
		name    string
		imports map[string]string               // the base's imports beside main_test.go's of asks
		lines   string                          // the base's crossing lines beside main_test.go's
		head    func(t *testing.T, root string) // applies the map, and leaves the lists as they were
		move    map[string]string
		// wantLines and wantKits are the crossing list and the kit list that write --carry writes,
		// the base's where empty.
		wantLines, wantKits string
		failure             string // check's failure at the head, none where empty
	}{
		{name: "a file_rename of a listed importer",
			head:      func(t *testing.T, root string) { applyRename(t, root, "cmd/listener", "cmd/listen") },
			move:      moveManifest(fileRename, []string{"cmd/listener"}, []string{"cmd/listen"}, crossing),
			wantLines: "cmd/listen/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener\n"},
		{name: "a file_split of a listed file, onto the entry that holds the import",
			head: func(t *testing.T, root string) {
				putFiles(t, root, map[string]string{
					envoy("cmd/listener/main_test.go"):      goFile("main"),
					envoy("cmd/listener/split/one_test.go"): goFile("split", "internal/dispatch/asks"),
					envoy("cmd/listener/split/two_test.go"): goFile("split"),
				})
			},
			move:      splitMap,
			wantLines: "cmd/listener/split/one_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener\n"},
		{name: "a file_split whose shared file still imports the package",
			head: func(t *testing.T, root string) {
				putFiles(t, root, map[string]string{
					envoy("cmd/listener/split/one_test.go"): goFile("split", "internal/dispatch/asks"),
					envoy("cmd/listener/split/two_test.go"): goFile("split"),
				})
			},
			move:      splitMap,
			wantLines: listener + "cmd/listener/split/one_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener\n"},
		{name: "a go_decl_extract that moves the importing declaration",
			imports: map[string]string{envoy("internal/weborigin/weborigin.go"): "internal/dispatch/asks"}, lines: weborigin,
			head: func(t *testing.T, root string) {
				putFiles(t, root, map[string]string{
					envoy("internal/weborigin/weborigin.go"):   goFile("weborigin"),
					envoy("internal/originwire/originwire.go"): goFile("originwire", "internal/dispatch/asks"),
				})
			},
			move:      extractMap,
			wantLines: listener + originwire},
		{name: "a go_decl_extract whose source still imports the package",
			imports: map[string]string{envoy("internal/weborigin/weborigin.go"): "internal/dispatch/asks"}, lines: weborigin,
			head: func(t *testing.T, root string) {
				putFiles(t, root, map[string]string{envoy("internal/originwire/originwire.go"): goFile("originwire", "internal/dispatch/asks")})
			},
			move:      extractMap,
			wantLines: listener + originwire + weborigin},
		{name: "a file_rename of the imported package",
			head: func(t *testing.T, root string) {
				applyRename(t, root, "internal/dispatch/asks", "internal/dispatch/questions")
			},
			move:      moveManifest(fileRename, []string{"internal/dispatch/asks"}, []string{"internal/dispatch/questions"}, crossing),
			wantLines: "cmd/listener/main_test.go internal/dispatch/questions " + stayRule + " rm-cut-listener\n"},
		{name: "a go_decl_extract out of the imported package",
			head: func(t *testing.T, root string) {
				putFiles(t, root, map[string]string{
					envoy("cmd/listener/main_test.go"): goFile("main", "internal/dispatch/text"),
					dispatchDir + "/text/moved.go":     goFile("text"),
				})
			},
			move:      moveManifest(goDeclExtract, []string{"internal/dispatch/asks"}, []string{"internal/dispatch/text/moved.go"}, crossing),
			wantLines: "cmd/listener/main_test.go internal/dispatch/text " + stayRule + " rm-cut-listener\n"},
		{name: "a kit that a file_rename moves",
			head:     func(t *testing.T, root string) { applyRename(t, root, "internal/clock", "internal/timekit") },
			move:     moveManifest(fileRename, []string{"internal/clock"}, []string{"internal/timekit"}, kits),
			wantKits: "internal/timekit\n"},
		{name: "an import that the moved code holds and no line held",
			head: func(t *testing.T, root string) {
				putFiles(t, root, map[string]string{
					envoy("cmd/listener/main_test.go"):      goFile("main"),
					envoy("cmd/listener/split/one_test.go"): goFile("split", "internal/dispatch/asks", "internal/dispatch/text"),
				})
			},
			move:      splitMap,
			wantLines: "cmd/listener/split/one_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener\n",
			failure: crossingListFile + ": no line holds cmd/listener/split/one_test.go internal/dispatch/text " + stayRule + ": the rule " + stayRule +
				" refuses the import of " + fixtureMod + "/internal/dispatch/text in " + envoy("cmd/listener/split/one_test.go")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			imports := map[string]string{envoy("cmd/listener/main_test.go"): "internal/dispatch/asks"}
			maps.Copy(imports, tc.imports)
			root, commit := committedBase(t, crossingRepo(imports, map[string]string{fixtureCrossingList: listener + tc.lines}), nil)
			tc.head(t, root)
			putFiles(t, root, tc.move)
			if status, _, stderr := runCommandOutput(t, root, "write", "--carry", carryArg); status != 0 {
				t.Fatalf("write --carry exits %d: %s", status, stderr)
			}
			wantLines, wantKits := tc.wantLines, tc.wantKits
			if wantLines == "" {
				wantLines = listener
			}
			if wantKits == "" {
				wantKits = "internal/clock\n"
			}
			written := outputs(t, root)
			if got := written[fixtureCrossingList]; got != wantLines {
				t.Errorf("write --carry wrote the crossing list\n%s\nwant\n%s", got, wantLines)
			}
			if got := written[fixtureKits]; got != wantKits {
				t.Errorf("write --carry wrote the kit list\n%s\nwant\n%s", got, wantKits)
			}
			for _, result := range checkAgainst(t, root, commit) {
				if tc.failure == "" {
					requirePasses(t, result)
					continue
				}
				requireFailure(t, result, tc.failure)
				if strings.Contains(result.stderr, "the list only shrinks: ") {
					t.Errorf("%s; want the written list to pass the base's", result)
				}
			}
		})
	}
}

func TestWriteCarryRefusesWhatCheckBaseWouldRefuse(t *testing.T) {
	t.Parallel()
	listener := "cmd/listener/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener\n"
	for _, tc := range []struct {
		name   string
		rename [2]string // the file_rename that the head applies, cmd/listener's where empty
		move   map[string]string
		args   []string
		status int
		want   []string
	}{
		{name: "a map that does not name the crossing list it rewrites",
			move: moveManifest(fileRename, []string{"cmd/listener"}, []string{"cmd/listen"}, []string{kitsFile}), args: []string{"--carry", carryArg}, status: 1,
			want: []string{carryMap + "/manifest.json", "cmd/listen/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener", tables.EnvoyTree + "/" + crossingListFile}},
		{name: "a map that does not name the kit list whose kit it renames", rename: [2]string{"internal/clock", "internal/timekit"},
			move: moveManifest(fileRename, []string{"internal/clock"}, []string{"internal/timekit"}, []string{crossingListFile}), args: []string{"--carry", carryArg}, status: 1,
			want: []string{carryMap + "/manifest.json", "internal/timekit", tables.EnvoyTree + "/" + kitsFile}},
		{name: "a map that is no map",
			move: map[string]string{carryMap + "/manifest.json": `{"kind": "file_rename", "sources": ["packages/envoy/cmd/listener"], "destinations": []}`},
			args: []string{"--carry=" + carryArg}, status: 1, want: []string{carryMap + "/manifest.json", "destinations"}},
		{name: "a registry directory with no map", args: []string{"--carry", carryArg}, status: 1, want: []string{carryMap + "/manifest.json"}},
		{name: "a path outside the registry", args: []string{"--carry", "../../tools/moves/README.md"}, status: 2, want: []string{"tools/moves/README.md"}},
		{name: "--carry with no map", args: []string{"--carry"}, status: 2, want: []string{"write takes no argument but --carry"}},
		{name: "--carry twice", args: []string{"--carry", carryArg, "--carry", carryArg}, status: 2, want: []string{"write takes no argument but --carry"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, _ := committedBase(t, crossingRepo(map[string]string{tables.EnvoyTree + "/cmd/listener/main_test.go": "internal/dispatch/asks"},
				map[string]string{fixtureCrossingList: listener}), nil)
			if tc.rename == ([2]string{}) {
				tc.rename = [2]string{"cmd/listener", "cmd/listen"}
			}
			applyRename(t, root, tc.rename[0], tc.rename[1])
			putFiles(t, root, tc.move)
			before := outputs(t, root)
			status, stderr := runCommand(t, root, append([]string{"write"}, tc.args...)...)
			if status != tc.status {
				t.Errorf("write %q exits %d: %s; want %d", tc.args, status, stderr, tc.status)
			}
			for _, want := range tc.want {
				if !strings.Contains(stderr, want) {
					t.Errorf("write %q says %s; want it to name %s", tc.args, stderr, want)
				}
			}
			if after := outputs(t, root); !maps.Equal(after, before) {
				t.Errorf("write %q, refused, changed write's outputs", tc.args)
			}
		})
	}
}
