package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// publicToken is a credential of a known shape, built from pieces so no line holds it whole.
var publicToken = "xo" + "xb-fixture!"

func publicIdentity(fraction time.Duration) ProjectionIdentity {
	return ProjectionIdentity{
		SourceGeneration: [16]byte{0x12, 0x34, 0x56, 0x78, 0x9a, 0xbc, 0xde, 0xf0, 0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef},
		AuditID:          9007199254740993,
		At:               time.Date(2026, 1, 2, 3, 4, 5, int(fraction), time.FixedZone("UTC+1", 3600)),
	}
}

func publicFrozen(fraction time.Duration) time.Time {
	return time.Date(2026, 3, 4, 5, 6, 7, int(fraction), time.FixedZone("UTC-5", -5*3600))
}

// publicFullFixture holds every member: each column, every facts member and a grant.used detail.
func publicFullFixture() map[ProjectionSegment]json.RawMessage {
	facts := `{"session":{"kind":"pod","session_id":"sess-1","runtime_id":"pod-uid-1"},"person":"ada@example.com",` +
		`"service":"example-service","claimed_service":"claimed-service",` +
		`"secrets":[{"name":"ZEBRA_KEY","decision":"approval"},{"name":"ALPHA_KEY","decision":"automatic"}],` +
		`"state":"granted","approver":"ada@example.com","decided_by":"ada@example.com","lifetime_seconds":3600,` +
		`"reason":"ship <it> & ` + publicToken + `","detail":"approved ` + publicToken + `"}`
	detail := `{"names":["ALPHA_KEY"],"reason":"use ` + publicToken + `","airlock":true,` +
		`"command":["git","push",null,"` + publicToken + `"],"call_reason":"why"}`
	return map[ProjectionSegment]json.RawMessage{
		SegmentXactID:       json.RawMessage(`"18446744073709551615"`),
		SegmentKind:         json.RawMessage(`"grant.used"`),
		SegmentEnrollmentID: json.RawMessage(`"11111111-1111-4111-8111-111111111111"`),
		SegmentRequestID:    json.RawMessage(`"22222222-2222-4222-8222-222222222222"`),
		SegmentGrantID:      json.RawMessage(`"33333333-3333-4333-8333-333333333333"`),
		SegmentActor:        json.RawMessage(`"session:11111111-1111-4111-8111-111111111111"`),
		SegmentDetail:       json.RawMessage(detail),
		SegmentFacts:        json.RawMessage(facts),
	}
}

// publicFullGolden is publicFullFixture's event, %[1]s each timestamp's fraction.
const publicFullGolden = `{"id":9007199254740993,"at":"2026-01-02T02:04:05%[1]sZ","kind":"grant.used",` +
	`"actor":"session:11111111-1111-4111-8111-111111111111","enrollment_id":"11111111-1111-4111-8111-111111111111",` +
	`"request_id":"22222222-2222-4222-8222-222222222222","grant_id":"33333333-3333-4333-8333-333333333333",` +
	`"source_generation":"12345678-9abc-def0-0123-456789abcdef","state":"granted","detail":"approved [redacted]!",` +
	`"person":"ada@example.com","reason":"ship \u003cit\u003e \u0026 [redacted]!",` +
	`"secrets":[{"name":"ZEBRA_KEY","decision":"approval"},{"name":"ALPHA_KEY","decision":"automatic"}],` +
	`"service":"example-service","session":{"kind":"pod","runtime_id":"pod-uid-1","session_id":"sess-1"},` +
	`"approver":"ada@example.com","decided_by":"ada@example.com","claimed_service":"claimed-service",` +
	`"lifetime_seconds":3600,"facts_frozen_at":"2026-03-04T10:06:07%[1]sZ",` +
	`"raw":{"names":["ALPHA_KEY"],"reason":"use [redacted]!","airlock":true,"command":["git","push","","[redacted]!"],"call_reason":"why"}}`

// publicStream reads one public event from source in windows of window bytes, the first of first
// bytes where first > 0.
func publicStream(t *testing.T, source ProjectionSpanSource, identity ProjectionIdentity, frozen time.Time, window, first int) []byte {
	t.Helper()
	p, err := NewPublicEvent(PublicEventVersion1, identity, frozen, source)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	buf := make([]byte, max(window, first))
	for calls := 0; ; calls++ {
		budget := window
		if calls == 0 && first > 0 {
			budget = first
		}
		n, done, err := p.Window(context.Background(), buf[:budget])
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 && !done {
			t.Fatal("a window made no progress")
		}
		out.Write(buf[:n])
		if done {
			return out.Bytes()
		}
		if calls > 1000000 {
			t.Fatal("the public event did not finish")
		}
	}
}

