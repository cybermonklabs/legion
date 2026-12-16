import Cores.Workflow.Proofs
import Cores.Workflow.C5Starts

/-!
# W-D4 (the acceptance worker's review, `infra-6532/accept-core` e1dda6a7): an entry into the owner's acceptance that
forgets another task's held start

The worker's `Cores/AcceptCore/Workflow/AwaitAcceptForgets.lean`, copied with its fixtures. In `s0` task `a` waits
at reviewing for its reviewer, whom task `b` holds, under a held start (episode 1), and `b`'s line is its reviewer's
step then the owner's acceptance; `b`'s reviewer's row approves the pull request's head. `broken` is `Workflow.step`
except at `b`'s reviewer's valid passing report, which moves `b` into its accepting place as the copy does and then
empties `AgentWaiters`, emitting no moot. The worker proved it satisfied `ValidReportAdvances` and every statement of
`Transport.AllC5` as they stood: no statement said which held starts a step may forget.

CLOSED: `HeldStartsKept` (`C5Starts.lean`) refuses it (`refutes`): `a`'s held start leaves `AgentWaiters` with no
`Close` and no `Moot` of its episode. `case_facts` and `held_start_lost` are the worker's controls: the copy keeps the
start, which later starts at its work point; after `broken` the same work point does nothing.

`rewritesStart` is the same move keeping `a`'s held start and its episode but moving its `Since` back in the queue.
A reading of the rule by episode alone would accept it (`rewrite_facts`); `HeldStartsKept` refuses it
(`refutes_rewrite`): the start is not held as it was, and nothing ends it.
-/

namespace AccWf.AwaitAcceptForgetsClosed

open Workflow Workflow.Witness

def busyAccept : State :=
  { at_ 3 with tasks := (at_ 3).tasks ++
      [{ (default : Task) with
          id := "b", «at» := 1, state := TaskRunning,
          line := [stepOf Reviewing Reviewer "v", stepOf Accepting Architect "o"] }] }

def s0 : State :=
  { (step busyAccept (NewReport 200 (tester VerdictPass))).1 with
    rows := (step busyAccept (NewReport 200 (tester VerdictPass))).1.rows ++
      [{ (default : Row) with task := "b", place := 1, role := Reviewer, decision := approved }] }

def rb : Report := { reviewer with key := "Reviewer-b", task := "b" }
def e0 : Event := NewReport 300 rb

def broken (s : State) (e : Event) : State × List Effect :=
  if s = s0 ∧ e = e0 then ({ (step s e).1 with agentWaiters := [] }, (step s e).2) else step s e

/-- The worker's control: `b`'s reviewer's report is valid and passes on a plan that does not attest, and spends its
key; it moves `b` into its accepting place (place 2), whose entry keeps a run of the architect and owes nothing; `a`'s
held start is the one wait, and the copy keeps it. -/
theorem case_facts : Valid s0 rb ∧ Passing s0 300 rb ∧ s0.attests = false ∧
    (step s0 e0).1.applied ≠ s0.applied ∧ s0.agentWaiters.map (·.task) = ["a"] ∧
    (step s0 e0).1.agentWaiters = s0.agentWaiters ∧ ((step s0 e0).1.tasks.getD 1 default).«at» = 2 ∧
    (stepAt ((step s0 e0).1.tasks.getD 1 default) 2).1.phase = Accepting ∧
    (step s0 e0).2.all (fun f => f.kind != EffectMoot && f.kind != EffectOweTask) = true := by
  decide +kernel

/-- The work point of `a`'s held start, after `b`'s report. -/
def startPointA : Event := NewWorkPoint 400 "start" "L-7/a/4/reviewer/agent-wait" 1

/-- The worker's control: after the copy's step, `a`'s held start closes `started` and `a`'s reviewer is owed at its
work point; after `broken`, nothing happens there. -/
theorem held_start_lost :
    (step (step s0 e0).1 startPointA).2.any
      (fun f => f.kind == EffectClose && f.close.kind == "start" && f.close.outcome == Core.Started) = true ∧
    (step (step s0 e0).1 startPointA).2.any (fun f => f.kind == EffectOweTask) = true ∧
    step (broken s0 e0).1 startPointA = ((broken s0 e0).1, []) := by
  decide +kernel

/-- CLOSED: `broken` drops `a`'s held start, and none of its effects closes or moots that start. -/
theorem refutes : ¬ HeldStartsKept broken :=
  not_heldStartsKept_of_empties (s := s0) (e := e0) (by simp only [broken, and_self, ↓reduceIte])
    (by unfold EndsStart; decide +kernel) (by unfold Rows.IdsBelow; decide +kernel) (by decide +kernel)

/-- The same move, but `a`'s held start keeps its episode and moves its `Since` back in the queue. -/
def rewritesStart (s : State) (e : Event) : State × List Effect :=
  if s = s0 ∧ e = e0 then
    ({ (step s e).1 with agentWaiters := (step s e).1.agentWaiters.map fun w => { w with since := w.since + 1 } },
      (step s e).2)
  else step s e

/-- The rewrite keeps every held start's episode and the copy's effects, and changes the held starts. -/
theorem rewrite_facts :
    (rewritesStart s0 e0).1.agentWaiters.map (·.episode) = (step s0 e0).1.agentWaiters.map (·.episode) ∧
    (rewritesStart s0 e0).2 = (step s0 e0).2 ∧
    (rewritesStart s0 e0).1.agentWaiters ≠ (step s0 e0).1.agentWaiters := by
  decide +kernel

/-- CLOSED: `rewritesStart` no longer holds `a`'s start as it was, and none of its effects closes or moots it. -/
theorem refutes_rewrite : ¬ HeldStartsKept rewritesStart := by
  intro h
  have hlost : ∃ w ∈ s0.agentWaiters, w.episode ≠ 0 ∧
      (∀ x ∈ (rewritesStart s0 e0).1.agentWaiters, ¬ HeldAs (rewritesStart s0 e0).2 x w) ∧
      ∀ g ∈ (rewritesStart s0 e0).2, ¬ EndsStart g s0.issue w := by
    have hb : rewritesStart s0 e0 =
        ({ (step s0 e0).1 with
            agentWaiters := (step s0 e0).1.agentWaiters.map fun w => { w with since := w.since + 1 } },
          (step s0 e0).2) := by
      simp only [rewritesStart, and_self, ↓reduceIte]
    rw [hb]
    unfold HeldAs EndsStart agentWaitSubject
    decide +kernel
  obtain ⟨w, hw, hep, hmiss, hno⟩ := hlost
  obtain ⟨f, hf, hr⟩ := h s0 e0 (by unfold Rows.IdsBelow; decide +kernel) (by decide +kernel) w hw hep hmiss
  exact hno f hf hr

/-! ## The axioms check -/

/-- info: 'AccWf.AwaitAcceptForgetsClosed.case_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_facts
/--
info: 'AccWf.AwaitAcceptForgetsClosed.held_start_lost' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms held_start_lost
/-- info: 'AccWf.AwaitAcceptForgetsClosed.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'AccWf.AwaitAcceptForgetsClosed.rewrite_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rewrite_facts
/--
info: 'AccWf.AwaitAcceptForgetsClosed.refutes_rewrite' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_rewrite

end AccWf.AwaitAcceptForgetsClosed
