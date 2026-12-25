package main

import (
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
		{"wrong id", `{"id":"wrong","kind":"file_rename","sources":["a"],"destinations":["b"]}`, "mismatched map id"},
		{"unequal pairs", `{"id":"20261220000000-map","kind":"file_rename","sources":["a","b"],"destinations":["c"]}`, "unequal source/destination counts"},
		{"unsafe path", `{"id":"20261220000000-map","kind":"file_rename","sources":["../a"],"destinations":["b"]}`, "invalid repository path"},
		{"unknown kind", `{"id":"20261220000000-map","kind":"anything","sources":["a"],"destinations":["b"]}`, "unsupported carried map kind"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, commit := committedBase(t, crossingRepo(nil, nil), nil)
			putFiles(t, root, map[string]string{"tools/moves/registry/20261220000000-map/manifest.json": tc.manifest})
			for _, result := range checkAgainst(t, root, commit) {
				requireFailure(t, result, "20261220000000-map/manifest.json", tc.want)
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
