package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

func putMove(t *testing.T, root, id string, fields map[string]any) {
	t.Helper()
	fields["id"] = id
	fields["writes"] = []string{"**"}
	data, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	putFiles(t, root, map[string]string{movesRegistry + "/" + id + "/manifest.json": string(data)})
}

func putSplitMove(t *testing.T, root, id, source, destination string, records map[string]string, targets []string) {
	t.Helper()
	var script strings.Builder
	script.WriteString(`input=$(cat)
emit() {
  local wanted=$1 line
  while IFS= read -r line; do
    if [[ "$line" == "$wanted" ]]; then
      printf '%s\n' "$line"
      return
    fi
  done <<< "$input"
  exit 1
}
`)
	files := slices.Sorted(maps.Keys(records))
	files = append(slices.DeleteFunc(files, func(file string) bool { return file == source }), source)
	for _, file := range files {
		pkg, body, ok := strings.Cut(records[file], "\n")
		if !ok {
			t.Fatalf("split record %s has no package line", file)
		}
		script.WriteString("printf '%s\\0%s\\n' '" + file + "' '" + pkg + "'\n")
		for line := range strings.Lines(body) {
			script.WriteString("emit '" + strings.ReplaceAll(strings.TrimSuffix(line, "\n"), "'", "'\"'\"'") + "'\n")
		}
		script.WriteString("printf '\\0'\n")
	}
	putMove(t, root, id, map[string]any{
		"kind": "file_split", "sources": []string{source}, "destinations": []string{destination},
		"non_go_targets": targets, "splitter": []string{"bash", "split.sh"},
	})
	putFiles(t, root, map[string]string{movesRegistry + "/" + id + "/split.sh": script.String()})
}

func commitMoveHead(t *testing.T, root string) {
	t.Helper()
	gitIn(t, root, "add", "-A")
	gitIn(t, root, "commit", "-q", "--allow-empty", "-m", "the carried map")
}

func mapPatch(t *testing.T, root, file, before, after string) string {
	t.Helper()
	putFiles(t, root, map[string]string{".patch-before": before, ".patch-after": after})
	oldOID := strings.TrimSpace(gitIn(t, root, "hash-object", ".patch-before"))
	newOID := strings.TrimSpace(gitIn(t, root, "hash-object", ".patch-after"))
	removeFiles(t, root, ".patch-before", ".patch-after")
	header := "diff --git a/" + file + " b/" + file + "\n"
	oldPath, oldStart := "a/"+file, 1
	if before == "" {
		header += "new file mode 100644\n"
		oldOID, oldPath, oldStart = strings.Repeat("0", len(newOID)), "/dev/null", 0
		header += "index " + oldOID + ".." + newOID + "\n"
	} else {
		header += "index " + oldOID + ".." + newOID + " 100644\n"
	}
	var diff strings.Builder
	diff.WriteString(header + "--- " + oldPath + "\n+++ b/" + file + "\n")
	fmt.Fprintf(&diff, "@@ -%d,%d +1,%d @@\n", oldStart, strings.Count(before, "\n"), strings.Count(after, "\n"))
	for line := range strings.Lines(before) {
		diff.WriteString("-" + line)
	}
	for line := range strings.Lines(after) {
		diff.WriteString("+" + line)
	}
	return diff.String()
}

func addMapPatch(t *testing.T, root, id, base, file, before, after string) {
	t.Helper()
	putFiles(t, root, map[string]string{movesRegistry + "/" + id + "/change.diff": mapPatch(t, root, file, before, after)})
	editText(t, root, movesRegistry+"/"+id+"/manifest.json", func(text string) string {
		var fields map[string]any
		if err := json.Unmarshal([]byte(text), &fields); err != nil {
			t.Fatal(err)
		}
		fields["patches"] = []string{"change.diff"}
		fields["patches_base"] = base
		data, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	})
}

