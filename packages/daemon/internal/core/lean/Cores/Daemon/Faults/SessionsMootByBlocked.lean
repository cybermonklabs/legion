import Cores.Daemon.SessionsC5
import Cores.Sessions.Faults.Common

/-!
# Planted fault: a pause withdraws the waits by the agent's block word

`stepF` is the copy's step with a project pause that withdraws each open wait by the agent's block
word while paused, `paused` (`BlockedPaused`), instead of the shared leaf's withdrawal
`core.ProjectPause`. The table does not read `paused` as a withdrawal: it answers `refuse_moot` and
keeps the wait's entry, which then reaches its points and tells its owner of a wait the pause
withdrew. At the pause of an agent's declared wait it refutes `sessions_moots_withdraw`; the
unchanged step withdraws the wait by `project_pause` there, which the table takes.
-/

namespace Daemon.Faults.SessionsMootByBlocked

open Sessions Sessions.Faults

/-- `Ctx.pauseSet` with the waits withdrawn by `BlockedPaused`. -/
def pauseSetF (c : Ctx) (paused : Bool) : Ctx :=
  let was := c.s.paused
  let c := c.setS { c.s with paused }
  if paused && !was then c.mootWaits (fun _ => true) BlockedPaused
  else if !paused && was then c.reopenWaits (fun _ => true)
  else c

def stepF : Sessions.StepFn :=
  stepWith fun c e => if e.kind == EventPauseSet then pauseSetF c e.paused else c.apply e

/-- An agent of issue `I` and its wait of 15 minutes. -/
def prefix_ : List Event :=
  [want 1 "w" "I" stepWant,
   { kind := EventWaitDeclared, «at» := 2,
     waitDeclared := { wait := "remind", agent := "w", run := "r", «for» := 900000 } }]

/-- The project's pause. -/
def pause : Event := { kind := EventPauseSet, «at» := 3, paused := true }

set_option maxRecDepth 100000 in
theorem refutes : ¬ SessionsMootsWithdraw stepF := by
  intro h
  have := h lf _ pause (reach_of_events stepF lf prefix_)
  revert this
  decide +kernel

set_option maxRecDepth 100000 in
theorem valid :
    let r := Sessions.step lf (runState Sessions.step lf {} prefix_) pause
    (r.2.filter (·.kind == EffectMoot)).length = 1 ∧
      ∀ x ∈ r.2, x.kind = EffectMoot → withdrawing x.moot.by_ = true := by
  decide +kernel

/-- info: 'Daemon.Faults.SessionsMootByBlocked.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Daemon.Faults.SessionsMootByBlocked.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Daemon.Faults.SessionsMootByBlocked
