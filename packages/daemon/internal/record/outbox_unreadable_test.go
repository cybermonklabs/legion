package record

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAnUnknownFieldThatNoCritNameNamesDecodes(t *testing.T) {
	t.Parallel()
	for kind, want := range OnePayloadOfEachKind("LEGION-208", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Run(string(kind), func(t *testing.T) {
			issue := fixtureIssue(kind)
			row, err := NewOutboxRow(issue, want, time.Time{})
			if err != nil { t.Fatal(err) }
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(row.Payload, &fields); err != nil { t.Fatal(err) }
			fields["probeKey"] = json.RawMessage(`1`)
			row.Payload, err = json.Marshal(fields)
			if err != nil { t.Fatal(err) }
			got, unreadable := DecodeOutboxPayload(row)
			if unreadable != nil || !reflect.DeepEqual(got, want) { t.Fatalf("decoded %#v, %v; want %#v", got, unreadable, want) }
		})
	}
}

func TestAnUnknownCritNameLeavesTheRowUnread(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct { kind OutboxKind; payload string; why UnreadableWhy }{
		{OutboxKindNotice, `{"kind":"phase-finished","crit":["probeKey"]}`, UnreadableCrit},
		{OutboxKindNotice, `{"kind":"phase-finished","crit":"probeKey"}`, UnreadableCrit},
		{OutboxKindNotice, `{"kind":"phase-finished","crit":null}`, UnreadableCrit},
		{OutboxKindNotice, `{"kind":"phase-finished","crit":[1]}`, UnreadableCrit},
		{OutboxKindNotice, `{"kind":"phase-finished","crit":["session"]}`, UnreadableCrit},
		{OutboxKindNotice, `{"kind":"phase-finished","Crit":1}`, ""},
		{OutboxKindNotice, `{"kind":"phase-finished","crit":[],"Crit":["future"]}`, ""},
		{OutboxKindNotice, `{"kind":"phase-finished","CRIT":1}`, ""},
		{OutboxKindNotice, `{"kind":"phase-finished","crit":1,"Crit":2}`, UnreadableCrit},
		{OutboxKindNotice, `{"kind":"phase-finished","Crit":2,"crit":1}`, UnreadableCrit},
		{OutboxKindNotice, `{"kind":"phase-finished","crit":[],"crit":1}`, UnreadableCrit},
		{OutboxKindNotice, `{"kind":"phase-finished","crit":1,"crit":[]}`, ""},
		{OutboxKindClaimRelease, `{"session":"ses-1","crit":["session"]}`, ""},
		{OutboxKindNotice, `{"kind":"phase-finished","crit":[]}`, ""},
		{OutboxKindClaimRelease, `{"SESSION":"ses-1"}`, ""},
	} {
		t.Run(tc.payload, func(t *testing.T) {
			_, got := DecodeOutboxPayload(OutboxRow{Kind:tc.kind, Issue:"LEGION-208", Payload:json.RawMessage(tc.payload)})
			if tc.why == "" { if got != nil { t.Fatalf("got %v, want readable", got) }; return }
			if got == nil || got.Why != tc.why { t.Fatalf("got %v, want %s", got, tc.why) }
		})
	}
}

func TestAnUnknownKindLeavesTheRowUnread(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct { kind OutboxKind; payload string; why UnreadableWhy }{
		{"probe_unknown_kind", `{}`, UnreadableKind},
		{OutboxKindNotice, `{"kind":5}`, UnreadableShape},
		{OutboxKindDispatchMessage, `{}`, UnreadableShape},
	} {
		_, got := DecodeOutboxPayload(OutboxRow{Kind:tc.kind, Payload:json.RawMessage(tc.payload)})
		if got == nil || got.Why != tc.why { t.Errorf("%s %s: got %v, want %s", tc.kind, tc.payload, got, tc.why) }
	}
}

func TestEveryCritNameNamesAKeyItsKindDeclares(t *testing.T) {
	t.Parallel()
	examples := OnePayloadOfEachKind("LEGION-208", time.Now().UTC())
	for kind, names := range CritNames {
		typ := reflect.TypeOf(examples[kind])
		if typ == nil { t.Errorf("no example for %s", kind); continue }
		for _, name := range names {
			found := false
			for field := range typ.Fields() { if strings.Split(field.Tag.Get("json"), ",")[0] == name { found = true } }
			if !found { t.Errorf("%s has no JSON key %s", kind, name) }
		}
	}
}

