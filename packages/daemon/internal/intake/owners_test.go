package intake

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"golang.org/x/tools/go/packages"

	"github.com/sjawhar/legion/daemon/internal/engine"
)

// factTypeNames uses Go's method sets, including promoted methods, to find concrete Fact types.
func factTypeNames(t *testing.T, pkg *types.Package) []string {
	t.Helper()
	obj := pkg.Scope().Lookup("Fact")
	if obj == nil {
		t.Fatal("UNKNOWN: the package has no Fact type")
	}
	fact, ok := obj.Type().Underlying().(*types.Interface)
	if !ok {
		t.Fatal("UNKNOWN: Fact is not an interface")
	}
	var names []string
	for _, name := range pkg.Scope().Names() {
		obj, ok := pkg.Scope().Lookup(name).(*types.TypeName)
		if !ok || obj.IsAlias() {
			continue
		}
		typ := obj.Type()
		if _, isInterface := typ.Underlying().(*types.Interface); isInterface {
			continue
		}
		if types.Implements(typ, fact) || types.Implements(types.NewPointer(typ), fact) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// factTypesIn type-checks a standalone, import-free fixture.
func factTypesIn(t *testing.T, fset *token.FileSet, files []*ast.File) []string {
	t.Helper()
	pkg, err := (&types.Config{}).Check("fixture", fset, files, nil)
	if err != nil {
		t.Fatalf("type-check the fact fixture: %v", err)
	}
	return factTypeNames(t, pkg)
}

// loadFactTypes loads the package's actual Go types. An overlay plants a control in its source.
func loadFactTypes(t *testing.T, dir string, overlay map[string][]byte) []string {
	t.Helper()
	cfg := &packages.Config{
		Dir: dir, Overlay: overlay,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles |
			packages.NeedTypes | packages.NeedImports | packages.NeedDeps,
	}
	loaded, err := packages.Load(cfg, ".")
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 1 || loaded[0].Types == nil || packages.PrintErrors(loaded) != 0 {
		t.Fatalf("UNKNOWN: cannot load intake types: %d packages", len(loaded))
	}
	return factTypeNames(t, loaded[0].Types)
}

// vocabularyNames is the type name of each fact Vocabulary holds, sorted.
func vocabularyNames() []string {
	var names []string
	for _, fact := range Vocabulary() {
		typ := reflect.TypeOf(fact)
		if typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		names = append(names, typ.Name())
	}
	slices.Sort(names)
	return names
}

// Vocabulary names every type of this package that has Fact's method, each once, and nothing
// else. The walk finds a fact type planted in a source of its own, which the vocabulary lacks.
func TestTheVocabularyNamesEveryFactType(t *testing.T) {
	t.Parallel()
	dir := testcheckout.Dir(t)
	declared := loadFactTypes(t, dir, nil)
	if len(declared) == 0 {
		t.Fatal("UNKNOWN: the walk found no fact type in this package's sources")
	}
	named := vocabularyNames()
	if slices.Contains(named, "ChildAdoption") {
		t.Fatal("the retired ChildAdoption fact is still in Vocabulary")
	}
	if !slices.Equal(declared, named) {
		t.Fatalf("Vocabulary names %d types, the sources declare %d fact types:\n  only in the sources: %v\n  only in Vocabulary: %v",
			len(named), len(declared), missingFrom(declared, named), missingFrom(named, declared))
	}
	path := filepath.Join(dir, "facts.go")
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	source = append(source, []byte("\ntype Planted struct{}\nfunc (Planted) namedIssue() (string, bool) { return \"\", false }\n")...)
	if got := missingFrom(loadFactTypes(t, dir, map[string][]byte{path: source}), named); !slices.Equal(got, []string{"Planted"}) {
		t.Fatalf("the walk over a planted fact type found %v missing from Vocabulary, want [Planted]", got)
	}
}

// Embedded types inherit methods. The vocabulary walk must see both concrete fact types.
func TestVocabularyWalkFindsPromotedFactMethods(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "fixture.go", `package intake
type Fact interface { namedIssue() (string, bool) }
type Leaf struct{}
func (Leaf) namedIssue() (string, bool) { return "", false }
type Promoted struct { Leaf }`, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := factTypesIn(t, fset, []*ast.File{file}); !slices.Equal(got, []string{"Leaf", "Promoted"}) {
		t.Fatalf("fact types = %v, want Leaf and Promoted", got)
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

// The owner table covers every fact type and keeps the workflow's repeat rules.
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
	retried := policies[engine.RetryUnspent]
	slices.Sort(retried)
	wantRetry := []string{
		"BackwardMove", "CheckReport", "CloseRoot", "GateRegistered", "HandoffComplete", "ListenerWake",
		"PendingBasisRead", "PodBackstopDue", "RetroReport", "RetryOrEscalate", "SignOff", "TaskJoined", "TaskStopped",
	}
	if !slices.Equal(retried, wantRetry) {
		t.Errorf("types that retry when unspent = %v, want %v", retried, wantRetry)
	}
	plugin, err := owners.Check(engine.KindOf(OlderPluginTask{}))
	if err != nil {
		t.Fatal(err)
	}
	if plugin.Owner != OwnerWorkflow || plugin.Repeat != engine.Final {
		t.Errorf("older plugin task has owner %q and repeat policy %v, want workflow and Final", plugin.Owner, plugin.Repeat)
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
