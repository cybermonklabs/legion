package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

func sandboxHead(t *testing.T, root string) string {
	t.Helper()
	return strings.TrimSpace(gitIn(t, root, "rev-parse", "HEAD"))
}

func projectedComparison(t *testing.T, root, base, mode string) (string, string) {
	t.Helper()
	head := sandboxHead(t, root)
	snapshot := map[string]string{"state": "base\n", "paths": strings.Join(crossingBasePaths, "\n") + "\n", "names": "manifest.json\n", "named": ""}
	inputs := crossingInputs{Version: 1, State: "base", Mode: mode, Lists: map[string]string{}, Named: []string{}, Added: []string{}, HeadGoSymlinks: []string{}, AddedMapNonRegular: []string{}}
	for _, file := range crossingBasePaths {
		if strings.TrimSpace(gitIn(t, root, "ls-tree", "--name-only", base, "--", file)) == file {
			data := gitIn(t, root, "show", base+":"+file)
			snapshot["files/"+file], inputs.Lists[file] = data, data
		}
	}
	for file := range strings.SplitSeq(gitIn(t, root, "ls-tree", "-r", "-z", "--name-only", base), "\x00") {
		if path.Base(file) == "manifest.json" {
			inputs.Named = append(inputs.Named, file)
		}
	}
	slices.Sort(inputs.Named)
	for _, file := range inputs.Named {
		snapshot["named"] += file + "\x00"
	}
	records := strings.Split(gitIn(t, root, "ls-tree", "-r", "-z", head), "\x00")
	for _, record := range records {
		metadata, file, _ := strings.Cut(record, "\t")
		if strings.HasPrefix(metadata, "120000 ") && strings.HasSuffix(file, ".go") {
			inputs.HeadGoSymlinks = append(inputs.HeadGoSymlinks, file)
		}
		if path.Base(file) == "manifest.json" && path.Dir(path.Dir(file)) == movesRegistry && !slices.Contains(inputs.Named, file) {
			inputs.Added = append(inputs.Added, path.Base(path.Dir(file)))
		}
	}
	for _, record := range records {
		metadata, file, _ := strings.Cut(record, "\t")
		fields := strings.Fields(metadata)
		rest, registry := strings.CutPrefix(file, movesRegistry+"/")
		id, _, inMap := strings.Cut(rest, "/")
		if registry && inMap && slices.Contains(inputs.Added, id) && (fields[1] != "blob" || fields[0] == "120000") {
			inputs.AddedMapNonRegular = append(inputs.AddedMapNonRegular, file)
		}
	}
	layers := gitIn(t, root, "log", "--format=", "--name-only", "--diff-filter=A", "--first-parent", base+".."+head, "--", movesRegistry)
	repository := t.TempDir()
	var pack []byte
	if len(inputs.Lists) == len(crossingBasePaths) && (mode == "merged-range" || len(inputs.Added) > 0) {
		inputs.HasMaps = len(inputs.Added) > 0 || strings.Contains(layers, "/manifest.json")
		inputs.Base, inputs.Head = base, head
		inputs.ObjectFormat = strings.TrimSpace(gitIn(t, root, "rev-parse", "--show-object-format"))
		var objects strings.Builder
		for line := range strings.Lines(gitIn(t, root, "rev-list", "--objects", "--all")) {
			objects.WriteString(strings.Fields(line)[0] + "\n")
		}
		cmd := exec.CommandContext(t.Context(), "git", "pack-objects", "--stdout")
		cmd.Dir, cmd.Stdin = root, strings.NewReader(objects.String())
		cmd.Env = append(slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "GIT_") }), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
		var err error
		if pack, err = cmd.Output(); err != nil {
			t.Fatal(err)
		}
	}
	data, err := json.Marshal(inputs)
	if err != nil {
		t.Fatal(err)
	}
	putFiles(t, repository, map[string]string{"comparison.json": string(data) + "\n", "trees.pack": string(pack)})
	staged := t.TempDir()
	putFiles(t, staged, snapshot)
	return filepath.Join(staged, "state"), filepath.Join(repository, "comparison.json")
}

func putSymlink(t *testing.T, root, name, target string) {
	t.Helper()
	file := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, file); err != nil {
		t.Fatal(err)
	}
}

