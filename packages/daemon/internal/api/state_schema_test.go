package api

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	validator "github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/swaggest/jsonschema-go"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestStateSchemaHooksDescribeActualMarshalVariants(t *testing.T) {
	for _, value := range []any{
		State{}, State{intakeGiveUpsHidden: true},
		ObservedState{}, IntakeGiveUpsView{}, Issue{},
		Admission{},
		RepositoriesView{}, RepositoriesView{narrowed: true},
		TaskCountsView{}, TaskCountsView{roundsShown: true},
		PhaseView{}, PhaseView{roundsShown: true},
		PullRequestView{}, SetPullRequestView{},
		Issue{CloseWait: &CloseWaitView{InFlight: []CloseWaitHeadView{{}}}},
		Issue{CloseWait: &CloseWaitView{InFlight: []CloseWaitHeadView{{}}}, pullRequestsForCaller: true},
		WaitingLineView{}, WaitingLineView{LegacyRootRank: "rank", showRootRank: true},
		CheckView{},
		Settings{}, Settings{reviewRoundCapShown: true}, Settings{blockerMergeEndsWaitShown: true},
		PriorityView(record.NoPriority), PriorityView(record.P0), PriorityView(record.P3),
		record.AdmissionBlock{}, record.AdmissionRank{}, record.BlockedIssue{},
		StartWaitView{Role: claim.RoleImplementer, Token: "claim"}, StartWaitView{Role: claim.RoleImplementer, asRole: true},
	} {
		t.Run(reflect.TypeOf(value).String(), func(t *testing.T) {
			schema := reflectedWireSchema(t, value)
			encoded, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			document, err := validator.UnmarshalJSON(bytes.NewReader(encoded))
			if err != nil {
				t.Fatal(err)
			}
			if err := schema.Validate(document); err != nil {
				t.Fatalf("%T marshals as %s, outside its reflected schema: %v", value, encoded, err)
			}
		})
	}
}

func TestStateSchemaHooksRejectImpossibleCustomWireValues(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value any
		wire  string
	}{
		{"null blocked links", record.BlockedIssue{}, `{"issue":"LEGION-1","blockedBy":null}`},
		{"null rank order", record.AdmissionRank{}, `{"order":null,"readAt":null,"unread":null}`},
		{"unlisted priority", PriorityView(record.P0), `4`},
		{"fractional priority", PriorityView(record.P0), `0.5`},
		{"start wait extra field", StartWaitView{}, `{"role":"implementer","token":"claim","extra":true}`},
		{"start wait missing token", StartWaitView{}, `{"role":"implementer"}`},
		{"task rounds", TaskCountsView{}, `{"pass":1,"rounds":2}`},
		{"close wait with its checks and no next changes", CloseWaitView{}, `{"checks":[]}`},
		{"worker rounds", PhaseView{}, `{"claim":{"session":"","state":"","pluginContract":0},"pass":1,"rounds":2}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			document, err := validator.UnmarshalJSON(strings.NewReader(tc.wire))
			if err != nil {
				t.Fatal(err)
			}
			if err := reflectedWireSchema(t, tc.value).Validate(document); err == nil {
				t.Fatalf("%T schema accepted impossible wire value %s", tc.value, tc.wire)
			}
		})
	}
}

func TestStateSchemaHooksAcceptClaimWordsAndStoredCompatibility(t *testing.T) {
	entry := entryNumber(claimWordsContract)
	schemas := map[reflect.Type]*validator.Schema{
		reflect.TypeFor[State]():         reflectedWireSchema(t, State{}),
		reflect.TypeFor[ObservedState](): reflectedWireSchema(t, ObservedState{}),
	}
	for _, stored := range supervise.States() {
		t.Run(string(stored), func(t *testing.T) {
			for _, contract := range []int{entry - 1, entry, DaemonAPIVersion()} {
				state := claimWordsState(stored)
				for _, value := range []any{stateFor(state, contract, contract, nil), observedFor(state, contract, contract)} {
					body, err := json.Marshal(value)
					if err != nil {
						t.Fatal(err)
					}
					document, err := validator.UnmarshalJSON(bytes.NewReader(body))
					if err != nil {
						t.Fatal(err)
					}
					if err := schemas[reflect.TypeOf(value)].Validate(document); err != nil {
						t.Errorf("contract %d, %T marshals as %s: %v", contract, value, body, err)
					}
				}
			}
		})
	}
}

func reflectedWireSchema(t *testing.T, value any) *validator.Schema {
	t.Helper()
	reflector := jsonschema.Reflector{}
	schema, err := reflector.Reflect(value, jsonschema.ProcessWithoutTags, func(context *jsonschema.ReflectContext) {
		context.EnvelopNullability = true
	}, jsonschema.InterceptProp(func(params jsonschema.InterceptPropParams) error {
		if !params.Processed || strings.Contains(params.Field.Tag.Get("json"), ",omitempty") ||
			strings.Contains(params.Field.Tag.Get("json"), ",omitzero") {
			return nil
		}
		if !slices.Contains(params.ParentSchema.Required, params.Name) {
			params.ParentSchema.Required = append(params.ParentSchema.Required, params.Name)
		}
		if slices.ContainsFunc(params.PropertySchema.AnyOf, func(arm jsonschema.SchemaOrBool) bool {
			return arm.TypeObject != nil && arm.TypeObject.HasType(jsonschema.Null)
		}) {
			params.PropertySchema.Type = nil
		}
		return nil
	}), jsonschema.InterceptSchema(func(params jsonschema.InterceptSchemaParams) (bool, error) {
		if params.Processed && params.Schema.HasType(jsonschema.Object) {
			typ := params.Value.Type()
			for typ.Kind() == reflect.Pointer {
				typ = typ.Elem()
			}
			if typ.Kind() == reflect.Struct {
				params.Schema.WithAdditionalProperties(jsonschema.SchemaOrBool{TypeBoolean: new(false)})
			}
		}
		return false, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(schema)
	if err != nil {
		t.Fatal(err)
	}
	document, err := validator.UnmarshalJSON(bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	compiler := validator.NewCompiler()
	if err := compiler.AddResource("schema.json", document); err != nil {
		t.Fatal(err)
	}
	compiled, err := compiler.Compile("schema.json")
	if err != nil {
		t.Fatal(err)
	}
	return compiled
}