// publicStreamError reads one public event from source until it fails, and answers the failure.
func publicStreamError(t *testing.T, source ProjectionSpanSource, identity ProjectionIdentity, frozen time.Time, window int) *ProjectionError {
	t.Helper()
	p, err := NewPublicEvent(PublicEventVersion1, identity, frozen, source)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, window)
	for calls := 0; calls < 1000000; calls++ {
		n, done, err := p.Window(context.Background(), buf)
		if err == nil {
			if done {
				t.Fatal("the public event finished")
			}
			continue
		}
		if n != 0 || done {
			t.Fatal("a failed window was published")
		}
		if _, _, again := p.Window(context.Background(), buf); again != err {
			t.Fatalf("a failed projection answered %v, then %v", err, again)
		}
		var failure *ProjectionError
		if !errors.As(err, &failure) {
			t.Fatalf("%v is no ProjectionError", err)
		}
		return failure
	}
	t.Fatal("the public event did not fail")
	return nil
}

// publicMembers decodes an event's members, numbers as their lexemes, and their order.
func publicMembers(t *testing.T, raw []byte) (map[string]any, []string) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if open, err := dec.Token(); err != nil || open != json.Delim('{') {
		t.Fatalf("the event is no object: %s", raw)
	}
	members := map[string]any{}
	var order []string
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		key := token.(string)
		var value any
		if err := dec.Decode(&value); err != nil {
			t.Fatal(err)
		}
		if _, twice := members[key]; twice {
			t.Fatalf("member %q is written twice: %s", key, raw)
		}
		members[key] = value
		order = append(order, key)
	}
	if close, err := dec.Token(); err != nil || close != json.Delim('}') {
		t.Fatalf("the event has no closing object token: %v, %v: %s", close, err, raw)
	}
	if token, err := dec.Token(); err != io.EOF {
		t.Fatalf("the event has trailing input: %v, %v: %s", token, err, raw)
	}
	return members, order
}

// publicFactsReference is the facts members store.ReadGrantLog answers for facts as PostgreSQL
// renders them, independently of the codec: decoded with encoding/json into audit.Facts with the
// grant log's own secrets field, reason and detail redacted, and marshaled, so each member is
// omitted where zero.
func publicFactsReference(t *testing.T, facts json.RawMessage) (map[string]any, error) {
	t.Helper()
	var f struct {
		Facts
		Secrets []FactsSecret `json:"secrets,omitzero"`
	}
	if err := json.Unmarshal(canonicalFixture(t, facts), &f); err != nil {
		return nil, err
	}
	f.Facts.Secrets = f.Secrets
	raw, err := json.Marshal(Redactor{}.Facts(f.Facts))
	if err != nil {
		t.Fatal(err)
	}
	members, _ := publicMembers(t, raw)
	return members, nil
}

// publicFactsOf is the facts members of a decoded event.
func publicFactsOf(members map[string]any) map[string]any {
	facts := map[string]any{}
	for _, name := range publicFactsNames {
		if value, ok := members[name]; ok {
			facts[name] = value
		}
	}
	return facts
}

func TestPublicEventWritesEveryMemberInItsOrder(t *testing.T) {
	t.Parallel()
	for _, fraction := range []struct {
		value time.Duration
		text  string
	}{{0, ""}, {120 * time.Millisecond, ".12"}, {123456 * time.Microsecond, ".123456"}} {
		source := memoryFixture(t, publicFullFixture(), 5, 3)
		got := publicStream(t, source, publicIdentity(fraction.value), publicFrozen(fraction.value), 4096, 0)
		if want := fmt.Sprintf(publicFullGolden, fraction.text); string(got) != want {
			t.Fatalf("fraction %s:\n%s\nwant:\n%s", fraction.value, got, want)
		}
	}
	// The same version number and source under the archive's constructor write the archive's
	// recipe: the entry point, not the number, selects it.
	archive := streamFixture(t, memoryFixture(t, publicFullFixture(), 5, 3), Redactor{}, 4096, 0)
	if !bytes.HasPrefix(archive, []byte(`{"source_generation":"00000000-0000-0000-0000-000000000000","audit_id":9007199254740993,`)) ||
		!bytes.Contains(archive, []byte(`"xact_id":"18446744073709551615"`)) || ProjectionVersion1 != PublicEventVersion1 {
		t.Fatalf("archive version 1 no longer writes its own recipe: %s", archive)
	}
}

