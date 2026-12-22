import Cores.Workflow.S6Cases

/-!
# S6CountedTwice: a move back counted twice

`moveBack` here raises the task's count of returns by two: the engine's own count of a move back (`transition`'s
`recordPass`, `workflow/engine_transition.go:227-230`) kept beside the core's, the double count plan 1.5 names. `fires`
is the plant on the tester's move back: the count rises by two. `control` is the copy: it rises by one.
-/

namespace Workflow.Faults.S6CountedTwice

open Workflow Workflow.Witness Workflow.S6Cases

/-- The copy's `moveBack`, counting the return twice. -/
def moveBack (st : Stepping) (ti : Nat) (target : Int64) (reason : String) (ended : Notice) (worked : StepRecord) :
    Stepping :=
  let t := st.s.tasks.getD ti default
  let t := { t with wait := "", «at» := target, pass := t.pass + 2 }
  let st := enter { st with s.tasks := putTask st.s.tasks ti t } t true default reason ended
  (emit st { (default : Effect) with
    kind := EffectEndStep, step := { worked with result := ResultFailed, returnedTo := target } }).2

/-- The copy's `applyBackward`, with that `moveBack`. -/
def applyBackward (st : Stepping) (ti : Nat) (target : Int64) (b : Backward) : Stepping :=
  let s := st.s
  let t := s.tasks.getD ti default
  let stands := actStanding t
  let here := (stepAt t t.«at»).1
  let ending := endingOf s t stands (rowAt s.rows t.id t.«at» here.role) (backwardEntry s t b.role).1
  let toPhase := (stepAt t target).1.phase
  let ended := { ending.1 with summary := "", verdict := "", why := backwardNoticeWords toPhase here.role b.reason }
  let st := { st with s.movedAt := st.«at» }
  let st := if stands == Retro || stands == Merging then
      (emit st { (default : Effect) with
        kind := EffectCarryDefects, step := { (default : StepRecord) with task := t.id, place := t.«at», role := here.role } }).2
    else st
  let st := moveBack st ti target b.reason ended ending.2
  if (st.s.tasks.getD ti default).state == TaskAwaitingChildren then st
  else (emit st { (default : Effect) with
    kind := EffectPost, message := { to := "", role := b.role, body := backwardMoveReason stands toPhase b.role b.reason } }).2

/-- The copy's move back, counting the return twice. -/
def backward (s : State) (at_ : Core.Time) (b : Backward) : State × List Effect :=
  match backwardJudge s b with
  | .refused r => refuse { s, effects := [], «at» := at_ } r.status r.code r.words r.unspent
  | .applied ti target =>
    let st := applyBackward { s, effects := [], «at» := at_ } ti target b
    (st.s, st.effects)
  | .mergeReturn ti =>
    let st := tellMergeReturn { s, effects := [], «at» := at_ } (s.tasks.getD ti default) b.reason
    (st.s, st.effects)

/-- The copy, but a move back counts its return twice. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventBackward then backward s e.«at» e.backward else Workflow.step s e

/-- The plant raises the count of returns by two. -/
theorem fires : (step (at_ 3) (NewBackward 200 testerBack)).1.tasks.map (·.pass) = [2] := by
  decide +kernel

/-- The control: the copy raises it by one. -/
theorem control : (Workflow.step (at_ 3) (NewBackward 200 testerBack)).1.tasks.map (·.pass) = [1] := by
  decide +kernel

/-- CLOSED: `ReturnCountedOnce` (G5) refuses the plant. -/
theorem refutes : ¬ ReturnCountedOnce step := by
  intro h
  have hk := h (at_ 3) (NewBackward 200 testerBack) (Or.inl rfl) (by decide) 0 (by decide)
  revert hk
  decide +kernel

/-- info: 'Workflow.Faults.S6CountedTwice.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.S6CountedTwice.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.S6CountedTwice.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.S6CountedTwice
