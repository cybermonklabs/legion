import Cores.Sessions.Faults.Common

/-!
# Planted fault: a wait declared under a pause opens at once

The rule before LEGION's a93ed74d: `waitDeclared` opens the wait's obligation whatever holds its
agent. An agent of issue `I` declares a wait while the project is paused; the faulted step opens it,
so it refutes `BlockedDeclareOpensNothing`. The unchanged step opens nothing there and stores the
wait with episode 0, and opens it at the resume.
-/

namespace Sessions.Faults.BlockedDeclareOpens

/-- `waitDeclared` before a93ed74d. -/
def waitDeclaredF (c : Ctx) (ev : WaitDeclared) : Ctx :=
  if ev.for <= 0 || ev.wait.toList.contains '/' then c
  else if (c.s.agent? ev.agent).isNone then c
  else
    let c := match c.s.waits.find? (·.agent == ev.agent) with
      | some old => c.endWait old waitNewWait
      | none => c
    let w : Wait := { id := ev.wait, agent := ev.agent, run := ev.run, «until» := c.s.now + ev.for }
    let (c, episode) := c.openWait w
    c.setS { c.s with waits := putBy (·.agent) { w with episode } c.s.waits }

def stepF : StepFn :=
  stepWith fun c e => if e.kind == EventWaitDeclared then waitDeclaredF c e.waitDeclared else c.apply e

/-- An agent of issue `I`, and the project's pause. -/
def prefix_ : List Event := [want 1 "w" "I" stepWant, { kind := EventPauseSet, «at» := 2, paused := true }]

/-- `w`'s wait of 15 minutes, under the pause. -/
def declared : Event :=
  { kind := EventWaitDeclared, «at» := 3, waitDeclared := { wait := "remind", agent := "w", run := "r", «for» := 900000 } }

/-- The resume. -/
def resume : Event := { kind := EventPauseSet, «at» := 4, paused := false }

set_option maxRecDepth 100000 in
theorem refutes : ¬ BlockedDeclareOpensNothing stepF := by
  intro h
  have := (h.2 lf _ declared (reach_of_events stepF lf prefix_)).1 rfl (by decide) rfl (by decide +kernel)
  revert this
  decide +kernel

set_option maxRecDepth 100000 in
theorem valid :
    let s := runState step lf {} prefix_
    let r := step lf s declared
    (s.agent? "w").any (fun a => s.blocked a == BlockedBacklog || s.blocked a == BlockedPaused) ∧ opens r.2 = [] ∧
      (∃ w ∈ r.1.waits, w.agent = "w" ∧ w.id = "remind" ∧ w.episode = 0) ∧
      (opens (step lf r.1 resume).2).length = 1 := by
  decide +kernel

/-- info: 'Sessions.Faults.BlockedDeclareOpens.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Sessions.Faults.BlockedDeclareOpens.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Sessions.Faults.BlockedDeclareOpens
