package main

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

func omittedMetadata(t *testing.T, aliases ...string) string {
	t.Helper()
	data, err := json.Marshal(aliases)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func requireOmittedAccess(t *testing.T, err error, alias string) {
	t.Helper()
	if err == nil || errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), alias) {
		t.Fatalf("access returned %v; want an incomplete-input refusal naming %s, not ErrNotExist", err, alias)
	}
}

func omittedEntryNames(entries []fs.DirEntry) []string {
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name()
	}
	return names
}

func TestOmittedEntryMetadataRejectsMissingMalformedAndUnsafeInput(t *testing.T) {
	for _, metadata := range []string{
		"", "null", "[", `"alias"`, `{}`, `[null]`, `[1]`,
		`["../alias"]`, `["/packages/envoy/alias"]`, `["packages/envoy"]`,
		`["packages/other/alias"]`, `["packages/envoy/../alias"]`,
		`["packages/envoy//alias"]`, `["packages/envoy/./alias"]`,
		`["packages/envoy/alias/"]`, `["packages/envoy/a\\b"]`,
	} {
		t.Run(metadata, func(t *testing.T) {
			if _, err := newOmittedEntryFS(fstest.MapFS{}, metadata); err == nil {
				t.Fatalf("metadata %q was accepted", metadata)
			}
		})
	}
	view, err := newOmittedEntryFS(fstest.MapFS{
		"ordinary.txt": {Data: []byte("ordinary contents")},
	}, "[]")
	if err != nil {
		t.Fatal(err)
	}
	data, err := fs.ReadFile(view, "ordinary.txt")
	if err != nil || string(data) != "ordinary contents" || view.Err() != nil {
		t.Fatalf("empty inventory read = %q, %v; retained error = %v", data, err, view.Err())
	}
}

