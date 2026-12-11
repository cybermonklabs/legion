package audit

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// TestJudgedAppliedKeepsItsExistingJSONForms holds a request.judged row's applied to the four
// forms rows have always had: absent, false, true and "unknown". Each round-trips through a
// Judged, an absent one leaving the key out, and every other form, null included, is refused.
func TestJudgedAppliedKeepsItsExistingJSONForms(t *testing.T) {
	for _, c := range []struct {
		name    string
		applied Applied
		json    string // the applied key's value, "" for a row without the key
	}{
		{"absent", Applied{}, ""},
		{"false", AppliedFalse, "false"},
		{"true", AppliedTrue, "true"},
		{"unknown", AppliedUnknown, `"unknown"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			raw, err := json.Marshal(Judged{Applied: c.applied})
			if err != nil {
				t.Fatalf("marshal a row whose applied is %s: %v", c.name, err)
			}
			var keys map[string]json.RawMessage
			if err := json.Unmarshal(raw, &keys); err != nil {
				t.Fatal(err)
			}
			got, present := keys["applied"]
			switch {
			case c.json == "" && present:
				t.Errorf("the row %s carries applied %s; want the key left out", raw, got)
			case c.json != "" && string(got) != c.json:
				t.Errorf("the row %s carries applied %s; want %s", raw, got, c.json)
			}
			var back Judged
			if err := json.Unmarshal(raw, &back); err != nil {
				t.Fatalf("read the row %s back: %v", raw, err)
			}
			if back.Applied != c.applied {
				t.Errorf("the row %s reads back applied %+v; want %+v", raw, back.Applied, c.applied)
			}
		})
	}
	for _, other := range []string{`null`, `"yes"`, `"true"`, `"false"`, `"Unknown"`, `""`, `1`, `0`, `{}`, `[]`} {
		t.Run("refuses "+other, func(t *testing.T) {
			var back Judged
			if err := json.Unmarshal([]byte(`{"applied":`+other+`}`), &back); err == nil {
				t.Errorf("a row whose applied is %s read back as %+v; want it refused", other, back.Applied)
			}
		})
	}
	if _, err := json.Marshal(Applied{}); err == nil {
		t.Error("an absent applied marshalled on its own; want no JSON form for it")
	}
}

// judgedReads is every field of a request.judged row's detail that a reader outside Go reads,
// with the JSON type it reads it as: scripts/lib/judged.sh's judged_summary, judged_failed_check
// and judged_field, which scripts/judge-check.sh sources, and requests.Machine's approvalLanded,
// which reads applied as a boolean and the presence of not_applied. A path into an array names
// its elements' fields after "[]".
var judgedReads = []struct {
	path, jsonType string
}{
	{"checks", "array"},
	{"checks[].check", "string"},
	{"checks[].passed", "boolean"},
	{"checks[].final", "boolean"},
	{"checks[].detail", "string"},
	{"model", "string"},
	{"asked", "boolean"},
	{"verdict", "string"},
	{"reason", "string"},
	{"calls", "array"},
	{"calls[].key", "string"},
	{"calls[].verdict", "string"},
	{"not_pending", "string"},
	{"applied", "boolean"},
	{"not_applied", "string"},
	{"applied_unknown", "string"},
	{"error", "string"},
	{"raw_answer", "string"},
}

// TestJudgeCheckReadsOnlyTheJudgedFields holds every field the readers outside Go read
// (judgedReads) to Judged: each top-level key is one Judged declares, and a Judged that fills in
// every field writes each path with the JSON type its reader reads.
func TestJudgeCheckReadsOnlyTheJudgedFields(t *testing.T) {
	declared := map[string]bool{}
	judgedType := reflect.TypeFor[Judged]()
	for i := range judgedType.NumField() {
		name, _, _ := strings.Cut(judgedType.Field(i).Tag.Get("json"), ",")
		declared[name] = true
	}

	full := Judged{
		Applied: AppliedTrue, AppliedUnknown: new("the read of the approval's row failed"), Asked: true,
		Calls:  []JudgedCall{{Key: "DEEL_API_KEY", Verdict: CallFailed, Reason: "", Error: new("time-out"), RawAnswer: "maybe"}},
		Checks: []JudgedCheck{{Check: "judge-tag", Passed: false, Detail: "no judge tag", Final: true}},
		Error:  new("the model did not answer"), Model: "model-id", NotApplied: new("decided first"), NotPending: "cancelled",
		PolicyRevision: new("7"), PromptDigest: new("sha256:" + strings.Repeat("0", 64)), ScopeDigest: new("scope"),
		RawAnswer: "maybe", Reason: "the reason", Tokens: &JudgedTokens{Input: 1, Metered: true}, Verdict: "granted",
	}
	raw, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	var row map[string]any
	if err := json.Unmarshal(raw, &row); err != nil {
		t.Fatal(err)
	}
	for _, read := range judgedReads {
		top, field, inArray := strings.Cut(read.path, "[].")
		if !declared[top] {
			t.Errorf("a reader reads %s, which Judged does not declare", read.path)
			continue
		}
		value := row[top]
		if inArray {
			elements, ok := value.([]any)
			if !ok || len(elements) == 0 {
				t.Errorf("%s is %v in %s; want an array of objects", top, value, raw)
				continue
			}
			value = elements[0].(map[string]any)[field]
		}
		if got := jsonTypeOf(value); got != read.jsonType {
			t.Errorf("%s is %v, a JSON %s, in %s; want a %s", read.path, value, got, raw, read.jsonType)
		}
	}
}

// jsonTypeOf is the jsonb_typeof name of a value encoding/json decoded into an any, "absent" for
// none.
func jsonTypeOf(v any) string {
	switch v.(type) {
	case nil:
		return "absent"
	case string:
		return "string"
	case bool:
		return "boolean"
	case float64:
		return "number"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return "unknown"
}

// TestEveryCallVerdictProjects holds each word a request.judged row's call carries as its verdict
// to the row's projection (ProjectDetail): the call's key and verdict, which the broker wrote, are
// answered as stored, and its reason, raw answer and error, which the model or its provider wrote,
// have their credential replaced. The key holds a credential's shape too, so only answering it as
// stored keeps it.
func TestEveryCallVerdictProjects(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		verdict CallVerdict
		word    string // the verdict as the projection answers it
	}{
		{CallGranted, "granted"},
		{CallDenied, "denied"},
		{CallFailed, "failed"},
		{CallPerson, "person"},
	} {
		t.Run(c.word, func(t *testing.T) {
			t.Parallel()
			raw, err := json.Marshal(Judged{Calls: []JudgedCall{{
				Error: new("error xoxb-fixture!"), Key: "xoxb-fixture!", RawAnswer: "raw_answer xoxb-fixture!",
				Reason: "reason xoxb-fixture!", Verdict: c.verdict,
			}}})
			if err != nil {
				t.Fatalf("marshal a row whose call's verdict is %s: %v", c.word, err)
			}
			projected, err := ProjectDetail(KindRequestJudged, raw)
			if err != nil {
				t.Fatalf("project the row %s: %v", raw, err)
			}
			var row struct {
				Calls []map[string]string `json:"calls"`
			}
			if err := json.Unmarshal(projected, &row); err != nil {
				t.Fatalf("read the projection %s: %v", projected, err)
			}
			want := []map[string]string{{
				"error": "error [redacted]!", "key": "xoxb-fixture!", "raw_answer": "raw_answer [redacted]!",
				"reason": "reason [redacted]!", "verdict": c.word,
			}}
			if !reflect.DeepEqual(row.Calls, want) {
				t.Errorf("the row %s projects as %s; want its calls %q", raw, projected, want)
			}
		})
	}
}