func TestCheckBaseOrderedProvenance(t *testing.T) {
	t.Parallel()
	const original = "cmd/listener/main_test.go"
	line := func(file, imported string) string { return file + " " + imported + " " + stayRule + " rm-cut-rest\n" }
	full := func(file string) string { return tables.EnvoyTree + "/" + file }
	imported := "import \"" + fixtureMod + "/internal/dispatch/asks\"\n"
	source := "package main\n\n" + imported + "\nfunc Kept() asks.Value { return 0 }\n\nfunc One() asks.Value { return 1 }\n\nfunc Two() asks.Value { return 2 }\n\nfunc Unrelated() int { return 3 }\n"
	for _, tc := range []struct {
		name string
		edit func(*testing.T, string, string)
		want string
	}{
		{"rename substitutes instead of duplicating", func(t *testing.T, root, base string) {
			renameMap(t, root, "cmd/listener", "cmd/listen")
			putFiles(t, root, map[string]string{full(original): "package main\n\nimport _ \"" + fixtureMod + "/internal/dispatch/asks\"\n", fixtureCrossingList: line(original, "internal/dispatch/asks") + line("cmd/listen/main_test.go", "internal/dispatch/asks")})
			putMove(t, root, "20261220000000-rename", map[string]any{"kind": "file_rename", "sources": []string{full("cmd/listener")}, "destinations": []string{full("cmd/listen")}, "non_go_targets": []string{fixtureCrossingList}})
		}, "holds no line " + original},
		{"history order composes despite reverse ids", func(t *testing.T, root, base string) {
			renameMap(t, root, "cmd/listener", "cmd/middle")
			putMove(t, root, "20261220000002-first", map[string]any{"kind": "file_rename", "sources": []string{full("cmd/listener")}, "destinations": []string{full("cmd/middle")}, "non_go_targets": []string{fixtureCrossingList}})
			commitMoveHead(t, root)
			renameMap(t, root, "cmd/middle", "cmd/final")
			putMove(t, root, "20261220000001-second", map[string]any{"kind": "file_rename", "sources": []string{full("cmd/middle")}, "destinations": []string{full("cmd/final")}, "non_go_targets": []string{fixtureCrossingList}})
			commitMoveHead(t, root)
		}, ""},
		{"unnamed map consumes an origin before a named map", func(t *testing.T, root, base string) {
			const first = "20261220000000-first"
			renameMap(t, root, "cmd/listener", "cmd/middle")
			putMove(t, root, first, map[string]any{"kind": "file_rename", "sources": []string{full("cmd/listener")}, "destinations": []string{full("cmd/middle")}})
			addMapPatch(t, root, first, base, full("cmd/middle/main_test.go"), source, "package main\n")
			added := "package main\n\nimport _ \"" + fixtureMod + "/internal/dispatch/asks\"\n"
			diff := mapPatch(t, root, full(original), "", added)
			editText(t, root, movesRegistry+"/"+first+"/change.diff", func(text string) string { return text + diff })
			putFiles(t, root, map[string]string{full("cmd/middle/main_test.go"): "package main\n", full(original): added, fixtureCrossingList: line(original, "internal/dispatch/asks")})
			commitMoveHead(t, root)
			renameMap(t, root, "cmd/listener", "cmd/final")
			putMove(t, root, "20261220000001-second", map[string]any{"kind": "file_rename", "sources": []string{full("cmd/listener")}, "destinations": []string{full("cmd/final")}, "non_go_targets": []string{fixtureCrossingList}})
			commitMoveHead(t, root)
		}, "holds no line cmd/final/main_test.go"},
		{"unnamed kit rename cannot regain authority at its old path", func(t *testing.T, root, base string) {
			renameMap(t, root, "internal/clock", "internal/middleclock")
			putMove(t, root, "20261220000000-first", map[string]any{"kind": "file_rename", "sources": []string{full("internal/clock")}, "destinations": []string{full("internal/middleclock")}, "non_go_targets": []string{fixtureCrossingList}})
			commitMoveHead(t, root)
			renameMap(t, root, "internal/middleclock", "internal/clock")
			putMove(t, root, "20261220000001-second", map[string]any{"kind": "file_rename", "sources": []string{full("internal/middleclock")}, "destinations": []string{full("internal/clock")}, "non_go_targets": []string{fixtureKits}})
			commitMoveHead(t, root)
		}, "does not name the kit internal/clock"},
		{"same directory split fanout", func(t *testing.T, root, base string) {
			content := "package main\n\n" + imported + "\n"
			records := map[string]string{
				full(original):                          content + "func Kept() asks.Value { return 0 }\n",
				full("cmd/listener/one_part_test.go"):   content + "func One() asks.Value { return 1 }\n",
				full("cmd/listener/two_part_test.go"):   content + "func Two() asks.Value { return 2 }\n",
				full("cmd/listener/other_part_test.go"): "package main\n\nfunc Unrelated() int { return 3 }\n",
			}
			putSplitMove(t, root, "20261220000000-split", full(original), full("cmd/listener/*_part_test.go"), records, []string{fixtureCrossingList})
			putFiles(t, root, records)
			putFiles(t, root, map[string]string{fixtureCrossingList: line(original, "internal/dispatch/asks") + line("cmd/listener/one_part_test.go", "internal/dispatch/asks") + line("cmd/listener/two_part_test.go", "internal/dispatch/asks")})
		}, ""},
		{"patch added unrelated import", func(t *testing.T, root, base string) {
			content := "package main\n\nimport _ \"" + fixtureMod + "/internal/dispatch/asks\"\n"
			records := map[string]string{full(original): "package main\n", full("cmd/listener/one_part_test.go"): "package main\n\n" + imported + "\nfunc One() asks.Value { return 1 }\n", full("cmd/listener/two_part_test.go"): "package main\n"}
			putSplitMove(t, root, "20261220000000-split", full(original), full("cmd/listener/*_part_test.go"), records, []string{fixtureCrossingList})
			addMapPatch(t, root, "20261220000000-split", base, full("cmd/listener/two_part_test.go"), "package main\n", content)
			putFiles(t, root, records)
			putFiles(t, root, map[string]string{full("cmd/listener/two_part_test.go"): content, fixtureCrossingList: line("cmd/listener/one_part_test.go", "internal/dispatch/asks") + line("cmd/listener/two_part_test.go", "internal/dispatch/asks")})
		}, "holds no line cmd/listener/two_part_test.go"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := crossingRepo(nil, map[string]string{fixtureCrossingList: line(original, "internal/dispatch/asks")})
			files[full(original)] = source
			files[dispatchDir+"/asks/asks.go"] = "package asks\n\ntype Value int\n"
			root, base := committedBase(t, files, nil)
			tc.edit(t, root, base)
			mustWrite(t, root)
			for _, result := range checkAgainst(t, root, base) {
				if tc.want == "" {
					requirePasses(t, result)
				} else {
					requireFailure(t, result, tc.want, "only shrinks")
				}
			}
		})
	}
}

