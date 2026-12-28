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
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// TestTheRegistryKeepsTodaysSchemas builds the schema of every type that an /api/v2 row or a listed
// module's operation reads or answers, and compares it with the one that the old emitter writes. A
// type that a set of humadoc.Sets reaches is held to every difference that a client reads, but for a
// place that humadoc lists. The old emitter still writes every other type, so there only the pass's
// rules for null are held, over the members they touch.
func TestTheRegistryKeepsTodaysSchemas(t *testing.T) {
	t.Parallel()
	for _, difference := range differencesFromToday(t, humadoc.Sets()) {
		t.Error(difference)
	}
}

type loanedPaint struct {
	Lender *scratchops.Finish `json:"lender"`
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
	for _, difference := range differencesFromToday(t, append(humadoc.Sets(), scratchops.Operations, loans)) {
		t.Error(difference)
	}
}

// differencesFromToday is registryDifferences for the types of every /api/v2 row and of moved's
// operations, against the document that the old emitter writes for the rows and the operations.
func differencesFromToday(t *testing.T, moved []*routing.Set) []string {
	t.Helper()
	routes := openAPIRoutes(apiV2)
	var values []any
	for _, route := range routes {
		if route.columns {
			values = append(values, humadoctest.JSONValues(routing.OperationFacts{Body: route.Body, Answers: answerSetOf(route.shape())})...)
		}
	}
	if len(values) == 0 {
		t.Fatal("the table holds no /api/v2 row")
	}
	var facts []routing.OperationFacts
	var operations []StampedOperation
	for _, set := range moved {
		for _, each := range set.Operations() {
			if _, served := each.Registration(2); served {
				operation := StampedOperation{Facts: each}
				facts, operations, routes = append(facts, each), append(operations, operation), append(routes, operation.route(2))
			}
		}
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
	for _, name := range slices.Sorted(maps.Keys(built)) {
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
				if pointer != "/properties/write_recipients" && !slices.Contains(places, name+pointer) {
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

// ruledMembers are the members of the struct of that the pass's rules for null touch: a pointer, a
// map and an enum.
func ruledMembers(of reflect.Type, properties map[string]map[string]any) []string {
	ruled := map[string]bool{}
	if of != nil && of.Kind() == reflect.Struct {
		for _, field := range reflect.VisibleFields(of) {
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if name == "" {
				name = field.Name
			}
			if kind := field.Type.Kind(); kind == reflect.Pointer || kind == reflect.Map {
				ruled[name] = true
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
