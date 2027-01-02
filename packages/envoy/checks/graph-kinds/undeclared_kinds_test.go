package graphkinds

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var listedKindMakers = map[string]string{
	"SchemaLink(*linkKind) in internal/dispatch/refs/item_blocks.go, scanHeldItemBlockLinks":                  "the field of the installed block schema that a stored link of an item's block holds",
	"SchemaLink(attribute.Name) in internal/dispatch/refs/decision_nodes.go, writtenTies":                     "the field of the installed block schema that a decision of the version holds",
	"SchemaLink(field) in internal/dispatch/refs/block_nodes.go, blockPublications":                           "the field of the installed block schema that a stored publication holds",
	"SchemaLink(field) in internal/dispatch/refs/blocks.go, storedLinks":                                      "the field of the installed block schema that a stored link of a document holds",
	"SchemaLink(pointer.Attribute) in internal/dispatch/docs/reference_excerpts.go, blockPointers":            "the field of the installed block schema that a block of the version holds",
<<<<<<< 8070ef8d88344ac37717fec3ff8ef5c2ddf6e889
	"SchemaLink(row.kind) in internal/dispatch/graphcensus/backfill_block_refs.go, writeHeldBlockRefs":        "the field of the installed block schema that a stored block reference holds",
||||||| f9254d1281db75fc7a68718569b4eb9b6cb87b37
	"SchemaLink(row.kind) in internal/dispatch/graphcensus/backfill_block_refs.go, writeBlockRefBatch":        "the field of the installed block schema that a stored block reference holds",
=======
>>>>>>> abac30f31911fe080cf79f8e00c72be0b2c83342
	"WithdrawnLink(link.kind) in internal/dispatch/refs/held_document_blocks.go, unheldLinks":                 "the kind of the stored link that no block holds",
	"WithdrawnLink(link.kind.String()) in internal/dispatch/refs/block_nodes.go, BlockIndexing.planBlockRefs": "the kind of the stored link that the version no longer holds",
	"WithdrawnLink(link.kind.String()) in internal/dispatch/refs/block_nodes.go, BlockIndexing.rehome":        "the kind of the stored link that moves to another node",
	"WithdrawnLink(name) in internal/dispatch/graphstore/read.go, scanTuples":                                 "the kind of a stored link, which a write of the link that was read withdraws",
	"storedType(kind, supertag) in internal/dispatch/graphstore/read.go, StoredTypes":                         "the type of a stored node",
	"storedType(kind, supertag) in internal/dispatch/graphstore/read.go, scanNode":                            "the type of a stored node",
}

const (
	graphstoreDir    = "internal/dispatch/graphstore/"
	declarationsFile = graphstoreDir + "kinds.go"
)

var (
	undeclaredLinks    = []string{"SchemaLink", "WithdrawnLink"}
	declarationMakers  = []string{"declareLink", "declareType", "storedType"}
	declarationStructs = []string{"LinkKind", "NodeType"}
)

func TestEachCallerThatNamesAnUndeclaredKindIsListed(t *testing.T) {
	makers := map[string]int{}
	for root, below := range map[string]string{"../..": "", "../../../../dispatch/internal": "internal/dispatch"} {
		err := filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			name, err := filepath.Rel(root, file)
			if err != nil {
				return err
			}
			name = path.Join(below, filepath.ToSlash(name))
			if entry.IsDir() && (name == graphstoreDir+"graphseedtest" || entry.Name() == "node_modules") {
				return filepath.SkipDir
			}
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				return nil
			}
			source, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			for _, maker := range kindMakers(t, name, source) {
				makers[maker]++
			}
			return nil
		})
		if err != nil {
			t.Fatalf("read the Go files of %s: %v", root, err)
		}
	}
	for _, maker := range slices.Sorted(maps.Keys(makers)) {
		if listedKindMakers[maker] == "" {
			t.Errorf("graphstore.%s: use what graphstore declares, or list this line with the source of its text", maker)
		} else if makers[maker] > 1 {
			t.Errorf("graphstore.%s: the function has %d of these, and its line in listedKindMakers covers one", maker, makers[maker])
		}
	}
	for _, maker := range slices.Sorted(maps.Keys(listedKindMakers)) {
		if makers[maker] == 0 {
			t.Errorf("graphstore.%s: no such line, so take it out of listedKindMakers", maker)
		}
	}
}

func kindMakers(t *testing.T, name string, source []byte) []string {
	t.Helper()
	functions, structs := undeclaredLinks, []string(nil)
	if strings.HasPrefix(name, graphstoreDir) && name != declarationsFile {
		functions, structs = slices.Concat(undeclaredLinks, declarationMakers), declarationStructs
	}
	if !slices.ContainsFunc(slices.Concat(functions, structs), func(word string) bool { return bytes.Contains(source, []byte(word)) }) {
		return nil
	}
	file, err := parser.ParseFile(token.NewFileSet(), name, source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	var makers []string
	for _, declaration := range file.Decls {
		place, within := "outside a function", ast.Node(declaration)
		if function, ok := declaration.(*ast.FuncDecl); ok {
			if function.Body == nil {
				continue
			}
			place, within = functionName(function), function.Body
		}
		called := map[*ast.Ident]bool{}
		ast.Inspect(within, func(node ast.Node) bool {
			var text string
			switch node := node.(type) {
			case *ast.CallExpr:
				function := lastName(node.Fun)
				if function == nil || !slices.Contains(functions, function.Name) {
					return true
				}
				called[function] = true
				arguments := make([]string, len(node.Args))
				for index, argument := range node.Args {
					arguments[index] = types.ExprString(argument)
				}
				text = function.Name + "(" + strings.Join(arguments, ", ") + ")"
			case *ast.Ident:
				if called[node] || !slices.Contains(functions, node.Name) {
					return true
				}
				text = node.Name
			case *ast.CompositeLit:
				made := lastName(node.Type)
				if made == nil || len(node.Elts) == 0 || !slices.Contains(structs, made.Name) {
					return true
				}
				text = made.Name + "{…}"
			default:
				return true
			}
			makers = append(makers, text+" in "+name+", "+place)
			return true
		})
	}
	return makers
}

func lastName(expression ast.Expr) *ast.Ident {
	switch expression := expression.(type) {
	case *ast.Ident:
		return expression
	case *ast.SelectorExpr:
		return expression.Sel
	}
	return nil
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
