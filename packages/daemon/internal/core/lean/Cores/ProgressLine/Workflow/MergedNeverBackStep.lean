import Cores.ProgressLine.Workflow.MergedNeverBackReport
import Cores.ProgressLine.Workflow.AwaitAgentRepeat

namespace ProgressLine
open _root_.Workflow

/-!
# Over every step and every run: work on main is never sent back

`step_merged_never_back`: every event of the copy's `step`, from every state whose tasks meet the rows' contract,
sends back no task whose work is on main (`onMain`: its own pull request merged to main, or a person merged its passed
head outside it) (`NoneSentBack`, through the walk `MergedNeverBackWalk.lean` from each event's input,
`MergedNeverBackReport.lean`), but by the settle's rejoin of one that implements nothing, which runs its attesting step
again and keeps its merged work (LEGION 2026-12-18 20:16Z); and it refuses a current failure that names only such tasks
(`MergedFailureRefused`). `run_merged_never_back`: no task on main at the start of a run of events is sent back at its
end, as `NotSentBack` reads it, but by such rejoins (`RunNotBack`). `step_flag_at_loaded_head` and
`run_flag_at_loaded_head`: the loader's ancestry fact holds after a step, or at the end of a run, only of a task that
held it at the start, at the same passed head (`FlagAtLoadedHead`), the head the loader computed it at (WF-OM1); a
rejoin keeps both.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

open MergedNeverBack

namespace MergedNeverBack

theorem rejoined_eq (T : Task) : SettleAttest.Rejoined T = rejoinedTask T := by sorry

/-- The reference of a walk keeps each task's core. -/
theorem RejoinRef.core_at {a r : List Task} (h : RejoinRef a r) (i : Nat) :
    core (r.getD i default) = core (a.getD i default) := by sorry

theorem RejoinRef.cores {a r : List Task} (h : RejoinRef a r) : r.map core = a.map core := by sorry

/-- Every task of the input, on main or not, is not sent back as `NotSentBack` reads it, or implements nothing and is
not sent back from its rejoin; `NotSentBack`'s last condition is empty for a task whose work is off main in the output. -/
theorem notBack_all {s : State} {out : State × List Effect} (h : MOut s out) (j : Nat) :
    NotSentBack (s.tasks.getD j default) (out.1.tasks.getD j default) ∨
      RejoinedNotBack (s.tasks.getD j default) (out.1.tasks.getD j default) := by sorry

theorem noneSentBack_of {s : State} {out : State × List Effect} (h : MOut s out) : NoneSentBack s out := by sorry

/-- What a hand-off reads of the task it starts: it stands in the list and runs. -/
theorem await_facts {s : State} {t : Core.Time} {ti : Nat} (hN : (s.tasks.map (·.id)).Nodup)
    (hti : ti < s.tasks.length) (hrun : (s.tasks.getD ti default).state = TaskRunning) :
    StartOK { s, effects := [], «at» := t } (s.tasks.getD ti default) := by sorry

theorem found_of_not {l : List Task} {id : String} (h : ¬(!(taskIndex l id).snd) = true) :
    (taskIndex l id).1 < l.length := by sorry

theorem running_of_guard {a b d e f : Bool} {T : Task}
    (h : ¬(a || b || (T.state != TaskRunning) || d || e || f) = true) : T.state = TaskRunning := by sorry

/-- A loop that hands back nothing, or the input state with no effect, then a continuation the walk holds of. -/
theorem mout_after_loop {s : State} {β : Type}
    (F : Id (Option (State × List Effect) × β)) (k : Option (State × List Effect) × β → Id (State × List Effect))
    (hF : (Id.run F).1 = none ∨ (Id.run F).1 = some (s, []))
    (hk : ∀ x : Option (State × List Effect) × β, x.1 = none → MOut s (Id.run (k x)))
    (hs : ∀ x : Option (State × List Effect) × β, x.1 = some (s, []) → MOut s (Id.run (k x))) :
    MOut s (Id.run (F >>= k)) := by sorry

/-- The loop of a hand-off over the agent's waits: it hands back nothing, or the input state with no effect. -/
theorem await_loop (s : State) (init : Core.Time)
    (f : AgentWaiter → Option (State × List Effect) × Core.Time →
      Id (ForInStep (Option (State × List Effect) × Core.Time)))
    (hf : ∀ w b, (Id.run (f w b)).value.1 = none ∨ (Id.run (f w b)).value.1 = some (s, [])) :
    (Id.run (forIn s.agentWaiters (none, init) f)).1 = none ∨
      (Id.run (forIn s.agentWaiters (none, init) f)).1 = some (s, []) := by sorry

/-- A start handed to the core: its wait ended where the core owes it already, owed at once, or held while its agent is
busy (`AwaitAgentRepeat.awaitAgent_cases`); each writes only a task that runs. -/
theorem mout_awaitAgent (s : State) (t : Core.Time) (start : Owe) (hN : (s.tasks.map (·.id)).Nodup) :
    MOut s (awaitAgent s t start) := by sorry

theorem mout_step (s : State) (e : Event) (hc : Rows.Contract s) : MOut s (step s e) := by sorry

theorem refused_of_step (s : State) (e : Event) : MergedFailureRefused s e (step s e) := by sorry

/-- A step keeps the task count, and each task's id and line, so the rows' contract. -/
theorem step_keeps_contract {s : State} {e : Event} (hc : Rows.Contract s) :
    (step s e).1.tasks.length = s.tasks.length ∧ Rows.Contract (step s e).1 := by sorry

/-- A task on main in the output of a step that does not send it back was on main in its input: its own pull request's
merge is kept, and the ancestry fact holds only where it held before. -/
theorem onMain_of_notSentBack {A B : Task} (h : NotSentBack A B) (hm : onMain B = true) : onMain A = true := by sorry

