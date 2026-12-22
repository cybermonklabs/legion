package workflowcore_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Reproduce a stored historical gate: B is done and T is finished, but T's evidence of B
// is no longer current. The runner must ask T to join again, not release or strand M.
func TestALoadedMergeGateRejoinsItsFinishedStaleAttester(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, source string
		named        bool
	}{
		{"current pass", "hb", true},
		{"old pass", "old-hb", true},
		{"missing pass", "", true},
		{"ordinary need", "old-hb", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, phase.Admitted, nil)
			testerPlan := contractTask{id: "t", needs: []string{"b"}, roles: []string{"tester"}}
			if tc.named {
				testerPlan.attests = []string{"b"}
			}
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				if err := putContractPlan(ctx, tx, true,
					contractTask{id: "b", roles: []string{"implementer"}},
					contractTask{id: "m", needs: []string{"t"}, roles: []string{"implementer"}},
					testerPlan); err != nil {
					return err
				}
				const generation = 7
				records := record.NewStore()
				for _, id := range []string{"b", "m", "t"} {
					state := record.TaskDone
					if id == "m" {
						state = record.TaskRunning
					}
					if err := standTask(ctx, tx, id, contractStep(1), state); err != nil {
						return err
					}
					if err := records.SetPassedHead(ctx, tx, issueKey, generation, id, "h"+id); err != nil {
						return err
					}
				}
				if err := records.SetJoinedHeads(ctx, tx, issueKey, generation, "t", "ht", readAnswer("t", map[string]string{"b": "hb"})); err != nil {
					return err
				}
				if tc.source != "" {
					if err := records.PutAttestation(ctx, tx, record.Attestation{Issue: issueKey, Generation: generation,
						Task: "b", Attester: "t", Position: 1, Entry: 1, SourceHead: tc.source, ReadHead: "ht", Verdict: "pass"}); err != nil {
						return err
					}
				}
				compared := map[string]string{"b": "hb", "t": "ht"}
				if tc.source == "hb" {
					compared["attestation:b:t:1"] = "ht"
				}
				if err := records.SetJoinedHeads(ctx, tx, issueKey, generation, "m", "hm", readComparedBeside("m", compared)); err != nil {
					return err
				}
				if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, Role: claim.RoleImplementer,
					StepTask: "m", StepPlace: 1, HandoffCommit: "hm", CompletedAt: epoch.Add(-time.Minute)}); err != nil {
					return err
				}
				return waitForAttestation(ctx, tx, "m")
			})
			event := workflow.NewSettle(ms(epoch))
			before := r.load(event)
			if len(before.Tasks) != 3 || before.Tasks[0].ID != "b" || before.Tasks[1].ID != "m" || before.Tasks[2].ID != "t" ||
				before.Tasks[0].State != workflow.TaskDone || before.Tasks[2].State != workflow.TaskDone ||
				before.Tasks[1].Wait != workflow.WaitAttestation || !before.Tasks[1].ReadComparedKnown {
				t.Fatalf("wrong gate fixture: %s, attests=%t", describeTasks(before), before.Attests)
			}
			effects := workflowEffects(r.apply(fmt.Sprintf("historical-gate:%s", tc.name), event).Effects)
			after := r.load(event)
			b, m, tester := after.Tasks[0], after.Tasks[1], after.Tasks[2]
			if b.State != workflow.TaskDone || b.PassedHead != "hb" {
				t.Fatalf("settle changed the done input: %+v", b)
			}
			var joins, mergers int
			for _, effect := range effects {
				if effect.Kind == workflow.EffectJoin && effect.Join.Task == "t" && effect.Join.Place == 1 {
					joins++
				}
				if effect.Kind == workflow.EffectOweTask && effect.Owe.Task == "m" && effect.Owe.Role == workflow.Merger {
					mergers++
				}
			}
			if tc.source == "hb" || !tc.named {
				if m.At <= 1 || tester.State != workflow.TaskDone || joins != 0 || mergers != 1 {
					t.Fatalf("the gate did not move just m to merge when no required evidence was missing: %s effects=%v", describeTasks(after), kindsOf(effects))
				}
				return
			}
			if m.At != 1 || m.Wait != workflow.WaitAttestation || tester.State != workflow.TaskRunning || tester.Wait != workflow.WaitJoin ||
				joins != 1 || mergers != 0 {
				t.Fatalf("wanted a rejoin of t, no move of b, and m held at the gate; got %s effects=%v", describeTasks(after), kindsOf(effects))
			}
		})
	}
}
