package workflowcore_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// blockedGateWorkRig persists the plan, the failed join and the ancestry read. The read
// compared upstream's current head but did not find it in default's head.
func blockedGateWorkRig(t *testing.T, conflicts []string, unmerged bool) *rig {
	t.Helper()
	r := newRig(t, phase.Testing, nil)
	records := record.NewStore()
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		// The default seed's open run belongs to the old plan, not this fixture's tester.
		open, err := records.OpenRuns(ctx, tx, []string{issueKey})
		if err != nil {
			return err
		}
		for _, run := range open {
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		if err := putContractPlan(ctx, tx, true,
			contractTask{id: "upstream", roles: []string{"implementer"}},
			contractTask{id: "default", needs: []string{"upstream"}, roles: []string{"tester"}},
		); err != nil {
			return err
		}
		if err := standTask(ctx, tx, "upstream", contractStep(1), record.TaskDone); err != nil {
			return err
		}
		if err := standTask(ctx, tx, "default", contractStep(1), record.TaskRunning); err != nil {
			return err
		}
		attempt, err := records.WaitForJoin(ctx, tx, issueKey, 7, "default", epoch.Add(-2*time.Minute))
		if err != nil {
			return err
		}
		if attempt != 1 {
			return fmt.Errorf("seeded join attempt %d, want 1", attempt)
		}
		if err := records.SetJoinResult(ctx, tx, issueKey, 7, "default", conflicts, unmerged); err != nil {
			return err
		}
		if err := waitForAttestation(ctx, tx, "default"); err != nil {
			return err
		}
		if err := records.SetPassedHead(ctx, tx, issueKey, 7, "upstream", joinWorkHead); err != nil {
			return err
		}
		if err := records.SetJoinedHeads(ctx, tx, issueKey, 7, "upstream", joinWorkHead, map[string]string{"head:upstream": joinWorkHead}); err != nil {
			return err
		}
		return records.SetJoinedHeads(ctx, tx, issueKey, 7, "default", joinTaskHead, map[string]string{
			"head:default":          joinTaskHead,
			"read:default":          record.ReadInputsDigest(map[string]string{"upstream": joinWorkHead}),
			"gate-join:@generation": "7",
			"gate-join:@head":       joinTaskHead,
			"gate-join:upstream":    joinWorkHead,
		})
	})
	r.seedEntry(claim.RoleTester, record.RunEntry{Entry: 1, Task: "Test the input.", Given: "Test the input."})
	r.completed(record.PhaseRow{Role: claim.RoleTester, StepPlace: 1, HandoffCommit: joinTaskHead, Verdict: "pass"})
	return r
}

func gateWorkTask(t *testing.T, s workflow.State) workflow.Task {
	t.Helper()
	for _, task := range s.Tasks {
		if task.ID == "default" {
			return task
		}
	}
	t.Fatalf("loaded tasks have no default: %+v", s.Tasks)
	return workflow.Task{}
}

func requireGateWorkTold(t *testing.T, s workflow.State, want bool) {
	t.Helper()
	var marks []workflow.Told
	for _, mark := range s.Told {
		if mark.Kind == workflow.ToldGateStalled {
			marks = append(marks, mark)
		}
	}
	if !want {
		if len(marks) != 0 {
			t.Fatalf("loaded stalled marks = %+v, want none", marks)
		}
		return
	}
	if len(marks) != 1 || marks[0] != (workflow.Told{Kind: workflow.ToldGateStalled, Key: "LEGION-208:7:default:1"}) {
		t.Fatalf("loaded stalled marks = %+v, want LEGION-208:7:default:1", marks)
	}
}

