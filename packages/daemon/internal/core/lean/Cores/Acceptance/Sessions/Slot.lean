import Cores.Sessions.Proofs
import Cores.Sessions.Faults.Common

/-!
# Acceptance: what the sessions part of `slot_holders_justified` lets through

1. `dropReturn` is the copy's step with every `return_slot` removed, except the one clause 2 asks
   for at a late `admitted`. A park's allocation then never goes back to admission after its
   release (v51 R36: "keep the allocation counted until the work is safe. Then return the
   capacity."). The statement reads the slot from the state's fields alone (`Issue.admission`,
   `Op.admission`, `Op.phase`), so `SlotHoldersJustified dropReturn` holds
   (`dropReturn_slot_holders_justified`); `dropReturn_never_returns` shows the run, and
   `step_returns` is the control.
2. `unwanted_keeps_slot`: the copy itself keeps an admitted workflow issue's allocation for 72 hours
   after the plan wants none of its agents (v51's form of a suspension: "a person or the project
   controller changes the desired state"), with no session starting or running and no
   `return_slot`; the statement holds there (`unwanted_accepted`), since it reads only issues in
   backlog.
3. `late_unknown_unchecked`: clause 2 asks for the `return_slot` of a late `admitted` only when the
   issue has a record; `doc.go` says an `admitted` of an issue with no record is given back too.
-/

namespace Sessions.Acceptance.Slot

open Sessions Sessions.Faults

def keepReturn (e : Event) (x : Effect) : Bool :=
  x.kind != EffectReturnSlot || (e.kind == EventAdmitted && x.returnSlot == e.admitted)

def dropReturn : StepFn := fun l s e => ((step l s e).1, (step l s e).2.filter (keepReturn e))

theorem dropReturn_fst (l : Limits) (s : State) (e : Event) : (dropReturn l s e).1 = (step l s e).1 := by
  simp only [dropReturn]

theorem reach_dropReturn {l : Limits} {s : State} (h : Reach dropReturn l s) : Reach step l s := by
  induction h with
  | init => exact .init
  | step e _ ih => rw [dropReturn_fst]; exact .step e ih

theorem dropReturn_slot_holders_justified : SlotHoldersJustified dropReturn := by
  intro l s e hr
  have h := slot_holders_justified l s e (reach_dropReturn hr)
  dsimp only [dropReturn] at h ⊢
  generalize step l s e = R at h ⊢
  obtain ⟨h1, h2, h3⟩ := h
  refine ⟨h1, ?_, ?_⟩
  · intro hk hn hl
    obtain ⟨x, hx, hxk, hxe⟩ := h2 hk hn hl
    exact ⟨x, List.mem_filter.2 ⟨hx, by simp [keepReturn, hk, hxe]⟩, hxk, hxe⟩
  · intro x hx
    exact h3 x (List.mem_filter.1 hx).1

/-- The park's save (effect 1) is good; the release (effect 2) releases the pod. -/
def savedOk : Event := { kind := EventSaved, «at» := 4, saved := { effect := 1, ok := true } }
def releasedOk : Event := { kind := EventReleased, «at» := 5, released := { effect := 2, outcome := ReleaseReleased } }
def parkRun : List Event := keptPrefix ++ [savedOk, releasedOk]

def returns (fx : List Effect) : List Admitted := (fx.filter (·.kind == EffectReturnSlot)).map (·.returnSlot)

/-- The planted step releases the parked pod and never gives allocation 7 back. -/
theorem dropReturn_never_returns :
    returns (run dropReturn lf {} parkRun).2 = [] ∧
    ((run dropReturn lf {} parkRun).1.issue? "I").map (fun i => (i.status, i.admission, i.op.phase, i.op.admission)) =
      some (Backlog, 0, PhaseReleased, 7) ∧
    ((run dropReturn lf {} parkRun).2.filter (·.kind == EffectReleasePod)).length = 1 := by
  decide +kernel

/-- Control: the unchanged step gives allocation 7 back at the release. -/
theorem step_returns : returns (run step lf {} parkRun).2 = [{ issue := "I", admission := 7 }] := by
  decide +kernel

/-! ## The copy keeps the slot of an issue whose plan wants none of its agents -/

def drive (f : StepFn) (l : Limits) : State → List (State → Event) → State × List Effect
  | s, [] => (s, [])
  | s, m :: ms =>
    let r := f l s (m s)
    let r' := drive f l r.1 ms
    (r'.1, r.2 ++ r'.2)

def stopEffect (s : State) : Core.EffectID := ((s.agent? "w").map (·.effect)).getD 0

/-- An admitted issue, its worker started and ready; the plan then wants no agent of it; the stop
is answered; 72 hours pass. -/
def unwanted : List (State → Event) :=
  [fun _ => issueIn 1 "I" Workflow 1 "p", fun _ => podSeen 1 "I" "p" "u" "v", fun _ => admit 2 "I" 7,
   fun _ => want 3 "w" "I" stepWant] ++ (boot 4 "w" 1).map (fun e _ => e) ++
  [fun _ => want 5 "w" "I" [],
   fun s => { kind := EventStopped, «at» := 6, stopped := { effect := stopEffect s, outcome := StopStopped } },
   fun _ => { kind := EventTick, «at» := 259200006 }]

theorem unwanted_keeps_slot :
    ((drive step lf {} unwanted).1.issue? "I").map (fun i => (i.status, i.admission)) = some (Workflow, 7) ∧
    ((drive step lf {} unwanted).1.agents.all fun a => !(drive step lf {} unwanted).1.wanted a && !live a.proc) = true ∧
    returns (drive step lf {} unwanted).2 = [] := by
  decide +kernel

theorem unwanted_accepted : SlotHoldersJustified step := slot_holders_justified

/-! ## Clause 2 and an issue with no record -/

/-- At an `admitted` of an issue the state has no record of, clause 2's premise is false, so the
clause asks for no `return_slot`. -/
theorem late_unknown_unchecked :
    ¬ ((({} : State).issue? (admit 1 "X" 9).admitted.issue).any (·.status != Workflow) = true) := by
  decide

#print axioms dropReturn_slot_holders_justified
#print axioms dropReturn_never_returns
#print axioms step_returns
#print axioms unwanted_keeps_slot
#print axioms late_unknown_unchecked

end Sessions.Acceptance.Slot
