import Cores.Workflow.PullRequestRules
import Cores.Workflow.C5

/-!
# MergePullRules: a task's own pull request at its merge (rule 2)

LEGION's rule 2 (INFRA-6532, 2026-12-18 23:44Z; its run end 2026-12-19, Main's relay of LEGION's answer): when a task
stands at its merge and its own pull request changes, the copy's `atMergePull` (`Step.lean`) answers.

- (i) The pull request opens while a merger run of the task is open at its merge: that run is given the pull request's
  work (`run_pull_request`, which the runner applies to the run's task text) and its merger is told of it (one role
  message to the run's claim), and nothing new starts, so one live start per agent holds.
- (ii) The pull request opens while no merger run of the task is open, the task running at its merge with no wait: the
  merger starts on it, by the copy's entry of the task's merge place (`enter`), as the move into merging owes.
- The run end: the pull request merged into another issue's branch while a merger run of the task is open: that run
  ends in the same step, its owed task withdrawn as run end and its `end_step` stopped (`endMergeRun`).
- The merger's report (handoff_complete, called before each merge) ends no run: rule 2 reads no report.

Theorems:

- `told_not_started`: case (i), whole output: the state with the pull request recorded, the run's `run_pull_request`
  and one role message to the run's claim, nothing owed, run or open run added.
- `starts_merger`: case (ii), whole output: the copy's entry of the task's merge place.
- `run_ends`: the run end, whole output, and the run gone from the open runs.
- `no_run_after_end`: after the run end no merger run of the task stays open (where that run was the task's one open
  merger run at its merge), so case (ii)'s guard holds and the task's next own pull request that opens starts its
  merger: the task has a next move. `Faults/MergePullIgnored.after_end_open_starts` runs that sequence.
- One live start per agent, restated, never weaker: C5's `step_good`, `open_once` and their kin hold of the copy with
  rule 2 (`C5.lean`). `C5Frames.PullRequestPlaceCandidate` gains exactly case (ii)'s entry, which asks that no merger run
  of the task be open at its merge place in the generation; `RunEnded` gains exactly the run end, a merger's run at its
  task's own pull request merged into another issue's branch.
- `PullRequestRules.outcome` gains the case (`PullRequestRules.atMerge`): `pull_request_event_rule` states the whole
  output of every pull request event, rule 2's included.
- `Faults/MergePullIgnored.lean` plants today's answer (a pull request event moves only an implementing task) and
  refutes it in each case, with controls.
-/

namespace Workflow.MergePullRules

open Workflow

/-- The pull request event `p`, own, of the task `T` found at `ti`, which stands at its merge. -/
structure AtMerge (s : State) (p : PullRequestEvent) (ti : Nat) (T : Task) : Prop where
  own : p.own = true
  found : taskIndex s.tasks p.task = (ti, true)
  task : s.tasks.getD ti default = T
  merging : standing T = Merging

/-- The stepping of the event: the state with the pull request recorded. -/
def recorded (s : State) (t : Core.Time) (p : PullRequestEvent) : Stepping :=
  { s := { s with pullRequest := p.pullRequest }, effects := [], «at» := t }

theorem pullRequestEvent_atMerge {s : State} {t : Core.Time} {p : PullRequestEvent} {ti : Nat} {T : Task}
    (h : AtMerge s p ti T) :
    pullRequestEvent s t p = ((atMergePull (recorded s t p) T p.pullRequest).s,
      (atMergePull (recorded s t p) T p.pullRequest).effects) := by
  unfold pullRequestEvent
  simp only [h.own, Bool.not_true, Bool.false_eq_true, ↓reduceIte, h.found, h.task, h.merging, beq_self_eq_true,
    Bool.and_self, Id.run]
  rfl

/-- **(i)** The pull request opens while the merger's run `r` of `T` is open: that run is given the pull request's work
and its merger is told, and nothing else changes but the recorded pull request and the effect allocator: no task owed,
no run and no open run added. -/
theorem told_not_started {s : State} {t : Core.Time} {p : PullRequestEvent} {ti : Nat} {T : Task} {r : OpenRun}
    (h : AtMerge s p ti T) (hr : openMergeRun { s with pullRequest := p.pullRequest } T = some r)
    (ho : p.pullRequest.state = PullRequestOpen) :
    pullRequestEvent s t p =
      ({ s with pullRequest := p.pullRequest, lastEffect := s.lastEffect + 1 + 1 },
        [{ (default : Effect) with
          id := s.lastEffect + 1, kind := EffectRunPullRequest
          step := { (default : StepRecord) with
            task := r.task, place := r.place, role := r.role, claim := r.claim, entry := r.entry,
            generation := r.generation }
          merge := { repo := p.pullRequest.repo, number := p.pullRequest.number } },
         { (default : Effect) with
          id := s.lastEffect + 1 + 1, kind := EffectRoleMessage
          message := { «to» := r.claim, role := Merger, body := mergerNewPullWords s.issue T.id p.pullRequest } }]) := by
  rw [pullRequestEvent_atMerge h]
  unfold atMergePull
  simp only [recorded, hr, ↓reduceIte, ho, beq_self_eq_true]
  rfl

/-- **(ii)** The pull request opens while no merger run of `T` is open, `T` running at its merge with no wait: the
merger starts on it, by the copy's entry of `T`'s merge place. -/
theorem starts_merger {s : State} {t : Core.Time} {p : PullRequestEvent} {ti : Nat} {T : Task}
    (h : AtMerge s p ti T) (hr : openMergeRun { s with pullRequest := p.pullRequest } T = none)
    (ho : p.pullRequest.state = PullRequestOpen) (hrun : T.state = TaskRunning) (hw : T.wait = "") :
    pullRequestEvent s t p =
      ((enter (recorded s t p) T false default "" default).s, (enter (recorded s t p) T false default "" default).effects) := by
  rw [pullRequestEvent_atMerge h]
  unfold atMergePull
  simp only [recorded, hr, ho, hrun, hw, beq_self_eq_true, Bool.and_self, ↓reduceIte]

/-- **The run end.** The pull request merged into another issue's branch while the merger's run `r` of `T` is open:
the run ends in the same step (`endMergeRun`), and the open runs lose it. -/
theorem run_ends {s : State} {t : Core.Time} {p : PullRequestEvent} {ti : Nat} {T : Task} {r : OpenRun}
    (h : AtMerge s p ti T) (hr : openMergeRun { s with pullRequest := p.pullRequest } T = some r)
    (hm : p.pullRequest.state = PullRequestMerged) (hb : p.pullRequest.mergedIntoIssueBase = true) :
    pullRequestEvent s t p = ((endMergeRun (recorded s t p) r).s, (endMergeRun (recorded s t p) r).effects) ∧
      (pullRequestEvent s t p).1.openRuns = s.openRuns.filter (· != r) := by
  have he : pullRequestEvent s t p = ((endMergeRun (recorded s t p) r).s, (endMergeRun (recorded s t p) r).effects) := by
    rw [pullRequestEvent_atMerge h]
    unfold atMergePull
    simp only [recorded, hr, hm, hb, beq_self_eq_true, Bool.and_self, ↓reduceIte]
  refine ⟨he, ?_⟩
  rw [he]
  unfold endMergeRun
  dsimp only
  split <;> simp only [emit_eq, mootOwed_eq, recorded]

/-- After the run end no merger run of `T` stays open. -/
theorem no_run_after_end {s : State} {t : Core.Time} {p : PullRequestEvent} {ti : Nat} {T : Task} {r : OpenRun}
    (h : AtMerge s p ti T) (hr : openMergeRun { s with pullRequest := p.pullRequest } T = some r)
    (hm : p.pullRequest.state = PullRequestMerged) (hb : p.pullRequest.mergedIntoIssueBase = true)
    (hone : ∀ q ∈ s.openRuns, q.task = T.id → q.place = T.«at» → q.role = Merger → q.generation = s.generation →
      q = r) :
    ∀ q ∈ (pullRequestEvent s t p).1.openRuns,
      ¬ (q.task = T.id ∧ q.place = T.«at» ∧ q.role = Merger ∧ q.generation = s.generation) := by
  rw [(run_ends h hr hm hb).2]
  intro q hq ⟨h1, h2, h3, h4⟩
  simp only [List.mem_filter, bne_iff_ne, ne_eq] at hq
  exact hq.2 (hone q hq.1 h1 h2 h3 h4)

/-- info: 'Workflow.MergePullRules.pullRequestEvent_atMerge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pullRequestEvent_atMerge
/-- info: 'Workflow.MergePullRules.told_not_started' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms told_not_started
/-- info: 'Workflow.MergePullRules.starts_merger' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms starts_merger
/-- info: 'Workflow.MergePullRules.run_ends' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_ends
/-- info: 'Workflow.MergePullRules.no_run_after_end' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_run_after_end

end Workflow.MergePullRules
