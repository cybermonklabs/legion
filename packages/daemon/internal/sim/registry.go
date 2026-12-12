package sim

import (
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
)

// Kind is one of the three kinds of rule. A run takes one rule of each.
type Kind string

const (
	// Admission is the kind of the rule that decides, at each pass, which slots come back and
	// which issues of the line start.
	Admission Kind = "admission"
	// Merge is the kind of the rule that orders a merge queue and makes its groups.
	Merge Kind = "merge"
	// Priority is the kind of the rule that orders the line.
	Priority Kind = "priority"
)

// Kinds is every kind, in the order `legion-sim rules` lists them.
var Kinds = []Kind{Admission, Merge, Priority}

// Param is a parameter a rule takes in its name: Name is `cap` in `main+cap=150`, and Doc says in
// one line what its value sets.
type Param struct {
	Name string
	Doc  string
}

// Params is the parameters a rule's name gave, each value by its key: `main+cap=150+signals=ceiling`
// gives {"cap": "150", "signals": "ceiling"}. Each key is one its rule declares.
type Params map[string]string

// Rule is a rule a caller can pick by name, of a kind whose rules each build a T, the value a
// run takes for that kind. Name is a word (wordRule), unique in its kind; Doc says in one line
// what the rule does; Params are the parameters its name may carry; and New builds the rule from
// the parameters a name gave, refusing a value it cannot take.
type Rule[T any] struct {
	Name   string
	Doc    string
	Params []Param
	New    func(Params) (T, error)
}

// Description is what a caller reads of a registered rule: its name, its one-line doc and its
// parameters.
type Description struct {
	Name   string
	Doc    string
	Params []Param
}

// Registry holds the rules a caller picks from, by kind and then by name.
type Registry struct {
	rules map[Kind]map[string]registered
	// builds is the type the rules of each kind build, from the first one registered.
	builds map[Kind]reflect.Type
}

// registered is a rule as a Registry holds it, whatever it builds: what a listing reads of it,
// and the Rule[T] Register was given, which Pick builds with.
type registered struct {
	description Description
	rule        any
}

// Rules is the registry of every rule the simulator's files register: the one `legion-sim
// rules` lists and a run picks from.
var Rules = NewRegistry()

// NewRegistry is a registry of the three kinds that holds no rule.
func NewRegistry() *Registry {
	r := &Registry{rules: map[Kind]map[string]registered{}, builds: map[Kind]reflect.Type{}}
	for _, kind := range Kinds {
		r.rules[kind] = map[string]registered{}
	}
	return r
}

// word is what a rule's name and a parameter's are, so that a name's `+` and `=` stay its parts'
// separators; wordRule says so in a refusal.
var word = regexp.MustCompile(`^[a-z][a-z0-9.-]*$`)

const wordRule = "a word of lower-case letters, digits, '-' and '.' that starts with a letter"

// Register adds rule to r's rules of kind. It refuses a kind r does not have; a rule whose name
// is not a word (wordRule) or is another rule's of kind, which no name could pick; a rule or a
// parameter whose doc is empty or longer than one line, which `legion-sim rules` could not list
// on one; a rule with no New; a parameter whose name is not a word or that is declared twice; and
// a rule that builds another type than the rules of kind already registered, which no run could
// take for kind.
func Register[T any](r *Registry, kind Kind, rule Rule[T]) error {
	rules, err := r.kind(kind)
	if err != nil {
		return err
	}
	_, taken := rules[rule.Name]
	switch {
	case !word.MatchString(rule.Name):
		return fmt.Errorf("%s rule %q: a rule's name is %s", kind, rule.Name, wordRule)
	case taken:
		return fmt.Errorf("%s rule %q is registered twice", kind, rule.Name)
	case !oneLine(rule.Doc):
		return fmt.Errorf("%s rule %q has no one-line doc", kind, rule.Name)
	case rule.New == nil:
		return fmt.Errorf("%s rule %q has no New to build it", kind, rule.Name)
	}
	declared := map[string]bool{}
	for _, param := range rule.Params {
		switch {
		case !word.MatchString(param.Name):
			return fmt.Errorf("%s rule %q: its parameter %q is not %s", kind, rule.Name, param.Name, wordRule)
		case declared[param.Name]:
			return fmt.Errorf("%s rule %q: its parameter %q is declared twice", kind, rule.Name, param.Name)
		case !oneLine(param.Doc):
			return fmt.Errorf("%s rule %q: its parameter %q has no one-line doc", kind, rule.Name, param.Name)
		}
		declared[param.Name] = true
	}
	builds := reflect.TypeFor[T]()
	if want, ok := r.builds[kind]; ok && want != builds {
		return fmt.Errorf("%s rule %q builds %s, and the %s rules build %s", kind, rule.Name, builds, kind, want)
	}
	r.builds[kind] = builds
	rules[rule.Name] = registered{
		description: Description{Name: rule.Name, Doc: rule.Doc, Params: slices.Clone(rule.Params)},
		rule:        rule,
	}
	return nil
}