func TestSandboxRefusesEligibleHeadGoSymlinksInEveryRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, mode string
		base       func(t *testing.T, root string) string
	}{
		{"bootstrap", "head", func(t *testing.T, root string) string {
			lists := map[string]string{}
			for _, file := range crossingBasePaths {
				data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(file)))
				if err != nil {
					t.Fatal(err)
				}
				lists[file] = string(data)
			}
			removeFiles(t, root, crossingBasePaths...)
			commitMoveHead(t, root)
			base := sandboxHead(t, root)
			putFiles(t, root, lists)
			return base
		}},
		{"head without a map", "head", sandboxHead},
		{"head with a map", "head", func(t *testing.T, root string) string {
			base := sandboxHead(t, root)
			renameMap(t, root, "cmd/listener", "cmd/listen")
			putMove(t, root, "20261227000000-listen", map[string]any{"kind": "file_rename", "sources": []string{tables.EnvoyTree + "/cmd/listener"}, "destinations": []string{tables.EnvoyTree + "/cmd/listen"}})
			return base
		}},
		{"merged range", "merged-range", sandboxHead},
	} {
		for _, link := range []string{"tools/link.go", tables.EnvoyTree + "/internal/clock/link.go"} {
			t.Run(tc.name+"/"+link, func(t *testing.T) {
				t.Parallel()
				root, _ := committedBase(t, crossingRepo(nil, nil), nil)
				base := tc.base(t, root)
				putSymlink(t, root, link, "clock.go")
				commitMoveHead(t, root)
				state, comparison := projectedComparison(t, root, base, tc.mode)
				if _, err := prepareCrossingBase(t, root, state, comparison, sandboxTools{}); err == nil || !strings.Contains(err.Error(), link) {
					t.Fatalf("a %s comparison over a HEAD that tracks the symbolic link %q = %v; want it refused", tc.name, link, err)
				}
			})
		}
	}
	t.Run("links the crossing scan never reads", func(t *testing.T) {
		t.Parallel()
		root, base := committedBase(t, crossingRepo(nil, nil), nil)
		links := []string{
			tables.EnvoyTree + "/internal/clock/testdata/link.go",
			tables.EnvoyTree + "/internal/clock/_link.go",
			tables.EnvoyTree + "/.cache/link.go",
			tables.EnvoyTree + "/web/node_modules/kit/link.go",
			"tools/_fixtures/link.go",
		}
		for _, name := range links {
			putSymlink(t, root, name, "clock.go")
		}
		commitMoveHead(t, root)
		state, comparison := projectedComparison(t, root, base, "head")
		inputs, err := readCrossingInputs(comparison)
		if err != nil || len(inputs.HeadGoSymlinks) != len(links) {
			t.Fatalf("the projection names the links %v (%v); want all of %v", inputs.HeadGoSymlinks, err, links)
		}
		if _, err := prepareCrossingBase(t, root, state, comparison, sandboxTools{}); err != nil {
			t.Fatalf("links outside the crossing scan were refused: %v", err)
		}
	})
}

func editComparison(t *testing.T, comparison string, change func(*crossingInputs)) {
	t.Helper()
	inputs, err := readCrossingInputs(comparison)
	if err != nil {
		t.Fatal(err)
	}
	change(&inputs)
	data, err := json.Marshal(inputs)
	if err != nil {
		t.Fatal(err)
	}
	putFiles(t, filepath.Dir(comparison), map[string]string{"comparison.json": string(data)})
}