func TestOmittedEntryViewMergesListingsWithoutInventingFileContents(t *testing.T) {
	const dir = tables.EnvoyTree + "/view"
	const alias = dir + "/a.go"
	const nested = dir + "/nested/deeper/bridge"
	view, err := newOmittedEntryFS(fstest.MapFS{
		dir + "/z.go": {Data: []byte("package view\n\nimport \"fmt\"\n")},
	}, omittedMetadata(t, nested, dir+"/m.go", alias))
	if err != nil {
		t.Fatal(err)
	}
	entries, err := fs.ReadDir(view, dir)
	want := []string{"a.go", "m.go", "nested", "z.go"}
	if err != nil || !slices.Equal(omittedEntryNames(entries), want) {
		t.Fatalf("ReadDir = %v, %v; want %v", omittedEntryNames(entries), err, want)
	}
	entry := entries[0]
	info, err := entry.Info()
	if err != nil || entry.IsDir() || entry.Type() != fs.ModeSymlink || info.Mode().Type() != fs.ModeSymlink {
		t.Fatalf("alias entry = %v, Info = %v, %v; want a non-directory symlink", entry, info, err)
	}
	for _, name := range []string{alias, dir + "/nested", dir + "/nested/deeper", nested} {
		info, err := fs.Stat(view, name)
		if err != nil || !info.IsDir() {
			t.Fatalf("Stat(%s) = %v, %v; want a followed directory", name, info, err)
		}
	}
	matches, err := fs.Glob(view, dir+"/*.go")
	if err != nil || !slices.Equal(matches, []string{alias, dir + "/m.go", dir + "/z.go"}) {
		t.Fatalf("Glob = %v, %v", matches, err)
	}
	imports, err := fileImports(view, dir+"/z.go")
	if err != nil || len(imports) != 1 || imports[0].path != "fmt" {
		t.Fatalf("materialized imports = %v, %v; want only fmt", imports, err)
	}
	if _, err := fs.Stat(view, dir+"/missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("an unlisted path returned %v; want ErrNotExist", err)
	}
	for _, name := range []string{dir, dir + "/nested/deeper"} {
		file, err := view.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		directory, ok := file.(fs.ReadDirFile)
		if !ok {
			file.Close()
			t.Fatalf("Open(%s) returned %T, not ReadDirFile", name, file)
		}
		var got []string
		for {
			entries, readErr := directory.ReadDir(1)
			got = append(got, omittedEntryNames(entries)...)
			if errors.Is(readErr, io.EOF) {
				break
			}
			if readErr != nil {
				t.Fatal(readErr)
			}
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		expected := want
		if name != dir {
			expected = []string{"bridge"}
		}
		if !slices.Equal(got, expected) {
			t.Fatalf("Open(%s).ReadDir(1) = %v; want %v", name, got, expected)
		}
		for _, n := range []int{0, -1} {
			file, err := view.Open(name)
			if err != nil {
				t.Fatal(err)
			}
			directory := file.(fs.ReadDirFile)
			entries, readErr := directory.ReadDir(n)
			remaining, exhaustedErr := directory.ReadDir(n)
			closeErr := file.Close()
			if readErr != nil || !slices.Equal(omittedEntryNames(entries), expected) || exhaustedErr != nil || len(remaining) != 0 || closeErr != nil {
				t.Fatalf("Open(%s).ReadDir(%d) = %v, %v; remaining = %v, %v; close = %v", name, n, omittedEntryNames(entries), readErr, omittedEntryNames(remaining), exhaustedErr, closeErr)
			}
		}
	}
	if err := view.Err(); err != nil {
		t.Fatalf("directory metadata and ordinary reads poisoned the view: %v", err)
	}
}

func TestOmittedEntryViewRetainsDeniedReadsAndDescents(t *testing.T) {
	const alias = tables.EnvoyTree + "/missing/bridge"
	for _, tc := range []struct {
		name string
		read func(fs.FS) error
	}{
		{"read alias as file", func(fsys fs.FS) error { _, err := fs.ReadFile(fsys, alias); return err }},
		{"open alias", func(fsys fs.FS) error { _, err := fsys.Open(alias); return err }},
		{"read alias directory", func(fsys fs.FS) error { _, err := fs.ReadDir(fsys, alias); return err }},
		{"read below alias", func(fsys fs.FS) error { _, err := fs.ReadFile(fsys, alias+"/part.go"); return err }},
		{"open below alias", func(fsys fs.FS) error { _, err := fsys.Open(alias + "/part.go"); return err }},
		{"stat below alias", func(fsys fs.FS) error { _, err := fs.Stat(fsys, alias+"/part.go"); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view, err := newOmittedEntryFS(fstest.MapFS{}, omittedMetadata(t, alias))
			if err != nil {
				t.Fatal(err)
			}
			requireOmittedAccess(t, tc.read(view), alias)
			requireOmittedAccess(t, view.Err(), alias)
			if _, err := fs.Stat(view, alias); err != nil {
				t.Fatalf("safe Stat after a denied access returned %v", err)
			}
			requireOmittedAccess(t, view.Err(), alias)
		})
	}
}

func TestOmittedEntryViewRetainsErrorsDiscardedByGlobAndClaims(t *testing.T) {
	const alias = tables.EnvoyTree + "/glob/bridge"
	for _, consumer := range []string{"Glob", "claimsSourceFile"} {
		t.Run(consumer, func(t *testing.T) {
			view, err := newOmittedEntryFS(fstest.MapFS{}, omittedMetadata(t, alias))
			if err != nil {
				t.Fatal(err)
			}
			if consumer == "Glob" {
				matches, err := fs.Glob(view, alias+"/*.go")
				if err != nil || len(matches) != 0 {
					t.Fatalf("Glob = %v, %v; want no readable matches", matches, err)
				}
			} else if claimsSourceFile(view, []tables.ModuleClaim{{Module: "lib", Path: alias + "/*.go", Kind: tables.GlobClaim}}, "lib") {
				t.Fatal("an omitted target supplied a source file")
			}
			requireOmittedAccess(t, view.Err(), alias)
		})
	}
}

func TestOmittedEntryPackagesRetainImplicitAncestorDiscoveryError(t *testing.T) {
	const alias = tables.EnvoyTree + "/internal"
	files := moduleRepo(nil, nil)
	checkout := omittedCheckout(t, files, alias, map[string]string{"dispatch/unheld/part.go": "package unheld\n"})
	reconstructed := writeRepo(t, files)
	view, err := newOmittedEntryFS(os.DirFS(reconstructed), omittedMetadata(t, alias))
	if err != nil {
		t.Fatal(err)
	}
	for _, surface := range []struct {
		name string
		fsys fs.FS
	}{{"checkout", os.DirFS(checkout)}, {"reconstructed", view}} {
		set, err := tables.ReadModules(surface.fsys)
		if err != nil {
			t.Fatal(err)
		}
		packages, err := set.Packages()
		if err != nil {
			t.Fatal(err)
		}
		if surface.name == "checkout" {
			if len(packages) != 1 || packages[0].Dir != dispatchDir+"/unheld" || !slices.Equal(packages[0].Files, []string{"part.go"}) {
				t.Fatalf("checkout discovered %v; want the package reached through the implicit root", packages)
			}
		} else if len(packages) != 0 {
			t.Fatalf("unavailable alias supplied packages: %v", packages)
		}
	}
	requireOmittedAccess(t, view.Err(), alias)
}

func TestOmittedEntryViewRejectsMaterializedCollisionsAndOverlaps(t *testing.T) {
	const alias = tables.EnvoyTree + "/collision/bridge"
	for _, tc := range []struct {
		name     string
		base     fstest.MapFS
		aliases  []string
		wantPath string
	}{
		{"file at alias", fstest.MapFS{alias: {Data: []byte("keep me")}}, []string{alias}, alias},
		{"directory at alias", fstest.MapFS{alias: {Mode: fs.ModeDir | 0o755}}, []string{alias}, alias},
		{"file ancestor", fstest.MapFS{path.Dir(alias): {Data: []byte("keep me")}}, []string{alias}, path.Dir(alias)},
		{"duplicate alias", fstest.MapFS{}, []string{alias, alias}, alias},
		{"overlapping aliases", fstest.MapFS{}, []string{alias + "/child", alias}, alias},
		{"overlap separated by sibling", fstest.MapFS{}, []string{alias + "/child", alias + "-other", alias}, alias},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := newOmittedEntryFS(tc.base, omittedMetadata(t, tc.aliases...))
			if err == nil || !strings.Contains(err.Error(), tc.wantPath) {
				t.Fatalf("construction returned %v; want a collision naming %s", err, tc.wantPath)
			}
			for name, file := range tc.base {
				if file.Mode.IsRegular() {
					data, err := fs.ReadFile(tc.base, name)
					if err != nil || string(data) != "keep me" {
						t.Fatalf("materialized input %s changed to %q, %v", name, data, err)
					}
				}
			}
		})
	}
}

