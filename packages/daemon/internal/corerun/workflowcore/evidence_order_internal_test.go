package workflowcore

import (
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestEvidenceLoaderOrdersUnorderedSource(t *testing.T) {
	t.Parallel()
	input := []record.Attestation{
		{Task: "b", Attester: "a", Position: 1, Entry: 2, Verdict: "fail"},
		{Task: "a", Attester: "b", Position: 1, Entry: 3, Verdict: "pass"},
		{Task: "a", Attester: "a", Position: 2, Entry: 4, Verdict: "pass"},
		{Task: "a", Attester: "a", Position: 1, Entry: 5, Verdict: "fail"},
	}
	want := []workflow.Attestation{
		{Task: "a", Attester: "a", Position: 1, Entry: 5, Verdict: "fail"},
		{Task: "a", Attester: "a", Position: 2, Entry: 4, Verdict: "pass"},
		{Task: "a", Attester: "b", Position: 1, Entry: 3, Verdict: "pass"},
		{Task: "b", Attester: "a", Position: 1, Entry: 2, Verdict: "fail"},
	}
	if got := evidenceOf(input); !reflect.DeepEqual(got, want) {
		t.Fatalf("loaded evidence = %+v, want task/attester/position order %+v", got, want)
	}
}
