package runtime

import "testing"

func TestArchitectAuthorityEnvironmentKeepsTheAttemptEpoch(t *testing.T) {
	first := SessionStart{Mode: "a2", Architect: true, AttemptID: "initial", AuthorityEpoch: 1}
	second := SessionStart{Mode: "a2", Architect: true, AttemptID: "replacement", AuthorityEpoch: 2}
	vars := func(start SessionStart) map[string]string {
		out := map[string]string{}
		SessionVariables(start, func(name, value string) { out[name] = value })
		return out
	}
	initial := vars(first)
	replacement := vars(second)
	if initial["LEGION_AUTHORITY_EPOCH"] != "1" || replacement["LEGION_AUTHORITY_EPOCH"] != "2" || vars(first)["LEGION_AUTHORITY_EPOCH"] != "1" {
		t.Fatalf("initial environment %v, replacement %v; each must retain its own authority epoch", initial, replacement)
	}
	if _, exists := vars(SessionStart{Mode: "a2", AuthorityEpoch: 2})["LEGION_AUTHORITY_EPOCH"]; exists {
		t.Fatal("a worker was given architect authority")
	}
}
