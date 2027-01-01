package api

import (
	"bytes"
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	validator "github.com/santhosh-tekuri/jsonschema/v6"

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
			schema := committedWireSchema(t, value)
			encoded, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			document, err := validator.UnmarshalJSON(bytes.NewReader(encoded))
			if err != nil {
				t.Fatal(err)
			}
			if err := schema.Validate(document); err != nil {
				t.Fatalf("%T marshals as %s, outside its committed schema: %v", value, encoded, err)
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
		{"close wait with nothing in flight and no next changes", CloseWaitView{}, `{"inFlight":[]}`},
		{"null slot state time", SlotView{}, `{"index":0,"admittedAt":"2026-12-29T06:00:00Z","since":null}`},
		{"worker rounds", PhaseView{}, `{"claim":{"session":"","state":"","pluginContract":0},"pass":1,"rounds":2}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			document, err := validator.UnmarshalJSON(strings.NewReader(tc.wire))
			if err != nil {
				t.Fatal(err)
			}
			if err := committedWireSchema(t, tc.value).Validate(document); err == nil {
				t.Fatalf("%T schema accepted impossible wire value %s", tc.value, tc.wire)
			}
		})
	}
}

func TestStateSchemaHooksAcceptClaimWordsAndStoredCompatibility(t *testing.T) {
	entry := entryNumber(claimWordsContract)
	schemas := map[reflect.Type]*validator.Schema{
		reflect.TypeFor[State]():         committedWireSchema(t, State{}),
		reflect.TypeFor[ObservedState](): committedWireSchema(t, ObservedState{}),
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

func committedWireSchema(t *testing.T, value any) *validator.Schema {
	t.Helper()
	typ := reflect.TypeOf(value)
	owner := path.Base(typ.PkgPath())
	definition := strings.ToUpper(owner[:1]) + owner[1:] + typ.Name()
	for _, name := range []string{"state", "observed-state", "state-message"} {
		encoded, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "schemas", "daemon-state", name+".schema.json"))
		if err != nil {
			t.Fatal(err)
		}
		document, err := validator.UnmarshalJSON(bytes.NewReader(encoded))
		if err != nil {
			t.Fatal(err)
		}
		if _, defined := document.(map[string]any)["definitions"].(map[string]any)[definition]; !defined {
			continue
		}
		compiler := validator.NewCompiler()
		if err := compiler.AddResource("schema.json", document); err != nil {
			t.Fatal(err)
		}
		compiled, err := compiler.Compile("schema.json#/definitions/" + definition)
		if err != nil {
			t.Fatal(err)
		}
		return compiled
	}
	t.Fatalf("no committed schema defines %s", definition)
	return nil
}
