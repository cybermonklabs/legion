package sim

import (
	"errors"
	"fmt"
	"maps"
	"testing"
)

// picked is what the test rules build: the name of the rule whose New ran and the parameters it
// was given, so a row reads back what Pick handed it.
type picked struct {
	rule   string
	params Params
}

// pickedRule is a rule named name that takes params and builds a picked. Its New refuses a cap
// that is not a whole number, as a rule refuses a value it cannot read.
func pickedRule(name string, params ...Param) Rule[picked] {
	return Rule[picked]{
		Name:   name,
		Doc:    "a rule of the registry's tests",
		Params: params,
		New: func(given Params) (picked, error) {
			if value, ok := given["cap"]; ok {
				var n int
				if _, err := fmt.Sscanf(value, "%d", &n); err != nil || fmt.Sprint(n) != value {
					return picked{}, fmt.Errorf("cap %q is no whole number", value)
				}
			}
			return picked{rule: name, params: given}, nil
		},
	}
}

// pickRegistry holds two admission rules, main with the parameters cap and p0bound and
// legion-v20.42.5 with none, and no merge or priority rule.
func pickRegistry(t *testing.T) *Registry {
	t.Helper()
	registry := NewRegistry()
	for _, rule := range []Rule[picked]{
		pickedRule("main", Param{Name: "cap", Doc: "the most slots below P0"}, Param{Name: "p0bound", Doc: "the most P0 slots past the cap"}),
		pickedRule("legion-v20.42.5"),
	} {
		if err := Register(registry, Admission, rule); err != nil {
			t.Fatal(err)
		}
	}
	return registry
}

// A caller picks a rule by its name, then a `+key=value` part for each parameter, and the
// rule's New gets exactly those parameters; every name no rule can take is refused with the
// reason and the names it could have meant.
func TestARuleIsPickedByItsNameAndItsParameters(t *testing.T) {
	t.Parallel()
	registry := pickRegistry(t)
	for _, row := range []struct {
		about string
		kind  Kind
		name  string
		want  picked
		err   string
	}{
		{about: "a name alone", kind: Admission, name: "main", want: picked{rule: "main", params: Params{}}},
		{about: "a name with parameters", kind: Admission, name: "main+cap=150+p0bound=20", want: picked{rule: "main", params: Params{"cap": "150", "p0bound": "20"}}},
		{about: "parameters in another order", kind: Admission, name: "main+p0bound=20+cap=150", want: picked{rule: "main", params: Params{"cap": "150", "p0bound": "20"}}},
		{about: "a name with dots and dashes", kind: Admission, name: "legion-v20.42.5", want: picked{rule: "legion-v20.42.5", params: Params{}}},
		{about: "an unknown name", kind: Admission, name: "mian+cap=150",
			err: `admission rule "mian+cap=150": no rule is named "mian"; the admission rules are legion-v20.42.5 and main`},
		{about: "no name before the parameters", kind: Admission, name: "+cap=150",
			err: `admission rule "+cap=150": no rule is named ""; the admission rules are legion-v20.42.5 and main`},
		{about: "a name of a kind that holds no rule", kind: Merge, name: "github-queue",
			err: `merge rule "github-queue": no rule is named "github-queue"; no merge rule is registered`},
		{about: "an unknown kind", kind: Kind("admision"), name: "main",
			err: `unknown kind of rule "admision"; the kinds are admission, merge and priority`},
		{about: "an undeclared parameter", kind: Admission, name: "main+cap=150+bound=20",
			err: `admission rule "main+cap=150+bound=20": main takes no parameter "bound"; it takes cap and p0bound`},
		{about: "a parameter of a rule that takes none", kind: Admission, name: "legion-v20.42.5+cap=150",
			err: `admission rule "legion-v20.42.5+cap=150": legion-v20.42.5 takes no parameter "cap"; it takes none`},
		{about: "a part with no value", kind: Admission, name: "main+cap",
			err: `admission rule "main+cap": the part "cap" is not key=value`},
		{about: "a part with no key", kind: Admission, name: "main+=150",
			err: `admission rule "main+=150": the part "=150" is not key=value`},
		{about: "a part with an empty value", kind: Admission, name: "main+cap=",
			err: `admission rule "main+cap=": the part "cap=" is not key=value`},
		{about: "an empty part", kind: Admission, name: "main++cap=150",
			err: `admission rule "main++cap=150": the part "" is not key=value`},
		{about: "a parameter given twice", kind: Admission, name: "main+cap=150+cap=20",
			err: `admission rule "main+cap=150+cap=20": the parameter "cap" is given twice`},
		{about: "a value the rule refuses", kind: Admission, name: "main+cap=many",
			err: `admission rule "main+cap=many": cap "many" is no whole number`},
	} {
		got, err := Pick[picked](registry, row.kind, row.name)
		switch {
		case row.err != "":
			if err == nil || err.Error() != row.err {
				t.Errorf("%s: Pick(%s, %q) = %v, %v; want the refusal %q", row.about, row.kind, row.name, got, err, row.err)
			}
		case err != nil:
			t.Errorf("%s: Pick(%s, %q): %v", row.about, row.kind, row.name, err)
		case got.rule != row.want.rule || !maps.Equal(got.params, row.want.params):
			t.Errorf("%s: Pick(%s, %q) built %+v, want %+v", row.about, row.kind, row.name, got, row.want)
		}
	}
}