func TestCheckBaseExtractionOrigins(t *testing.T) {
	t.Parallel()
	const source = "packages/envoy/internal/weborigin"
	const destination = "packages/envoy/internal/originwire/originwire.go"
	for _, unrelated := range []bool{false, true} {
		t.Run(map[bool]string{false: "moved declarations fan out", true: "unrelated source file cannot authorize destination"}[unrelated], func(t *testing.T) {
			files := crossingRepo(nil, nil)
			files[dispatchDir+"/asks/asks.go"] = "package asks\n\ntype Value int\n"
			files[source+"/weborigin.go"] = "package weborigin\n\nimport \"" + fixtureMod + "/internal/dispatch/asks\"\n\nfunc Moved() asks.Value { return 0 }\n\nfunc Kept() asks.Value { return 0 }\n"
			files[fixtureCrossingList] = "internal/weborigin/weborigin.go internal/dispatch/asks " + stayRule + " rm-cut-rest\n"
			if unrelated {
				files[source+"/weborigin.go"] = "package weborigin\n\nfunc Moved() int { return 0 }\n"
				files[source+"/unrelated.go"] = "package weborigin\n\nimport \"" + fixtureMod + "/internal/dispatch/asks\"\n\nfunc Kept() asks.Value { return 0 }\n"
				files[fixtureCrossingList] = "internal/weborigin/unrelated.go internal/dispatch/asks " + stayRule + " rm-cut-rest\n"
			}
			root, base := committedBase(t, files, nil)
			putMove(t, root, "20261220000000-extract", map[string]any{"kind": "go_decl_extract", "sources": []string{source}, "destinations": []string{destination}, "source_package": fixtureMod + "/internal/weborigin", "dest_package": fixtureMod + "/internal/originwire", "funcs": []string{"Moved"}, "non_go_targets": []string{fixtureCrossingList}})
			putFiles(t, root, map[string]string{source + "/weborigin.go": "package weborigin\n", destination: "package originwire\n\nimport _ \"" + fixtureMod + "/internal/dispatch/asks\"\n", fixtureCrossingList: "internal/originwire/originwire.go internal/dispatch/asks " + stayRule + " rm-cut-rest\n"})
			if unrelated {
				putFiles(t, root, map[string]string{fixtureCrossingList: "internal/originwire/originwire.go internal/dispatch/asks " + stayRule + " rm-cut-rest\ninternal/weborigin/unrelated.go internal/dispatch/asks " + stayRule + " rm-cut-rest\n"})
			} else {
				putFiles(t, root, map[string]string{source + "/weborigin.go": "package weborigin\n\nimport \"" + fixtureMod + "/internal/dispatch/asks\"\n\nfunc Kept() asks.Value { return 0 }\n", fixtureCrossingList: "internal/originwire/originwire.go internal/dispatch/asks " + stayRule + " rm-cut-rest\ninternal/weborigin/weborigin.go internal/dispatch/asks " + stayRule + " rm-cut-rest\n"})
			}
			mustWrite(t, root)
			for _, result := range checkAgainst(t, root, base) {
				if unrelated {
					requireFailure(t, result, "holds no line internal/originwire/originwire.go", "only shrinks")
				} else {
					requirePasses(t, result)
				}
			}
		})
	}
}

