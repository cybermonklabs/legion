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

// recordPackage is the import path of the package whose words these tests read, and recordDir
// is where its source stands beside this package's.
const (
	recordPackage = "github.com/sjawhar/legion/daemon/internal/record"
	recordDir     = "../record"
)

// declaredHeldReasons is every word of record.HeldReason the record package's own source
// declares — the const block of record/held.go, and any other block of the package that declares
// one — by the name it is declared under. It reads the source rather than a list a person keeps
// beside the table, because a test over such a list would pass while this measure ignored a word
// nobody added to it, which is the fault dispatch://INFRA-2560 was filed for rather than a new
// place to hide it: a word the daemon's own walk writes and this table has never heard of
// silences nothing, so the tree it holds is named as a stall whatever the daemon is doing about
// it. It reads the whole package and not one file, so a word declared beside another rule is
// found too. How a word is read is heldReasonsIn's.
func declaredHeldReasons(t *testing.T) map[string]record.HeldReason {
	t.Helper()
	declared, err := heldReasonsIn(recordSource(t))
	if err != nil {
		t.Fatal(err)
	}
	return declared
}

// recordSource is the record package's own non-test source, each file by the path it is read
// from.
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

// heldReasonsIn is every word of record.HeldReason the record package declares when its source
// is source, by the name each word is declared under. It type-checks the package and reads the
// type the compiler gave each constant rather than the spelling that declared it, because a line
// of a const block need not spell the type Go gives its constant: a name standing alone repeats
// the type and the value of the line above it, a conversion (HeldReason("x")) types a constant
// whose line names no type, and a word written with no type at all is an untyped string, which
// the compiler takes wherever a HeldReason is wanted — HeldReasonOf could return it, and
// silencedTree would have no row for it — though no line declares it a HeldReason. So a block
// that declares a HeldReason is a block of words, and each of its constants that is a HeldReason
// or an untyped string is a word; a block that declares none holds none. A constant declared
// inside a function is read the same way. (supervise's sealed and its ProcessEnds guard read the
// compiler for the same reason.)
//
// It fails rather than answer when two constants are one word or one name is two words: the
// block is one constant per word (record/held.go), and the measure's table is keyed by the word,
// so a name left standing alone at the end of the block — which Go gives the value of the word
// above it — is a word someone meant to add that would otherwise read as that other word. It
// fails too when it reads no word at all, since a test over none would pass.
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
