import Cores.Acceptance.Settle.Common

/-!
# A rejoin that keeps the task's owed tasks is no settle

doc.go "To settle the attestations": a task that implements nothing "goes back to its first attesting place, running,
its Pass and JoinAttempt raised, its owed tasks mooted as entry superseded, and its join asked (join)". At `e6eeae09`
nothing in `settle_moves` or `AttestationsSettled` read `Owed`, so `keepOut` met both. They now carry the chain of the
pass's steps (`SettleAttest.SettleStep`), whose rejoin is `rejoinedFrom`: the owed tasks of the rejoined task are mooted
and leave `Owed`.

`rejoinOwedCase` is `rejoinCase` with one task owed for `a`. The copy moots it (one `moot` effect, `Owed` empty) and
asks the join (`rejoin_facts`, `keepOut_settle_differs`, the controls). `keepOut` rejoins `a` and asks the join but keeps
`Owed` and emits no moot; `keepOut_is_not_a_settle` states that the chain refuses it.
-/

namespace Workflow.Acceptance.Settle.RejoinKeepsOwed

open Workflow SettleFrame SettleAttest SettlePasses Acceptance.Settle

def rejoinOwedCase : Stepping :=
  { rejoinCase with s.owed := [{ effect := 1, claim := "c", task := "a", place := 1, role := Tester, entry := 1 }] }

def keepOut : Stepping :=
  { rejoinOwedCase with
    s.tasks := [rejoinOwedCase.s.tasks.getD 0 default, Rejoined (rejoinOwedCase.s.tasks.getD 1 default)],
    effects := (settleAttestations rejoinOwedCase).effects.filter (·.kind == EffectJoin) }

/-- The rule's rejoin clause binds `a`; the copy rejoins it as `keepOut` does, moots its owed task and empties
`Owed`; `keepOut` keeps the owed task and emits only the join. -/
theorem rejoin_facts :
    RejoinsIdle rejoinOwedCase.s (rejoinOwedCase.s.tasks.getD 1 default) ∧
    (settleAttestations rejoinOwedCase).s.tasks = keepOut.s.tasks ∧
    (settleAttestations rejoinOwedCase).s.owed = [] ∧
    (settleAttestations rejoinOwedCase).effects.map (·.kind) = [EffectMoot, EffectJoin] ∧
    keepOut.s.owed.length = 1 ∧ keepOut.effects.map (·.kind) = [EffectJoin] := by
  decide +kernel

/-- The planted `settle` ends with the task still owed for `a`; the copy's with none. (Both owe `i`'s start too: `i`
passed and no run of it stands, so the settle's last pass returns it, LEGION's decision of 2026-12-17 06:33Z.) -/
theorem keepOut_settle_differs :
    ((settleWith (patched rejoinOwedCase keepOut) rejoinOwedCase.s rejoinOwedCase.«at»).1.owed.filter
      (·.task == "a")).length = 1 ∧
    ((settle rejoinOwedCase.s rejoinOwedCase.«at»).1.owed.filter (·.task == "a")).length = 0 := by
  rw [settleWith_patched_at rejoinOwedCase keepOut rfl (releaseVerifying_of_none _ (by decide +kernel))]
  decide +kernel

/-- Along any chain of the pass's steps from `rejoinOwedCase`, `i` is left and `a` rejoins, so the pass ends with no
task owed. -/
theorem chain_moots (A : Stepping) (h : SettleChain rejoinOwedCase A) : A.s.owed = [] := by
  obtain ⟨X, hK, -, ht, hend, hs, -⟩ := h
  have hlen : (finishedTasks rejoinOwedCase.s).length = 2 := by decide +kernel
  rw [hlen] at hend hs
  have h0 := hs 0 (by decide)
  have h1 := hs 1 (by decide)
  unfold SettleStep at h0 h1
  dsimp only at h0 h1
  have hL0 := left_by_rule (s := rejoinOwedCase.s) (t := rejoinOwedCase.s.tasks.getD 0 default) (by decide +kernel)
    (X 0).s
  have hX1 : X 1 = X 0 := h0.2.2 hL0.1 hL0.2
  have hX2 : X 2 = rejoinedFrom (X 1) 1 := (h1.1 (Or.inl (by decide +kernel))).1 (by decide +kernel)
  have hown : (X 0).s.owed = rejoinOwedCase.s.owed := by unfold Keeps3 at hK; rw [hK]
  have hid : ((X 0).s.tasks.getD 1 default).id = "a" := by rw [ht]; decide +kernel
  -- no task of the case verifies, so the rejoin is the rejoin, not the wait for a verifying
  have hv : aTaskVerifies (X 0).s.tasks = false := by rw [ht]; decide +kernel
  rw [← hend, hX2, hX1]
  unfold rejoinedFrom
  simp only [hv, Bool.false_eq_true, ↓reduceIte]
  try dsimp only
  rw [hown, hid]
  decide

/-- `keepOut` fails the chain, so the first pass of a `Settle` and `settle_moves`' statement with it. -/
theorem keepOut_is_not_a_settle :
    ¬ AttestationsSettled rejoinOwedCase keepOut ∧ ¬ SettleMovesFor (patched rejoinOwedCase keepOut) := by
  have hk : keepOut.s.owed ≠ [] := by decide
  refine ⟨?_, fun h => ?_⟩
  · rintro ⟨-, -, -, -, -, m, -, -, hr⟩
    exact hk (chain_moots keepOut (hr rfl rfl).2)
  · have hb := h rejoinOwedCase (by decide)
    rw [patched_bad] at hb
    obtain ⟨-, -, -, -, m, -, -, hr⟩ := hb
    exact hk (chain_moots keepOut (hr rfl rfl).2)

/--
info: 'Workflow.Acceptance.Settle.RejoinKeepsOwed.keepOut_is_not_a_settle' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms keepOut_is_not_a_settle

end Workflow.Acceptance.Settle.RejoinKeepsOwed