func TestAConflictWhyValueTheBuildDoesNotKnowLeavesTheRowUnread(t *testing.T) {
	t.Parallel()
	row := OutboxRow{Kind:OutboxKindMergeForward, Issue:"LEGION-208", Payload:json.RawMessage(`{"role":"implementer","step":"ask","head":"c0de","base":"main","phase":"implementing","pullRequest":42,"why":"probe-why"}`)}
	_, got := DecodeOutboxPayload(row)
	if got == nil || got.Why != UnreadableValue { t.Fatalf("got %v, want value refusal", got) }
}

func TestADesignGateStepTheBuildDoesNotKnowLeavesTheRowUnread(t *testing.T) {
	t.Parallel()
	row := OutboxRow{Kind:OutboxKindDesignGatesPublish, Issue:"LEGION-208", Payload:json.RawMessage(`{"issue":"LEGION-208","gates":[{"step":"spec","artifactId":"a"},{"step":"decisions","artifactId":"b"}]}`)}
	got, unreadable := DecodeOutboxPayload(row)
	if unreadable != nil { t.Fatal(unreadable) }
	gates := got.(DesignGatesPublish).Gates
	if len(gates) != 1 || gates[0].Step != DesignStepSpec { t.Fatalf("gates = %#v", gates) }
	row.Payload = json.RawMessage(`{"issue":"LEGION-208","gates":[{"step":"spec","artifactId":"a"},{"step":"probe-step","artifactId":"b"}]}`)
	_, unreadable = DecodeOutboxPayload(row)
	if unreadable == nil || unreadable.Why != UnreadableValue { t.Fatalf("got %v, want value refusal", unreadable) }
}

func fixtureIssue(kind OutboxKind) string {
	if kind == OutboxKindProjectControllerPublish { return "LEGION" }
	return "LEGION-208"
}

func TestOnePayloadOfEachKindCoversEveryKind(t *testing.T) {
	t.Parallel()
	examples := OnePayloadOfEachKind("LEGION-208", time.Now().UTC())
	for _, lane := range OutboxLanes() {
		for _, kind := range LaneKinds(lane) {
			payload, ok := examples[kind]
			if !ok { t.Errorf("%s has no example", kind); continue }
			if _, err := NewOutboxRow(fixtureIssue(kind), payload, time.Time{}); err != nil { t.Errorf("%s: %v", kind, err) }
		}
	}
}

func TestThisBuildWritesNoCrit(t *testing.T) {
	t.Parallel()
	for kind, payload := range OnePayloadOfEachKind("LEGION-208", time.Now().UTC()) {
		row, err := NewOutboxRow(fixtureIssue(kind), payload, time.Time{})
		if err != nil { t.Fatalf("%s: %v", kind, err) }
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(row.Payload, &fields); err != nil { t.Fatal(err) }
		if _, found := fields["crit"]; found { t.Errorf("%s writes crit", kind) }
	}
	writesCrit := func(text string) bool {
		lower := strings.ToLower(text)
		writes := strings.Contains(lower, "update outbox") || strings.Contains(lower, "jsonb_set(payload") || strings.Contains(lower, "payload ||") || strings.Contains(lower, "insert into outbox")
		return writes && (strings.Contains(lower, "'crit'") || strings.Contains(lower, "{crit"))
	}
	if !writesCrit("update outbox set payload = jsonb_set(payload, '{crit}', '[]')") ||
		writesCrit("update outbox set payload = jsonb_set(payload, '{count}', '1')") {
		t.Fatal("crit-write inventory does not distinguish the planted write from the control")
	}
	err := filepath.WalkDir("../..", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil { return walkErr }
		if entry.IsDir() {
			if path != "../.." && (entry.Name() == "testdata" || strings.HasPrefix(entry.Name(), ".")) { return filepath.SkipDir }
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") { return nil }
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil { return err }
		ast.Inspect(file, func(node ast.Node) bool {
			if expr, ok := node.(*ast.BinaryExpr); ok && expr.Op == token.ADD {
				if writesCrit(critSQLText(expr)) { t.Errorf("%s writes crit in outbox SQL", path); return false }
			}
			lit, ok := node.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING { return true }
			text, err := strconv.Unquote(lit.Value)
			if err == nil && writesCrit(text) { t.Errorf("%s writes crit in outbox SQL", path) }
			return true
		})
		return nil
	})
	if err != nil { t.Fatal(err) }
}

func critSQLText(expr ast.Expr) string {
	switch value := expr.(type) {
	case *ast.BinaryExpr:
		if value.Op == token.ADD { return critSQLText(value.X) + critSQLText(value.Y) }
	case *ast.ParenExpr:
		return critSQLText(value.X)
	case *ast.BasicLit:
		if value.Kind == token.STRING { text, _ := strconv.Unquote(value.Value); return text }
	}
	return " "
}