func TestPublicEventOmitsEachAbsentMember(t *testing.T) {
	t.Parallel()
	const bare = `{"kind":"legacy.kind","actor":"","source_generation":"00000000-0000-0000-0000-000000000000"`
	base := func(facts, detail string) map[ProjectionSegment]json.RawMessage {
		fields := map[ProjectionSegment]json.RawMessage{
			SegmentKind:         json.RawMessage(`"legacy.kind"`),
			SegmentActor:        json.RawMessage(`""`),
			SegmentEnrollmentID: json.RawMessage(`null`),
			SegmentRequestID:    json.RawMessage(`""`),
			SegmentFacts:        json.RawMessage(facts),
		}
		if detail != "" {
			fields[SegmentDetail] = json.RawMessage(detail)
		}
		return fields
	}
	for _, fixture := range []struct {
		name, facts, detail, want string
	}{
		{"JSON null facts", `null`, "", bare + `}`},
		{"empty facts", `{}`, "", bare + `}`},
		{"zero members", `{"session":{},"person":"","service":null,"lifetime_seconds":-0,"secrets":null,"unknown":[1,{"person":"x"}]}`, "", bare + `}`},
		{"unknown-only session and a zero integer", `{"session":{"x":"y","kind":""},"lifetime_seconds":0}`, "", bare + `}`},
		{"null session and integer", `{"session":null,"lifetime_seconds":null,"reason":"","detail":null}`, "", bare + `}`},
		{"null and empty session members", `{"session":{"kind":null,"session_id":"","runtime_id":null}}`, "", bare + `}`},
		{"an empty secrets array", `{"secrets":[]}`, "", bare + `,"secrets":[]}`},
		{"null secret and secret members", `{"secrets":[null,{"name":"A"},{"decision":null,"name":null,"x":[1]}]}`, "",
			bare + `,"secrets":[{"name":"","decision":""},{"name":"A","decision":""},{"name":"","decision":""}]}`},
		{"JSON null detail", `{}`, `null`, bare + `,"raw":null}`},
		{"string detail", `{}`, `"note ` + publicToken + `"`, bare + `,"raw":"note [redacted]!"}`},
		{"empty detail object", `{}`, `{}`, bare + `,"raw":{}}`},
	} {
		got := publicStream(t, memoryFixture(t, base(fixture.facts, fixture.detail), 2, 2), ProjectionIdentity{}, time.Time{}, 3, 0)
		if string(got) != fixture.want {
			t.Errorf("%s:\n%s\nwant:\n%s", fixture.name, got, fixture.want)
		}
	}
}

func TestPublicEventRefusesAVersionOrInstantItCannotWrite(t *testing.T) {
	t.Parallel()
	source := memoryFixture(t, publicFullFixture(), 3, 2)
	at := publicIdentity(0)
	for _, refused := range []struct {
		name     string
		version  uint32
		identity ProjectionIdentity
		frozen   time.Time
		source   ProjectionSpanSource
		code     string
	}{
		{"version 0", 0, at, time.Time{}, source, "version"},
		{"version 2", PublicEventVersion1 + 1, at, time.Time{}, source, "version"},
		{"no source", PublicEventVersion1, at, time.Time{}, nil, "source"},
		{"at in year 10000", PublicEventVersion1, ProjectionIdentity{At: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}, time.Time{}, source, "timestamp"},
		{"at in year -1", PublicEventVersion1, ProjectionIdentity{At: time.Date(-1, 12, 31, 0, 0, 0, 0, time.UTC)}, time.Time{}, source, "timestamp"},
		{"at in UTC's year 10000", PublicEventVersion1, ProjectionIdentity{At: time.Date(9999, 12, 31, 23, 30, 0, 0, time.FixedZone("UTC-1", -3600))}, time.Time{}, source, "timestamp"},
		{"at with nanoseconds", PublicEventVersion1, ProjectionIdentity{At: time.Date(2026, 1, 2, 3, 4, 5, 1, time.UTC)}, time.Time{}, source, "timestamp"},
		{"frozen with nanoseconds", PublicEventVersion1, at, time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.UTC), source, "timestamp"},
		{"frozen in year 10000", PublicEventVersion1, at, time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), source, "timestamp"},
	} {
		p, err := NewPublicEvent(refused.version, refused.identity, refused.frozen, refused.source)
		var failure *ProjectionError
		if p != nil || !errors.As(err, &failure) || failure.Code != refused.code {
			t.Errorf("%s: answered %v, %v; want the refusal %q", refused.name, p, err, refused.code)
		}
	}
	if _, err := NewProjection(PublicEventVersion1+1, at, source, Redactor{}); err == nil {
		t.Fatal("the archive's constructor accepted a version it does not know")
	}
}

