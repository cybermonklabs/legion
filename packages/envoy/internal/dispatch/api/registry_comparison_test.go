package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/app/humadoc"
	"github.com/sjawhar/envoy/internal/dispatch/app/humadoc/humadoctest"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchops"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// TestTheRegistryKeepsTodaysSchemas builds the schema of every type that an /api/v2 row or a listed
// module's operation reads or answers, and compares it with the one that the old emitter writes. A
// type that a set of humadoc.Sets reaches is held to every difference that a client reads, but for a
// place that humadoc lists. The old emitter still writes every other type, so there only the pass's
// rules for null are held, over the members they touch.
//
// It leaves out what a listed module's type states in a Schema or TransformSchema method: the whole
// schema of a type with one, and each member whose type has one. The old emitter reads no such
// method, so it cannot say what today's form is. The comparison with the base's document holds them
// (envoy-dispatch openapi --against).
func TestTheRegistryKeepsTodaysSchemas(t *testing.T) {
	t.Parallel()
	for _, difference := range differencesFromToday(t, operationsOf(humadoc.Sets())) {
		t.Error(difference)
	}
}

type loanedPaint struct {
	Lender *scratchops.Finish `json:"lender"`
	Terms  []struct {
		Note *string `json:"note"`
	} `json:"terms"`
}

func (loanedPaint) SchemaName() (string, reflect.Type) {
	return "PaintOnLoan", reflect.TypeFor[loanedPaint]()
}

// TestAListedModuleNeedsNoRow lists modules whose types no row of the table names, a type that names
// its own schema among them.
func TestAListedModuleNeedsNoRow(t *testing.T) {
	t.Parallel()
	loans := routing.NewSet("loans", routing.Policy{Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightDeployment, Resource: "loans"})
	routing.Declare(loans, routing.Operation[struct{}, struct{}]{
		Huma:    huma.Operation{Method: http.MethodGet, Path: "/loans", Description: "Read the paint on loan."},
		Policy:  routing.Policy{Kind: routing.KindItem, Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory}},
		Answers: routing.AnswerSet{Status: http.StatusOK, Response: loanedPaint{}},
	})
	for _, difference := range differencesFromToday(t, operationsOf(append(humadoc.Sets(), scratchops.Operations, loans))) {
		t.Error(difference)
	}
}

func operationsOf(sets []*routing.Set) []routing.OperationFacts {
	var operations []routing.OperationFacts
	for _, set := range sets {
		operations = append(operations, set.Operations()...)
	}
	return operations
}