func TestCheckBaseMergedRangeProvenance(t *testing.T) {
	t.Parallel()
	const source = "packages/envoy/internal/weborigin"
	const importer = source + "/weborigin.go"
	const destination = "packages/envoy/internal/originwire/originwire.go"
	const id = "20261220000000-extract"
	importLine := "import \"" + fixtureMod + "/internal/dispatch/asks\"\n"
	initial := "package weborigin\n\n" + importLine + "\nfunc Kept() asks.Value { return 0 }\n\nfunc Moved() int { return 0 }\n"
	shifted := "package weborigin\n\n" + importLine + "\nfunc Kept() int { return 0 }\n\nfunc Moved() asks.Value { return 0 }\n"
	bare := "package weborigin\n\nfunc Kept() int { return 0 }\n\nfunc Moved() int { return 0 }\n"
	final := "package originwire\n\n" + importLine + "\nfunc Moved() asks.Value { return 0 }\n"
	line := func(file string) string {
		return strings.TrimPrefix(file, tables.EnvoyTree+"/") + " internal/dispatch/asks " + stayRule + " rm-cut-rest\n"
	}
	for _, tc := range []struct {
		name   string
		seed   bool
		before func(*testing.T, string)
		after  func(*testing.T, string)
		want   string
	}{
		{"same-file declaration shift uses actual preimage", true, nil, nil, ""},
		{"ordinary import addition never seeds a token", false, nil, nil, "holds no line internal/originwire/originwire.go"},
		{"import removed and restored before map", true, func(t *testing.T, root string) {
			putFiles(t, root, map[string]string{importer: bare})
			commitMoveHead(t, root)
			putFiles(t, root, map[string]string{importer: initial})
			commitMoveHead(t, root)
		}, nil, "holds no line internal/originwire/originwire.go"},
		{"list entry removed and restored before map", true, func(t *testing.T, root string) {
			putFiles(t, root, map[string]string{fixtureCrossingList: ""})
			commitMoveHead(t, root)
			putFiles(t, root, map[string]string{fixtureCrossingList: line(importer)})
			commitMoveHead(t, root)
		}, nil, "holds no line internal/originwire/originwire.go"},
		{"remover change before map keeps identity", true, func(t *testing.T, root string) {
			putFiles(t, root, map[string]string{fixtureCrossingList: strings.ReplaceAll(line(importer), "rm-cut-rest", "rm-cut-listener")})
			commitMoveHead(t, root)
		}, nil, ""},
		{"import removed and restored before head", true, nil, func(t *testing.T, root string) {
			putFiles(t, root, map[string]string{destination: "package originwire\n\nfunc Moved() int { return 0 }\n"})
			commitMoveHead(t, root)
			putFiles(t, root, map[string]string{destination: final})
			commitMoveHead(t, root)
		}, "holds no line internal/originwire/originwire.go"},
		{"file deleted and restored before head", true, nil, func(t *testing.T, root string) {
			removeFiles(t, root, destination)
			commitMoveHead(t, root)
			putFiles(t, root, map[string]string{destination: final})
			commitMoveHead(t, root)
		}, "holds no line internal/originwire/originwire.go"},
		{"list entry removed and restored before head", true, nil, func(t *testing.T, root string) {
			putFiles(t, root, map[string]string{fixtureCrossingList: ""})
			commitMoveHead(t, root)
			putFiles(t, root, map[string]string{fixtureCrossingList: line(destination)})
			commitMoveHead(t, root)
		}, "holds no line internal/originwire/originwire.go"},
		{"kit list entry removed and restored before head", true, nil, func(t *testing.T, root string) {
			putFiles(t, root, map[string]string{fixtureKits: ""})
			commitMoveHead(t, root)
			putFiles(t, root, map[string]string{fixtureKits: "internal/clock\n"})
			commitMoveHead(t, root)
		}, "does not name the kit internal/clock"},
		{"kit package deleted and restored before head", true, nil, func(t *testing.T, root string) {
			removeFiles(t, root, tables.EnvoyTree+"/internal/clock/clock.go")
			commitMoveHead(t, root)
			putFiles(t, root, map[string]string{tables.EnvoyTree + "/internal/clock/clock.go": "package clock\n"})
			commitMoveHead(t, root)
		}, "does not name the kit internal/clock"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := crossingRepo(nil, nil)
			files[dispatchDir+"/asks/asks.go"] = "package asks\n\ntype Value int\n"
			files[importer] = initial
			files[fixtureCrossingList] = line(importer)
			if !tc.seed {
				files[importer], files[fixtureCrossingList] = bare, ""
			}
			root, base := committedBase(t, files, nil)
			if tc.before != nil {
				tc.before(t, root)
			}
			putFiles(t, root, map[string]string{importer: shifted, fixtureCrossingList: line(importer)})
			commitMoveHead(t, root)
			putMove(t, root, id, map[string]any{
				"kind": "go_decl_extract", "sources": []string{source}, "destinations": []string{destination},
				"source_package": fixtureMod + "/internal/weborigin", "dest_package": fixtureMod + "/internal/originwire",
				"funcs": []string{"Moved"}, "non_go_targets": []string{fixtureCrossingList},
			})
			putFiles(t, root, map[string]string{
				importer:    "package weborigin\n\nfunc Kept() int { return 0 }\n",
				destination: final, fixtureCrossingList: line(destination),
			})
			commitMoveHead(t, root)
			if tc.after != nil {
				tc.after(t, root)
			}
			mustWrite(t, root)
			commitMoveHead(t, root)
			for _, result := range checkAgainstMode(t, root, base, "merged-range") {
				if tc.want == "" {
					requirePasses(t, result)
				} else {
					requireFailure(t, result, tc.want, "only shrinks")
				}
			}
		})
	}
}

