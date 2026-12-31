package statecontract

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	validator "github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/swaggest/jsonschema-go"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/apifixture"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/stateevent"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestStateContractCoversCustomMarshalers(t *testing.T) {
	marshaler := reflect.TypeFor[json.Marshaler]()
	preparer := reflect.TypeFor[jsonschema.Preparer]()
	rawExposer := reflect.TypeFor[jsonschema.RawExposer]()
	seen := map[reflect.Type]bool{}
	var visit func(reflect.Type, string)
	visit = func(typ reflect.Type, path string) {
		for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array || typ.Kind() == reflect.Map {
			if typ == reflect.TypeFor[json.RawMessage]() {
				return
			}
			typ = typ.Elem()
		}
		if typ == reflect.TypeFor[time.Time]() || seen[typ] {
			return
		}
		seen[typ] = true
		implements := func(contract reflect.Type) bool {
			return typ.Implements(contract) || reflect.PointerTo(typ).Implements(contract)
		}
		if implements(marshaler) && !implements(preparer) && !implements(rawExposer) {
			t.Errorf("%s (%s) custom-marshals JSON without a Preparer or RawExposer", path, typ)
		}
		if typ.Kind() != reflect.Struct {
			return
		}
		for index := range typ.NumField() {
			field := typ.Field(index)
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if field.PkgPath != "" || name == "-" {
				continue
			}
			if name == "" {
				name = field.Name
			}
			visit(field.Type, path+"/"+name)
		}
	}
	visit(reflect.TypeFor[api.State](), "state")
	visit(reflect.TypeFor[api.ObservedState](), "observed-state")
	visit(reflect.TypeFor[stateevent.Event](), "state-message/events")
	visit(reflect.TypeFor[api.Settings](), "state-message/events/settings")
	visit(reflect.TypeFor[record.AdmissionBlock](), "state-message/events/admission")
}

func TestRenderedSchemasAcceptEveryProducerGolden(t *testing.T) {
	schemas := compiledArtifacts(t)
	for _, name := range []string{"state.json", "state-paused.json", "state-stage3.json", "state-operator-claim.json",
		"state-last-pause.json", "state-controller-claim.json", "state-tasks.json"} {
		validate(t, schemas["state.schema.json"], name, readFixture(t, name))
	}
	narrowed := readFixture(t, "state-narrowed-repositories.json")
	var state map[string]json.RawMessage
	if err := json.Unmarshal(narrowed, &state); err != nil {
		t.Fatal(err)
	}
	var contract map[string]json.RawMessage
	if err := json.Unmarshal(state["contract"], &contract); err != nil {
		t.Fatal(err)
	}
	if contract == nil || contract["caller"] == nil || contract["daemon"] != nil {
		t.Fatal("the narrowed repository golden must retain caller and scrub only the daemon contract mark")
	}
	mark, err := json.Marshal(api.DaemonAPIVersion())
	if err != nil {
		t.Fatal(err)
	}
	contract["daemon"] = mark
	if state["contract"], err = json.Marshal(contract); err != nil {
		t.Fatal(err)
	}
	if narrowed, err = json.Marshal(state); err != nil {
		t.Fatal(err)
	}
	validate(t, schemas["state.schema.json"], "state-narrowed-repositories.json with its scrubbed daemon mark restored", narrowed)
	validate(t, schemas["observed-state.schema.json"], "observed-state.json", readFixture(t, "observed-state.json"))
	for _, step := range stateEventSteps(t) {
		validate(t, schemas["state.schema.json"], step.Name+"/state", step.State)
		for _, message := range step.Messages {
			validate(t, schemas["state-message.schema.json"], step.Name+"/message", []byte(message.Payload))
		}
	}
}

func TestRenderedSchemasPreserveNullableRankUnread(t *testing.T) {
	schema := compiledArtifacts(t)["observed-state.schema.json"]
	for _, unread := range []*record.RankUnread{nil, {Reason: "unread", Since: time.Date(2026, 11, 18, 16, 0, 0, 0, time.UTC)}} {
		state := api.ObservedState{Admission: api.Admission{Rank: &record.AdmissionRank{Unread: unread}}}
		body, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		validate(t, schema, "observed-state rank unread", body)
		var document map[string]any
		if err := json.Unmarshal(body, &document); err != nil {
			t.Fatal(err)
		}
		rank := document["admission"].(map[string]any)["rank"].(map[string]any)
		for _, invalid := range []any{map[string]any{}, "unread"} {
			rank["unread"] = invalid
			if err := schema.Validate(document); err == nil {
				t.Fatalf("unread accepted %v, want null or a complete RankUnread object", invalid)
			}
		}
	}
}

