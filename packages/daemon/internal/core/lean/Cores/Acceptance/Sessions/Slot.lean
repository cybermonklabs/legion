import Cores.Sessions.Faults.Common

/-!
# Acceptance: what the sessions part of `slot_holders_justified` lets through

1. `dropReturn` is the copy's step with every `return_slot` removed but the one of a late `admitted`.
   A park's allocation then never goes back after its release (v51 R36: "keep the allocation counted
   until the work is safe. Then return the capacity."). At 5139013039e7 the statement read the slot
   from the state's fields alone and `dropReturn` met it. It now asks that a park's allocation leave
   the park only by a `return_slot` or to the issue's new run (`dropReturn_breaks_slots`);
   `dropReturn_never_returns` is the planted run, `step_returns` the control.
2. `late_unknown`: at 5139013039e7 the clause on a late `admitted` asked for its `return_slot` only
   when the issue had a record; doc.go:59-61 gives back an `admitted` of an issue with no record too.
   `keepUnknown` drops exactly that return; it now breaks the statement (`keepUnknown_breaks_slots`),
   and the copy returns it (`step_returns_unknown`, the control).
3. `copy_leaks_park_allocation`: the copy itself breaks the statement. A move to backlog while a
   re-admitted park's restore is in flight writes the new run's admission over the allocation the
   operation keeps for the park to come (`ops.go:35`, Step.lean:538), which is then never given back.
   A defect of LEGION's Go, sent with the failing Go test `infra-6532/backlog-allocation-test`.
4. `unwanted_keeps_slot`: the copy keeps an admitted workflow issue's allocation for 72 hours after the
   plan wants none of its agents. The workflow issue's slot is the admission core's rule (the spec's
   problem table gives L9, "a stopped task keeps a slot", to admission; the design's table of cores
   gives `slot_holders_justified` to `step-admission`), which this head does not have; no theorem
   here claims the sessions core covers it.
-/

namespace Sessions.Acceptance.Slot

open Sessions Sessions.Faults

def keepReturn (e : Event) (x : Effect) : Bool :=
  x.kind != EffectReturnSlot || (e.kind == EventAdmitted && x.returnSlot == e.admitted)

def dropReturn : StepFn := fun l s e => ((step l s e).1, (step l s e).2.filter (keepReturn e))

/-- The park's save (effect 1) is good; the release (effect 2) releases the pod. -/
def savedOk : Event := { kind := EventSaved, «at» := 4, saved := { effect := 1, ok := true } }
def releasedOk : Event := { kind := EventReleased, «at» := 5, released := { effect := 2, outcome := ReleaseReleased } }
def parkRun : List Event := keptPrefix ++ [savedOk, releasedOk]

def returns (fx : List Effect) : List Admitted := (fx.filter (·.kind == EffectReturnSlot)).map (·.returnSlot)

theorem dropReturn_breaks_slots : ¬ SlotHoldersJustified dropReturn := by
  intro h
  have h1 := (h.2 lf _ releasedOk (reach_of_events dropReturn lf (keptPrefix ++ [savedOk]))).2.2.2.1
  revert h1
  decide +kernel

/-- The planted step releases the parked pod and never gives allocation 7 back. -/
theorem dropReturn_never_returns :
    returns (run dropReturn lf {} parkRun).2 = [] ∧
    ((run dropReturn lf {} parkRun).1.issue? "I").map (fun i => (i.status, i.admission, i.op.phase, i.op.admission)) =
      some (Backlog, 0, PhaseReleased, 7) ∧
    ((run dropReturn lf {} parkRun).2.filter (·.kind == EffectReleasePod)).length = 1 := by
  decide +kernel

/-- Control: the copy's step gives allocation 7 back at the release. -/
theorem step_returns : returns (run step lf {} parkRun).2 = [{ issue := "I", admission := 7 }] := by
  decide +kernel

/-! ## A late `admitted` of an issue with no record -/

def lateUnknown : Event := admit 1 "X" 9

/-- The copy's step with the `return_slot` of an `admitted` of an issue it has no record of dropped. -/
def keepUnknown : StepFn := fun l s e =>
  if e.kind == EventAdmitted && (s.issue? e.admitted.issue).isNone then
    ((step l s e).1, (step l s e).2.filter (·.kind != EffectReturnSlot))
  else step l s e

