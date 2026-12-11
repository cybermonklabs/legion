package record

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func TestAnUnknownFieldThatNoCritNameNamesDecodes(t *testing.T) {
	t.Parallel()
	for kind, payload := range OnePayloadOfEachKind("LEGION-208", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Run(string(kind), func(t *testing.T) {
			row, err := NewOutboxRow("LEGION-208", payload, time.Time{})
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(row.Payload, &fields); err != nil {
				t.Fatal(err)
			}
			fields["probeKey"] = json.RawMessage(`1`)
			row.Payload, err = json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			got, unreadable := DecodeOutboxPayload(row)
			if unreadable != nil {
				t.Fatalf("unreadable: %v", unreadable)
			}
			if !reflect.DeepEqual(got, payload) {
				t.Fatalf("decoded %#v, want %#v", got, payload)
			}
		})
	}
}

func TestAnUnknownCritNameLeavesTheRowUnread(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		kind    OutboxKind
		payload string
		want    UnreadableWhy
	}{
		{"unknown", OutboxKindNotice, `{"kind":"tick","crit":["probeKey"]}`, UnreadableCrit},
		{"scalar", OutboxKindNotice, `{"kind":"tick","crit":"probeKey"}`, UnreadableCrit},
		{"null", OutboxKindNotice, `{"kind":"tick","crit":null}`, UnreadableCrit},
		{"number", OutboxKindNotice, `{"kind":"tick","crit":[1]}`, UnreadableCrit},
		{"wrong-kind", OutboxKindNotice, `{"kind":"tick","crit":["session"]}`, UnreadableCrit},
		{"known", OutboxKindClaimRelease, `{"session":"ses-1","crit":["session"]}`, ""},
		{"empty", OutboxKindNotice, `{"kind":"phase-finished","role":"tester","phase":"testing","summary":"Tests passed","verdict":"pass","version":4,"crit":[]}`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, unreadable := DecodeOutboxPayload(OutboxRow{Issue: "LEGION-208", Kind: tc.kind, Payload: []byte(tc.payload)})
			if tc.want == "" {
				if unreadable != nil {
					t.Fatalf("unexpected refusal: %v", unreadable)
				}
				return
			}
			if unreadable == nil || unreadable.Why != tc.want {
				t.Fatalf("refusal = %v, want %s", unreadable, tc.want)
			}
		})
	}
}

func TestAnUnknownKindLeavesTheRowUnread(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind    OutboxKind
		payload string
		why     UnreadableWhy
	}{
		{"probe_unknown_kind", `{}`, UnreadableKind},
		{OutboxKindNotice, `{"kind":5}`, UnreadableShape},
		{OutboxKindDispatchMessage, `{}`, UnreadableShape},
	} {
		_, unreadable := DecodeOutboxPayload(OutboxRow{Issue: "LEGION-208", Kind: tc.kind, Payload: []byte(tc.payload)})
		if unreadable == nil || unreadable.Why != tc.why {
			t.Errorf("%s: refusal = %v, want %s", tc.kind, unreadable, tc.why)
		}
	}
}

func TestEveryCritNameNamesAKeyItsKindDeclares(t *testing.T) {
	t.Parallel()
	examples := OnePayloadOfEachKind("LEGION-208", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	for kind, names := range CritNames {
		typ := reflect.TypeOf(examples[kind])
		if typ == nil {
			t.Errorf("%s has no example", kind)
			continue
		}
		for _, name := range names {
			found := false
			for field := range typ.Fields() {
				tag := field.Tag.Get("json")
				if tag == name || len(tag) > len(name) && tag[:len(name)+1] == name+"," {
					found = true
				}
			}
			if !found {
				t.Errorf("%s: crit name %q is not a field of %v", kind, name, typ)
			}
		}
	}
}

func TestOnePayloadOfEachKindCoversEveryKind(t *testing.T) {
	t.Parallel()
	examples := OnePayloadOfEachKind("LEGION-208", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	for _, lane := range OutboxLanes() {
		for _, kind := range LaneKinds(lane) {
			payload, ok := examples[kind]
			if !ok {
				t.Errorf("missing %s", kind)
				continue
			}
			if _, err := NewOutboxRow("LEGION-208", payload, time.Time{}); err != nil {
				t.Errorf("%s: %v", kind, err)
			}
		}
	}
}

func TestAConflictWhyValueTheBuildDoesNotKnowLeavesTheRowUnread(t *testing.T) {
	t.Parallel()
	example := OnePayloadOfEachKind("LEGION-208", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))[OutboxKindMergeForward]
	row, err := NewOutboxRow("LEGION-208", example, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(row.Payload, &fields); err != nil {
		t.Fatal(err)
	}
	fields["why"] = json.RawMessage(`"probe-why"`)
	row.Payload, err = json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	_, unreadable := DecodeOutboxPayload(row)
	if unreadable == nil || unreadable.Why != UnreadableValue {
		t.Fatalf("refusal = %v, want value", unreadable)
	}
}

func TestADesignGateStepTheBuildDoesNotKnowLeavesTheRowUnread(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		step     DesignStep
		readable bool
	}{
		{"decisions", true}, {"probe-step", false},
	} {
		payload := DesignGatesPublish{Issue: "LEGION-208", Gates: []DesignGateDocument{
			{Step: DesignStepSpec, ArtifactID: "artifact-208", Holds: new(true)},
			{Step: tc.step, ArtifactID: "artifact-209", Holds: new(true)},
		}}
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		decoded, unreadable := DecodeOutboxPayload(OutboxRow{Issue: "LEGION-208", Kind: OutboxKindDesignGatesPublish, Payload: data})
		if tc.readable {
			if unreadable != nil {
				t.Fatalf("%s: %v", tc.step, unreadable)
			}
			got := decoded.(DesignGatesPublish)
			if len(got.Gates) != 1 || got.Gates[0].Step != DesignStepSpec {
				t.Fatalf("gates = %#v", got.Gates)
			}
		} else if unreadable == nil || unreadable.Why != UnreadableValue {
			t.Fatalf("%s: refusal = %v, want value", tc.step, unreadable)
		}
	}
}