func TestRenderedSchemasRequireBothContractMarks(t *testing.T) {
	schema := compiledArtifacts(t)["state.schema.json"]
	var state map[string]any
	if err := json.Unmarshal(readFixture(t, "state.json"), &state); err != nil {
		t.Fatal(err)
	}
	contract := map[string]any{"daemon": api.DaemonAPIVersion(), "caller": api.DaemonAPIVersion()}
	state["contract"] = contract
	if err := schema.Validate(state); err != nil {
		t.Fatalf("complete contract marks: %v", err)
	}
	delete(contract, "daemon")
	if err := schema.Validate(state); err == nil || !strings.Contains(err.Error(), "daemon") {
		t.Fatalf("contract without daemon: %v, want a missing-daemon refusal", err)
	}
}

func TestRenderedSchemasRejectDriftFromProducerGoldens(t *testing.T) {
	schemas := compiledArtifacts(t)
	observed := readFixture(t, "observed-state.json")
	for _, tc := range []struct {
		name   string
		schema string
		body   []byte
		drift  func(map[string]any) bool
		names  string
	}{
		{"added issue member", "observed-state.schema.json", observed, func(body map[string]any) bool {
			for _, issue := range body["issues"].(map[string]any) {
				issue.(map[string]any)["extra"] = true
				return true
			}
			return false
		}, "extra"},
		{"renamed admission member", "state.schema.json", readFixture(t, "state.json"), func(body map[string]any) bool {
			admission := body["admission"].(map[string]any)
			admission["waitingLineKeys"] = admission["waiting"]
			delete(admission, "waiting")
			return true
		}, "waiting"},
		{"added message member", "state-message.schema.json", messageWith(t, anyEvent), func(body map[string]any) bool {
			body["extra"] = 1
			return true
		}, "extra"},
		{"added event member", "state-message.schema.json", messageWith(t, anyEvent), func(body map[string]any) bool {
			firstEvent(body, anyEvent)["extra"] = 1
			return true
		}, "extra"},
		{"mistyped slot value", "state-message.schema.json", messageWith(t, slotChange), func(body map[string]any) bool {
			changeOf(firstEvent(body, slotChange), stateevent.FieldSlot)["new"] = "three"
			return true
		}, "new"},
		{"boot without settings", "state-message.schema.json", messageWith(t, kindIs("boot")), func(body map[string]any) bool {
			delete(firstEvent(body, kindIs("boot")), "settings")
			return true
		}, "settings"},
		{"admission without its rank", "state-message.schema.json", messageWith(t, kindIs("admission")), func(body map[string]any) bool {
			delete(firstEvent(body, kindIs("admission"))["admission"].(map[string]any), "rank")
			return true
		}, "rank"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body map[string]any
			if err := json.Unmarshal(tc.body, &body); err != nil {
				t.Fatal(err)
			}
			if !tc.drift(body) {
				t.Fatal("the fixture holds nothing to drift")
			}
			encoded, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			document, err := validator.UnmarshalJSON(bytes.NewReader(encoded))
			if err != nil {
				t.Fatal(err)
			}
			err = schemas[tc.schema].Validate(document)
			if err == nil {
				t.Fatalf("%s accepted the drifted body %s", tc.schema, encoded)
			}
			if !strings.Contains(err.Error(), tc.names) {
				t.Fatalf("refusal = %v, want it to name %q", err, tc.names)
			}
		})
	}
}