func omittedCheckout(t *testing.T, files map[string]string, alias string, target map[string]string) string {
	t.Helper()
	root := writeRepo(t, files)
	targetRoot := writeRepo(t, target)
	name := filepath.Join(root, filepath.FromSlash(alias))
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(targetRoot, name); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestOmittedEntryCheckPreservesCheckoutVerdicts(t *testing.T) {
	const rank = dispatchDir + "/rank"
	for _, tc := range []struct {
		name         string
		alias        string
		claims       []string
		files        map[string]string
		target       map[string]string
		markers      []string
		checkoutPath string
	}{
		{name: "implicit wildcard starting root", alias: tables.EnvoyTree + "/cmd/dispatch-shadow",
			target: map[string]string{"main.go": "package main\n"}, checkoutPath: tables.EnvoyTree + "/cmd/dispatch-shadow/main.go"},
		{name: "explicit file through alias", alias: tables.EnvoyTree + "/shared/filebridge",
			claims: []string{tables.EnvoyTree + "/shared/filebridge/part.go"}, checkoutPath: tables.EnvoyTree + "/shared/filebridge/part.go"},
		{name: "explicit alias directory", alias: tables.EnvoyTree + "/shared/dirbridge",
			claims: []string{tables.EnvoyTree + "/shared/dirbridge"}, checkoutPath: tables.EnvoyTree + "/shared/dirbridge/part.go"},
		{name: "explicit glob through alias", alias: tables.EnvoyTree + "/shared/globbridge",
			claims: []string{tables.EnvoyTree + "/shared/globbridge/*.go"}, checkoutPath: tables.EnvoyTree + "/shared/globbridge/part.go"},
		{name: "non-test Go entry under standing claim", alias: rank + "/node_modules/ghost.go", checkoutPath: rank + "/node_modules/ghost.go"},
		{name: "test-only Go entry", alias: rank + "/tests/only_test.go"},
		{name: "go.mod directory entry preserves boundary", alias: rank + "/boundary/go.mod",
			files: map[string]string{rank + "/boundary/bad.go": "package boundary\n\nimport _ \"net/http\"\n"}},
		{name: "ordinary nested alias stays untraversed", alias: rank + "/nestedbridge"},
		{name: "unrelated alias stays untraversed", alias: tables.EnvoyTree + "/unrelatedbridge"},
		{name: "testdata is skipped by ordinary traversal", alias: rank + "/testdata/skipped.go"},
		{name: "explicit testdata starting root is traversed", alias: rank + "/testdata/reached.go",
			claims: []string{rank + "/testdata"}, checkoutPath: rank + "/testdata/reached.go"},
		{name: "explicit root below alias inside testdata", alias: rank + "/testdata/rootbridge",
			claims: []string{rank + "/testdata/rootbridge/sub"},
			target: map[string]string{"sub/part.go": "package sub\n\nimport _ \"net/http\"\n"}, checkoutPath: rank + "/testdata/rootbridge/sub/part.go"},
		{name: "real nested module is not traversed", alias: rank + "/module/ghost.go",
			files: map[string]string{rank + "/module/go.mod": "module example.com/nested\n"}},
		{name: "marker-selected tree package reads Go alias", alias: tables.EnvoyTree + "/unclaimed/pkg/selected.go",
			markers: []string{"./unclaimed/..."}, checkoutPath: tables.EnvoyTree + "/unclaimed/pkg/selected.go"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{
				rank + "/rank.go":                          "package rank\n",
				tables.EnvoyTree + "/cmd/dispatch/main.go": "package main\n",
			}
			for name, data := range tc.files {
				files[name] = data
			}
			files = moduleRepo(map[string]*moduleSpec{
				"lib": {claims: append([]string{rank}, tc.claims...)},
				"app": {deps: []string{"dispatch-lib"}, claims: []string{tables.EnvoyTree + "/cmd/dispatch"}},
			}, files)
			target := tc.target
			if target == nil {
				target = map[string]string{"part.go": "package part\n\nimport _ \"net/http\"\n"}
			}
			checkout := omittedCheckout(t, files, tc.alias, target)
			reconstructed := writeRepo(t, files)
			if tables.IsNonTestGo(tc.alias) {
				mustWrite(t, reconstructed)
				putFiles(t, checkout, outputs(t, reconstructed))
			} else {
				mustWrite(t, checkout)
				putFiles(t, reconstructed, outputs(t, checkout))
			}
			putFiles(t, checkout, markerFiles(t, tc.markers...))
			putFiles(t, reconstructed, markerFiles(t, tc.markers...))
			check, exact := checkBoth(t, checkout)
			for _, result := range []checkResult{check, exact} {
				if tc.checkoutPath == "" {
					requirePasses(t, result)
				} else {
					requireFailure(t, result, tc.checkoutPath)
				}
			}
			repo, err := findRepository(filepath.Join(reconstructed, tables.EnvoyTree))
			if err != nil {
				t.Fatal(err)
			}
			err = checkWithOmittedEntries(repo, omittedMetadata(t, tc.alias), t.Output())
			if tc.checkoutPath == "" {
				if err != nil {
					t.Fatalf("reconstructed check refused a checkout pass: %v", err)
				}
			} else {
				requireOmittedAccess(t, err, tc.alias)
			}
		})
	}
}

