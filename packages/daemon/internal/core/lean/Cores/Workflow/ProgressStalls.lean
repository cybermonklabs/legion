import Cores.Workflow.ProgressClose

namespace Workflow.Progress

def PassReadHead (s : State) : Prop :=
  ∀ a ∈ s.evidence, a.verdict = VerdictPass → a.readHead ≠ ""

structure Kept (s : State) : Prop where
  passReadHead : PassReadHead s

namespace Stalls

instance heldStartExists (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩

instance (u : Task) : Decidable (Rows.ImplementsAtSteps u) := by unfold Rows.ImplementsAtSteps; infer_instance
instance (s : State) : Decidable (Rows.Contract s) := by unfold Rows.Contract; infer_instance
instance (s : State) : Decidable (OneMerge s) := by unfold OneMerge; infer_instance
instance (s : State) : Decidable (OwesApart s) := by unfold OwesApart; infer_instance
instance (s : State) : Decidable (EntriesBelow s) := by unfold EntriesBelow; infer_instance
instance (s : State) : Decidable (RunsApart s) := by unfold RunsApart; infer_instance
instance (s : State) (o : Owe) : Decidable (StartMatches s o) := by unfold StartMatches; infer_instance
instance (s : State) (e : Event) : Decidable (EventOK s e) := by unfold EventOK; infer_instance
instance (l : List Effect) : Decidable (IdsPositive l) := by unfold IdsPositive; infer_instance
instance (s : State) (t : Task) : Decidable (IdleCarried s t) := by unfold IdleCarried; infer_instance
instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried; infer_instance
instance (P : List (String × Int64)) (s : State) : Decidable (Ledger P s) := by unfold Ledger; infer_instance
instance (s : State) : Decidable (Occupants s) := by unfold Occupants; infer_instance
instance (s : State) : Decidable (NoHolds s) := by unfold NoHolds; infer_instance
instance (s : State) (t : Task) : Decidable (OpenTask s t) := by unfold OpenTask; infer_instance

instance (s : State) : Decidable (PassReadHead s) := by unfold PassReadHead; infer_instance
instance (s : State) : Decidable (Kept s) := decidable_of_iff (PassReadHead s) ⟨fun h => ⟨h⟩, fun h => h.1⟩

/-- `Contract` of a concrete state, the needs ranked by `r`: every other part is decided. -/
syntax "contract_dec " term : tactic
macro_rules
  | `(tactic| contract_dec $r) =>
    `(tactic| (unfold Contract; refine ⟨?_, ?_, ?_, ⟨$r, ?_⟩, ?_⟩ <;>
      (try unfold MemberContract) <;> decide +kernel))

/-- `Inv` of a concrete state, the needs ranked by `r`. -/
syntax "inv_dec " term : tactic
macro_rules
  | `(tactic| inv_dec $r) =>
    `(tactic| (unfold Inv; exact ⟨by contract_dec $r, by decide +kernel, by decide +kernel, by decide +kernel⟩))

theorem idle_other_no_move {reaches : Notice → Prop} {s : State} {t : Task} (hI : Idle t) (hO : ¬ StartOwed s t)
    (hR : ¬ ReportOwed s t) (hA : phaseAt t ≠ Accepting) (hP : phaseAt t ≠ Implementing) (hM : phaseAt t ≠ Merging)
    (h0 : t.«at» ≠ 0) : ¬ NextMove reaches s t := by
  have hs : t.state = TaskRunning := hI.1
  have hw : t.wait = "" := hI.2
  have hnp : t.state ≠ TaskPassed := by rw [hs]; decide +kernel
  have hna : t.wait ≠ WaitAttestation := by rw [hw]; decide +kernel
  intro h
  cases h with
  | owed _ ho => exact hO ho
  | held _ _ hw' => rw [hw] at hw'; exact absurd hw' (by decide +kernel)
  | report _ hr => exact hR hr
  | read ha _ => rcases ha with ha | ha
                 · exact hnp ha
                 · exact hna ha.2
  | join _ hw' => rw [hw] at hw'; exact absurd hw' (by decide +kernel)
  | waitsOn ha _ _ => rcases ha with ha | ha
                      · exact hnp ha
                      · exact hna ha.2
  | notice _ hn _ =>
    cases hn with
    | acceptance _ hp => exact hA hp
    | pullRequestElsewhere _ hp _ => exact hP hp
    | mergedIntoIssueBase _ hp => exact hM hp
    | closeHeld _ hp => exact hM hp
    | pullRequestClosed _ hp => exact hM hp
  | mergeQueued hq => exact hM hq.2.1
  | needsWait hu => exact h0 hu.2.2
  | startReady _ hu => exact h0 hu.2.2


end Stalls
end Workflow.Progress
