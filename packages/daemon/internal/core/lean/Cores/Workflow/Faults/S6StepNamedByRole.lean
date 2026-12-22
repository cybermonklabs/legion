import Cores.Workflow.S6Cases

/-!
# S6StepNamedByRole: a move back's refusal that names a step by its line's role

`backward` here is the copy's move back before S6Words: its refusals name each step by its line's role
(`LineStep.role`), and list a task's steps by those roles with no key, where the engine names a step by its plan's word
and lists it as its plan writes it (`returnStep`, `plan.Words`). The owner's acceptance is then `architect`, its line's
role, not `acceptance`, and the list writes no `:k` and no `:owner`. `fires` is the plant on the owner's move that names
its own step and on a move of a task at no step of its line: it answers those words. `control` is the copy on the same
moves: it answers the engine's. `refutes`: the plant does not answer the words of `S6Cases.owner_names_acceptance` and
`S6Cases.keyed_steps_listed`.
-/

namespace Workflow.Faults.S6StepNamedByRole

open Workflow Workflow.Witness Workflow.S6Cases

/-- The copy's `backwardReturnRefusal` before S6Words: each step named by its line's role, the list with no key. -/
def returnRefusal (issue : String) (t : Task) (stands : Phase) (n : Int64) : String := Id.run do
  if t.id != "" && t.«at» == 0 then
    return backwardAtNoActWords n t.id issue
  if t.id == "" then
    return backwardReturnNoPlanWords n issue
  if !(stepAt t t.«at»).2 then
    let mut roles : List String := []
    let mut p : Int64 := 1
    for step in t.line do
      if isStepPlace t p then
        roles := roles ++ [step.role]
      p := p + 1
    return backwardReturnNoStepWords n t.id issue stands (" ".intercalate roles)
  let site := t.«at»
  let mut sent := s!"step {site} ({(stepAt t site).1.role})"
  if (stepAt t site).1.phase == Retro then
    sent := "retro"
  else if (stepAt t site).1.phase == Merging then
    sent := "merge"
  let steps := stepCount t
  if n > steps then
    return backwardReturnPastWords n t.id issue steps sent
  else if n >= site then
    return backwardReturnNotBeforeWords n (stepAt t n).1.role t.id issue sent
  return ""

/-- The copy's `backwardGuard` before S6Words: the two nearest earlier steps named by their line's roles. -/
def guard (s : State) (b : Backward) (ti : Nat) (target : Int64) (two : List Int64) : BackwardJudged :=
  let t := s.tasks.getD ti default
  let stands := actStanding t
  let roles := backwardRoles t stands
  if b.to == "" then .refused { status := 409, code := "BACKWARD_REFUSED", words := backwardNoToWords b.role s.issue }
  else if two.length == 2 && roles.length > 0 then
    .refused
      { status := 409, code := "BACKWARD_REFUSED",
        words := backwardTwoWords t.id s.issue (two.headD 0) (stepAt t (two.headD 0)).1.role (two.getLastD 0)
          (stepAt t (two.getLastD 0)).1.role stands b.to (theRoles roles) }
  else backwardGuard s b ti target two

/-- The copy's `backwardJudge` before S6Words: the step `returnTo` names named by its line's role. -/
def judge (s : State) (b : Backward) : BackwardJudged :=
  if b.role == Architect && b.generation != 0 && b.generation != s.generation then
    .refused
      { status := 409, code := "BACKWARD_STALE_GENERATION",
        words := backwardStaleGenerationWords s.issue b.generation s.generation, unspent := true }
  else if b.role == Architect && b.run != s.openStep then
    .refused
      { status := 409, code := "BACKWARD_STALE_ENTRY", words := backwardStaleEntryWords s.issue b.run s.openStep,
        unspent := true }
  else if (backwardScope s b).2.code != "" then .refused (backwardScope s b).2
  else
    let ti := (backwardScope s b).1
    let t := s.tasks.getD ti default
    let stands := actStanding t
    if stands == AwaitingChildren then
      .refused { status := 409, code := waitingOnChildren, words := waitingRefusalWords s t b.role }
    else if b.returnTo > 0 && b.to != "" then
      if !backwardReturnFits t b.returnTo then
        .refused { status := 409, code := "BACKWARD_REFUSED", words := returnRefusal s.issue t stands b.returnTo }
      else if (stepAt t b.returnTo).1.phase != b.to then
        .refused
          { status := 409, code := "BACKWARD_REFUSED",
            words := backwardReturnPhaseWords b.returnTo b.returnTo (stepAt t b.returnTo).1.role t.id
              (stepAt t b.returnTo).1.phase b.to }
      else guard s b ti b.returnTo []
    else guard s b ti (backwardPlace t stands b.to).1 (backwardPlace t stands b.to).2

/-- The copy's move back, judged with its words before S6Words. -/
def backward (s : State) (at_ : Core.Time) (b : Backward) : State × List Effect :=
  match judge s b with
  | .refused r => refuse { s, effects := [], «at» := at_ } r.status r.code r.words r.unspent
  | .applied ti target =>
    let st := applyBackward { s, effects := [], «at» := at_ } ti target b
    (st.s, st.effects)

/-- The copy, but a move back names each step by its line's role. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventBackward then backward s e.«at» e.backward else Workflow.step s e

/-- The plant names the owner's acceptance `architect`, and lists the steps with no key. -/
theorem fires :
    (step (ownerAt false 4) (NewBackward 200 (ownerBack StepPhase 4))).2.map (·.refuse.words) =
      ["returnTo is 4, and step 4 (architect) of task a of L-7 is not before step 4 (architect), the step that moves " ++
        "back; send the move again naming an earlier step, or without returnTo; nothing was recorded"] ∧
    (step (ownerAt true 5) (NewBackward 200 (ownerBack Implementing 1))).2.map (·.refuse.words) =
      ["returnTo is 1, and task a of L-7 has no step that runs as admitted now (its steps are implementer checker " ++
        "linter architect), so this move names no step of the task to return to; send the move again without " ++
        "returnTo; nothing was recorded"] := by
  decide +kernel

/-- The control: the copy answers the same moves in the engine's words. -/
theorem control :
    (Workflow.step (ownerAt false 4) (NewBackward 200 (ownerBack StepPhase 4))).2.map (·.refuse.words) =
      [acceptanceNotBeforeWords] ∧
    (Workflow.step (ownerAt true 5) (NewBackward 200 (ownerBack Implementing 1))).2.map (·.refuse.words) =
      [keyedListWords] := by
  decide +kernel

/-- CLOSED: the plant answers neither the owner's words of `owner_names_acceptance` nor the list of
`keyed_steps_listed`. -/
theorem refutes :
    ¬ (step (ownerAt false 4) (NewBackward 200 (ownerBack StepPhase 4))).2.map (·.refuse.words) =
        [acceptanceNotBeforeWords] ∧
    ¬ (step (ownerAt true 5) (NewBackward 200 (ownerBack Implementing 1))).2.map (·.refuse.words) =
        [keyedListWords] := by
  decide +kernel

/-- info: 'Workflow.Faults.S6StepNamedByRole.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.S6StepNamedByRole.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.S6StepNamedByRole.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.S6StepNamedByRole