func TestOmittedEntryPolicyPreservesImportableAndTestOnlySets(t *testing.T) {
	const dir = tables.EnvoyTree + "/internal/policyfixture"
	for _, tc := range []struct {
		name       string
		entry      string
		files      map[string]string
		importable bool
		testOnly   bool
	}{
		{name: "non-test Go alias is importable", entry: "source.go", importable: true},
		{name: "test Go alias is test-only", entry: "source_test.go", testOnly: true},
		{name: "go.mod alias removes package", entry: "go.mod", files: map[string]string{dir + "/source.go": "package policyfixture\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := moduleRepo(nil, tc.files)
			alias := dir + "/" + tc.entry
			checkout := omittedCheckout(t, files, alias, map[string]string{"target.go": "package target\n"})
			reconstructed := writeRepo(t, files)
			view, err := newOmittedEntryFS(os.DirFS(reconstructed), omittedMetadata(t, alias))
			if err != nil {
				t.Fatal(err)
			}
			for _, surface := range []struct {
				name string
				fsys fs.FS
			}{{"checkout", os.DirFS(checkout)}, {"reconstructed", view}} {
				set, err := tables.ReadModules(surface.fsys)
				if err != nil {
					t.Fatal(err)
				}
				pol, err := newPolicy(set, surface.fsys, fixtureMod)
				if err != nil {
					t.Fatal(err)
				}
				if pol.importable[dir] != tc.importable || pol.testOnly[dir] != tc.testOnly {
					t.Fatalf("%s classification = importable %t, test-only %t; want %t, %t", surface.name, pol.importable[dir], pol.testOnly[dir], tc.importable, tc.testOnly)
				}
			}
			if err := view.Err(); err != nil {
				t.Fatalf("entry-only policy discovery denied target content: %v", err)
			}
		})
	}
}

