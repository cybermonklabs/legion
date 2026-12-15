import Cores.AcceptCore.Workflow.AwaitTransport

/-!
# A `Delivered` that closes its task and silently drops another owed task

doc.go:372-373: "Delivered closes, as delivered, the wait of the owed task its Effect owed, and drops it"; it says
nothing of any other owed task, which stays owed (doc.go:103-104: Owed is "each task owed to a claim whose wait is
open"). `DeliveredCloses` (`C5Answers.lean:133-139`) asks a close of the delivered task and that no owed task of the
output holds the delivered `Effect`; it does not say the output keeps the other owed tasks, nor anything else of the
state.

`s0`: task `a` owed its implementer step (effect 9) and task `b` owed its implementer step (effect 10). `dropsOther` is
`Workflow.step` except at one input, the delivery of effect 9 in `s0`: it emits the copy's effects (the close of 9) and
leaves `Owed` empty, dropping `b`'s owed task with no effect. It satisfies `ValidReportAdvances` and all fifteen
statements of `Transport.AllC5` (`satisfies_all`). After the copy's step, the delivery of effect 10 closes `b`'s wait;
after `dropsOther`, it changes nothing, so `b`'s obligation, open in the composed step, never closes
(`other_owed_lost`).

The other plant the task names, a `Delivered` that also closes `b`'s wait (`closesBoth`), is caught:
`CloseOnlyAtOutcome` refuses a `delivered` close of an effect the event does not name (`closes_both_refuted`).
-/

namespace AccCoreWf.AwaitDeliveredDrops

open Workflow AwaitAgentRepeat AccCoreWf.Await

def taskB : Task :=
  { (default : Task) with
    id := "b", «at» := 1, state := TaskRunning,
    line := [{ (default : LineStep) with phase := Implementing, role := Implementer, claim := "j", implements := true }] }

def owedB : Owed := { effect := 10, claim := "j", task := "b", place := 1, role := Implementer, entry := 1 }

/-- Task `a` owed its implementer step by effect 9, task `b` its implementer step by effect 10. -/
def s0 : State :=
  { C5Witness.at_ 2 with
    tasks := (C5Witness.at_ 2).tasks ++ [taskB],
    owed := [C5Witness.owedAt 2 Implementer "i", owedB], lastEffect := 10 }

def e0 : Event := NewDelivered 300 9

/-- The copy, but the delivery of effect 9 in `s0` leaves no task owed. -/
def dropsOther (s : State) (e : Event) : State × List Effect :=
  if s = s0 ∧ e = e0 then ({ (step s e).1 with owed := [] }, (step s e).2) else step s e

theorem other {s : State} {e : Event} (h : ¬ (s = s0 ∧ e = e0)) : dropsOther s e = step s e := by
  simp only [dropsOther, h, ↓reduceIte]

theorem at_point : dropsOther s0 e0 = ({ (step s0 e0).1 with owed := [] }, (step s0 e0).2) := by
  simp only [dropsOther, and_self, ↓reduceIte]

/-- The case: the copy closes effect 9 alone and keeps `b`'s owed task; `dropsOther` emits the same and keeps none. -/
theorem case_facts :
    (step s0 e0).2.map (fun f => (f.kind, f.close.episode, f.close.outcome)) =
      [(EffectClose, 9, Core.Delivered)] ∧
    (step s0 e0).1.owed = [owedB] ∧ (dropsOther s0 e0).1.owed = [] ∧ (dropsOther s0 e0).2 = (step s0 e0).2 := by
  rw [at_point]
  decide +kernel

theorem satisfies_all : ValidReportAdvances dropsOther ∧ AccWf.Transport.AllC5 dropsOther := by
  have hk0 : PointKind e0 := Or.inr (Or.inl rfl)
  have hne : (step s0 e0).2 ≠ [] := by decide +kernel
  refine ⟨vra_of_point dropsOther s0 e0 (pointKind_not_report hk0) (fun s e h => other h), ?_⟩
  refine c5_of_point dropsOther s0 e0 hk0 (fun s e h => other h) (by rw [at_point]) hne ?_ ?_
  · refine dc_of_point dropsOther s0 e0 (fun s e h => other h) fun _ => ⟨?_, fun h => ?_⟩
    · rw [at_point]
      decide +kernel
    · exact absurd rfl (h (C5Witness.owedAt 2 Implementer "i") (by decide))
  · exact again_of_point dropsOther s0 e0 (fun s e h => other h) hne fun h => absurd h (by decide)

/-- `b`'s owed task is lost: after the copy's step the delivery of effect 10 closes its wait `delivered`; after
`dropsOther` the same delivery changes nothing. -/
theorem other_owed_lost :
    (step (step s0 e0).1 (NewDelivered 400 10)).2.any
      (fun f => f.kind == EffectClose && f.close.episode == 10 && f.close.outcome == Core.Delivered) = true ∧
    step (dropsOther s0 e0).1 (NewDelivered 400 10) = ((dropsOther s0 e0).1, []) := by
  rw [at_point]
  decide +kernel

/-- The other plant: the delivery of effect 9 in `s0` also closes `b`'s wait (effect 10) as delivered. -/
def closeB : Effect :=
  { (default : Effect) with
    id := 12, kind := EffectClose,
    close := { kind := ObligationStep, subject := subjectOf "L-7" "b" 1 Implementer 1, episode := 10,
               outcome := Core.Delivered } }

def closesBoth (s : State) (e : Event) : State × List Effect :=
  if s = s0 ∧ e = e0 then ({ (step s e).1 with owed := [], lastEffect := 12 }, (step s e).2 ++ [closeB])
  else step s e

/-- `CloseOnlyAtOutcome` catches it: a step close `delivered` names the event's `Effect`. -/
theorem closes_both_refuted : ¬ CloseOnlyAtOutcome closesBoth := by
  intro h
  have hb : closesBoth s0 e0 = ({ (step s0 e0).1 with owed := [], lastEffect := 12 }, (step s0 e0).2 ++ [closeB]) := by
    simp only [closesBoth, and_self, ↓reduceIte]
  have hm : closeB ∈ (closesBoth s0 e0).2 := by rw [hb]; exact List.mem_append_right _ (List.mem_singleton_self _)
  rcases h s0 e0 closeB hm rfl with ⟨o, ho, hf, hc⟩ | ⟨hk, -⟩
  · have hep : o.effect = 10 := (congrArg Core.Close.episode hf).symm
    rcases hc with ⟨-, -, he⟩ | ⟨ho', -⟩
    · rw [hep] at he
      exact absurd he (by decide)
    · exact absurd ho' (by decide)
  · exact absurd hk (by decide)

/-- info: 'AccCoreWf.AwaitDeliveredDrops.case_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_facts
/-- info: 'AccCoreWf.AwaitDeliveredDrops.satisfies_all' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms satisfies_all
/-- info: 'AccCoreWf.AwaitDeliveredDrops.other_owed_lost' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms other_owed_lost
/--
info: 'AccCoreWf.AwaitDeliveredDrops.closes_both_refuted' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms closes_both_refuted

end AccCoreWf.AwaitDeliveredDrops
