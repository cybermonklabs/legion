package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckBaseRejectsMissingOrStaleOrigins(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func(*testing.T, string, string)
		want string
	}{
		{"missing origins", func(t *testing.T, root, state string) {
			removeFiles(t, filepath.Dir(state), "origins.json")
		}, "origins.json"},
		{"changed registry input", func(t *testing.T, root, state string) {
			putFiles(t, root, map[string]string{movesRegistry + "/20261220000000-rename/extra.txt": "changed\n"})
		}, "registry inputs differ"},
		{"different base list", func(t *testing.T, root, state string) {
			putFiles(t, filepath.Dir(state), map[string]string{"files/" + fixtureCrossingList: ""})
		}, "base list"},
		{"unsupported version", func(t *testing.T, root, state string) {
			editText(t, filepath.Dir(state), "origins.json", func(text string) string {
				return strings.Replace(text, `"version":2`, `"version":3`, 1)
			})
		}, "version"},
		{"wrong registry mode", func(t *testing.T, root, state string) {
			editText(t, filepath.Dir(state), "origins.json", func(text string) string {
				return strings.Replace(text, `"mode":"head"`, `"mode":"merged-range"`, 1)
			})
		}, "mode"},
		{"origins without added maps", func(t *testing.T, root, state string) {
			removeFiles(t, root, movesRegistry+"/20261220000000-rename/manifest.json")
		}, "unexpected origin document"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			line := "cmd/listener/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-rest\n"
			root, base := committedBase(t, crossingRepo(map[string]string{"packages/envoy/cmd/listener/main_test.go": "internal/dispatch/asks"}, map[string]string{fixtureCrossingList: line}), nil)
			renameMap(t, root, "cmd/listener", "cmd/listen")
			putMove(t, root, "20261220000000-rename", map[string]any{"kind": "file_rename", "sources": []string{"packages/envoy/cmd/listener"}, "destinations": []string{"packages/envoy/cmd/listen"}, "non_go_targets": []string{fixtureCrossingList}})
			mustWrite(t, root)
			state := stagedGitBase(t, root, base)
			tc.edit(t, root, state)
			args := []string{"check", "--crossing", "--exact", "--base-state", state}
			status, stdout, stderr := runCommandOutput(t, root, args...)
			requireFailure(t, checkResult{args, status, stdout, stderr}, "read carried-map provenance", tc.want)
		})
	}
	t.Run("no origins without added maps", func(t *testing.T) {
		root, base := committedBase(t, crossingRepo(nil, nil), nil)
		state := stagedGitBase(t, root, base)
		args := []string{"check", "--crossing", "--exact", "--base-state", state}
		status, stdout, stderr := runCommandOutput(t, root, args...)
		requirePasses(t, checkResult{args, status, stdout, stderr})
	})
}

func TestCarriedOriginsNeverSeedFromPatchAdditions(t *testing.T) {
	t.Parallel()
	original := originImport{"a.go", "p"}
	part := originImport{"part.go", "p"}
	unrelated := originImport{"other.go", "p"}
	final := originImport{"final.go", "p"}
	held := map[crossingIdentity]bool{{original, stayRule}: true}
	held = carryCrossings(held, mapOrigins{Imports: []originChange{{From: original, To: []originImport{part}}}}, true)
	held = carryCrossings(held, mapOrigins{Imports: []originChange{{From: unrelated, To: []originImport{final}}}}, true)
	if held[crossingIdentity{final, stayRule}] || !held[crossingIdentity{part, stayRule}] {
		t.Fatalf("carried origins = %v; a later map must not seed a patch-added import", held)
	}
	held = carryCrossings(held, mapOrigins{Dropped: []originImport{part}}, true)
	held = carryCrossings(held, mapOrigins{Imports: []originChange{{From: part, To: []originImport{final}}}}, true)
	if len(held) != 0 {
		t.Fatalf("removed origin was restored by a later map: %v", held)
	}
}