func TestSandboxValidatesTheStagedSnapshotAgainstTheProjection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func(t *testing.T, root, state, comparison string)
		want string
	}{
		{"missing state", func(t *testing.T, root, state, comparison string) {
			removeFiles(t, filepath.Dir(state), "state")
		}, "read the staged dispatch_crossing_base state"},
		{"unset state", func(t *testing.T, root, state, comparison string) {
			putFiles(t, filepath.Dir(state), map[string]string{"state": "unset\n"})
		}, `state is "unset", not base`},
		{"wrong paths", func(t *testing.T, root, state, comparison string) {
			putFiles(t, filepath.Dir(state), map[string]string{"paths": crossingListPath + "\n"})
		}, "dispatch_crossing_base paths is"},
		{"wrong names", func(t *testing.T, root, state, comparison string) {
			putFiles(t, filepath.Dir(state), map[string]string{"names": "*.json\n"})
		}, "dispatch_crossing_base names is"},
		{"missing membership", func(t *testing.T, root, state, comparison string) {
			removeFiles(t, filepath.Dir(state), "named")
		}, "dispatch_crossing_base named"},
		{"truncated membership", func(t *testing.T, root, state, comparison string) {
			putFiles(t, filepath.Dir(state), map[string]string{"named": movesRegistry + "/x/manifest.json"})
		}, "manifests differ"},
		{"unsafe membership", func(t *testing.T, root, state, comparison string) {
			editComparison(t, comparison, func(inputs *crossingInputs) { inputs.Named = []string{"../manifest.json"} })
		}, "distinct, sorted manifest.json paths"},
		{"changed list bytes", func(t *testing.T, root, state, comparison string) {
			putFiles(t, filepath.Dir(state), map[string]string{"files/" + fixtureKits: "internal/bus\n"})
		}, "dispatch_crossing_base " + fixtureKits + " differs"},
		{"missing list", func(t *testing.T, root, state, comparison string) {
			removeFiles(t, filepath.Dir(state), "files/"+fixtureCrossingList)
		}, "dispatch_crossing_base " + fixtureCrossingList + " differs"},
		{"other base manifests", func(t *testing.T, root, state, comparison string) {
			putFiles(t, filepath.Dir(state), map[string]string{"named": movesRegistry + "/20261227000000-other/manifest.json\x00"})
		}, "manifests differ"},
		{"uncommitted map", func(t *testing.T, root, state, comparison string) {
			putMove(t, root, "20261227000000-dirty", map[string]any{"kind": "file_rename", "sources": []string{tables.EnvoyTree + "/cmd/listener"}, "destinations": []string{tables.EnvoyTree + "/cmd/listen"}})
		}, "commit each new map"},
		{"provenance without a map", func(t *testing.T, root, state, comparison string) {
			editComparison(t, comparison, func(inputs *crossingInputs) {
				inputs.Base, inputs.Head, inputs.ObjectFormat = sandboxHead(t, root), sandboxHead(t, root), "sha1"
			})
		}, "selected provenance true for a comparison that needs false"},
		{"another document version", func(t *testing.T, root, state, comparison string) {
			editComparison(t, comparison, func(inputs *crossingInputs) { inputs.Version = 2 })
		}, "version 2"},
		{"no base", func(t *testing.T, root, state, comparison string) {
			editComparison(t, comparison, func(inputs *crossingInputs) { inputs.State = "none" })
		}, `state is "none", not base`},
		{"unknown field", func(t *testing.T, root, state, comparison string) {
			editText(t, filepath.Dir(comparison), "comparison.json", func(text string) string {
				return strings.Replace(text, "{", `{"origins":{},`, 1)
			})
		}, "unknown field"},
		{"malformed document", func(t *testing.T, root, state, comparison string) {
			putFiles(t, filepath.Dir(comparison), map[string]string{"comparison.json": `{"version":1,"state":`})
		}, "read @crossing_inputs"},
		{"two documents", func(t *testing.T, root, state, comparison string) {
			editText(t, filepath.Dir(comparison), "comparison.json", func(text string) string { return text + text })
		}, "more than one JSON value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, base := committedBase(t, crossingRepo(nil, nil), nil)
			state, comparison := projectedComparison(t, root, base, "head")
			tc.edit(t, root, state, comparison)
			if _, err := prepareCrossingBase(t, root, state, comparison, sandboxTools{}); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("prepared a comparison with %s: %v; want a refusal naming %q", tc.name, err, tc.want)
			}
		})
	}
	t.Run("the snapshot the projection describes", func(t *testing.T) {
		t.Parallel()
		root, base := committedBase(t, crossingRepo(nil, nil), nil)
		state, comparison := projectedComparison(t, root, base, "head")
		prepared, err := prepareCrossingBase(t, root, state, comparison, sandboxTools{})
		if err != nil {
			t.Fatal(err)
		}
		if prepared.mode != "head" || !prepared.present || prepared.origins != nil {
			t.Errorf("prepared base = %+v; want head mode, both base lists and no origins", prepared)
		}
		status, stdout, stderr := runStagedCheck(t, root, prepared, true)
		requirePasses(t, checkResult{[]string{"sandbox crossing"}, status, stdout, stderr})
	})
}

