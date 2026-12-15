import Cores.Acceptance.Settle.Common

/-!
# A rejoin that keeps the task's owed tasks meets `settle_moves` and `settle_passes`

doc.go:654-656: a task that implements nothing "goes back to its first attesting place, running, its Pass and
JoinAttempt raised, its owed tasks mooted as entry superseded, and its join asked (join)". `AttestRule`'s rejoin
clause (SettleAttest.lean:1094-1095) asks `outT = Rejoined T` and the join (`AsksJoin`); nothing in `settle_moves`
or `AttestationsSettled` reads `Owed` or asks the moot.

`rejoinOwedCase` is `rejoinCase` with one task owed for `a`. The copy moots it (one `moot` effect, `Owed` empty) and
asks the join. `keepOut` rejoins `a` and asks the join but keeps `Owed` and emits no moot.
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

theorem keepOut_settled : AttestationsSettled rejoinOwedCase keepOut :=
  settled_of rejoinOwedCase keepOut keepOut.effects (SettleKeeps.Kept.refl _) rfl rfl rfl rfl (by decide +kernel) rfl
    (by decide +kernel) (by decide +kernel)

theorem keepOut_moves : SettleMovesFor (patched rejoinOwedCase keepOut) := patched_moves keepOut_settled

theorem keepOut_passes : SettlePassesFor (settleWith (patched rejoinOwedCase keepOut)) :=
  patched_passes keepOut_settled

/-- The planted `settle` ends with the task still owed for `a`; the copy's with none. -/
theorem keepOut_settle_differs :
    (settleWith (patched rejoinOwedCase keepOut) rejoinOwedCase.s rejoinOwedCase.«at»).1.owed.length = 1 ∧
    (settle rejoinOwedCase.s rejoinOwedCase.«at»).1.owed.length = 0 := by
  rw [settleWith_patched_at _ _ rfl]
  decide +kernel

#print axioms rejoin_facts
#print axioms keepOut_settled
#print axioms keepOut_moves
#print axioms keepOut_passes
#print axioms keepOut_settle_differs

end Workflow.Acceptance.Settle.RejoinKeepsOwed
