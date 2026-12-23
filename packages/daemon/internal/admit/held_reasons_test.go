package admit

import (
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testtypes"
)

const (
	recordPackage = "github.com/sjawhar/legion/daemon/internal/record"
	recordDir     = "../record"
)

func declaredHeldReasons(t *testing.T) map[string]record.HeldReason {
	t.Helper()
	declared, err := heldReasonsIn(recordSource(t))
	if err != nil {
		t.Fatal(err)
	}
	return declared
}

func recordSource(t *testing.T) map[string][]byte {
	t.Helper()
	entries, err := os.ReadDir(recordDir)
	if err != nil {
		t.Fatalf("read the record package's own source: %v", err)
	}
	source := make(map[string][]byte)
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		path := filepath.Join(recordDir, name)
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		source[path] = body
	}
	return source
}

func heldReasonsIn(source map[string][]byte) (map[string]record.HeldReason, error) {
	compiled, err := testtypes.CompiledDependencies(recordPackage)
	if err != nil {
		return nil, err
	}
	files := token.NewFileSet()
	var parsed []*ast.File
	for _, path := range slices.Sorted(maps.Keys(source)) {
		file, err := parser.ParseFile(files, path, source[path], 0)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
		parsed = append(parsed, file)
	}
	defs := map[*ast.Ident]types.Object{}
	config := types.Config{Importer: importer.ForCompiler(files, "gc", compiled)}
	pkg, err := config.Check(recordPackage, files, parsed, &types.Info{Defs: defs})
	if err != nil {
		return nil, fmt.Errorf("type-check the record package: %w", err)
	}
	heldReason, isType := pkg.Scope().Lookup("HeldReason").(*types.TypeName)
	if !isType {
		return nil, errors.New("the record package declares no type HeldReason")
	}
	var blocks []*ast.GenDecl
	for _, file := range parsed {
		ast.Inspect(file, func(node ast.Node) bool {
			if block, isBlock := node.(*ast.GenDecl); isBlock && block.Tok == token.CONST {
				blocks = append(blocks, block)
			}
			return true
		})
	}
	declared := make(map[string]record.HeldReason)
	names := make(map[record.HeldReason]string)
	for _, block := range blocks {
		var words []*types.Const
		ofWords := false
		for _, spec := range block.Specs {
			for _, ident := range spec.(*ast.ValueSpec).Names {
				declaredConst, isConst := defs[ident].(*types.Const)
				if !isConst {
					continue
				}
				if types.Identical(declaredConst.Type(), heldReason.Type()) {
					ofWords = true
					words = append(words, declaredConst)
				} else if basic, isBasic := declaredConst.Type().(*types.Basic); isBasic && basic.Kind() == types.UntypedString {
					words = append(words, declaredConst)
				}
			}
		}
		if !ofWords {
			continue
		}
		for _, word := range words {
			text := record.HeldReason(constant.StringVal(word.Val()))
			if other, twice := names[text]; twice {
				return nil, fmt.Errorf("record.%s and record.%s are both %q: the block is one constant per word, and a name standing alone takes the value of the line above it, so one of the two is a word nobody gave a value of its own",
					other, word.Name(), text)
			}
			if _, twice := declared[word.Name()]; twice {
				return nil, fmt.Errorf("the record package declares two words named %s: this reads the words by name and would keep one of the two", word.Name())
			}
			names[text] = word.Name()
			declared[word.Name()] = text
		}
	}
	if len(declared) == 0 {
		return nil, errors.New("the record package's source declares no record.HeldReason word: this test reads the words from there and has read nothing")
	}
	return declared, nil
}

