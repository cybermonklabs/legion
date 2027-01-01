package subjectorder

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const graphstorePath = "github.com/sjawhar/envoy/internal/dispatch/graphstore"

// finderUses holds each file outside graphstore that may turn text into a kind or a type of the
// graph, with the functions it may name and why its text comes from a row, a schema or a request.
// SchemaLink and WithdrawnLink take text that no declaration names. Every other file names a
// declaration of graphstore instead.
var finderUses = map[string]map[string]string{
	"internal/dispatch/api/issues/pointer_routes.go": {
		"DeclaredLink": "the kind of the pointer that a request names",
	},
	"internal/dispatch/graphcensus/backfill_block_refs.go": {
		"SchemaLink": "the field of the installed block schema that a stored block reference holds",
	},
	"internal/dispatch/refs/block_nodes.go": {
		"SchemaLink": "the field of the installed block schema that a stored publication holds",
	},
	"internal/dispatch/refs/blocks.go": {
		"SchemaLink": "the field of the installed block schema that a block or a stored link holds",
	},
	"internal/dispatch/refs/decision_nodes.go": {
		"DeclaredType": "the type of a stored node that the query takes as a decision or a reading",
	},
	"internal/dispatch/refs/held_document_blocks.go": {
		"WithdrawnLink": "the kind of the stored link that the write withdraws",
	},
	"internal/dispatch/refs/item_blocks.go": {
		"SchemaLink": "the field of the installed block schema that a stored link of an item's block holds",
	},
}

func isFinder(name string) bool {
	return slices.Contains([]string{"DeclaredLink", "DeclaredType", "SchemaLink", "WithdrawnLink"}, name)
}

func findersNamed(t *testing.T, name string, source []byte) []string {
	t.Helper()
	if !bytes.Contains(source, []byte(strconv.Quote(graphstorePath))) {
		return nil
	}
	file, err := parser.ParseFile(token.NewFileSet(), name, source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	found := map[string]bool{}
	ast.Inspect(file, func(node ast.Node) bool {
		if named, ok := node.(*ast.Ident); ok && isFinder(named.Name) {
			found[named.Name] = true
		}
		return true
	})
	return slices.Sorted(maps.Keys(found))
}

func TestEachUseOfAGraphKindFinderIsListed(t *testing.T) {
	root := filepath.Join("..", "..")
	named := map[string][]string{}
	err := filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, err := filepath.Rel(root, file)
		if err != nil {
			return err
		}
		name = filepath.ToSlash(name)
		if entry.IsDir() && (name == "internal/dispatch/graphstore/graphseedtest" || entry.Name() == "node_modules") {
			return filepath.SkipDir
		}
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		source, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		if found := findersNamed(t, name, source); len(found) > 0 {
			named[name] = found
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read the Go files of packages/envoy: %v", err)
	}
	for _, file := range slices.Sorted(maps.Keys(named)) {
		for _, finder := range named[file] {
			if finderUses[file][finder] == "" {
				t.Errorf("%s names graphstore.%s: use the kind or the type that graphstore declares, or list here why the text is not its own", file, finder)
			}
		}
	}
	for _, file := range slices.Sorted(maps.Keys(finderUses)) {
		for _, finder := range slices.Sorted(maps.Keys(finderUses[file])) {
			if !slices.Contains(named[file], finder) {
				t.Errorf("%s does not name graphstore.%s: take its line out of finderUses", file, finder)
			}
		}
	}
}