// publicCommandArguments is a grant.used command of more than record.MaxCommandArguments
// arguments, each of the cases the record's command rule names: a null, an argument longer than
// its 256-byte cut, one whose cut splits a character, one of 253 bytes ending in the start of a
// token shape, and one holding NUL.
func publicCommandArguments() []any {
	args := []any{"git", nil, strings.Repeat("a", 300), strings.Repeat("b", 255) + "雪tail",
		strings.Repeat("c", 249) + "AK" + "IA", "nul\x00byte"}
	for i := len(args); i < 40; i++ {
		args = append(args, fmt.Sprintf("arg-%d", i))
	}
	return args
}

func publicDetailFixture(kind Kind, detail string) map[ProjectionSegment]json.RawMessage {
	fields := map[ProjectionSegment]json.RawMessage{
		SegmentActor:  json.RawMessage(`"broker"`),
		SegmentDetail: json.RawMessage(detail),
		SegmentFacts:  json.RawMessage(`{}`),
	}
	fields[SegmentKind], _ = json.Marshal(kind)
	return fields
}

func TestPublicEventRawIsProjectDetailsValue(t *testing.T) {
	t.Parallel()
	encode := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	afterTheLast := make([]any, 0, 34)
	for range 33 {
		afterTheLast = append(afterTheLast, strings.Repeat("d", 300)+publicToken)
	}
	afterTheLast = append(afterTheLast, 5)
	shared := fmt.Sprintf(`{"reason":%[1]q,"runtime_id":%[1]q,"unknown":{"deep":%[1]q},"calls":[{"key":%[1]q,"reason":%[1]q},null],"command":[%[1]q],"names":[%[1]q]}`, publicToken)
	fixtures := []struct {
		name   string
		kind   Kind
		detail string
	}{
		{"a command", KindGrantUsed, `{"command":` + encode(publicCommandArguments()) + `,"reason":"r"}`},
		{"a command with a number after argument 32", KindGrantUsed, `{"command":` + encode(afterTheLast) + `}`},
		{"a nested command", KindGrantUsed, `{"command":[["a"],"` + publicToken + `"]}`},
		{"a null command", KindGrantUsed, `{"command":null}`},
		{"a string command", KindGrantUsed, `{"command":"x ` + publicToken + `"}`},
		{"an object command", KindGrantUsed, `{"command":{"a":"` + publicToken + `"}}`},
		{"an empty command", KindGrantUsed, `{"command":[]}`},
		{"a command of nulls", KindGrantUsed, `{"command":[null,null]}`},
	}
	for _, kind := range []Kind{KindGrantUsed, KindRequestJudged, KindEnrollmentCreated, KindRequestCreated, "legacy.kind"} {
		fixtures = append(fixtures, struct {
			name   string
			kind   Kind
			detail string
		}{"the shared rules of " + string(kind), kind, shared})
	}
	for _, fixture := range fixtures {
		whole, err := ProjectDetail(fixture.kind, json.RawMessage(fixture.detail))
		if err != nil {
			t.Fatal(err)
		}
		want := canonicalFixture(t, whole)
		got := publicStream(t, memoryFixture(t, publicDetailFixture(fixture.kind, fixture.detail), 7, 3), ProjectionIdentity{}, time.Time{}, 11, 0)
		if raw := projectedField(t, got, "raw"); !bytes.Equal(raw, want) {
			t.Errorf("%s: raw is\n%s\nwant ProjectDetail's\n%s", fixture.name, raw, want)
		}
	}

	// The record's command rule itself, argument by argument.
	got := publicStream(t, memoryFixture(t, publicDetailFixture(KindGrantUsed, fixtures[0].detail), 7, 3), ProjectionIdentity{}, time.Time{}, 11, 0)
	var raw struct{ Command []string }
	if err := json.Unmarshal(projectedField(t, got, "raw"), &raw); err != nil {
		t.Fatal(err)
	}
	want := map[int]string{
		1: "", 2: strings.Repeat("a", 256), 3: strings.Repeat("b", 255),
		4: strings.Repeat("c", 249) + "[redact", 5: "nul\uFFFDbyte", 31: "arg-31",
	}
	if len(raw.Command) != 32 {
		t.Fatalf("the command holds %d arguments, want the first 32", len(raw.Command))
	}
	for i, arg := range want {
		if raw.Command[i] != arg {
			t.Errorf("argument %d is %q, want %q", i, raw.Command[i], arg)
		}
	}
	// A fallback clips nothing and keeps every element.
	got = publicStream(t, memoryFixture(t, publicDetailFixture(KindGrantUsed, fixtures[1].detail), 7, 3), ProjectionIdentity{}, time.Time{}, 11, 0)
	var fallback struct{ Command []any }
	if err := json.Unmarshal(projectedField(t, got, "raw"), &fallback); err != nil {
		t.Fatal(err)
	}
	if len(fallback.Command) != 34 || fallback.Command[32] != strings.Repeat("d", 300)+"[redacted]!" {
		t.Fatalf("the text rule's command is %v", fallback.Command)
	}
}