// oneLine answers whether doc says something on one line.
func oneLine(doc string) bool {
	return doc != "" && !strings.ContainsAny(doc, "\r\n")
}

// Pick builds the rule of kind that name picks: the rule's name, then a `+key=value` part for
// each parameter it is given, in any order, as `main+cap=150+signals=ceiling`. It refuses a kind r
// does not have and a name no rule of kind has, each naming those r has; a part that is not a key
// and a value joined by `=`; a key given twice; a key the rule does not declare, naming those it
// does; a T other than the type the rules of kind build; and whatever the rule's New refuses.
func Pick[T any](r *Registry, kind Kind, name string) (T, error) {
	var none T
	base, params, err := r.parse(kind, name)
	if err != nil {
		return none, err
	}
	rule, ok := r.rules[kind][base].rule.(Rule[T])
	if !ok {
		return none, fmt.Errorf("%s rule %q: its rule builds %s, not %s", kind, name, r.builds[kind], reflect.TypeFor[T]())
	}
	built, err := rule.New(params)
	if err != nil {
		return none, fmt.Errorf("%s rule %q: %w", kind, name, err)
	}
	return built, nil
}

// parse reads name as Pick does: the base name of a rule of kind and the parameters its parts
// give, each one the rule declares.
func (r *Registry) parse(kind Kind, name string) (string, Params, error) {
	rules, err := r.kind(kind)
	if err != nil {
		return "", nil, err
	}
	base, parts, hasParts := strings.Cut(name, "+")
	rule, ok := rules[base]
	if !ok {
		known := fmt.Sprintf("no %s rule is registered", kind)
		if len(rules) > 0 {
			known = fmt.Sprintf("the %s rules are %s", kind, list(slices.Sorted(maps.Keys(rules))))
		}
		return "", nil, fmt.Errorf("%s rule %q: no rule is named %q; %s", kind, name, base, known)
	}
	params := Params{}
	if !hasParts {
		return base, params, nil
	}
	declared := make([]string, 0, len(rule.description.Params))
	for _, param := range rule.description.Params {
		declared = append(declared, param.Name)
	}
	for part := range strings.SplitSeq(parts, "+") {
		key, value, ok := strings.Cut(part, "=")
		_, given := params[key]
		switch {
		case !ok || key == "" || value == "":
			return "", nil, fmt.Errorf("%s rule %q: the part %q is not key=value", kind, name, part)
		case given:
			return "", nil, fmt.Errorf("%s rule %q: the parameter %q is given twice", kind, name, key)
		case !slices.Contains(declared, key):
			takes := "none"
			if len(declared) > 0 {
				takes = list(declared)
			}
			return "", nil, fmt.Errorf("%s rule %q: %s takes no parameter %q; it takes %s", kind, name, base, key, takes)
		}
		params[key] = value
	}
	return base, params, nil
}

// Describe is each rule of kind, in the order of their names, as `legion-sim rules` lists them:
// none for a kind r does not have.
func (r *Registry) Describe(kind Kind) []Description {
	rules := r.rules[kind]
	described := make([]Description, 0, len(rules))
	for _, name := range slices.Sorted(maps.Keys(rules)) {
		description := rules[name].description
		description.Params = slices.Clone(description.Params)
		described = append(described, description)
	}
	return described
}

// kind is r's rules of kind, or the refusal of a kind r does not have, naming those it has.
func (r *Registry) kind(kind Kind) (map[string]registered, error) {
	rules, ok := r.rules[kind]
	if !ok {
		return nil, fmt.Errorf("unknown kind of rule %q; the kinds are %s", kind, list(Kinds))
	}
	return rules, nil
}

// list is words as a sentence names them: "a", "a and b", "a, b and c".
func list[S ~string](words []S) string {
	names := make([]string, len(words))
	for i, w := range words {
		names[i] = string(w)
	}
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}