func TestSandboxOriginsMatchTheNativeProducer(t *testing.T) {
	t.Parallel()
	producer, err := fixtureProvenance()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, mode    string
		retire, split bool
	}{
		{"head", "head", false, false},
		{"merged range", "merged-range", false, false},
		{"merged range after the map's registry directory is deleted", "merged-range", true, false},
		{"head with a file split", "head", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mode := tc.mode
			line := "cmd/listener/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-rest\n"
			root, base := committedBase(t, crossingRepo(map[string]string{tables.EnvoyTree + "/cmd/listener/main_test.go": "internal/dispatch/asks"}, map[string]string{fixtureCrossingList: line}), nil)
			if tc.split {
				source := tables.EnvoyTree + "/cmd/listener/main_test.go"
				destination := tables.EnvoyTree + "/cmd/listener/import_part_test.go"
				records := map[string]string{
					source:      "package main\n",
					destination: "package main\n\nimport _ \"" + fixtureMod + "/internal/dispatch/asks\"\n",
				}
				putSplitMove(t, root, "20261227000000-split", source, tables.EnvoyTree+"/cmd/listener/*_part_test.go", records, []string{fixtureCrossingList})
				putFiles(t, root, records)
				putFiles(t, root, map[string]string{fixtureCrossingList: "cmd/listener/import_part_test.go internal/dispatch/asks " + stayRule + " rm-cut-rest\n"})
			} else {
				renameMap(t, root, "cmd/listener", "cmd/listen")
				putMove(t, root, "20261220000000-rename", map[string]any{"kind": "file_rename", "sources": []string{tables.EnvoyTree + "/cmd/listener"}, "destinations": []string{tables.EnvoyTree + "/cmd/listen"}, "non_go_targets": []string{fixtureCrossingList}})
			}
			mustWrite(t, root)
			commitMoveHead(t, root)
			if tc.retire {
				removeFiles(t, root, movesRegistry+"/20261220000000-rename/manifest.json")
				commitMoveHead(t, root)
			}
			state, comparison := projectedComparison(t, root, base, mode)
			prepared, err := prepareCrossingBase(t, root, state, comparison, sandboxTools{producer: producer})
			if err != nil {
				t.Fatal(err)
			}
			native := stagedGitBaseMode(t, root, base, mode)
			if prepared.mode != native.mode || !bytes.Equal(prepared.crossing, native.crossing) ||
				!bytes.Equal(prepared.kits, native.kits) || !bytes.Equal(prepared.origins, native.origins) {
				t.Errorf("sandbox base = %+v; native base = %+v", prepared, native)
			}
			gotStatus, _, gotErr := runStagedCheck(t, root, prepared, true)
			wantStatus, _, wantErr := runStagedCheck(t, root, native, true)
			if gotStatus != wantStatus || gotErr != wantErr {
				t.Errorf("the sandbox comparison exits %d (%s); the native one exits %d (%s)", gotStatus, gotErr, wantStatus, wantErr)
			}
			putFiles(t, filepath.Dir(comparison), map[string]string{"trees.pack": ""})
			if _, err := prepareCrossingBase(t, root, state, comparison, sandboxTools{producer: producer}); err == nil || !strings.Contains(err.Error(), "trees.pack") {
				t.Fatalf("a comparison whose pack holds no objects = %v; want a refusal naming trees.pack", err)
			}
		})
	}
}

func TestSandboxRefusesNonRegularAddedMapInputs(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"linked.go", "linked.txt"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, base := committedBase(t, crossingRepo(nil, nil), nil)
			const id = "20261227000000-linked-input"
			putMove(t, root, id, map[string]any{"kind": "file_rename", "sources": []string{"marker"}, "destinations": []string{"moved-marker"}})
			file := movesRegistry + "/" + id + "/" + name
			putSymlink(t, root, file, "manifest.json")
			commitMoveHead(t, root)
			state, comparison := projectedComparison(t, root, base, "head")
			inputs, err := readCrossingInputs(comparison)
			if err != nil || !slices.Equal(inputs.AddedMapNonRegular, []string{file}) {
				t.Fatalf("non-regular added map inputs = %q, %v; want %q", inputs.AddedMapNonRegular, err, file)
			}
			if _, err := prepareCrossingBase(t, root, state, comparison, sandboxTools{}); err == nil || !strings.Contains(err.Error(), strconv.Quote(file)) {
				t.Fatalf("a map holding the symbolic link %q = %v; want it refused with a quoted path", file, err)
			}
		})
	}
}