// publicFactsFixtures are facts and the codec's own facts bytes where the member order is the
// subject (want, "" where only the values are), each read against the grant log's decoding.
var publicFactsFixtures = []struct {
	name, facts, want string
}{
	{"aliases", `{"PERSON":"p","Lifetime_Seconds":7,"ſervice":"s","SESSION":{"\u212aind":"k","Session_ID":"i"},"lifetime-seconds":9,` +
		`"Secrets":[{"NAME":"n","Decision":"d"}],"person ":"q","claimedservice":"c"}`, ""},
	{"duplicate aliases", `{"Person":"a","person":null,"Session":{"kind":"pod"},"session":{"runtime_id":"r"},` +
		`"SECRETS":[{"name":"a","decision":"b"},{"name":"c","decision":"d"}],"Secrets":[{"name":"e"}],"secrets":[{"name":"f"},null]}`,
		`"person":"a","secrets":[{"name":"f","decision":"b"},{"name":"c","decision":"d"}],"session":{"kind":"pod","runtime_id":"r"}`},
	{"a later empty string replaces", `{"Service":"s","service":"","DECIDED_BY":"x","decided_by":"y","STATE":"","state":null}`,
		`"decided_by":"y"`},
	{"a null secrets resets the chain", `{"SECRETS":[{"name":"a","decision":"b"}],"Secrets":null,"secrets":[{"name":"c"}]}`,
		`"secrets":[{"name":"c","decision":""}]`},
	{"an empty secrets resets the chain", `{"SECRETS":[{"name":"a","decision":"b"}],"Secrets":[],"secrets":[{"name":"c"}]}`, ""},
	{"a shorter secrets keeps the earlier elements", `{"SECRETS":[{"name":"a","decision":"b"},{"name":"c","decision":"d"},{"name":"x","decision":"y"}],` +
		`"Secrets":[{"name":"e"}],"secrets":[{"name":"f"},{"name":"g"},{},{}]}`,
		`"secrets":[{"name":"f","decision":"b"},{"name":"g","decision":"d"},{"name":"x","decision":"y"},{"name":"","decision":""}]`},
	{"a final null secrets", `{"Secrets":[{"name":"a"}],"secrets":null}`, ""},
	{"a final empty secrets", `{"Secrets":[{"name":"a"}],"secrets":[]}`, `"secrets":[]`},
	{"a null session keeps the merged one", `{"SESSION":{"kind":"a"},"Session":{"kind":"b","runtime_id":"r"},"session":null}`,
		`"session":{"kind":"b","runtime_id":"r"}`},
	{"integers", `{"lifetime_seconds":-5}`, `"lifetime_seconds":-5`},
	{"the largest int", `{"lifetime_seconds":9223372036854775807}`, ""},
	{"the smallest int", `{"lifetime_seconds":-9223372036854775808}`, ""},
	{"a later zero integer", `{"Lifetime_Seconds":5,"lifetime_seconds":0}`, ""},
	{"a later null integer", `{"lifetime_seconds":5,"LIFETIME_SECONDS":null}`, `"lifetime_seconds":5`},
	{"redacted text", `{"reason":"` + publicToken + `","detail":"<b>` + publicToken + `</b>","person":"` + publicToken + `"}`,
		`"detail":"\u003cb\u003e[redacted]!\u003c/b\u003e","person":"` + publicToken + `","reason":"[redacted]!"`},
	{"unknown values of every shape", `{"x":{"y":[1,{"z":null}]},"yy":true,"zzz":"s","state":"pending","wwww":-0.5e-7}`, `"state":"pending"`},
	{"a key longer than any name", `{"` + strings.Repeat("p", 65) + `":"x","person":"p"}`, `"person":"p"`},
	{"null secrets elements", `{"secrets":[null,null]}`, ""},
}

