package daemon

import (
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func TestYieldingToASandboxDeletionPreservesTheLaunchIntent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		roundFirst bool
	}{
		{name: "round record newer"},
		{name: "launch record newer", roundFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := podlessKeptVolumeRound(t)
			taken := withPodTaken(rig, "launch-volume-1")
			taken.Repository = "acme/launch"
			replace := podReplacement{issue: podUpdateIssue, pod: podUpdatePod, round: podUpdateRound,
				reasons: roundBreakingDrift, by: viaIssue, repository: ghrepo.MustParse("acme/round")}
			var round store.PodReplacement
			recordRound := func() {
				recorded, ok := rig.s.recordRoundReplacement(rig.ctx, replace)
				if !ok {
					t.Fatal("record the round's replacement by issue")
				}
				round = recorded
			}
			if tc.roundFirst {
				recordRound()
			}
			if err := rig.s.recordLaunchTakes(rig.ctx, taken); err != nil {
				t.Fatalf("record the launch's act: %v", err)
			}
			if !tc.roundFirst {
				recordRound()
			}

			finish, err := rig.s.finishReplacement(rig.ctx, round, true)
			if err != nil || !finish.Yielded {
				t.Fatalf("the round's finish = %+v, %v; want it to yield to the launch's record", finish, err)
			}
			standing, err := rig.s.supervisor.store.PodReplacements(rig.ctx, podUpdateProject)
			if err != nil {
				t.Fatal(err)
			}
			if len(standing) != 1 || standing[0].Operation != taken.Operation {
				t.Fatalf("the records standing once the round's call yielded = %+v, want the launch's alone", standing)
			}
			var held replacementRecord
			if err := json.Unmarshal(standing[0].Record, &held); err != nil {
				t.Fatal(err)
			}
			if held.Claim != taken.Claim || held.Why != taken.Why || held.Repository != taken.Repository ||
				standing[0].PodUID != taken.PodUID || standing[0].Act != taken.Act || !standing[0].WithPod {
				t.Errorf("launch record changed after yield: %+v", held)
			}
			rig.rt.ScriptSandboxGone(keptSandboxUID)
			rig.s.tellLaunchTook(rig.ctx, taken)
			if pending := rig.replacementRecords(); pending != 0 {
				t.Fatalf("pending replacements after launch confirmation = %d, want none", pending)
			}
			if messages := rig.messages(); len(messages) != 0 {
				t.Errorf("the yielded round sent another departure report: %q", messages)
			}
		})
	}
}