// A rule is built as the type its kind's rules build: a caller that asks for another type is
// refused rather than handed a rule it cannot run.
func TestPickRefusesATypeTheKindDoesNotBuild(t *testing.T) {
	t.Parallel()
	registry := pickRegistry(t)
	const want = `admission rule "main": its rule builds sim.picked, not string`
	if got, err := Pick[string](registry, Admission, "main"); err == nil || err.Error() != want {
		t.Fatalf("Pick[string](admission, main) = %q, %v; want the refusal %q", got, err, want)
	}
}

// Register refuses a rule that no name could pick, or that a listing could not show on one
// line, and a rule whose kind's rules build another type: each would fail only when a run
// names it.
func TestRegisterRefusesARuleNoNameCouldPick(t *testing.T) {
	t.Parallel()
	noNew := pickedRule("no-new")
	noNew.New = nil
	twoLines := pickedRule("two-lines")
	twoLines.Doc = "a doc\nof two lines"
	for _, row := range []struct {
		about string
		kind  Kind
		rule  Rule[picked]
		err   string
	}{
		{about: "an unknown kind", kind: Kind("admision"), rule: pickedRule("other"),
			err: `unknown kind of rule "admision"; the kinds are admission, merge and priority`},
		{about: "a name already taken", kind: Admission, rule: pickedRule("main"),
			err: `admission rule "main" is registered twice`},
		{about: "a name that holds a part", kind: Admission, rule: pickedRule("main+cap"),
			err: `admission rule "main+cap": a rule's name is a word of lower-case letters, digits, '-' and '.' that starts with a letter`},
		{about: "an empty name", kind: Admission, rule: pickedRule(""),
			err: `admission rule "": a rule's name is a word of lower-case letters, digits, '-' and '.' that starts with a letter`},
		{about: "a parameter name that holds a value", kind: Admission, rule: pickedRule("other", Param{Name: "cap=1", Doc: "the cap"}),
			err: `admission rule "other": its parameter "cap=1" is not a word of lower-case letters, digits, '-' and '.' that starts with a letter`},
		{about: "a parameter declared twice", kind: Admission, rule: pickedRule("other", Param{Name: "cap", Doc: "the cap"}, Param{Name: "cap", Doc: "the cap again"}),
			err: `admission rule "other": its parameter "cap" is declared twice`},
		{about: "a parameter with no doc", kind: Admission, rule: pickedRule("other", Param{Name: "cap"}),
			err: `admission rule "other": its parameter "cap" has no one-line doc`},
		{about: "a doc of two lines", kind: Admission, rule: twoLines,
			err: `admission rule "two-lines" has no one-line doc`},
		{about: "no New", kind: Admission, rule: noNew,
			err: `admission rule "no-new" has no New to build it`},
	} {
		registry := pickRegistry(t)
		if err := Register(registry, row.kind, row.rule); err == nil || err.Error() != row.err {
			t.Errorf("%s: Register(%s, %q) = %v, want the refusal %q", row.about, row.kind, row.rule.Name, err, row.err)
		}
	}

	registry := pickRegistry(t)
	other := Rule[string]{Name: "other", Doc: "a rule that builds a string", New: func(Params) (string, error) { return "", errors.New("never built") }}
	const want = `admission rule "other" builds string, and the admission rules build sim.picked`
	if err := Register(registry, Admission, other); err == nil || err.Error() != want {
		t.Errorf("Register(admission, other) building a string = %v, want the refusal %q", err, want)
	}
}