func TestPublicEventFactsAreTheGrantLogsValues(t *testing.T) {
	t.Parallel()
	const head = `{"kind":"legacy.kind","actor":"broker","source_generation":"00000000-0000-0000-0000-000000000000"`
	for _, fixture := range publicFactsFixtures {
		t.Run(fixture.name, func(t *testing.T) {
			fields := publicDetailFixture("legacy.kind", "")
			fields[SegmentFacts] = json.RawMessage(fixture.facts)
			delete(fields, SegmentDetail)
			got := publicStream(t, memoryFixture(t, fields, 3, 2), ProjectionIdentity{}, time.Time{}, 5, 0)
			if fixture.want != "" {
				if want := head + "," + fixture.want + "}"; string(got) != want {
					t.Fatalf("\n%s\nwant:\n%s", got, want)
				}
			}
			members, _ := publicMembers(t, got)
			want, err := publicFactsReference(t, json.RawMessage(fixture.facts))
			if err != nil {
				t.Fatalf("the reference refuses the facts: %v", err)
			}
			if facts := publicFactsOf(members); !reflect.DeepEqual(facts, want) {
				t.Fatalf("facts members %v, want the grant log's %v", facts, want)
			}
		})
	}
}

func TestPublicEventFactsDecodeErrorsAreTheGrantLogs(t *testing.T) {
	t.Parallel()
	for _, facts := range []string{
		`[]`, `"x"`, `5`, `true`,
		`{"person":5}`, `{"person":{}}`, `{"Person":5,"person":"a"}`, `{"reason":true}`,
		`{"lifetime_seconds":1.5}`, `{"lifetime_seconds":1e2}`, `{"lifetime_seconds":1.0}`, `{"lifetime_seconds":"5"}`,
		`{"lifetime_seconds":9223372036854775808}`, `{"lifetime_seconds":-9223372036854775809}`, `{"lifetime_seconds":100000000000000000000}`,
		`{"lifetime_seconds":[1]}`, `{"session":"x"}`, `{"session":[]}`, `{"session":5}`, `{"session":{"kind":5}}`, `{"SESSION":{"Kind":[]}}`,
		`{"secrets":{}}`, `{"secrets":"x"}`, `{"secrets":[5]}`, `{"secrets":[[1]]}`, `{"secrets":[true]}`, `{"secrets":[{"name":true}]}`,
		`{"Secrets":[{"name":"a"}],"secrets":[{"decision":{}}]}`,
	} {
		if _, err := publicFactsReference(t, json.RawMessage(facts)); err == nil {
			t.Fatalf("the reference decodes %s", facts)
		}
		fields := publicDetailFixture("legacy.kind", `{}`)
		fields[SegmentFacts] = json.RawMessage(facts)
		if failure := publicStreamError(t, memoryFixture(t, fields, 2, 2), ProjectionIdentity{}, time.Time{}, 3); failure.Code != "facts" {
			t.Errorf("%s: the codec fails with %q, want the decode error \"facts\"", facts, failure.Code)
		}
	}
	fields := publicDetailFixture("legacy.kind", `{}`)
	delete(fields, SegmentFacts)
	if failure := publicStreamError(t, memoryFixture(t, fields, 2, 2), ProjectionIdentity{}, time.Time{}, 3); failure.Code != "facts_missing" {
		t.Errorf("SQL NULL facts fail with %q, want \"facts_missing\"", failure.Code)
	}
}