theorem keepUnknown_breaks_slots : ¬ SlotHoldersJustified keepUnknown := by
  intro h
  have h1 := (h.2 lf {} lateUnknown .init).2.1
  revert h1
  decide +kernel

/-- Control: the copy gives the late admission of an issue with no record back. -/
theorem step_returns_unknown : returns (step lf {} lateUnknown).2 = [{ issue := "X", admission := 9 }] := by
  decide +kernel

/-! ## The copy writes over a park's allocation -/

def drive (f : StepFn) (l : Limits) : State → List (State → Event) → State × List Effect
  | s, [] => (s, [])
  | s, m :: ms =>
    let r := f l s (m s)
    let r' := drive f l r.1 ms
    (r'.1, r.2 ++ r'.2)

def opEffect (s : State) : Core.EffectID := ((s.issue? "I").map (·.op.effect)).getD 0

/-- A park saved and released (7 given back); the issue returns and is admitted as 8, which starts
the restore; a move to backlog keeps 8 for the park to come; the issue returns and is admitted as 9. -/
def leakPrefix : List (State → Event) :=
  [fun _ => issueIn 1 "I" Workflow 1 "p", fun _ => podSeen 1 "I" "p" "u" "v", fun _ => admit 2 "I" 7,
   fun _ => issueIn 3 "I" Backlog 1 "p",
   fun s => { kind := EventSaved, «at» := 4, saved := { effect := opEffect s, ok := true } },
   fun s => { kind := EventReleased, «at» := 5, released := { effect := opEffect s, outcome := ReleaseReleased } },
   fun _ => issueIn 6 "I" Workflow 1, fun _ => admit 7 "I" 8, fun _ => issueIn 8 "I" Backlog 1,
   fun _ => issueIn 9 "I" Workflow 1, fun _ => admit 10 "I" 9]

/-- The last state of `drive`, one event at a time. -/
def driveState (l : Limits) : State → List (State → Event) → State
  | s, [] => s
  | s, m :: ms => driveState l (step l s (m s)).1 ms

theorem driveState_reach (l : Limits) (s : State) (ms : List (State → Event)) (h : Reach step l s) :
    Reach step l (driveState l s ms) := by
  induction ms generalizing s with
  | nil => rw [driveState]; exact h
  | cons m ms ih => rw [driveState]; exact ih _ (Reach.step (m s) h)

def leakState : State := driveState lf {} leakPrefix

def secondBacklog : Event := issueIn 11 "I" Backlog 1

/-- The second move to backlog leaves the operation holding 9 and gives 8 back nowhere. -/
theorem leak_facts :
    (leakState.issue? "I").map (fun i => (i.admission, i.op.kind, i.op.phase, i.op.admission, i.op.then)) =
      some (9, OpPark, PhaseRestoring, 8, OpPark) ∧
    ((step lf leakState secondBacklog).1.issue? "I").map (fun i => (i.op.admission, i.op.then)) = some (9, OpPark) ∧
    returns (step lf leakState secondBacklog).2 = [] := by
  decide +kernel

theorem copy_leaks_park_allocation : ¬ SlotHoldersJustified step := by
  intro h
  have h1 := (h.2 lf leakState secondBacklog (driveState_reach lf {} leakPrefix .init)).2.2.2.1
  revert h1
  decide +kernel

/-! ## The copy keeps the slot of a workflow issue whose plan wants none of its agents -/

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

/-- info: 'Sessions.Acceptance.Slot.dropReturn_breaks_slots' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms dropReturn_breaks_slots

/-- info: 'Sessions.Acceptance.Slot.dropReturn_never_returns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms dropReturn_never_returns

/-- info: 'Sessions.Acceptance.Slot.step_returns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_returns

/-- info: 'Sessions.Acceptance.Slot.keepUnknown_breaks_slots' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms keepUnknown_breaks_slots

/-- info: 'Sessions.Acceptance.Slot.step_returns_unknown' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_returns_unknown

/-- info: 'Sessions.Acceptance.Slot.leak_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms leak_facts

/-- info: 'Sessions.Acceptance.Slot.copy_leaks_park_allocation' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_leaks_park_allocation

/-- info: 'Sessions.Acceptance.Slot.unwanted_keeps_slot' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unwanted_keeps_slot

end Sessions.Acceptance.Slot
