import Cores.Workflow.SettleAttest
import Cores.Workflow.MergeKept
import Cores.Workflow.Witnesses.Round

/-!
# RoundSettleSkips: the attestations' settle moves a task off its merge while a rerun is owed

The loop of `settleAttestations` before Main's change of 2026-12-18 that applies LEGION's 16:27Z rule: a task that waits for its attestation at its
merge, its merger's work standing, moves on (`moveOn`) with its stale steps still owed. Task `a` at its merge (3), its
review step (2) owed again, waiting for attestation, its merger's row completed (probe `scratch/pd/W2.lean`): the
planted loop body moves it on to done with the rerun of place 2 still owed, so the stale step never runs again and the
merge it waited on is past (LEGION 2026-12-18 16:27Z: a task never leaves its merge while a rerun is owed; A8).

The loop body is `SettleAttest.settleBody`, the copy's own words, which `SettleAttest.settlePass_eq` shows the copy's
pass (`settlePass`) runs for each task the rounds leave.

- `refutes`: `BodyKeepsMerge` refuses this body.
- `control`: the copy's body meets it (`settleStep_keeps_merge`): the task stays as it stood, a rejoin takes it out of
  the merge owing no rerun, or, while a task verifies, the rejoin holds it for that verifying (`waitVerifying`, main's
  9b985062); `control_here` reads it on the same task: the copy keeps it.

The planted body follows the copy's current body everywhere but the planted line (S3's Go c2101c3a: the move on binds a
review step's approval, `moveOnWithApproval`; main's 00148293: the carried rejoin before a first join).
-/

namespace Workflow.Faults.RoundSettleSkips

open Workflow Workflow.C5Reach Workflow.SettleAttest Workflow.Witnesses.Round

/-- One pass of the settle's loop for the task `t` at index `ti`, at its merge step owing a rerun, leaves it as it stood,
owing no rerun, or held for a verifying. Restated for main's 9b985062 (old form: the first two disjuncts alone): while a
task verifies, the copy's rejoin holds a passed or waiting attester for that verifying (`waitVerifying`), its reruns
kept, so the old form is false of the copy (`rejoin_keeps`). -/
def BodyKeepsMerge (step : State → Task → Stepping → Stepping) : Prop :=
  ∀ settled t st ti, st.s.tasks.getD ti default = t → (taskIndex st.s.tasks t.id).1 = ti →
    (stepAt t t.«at»).1.phase = Merging → t.reruns ≠ [] →
    (step settled t st).s.tasks.getD ti default = t ∨ ((step settled t st).s.tasks.getD ti default).reruns = [] ∨
      (step settled t st).s.tasks.getD ti default = { t with wait := WaitVerifying }

/-- The copy's loop body before that change: no hold at the merge, every other line as the copy's (`settleBody`). -/
def settleBody (settled : State) (t : Task) (st : Stepping) : Id (ForInStep Stepping) := do
  let (ti, _) := taskIndex st.s.tasks t.id
  let (_, ready) := joinInputs settled.tasks t
  if !implements t && ready &&
      (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
      !joinedCurrent settled.tasks t && t.«at» != 0 then
    return .yield (rejoinAttester st ti)
  let (step, ok) := stepAt t t.«at»
  if t.state != TaskRunning || t.wait != WaitAttestation || !ready || !ok then
    return .yield st
  let row := rowAt st.s.rows t.id t.«at» step.role
  if row.completed == 0 && (row.decision.state != DecisionApproved || row.decision.person) then
    if !implements t && t.joinedHead == "" && !(latestRunAt settled.runs t.id (firstAttesting t)).2 then
      return .yield (rejoinAttester st ti true)
    return .yield st
  let rejected := row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested
  if !implements t && (rejected || unreported row || !joinedCurrent settled.tasks t) then
    return .yield (rejoinAttester st ti)
  if step.phase == Reviewing && !onMain t &&
      !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead &&
        (!row.decision.person || row.commit != "" || row.record != "")) then
    return .yield st
  let (word, writer) := handoffOf step.phase
  let word := if writer != row.role then "" else word
  let (entry, ran) := entryRun st.s.runs t.id t.«at» step.role
  let (ended, worked) := endingOf st.s t step.phase row entry
  let pull := if ran then entry.pullRequest else t.pullNumber
  let approvedHead :=
    if step.phase == Reviewing && !rejected && row.decision.state == DecisionApproved && pull > 0 then row.decision.head
    else ""
  return .yield (moveOnWithApproval st ti { word, version := row.version, role := row.role, session := row.session,
                                            head := row.commit, verdict := row.verdict, summary := row.summary,
                                            body := row.report } ended worked approvedHead pull)

/-- The stepping one pass of the planted loop leaves. -/
def settleStep (settled : State) (t : Task) (st : Stepping) : Stepping :=
  match settleBody settled t st with
  | .yield y => y
  | .done y => y

