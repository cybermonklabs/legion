package main

import (
	"os"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

func TestCheckBaseRejectsAnExistingMapAsRewriteAuthority(t *testing.T) {
	t.Parallel()
	const manifest = "tools/moves/registry/20261220000000-listen/manifest.json"
	line := "cmd/listener/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener\n"
	files := crossingRepo(map[string]string{tables.EnvoyTree + "/cmd/listener/main_test.go": "internal/dispatch/asks"}, map[string]string{fixtureCrossingList: line})
	files[manifest] = `{"id":"20261220000000-listen","kind":"file_rename","sources":["packages/envoy/cmd/listener"],"destinations":["packages/envoy/cmd/unused"],"non_go_targets":["` + fixtureCrossingList + `"]}`
	root, commit := committedBase(t, files, nil)
	renameMap(t, root, "cmd/listener", "cmd/listen")
	putFiles(t, root, map[string]string{manifest: `{"id":"20261220000000-listen","kind":"file_rename","sources":["packages/envoy/cmd/listener"],"destinations":["packages/envoy/cmd/listen"],"non_go_targets":["` + fixtureCrossingList + `"]}`})
	mustWrite(t, root)
	for _, result := range checkAgainst(t, root, commit) {
		requireFailure(t, result, "holds no line cmd/listen/main_test.go", "only shrinks")
	}
}

func TestCheckBaseValidatesCarriedMapInputs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, manifest, want string }{
		{"wrong id", `{"id":"wrong","kind":"file_rename","sources":["a"],"destinations":["b"],"writes":["**"]}`, "mismatched map id"},
		{"unequal pairs", `{"id":"20261220000000-map","kind":"file_rename","sources":["a","b"],"destinations":["c"],"writes":["**"]}`, "pairs sources with destinations"},
		{"unsafe path", `{"id":"20261220000000-map","kind":"file_rename","sources":["../a"],"destinations":["b"],"writes":["**"]}`, "not a clean repository-relative path"},
		{"unknown kind", `{"id":"20261220000000-map","kind":"anything","sources":["a"],"destinations":["b"],"writes":["**"]}`, "kind \"anything\" is none of"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, commit := committedBase(t, crossingRepo(nil, nil), nil)
			putFiles(t, root, map[string]string{"tools/moves/registry/20261220000000-map/manifest.json": tc.manifest})
			ensureProvenanceFixture(t)
			for _, args := range [][]string{{"check", "--crossing", "--base", commit}, {"check", "--crossing", "--exact", "--base", commit}} {
				status, stdout, stderr := runCommandOutput(t, root, args...)
				requireFailure(t, checkResult{args, status, stdout, stderr}, "20261220000000-map/manifest.json", tc.want)
			}
		})
	}
}

func TestCarriedRewritePreservesTheCrossingRule(t *testing.T) {
	t.Parallel()
	from := originImport{"packages/envoy/cmd/dispatch/one.go", "packages/envoy/internal/bus"}
	to := originImport{"packages/envoy/cmd/dispatch/two.go", "packages/envoy/internal/bus"}
	origin := mapOrigins{Imports: []originChange{{From: from, To: []originImport{to}}}}
	got := carryCrossings(map[crossingIdentity]bool{{from, reachesRule}: true}, origin, true)
	if !got[crossingIdentity{to, reachesRule}] || got[crossingIdentity{to, cipherRule}] {
		t.Fatalf("carried identities = %v; want the renamed import under its original rule", got)
	}
	if got[crossingIdentity{from, reachesRule}] {
		t.Fatal("a rename retained its old identity")
	}
}

func TestAddedMapsDecodesOnlyListAuthority(t *testing.T) {
	t.Parallel()
	files := crossingRepo(nil, nil)
	files[movesRegistry+"/20261227000002-metadata/manifest.json"] = `{"id":"20261227000002-metadata","non_go_targets":["` + crossingListPath + `"],"kind":{},"sources":{},"destinations":{}}`
	root := writeRepo(t, files)
	c := &checker{fsys: os.DirFS(root)}
	added, err := c.addedMaps(&crossingBase{})
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 1 || !slices.Equal(added["20261227000002-metadata"].NonGoTargets, []string{crossingListPath}) {
		t.Fatalf("map metadata = %+v; want only its id and exact list authority", added)
	}
	for _, tc := range []struct {
		name, manifest string
	}{
		{"malformed JSON", `{"id":`},
		{"wrong id", `{"id":"wrong"}`},
		{"unsafe list authority", `{"id":"20261227000002-metadata","non_go_targets":["../crossing.txt"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			putFiles(t, root, map[string]string{movesRegistry + "/20261227000002-metadata/manifest.json": tc.manifest})
			if _, err := c.addedMaps(&crossingBase{}); err == nil {
				t.Fatal("invalid map list metadata was accepted")
			}
		})
	}
}