func TestCheckBaseMergedRangeDoesNotReviveWithoutMaps(t *testing.T) {
	t.Parallel()
	const file = "packages/envoy/cmd/listener/main_test.go"
	const imported = "package main\n\nimport _ \"" + fixtureMod + "/internal/dispatch/asks\"\n"
	line := "cmd/listener/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-rest\n"
	root, base := committedBase(t, crossingRepo(map[string]string{file: "internal/dispatch/asks"}, map[string]string{fixtureCrossingList: line}), nil)
	putFiles(t, root, map[string]string{file: "package main\n"})
	commitMoveHead(t, root)
	putFiles(t, root, map[string]string{file: imported})
	mustWrite(t, root)
	commitMoveHead(t, root)
	for _, result := range checkAgainstMode(t, root, base, "merged-range") {
		requireFailure(t, result, "holds no line cmd/listener/main_test.go", "only shrinks")
	}
}

func TestCheckBaseMergedRangeOrdinaryRenameGrantsNothing(t *testing.T) {
	t.Parallel()
	line := "cmd/listener/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-rest\n"
	root, base := committedBase(t, crossingRepo(map[string]string{"packages/envoy/cmd/listener/main_test.go": "internal/dispatch/asks"}, map[string]string{fixtureCrossingList: line}), nil)
	renameMap(t, root, "cmd/listener", "cmd/middle")
	commitMoveHead(t, root)
	renameMap(t, root, "cmd/middle", "cmd/final")
	putMove(t, root, "20261220000000-rename", map[string]any{
		"kind": "file_rename", "sources": []string{"packages/envoy/cmd/middle"}, "destinations": []string{"packages/envoy/cmd/final"},
		"non_go_targets": []string{fixtureCrossingList},
	})
	mustWrite(t, root)
	commitMoveHead(t, root)
	for _, result := range checkAgainstMode(t, root, base, "merged-range") {
		requireFailure(t, result, "holds no line cmd/final/main_test.go", "only shrinks")
	}
}

func TestCheckBaseMergedRangeUnnamedMapConsumesOrigin(t *testing.T) {
	t.Parallel()
	const first = "20261220000000-first"
	const original = "packages/envoy/cmd/listener/main_test.go"
	const middle = "packages/envoy/cmd/middle/main_test.go"
	const imported = "package main\n\nimport _ \"" + fixtureMod + "/internal/dispatch/asks\"\n"
	line := "cmd/listener/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-rest\n"
	root, base := committedBase(t, crossingRepo(map[string]string{original: "internal/dispatch/asks"}, map[string]string{fixtureCrossingList: line}), nil)
	renameMap(t, root, "cmd/listener", "cmd/middle")
	putMove(t, root, first, map[string]any{"kind": "file_rename", "sources": []string{"packages/envoy/cmd/listener"}, "destinations": []string{"packages/envoy/cmd/middle"}})
	addMapPatch(t, root, first, base, middle, imported, "package main\n")
	diff := mapPatch(t, root, original, "", imported)
	editText(t, root, movesRegistry+"/"+first+"/change.diff", func(text string) string { return text + diff })
	putFiles(t, root, map[string]string{middle: "package main\n", original: imported, fixtureCrossingList: line})
	commitMoveHead(t, root)
	renameMap(t, root, "cmd/listener", "cmd/final")
	putMove(t, root, "20261220000001-second", map[string]any{
		"kind": "file_rename", "sources": []string{"packages/envoy/cmd/listener"}, "destinations": []string{"packages/envoy/cmd/final"},
		"non_go_targets": []string{fixtureCrossingList},
	})
	mustWrite(t, root)
	commitMoveHead(t, root)
	for _, result := range checkAgainstMode(t, root, base, "merged-range") {
		requireFailure(t, result, "holds no line cmd/final/main_test.go", "only shrinks")
	}
}