theorem notSentBack_trans {A B C : Task} (h1 : NotSentBack A B) (h2 : NotSentBack B C) : NotSentBack A C := by sorry

theorem notSentBack_refl (A : Task) : NotSentBack A A := by sorry

/-- A step keeps each task's line. -/
theorem mout_line {s : State} {out : State × List Effect} (h : MOut s out) (j : Nat) :
    (out.1.tasks.getD j default).line = (s.tasks.getD j default).line := by sorry

theorem line_rejoinedN (k : Nat) (T : Task) : (rejoinedN k T).line = T.line := by sorry

/-- A rejoin keeps the ancestry fact, the passed head and the own pull request's merge. -/
theorem fields_rejoinedN (k : Nat) (T : Task) :
    (rejoinedN k T).passedHeadOnMain = T.passedHeadOnMain ∧ (rejoinedN k T).passedHead = T.passedHead ∧
      (rejoinedN k T).pullState = T.pullState ∧
      (rejoinedN k T).pullMergedIntoIssueBase = T.pullMergedIntoIssueBase := by sorry

theorem rejoinedN_succ' (k : Nat) (T : Task) : rejoinedN k (rejoinedTask T) = rejoinedN (k + 1) T := by sorry

/-- A task not sent back from another of its line is not sent back from it when both are rejoined. -/
theorem notSentBack_rejoined {A B : Task} (h : NotSentBack A B) (hl : B.line = A.line) :
    NotSentBack (rejoinedTask A) (rejoinedTask B) := by sorry

theorem notSentBack_rejoinedN {A B : Task} (h : NotSentBack A B) (hl : B.line = A.line) :
    ∀ k, NotSentBack (rejoinedN k A) (rejoinedN k B)
  := by sorry

/-- A step's relation of a task, then a run's. -/
theorem runNotBack_cons {T T1 T2 : Task} (h1 : NotSentBack T T1 ∨ RejoinedNotBack T T1) (hl : T1.line = T.line)
    (h2 : RunNotBack T1 T2) : RunNotBack T T2 := by sorry

/-- Every task of a run's first state is not sent back at its end, as `NotSentBack` reads it, but by the rejoins of a
task that implements nothing. -/
theorem run_notBack_all (s : State) (es : List Event) (hc : Rows.Contract s) (j : Nat) :
    RunNotBack (s.tasks.getD j default) ((runOf step s es).tasks.getD j default) := by sorry

/-- A task on main whose own pull request merged, or that is passed, is on main after any step that does not send it
back: only a task on main by its ancestry fact alone that is not passed can leave main, so for every other task on
main `NotSentBack`'s last condition always binds. -/
theorem notSentBack_stays {T T' : Task} (h : NotSentBack T T') (hm : onMain T = true)
    (ho : onMainByOwnPullRequest T = true ∨ stepsPassed T = true) : onMain T' = true := by sorry

end MergedNeverBack

/-- Work on main is never sent back, over every event of the copy's `step`, but by the settle's rejoin of a task that
implements nothing (LEGION 2026-12-18 20:16Z). -/
theorem step_merged_never_back : StepMergedNeverBack step := by sorry

/-- Work on main is never sent back, over every run of events of the copy's `step`, but by the rejoins of a task that
implements nothing. -/
theorem run_merged_never_back : RunMergedNeverBack step := by sorry

/-- The ancestry fact follows the passed head it was read at, over every event of the copy's `step`. -/
theorem step_flag_at_loaded_head : ∀ s e, Rows.Contract s → FlagAtLoadedHead s (step s e).1 := by sorry

/-- The ancestry fact follows the passed head it was read at, over every run of events of the copy's `step`: at the
end of a run it holds only of a task that held it at the start, at the same passed head. -/
theorem run_flag_at_loaded_head : ∀ s es, Rows.Contract s → FlagAtLoadedHead s (runOf step s es) := by sorry

/-- Over every run of events of the copy's `step`: a task on main at the start whose own pull request merged, or that
is passed, is, but by the rejoins of a task that implements nothing (`k` of them, none where it implements anything),
on main at the end, with no return counted but the rejoins, no place earlier than its last rejoin's, and its pass and
done state kept, where its own pull request merged or it is passed after those rejoins. For `k = 0` this is the
statement before the decision of 2026-12-18 20:16Z: `run_merged_never_back` as it read before the ancestry fact
followed the head, for every task but one on main by that fact alone and not passed, whose fact falls where it passes
again at a new head. -/
theorem run_merged_stays : ∀ s es, Rows.Contract s → ∀ j, onMain (s.tasks.getD j default) = true →
    ∃ k, (k = 0 ∨ implements (s.tasks.getD j default) = false) ∧
      ((onMainByOwnPullRequest (s.tasks.getD j default) = true ∨
          stepsPassed (rejoinedN k (s.tasks.getD j default)) = true) →
        onMain ((runOf step s es).tasks.getD j default) = true ∧
        ((runOf step s es).tasks.getD j default).pass = (rejoinedN k (s.tasks.getD j default)).pass ∧
        (rejoinedN k (s.tasks.getD j default)).«at» ≤ ((runOf step s es).tasks.getD j default).«at» ∧
        (stepsPassed (rejoinedN k (s.tasks.getD j default)) = true →
          stepsPassed ((runOf step s es).tasks.getD j default) = true) ∧
        (isDone (rejoinedN k (s.tasks.getD j default)) = true →
          isDone ((runOf step s es).tasks.getD j default) = true) ∧
        ((rejoinedN k (s.tasks.getD j default)).state = TaskDone →
          ((runOf step s es).tasks.getD j default).state = TaskDone)) := by sorry

end Workflow

end ProgressLine