func TestOmittedEntryCheckRefusesEvenWhenClaimsDiscardTheError(t *testing.T) {
	const alias = tables.EnvoyTree + "/unrelated/bridge"
	files := moduleRepo(map[string]*moduleSpec{
		"lib": {claims: []string{tables.EnvoyTree + "/allowed", dispatchDir + "/rank", tables.EnvoyTree + "/unrelated/*/*.go"}},
		"app": {deps: []string{"dispatch-lib"}, claims: []string{tables.EnvoyTree + "/cmd/dispatch"}},
	}, map[string]string{
		tables.EnvoyTree + "/allowed/allowed.go":   "package allowed\n",
		tables.EnvoyTree + "/cmd/dispatch/main.go": "package main\n",
		dispatchDir + "/rank/rank.go":              "package rank\n",
	})
	checkout := omittedCheckout(t, files, alias, map[string]string{"ordinary/part.go": "package ordinary\n"})
	mustWrite(t, checkout)
	check, exact := checkBoth(t, checkout)
	requirePasses(t, check)
	requirePasses(t, exact)
	reconstructed := writeRepo(t, files)
	putFiles(t, reconstructed, outputs(t, checkout))
	repo, err := findRepository(filepath.Join(reconstructed, tables.EnvoyTree))
	if err != nil {
		t.Fatal(err)
	}
	base := repo.fsys
	view, err := newOmittedEntryFS(base, omittedMetadata(t, alias))
	if err != nil {
		t.Fatal(err)
	}
	repo.fsys = view
	if _, err := checkRepository(repo, false, t.Output()); err != nil {
		t.Fatalf("claim discovery should discard this inaccessible match, got %v", err)
	}
	requireOmittedAccess(t, view.Err(), alias)
	repo.fsys = base
	requireOmittedAccess(t, checkWithOmittedEntries(repo, omittedMetadata(t, alias), t.Output()), alias)
}
