package graphkinds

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
	"strings"
	"testing"
)

var undeclaredKindCallers = map[string]string{
	"SchemaLink in internal/dispatch/graphcensus/backfill_block_refs.go, writeBlockRefBatch": "the field of the installed block schema that a stored block reference holds",
	"SchemaLink in internal/dispatch/refs/block_nodes.go, blockPublications":                 "the field of the installed block schema that a stored publication holds",
	"SchemaLink in internal/dispatch/refs/blocks.go, pointerPairs":                           "the field of the installed block schema that a block of the version holds",
	"SchemaLink in internal/dispatch/refs/blocks.go, storedLinks":                            "the field of the installed block schema that a stored link of a document holds",
	"SchemaLink in internal/dispatch/refs/item_blocks.go, scanHeldItemBlockLinks":            "the field of the installed block schema that a stored link of an item's block holds",
	"WithdrawnLink in internal/dispatch/graphstore/read.go, scanTuples":                      "the kind of a stored link, which a write of the link that was read withdraws",
	"WithdrawnLink in internal/dispatch/refs/block_nodes.go, BlockIndexing.planBlockRefs":    "the kind of the stored link that the version no longer holds",
	"WithdrawnLink in internal/dispatch/refs/block_nodes.go, BlockIndexing.rehome":           "the kind of the stored link that moves to another node",
	"WithdrawnLink in internal/dispatch/refs/held_document_blocks.go, unheldLinks":           "the kind of the stored link that no block holds",
}

func TestEachCallerThatNamesAnUndeclaredKindIsListed(t *testing.T) {
	root := filepath.Join("..", "..")
	callers := map[string]bool{}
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
		for _, caller := range undeclaredKindUses(t, name, source) {
			callers[caller] = true
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read the Go files of packages/envoy: %v", err)
	}
	for _, caller := range slices.Sorted(maps.Keys(callers)) {
		if undeclaredKindCallers[caller] == "" {
			t.Errorf("graphstore.%s: use the link that graphstore declares, or list this caller with the source of its text", caller)
		}
	}
	for _, caller := range slices.Sorted(maps.Keys(undeclaredKindCallers)) {
		if !callers[caller] {
			t.Errorf("graphstore.%s: no such use, so take its line out of undeclaredKindCallers", caller)
		}
	}
}

func undeclaredKindUses(t *testing.T, name string, source []byte) []string {
	t.Helper()
	if !bytes.Contains(source, []byte("SchemaLink")) && !bytes.Contains(source, []byte("WithdrawnLink")) {
		return nil
	}
	file, err := parser.ParseFile(token.NewFileSet(), name, source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	var uses []string
	for _, declaration := range file.Decls {
		place, within := "outside a function", ast.Node(declaration)
		if function, ok := declaration.(*ast.FuncDecl); ok {
			if function.Body == nil {
				continue
			}
			place, within = functionName(function), function.Body
		}
		ast.Inspect(within, func(node ast.Node) bool {
			if used, ok := node.(*ast.Ident); ok && (used.Name == "SchemaLink" || used.Name == "WithdrawnLink") {
				uses = append(uses, used.Name+" in "+name+", "+place)
			}
			return true
		})
	}
	return uses
}

func functionName(function *ast.FuncDecl) string {
	if function.Recv == nil {
		return function.Name.Name
	}
	receiver := function.Recv.List[0].Type
	if pointer, ok := receiver.(*ast.StarExpr); ok {
		receiver = pointer.X
	}
	if named, ok := receiver.(*ast.Ident); ok {
		return named.Name + "." + function.Name.Name
	}
	return function.Name.Name
}