func TestRenderIsDeterministicAndDeclaresEveryStateField(t *testing.T) {
	first, err := Render()
	if err != nil {
		t.Fatal(err)
	}
	second, err := Render()
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != len(second) {
		t.Fatalf("two renders returned %d and %d artifacts", len(first), len(second))
	}
	var paths []string
	for i, artifact := range first {
		paths = append(paths, artifact.Path)
		if artifact.Path != second[i].Path || !bytes.Equal(artifact.Bytes, second[i].Bytes) {
			t.Errorf("%s differs between two renders", artifact.Path)
		}
	}
	if want := []string{"observed-state.schema.json", "state-message.schema.json", "state.schema.json"}; !slices.Equal(paths, want) {
		t.Fatalf("artifacts = %v, want %v", paths, want)
	}
	schemas := compiledArtifacts(t)
	for _, field := range append(slices.Clone(stateevent.Fields), stateevent.FieldInTurn) {
		identity := ""
		if field == stateevent.FieldClaim || field == stateevent.FieldInTurn {
			identity = `,"role":"implementer"`
		} else if field == stateevent.FieldDesignGate {
			identity = `,"step":"spec"`
		}
		body := `{"project":"LEGION","run":"run","stateId":"store","firstSeq":1,"seq":1,"at":"2026-11-18T16:00:00.000001Z",` +
			`"events":[{"seq":1,"kind":"change","issue":"LEGION-1","changes":[{"field":"` + string(field) + `"` + identity + `,"old":{},"new":{}}]}]}`
		document, err := validator.UnmarshalJSON(strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if err := schemas["state-message.schema.json"].Validate(document); err == nil {
			t.Errorf("the message schema leaves the %s field's values untyped", field)
		}
	}
}

func TestRenderedMessageSchemaDescribesPublishedClaimChanges(t *testing.T) {
	schema := compiledArtifacts(t)["state-message.schema.json"]
	for _, tc := range []struct {
		name string
		old  string
		new  string
	}{
		{"no published move", `"ready"`, `"idle"`},
		{"claim words", `"launching"`, `"ready"`},
		{"turn ends", `"working"`, `"idle"`},
		{"first claim", `null`, `"queued"`},
		{"claim fails", `"registered"`, `"failed"`},
		{"removed claim", `"working"`, `null`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changes, err := api.StateChangesAt([]stateevent.FieldChange{{
				Field: stateevent.FieldClaim, Role: claim.RoleImplementer,
				Old: json.RawMessage(tc.old), New: json.RawMessage(tc.new),
			}}, api.DaemonAPIVersion())
			if err != nil {
				t.Fatal(err)
			}
			body := publishedChangeMessage(t, changes)
			validate(t, schema, tc.name, body)
			var message map[string]any
			if err := json.Unmarshal(body, &message); err != nil {
				t.Fatal(err)
			}
			event := firstEvent(message, anyEvent)
			for _, member := range []string{"issue", "changes"} {
				original := event[member]
				delete(event, member)
				if err := schema.Validate(message); err == nil {
					t.Errorf("change without %s was accepted", member)
				}
				event[member] = original
			}
			original := event["changes"]
			event["changes"] = nil
			if err := schema.Validate(message); err == nil {
				t.Error("change with null changes was accepted")
			}
			event["changes"] = original
			published, ok := event["changes"].([]any)
			if !ok {
				t.Fatalf("published changes = %#v, want a JSON array even when no claim word moved", event["changes"])
			}
			for _, raw := range published {
				change := raw.(map[string]any)
				role := change["role"]
				delete(change, "role")
				if err := schema.Validate(message); err == nil {
					t.Errorf("%s change without its role was accepted", change["field"])
				}
				change["role"] = role
				invalidValues := []any{false, float64(1), map[string]any{}}
				if change["field"] == string(stateevent.FieldInTurn) {
					invalidValues = []any{"false", float64(1), map[string]any{}}
				}
				for _, invalid := range invalidValues {
					for _, member := range []string{"old", "new"} {
						original := change[member]
						change[member] = invalid
						if err := schema.Validate(message); err == nil {
							t.Errorf("%s change accepted %s = %#v", change["field"], member, invalid)
						}
						change[member] = original
					}
				}
				change["step"] = "spec"
				if err := schema.Validate(message); err == nil {
					t.Errorf("%s change with a step was accepted", change["field"])
				}
				delete(change, "step")
			}
		})
	}
}

func TestRenderedMessageSchemaPreservesStoredClaimCompatibility(t *testing.T) {
	schema := compiledArtifacts(t)["state-message.schema.json"]
	validate(t, schema, "legacy stored claim", publishedChangeMessage(t, []stateevent.FieldChange{{
		Field: stateevent.FieldClaim, Role: claim.RoleImplementer,
		Old: json.RawMessage(`"ready"`), New: json.RawMessage(`"working"`),
	}}))
}

