package admit

//ci:reads packages/daemon/internal/workflow/prfoldmodel/** TestPullRequestFoldModelHandoutAgreesWithTheCode reads real handout marks and queued work

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestPullRequestFoldModelHandoutAgreesWithTheCode(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	runningRoot(t, pool)
	admission := newAdmissionWithSteps(t, 1, []record.DesignStep{}, nil)
	q := modelreplay.Quint(t)
	for _, trace := range q.Run(t, modelreplay.RunOptions{Main: "packages/daemon/internal/workflow/prfoldmodel/replay.qnt", Module: "fold_replay_gate_answer", Seed: "0x626604", Traces: 1, Samples: 1, Steps: 8}) {
		modelreplay.Replay(t, trace, func(st modelreplay.State) error {
			state := foldAdmissionVar(st.Vars, "s").(modelreplay.Record)
			g := state["g"].(modelreplay.Record)
			e := foldAdmissionVar(st.Vars, "last").(modelreplay.Record)
			var fact intake.Fact
			switch e["k"] {
			case "switch":
				admission = newAdmissionWithGate(t, 1, config.DesignGateRootIssues, nil)
			case "register":
				fact = intake.GateRegistered{Issue: "LEGION-100", ArtifactID: "artifact-root", Version: 1, Since: seqMark(foldReplayGateInt(g, "seq") - 1)}
			case "hand-back":
				fact = openedBy("model-question", foldReplayGateInt(g, "seq")-1)
			case "answer":
				fact = answeredBy("model-question", foldReplayGateInt(g, "seq")-1)
			case "reconcile":
				result, err := intake.ApplyFact(t.Context(), pool, "model-replay", fmt.Sprintf("gate-pass-%d", st.Index), intake.ControllerTick{}, admission.engine, admission)
				if err != nil || result.Refusal != nil {
					return fmt.Errorf("reconcile: %v %v", result.Refusal, err)
				}
			case "turn":
				takeArchitectTask(t, pool, "LEGION-100")
			}
			if fact != nil {
				// The model separates recording an owner's answer from admission's reconciliation of it.
				// These are real mirror/engine transactions; only the explicit reconcile input runs the
				// production admission pass. No adapter decides whether an answer is new or resumable.
				result, err := intake.ApplyFact(t.Context(), pool, "model-replay", fmt.Sprintf("gate-input-%d", st.Index), fact, blockers.NewMirror(record.NewStore(), testProject), admission.engine)
				if err != nil || result.Refusal != nil {
					return fmt.Errorf("record %s: %v %v", e["k"], result.Refusal, err)
				}
			}
			starts := 0
			for _, op := range architectOps(t, pool, "LEGION-100") {
				if op == "start" {
					starts++
				}
			}
			if starts != len(g["tasks"].(modelreplay.List)) {
				return fmt.Errorf("durable architect starts=%d model queued tasks=%d", starts, len(g["tasks"].(modelreplay.List)))
			}
			root := issue(t, pool, "LEGION-100")
			for _, v := range g["taken"].(modelreplay.List) {
				task := v.(modelreplay.Record)
				if root.HandoutSeq < foldReplayGateInt(task, "seq") {
					return fmt.Errorf("handout_seq=%d predates taken answer %v", root.HandoutSeq, task["seq"])
				}
			}
			return nil
		})
	}
}
func foldReplayGateInt(m modelreplay.Record, key string) int64 {
	return m[key].(interface{ Int64() int64 }).Int64()
}
