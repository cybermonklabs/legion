package main

import (
	"encoding/json"
	"fmt"
	"maps"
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
