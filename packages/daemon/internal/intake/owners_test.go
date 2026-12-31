package intake

import (
	"go/types"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"

	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/typedsource"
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

const intakePackagePath = "github.com/sjawhar/legion/daemon/internal/intake"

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
	dir := filepath.Join(testcheckout.RepositoryRoot(t), "packages/daemon/internal/intake")
	declared := factTypeNames(t, typedsource.Load(t, intakePackagePath, dir).Types)
	if len(declared) == 0 {
		t.Fatal("UNKNOWN: the walk found no fact type in this package's sources")
	}
	named := vocabularyNames()
	if !slices.Equal(declared, named) {
		t.Fatalf("Vocabulary names %d types, the sources declare %d fact types:\n  only in the sources: %v\n  only in Vocabulary: %v",
			len(named), len(declared), missingFrom(declared, named), missingFrom(named, declared))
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