func TestKitRenameSubstitutesAndComposes(t *testing.T) {
	t.Parallel()
	held := carryKits(map[string]bool{"internal/one": true}, mapOrigins{Packages: []packageOrigin{{"internal/one", "internal/two"}}}, true)
	held = carryKits(held, mapOrigins{Packages: []packageOrigin{{"internal/two", "internal/three"}}}, true)
	if len(held) != 1 || !held["internal/three"] {
		t.Fatalf("kit identities = %v; want only internal/three", held)
	}
}

func TestUnnamedCrossingOriginsOnlyInvalidate(t *testing.T) {
	t.Parallel()
	original := originImport{"a.go", "p"}
	successor := originImport{"b.go", "p"}
	for _, tc := range []struct {
		name   string
		origin mapOrigins
		kept   bool
	}{
		{"unchanged", mapOrigins{}, true},
		{"identity substitution", mapOrigins{Imports: []originChange{{From: original, To: []originImport{original}}}}, true},
		{"fanout keeps original", mapOrigins{Imports: []originChange{{From: original, To: []originImport{original, successor}}}}, true},
		{"substitution", mapOrigins{Imports: []originChange{{From: original, To: []originImport{successor}}}}, false},
		{"kind removal", mapOrigins{Imports: []originChange{{From: original}}}, false},
		{"patch removal", mapOrigins{Dropped: []originImport{original}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			held := carryCrossings(map[crossingIdentity]bool{{original, stayRule}: true}, tc.origin, false)
			if held[crossingIdentity{original, stayRule}] != tc.kept || held[crossingIdentity{successor, stayRule}] {
				t.Fatalf("unnamed map carried %v; want original kept = %t and no successor", held, tc.kept)
			}
		})
	}
}

func TestUnnamedKitOriginsOnlyInvalidate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		origin mapOrigins
		kept   bool
	}{
		{"unchanged", mapOrigins{}, true},
		{"identity substitution", mapOrigins{Packages: []packageOrigin{{"internal/one", "internal/one"}}}, true},
		{"substitution", mapOrigins{Packages: []packageOrigin{{"internal/one", "internal/two"}}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			held := carryKits(map[string]bool{"internal/one": true}, tc.origin, false)
			if held["internal/one"] != tc.kept || held["internal/two"] {
				t.Fatalf("unnamed map carried %v; want original kept = %t and no successor", held, tc.kept)
			}
		})
	}
}

func TestContinuityListEditsOnlyRemoveIdentities(t *testing.T) {
	t.Parallel()
	from := originImport{"packages/envoy/a.go", "packages/envoy/internal/p"}
	to := originImport{"packages/envoy/b.go", "packages/envoy/internal/p"}
	held := map[crossingIdentity]bool{{from, stayRule}: true}
	kits := map[string]bool{"packages/envoy/internal/one": true}
	line := "a.go internal/p " + stayRule
	facts := &originContinuity{Lists: []originListEdit{
		{Path: crossingBasePaths[0], Removed: []string{line + " rm-cut-listener"}, Added: []string{line + " rm-cut-rest", "b.go internal/p " + stayRule + " rm-cut-rest"}},
		{Path: crossingBasePaths[1], Removed: []string{"internal/one"}, Added: []string{"internal/two"}},
	}}
	if err := applyContinuity(held, kits, facts); err != nil {
		t.Fatal(err)
	}
	if !held[crossingIdentity{from, stayRule}] || held[crossingIdentity{to, stayRule}] || len(kits) != 0 {
		t.Fatalf("label edit or added identity changed authority: crossings %v, kits %v", held, kits)
	}
	for _, edit := range []originListEdit{
		{Path: crossingBasePaths[0], Removed: []string{line + " rm-cut-rest"}},
		{Path: crossingBasePaths[0], Added: []string{line + " rm-cut-rest"}},
	} {
		if err := applyContinuity(held, kits, &originContinuity{Lists: []originListEdit{edit}}); err != nil {
			t.Fatal(err)
		}
	}
	if len(held) != 0 {
		t.Fatalf("a later ordinary commit revived a list identity: %v", held)
	}
}

