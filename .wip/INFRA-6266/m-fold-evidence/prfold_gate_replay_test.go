package workflow

//ci:reads packages/daemon/internal/workflow/prfoldmodel/** TestPullRequestFoldModelGateAgreesWithTheCode checks the durable off-to-gated transition

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestPullRequestFoldModelGateAgreesWithTheCode(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAdmittedTree(t, pool, 1)
	engine := New(record.NewStore(), Config{Project: "LEGION", Repositories: testRepositories, Steps: []record.DesignStep{}}, nil)
	q := modelreplay.Quint(t)
	for _, trace := range q.Run(t, modelreplay.RunOptions{Main: "packages/daemon/internal/workflow/prfoldmodel/replay.qnt", Module: "fold_replay_gate_off", Seed: "0x626604", Traces: 1, Samples: 1, Steps: 4}) {
		modelreplay.Replay(t, trace, func(st modelreplay.State) error {
			state := foldReplayVar(st.Vars, "s").(modelreplay.Record)
			g := state["g"].(modelreplay.Record)
			e := foldReplayVar(st.Vars, "last").(modelreplay.Record)
			switch e["k"] {
			case "switch":
				engine = testEngine(config.DesignGateRootIssues, nil)
			case "register":
				// A sequenced read is essential: zero Since takes ReviewAfter's legacy early return and
				// hides the baseline reconstruction bug.
				fact := intake.GateRegistered{Issue: "LEGION-208", ArtifactID: "artifact-208", Version: int(foldReplayInt(e, "i")) + 1, Since: record.EventMark{Seq: foldReplayInt(g, "seq") - 1}}
				result, err := intake.ApplyFact(t.Context(), pool, "model-replay", fmt.Sprintf("gate-%d", st.Index), fact, engine)
				if err != nil || result.Refusal != nil {
					return fmt.Errorf("register: refusal=%v error=%v", result.Refusal, err)
				}
			}
			got := recordedGate(t, pool)
			if got == nil {
				if foldReplayInt(g, "latest") == 0 {
					return nil
				}
				return fmt.Errorf("registered gate missing")
			}
			approved := 0
			if got.ApprovedVersion != nil {
				approved = *got.ApprovedVersion
			}
			if got.LatestVersion != int(foldReplayInt(g, "latest")) || approved != int(foldReplayInt(g, "approved")) {
				return fmt.Errorf("durable gate latest=%d approved=%d; model latest=%v approved=%v", got.LatestVersion, approved, g["latest"], g["approved"])
			}
			if (got.ApprovedMark.Seq == 0) != (foldReplayInt(g, "approvedMark") == 0) {
				return fmt.Errorf("approval mark Go=%+v model=%v", got.ApprovedMark, g["approvedMark"])
			}
			return nil
		})
	}
}
