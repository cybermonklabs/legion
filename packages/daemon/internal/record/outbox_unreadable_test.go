package record

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"reflect"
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