// differencesFromToday is registryDifferences for the types of every /api/v2 row and of the moved
// operations, against the document that the old emitter writes for both. A moved operation takes the
// place of the row at its path.
func differencesFromToday(t *testing.T, moved []routing.OperationFacts) []string {
	t.Helper()
	var facts []routing.OperationFacts
	var operations []StampedOperation
	var routes []apiRoute
	taken := map[string]bool{}
	for _, each := range moved {
		if registered, served := each.Registration(2); served {
			operation := StampedOperation{Facts: each}
			facts, operations, routes = append(facts, each), append(operations, operation), append(routes, operation.route(2))
			taken[registered.Method+" "+registered.Path] = true
		}
	}
	var values []any
	for _, route := range openAPIRoutes(apiV2) {
		if taken[route.Method+" "+route.Pattern] {
			continue
		}
		routes = append(routes, route)
		if route.columns {
			values = append(values, humadoctest.JSONValues(routing.OperationFacts{Body: route.Body, Answers: answerSetOf(route.shape())})...)
		}
	}
	if len(values) == 0 {
		t.Fatal("the table holds no /api/v2 row")
	}
	sets, err := SchemaSets(2, operations)
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := renderV2OpenAPIDocument(routes)
	if err != nil {
		t.Fatal(err)
	}
	var today struct {
		Components struct {
			Schemas map[string]json.RawMessage `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(rendered, &today); err != nil {
		t.Fatal(err)
	}
	return registryDifferences(t, values, facts, sets, today.Components.Schemas)
}

// registryDifferences names each difference that the registry makes in the schemas of values and of
// the types of moved, against the ones of today.
func registryDifferences(t *testing.T, values []any, moved []routing.OperationFacts, sets routing.SchemaSets, today map[string]json.RawMessage) []string {
	t.Helper()
	var movedValues []any
	for _, facts := range moved {
		movedValues = append(movedValues, humadoctest.JSONValues(facts)...)
	}
	reached := registryOf(movedValues, sets).Map()
	registry := registryOf(slices.Concat(values, movedValues), sets)
	built := map[string]json.RawMessage{}
	for name, schema := range registry.Map() {
		encoded, err := json.Marshal(schema)
		if err != nil {
			t.Fatal(err)
		}
		built[name] = encoded
	}
	places := humadoc.Places()
	var differences []string
	for _, name := range slices.DeleteFunc(slices.Sorted(maps.Keys(built)), routing.IsUnnamed) {
		committed, held := today[name]
		_, isMoved := reached[name]
		switch {
		case !held && isMoved:
			differences = append(differences, name+": the document holds no such schema")
		case !held:
		case isMoved:
			for _, difference := range routing.ClientShapeDiff(committed, built[name]) {
				pointer, _, _ := strings.Cut(difference, ":")
				// humadoc adds write_recipients to an answer's schema, and the registry does not.
				if pointer != "/properties/write_recipients" && !slices.Contains(places, name+pointer) &&
					!statedByMethod(registry.TypeFromRef(routing.SchemaPrefix+name), pointer) {
					differences = append(differences, name+difference)
				}
			}
		default:
			was, is := propertiesOf(t, committed), propertiesOf(t, built[name])
			for _, member := range ruledMembers(registry.TypeFromRef(routing.SchemaPrefix+name), is) {
				if was[member] == nil || is[member] == nil {
					continue
				}
				if before, after := humadoctest.AllowsNull(was[member], today), humadoctest.AllowsNull(is[member], built); before != after {
					differences = append(differences, fmt.Sprintf("%s/properties/%s: null is allowed today: %t, and by the registry: %t", name, member, before, after))
				}
			}
		}
	}
	return differences
}

func registryOf(values []any, sets routing.SchemaSets) huma.Registry {
	registry := routing.NewRegistry(SchemaNames())
	for _, value := range values {
		if value != nil {
			registry.Schema(reflect.TypeOf(value), true, "")
		}
	}
	routing.FinishSchemas(registry, 2, sets)
	return registry
}

func propertiesOf(t *testing.T, schema json.RawMessage) map[string]map[string]any {
	t.Helper()
	var read struct {
		Properties map[string]map[string]any `json:"properties"`
	}
	if err := json.Unmarshal(schema, &read); err != nil {
		t.Fatal(err)
	}
	return read.Properties
}

// statedByMethod reports whether the place at pointer in owner's schema is stated by a Schema or
// TransformSchema method, of owner or of the type of the member there.
func statedByMethod(owner reflect.Type, pointer string) bool {
	stated := func(t reflect.Type) bool {
		for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Map {
			t = t.Elem()
		}
		switch reflect.New(t).Interface().(type) {
		case huma.SchemaProvider, huma.SchemaTransformer:
			return true
		}
		return false
	}
	if stated(owner) {
		return true
	}
	path, below := strings.CutPrefix(pointer, "/properties/")
	if !below || owner.Kind() != reflect.Struct {
		return false
	}
	name, _, _ := strings.Cut(path, "/")
	for _, field := range reflect.VisibleFields(owner) {
		if memberNameOf(field) == name {
			return stated(field.Type)
		}
	}
	return false
}

func memberNameOf(field reflect.StructField) string {
	if name, _, _ := strings.Cut(field.Tag.Get("json"), ","); name != "" {
		return name
	}
	return field.Name
}

// ruledMembers are the members of the struct of that the pass's rules for null touch: a pointer, a
// map and an enum.
func ruledMembers(of reflect.Type, properties map[string]map[string]any) []string {
	ruled := map[string]bool{}
	if of != nil && of.Kind() == reflect.Struct {
		for _, field := range reflect.VisibleFields(of) {
			if kind := field.Type.Kind(); kind == reflect.Pointer || kind == reflect.Map {
				ruled[memberNameOf(field)] = true
			}
		}
	}
	for name, property := range properties {
		if property["enum"] != nil {
			ruled[name] = true
		}
	}
	return slices.Sorted(maps.Keys(ruled))
}

type lentPaint struct {
	scratchops.Paint
	Lender *scratchops.Finish `json:"lender"`
}

// TestAMovedTypeIsHeldToEveryDifference gives the scratch module's types a document that differs
// from the registry in one place: while no listed set reaches the type, a number's format passes and
// a null does not, and once one does, neither passes.
func TestAMovedTypeIsHeldToEveryDifference(t *testing.T) {
	t.Parallel()
	lent := routing.NewSet("lent", routing.Policy{})
	routing.Declare(lent, routing.Operation[struct{}, struct{}]{
		Huma: huma.Operation{Method: "GET", Path: "/lent", Description: "Read a lent paint."}, Answers: routing.AnswerSet{Status: 200, Response: lentPaint{}},
	})
	same := map[string]json.RawMessage{}
	for name, schema := range registryOf([]any{lentPaint{}}, routing.SchemaSets{}).Map() {
		encoded, err := json.Marshal(schema)
		if err != nil {
			t.Fatal(err)
		}
		same[name] = encoded
	}
	differing := func(old, changed string) map[string]json.RawMessage {
		today := maps.Clone(same)
		if strings.Count(string(today["LentPaint"]), old) != 1 {
			t.Fatalf("the schema %s does not hold %s once", today["LentPaint"], old)
		}
		today["LentPaint"] = json.RawMessage(strings.Replace(string(today["LentPaint"]), old, changed, 1))
		return today
	}
	const nullable = `"lender":{"anyOf":[{"$ref":"#/components/schemas/Finish"},{"type":"null"}]}`
	for _, test := range []struct {
		why             string
		today           map[string]json.RawMessage
		unmoved, listed []string
	}{
		{"no difference", same, nil, nil},
		{"a number's format", differing(`"version":{"type":"integer"}`, `"version":{"type":"integer","format":"int64"}`), nil,
			[]string{`LentPaint/properties/version/format: "int64" against absent`}},
		{"a null", differing(nullable, `"lender":{"$ref":"#/components/schemas/Finish"}`),
			[]string{"LentPaint/properties/lender: null is allowed today: false, and by the registry: true"},
			[]string{
				`LentPaint/properties/lender/$ref: "#/components/schemas/Finish" against absent`,
				`LentPaint/properties/lender/anyOf: absent against [{"$ref":"#/components/schemas/Finish"},{"type":"null"}]`,
			}},
	} {
		values := []any{lentPaint{}}
		if got := registryDifferences(t, values, nil, routing.SchemaSets{}, test.today); !slices.Equal(got, test.unmoved) {
			t.Errorf("%s in a type that no listed set reaches is reported as\n%q\nwant\n%q", test.why, got, test.unmoved)
		}
		got := registryDifferences(t, values, lent.Operations(), routing.SchemaSets{}, test.today)
		slices.Sort(got)
		if !slices.Equal(got, test.listed) {
			t.Errorf("%s in a type that a listed set reaches is reported as\n%q\nwant\n%q", test.why, got, test.listed)
		}
	}
}

// statedSession and statedRevision state what the old emitter's rawFieldSchemas state of two members
// of the project controller's body.
type (
	statedSession  struct{}
	statedRevision struct{}
	looseRevision  struct{}
)

func (statedSession) Schema(huma.Registry) *huma.Schema {
	one := 1
	return &huma.Schema{AnyOf: []*huma.Schema{{Type: huma.TypeString, MinLength: &one}, {Type: huma.TypeNull}}}
}

func (statedRevision) Schema(huma.Registry) *huma.Schema {
	none := 0.0
	return &huma.Schema{Type: huma.TypeInteger, Minimum: &none}
}

func (looseRevision) Schema(huma.Registry) *huma.Schema { return &huma.Schema{Type: huma.TypeInteger} }

type controllerInput[Revision any] struct {
	Session       statedSession   `json:"session" required:"true"`
	StatusSession json.RawMessage `json:"status_session"`
	Revision      Revision        `json:"revision"`
	Actor         *model.Actor    `json:"actor"`
}

func (controllerInput[Revision]) SchemaName() (string, reflect.Type) {
	return "ProjectControllerInput", reflect.TypeFor[controllerInput[Revision]]()
}

// TestAMemberThatItsTypeStatesIsHeldToTheBase moves a row whose body has members that
// rawFieldSchemas states, once with their form of today and once with another.
func TestAMemberThatItsTypeStatesIsHeldToTheBase(t *testing.T) {
	t.Parallel()
	var row apiRoute
	var rest []apiRoute
	for _, route := range openAPIRoutes(apiV2) {
		if route.Method+" "+route.Pattern == "PUT /api/v2/projects/{key}/controller" {
			row = route
		} else {
			rest = append(rest, route)
		}
	}
	if reflect.TypeOf(row.Body.Type) != reflect.TypeFor[projectControllerInput]() {
		t.Fatalf("the row's body is a %T", row.Body.Type)
	}
	base, err := renderV2OpenAPIDocument(openAPIRoutes(apiV2))
	if err != nil {
		t.Fatal(err)
	}
	kept, err := renderV2OpenAPIDocument(rest)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		why  string
		body any
		want []string
	}{
		{"their form of today", controllerInput[statedRevision]{}, nil},
		{"another form", controllerInput[looseRevision]{}, []string{
			"the schema ProjectControllerInput at ProjectControllerInput/properties/revision/minimum: 0 against absent"}},
	} {
		operation := movedFrom(row)
		operation.Facts.Body.Type = test.body
		head, err := humadoc.Join(kept, humaPartOf(t, 2, []StampedOperation{operation}), humadoc.Places())
		if err != nil {
			t.Errorf("%s: %v", test.why, err)
			continue
		}
		got, err := humadoc.Against(base, head, humadoc.Places())
		if err != nil || !slices.Equal(got, test.want) {
			t.Errorf("a row moved with its stated members in %s differs from the base in\n%q, %v\nwant\n%q", test.why, got, err, test.want)
		}
		if left := differencesFromToday(t, []routing.OperationFacts{operation.Facts}); len(left) > 0 {
			t.Errorf("a row moved with its stated members in %s is held to the old emitter, which cannot know them: %q", test.why, left)
		}
	}
}