func TestCheckBasePatchStepsCannotReviveOrSupplyImports(t *testing.T) {
	t.Parallel()
	const id = "20261220000000-patched"
	const original = "packages/envoy/cmd/listener/main_test.go"
	const moved = "packages/envoy/cmd/listen/main_test.go"
	const unrelated = "packages/envoy/cmd/listen/other_test.go"
	const imported = "package main\n\nimport _ \"" + fixtureMod + "/internal/dispatch/asks\"\n"
	for _, mode := range []string{"head", "merged-range"} {
		for _, addition := range []bool{false, true} {
			t.Run(mode+"/"+map[bool]string{false: "remove then restore", true: "add unrelated import"}[addition], func(t *testing.T) {
				line := "cmd/listener/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-rest\n"
				root, base := committedBase(t, crossingRepo(map[string]string{original: "internal/dispatch/asks"}, map[string]string{fixtureCrossingList: line}), nil)
				renameMap(t, root, "cmd/listener", "cmd/listen")
				putMove(t, root, id, map[string]any{
					"kind": "file_rename", "sources": []string{"packages/envoy/cmd/listener"}, "destinations": []string{"packages/envoy/cmd/listen"},
					"non_go_targets": []string{fixtureCrossingList},
				})
				target, before := moved, "package main\n"
				if addition {
					target, before = unrelated, ""
				}
				putFiles(t, root, map[string]string{
					movesRegistry + "/" + id + "/remove.diff": mapPatch(t, root, moved, imported, "package main\n"),
					movesRegistry + "/" + id + "/add.diff":    mapPatch(t, root, target, before, imported),
					moved:                                     "package main\n",
					fixtureCrossingList:                       strings.TrimPrefix(target, tables.EnvoyTree+"/") + " internal/dispatch/asks " + stayRule + " rm-cut-rest\n",
				})
				putFiles(t, root, map[string]string{target: imported})
				editText(t, root, movesRegistry+"/"+id+"/manifest.json", func(text string) string {
					var fields map[string]any
					if err := json.Unmarshal([]byte(text), &fields); err != nil {
						t.Fatal(err)
					}
					fields["patches"], fields["patches_base"] = []string{"remove.diff", "add.diff"}, base
					data, err := json.Marshal(fields)
					if err != nil {
						t.Fatal(err)
					}
					return string(data)
				})
				mustWrite(t, root)
				commitMoveHead(t, root)
				for _, result := range checkAgainstMode(t, root, base, mode) {
					requireFailure(t, result, "holds no line "+strings.TrimPrefix(target, tables.EnvoyTree+"/"), "only shrinks")
				}
			})
		}
	}
}

func TestCheckBaseMergedRangeContinuityBetweenMaps(t *testing.T) {
	t.Parallel()
	for _, removed := range []bool{false, true} {
		t.Run(map[bool]string{false: "body edit keeps import", true: "removed import never returns"}[removed], func(t *testing.T) {
			const original = "packages/envoy/cmd/listener/main_test.go"
			const middle = "packages/envoy/cmd/middle/main_test.go"
			const imported = "package main\n\nimport _ \"" + fixtureMod + "/internal/dispatch/asks\"\n"
			line := "cmd/listener/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-rest\n"
			root, base := committedBase(t, crossingRepo(map[string]string{original: "internal/dispatch/asks"}, map[string]string{fixtureCrossingList: line}), nil)
			renameMap(t, root, "cmd/listener", "cmd/middle")
			putMove(t, root, "20261220000002-first", map[string]any{
				"kind": "file_rename", "sources": []string{"packages/envoy/cmd/listener"}, "destinations": []string{"packages/envoy/cmd/middle"},
				"non_go_targets": []string{fixtureCrossingList},
			})
			commitMoveHead(t, root)
			body := imported + "\nfunc BodyEdit() int { return 1 }\n"
			if removed {
				putFiles(t, root, map[string]string{middle: "package main\n"})
				commitMoveHead(t, root)
			}
			putFiles(t, root, map[string]string{middle: body})
			commitMoveHead(t, root)
			renameMap(t, root, "cmd/middle", "cmd/final")
			putMove(t, root, "20261220000001-second", map[string]any{
				"kind": "file_rename", "sources": []string{"packages/envoy/cmd/middle"}, "destinations": []string{"packages/envoy/cmd/final"},
				"non_go_targets": []string{fixtureCrossingList},
			})
			mustWrite(t, root)
			commitMoveHead(t, root)
			for _, result := range checkAgainstMode(t, root, base, "merged-range") {
				if removed {
					requireFailure(t, result, "holds no line cmd/final/main_test.go", "only shrinks")
				} else {
					requirePasses(t, result)
				}
			}
		})
	}
}

func TestKitPackageCannotBeRecreatedByPatch(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"head", "merged-range"} {
		t.Run(mode, func(t *testing.T) {
			root, base := committedBase(t, crossingRepo(nil, nil), nil)
			const source = "packages/envoy/internal/clock/clock.go"
			const destination = "packages/envoy/internal/movedclock/clock.go"
			const replacement = "packages/envoy/internal/clock/replacement.go"
			const id = "20261220000000-clock"
			removeFiles(t, root, source)
			putFiles(t, root, map[string]string{destination: "package clock\n", replacement: "package clock\n"})
			putMove(t, root, id, map[string]any{
				"kind": "file_rename", "sources": []string{source}, "destinations": []string{destination},
			})
			addMapPatch(t, root, id, base, replacement, "", "package clock\n")
			mustWrite(t, root)
			commitMoveHead(t, root)
			for _, result := range checkAgainstMode(t, root, base, mode) {
				requireFailure(t, result, "does not name the kit internal/clock", "only shrinks")
			}
		})
	}
}

