package intake

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/build"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"golang.org/x/tools/go/packages"

	"github.com/sjawhar/legion/daemon/internal/engine"
)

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

func factTypesIn(t *testing.T, fset *token.FileSet, files []*ast.File) []string {
	t.Helper()
	pkg, err := (&types.Config{}).Check("fixture", fset, files, nil)
	if err != nil {
		t.Fatalf("type-check the fact fixture: %v", err)
	}
	return factTypeNames(t, pkg)
}

const intakePackagePath = "github.com/sjawhar/legion/daemon/internal/intake"

// loadFactTypes type-checks this package's sources in dir, with each file of overlay read from
// overlay, and returns the fact types they declare. Under Bazel the imports' types come from the
// compiler's export data (INTAKE_SOURCE_EXPORTS, a go_export_data manifest); under go test,
// go/packages type-checks the imports from source.
func loadFactTypes(t *testing.T, dir string, overlay map[string][]byte) []string {
	t.Helper()
	if srcdir := os.Getenv("TEST_SRCDIR"); srcdir != "" {
		return factTypeNames(t, checkWithExportData(t, srcdir, dir, overlay))
	}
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

// intakeSourceDir is the directory of this package's sources: under Bazel the runfiles that
// :go_files declares, under go test the package's own directory.
func intakeSourceDir(t *testing.T) string {
	t.Helper()
	if os.Getenv("TEST_SRCDIR") != "" {
		return testcheckout.Runfile("packages/daemon/internal/intake")
	}
	return testcheckout.Dir(t)
}

// checkWithExportData type-checks the Go files that the build constraints select in dir, function
// bodies included, against the export data that Bazel compiled for the package's imports.
func checkWithExportData(t *testing.T, srcdir, dir string, overlay map[string][]byte) *types.Package {
	t.Helper()
	manifest := os.Getenv("INTAKE_SOURCE_EXPORTS")
	if manifest == "" {
		t.Fatal("UNKNOWN: Bazel declared no intake export data")
	}
	encoded, err := os.ReadFile(filepath.Join(srcdir, manifest))
	if err != nil {
		t.Fatal(err)
	}
	var exports struct {
		Packages map[string]string `json:"packages"`
		Stdlib   string            `json:"stdlib"`
	}
	if err := json.Unmarshal(encoded, &exports); err != nil {
		t.Fatal(err)
	}
	match, err := build.ImportDir(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(match.CgoFiles) != 0 {
		t.Fatalf("UNKNOWN: %v use cgo, which this walk does not type-check", match.CgoFiles)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, name := range match.GoFiles {
		path := filepath.Join(dir, name)
		var source any
		if planted, ok := overlay[path]; ok {
			source = planted
		}
		file, err := parser.ParseFile(fset, path, source, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
	}
	lookup := func(path string) (io.ReadCloser, error) {
		if file, ok := exports.Packages[path]; ok {
			return os.Open(filepath.Join(srcdir, file))
		}
		archives, err := filepath.Glob(filepath.Join(srcdir, exports.Stdlib, runtime.GOOS+"_"+runtime.GOARCH+"*", path+".a"))
		if err != nil {
			return nil, err
		}
		if len(archives) != 1 {
			return nil, fmt.Errorf("found %d compiled archives for %s, want exactly one", len(archives), path)
		}
		return os.Open(archives[0])
	}
	config := types.Config{Importer: importer.ForCompiler(fset, "gc", lookup)}
	pkg, err := config.Check(intakePackagePath, fset, files, nil)
	if err != nil {
		t.Fatalf("UNKNOWN: cannot type-check the intake sources: %v", err)
	}
	return pkg
}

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

func TestTheVocabularyNamesEveryFactType(t *testing.T) {
	t.Parallel()
	dir := intakeSourceDir(t)
	declared := loadFactTypes(t, dir, nil)
	t.Logf("MEASURE declared fact types (%d): %v", len(declared), declared)
	if len(declared) == 0 {
		t.Fatal("UNKNOWN: the walk found no fact type in this package's sources")
	}
	named := vocabularyNames()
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

func missingFrom(a, b []string) []string {
	var missing []string
	for _, name := range a {
		if !slices.Contains(b, name) {
			missing = append(missing, name)
		}
	}
	return missing
}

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
		"BackwardMove", "CheckReport", "CheckWakeRescheduled", "CloseRoot", "GateRegistered", "HandoffComplete", "ListenerWake",
		"PendingBasisRead", "RetroReport", "SignOff", "TaskStopped",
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
