package problem_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit/problem"
)

func TestCompleteGivesTheMembersEveryPrintedProblemHas(t *testing.T) {
	for _, tc := range []struct {
		name     string
		in, want problem.Problem
	}{
		{"a code and a detail", problem.Problem{Code: "SERVER_REFUSED", Detail: "Busy.", Status: 503},
			problem.Problem{Type: "urn:legion:cli:problem:SERVER_REFUSED", Title: "Command failed", Detail: "Busy.", Status: 503, Code: "SERVER_REFUSED"}},
		{"nothing", problem.Problem{},
			problem.Problem{Type: "urn:legion:cli:problem:FAILED", Title: "Command failed", Detail: "Command failed", Code: "FAILED"}},
		{"a code that needs escaping", problem.Problem{Code: "a b/c", Detail: "D."},
			problem.Problem{Type: "urn:legion:cli:problem:a%20b%2Fc", Title: "Command failed", Detail: "D.", Code: "a b/c"}},
		{"every member given", problem.Problem{Type: "urn:example", Title: "Refused", Detail: "D.", Code: "C"},
			problem.Problem{Type: "urn:example", Title: "Refused", Detail: "D.", Code: "C"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := json.Marshal(problem.Complete(tc.in))
			want, _ := json.Marshal(tc.want)
			if !bytes.Equal(got, want) {
				t.Errorf("Complete =\n%s\nwant\n%s", got, want)
			}
			var printed bytes.Buffer
			if err := problem.Write(&printed, true, tc.in); err != nil {
				t.Fatal(err)
			}
			if got := bytes.TrimSpace(printed.Bytes()); !bytes.Equal(got, want) {
				t.Errorf("Write printed\n%s\nwant what Complete gives\n%s", got, want)
			}
		})
	}
}

func TestMembersFollowTheFixedMembersAndNeverReplaceThem(t *testing.T) {
	p := problem.Problem{Code: "POSSIBLE_DUPLICATE", Detail: "Near copy.", Status: 409, IdempotencyKey: "key-1", Members: map[string]json.RawMessage{
		"candidates":      json.RawMessage(`[{"key":"DSP-9"},{"key":"DSP-12"}]`),
		"a_member":        json.RawMessage(`1`),
		"code":            json.RawMessage(`"PLANTED"`),
		"idempotency_key": json.RawMessage(`"PLANTED"`),
		"retryable":       json.RawMessage(`true`),
	}}
	const want = `{"type":"urn:legion:cli:problem:POSSIBLE_DUPLICATE","title":"Command failed","detail":"Near copy.","status":409,` +
		`"code":"POSSIBLE_DUPLICATE","idempotency_key":"key-1","a_member":1,"candidates":[{"key":"DSP-9"},{"key":"DSP-12"}]}`
	var printed bytes.Buffer
	if err := problem.Write(&printed, true, p); err != nil {
		t.Fatal(err)
	}
	if got := string(bytes.TrimSpace(printed.Bytes())); got != want {
		t.Errorf("JSON problem =\n%s\nwant\n%s", got, want)
	}
	printed.Reset()
	if err := problem.Write(&printed, false, p); err != nil {
		t.Fatal(err)
	}
	if text := printed.String(); !strings.HasPrefix(text, "POSSIBLE_DUPLICATE: Near copy.\n") || strings.Contains(text, "DSP-9") || strings.Contains(text, "PLANTED") {
		t.Errorf("text problem = %q, want the fixed members alone", text)
	}
	p.Members = map[string]json.RawMessage{"candidates": json.RawMessage(`[{"key":`)}
	if err := problem.Write(&printed, true, p); err == nil {
		t.Error("a member that is not JSON was written")
	}
}