// TestPublicEventRefusesAMalformedSkippedValue reads a facts value no member names, which the
// codec skips without writing it, through a source that breaks one descriptor of it: the skip
// holds it to the grammar the archive's stream holds what it writes to, and the same value
// whole is skipped.
func TestPublicEventRefusesAMalformedSkippedValue(t *testing.T) {
	t.Parallel()
	// The unknown key's value starts at descriptor 4 of the facts: {, "person", "p", "unknown".
	const valueAt = 4
	for _, corrupt := range []struct {
		name, value string
		at          int64
		kind        SpanKind
	}{
		{"an object closed by an array close", `{"a":1}`, 3, SpanArrayClose},
		{"an array closed by an object close", `[null]`, 2, SpanObjectClose},
		{"a key inside an array", `["a",1]`, 1, SpanKey},
		{"two values in a row inside an object", `{"a":1,"b":2}`, 3, SpanString},
		{"an object closed where its value is due", `{"a":null}`, 2, SpanObjectClose},
		{"a key where an object's value is due", `{"a":"b"}`, 2, SpanKey},
		{"a stray close as the value", `null`, 0, SpanArrayClose},
		{"SQL NULL inside a value", `[null]`, 1, SpanAbsent},
		{"a segment's end inside a value", `{"a":null}`, 2, SpanEndSegment},
	} {
		t.Run(corrupt.name, func(t *testing.T) {
			fields := publicDetailFixture("legacy.kind", `{}`)
			fields[SegmentFacts] = json.RawMessage(`{"person":"p","unknown":` + corrupt.value + `}`)
			source := memoryFixture(t, fields, 2, 2)
			const want = `{"kind":"legacy.kind","actor":"broker","source_generation":"00000000-0000-0000-0000-000000000000","person":"p","raw":{}}`
			if got := publicStream(t, source, ProjectionIdentity{}, time.Time{}, 5, 0); string(got) != want {
				t.Fatalf("the well-formed value reads\n%s\nwant\n%s", got, want)
			}
			bad := corruptSpanSource{source, func(s *ProjectionSpan) {
				if s.Segment == SegmentFacts && s.Sequence == valueAt+corrupt.at {
					s.Kind = corrupt.kind
				}
			}}
			if failure := publicStreamError(t, bad, ProjectionIdentity{}, time.Time{}, 5); failure.Code != "structure" {
				t.Fatalf("the codec fails with %q, want \"structure\"", failure.Code)
			}
		})
	}
}

// publicWindowFixtures are the fixtures the window test reads at every cut.
func publicWindowFixtures(t *testing.T) []map[ProjectionSegment]json.RawMessage {
	t.Helper()
	command, err := json.Marshal(publicCommandArguments())
	if err != nil {
		t.Fatal(err)
	}
	fixtures := []map[ProjectionSegment]json.RawMessage{
		publicFullFixture(),
		publicDetailFixture(KindGrantUsed, `{"command":`+string(command)+`,"reason":"`+publicToken+`"}`),
		publicDetailFixture(KindRequestJudged, `{"calls":[{"key":"k","reason":"`+publicToken+`"},null],"model":"m","note":"雪🙂<&>"}`),
	}
	for _, facts := range publicFactsFixtures[:6] {
		fields := publicDetailFixture("legacy.kind", `null`)
		fields[SegmentFacts] = json.RawMessage(facts.facts)
		fixtures = append(fixtures, fields)
	}
	return fixtures
}

