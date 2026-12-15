import Cores.Sessions.Faults.Common

/-!
# Planted fault: a wait outlives its issue

LEGION's 5208007d rule for a move to closed: only a move from backlog drops the issue's withdrawn
waits, with nothing emitted, and a move from the workflow leaves every wait as it was. An agent of
issue `I` in the workflow declares a wait, which opens its obligation; at the move of `I` to closed
the faulted step moots nothing and keeps the wait, so it refutes `NoWaitOutlivesItsIssue`. The
unchanged step moots the wait by `run_end` there and drops it.
-/

namespace Sessions.Faults.WaitOutlivesIssue

/-- 5208007d's `dropWithdrawn`: the withdrawn waits of agents `inA` names, dropped. -/
def dropWithdrawn (c : Ctx) (inA : Agent → Bool) : Ctx :=
  c.setS { c.s with waits := c.s.waits.filter fun w => !(w.episode == 0 && (c.s.agent? w.agent).any inA) }

/-- 5208007d's `issueFacts`. -/
def issueFactsF (c : Ctx) (ev : IssueFacts) : Ctx :=
  let prev := ((c.s.issue? ev.issue).map (·.status)).getD ""
  let c := c.issueFactsSet ev
  let ofIssue (a : Agent) : Bool := a.issue == ev.issue
  if prev != Backlog && ev.status == Backlog then c.mootWaits ofIssue Core.Backlog
  else if prev == Backlog && ev.status == Workflow then c.reopenWaits ofIssue
  else if prev == Backlog && ev.status == Closed then dropWithdrawn c ofIssue
  else c

def stepF : StepFn :=
  stepWith fun c e => if e.kind == EventIssueFacts then issueFactsF c e.issueFacts else c.apply e

/-- Issue `I` in the workflow, its agent `w`, and `w`'s wait of 15 minutes. -/
def prefix_ : List Event :=
  [issueIn 1 "I" Workflow 1, want 1 "w" "I" stepWant,
   { kind := EventWaitDeclared, «at» := 2,
     waitDeclared := { wait := "remind", agent := "w", run := "r", «for» := 900000 } }]

/-- The move of `I` to closed. -/
def closed : Event := issueIn 3 "I" Closed 1

set_option maxRecDepth 100000 in
theorem refutes : ¬ NoWaitOutlivesItsIssue stepF := by
  intro h
  have := (h.2 lf _ closed (reach_of_events stepF lf prefix_) rfl rfl (by decide +kernel)).2
  revert this
  decide +kernel

set_option maxRecDepth 100000 in
theorem valid :
    let s := runState step lf {} prefix_
    let r := step lf s closed
    (∃ w ∈ s.waits, w.agent = "w" ∧ w.episode ≠ 0) ∧ (r.2.filter (·.kind == EffectMoot)).length = 1 ∧
      ∀ a ∈ r.1.agents, a.issue = "I" → ∀ w ∈ r.1.waits, w.agent ≠ a.key := by
  decide +kernel

/-- info: 'Sessions.Faults.WaitOutlivesIssue.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Sessions.Faults.WaitOutlivesIssue.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Sessions.Faults.WaitOutlivesIssue