func TestPatchRemovalRetiresKits(t *testing.T) {
	t.Parallel()
	held := carryKits(map[string]bool{"internal/one": true}, mapOrigins{DroppedPackages: []string{"internal/one"}}, true)
	held = carryKits(held, mapOrigins{Packages: []packageOrigin{{"internal/one", "internal/two"}}}, true)
	if len(held) != 0 {
		t.Fatalf("a later map revived a patch-removed kit: %v", held)
	}
}

func TestStagedOriginsRefuseAnotherRegistryMode(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"head", "merged-range"} {
		t.Run(mode, func(t *testing.T) {
			line := "cmd/listener/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-rest\n"
			root, base := committedBase(t, crossingRepo(map[string]string{"packages/envoy/cmd/listener/main_test.go": "internal/dispatch/asks"}, map[string]string{fixtureCrossingList: line}), nil)
			renameMap(t, root, "cmd/listener", "cmd/listen")
			putMove(t, root, "20261220000000-rename", map[string]any{
				"kind": "file_rename", "sources": []string{"packages/envoy/cmd/listener"}, "destinations": []string{"packages/envoy/cmd/listen"},
				"non_go_targets": []string{fixtureCrossingList},
			})
			mustWrite(t, root)
			commitMoveHead(t, root)
			state := stagedGitBaseMode(t, root, base, mode)
			other := "merged-range"
			if mode == other {
				other = "head"
			}
			putFiles(t, filepath.Dir(state), map[string]string{"registry-mode": other + "\n"})
			args := []string{"check", "--crossing", "--exact", "--base-state", state}
			status, stdout, stderr := runCommandOutput(t, root, args...)
			requireFailure(t, checkResult{args, status, stdout, stderr}, "origin document mode")
		})
	}
}

func TestMergedRangeRejectsMissingContinuityEvidence(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"gap", "tail", "imports", "packages", "lists", "list sides", "registry mode"} {
		t.Run(field, func(t *testing.T) {
			const importer = "packages/envoy/cmd/listener/main_test.go"
			line := "cmd/listener/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener\n"
			root, base := committedBase(t, crossingRepo(map[string]string{importer: "internal/dispatch/asks"}, map[string]string{fixtureCrossingList: line}), nil)
			putFiles(t, root, map[string]string{fixtureCrossingList: strings.ReplaceAll(line, "rm-cut-listener", "rm-cut-rest")})
			commitMoveHead(t, root)
			renameMap(t, root, "cmd/listener", "cmd/listen")
			putMove(t, root, "20261220000000-rename", map[string]any{
				"kind": "file_rename", "sources": []string{"packages/envoy/cmd/listener"}, "destinations": []string{"packages/envoy/cmd/listen"},
				"non_go_targets": []string{fixtureCrossingList},
			})
			mustWrite(t, root)
			commitMoveHead(t, root)
			state := stagedGitBaseMode(t, root, base, "merged-range")
			if field == "registry mode" {
				removeFiles(t, filepath.Dir(state), "registry-mode")
			} else {
				editText(t, filepath.Dir(state), "origins.json", func(text string) string {
					var document map[string]any
					if err := json.Unmarshal([]byte(text), &document); err != nil {
						t.Fatal(err)
					}
					origin := document["maps"].([]any)[0].(map[string]any)
					switch field {
					case "gap":
						delete(origin, field)
					case "tail":
						delete(document, field)
					case "list sides":
						edit := origin["gap"].(map[string]any)["lists"].([]any)[0].(map[string]any)
						delete(edit, "removed")
					default:
						delete(origin["gap"].(map[string]any), field)
					}
					data, err := json.Marshal(document)
					if err != nil {
						t.Fatal(err)
					}
					return string(data)
				})
			}
			args := []string{"check", "--crossing", "--exact", "--base-state", state}
			status, stdout, stderr := runCommandOutput(t, root, args...)
			want := "continuity evidence"
			if field == "list sides" {
				want = "list edit"
			} else if field == "registry mode" {
				want = "registry mode"
			}
			requireFailure(t, checkResult{args, status, stdout, stderr}, want)
		})
	}
}