func withWordInHeldBlock(t *testing.T, spec string) map[string][]byte {
	t.Helper()
	source := recordSource(t)
	path := filepath.Join(recordDir, "held.go")
	held, found := source[path]
	if !found {
		t.Fatalf("the record package has no %s, whose block of words this writes into", path)
	}
	files := token.NewFileSet()
	parsed, err := parser.ParseFile(files, path, held, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	for _, decl := range parsed.Decls {
		block, isBlock := decl.(*ast.GenDecl)
		if !isBlock || block.Tok != token.CONST || !block.Rparen.IsValid() {
			continue
		}
		if !slices.ContainsFunc(block.Specs, func(spec ast.Spec) bool {
			named, isNamed := spec.(*ast.ValueSpec).Type.(*ast.Ident)
			return isNamed && named.Name == "HeldReason"
		}) {
			continue
		}
		end := files.Position(block.Rparen).Offset
		source[path] = slices.Concat(held[:end], []byte("\t"+spec+"\n"), held[end:])
		return source
	}
	t.Fatalf("%s has no parenthesized const block naming HeldReason to write a word into", path)
	return nil
}

func everyHeldReasonAnswered(declared map[string]record.HeldReason) error {
	names := make(map[record.HeldReason]string, len(declared))
	for name, word := range declared {
		names[word] = name
		if _, answered := silencedTree[word]; !answered {
			return fmt.Errorf("record.%s (%q) has no row in silencedTree: every word of the vocabulary must say whether an issue left behind for it is waiting by design, and a word the table does not name silences nothing",
				name, word)
		}
	}
	for word := range silencedTree {
		if _, known := names[word]; !known {
			return fmt.Errorf("silencedTree answers for %q, which the record package declares no record.HeldReason for: the table has outlived the word it answers for",
				word)
		}
	}
	return nil
}

// Every word the daemon has for why it runs nothing of an issue has an answer in the measure's
// table, and the table answers for no word the vocabulary does not hold. The first half is the
// totality this rule rests on: the measure reads the one word the line's walk gives an issue it
// left behind (record.Waiting, record.HeldReasonOf), and a word with no row here is one it would
// treat as nothing holding the issue — silently, since a lookup that misses answers false — so a
// word added to the vocabulary is a word this measure must decide about. The second half catches
// the other drift: a row left behind by a renamed or deleted word, which says the table covers a
// word nothing writes any more.
//
// The cases after it hold the totality to a word added inside record/held.go's block in each way
// Go lets it be written there without spelling the type on its line: with no type at all, which
// is an untyped string; typed by a conversion; and as a name standing alone, which repeats the
// line above it. Each is written into a copy of the file in memory and read through the same
// reader and the same check as the package itself, and each must fail naming the word. A reader
// of the spelling passes the first two over, and reads the third as the word above it.
func TestTheMeasureAnswersEveryHeldReason(t *testing.T) {
	t.Parallel()
	if err := everyHeldReasonAnswered(declaredHeldReasons(t)); err != nil {
		t.Fatal(err)
	}
	const added = "HeldAddedInTheBlock"
	for _, spelling := range []struct{ how, spec string }{
		{"with no type of its own", added + ` = "added_in_the_block"`},
		{"typed by a conversion", added + ` = HeldReason("added_in_the_block")`},
		{"standing alone after the last word", added},
	} {
		t.Run("a word added "+spelling.how, func(t *testing.T) {
			declared, err := heldReasonsIn(withWordInHeldBlock(t, spelling.spec))
			if err == nil {
				err = everyHeldReasonAnswered(declared)
			}
			if err == nil || !strings.Contains(err.Error(), added) {
				t.Fatalf("record/held.go with `%s` inside its block of words reads as %v, want a failure naming %s",
					spelling.spec, err, added)
			}
		})
	}
}

// The exported list of the words is exactly the words the source declares. The list is what a
// reader covering every word walks (record.HeldReasons), so a word added to the vocabulary and
// left out of it would be a word such a reader never sees.
func TestTheHeldReasonListIsWhatTheSourceDeclares(t *testing.T) {
	t.Parallel()
	declared := declaredHeldReasons(t)
	listed := make(map[record.HeldReason]struct{}, len(record.HeldReasons))
	for _, word := range record.HeldReasons {
		if _, twice := listed[word]; twice {
			t.Fatalf("record.HeldReasons names %q twice", word)
		}
		listed[word] = struct{}{}
	}
	for name, word := range declared {
		if _, named := listed[word]; !named {
			t.Fatalf("record.HeldReasons leaves out record.%s (%q), which the source declares", name, word)
		}
	}
	if len(listed) != len(declared) {
		t.Fatalf("record.HeldReasons names %d words and the source declares %d: the list names a word of its own",
			len(listed), len(declared))
	}
}
