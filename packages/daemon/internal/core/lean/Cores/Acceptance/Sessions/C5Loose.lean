import Cores.Sessions.Faults.Common

/-!
# Acceptance: a Close and a Moot of the wrong obligation break `c5_waits`

At 5139013039e7 `C5Waits` tied each `Close` and `Moot` to the kind of the event and to some stored
wait, never to the wait the event names, so the copy's step with these effects appended met it:
- `closeAll`: at a work point of one wait, every other open wait is closed `woken`;
- `mootAll`: at a move of one issue to backlog, every open wait of every other issue's agents is
  mooted by `Backlog`.
A `Close` woken at a work point now names that work point's wait (or a due one), and a `Moot` names a
wait the event withdraws (`withdrawnBy`): `planted_breaks_close` and `planted_breaks_moot`. The concrete
runs are the controls: the copy's step on the same events closes and moots only the named waits.
-/

namespace Sessions.Acceptance.C5Loose

open Sessions Sessions.Faults

def addFx (extra : State → Event → List Effect) : StepFn :=
  fun l s e => ((step l s e).1, (step l s e).2 ++ extra s e)

/-- At a work point, every other open wait closed `woken`. -/
def closeAll (s : State) (e : Event) : List Effect :=
  if e.kind == EventWorkPoint then
    (s.waits.filter fun w => w.episode != 0 && waitSubject w != e.workPoint.subject).map fun w =>
      { kind := EffectClose, close := { kind := KindWait, subject := waitSubject w, episode := w.episode, outcome := "woken" } }
  else []

/-- At a move of an issue to backlog, every open wait of another issue's agent mooted by `Backlog`. -/
def mootAll (s : State) (e : Event) : List Effect :=
  if e.kind == EventIssueFacts && e.issueFacts.status == Backlog then
    (s.waits.filter fun w => w.episode != 0 && !(s.agent? w.agent).any (·.issue == e.issueFacts.issue)).map fun w =>
      { kind := EffectMoot, moot := { kind := KindWait, subject := waitSubject w, episode := w.episode, by_ := Core.Backlog } }
  else []

def planted : StepFn := addFx fun s e => closeAll s e ++ mootAll s e

def declare (at_ : Core.Time) (a w : String) (for_ : Int64) : Event :=
  { kind := EventWaitDeclared, «at» := at_, waitDeclared := { wait := w, agent := a, run := "r", «for» := for_ } }

/-- One admitted issue, two ready workers, each with a declared wait. -/
def twoWaits : List Event :=
  [issueIn 1 "I" Workflow 1, admit 2 "I" 7, want 3 "w1" "I" stepWant, want 3 "w2" "I" [{ reason := ReasonStep, ref := "T2" }]] ++
    boot 4 "w1" 1 ++ boot 4 "w2" 1 ++ [declare 5 "w1" "a" 60000, declare 5 "w2" "b" 600000]

def pointA : Event :=
  { kind := EventWorkPoint, «at» := 60005, workPoint := { kind := KindWait, subject := "w1/a", episode := 1 } }

def closes (fx : List Effect) : List (String × Int64 × String) :=
  (fx.filter (·.kind == EffectClose)).map fun x => (x.close.subject, x.close.episode, x.close.outcome)

theorem planted_breaks_close : ¬ C5Waits planted := by
  intro h
  have h1 := (h.2 lf _ pointA (reach_of_events planted lf twoWaits)).1
  revert h1
  decide +kernel

/-- The planted step closes `w2/b` woken at `w1/a`'s work point; the copy closes only `w1/a`. -/
theorem close_wrong_wait :
    closes (planted lf (runState planted lf {} twoWaits) pointA).2 = [("w1/a", 1, "woken"), ("w2/b", 2, "woken")] ∧
    closes (step lf (runState step lf {} twoWaits) pointA).2 = [("w1/a", 1, "woken")] := by
  decide +kernel

/-- Two admitted issues, one ready worker each, each with a declared wait; then `I1` moves to backlog. -/
def twoIssues : List Event :=
  [issueIn 1 "I1" Workflow 1, issueIn 1 "I2" Workflow 2, admit 2 "I1" 7, admit 2 "I2" 8,
   want 3 "w1" "I1" stepWant, want 3 "w2" "I2" stepWant] ++
    boot 4 "w1" 1 ++ boot 4 "w2" 1 ++ [declare 5 "w1" "a" 600000, declare 5 "w2" "b" 600000]

def backlogI1 : Event := issueIn 6 "I1" Backlog 1

def moots (fx : List Effect) : List (String × Int64 × String) :=
  (fx.filter (·.kind == EffectMoot)).map fun x => (x.moot.subject, x.moot.episode, x.moot.by_)

theorem planted_breaks_moot : ¬ C5Waits planted := by
  intro h
  have h1 := (h.2 lf _ backlogI1 (reach_of_events planted lf twoIssues)).1
  revert h1
  decide +kernel

/-- The planted step moots `I2`'s worker's wait by `Backlog` when `I1` moves to backlog; the copy
moots only `I1`'s. -/
theorem moot_wrong_wait :
    moots (planted lf (runState planted lf {} twoIssues) backlogI1).2 = [("w1/a", 1, "backlog"), ("w2/b", 2, "backlog")] ∧
    moots (step lf (runState step lf {} twoIssues) backlogI1).2 = [("w1/a", 1, "backlog")] := by
  decide +kernel

/-- info: 'Sessions.Acceptance.C5Loose.planted_breaks_close' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms planted_breaks_close

/-- info: 'Sessions.Acceptance.C5Loose.close_wrong_wait' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_wrong_wait

/-- info: 'Sessions.Acceptance.C5Loose.planted_breaks_moot' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms planted_breaks_moot

/-- info: 'Sessions.Acceptance.C5Loose.moot_wrong_wait' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moot_wrong_wait

end Sessions.Acceptance.C5Loose
