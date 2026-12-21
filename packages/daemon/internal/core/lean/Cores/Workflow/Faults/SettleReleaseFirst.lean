import Cores.Workflow.SettleDetermined

/-!
# SettleReleaseFirst: a `Settle` that releases the held retro before it ends the runs that are over

doc.go's `Settle` ends the open runs that are over before it releases a task held for its children at its retro.
This copy of `settle` runs the release first, then the copy's other passes in their order. In `settleState` task `a`
is held at its retro, so the run of its retro place is over and the rule ends it; released first, `a` stands in that
step and the run stays open. The settle statement (`SettlePassesAt`, read by `settle_passes`) refutes it: it fixes
every `Settle`'s answer as the copy's (`SettleDetermined.settle_fixed`), and at `settleState` the copy writes the
stopped `end_step` of `a`'s retro run where the fault writes none.
-/

namespace Workflow.Faults.SettleReleaseFirst

open Workflow SettlePasses

/-- `settle` with the release before the run end. -/
def settle (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := releaseVerifying { s, effects := [], «at» := at_ }
  let st := settleMergeFinishes
    (returnLacking (joinCarried (endOverRuns (releaseHeldRetro (settleAttestations st)) none)))
  (st.s, st.effects)

/-- The fault: the copy, its `Settle` releasing first. -/
def releaseFirst (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventSettle then settle s e.«at» else step s e

/-- The settle statement refutes the fault: at `settleState` the copy's `Settle` writes the stopped `end_step` of
`a`'s retro run, and the fault's writes none. -/
theorem refutes : ¬ SettlePassesAt releaseFirst := by
  intro h
  have hfix := SettleDetermined.settle_fixed h settleState (NewSettle 300) rfl (by decide)
  have hE := congrArg (fun o : State × List Effect => o.2.any (fun e => e.kind == EffectEndStep)) hfix
  exact absurd hE (by decide +kernel)

/-- info: 'Workflow.Faults.SettleReleaseFirst.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.SettleReleaseFirst