func TestRenderedStateSchemasAcceptCurrentClaimViews(t *testing.T) {
	schemas := compiledArtifacts(t)
	for _, stored := range supervise.States() {
		t.Run(string(stored), func(t *testing.T) {
			view := api.ClaimViewOf(supervise.Claim{State: stored})
			state := api.State{Issues: map[string]api.Issue{"LEGION-1": {
				Key: "LEGION-1", Architect: &view,
				Workers: map[claim.Role]api.PhaseView{claim.RoleImplementer: {Claim: view}},
			}}}
			observed := api.ObservedState{Issues: map[string]api.ObservedIssue{"LEGION-1": {
				Key: "LEGION-1", Architect: &api.ObservedClaim{State: view.State, InTurn: view.InTurn},
				Workers: map[claim.Role]api.ObservedWorker{claim.RoleImplementer: {Claim: api.ObservedClaim{State: view.State, InTurn: view.InTurn}}},
			}}}
			for _, tc := range []struct {
				name  string
				value any
			}{{"state.schema.json", state}, {"observed-state.schema.json", observed}} {
				body, err := json.Marshal(tc.value)
				if err != nil {
					t.Fatal(err)
				}
				validate(t, schemas[tc.name], tc.name, body)
				var document map[string]any
				if err := json.Unmarshal(body, &document); err != nil {
					t.Fatal(err)
				}
				architect := document["issues"].(map[string]any)["LEGION-1"].(map[string]any)["architect"].(map[string]any)
				architect["inTurn"] = "true"
				if err := schemas[tc.name].Validate(document); err == nil {
					t.Errorf("%s accepted a string inTurn", tc.name)
				}
			}
		})
	}
}

func publishedChangeMessage(t *testing.T, changes []stateevent.FieldChange) []byte {
	t.Helper()
	event, err := json.Marshal(stateevent.Event{Seq: 1, Kind: "change", Issue: "LEGION-1", Changes: changes})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(stateevent.Message{
		Project: "LEGION", Run: "run", StateID: "store", FirstSeq: 1, Seq: 1,
		At: "2026-11-18T16:00:00.000001Z", Events: []json.RawMessage{event},
	})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

type goldenStep struct {
	Name     string          `json:"name"`
	State    json.RawMessage `json:"state"`
	Messages []struct {
		Payload string `json:"payload"`
	} `json:"messages"`
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(apifixture.Path(name))
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func stateEventSteps(t *testing.T) []goldenStep {
	t.Helper()
	var golden struct {
		Steps []goldenStep `json:"steps"`
	}
	if err := json.Unmarshal(readFixture(t, "state-events.json"), &golden); err != nil {
		t.Fatal(err)
	}
	if len(golden.Steps) == 0 {
		t.Fatal("state-events.json holds no step")
	}
	return golden.Steps
}

func compiledArtifacts(t *testing.T) map[string]*validator.Schema {
	t.Helper()
	artifacts, err := Render()
	if err != nil {
		t.Fatal(err)
	}
	compiler := validator.NewCompiler()
	compiler.AssertFormat()
	for _, artifact := range artifacts {
		document, err := validator.UnmarshalJSON(bytes.NewReader(artifact.Bytes))
		if err != nil {
			t.Fatalf("%s: %v", artifact.Path, err)
		}
		if err := compiler.AddResource(artifact.Path, document); err != nil {
			t.Fatalf("%s: %v", artifact.Path, err)
		}
	}
	schemas := map[string]*validator.Schema{}
	for _, artifact := range artifacts {
		if schemas[artifact.Path], err = compiler.Compile(artifact.Path); err != nil {
			t.Fatalf("%s: %v", artifact.Path, err)
		}
	}
	return schemas
}

func validate(t *testing.T, schema *validator.Schema, name string, body []byte) {
	t.Helper()
	document, err := validator.UnmarshalJSON(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if err := schema.Validate(document); err != nil {
		t.Errorf("%s: %v", name, err)
	}
}

func anyEvent(map[string]any) bool { return true }

func kindIs(kind string) func(map[string]any) bool {
	return func(event map[string]any) bool { return event["kind"] == kind }
}

func slotChange(event map[string]any) bool { return changeOf(event, stateevent.FieldSlot) != nil }

func changeOf(event map[string]any, field stateevent.Field) map[string]any {
	changes, _ := event["changes"].([]any)
	for _, change := range changes {
		if change := change.(map[string]any); change["field"] == string(field) {
			return change
		}
	}
	return nil
}

func firstEvent(message map[string]any, match func(map[string]any) bool) map[string]any {
	for _, event := range message["events"].([]any) {
		if event := event.(map[string]any); match(event) {
			return event
		}
	}
	return nil
}

func messageWith(t *testing.T, match func(map[string]any) bool) []byte {
	t.Helper()
	for _, step := range stateEventSteps(t) {
		for _, message := range step.Messages {
			var body map[string]any
			if err := json.Unmarshal([]byte(message.Payload), &body); err != nil {
				t.Fatal(err)
			}
			if firstEvent(body, match) != nil {
				return []byte(message.Payload)
			}
		}
	}
	t.Fatal("state-events.json holds no message with the wanted event")
	return nil
}
