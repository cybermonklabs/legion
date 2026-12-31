package problem_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/clikit/problem"
)

func TestCompleteGivesTheMembersEveryPrintedProblemHas(t *testing.T) {
	for _, tc := range []struct {
		name      string
		in, want  problem.Problem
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
