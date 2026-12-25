package main

import (
	"strings"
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
	from := baselineLine{"cmd/dispatch/one.go", "internal/bus", reachesRule, "rm-cut-rest"}
	to := baselineLine{"cmd/dispatch/two.go", "internal/bus", cipherRule, "rm-cut-rest"}
	mm := moveMap{Kind: "file_rename", Sources: []string{tables.EnvoyTree + "/cmd/dispatch/one.go"}, Destinations: []string{tables.EnvoyTree + "/cmd/dispatch/two.go"}}
	if rewrites([]moveMap{mm}, from, to) {
		t.Fatal("a carried map changed the crossing rule")
	}
	to.Rule = from.Rule
	if !rewrites([]moveMap{mm}, from, to) {
		t.Fatal("an exact file rename with unchanged rule/remover was refused")
	}
	to.Key = strings.Replace(from.Key, "rest", "listener", 1)
	if rewrites([]moveMap{mm}, from, to) {
		t.Fatal("a carried map changed the remover")
	}
}