func TestPublicEventBytesDoNotDependOnWindowsOrPieces(t *testing.T) {
	t.Parallel()
	identity, frozen := publicIdentity(123456*time.Microsecond), publicFrozen(120*time.Millisecond)
	for i, fields := range publicWindowFixtures(t) {
		want := publicStream(t, memoryFixture(t, fields, MaxProjectionPayloadBytes, 16), identity, frozen, 1<<20, 0)
		for piece := 1; piece <= 5; piece++ {
			for window := 1; window <= 5; window++ {
				got := publicStream(t, memoryFixture(t, fields, piece, 1+(piece+window)%3), identity, frozen, window, 0)
				if !bytes.Equal(got, want) {
					t.Fatalf("fixture %d, piece %d, window %d:\n%s\nwant:\n%s", i, piece, window, got, want)
				}
			}
		}
		source := memoryFixture(t, fields, 3, 2)
		for window := 1; window <= len(want); window++ {
			if got := publicStream(t, source, identity, frozen, window, 0); !bytes.Equal(got, want) {
				t.Fatalf("fixture %d, window %d:\n%s\nwant:\n%s", i, window, got, want)
			}
		}
		source = memoryFixture(t, fields, 2, 3)
		for first := 1; first <= len(want); first++ {
			if got := publicStream(t, source, identity, frozen, 64, first); !bytes.Equal(got, want) {
				t.Fatalf("fixture %d, first window %d:\n%s\nwant:\n%s", i, first, got, want)
			}
		}
		for _, window := range []int{1, 7, 4093} {
			borrowed := &borrowingSpanSource{ProjectionSpanSource: memoryFixture(t, fields, 7, 3)}
			if got := publicStream(t, borrowed, identity, frozen, window, 0); !bytes.Equal(got, want) {
				t.Fatalf("fixture %d, a borrowed buffer at window %d:\n%s\nwant:\n%s", i, window, got, want)
			}
		}
	}
}

func TestPublicEventNamesAreTheFactsNames(t *testing.T) {
	t.Parallel()
	names := func(typ reflect.Type) []string {
		var out []string
		for field := range typ.Fields() {
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			out = append(out, name)
		}
		return out
	}
	for _, c := range []struct {
		typ   reflect.Type
		names []string
	}{
		{reflect.TypeFor[Facts](), publicFactsNames[:]},
		{reflect.TypeFor[FactsSession](), publicSessionNames[:]},
		{reflect.TypeFor[FactsSecret](), publicSecretNames[:]},
	} {
		if got := names(c.typ); !slices.Equal(got, c.names) {
			t.Errorf("%s names its members %q; the codec reads %q", c.typ, got, c.names)
		}
	}
	for i := range reflect.TypeFor[Facts]().NumField() {
		field := reflect.TypeFor[Facts]().Field(i)
		var want publicRole
		switch field.Type {
		case reflect.TypeFor[string]():
			want = publicKept
			if source := field.Tag.Get("source"); source == "session" || source == "model" {
				want = publicText
			}
		case reflect.TypeFor[int]():
			want = publicInteger
		case reflect.TypeFor[FactsSession]():
			want = publicSession
		case reflect.TypeFor[[]FactsSecret]():
			want = publicSecrets
		default:
			t.Fatalf("Facts.%s is a %s, which the codec has no role for", field.Name, field.Type)
		}
		if publicFactsRoles[i] != want {
			t.Errorf("the codec reads Facts.%s as role %d, want %d", field.Name, publicFactsRoles[i], want)
		}
	}
}

// TestPublicEventContinuationHoldsNoCallerBytes holds the codec's part of a continuation to
// positions, counts and flags: its only strings are the two generated from the identity and the
// constructor's time. An archive projection carries none of it.
func TestPublicEventContinuationHoldsNoCallerBytes(t *testing.T) {
	t.Parallel()
	var check func(path string, typ reflect.Type)
	check = func(path string, typ reflect.Type) {
		switch typ.Kind() {
		case reflect.Bool, reflect.Int, reflect.Int64, reflect.Uint8:
		case reflect.Array:
			check(path+"[]", typ.Elem())
		case reflect.Struct:
			for field := range typ.Fields() {
				check(path+"."+field.Name, field.Type)
			}
		case reflect.String:
			if path != "publicState.generation" && path != "publicState.frozen" {
				t.Errorf("%s is a string the continuation would carry", path)
			}
		default:
			t.Errorf("%s is a %s, which could carry caller bytes", path, typ)
		}
	}
	check("publicState", reflect.TypeFor[publicState]())
	archive, err := NewProjection(ProjectionVersion1, fixtureIdentity(), memoryFixture(t, publicFullFixture(), 3, 2), Redactor{})
	if err != nil {
		t.Fatal(err)
	}
	public, err := NewPublicEvent(PublicEventVersion1, fixtureIdentity(), time.Time{}, memoryFixture(t, publicFullFixture(), 3, 2))
	if err != nil {
		t.Fatal(err)
	}
	if archive.state.public != nil || public.state.public == nil {
		t.Fatalf("the archive's continuation holds public state %v, the codec's %v; want none and its own", archive.state.public, public.state.public)
	}
}