// Removing the told mark on Save or failing to load it again would repeat the
// notice on a new settle fact, even though the join attempt has not changed.
func TestBlockedGateWorkNoticeSurvivesReloadAndInputChangeRejoins(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		conflicts []string
		unmerged  bool
	}{
		{name: "conflicting input", conflicts: []string{"upstream"}},
		{name: "join branch unmerged", unmerged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := blockedGateWorkRig(t, tc.conflicts, tc.unmerged)
			event := workflow.NewSettle(ms(epoch))
			before := r.load(event)
			gate := gateWorkTask(t, before)
			if !before.Attests || before.Lingers || !workflow.WaitsAtMergeGate(gate) ||
				gate.State != workflow.TaskRunning || !gate.JoinBlocked || gate.JoinAttempt != 1 ||
				gate.JoinedHead != joinTaskHead || !gate.ReadComparedKnown {
				t.Fatalf("invalid blocked gate fixture: state = %+v, gate = %+v", before, gate)
			}
			requireLoadedJoinInputs(t, "read compared", gate.ReadCompared, map[string]string{"upstream": joinWorkHead})
			requireLoadedJoinInputs(t, "read coverage", gate.JoinedInputs, map[string]string{
				"head:default": joinTaskHead,
				"read:default": record.ReadInputsDigest(map[string]string{"upstream": joinWorkHead}),
			})
			requireGateSnapshot(t, "join snapshot", gate.GateSnapshot, workflow.GateSnapshot{
				Present: true, Head: joinTaskHead, Generation: 7, Compared: []workflow.Input{{Key: "upstream", Head: joinWorkHead}},
			})
			if !slices.ContainsFunc(before.Rows, func(row workflow.Row) bool {
				return row.Task == "default" && row.Place == 1 && row.Role == workflow.Tester && row.Completed != 0 && row.Verdict == "pass"
			}) || !slices.ContainsFunc(before.Runs, func(run workflow.Run) bool {
				return run.Task == "default" && run.Place == 1 && run.Role == workflow.Tester && run.Entry == 1
			}) {
				t.Fatalf("fixture lacks the completed tester and its run: rows = %+v, runs = %+v", before.Rows, before.Runs)
			}
			requireGateWorkTold(t, before, false)

			const why = "task default of LEGION-208 still lacks required work after its join: inputs not contained: upstream=3333333333333333333333333333333333333333. Resolve the join conflict or stop the task."
			result := r.apply("blocked-gate-first", event)
			if result.Repeat {
				t.Fatal("the first settle was not applied")
			}
			var notices []workflow.Notice
			for _, effect := range workflowEffects(result.Effects) {
				if effect.Kind == workflow.EffectNotice {
					notices = append(notices, effect.Notice)
				}
				if effect.Kind == workflow.EffectJoin || effect.Kind == workflow.EffectReadInputs {
					t.Fatalf("blocked standing read emitted work: %+v", effect)
				}
			}
			if len(notices) != 1 || notices[0].To != before.Owner || notices[0].Kind != "task-join-failed" ||
				notices[0].Task != "default" || notices[0].Place != 1 || notices[0].Why != why {
				t.Fatalf("first settle notices = %+v, want one owner notice with %q", notices, why)
			}
			wantNotice := record.Notice{Kind: record.TaskJoinFailedNotice, Role: claim.RoleArchitect, Phase: phase.Testing, Reason: why}
			r.requireNotice(wantNotice)
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				keys, err := record.ProcessedUnder(ctx, tx, workflow.ToldGateStalled, "LEGION-208:7:")
				if err != nil {
					return err
				}
				if !slices.Equal(keys, []string{"LEGION-208:7:default:1"}) {
					return fmt.Errorf("persisted stalled keys = %v, want [LEGION-208:7:default:1]", keys)
				}
				return nil
			})

			for _, key := range []string{"blocked-gate-second", "blocked-gate-third"} {
				// Each apply uses a new runner, and Load must recover the mark from Postgres.
				loaded := r.load(event)
				requireGateWorkTold(t, loaded, true)
				retryGate := gateWorkTask(t, loaded)
				if !workflow.WaitsAtMergeGate(retryGate) || retryGate.State != workflow.TaskRunning ||
					!retryGate.JoinBlocked || retryGate.JoinAttempt != 1 || retryGate.JoinedHead != joinTaskHead || !retryGate.ReadComparedKnown {
					t.Fatalf("%s reloaded a different gate: %+v", key, retryGate)
				}
				requireLoadedJoinInputs(t, "retry read compared", retryGate.ReadCompared, map[string]string{"upstream": joinWorkHead})
				requireLoadedJoinInputs(t, "retry read coverage", retryGate.JoinedInputs, map[string]string{
					"head:default": joinTaskHead,
					"read:default": record.ReadInputsDigest(map[string]string{"upstream": joinWorkHead}),
				})
				requireGateSnapshot(t, "retry join snapshot", retryGate.GateSnapshot, workflow.GateSnapshot{
					Present: true, Head: joinTaskHead, Generation: 7, Compared: []workflow.Input{{Key: "upstream", Head: joinWorkHead}},
				})
				retry := r.apply(key, event)
				if retry.Repeat {
					t.Fatalf("%s reused an earlier fact", key)
				}
				for _, effect := range workflowEffects(retry.Effects) {
					if effect.Kind == workflow.EffectNotice || effect.Kind == workflow.EffectJoin || effect.Kind == workflow.EffectReadInputs {
						t.Fatalf("%s emitted another notice or work: %+v", key, effect)
					}
				}
				r.requireNotice(wantNotice)
			}

			// A new passed input is not the snapshot that the failed join tried.
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				if err := record.NewStore().SetPassedHead(ctx, tx, issueKey, 7, "upstream", joinOtherAttestationHead); err != nil {
					return err
				}
				return record.NewStore().SetJoinedHeads(ctx, tx, issueKey, 7, "upstream", joinOtherAttestationHead,
					map[string]string{"head:upstream": joinOtherAttestationHead})
			})
			changed := r.load(event)
			requireGateWorkTold(t, changed, true)
			if gate = gateWorkTask(t, changed); gate.ReadComparedKnown || !gate.JoinBlocked {
				t.Fatalf("the changed input must invalidate the old read, not clear the conflict: %+v", gate)
			}
			result = r.apply("blocked-gate-changed-input", event)
			if result.Repeat {
				t.Fatal("the changed-input settle was not applied")
			}
			var joins []workflow.Join
			for _, effect := range workflowEffects(result.Effects) {
				if effect.Kind == workflow.EffectNotice {
					t.Fatalf("changed input emitted another notice: %+v", effect)
				}
				if effect.Kind == workflow.EffectJoin {
					joins = append(joins, effect.Join)
				}
			}
			if len(joins) != 1 || joins[0].Task != "default" || joins[0].Attempt != 2 || joins[0].Snapshot.Head != joinTaskHead {
				t.Fatalf("changed input joins = %+v, want attempt 2 of default", joins)
			}
			requireGateSnapshot(t, "new join snapshot", joins[0].Snapshot, workflow.GateSnapshot{
				Present: true, Head: joinTaskHead, Generation: 7, Compared: []workflow.Input{{Key: "upstream", Head: joinOtherAttestationHead}},
			})
			branches := payloads[record.TaskBranch](r, record.OutboxKindTaskBranch)
			if len(branches) != 1 || branches[0].Generation != 7 || branches[0].Task != "default" ||
				branches[0].Attempt != 2 || branches[0].ReadAttestations {
				t.Fatalf("queued task branches = %+v, want the new join at attempt 2", branches)
			}
			after := r.load(event)
			requireGateWorkTold(t, after, true)
			if gate = gateWorkTask(t, after); gate.Wait != workflow.WaitJoin || gate.JoinAttempt != 2 {
				t.Fatalf("reloaded gate = %+v, want a wait for join attempt 2", gate)
			}
			requireGateSnapshot(t, "reloaded join snapshot", gate.GateSnapshot, workflow.GateSnapshot{
				Present: true, Head: joinTaskHead, Generation: 7, Compared: []workflow.Input{{Key: "upstream", Head: joinOtherAttestationHead}},
			})
			r.requireNotice(wantNotice)
		})
	}
}
