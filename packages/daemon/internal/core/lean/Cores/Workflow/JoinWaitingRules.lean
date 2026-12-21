import Cores.Workflow.Proofs

/-!
# JoinWaitingRules: a current report of a task that waits for its join is refused (rule 9b)

A step that waits for its join has no run until the join ends: every run the record holds at that place is from before
the join (a run a rejoin ended, or the run of a task stopped, removed by one version of the plan and given again by the
next). The completion route reads a claim's open run, else its latest run of the issue's generation, so a worker's
completion of a run that already ended reaches the core. Rule 9b refuses such a report 409 HANDOFF_JOIN_WAITING, its key
unspent, whatever the step's type and whether the plan attests. Without it the report was taken at a step that attests
nothing (a planner's) and on a plan that does not attest, and moved the task out of its join wait with no joined head
(`Faults/LateReportJoinWait.lean`).

- `JoinWaits`: rule 9b's case. Rules 1 to 9a pass the report (`Judged`) and `JoinWaiting` holds: the report is current
  and its task waits for its join. Nothing else is read: not the step's type, not whether the plan attests, not the
  tree's linger, the return, the fence, the attestation, the body or the rating, since rule 9b comes before rules 10 to
  16 (`Step.lean`'s `report`, right after `current`).
- `join_waiting_refused`: `report` refuses it 409 HANDOFF_JOIN_WAITING and changes nothing but the effect allocator: the
  whole state as it was but `lastEffect`, so its key is unspent and every task keeps its place, wait, joined head, join
  attempt and pass; its one effect the refusal with the rule's words.
- `join_wait_kept`: the task the report is of still waits for its join, at the same place, joined head and attempt.
- `JoinWaitingRefused stepFn`: the rule over a step function at every event of kind `Report`;
  `join_waiting_refused_step` proves it of the copy's `step`.
- `not_current_not_join_waiting`: rule 9b reads only a current report, so a report that left its phase is judged by
  rules 10 to 17, and a stopped task's report (the core reads a stopped task as held, which no report is current at) is
  refused by rule 10 (`Faults/LateReportJoinWait.lean`'s `control_stopped`). A report of another place or another run
  of a waiting task is rule 9a's (`StalePlace`), which `Judged` excludes.
-/

namespace Workflow.JoinWaitingRules

open Workflow

section Cases

variable (s : State) (r : Report)

/-- Rule 9b's case: rules 1 to 9a pass the report (`Judged`), and it is current while its task waits for its join. -/
def JoinWaits : Prop := Judged s r ∧ JoinWaiting s r

instance : Decidable (JoinWaits s r) := by unfold JoinWaits; infer_instance

end Cases

/-- The refusal effect rule 9b answers with: minted as the next effect after `s`'s allocator, 409
HANDOFF_JOIN_WAITING with its words. -/
def joinWaitingEffect (s : State) (r : Report) : Effect :=
  { (default : Effect) with
    id := s.lastEffect + 1, kind := EffectRefuse,
    refuse := { status := 409, code := "HANDOFF_JOIN_WAITING", words := joinWaitingWords s.issue (Case.task s r).id } }

/-- **Rule 9b.** A current report of a task that waits for its join, which rules 1 to 9a pass, is refused 409
HANDOFF_JOIN_WAITING, whatever the step's type and whether the plan attests, and nothing but the effect allocator
changes: the key is unspent, so the report is judged again under it, and the tasks, rows, runs, open runs, owed tasks
and evidence are as they were. -/
theorem join_waiting_refused {s : State} {t : Core.Time} {r : Report} (h : JoinWaits s r) :
    Refused s 409 "HANDOFF_JOIN_WAITING" (report s t r) ∧
      (report s t r).1 = { s with lastEffect := s.lastEffect + 1 } ∧
      (report s t r).2 = [joinWaitingEffect s r] ∧
      (appliedOf (report s t r).1.applied r.key).2 = (appliedOf s.applied r.key).2 := by
  rw [report_joinWaiting h.1 h.2]
  exact ⟨refused_refuse s t _ _ _, rfl, rfl, rfl⟩

/-- **The task keeps its join wait.** After the refusal the report's task is the same task, at the same place, still
waiting for its join, with the same joined head, join attempt and pass. -/
theorem join_wait_kept {s : State} {t : Core.Time} {r : Report} (h : JoinWaits s r) :
    (report s t r).1.tasks = s.tasks ∧ Case.task (report s t r).1 r = Case.task s r ∧
      (Case.task (report s t r).1 r).wait = WaitJoin := by
  obtain ⟨-, h1, -, -⟩ := join_waiting_refused (t := t) h
  rw [h1]
  exact ⟨rfl, rfl, h.2.2⟩

/-- Rule 9b over a step function: its answer to every event of kind `Report` in rule 9b's case is the refusal 409
HANDOFF_JOIN_WAITING that changes nothing but the effect allocator. -/
def JoinWaitingRefused (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventReport → JoinWaits s e.report →
    Refused s 409 "HANDOFF_JOIN_WAITING" (stepFn s e)

/-- The copy's `step` meets rule 9b. -/
theorem join_waiting_refused_step : JoinWaitingRefused step := by
  intro s e he h
  have hs : step s e = report s e.«at» e.report := by
    simp only [step, he, beq_self_eq_true, ↓reduceIte]
  rw [hs]
  exact (join_waiting_refused h).1

/-- Rule 9b reads only a current report: a report that is not current is never in its case, so rules 10 to 17 judge
it. -/
theorem not_current_not_join_waiting {s : State} {r : Report} (hc : ¬ Current s r) : ¬ JoinWaits s r :=
  fun h => hc h.2.1

/-- info: 'Workflow.JoinWaitingRules.join_waiting_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms join_waiting_refused
/-- info: 'Workflow.JoinWaitingRules.join_wait_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms join_wait_kept
/-- info: 'Workflow.JoinWaitingRules.join_waiting_refused_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms join_waiting_refused_step
/-- info: 'Workflow.JoinWaitingRules.not_current_not_join_waiting' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms not_current_not_join_waiting

end Workflow.JoinWaitingRules
