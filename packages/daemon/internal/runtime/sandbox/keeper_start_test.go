package sandbox

import "testing"

func TestClaudeKeeperStartCarriesItsStableClaimAndGeneration(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	spec := claudeWorkerSpec(t)
	start := launcherCommand(launchOf(t, r, spec), r)
	if start.Claim == "" || start.Claim != string(spec.Claim) || start.Generation != spec.Generation {
		t.Fatalf("the start names claim %q at generation %d, want %q at %d", start.Claim, start.Generation, spec.Claim, spec.Generation)
	}
	if err := start.Validate(); err != nil {
		t.Fatal(err)
	}
}
