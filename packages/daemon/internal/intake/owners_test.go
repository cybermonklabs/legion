package intake

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/engine"
)

// factTypesIn is the name of each type the files declare Fact's one method on, sorted.
func factTypesIn(t *testing.T, fset *token.FileSet, files []*ast.File) []string {
	t.Helper()
	var names []string
	for _, file := range files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || len(fn.Recv.List) != 1 || fn.Name.Name != "namedIssue" {
				continue
			}
			receiver := fn.Recv.List[0].Type
			if star, ok := receiver.(*ast.StarExpr); ok {
				receiver = star.X
			}
			ident, ok := receiver.(*ast.Ident)
			if !ok {
				t.Fatalf("%s: namedIssue on a receiver this walk cannot name", fset.Position(fn.Pos()))
			}
			names = append(names, ident.Name)
		}
	}
	slices.Sort(names)
	return names
}

// packageSources parses this package's own sources, its test files left out.
func packageSources(t *testing.T) (*token.FileSet, []*ast.File) {
	t.Helper()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		files = append(files, file)
	}
	return fset, files
}

// vocabularyNames is the type name of each fact Vocabulary holds, sorted.
func vocabularyNames() []string {
	var names []string
	for _, fact := range Vocabulary() {
		names = append(names, reflect.TypeOf(fact).Name())
	}
	slices.Sort(names)
	return names
}

// Vocabulary names every type of this package that has Fact's method, each once, and nothing
// else. The walk finds a fact type planted in a source of its own, which the vocabulary lacks.
func TestTheVocabularyNamesEveryFactType(t *testing.T) {
	t.Parallel()
	fset, files := packageSources(t)
	declared := factTypesIn(t, fset, files)
	if len(declared) == 0 {
		t.Fatal("UNKNOWN: the walk found no fact type in this package's sources")
	}
	named := vocabularyNames()
	if !slices.Equal(declared, named) {
		t.Fatalf("Vocabulary names %d types, the sources declare %d fact types:\n  only in the sources: %v\n  only in Vocabulary: %v",
			len(named), len(declared), missingFrom(declared, named), missingFrom(named, declared))
	}
	planted, err := parser.ParseFile(fset, "planted.go", `package intake
type Planted struct{}
func (Planted) namedIssue() (string, bool) { return "", false }`, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := missingFrom(factTypesIn(t, fset, append(files, planted)), named); !slices.Equal(got, []string{"Planted"}) {
		t.Fatalf("the walk over a planted fact type found %v missing from Vocabulary, want [Planted]", got)
	}
}

// missingFrom is each name of a that b lacks.
func missingFrom(a, b []string) []string {
	var missing []string
	for _, name := range a {
		if !slices.Contains(b, name) {
			missing = append(missing, name)
		}
	}
	return missing
}

// The owner table builds: every fact type has one owner of the three and a policy, PlanGiven alone
// is judged on every delivery, and thirteen types retry when unspent.
func TestTheFactOwnersTableIsValid(t *testing.T) {
	t.Parallel()
	owners, err := FactOwners()
	if err != nil {
		t.Fatalf("FactOwners: %v", err)
	}
	policies := map[engine.Repeat][]string{}
	for _, fact := range Vocabulary() {
		row, err := owners.Check(engine.KindOf(fact))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains([]engine.Owner{OwnerWorkflow, OwnerAdmission, OwnerMirror}, row.Owner) {
			t.Errorf("%s is owned by %q, which is none of the three owners", row.Kind, row.Owner)
		}
		policies[row.Repeat] = append(policies[row.Repeat], reflect.TypeOf(fact).Name())
	}
	if judged := policies[engine.Judge]; !slices.Equal(judged, []string{"PlanGiven"}) {
		t.Errorf("judged types %v, want [PlanGiven]", judged)
	}
	if retried := policies[engine.RetryUnspent]; len(retried) != 13 {
		t.Errorf("%d types retry when unspent (%v), want 13", len(retried), retried)
	}
}

// unspentRequestsMarkedFinal is each fact of facts whose type is an architect's request and whose
// row in owners is Final: a refused request is left unspent (workflow's requestRefusal), and a
// Final fact left unspent fails its task.
func unspentRequestsMarkedFinal(t *testing.T, owners *engine.Owners, facts []Fact) []string {
	t.Helper()
	var final []string
	for _, fact := range facts {
		if _, ok := fact.(ArchitectRequest); !ok {
			continue
		}
		row, err := owners.Check(engine.KindOf(fact))
		if err != nil {
			t.Fatal(err)
		}
		if row.Repeat == engine.Final {
			final = append(final, string(row.Kind))
		}
	}
	return final
}

// Each fact type that carries an architect's request retries when unspent or is judged on every
// delivery; a table that marks one Final is caught.
func TestEachArchitectRequestFactRetriesWhenUnspent(t *testing.T) {
	t.Parallel()
	owners, err := FactOwners()
	if err != nil {
		t.Fatal(err)
	}
	requests := 0
	for _, fact := range Vocabulary() {
		if _, ok := fact.(ArchitectRequest); ok {
			requests++
		}
	}
	if requests == 0 {
		t.Fatal("UNKNOWN: Vocabulary holds no architect's request")
	}
	if final := unspentRequestsMarkedFinal(t, owners, Vocabulary()); len(final) != 0 {
		t.Fatalf("architect's requests marked Final: %v", final)
	}
	planted := slices.Clone(owned)
	for i, row := range planted {
		if row.Kind == engine.KindOf(TaskStopped{}) {
			planted[i].Repeat = engine.Final
		}
	}
	vocabulary := Vocabulary()
	kinds := make([]engine.Kind, len(vocabulary))
	for i, fact := range vocabulary {
		kinds[i] = engine.KindOf(fact)
	}
	plantedOwners, err := engine.NewOwners(kinds, planted)
	if err != nil {
		t.Fatal(err)
	}
	if final := unspentRequestsMarkedFinal(t, plantedOwners, vocabulary); !slices.Equal(final, []string{"intake.TaskStopped"}) {
		t.Fatalf("a table that marks TaskStopped Final was read as %v, want [intake.TaskStopped]", final)
	}
}