func TestEachPayloadMatchesJSONForExactCaseInput(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for kind, example := range OnePayloadOfEachKind("LEGION-208", at) {
		t.Run(string(kind), func(t *testing.T) {
			row, err := NewOutboxRow(fixtureIssue(kind), example, at)
			if err != nil { t.Fatal(err) }
			expected := reflect.New(reflect.TypeOf(example))
			if err := json.Unmarshal(row.Payload, expected.Interface()); err != nil { t.Fatal(err) }
			got, unreadable := DecodeOutboxPayload(row)
			if unreadable != nil || !reflect.DeepEqual(got, expected.Elem().Interface()) {
				t.Fatalf("decoded %#v, %v; encoding/json gives %#v", got, unreadable, expected.Elem().Interface())
			}
		})
	}
}

func TestOutboxKeysMatchExactlyAndTheLastDuplicateWins(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct { payload, session string }{
		{`{"SESSION":"ignored"}`, ""},
		{`{"session":"first","session":"last"}`, "last"},
		{`{"SESSION":"ignored","session":"kept"}`, "kept"},
		{`{"session":"kept","SESSION":"ignored"}`, "kept"},
	} {
		t.Run(tc.payload, func(t *testing.T) {
			got, unreadable := DecodeOutboxPayload(OutboxRow{Kind: OutboxKindClaimRelease, Payload: json.RawMessage(tc.payload)})
			if unreadable != nil || got != (ClaimRelease{Session: tc.session}) {
				t.Fatalf("decoded %#v, %v; want session %q", got, unreadable, tc.session)
			}
		})
	}
}

func TestTheLastExactKeyDeterminesTheFieldShape(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		payload string
		want UnreadableWhy
	}{
		{`{"session":1,"session":"last"}`, ""},
		{`{"session":"first","session":1}`, UnreadableShape},
	} {
		t.Run(tc.payload, func(t *testing.T) {
			got, unreadable := DecodeOutboxPayload(OutboxRow{Kind: OutboxKindClaimRelease, Payload: json.RawMessage(tc.payload)})
			if tc.want == "" {
				if unreadable != nil || got != (ClaimRelease{Session: "last"}) {
					t.Fatalf("decoded %#v, %v; want last session", got, unreadable)
				}
			} else if unreadable == nil || unreadable.Why != tc.want {
				t.Fatalf("decoded %#v, %v; want %s", got, unreadable, tc.want)
			}
		})
	}
}

func TestEmbeddedOutboxPayloadFieldsMatchJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		payload string
		target any
	}{
		{"step record", `{"rating":4,"rating_reason":"good","experiment":"a","variant":"b"}`, new(StepRecord)},
		{"plan record", `{"artifact_id":"doc","version":3}`, new(PlanRecord)},
		{"null embedded member", `{"rating":null}`, new(StepRecord)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := json.Unmarshal([]byte(tc.payload), tc.target); err != nil { t.Fatal(err) }
			got := reflect.New(reflect.TypeOf(tc.target).Elem())
			decoder := outboxJSONDecoder{decoder: json.NewDecoder(bytes.NewReader([]byte(tc.payload)))}
			if err := decoder.Decode(got.Interface()); err != nil { t.Fatal(err) }
			if !reflect.DeepEqual(got.Interface(), tc.target) {
				t.Fatalf("decoded %#v; encoding/json gives %#v", got.Interface(), tc.target)
			}
		})
	}
}

func TestOutboxPayloadEmbeddedFieldsAreKnown(t *testing.T) {
	t.Parallel()
	want := map[OutboxKind][]string{
		OutboxKindStepRecord: {"PlanRating", "StepExperiment"},
		OutboxKindPlanRecord: {"PlanDocument"},
	}
	for kind, example := range OnePayloadOfEachKind("LEGION-208", time.Now().UTC()) {
		typ := reflect.TypeOf(example)
		var embedded []string
		for i := range typ.NumField() {
			if field := typ.Field(i); field.Anonymous { embedded = append(embedded, field.Name) }
		}
		if !slices.Equal(embedded, want[kind]) {
			t.Errorf("%s embeds %v; want %v", kind, embedded, want[kind])
		}
		seen := make(map[string]bool)
		for _, field := range payloadFields(typ).fields {
			if seen[field.name] { t.Errorf("%s declares duplicate JSON field %q", kind, field.name) }
			seen[field.name] = true
		}
	}
}
