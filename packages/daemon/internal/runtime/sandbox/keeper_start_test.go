package sandbox

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestClaudeKeeperStartCarriesItsStableClaimAndGeneration(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	for _, scoped := range []bool{false, true} {
		spec := claudeWorkerSpec(t)
		spec.TaskScope = scoped
		line, err := json.Marshal(launcherCommand(launchOf(t, r, spec), r))
		if err != nil {
			t.Fatal(err)
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			t.Fatal(err)
		}
		start, ok := frame.(shimwire.LauncherStart)
		if !ok {
			t.Fatalf("the launcher reads %T, want a launcher_start", frame)
		}
		if start.Claim == "" || start.Claim != string(spec.Claim) || start.Generation != spec.Generation || !start.TaskScope {
			t.Fatalf("the launcher reads claim %q at generation %d, task scope %t; want %q at %d with scope tracking",
				start.Claim, start.Generation, start.TaskScope, spec.Claim, spec.Generation)
		}
		if err := start.Validate(); err != nil {
			t.Fatal(err)
		}
	}
}