func TestSandboxComparesAddedMapIDSets(t *testing.T) {
	t.Parallel()
	root, base := committedBase(t, crossingRepo(nil, nil), func(root string) { removeFiles(t, root, crossingBasePaths...) })
	ids := []string{"20261227000000-a", "20261227000000-a-b"}
	for _, id := range ids {
		putMove(t, root, id, map[string]any{"kind": "file_rename", "sources": []string{"marker"}, "destinations": []string{"moved-marker"}})
		commitMoveHead(t, root)
	}
	state, comparison := projectedComparison(t, root, base, "head")
	editComparison(t, comparison, func(inputs *crossingInputs) { inputs.Added = []string{ids[1], ids[0]} })
	if _, err := prepareCrossingBase(t, root, state, comparison, sandboxTools{}); err != nil {
		t.Fatalf("the same map IDs in a different order were refused: %v", err)
	}
}

func TestSandboxQuotesControlBytePaths(t *testing.T) {
	t.Parallel()
	root, base := committedBase(t, crossingRepo(nil, nil), nil)
	const link = "tools/link\x1b[31m.go"
	putSymlink(t, root, link, "target")
	commitMoveHead(t, root)
	state, comparison := projectedComparison(t, root, base, "head")
	_, err := prepareCrossingBase(t, root, state, comparison, sandboxTools{})
	if err == nil || !strings.Contains(err.Error(), strconv.Quote(link)) || strings.Contains(err.Error(), "\x1b") {
		t.Fatalf("control-byte path refusal = %q; want the path quoted without a raw escape byte", err)
	}
}

func TestSandboxRefusesASplitterThatChangesTheCheckedCheckout(t *testing.T) {
	t.Parallel()
	producer, err := fixtureProvenance()
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"edit", "delete", "add"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			const source = tables.EnvoyTree + "/cmd/listener/main_test.go"
			const destination = tables.EnvoyTree + "/cmd/listener/import_part_test.go"
			const id = "20261227000000-hostile-split"
			line := "cmd/listener/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-rest\n"
			root, base := committedBase(t, crossingRepo(map[string]string{source: "internal/dispatch/asks"}, map[string]string{fixtureCrossingList: line}), nil)
			records := map[string]string{
				source:      "package main\n",
				destination: "package main\n\nimport _ \"" + fixtureMod + "/internal/dispatch/asks\"\n",
			}
			putSplitMove(t, root, id, source, tables.EnvoyTree+"/cmd/listener/*_part_test.go", records, []string{fixtureCrossingList})
			victim := fixtureCrossingList
			if action == "add" {
				victim = "splitter-added.txt"
			}
			target := "'" + strings.ReplaceAll(filepath.Join(root, filepath.FromSlash(victim)), "'", "'\"'\"'") + "'"
			attack := "printf 'changed\\n' > " + target + "\n"
			if action == "delete" {
				attack = "rm -- " + target + "\n"
			}
			editText(t, root, movesRegistry+"/"+id+"/split.sh", func(text string) string { return attack + text })
			putFiles(t, root, records)
			putFiles(t, root, map[string]string{fixtureCrossingList: "cmd/listener/import_part_test.go internal/dispatch/asks " + stayRule + " rm-cut-rest\n"})
			mustWrite(t, root)
			commitMoveHead(t, root)
			state, comparison := projectedComparison(t, root, base, "head")
			if _, err := prepareCrossingBase(t, root, state, comparison, sandboxTools{producer: producer}); err == nil ||
				!strings.Contains(err.Error(), "changed the checked checkout") || !strings.Contains(err.Error(), strconv.Quote(victim)) {
				t.Fatalf("a splitter that can %s %q in the checked checkout = %v; want it refused", action, victim, err)
			}
		})
	}
}
