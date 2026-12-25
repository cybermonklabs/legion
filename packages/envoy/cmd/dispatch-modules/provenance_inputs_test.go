package main

import (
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
				return strings.Replace(text, `"version":1`, `"version":2`, 1)
			})
		}, "version"},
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