func TestCompletedMapCannotRestoreKitAllowance(t *testing.T) {
	t.Parallel()
	repo := crossingRepo(nil, map[string]string{fixtureKits: "internal/clock\ninternal/ctxlock\n"})
	repo["packages/envoy/internal/ctxlock/ctxlock.go"] = "package ctxlock\n"
	for _, file := range []string{"internal/cipher/helper/plant.go", "internal/session/plant.go"} {
		repo[tables.EnvoyTree+"/"+file] = "package plant\n\nimport _ \"" + fixtureMod + "/internal/ctxlock\"\n"
	}
	repo["marker"] = "marker\n"
	root, base := committedBase(t, repo, nil)
	const id = "20261220000000-remove-kit"
	removeFiles(t, root, "marker")
	putFiles(t, root, map[string]string{"moved-marker": "marker\n", fixtureKits: "internal/clock\n"})
	putMove(t, root, id, map[string]any{
		"kind": "file_rename", "sources": []string{"marker"}, "destinations": []string{"moved-marker"},
	})
	addMapPatch(t, root, id, base, fixtureKits, "internal/clock\ninternal/ctxlock\n", "internal/clock\n")
	mustWrite(t, root)
	commitMoveHead(t, root)
	putFiles(t, root, map[string]string{fixtureKits: "internal/clock\ninternal/ctxlock\n"})
	commitMoveHead(t, root)
	for _, result := range checkAgainstMode(t, root, base, "merged-range") {
		requireFailure(t, result, "does not name the kit internal/ctxlock", "only shrinks")
	}
}

func TestMergedRangeKeepsRetiredMapTransport(t *testing.T) {
	t.Parallel()
	const id = "20261220000000-rename"
	line := "cmd/listener/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-rest\n"
	root, base := committedBase(t, crossingRepo(map[string]string{"packages/envoy/cmd/listener/main_test.go": "internal/dispatch/asks"}, map[string]string{fixtureCrossingList: line}), nil)
	renameMap(t, root, "cmd/listener", "cmd/listen")
	putMove(t, root, id, map[string]any{
		"kind": "file_rename", "sources": []string{"packages/envoy/cmd/listener"}, "destinations": []string{"packages/envoy/cmd/listen"},
		"non_go_targets": []string{fixtureCrossingList},
	})
	mustWrite(t, root)
	commitMoveHead(t, root)
	removeFiles(t, root, movesRegistry+"/"+id+"/manifest.json")
	commitMoveHead(t, root)
	for _, result := range checkAgainstMode(t, root, base, "merged-range") {
		requirePasses(t, result)
	}
}

func TestCheckBaseScopedUnderscoreContinuity(t *testing.T) {
	t.Parallel()
	const file = tables.EnvoyTree + "/_dir/a.go"
	const fixture = "tools/other/_fixtures/invalid.go"
	const imported = "package reader\n\nimport _ \"" + fixtureMod + "/internal/dispatch/asks\"\n"
	const malformed = "package invalid\nimport (\n"
	const changedMalformed = "package invalid\nimport not_a_string\n"
	const line = "_dir/a.go internal/dispatch/asks " + stayRule + " rm-cut-rest\n"
	for _, route := range []string{"ordinary", "head patches", "merged-range patches"} {
		t.Run(route, func(t *testing.T) {
			files := crossingRepo(nil, map[string]string{fixtureCrossingList: line})
			files[file], files["marker"] = imported, "marker\n"
			root, base := committedBase(t, files, func(root string) {
				putFiles(t, root, map[string]string{
					"tools/other/go.mod": "module example.com/other\n\ngo 1.27\n",
					fixture:              malformed,
				})
			})
			mode := "merged-range"
			if route == "ordinary" {
				putFiles(t, root, map[string]string{file: "package reader\n", fixture: changedMalformed})
				commitMoveHead(t, root)
				putFiles(t, root, map[string]string{file: imported, fixture: malformed})
			} else {
				if route == "head patches" {
					mode = "head"
				}
				const id = "20261226000202-scoped"
				putMove(t, root, id, map[string]any{
					"kind": "file_rename", "sources": []string{"marker"}, "destinations": []string{"moved-marker"},
					"patches": []string{"remove.diff", "restore.diff", "fixture.diff"}, "patches_base": base,
				})
				putFiles(t, root, map[string]string{
					movesRegistry + "/" + id + "/remove.diff":  mapPatch(t, root, file, imported, "package reader\n"),
					movesRegistry + "/" + id + "/restore.diff": mapPatch(t, root, file, "package reader\n", imported),
					movesRegistry + "/" + id + "/fixture.diff": mapPatch(t, root, fixture, malformed, changedMalformed),
					"moved-marker": "marker\n", fixture: changedMalformed,
				})
				removeFiles(t, root, "marker")
			}
			mustWrite(t, root)
			commitMoveHead(t, root)
			for _, result := range checkAgainstMode(t, root, base, mode) {
				requireFailure(t, result, "holds no line _dir/a.go", "only shrinks")
			}
		})
	}
}