/-- Task `a` at its merge (3), its review step (2) owed again, waiting for its attestation, its merger's row completed,
on a plan that attests. -/
def waitingAtMerge : Stepping :=
  let s := at_ 3 1 MergeStateClean
  stepping { s with
    attests := true
    tasks := s.tasks.map fun t => { t with reruns := [2], wait := WaitAttestation }
    rows := [{ (default : Row) with task := "a", place := 3, role := Merger, completed := 100, commit := "h2" }] }

def T : Task := waitingAtMerge.s.tasks.getD 0 default

/-- The fault fires: the planted body moves task `a` off its merge with the rerun of place 2 still owed, and holds it
for no verifying. -/
theorem fires :
    waitingAtMerge.s.tasks.getD 0 default = T ∧ (taskIndex waitingAtMerge.s.tasks T.id).1 = 0 ∧
    (stepAt T T.«at»).1.phase = Merging ∧ T.reruns ≠ [] ∧
    (settleStep waitingAtMerge.s T waitingAtMerge).s.tasks.getD 0 default ≠ T ∧
    ((settleStep waitingAtMerge.s T waitingAtMerge).s.tasks.getD 0 default).reruns = [2] ∧
    ((settleStep waitingAtMerge.s T waitingAtMerge).s.tasks.getD 0 default).wait ≠ WaitVerifying := by
  decide +kernel

/-- CLOSED: `BodyKeepsMerge` refuses a body that moves a task off its merge while a rerun is owed. -/
theorem refutes : ¬ BodyKeepsMerge settleStep := fun h => by
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := fires
  rcases h waitingAtMerge.s T waitingAtMerge 0 h1 h2 h3 h4 with hm | hr | hv
  · exact h5 hm
  · rw [h6] at hr
    exact absurd hr (by decide)
  · rw [hv] at h7
    exact h7 rfl

/-- The rejoin of the task at `ti` leaves it as it stood, owing no rerun, or, while a task verifies, held for that
verifying (`waitVerifying`, main's 9b985062), its reruns kept. -/
theorem rejoin_keeps (st : Stepping) (ti : Nat) (t : Task) (c : Bool) (ht : st.s.tasks.getD ti default = t)
    (_hr : t.reruns ≠ []) :
    (rejoinAttester st ti c).s.tasks.getD ti default = t ∨
      ((rejoinAttester st ti c).s.tasks.getD ti default).reruns = [] ∨
      (rejoinAttester st ti c).s.tasks.getD ti default = { t with wait := WaitVerifying } := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · exact Or.inl ht
  · split
    · unfold waitVerifying
      split
      · exact Or.inl ht
      · rcases Nat.lt_or_ge ti st.s.tasks.length with hi | hi
        · right; right
          simp only [putTask]
          rw [List.getD_eq_getElem?_getD, List.getElem?_set_self (by simpa using hi), Option.getD_some, ht]
        · left
          simp only [putTask]
          rw [List.set_eq_of_length_le (by simpa using hi)]
          exact ht
    · split
      all_goals
        simp only [emit_tasks, clearRejoinedRound_eq, mootOwed_tasks, putTask]
        rcases Nat.lt_or_ge ti st.s.tasks.length with hi | hi
        · right; left
          rw [List.getD_eq_getElem?_getD, List.getElem?_set_self (by simpa using hi), Option.getD_some]
          all_goals rfl
        · left
          rw [List.set_eq_of_length_le (by simpa using hi)]
          exact ht

/-- The copy's loop body keeps a task at its merge while a rerun is owed (Step.lean:659-660). -/
theorem settleStep_keeps_merge : BodyKeepsMerge SettleAttest.settleStep := by
  intro settled t st ti ht hti hp hr
  have hrr : t.reruns.isEmpty = false := by
    cases h : t.reruns with
    | nil => exact absurd h hr
    | cons _ _ => rfl
  have hy := SettleAttest.settleBody_yield settled t st
  generalize SettleAttest.settleStep settled t st = y at hy ⊢
  unfold SettleAttest.settleBody at hy
  dsimp only [Id.run, pure, bind] at hy
  try rw [hti] at hy
  repeat' split at hy
  all_goals (injection hy with hy; subst hy)
  all_goals first
    | exact Or.inl ht
    | exact rejoin_keeps st ti t _ ht hr
    | (exfalso; simp_all)

theorem control : BodyKeepsMerge SettleAttest.settleStep := settleStep_keeps_merge

/-- The control on the same task: the copy's body keeps task `a` as it stood. -/
theorem control_here : (SettleAttest.settleStep waitingAtMerge.s T waitingAtMerge).s.tasks.getD 0 default = T := by
  decide +kernel

/-- info: 'Workflow.Faults.RoundSettleSkips.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.RoundSettleSkips.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.RoundSettleSkips.rejoin_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejoin_keeps
/-- info: 'Workflow.Faults.RoundSettleSkips.settleStep_keeps_merge' depends on axioms: [propext, Classical.choice,
Quot.sound] -/
#guard_msgs in #print axioms settleStep_keeps_merge
/-- info: 'Workflow.Faults.RoundSettleSkips.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.RoundSettleSkips.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.RoundSettleSkips