func TestCrossingFilesMatchesImporterEligibility(t *testing.T) {
	t.Parallel()
	names := []string{
		"eligibility.go", "eligibility_test.go", "_dir/eligibility.go", "infra/eligibility_linux_arm64.go",
		"_eligibility.go", ".eligibility.go", ".hidden/eligibility.go", "testdata/eligibility.go",
		"node_modules/eligibility.go", "_dir/.hidden/eligibility.go", "_dir/testdata/eligibility.go",
		"_dir/node_modules/eligibility.go", "_dir/_eligibility.go",
	}
	files := crossingRepo(nil, nil)
	bare := make(map[string]string, len(names))
	for _, name := range names {
		file := tables.EnvoyTree + "/" + name
		files[file] = "package eligibility\n\nimport _ \"" + fixtureMod + "/internal/dispatch/asks\"\n"
		bare[file] = "package eligibility\n"
	}
	files["go.work"] = "go 1.27\n\nuse (\n\t./packages/envoy\n\t./packages/envoy/infra\n)\n"
	root, base := committedBase(t, files, nil)
	selected, err := crossingFiles(os.DirFS(root))
	if err != nil {
		t.Fatal(err)
	}
	var scanned []string
	for _, file := range selected {
		if _, exists := bare[file]; exists {
			scanned = append(scanned, file)
		}
	}
	want := []string{
		"packages/envoy/_dir/eligibility.go",
		"packages/envoy/eligibility.go",
		"packages/envoy/eligibility_test.go",
		"packages/envoy/infra/eligibility_linux_arm64.go",
	}
	if !slices.Equal(scanned, want) {
		t.Fatalf("crossingFiles selection = %v; want %v", scanned, want)
	}
	putFiles(t, root, bare)
	commitMoveHead(t, root)
	ensureProvenanceFixture(t)
	raw, err := produceCrossingOriginsMode(root, base, "merged-range", "")
	if err != nil {
		t.Fatal(err)
	}
	var document originDocument
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	if document.Tail == nil {
		t.Fatal("producer omitted ordinary-commit eligibility evidence")
	}
	var importers []string
	for _, value := range document.Tail.Imports {
		importers = append(importers, value.File)
	}
	if !slices.Equal(importers, want) || !slices.Equal(importers, scanned) {
		t.Fatalf("ImporterEligibility(%s) producer selection = %v; want crossingFiles selection %v", tables.EnvoyTree, importers, scanned)
	}
}

func TestDuplicateModuleRenameCannotAuthorizeCrossingSuccessor(t *testing.T) {
	t.Parallel()
	const importer = "packages/envoy/cmd/listener/main_test.go"
	const oldPackage = "internal/dispatch/asks"
	const nextPackage = "internal/dispatch/questions"
	const duplicateSource = "dup/internal/dispatch/asks/asks.go"
	const duplicateTarget = "dup/internal/dispatch/questions/asks.go"
	files := crossingRepo(map[string]string{importer: oldPackage}, map[string]string{
		fixtureCrossingList: "cmd/listener/main_test.go " + oldPackage + " " + stayRule + " rm-cut-rest\n",
	})
	files["go.work"] = "go 1.27\n\nuse ./packages/envoy\n"
	files["dup/go.mod"] = "module " + fixtureMod + "\n\ngo 1.27\n"
	files[duplicateSource] = "package asks\n"
	files[tables.EnvoyTree+"/"+nextPackage+"/questions.go"] = "package questions\n"
	root, base := committedBase(t, files, nil)
	removeFiles(t, root, duplicateSource)
	putFiles(t, root, map[string]string{
		duplicateTarget:     "package questions\n",
		importer:            "package main\n\nimport _ \"" + fixtureMod + "/" + nextPackage + "\"\n",
		fixtureCrossingList: "cmd/listener/main_test.go " + nextPackage + " " + stayRule + " rm-cut-rest\n",
	})
	putMove(t, root, "20261227000001-duplicate", map[string]any{
		"kind": "file_rename", "sources": []string{"dup/internal/dispatch/asks"},
		"destinations": []string{"dup/internal/dispatch/questions"}, "non_go_targets": []string{fixtureCrossingList},
	})
	mustWrite(t, root)
	for _, result := range checkAgainst(t, root, base) {
		requireFailure(t, result, "holds no line cmd/listener/main_test.go "+nextPackage, "only shrinks")
	}
}
