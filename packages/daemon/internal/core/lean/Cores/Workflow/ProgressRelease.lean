import Cores.Workflow.ProgressRelease2
import Cores.Workflow.ReportRuleSettle
import Cores.Workflow.C5Queue
import Cores.Workflow.LackingOnce
import Cores.Workflow.OwnHeadRead
import Cores.Workflow.ProgressJoinedHead

/-!
# The release lemmas: each next move is a move

LEGION's agreement of 2026-12-17 22:45Z asks, for each case of `NextMove`, a lemma that the act which meets it moves
the task, so that a case is a move and not a label. Each lemma below names that act, as the engine or the core makes
it, and what it leaves of the task:

- M1 `owed_releases`: the engine's start of the owed task opens its run (`EngineWrite.startRun`, or `CloseAct.startRun`
  inside the close: `startWrite`, with the run's record and the sign-off at its place deleted, `started`), and its
  delivery (`Delivered`) closes the owe: the task's case is now its open run (M3). The start's entry premise holds under
  the contract wherever the role's highest entry has room above it (`owed_entry_room`).
- M2 `held_releases` (`ProgressRelease2.lean`): the close's `AgentAvailable` releases a held start nothing blocks: the
  task waits for nothing and runs with its start owed (M1) or its merge in another issue's branch (M7), or is
  verifying at its merge; `held_moves` reads that as a next move or a finished task. It needs no hypothesis beyond
  `Inv`: `Occupants` reads every occupant (LEGION decision 11), and `HeldOccupantCx.cx_unreleased` is the state, now
  outside `Inv`, where an occupant held for its children breaks the release.
- M3 `report_releases`: the worker's report of the open run, where rule 17 takes it (`Taken`), is what the core's step
  answers (`report_afterTaken`, `report_taken`), its answer meets R9 read from doc.go
  (`valid_report_advances_rule_settle`), and the row rule 17 writes for it is completed at the report's time, or at 1
  where that time is not above 0 (`ratedRow`'s `max at 1`), so never at 0.
- M4 `read_releases`: the read's answer the engine's guard takes (`EngineWrite.readAnswer`, `ReadAnswerOK`), written
  over the task's joined inputs (`answered`), that covers the task's own head ends the read's case;
  `read_releases_ownHead`: the answer holding the task's own head at its joined head (`ownHeadAnswer`) is one the guard
  takes (`ownHead_admitted`) wherever it takes any, and covers the own head over joined inputs sorted by key
  (`ownHead_covers`, `headOf_putInput`).
- M5 `join_releases`: the join's answer (`EngineWrite.joinAnswer`) ends the wait, and the engine's start of the step
  (`EngineWrite.startRun`, `CloseAct.startRun`) opens its run: idle, its run open (M3). Both writes' premises come from
  the invariant but the start's entry (`join_run` is the same without the invariant).
- M6 `waitsOn_releases`: once the task waited for is finished, no wait on it stands; `needsWait_releases`: once the
  need is done, an unstarted task's wait on it ends, and once every need is done the task is M9's.
- M7, one per `NoticeOwed` constructor:
  `acceptance_releases` (the sign-off: the engine's move one place on from the acceptance, which attests nothing, to the
  next step, running, its start left to the fact; the acceptance notice is owed no more; the head the move carries is
  the one the heads' invariant `Heads.HeadsKept` keeps, or, at the last recording place of a task that implements
  nothing, the joined head the owner's sign-off writes, LEGION 06:55:33Z, `SignOffRules`; `acceptance_move`),
  `pullRequestElsewhere_releases` (the owner's write of the pull request at the reported head, then the core's own
  pull-request event, which moves the implementing task on: `moveOn`), `reviewRound_releases` (the reviewer's next
  report, taken, as M3), `closeHeld_releases` (the engine's take of the merge, to verifying, its head not empty by
  `Heads.HeadsKept` where the task implements, else a premise: a task that implements nothing may have passed at `""`),
  `mergedIntoIssueBase_releases` (no GitHub write turns that merge back while the task stands idle at its merge,
  `KeepsBranchMerge`, `mergedIntoIssueBase_refused`; a new own pull request is rule 2's core event,
  `MergePullRules.starts_merger`; the act the notice names is a person's close of the issue, which takes it out of the
  workflow, where `Progressing` asks nothing), `pullRequestClosed_releases` (the architect's reopen of the pull request,
  a GitHub write after which the task's case is M8, or the issue's close).
- M8 `mergeQueued_releases`: GitHub's merge of the queued pull request to main (`EngineWrite.gitHub`) leaves the task's
  take owed (`mergeTakes`), and the engine's take (`EngineWrite.engineMove` to verifying) gives it: finished; the head it
  keeps is not empty by `Heads.HeadsKept` where the task implements, else a premise, as for `closeHeld_releases`.
- M9, both starts the close may make of a ready task (`ReadyAt`): `startReady_releases`, the start that waits for
  nothing (`CloseAct.readyMove`, `readyWrite`, an `EngineWrite.engineMove` to place 1) and its run's start
  (`EngineWrite.startRun`, `CloseAct.startRun`): idle, started, its run open (M3); `startReady_join_releases`, the start
  that waits for its join (`CloseAct.readyJoin`, `EngineWrite.readyJoin`, `joinStart`): running at place 1, waiting for
  its join (M5), then the join's answer and the run's start (`join_run`): idle, started, its run open (M3). The run's
  task with no plan (id `""`), which `ReadyAt` excludes, is moved by the plan's first version (`noPlan_releases`) of an
  issue in the workflow.

`engineMove_releases` is the engine's move to finished that M7's `closeHeld` and M8 use; it takes the heads'
invariant of the task before the move (`Heads.Good`, `Heads.Prem`), that the task implements or carries a head
(`hhd`: since the owner withdrew rule 16b, LEGION 2026-12-20 18:28Z, a task that implements nothing may pass at `""`;
at its merge that is `NothingToMerge`'s state, which the finish of a task with no work closes, LEGION 18:32Z,
t-g1-mnp), and the done-task guard of `engineMove`. `prem_of_headRecordedAt` reads `engineMove`'s `HeadRecordedAt` as
`Heads.Prem`.
-/

namespace Workflow
namespace Progress

set_option linter.unusedSimpArgs false

/-! ## Reading the cases -/

/-- A running task is not finished. -/
theorem finished_running {t : Task} (h : t.state = TaskRunning) : Finished t = false := by
  simp [Finished, inputDone, isDone, standsOnMain, stepsPassed, h, TaskRunning, TaskVerifying, TaskDone, TaskPassed]

/-- A verifying task is finished. -/
theorem finished_verifying {t : Task} (h : t.state = TaskVerifying) : Finished t = true := by
  simp [Finished, inputDone, isDone, h]

/-- Each notice a configuration owes names its task and place. -/
theorem noticeOwed_place {s : State} {t : Task} {n : Notice} (h : NoticeOwed s t n) : n.task = t.id ∧ n.place = t.«at» := by
  cases h <;> exact ⟨rfl, rfl⟩

/-- With distinct ids, the task of a list of `t`'s id is the one at `t`'s index. -/
theorem task_at_index {l : List Task} (hN : (l.map (·.id)).Nodup) {i : Nat} (hi : i < l.length) {u : Task}
    (hu : u ∈ l) (hid : u.id = (l.getD i default).id) : u = l.getD i default :=
  (Release.getD_eq_of_id hN hi hu hid.symm).symm

theorem getD_mem_of_lt {l : List Task} {i : Nat} (hi : i < l.length) : l.getD i default ∈ l := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi]; exact List.getElem_mem hi

/-! ## The engine's writes the releases make -/

theorem release_succ_ne (a : Int64) : a + 1 ≠ a := by
  intro h
  have := congrArg Int64.toBitVec h
  simp at this

theorem release_stepAt_zero (t : Task) : stepAt t 0 = (default, false) := by
  unfold stepAt; simp

/-- A running task is neither passed nor done: `engineMove`'s done-task guard (a passed, verifying or done task moves
only verifying to done in place) asks nothing of its move. -/
theorem not_passed_of_running {t : Task} (h : t.state = TaskRunning) :
    ¬ (t.state = TaskPassed ∨ isDone t = true) := by
  rintro (hp | hd)
  · rw [h] at hp; exact absurd hp (by decide)
  · unfold isDone at hd; rw [h] at hd; exact absurd hd (by decide)

/-- A task that has not started stands at place 0, whose phase is the default step's: it stands at no phase other. -/
theorem not_unstarted_of_phase {t : Task} {p : Phase} (hp : phaseAt t = p) (hne : (default : LineStep).phase ≠ p) :
    ¬ Unstarted t := by
  intro hU
  apply hne
  rw [← hp]
  unfold phaseAt
  rw [hU.2.2, release_stepAt_zero]

/-- `clearHandoff` writes only the linked pull requests' decisions and the rows. -/
theorem clearHandoff_frame (s : State) (i : Nat) :
    (clearHandoff s i).tasks = s.tasks ∧ (clearHandoff s i).pullRequest = s.pullRequest ∧
      (clearHandoff s i).closeHeld = s.closeHeld ∧ (clearHandoff s i).runningAgents = s.runningAgents ∧
      (clearHandoff s i).runs = s.runs ∧ (clearHandoff s i).entries = s.entries ∧
      (clearHandoff s i).openRuns = s.openRuns ∧ (clearHandoff s i).generation = s.generation ∧
      (clearHandoff s i).owed = s.owed := by
  unfold clearHandoff
  dsimp only
  split
  · exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
  · split <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

/-- The engine's move to a step where the task runs writes it and clears that step's handoff. -/
theorem moveWrite_running {s : State} {i : Nat} {t : Task} {m : Bool} (hr : t.state = TaskRunning)
    (hs : (stepAt t t.«at»).2 = true) : moveWrite s i t m = clearHandoff (withTask s i t) i := by
  have hv : t.state ≠ TaskVerifying := by rw [hr]; decide
  unfold moveWrite
  dsimp only
  rw [ite_eq_right hv, ite_eq_left ⟨hr, hs⟩]

/-- The engine's move to verifying writes the task and whether the merger's completion is owed. -/
theorem moveWrite_verifying {s : State} {i : Nat} {t : Task} {m : Bool} (hv : t.state = TaskVerifying) :
    moveWrite s i t m = { withTask s i t with mergerOwed := m } := by
  unfold moveWrite
  dsimp only
  rw [ite_eq_left hv, ite_eq_right fun h => absurd (hv.symm.trans h.1) (by decide)]

/-- The engine's write of the issue's own pull request alone is a GitHub write wherever it keeps a merge to main. -/
theorem gitHubWrite_pr (s : State) (pr : PullRequest)
    (h : MergedToMain s.pullRequest.state s.pullRequest.mergedIntoIssueBase →
      MergedToMain pr.state pr.mergedIntoIssueBase) : GitHubWrite s { s with pullRequest := pr } :=
  ⟨h, fun _ _ _ => rfl, rfl, fun _ _ => ⟨rfl, id⟩, rfl⟩

/-- A write whose pull request before it is not merged keeps a merge into another issue's branch (there is none). -/
theorem keepsBranchMerge_of_not_merged (s s' : State) (h : s.pullRequest.state ≠ PullRequestMerged) :
    KeepsBranchMerge s s' := fun _ hm => absurd hm h

/-- The record of the run the start of the open run `r` opens: its task, place, role, claim and entry
(`record.StartRun`). -/
def runOf (r : OpenRun) : Run :=
  { (default : Run) with task := r.task, place := r.place, role := r.role, claim := r.claim, entry := r.entry }

/-- The state the engine's start of the open run `r` leaves (`startWrite`): the open run, its record `runOf r`, the
role's entry raised, and the owner's sign-off at its place deleted (`StartRows`' first case). -/
def started (s : State) (r : OpenRun) : State := startWrite s r (runOf r) (withoutSignOffAt s r.task r.place)

/-- The engine's start of the open run `r` of a task of the plan at its place, where the task of its id at its place
runs there waiting for nothing, `r` is of its step's role (`StartsStep`, `record.StartRun`), its entry is at most one
above the role's and no other run of its task, place and role stands open in the generation (`StartRunApart`), is a
write the contract admits (`EngineWrite.startRun`) and a close act (`CloseAct.startRun`). -/
theorem started_write (s : State) (r : OpenRun) (hg : r.generation = s.generation)
    (hex : ∃ t ∈ s.tasks, t.id = r.task ∧ t.«at» = r.place)
    (hS : ∀ t ∈ s.tasks, t.id = r.task → t.«at» = r.place →
      t.state = TaskRunning ∧ t.wait = "" ∧ (stepAt t t.«at»).2 = true ∧
        (phaseAt t = Merging → s.pullRequest.state = PullRequestMerged →
          s.pullRequest.mergedIntoIssueBase = true ∨ s.closeHeld = true))
    (hR : StartsStep s r)
    (hE : 0 < r.entry → r.entry ≤ max (highestEntry s.runs r.role) (roleEntry s.entries r.role) + 1)
    (hA : StartRunApart s r) :
    EngineWrite s (started s r) [] [(r.task, r.place)] ∧ CloseAct s (.write (started s r)) := by
  obtain ⟨t, ht, h1, h2⟩ := hex
  have hw : ∃ t ∈ s.tasks, t.id = r.task ∧ t.«at» = r.place ∧ t.state = TaskRunning ∧ t.wait = "" :=
    ⟨t, ht, h1, h2, (hS t ht h1 h2).1, (hS t ht h1 h2).2.1⟩
  exact ⟨EngineWrite.startRun s r (runOf r) (withoutSignOffAt s r.task r.place) hg hS rfl rfl rfl rfl rfl hE
      (Or.inl rfl) hR hw hA,
    CloseAct.startRun s r (runOf r) (withoutSignOffAt s r.task r.place) hg hw hS rfl rfl rfl rfl rfl hE (Or.inl rfl)
      hR hA⟩

/-! ## M1 -/

/-- The open run the engine's start of the owed task `o` opens, in the issue's generation. -/
def startedRun (s : State) (o : Owed) : OpenRun :=
  { generation := s.generation, task := o.task, place := o.place, role := o.role, claim := o.claim, entry := o.entry,
    retroOpen := false }

theorem step_delivered (s : State) («at» : Core.Time) (id : Core.EffectID) :
    step s (NewDelivered «at» id) =
      ((closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == id) Core.Delivered).s,
        (closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == id) Core.Delivered).effects) := by
  simp [step, NewDelivered, EventReport, EventDelivered]

/-- The entry premise of the start of an owed task's run holds under the contract (`EntriesBelow`: an owe's entry is
at most the role's) wherever the role's highest entry has room above it in `Int64`. -/
theorem owed_entry_room {s : State} {o : Owed} (hC : Contract s) (ho : o ∈ s.owed)
    (hroom : max (highestEntry s.runs o.role) (roleEntry s.entries o.role) <
      max (highestEntry s.runs o.role) (roleEntry s.entries o.role) + 1) :
    0 < o.entry → o.entry ≤ max (highestEntry s.runs o.role) (roleEntry s.entries o.role) + 1 :=
  fun _ => Int64.le_trans (hC.2.2.2.2.2.2.2.1.2 o ho) (Int64.le_of_lt hroom)

/-- **M1**: the engine's start of an owed task opens its run, and the delivery closes the owe; the task, unchanged,
then has its open run: its case is M3 (its report is owed, or taken). -/
theorem owed_releases (s : State) (o : Owed) (t : Task) («at» : Core.Time) (ht : t ∈ s.tasks) (_ho : o ∈ s.owed)
    (hot : o.task = t.id) (hop : o.place = t.«at»)
    (hS : ∀ u ∈ s.tasks, u.id = o.task → u.«at» = o.place →
      u.state = TaskRunning ∧ u.wait = "" ∧ (stepAt u u.«at»).2 = true ∧
        (phaseAt u = Merging → s.pullRequest.state = PullRequestMerged →
          s.pullRequest.mergedIntoIssueBase = true ∨ s.closeHeld = true))
    (hR : StartsStep s (startedRun s o))
    (hE : 0 < o.entry → o.entry ≤ max (highestEntry s.runs o.role) (roleEntry s.entries o.role) + 1)
    (hA : StartRunApart s (startedRun s o)) :
    EngineWrite s (started s (startedRun s o)) [] [(o.task, o.place)] ∧
      CloseAct s (.write (started s (startedRun s o))) ∧
      t ∈ (step (started s (startedRun s o)) (NewDelivered «at» o.effect)).1.tasks ∧
      OpenRunAt (step (started s (startedRun s o)) (NewDelivered «at» o.effect)).1 t ∧
      o ∉ (step (started s (startedRun s o)) (NewDelivered «at» o.effect)).1.owed := by
  obtain ⟨hW, hC⟩ := started_write s (startedRun s o) rfl ⟨t, ht, hot.symm, hop.symm⟩ hS hR hE hA
  rw [step_delivered, closeOwed_eq]
  refine ⟨hW, hC, ht, ?_, ?_⟩
  · exact ⟨startedRun s o, by simp [started, startWrite], hot, hop, rfl⟩
  · simp [started, startWrite]

/-! ## M3 -/

theorem step_report (s : State) («at» : Core.Time) (r : Report) : step s (NewReport «at» r) = report s «at» r := by
  simp [step, NewReport, EventReport]

/-- The row rule 17 writes for a report is completed at the report's time, or at 1 where that time is not above 0
(`ratedRow`, as Go's `max(at, 1)`), so never at 0, at the report's role. -/
theorem completedRow_completed (s : State) («at» : Core.Time) (r : Report) :
    (completedRow s «at» r).completed = max «at» 1 ∧ (completedRow s «at» r).completed ≠ 0 ∧
      (completedRow s «at» r).role = r.role := by
  have hrole : (Case.row s r).role = r.role := by
    unfold Case.row
    split
    · exact (rowAt_key _ _ _ _).2.2
    · exact (rowAt_key _ _ _ _).2.2
  have hc : (completedRow s «at» r).completed = max «at» 1 := by
    unfold completedRow ratedRow
    split <;> split <;> rfl
  refine ⟨hc, ?_, ?_⟩
  · rw [hc]
    intro h0
    have h1 : (1 : Int64) ≤ max «at» 1 := by
      rw [Int64.max_def]
      split
      · exact Int64.le_iff_toInt_le.2 (Int.le_refl _)
      · rename_i hle
        have h1t : (1 : Int64).toInt = 1 := by decide
        rw [Int64.le_iff_toInt_le] at hle ⊢
        omega
    rw [h0, Int64.le_iff_toInt_le] at h1
    exact absurd h1 (by decide)
  · unfold completedRow ratedRow
    split <;> split <;> exact hrole

/-- **M3**: the worker's report of the open run, where rule 17 takes it (`Taken`), is the core's answer from rule 17 on
(`report_afterTaken`: `afterTaken` starts from `takenSt`, which writes `completedRow` into the rows and closes the run's
owe as advanced), some stepping rule 17 reaches (`report_taken`), and meets R9 read from doc.go, the settle read
through `settle_moves` (`valid_report_advances_rule_settle`); the row it writes is completed at the report's time, or
at 1 where that time is not above 0, so never at 0. -/
theorem report_releases (s : State) (t : Task) («at» : Core.Time) (r : Report) (_hown : ReportOwed s t)
    (hT : Taken s r) :
    step s (NewReport «at» r) = report.settleStep (afterTaken s «at» r) ∧
      Finishes s «at» r (step s (NewReport «at» r)) ∧
      ValidReportAdvancesRuleSettleOn (step s (NewReport «at» r)) s «at» r ∧
      (completedRow s «at» r).completed = max «at» 1 ∧ (completedRow s «at» r).completed ≠ 0 ∧
      (completedRow s «at» r).role = r.role := by
  rw [step_report]
  exact ⟨report_afterTaken hT, report_taken hT, by
    have := valid_report_advances_rule_settle.at s «at» r
    rwa [ValidReportAdvancesRuleSettleAt, ValidReportAdvancesRuleWithAt, step_report] at this,
    completedRow_completed s «at» r⟩

/-! ## M4 -/

/-- An attesting task of a state that keeps the invariant stands on a plan that attests (`Carried`'s fourth clause). -/
theorem attests_of_attesting {s : State} {t : Task} (hI : Inv s) (ht : t ∈ s.tasks) (hA : Attesting t) :
    s.attests = true := by
  obtain ⟨-, -, hL, -⟩ := hI
  have h4 := ((hL t ht).2 (by simp)).2.2.2.1
  rcases hA with h | h
  · exact h4 (Or.inl h)
  · exact h4 (Or.inr h.2)

/-- `readInputs` reads none of the fields the read's answer writes of the task: its joined inputs and the digest. -/
theorem readInputs_fields (s : State) (t : Task) (ji rc : List Input) (k : Bool) :
    readInputs s { t with joinedInputs := ji, readCompared := rc, readComparedKnown := k } = readInputs s t := rfl

/-- `neededAttestationHeads` reads of the tasks only the fields `SettleAttest.view` holds. -/
theorem neededAttestationHeads_view {sa sb : State}
    (h : sb.tasks.map SettleAttest.view = sa.tasks.map SettleAttest.view)
    (he : sb.evidence = sa.evidence) (t : Task) : neededAttestationHeads sb t = neededAttestationHeads sa t := by
  unfold neededAttestationHeads
  rw [SettleAttest.implementationInputs_view h t, he]
  simp only [OwnHeadRead.reads_view h]
  congr 3
  funext x r
  obtain ⟨hok, hv⟩ := SettleAttest.taskOf_view h x.task
  generalize Workflow.taskOf sb.tasks x.task = p at hok hv
  generalize Workflow.taskOf sa.tasks x.task = q at hok hv
  obtain ⟨u, ok⟩ := p
  obtain ⟨v, ok'⟩ := q
  dsimp only at hok hv ⊢
  subst hok
  have hp : u.passedHead = v.passedHead := congrArg (fun w => w.2.2.2.1) hv
  rw [hp]

/-- A write of one task that keeps every field the join readers read (`SettleAttest.view`) keeps every read's inputs. -/
theorem readInputs_withTask (s : State) (i : Nat) (t' : Task)
    (hv : SettleAttest.view t' = SettleAttest.view (s.tasks.getD i default)) (x : Task) :
    readInputs (withTask s i t') x = readInputs s x := by
  have hmap : (withTask s i t').tasks.map SettleAttest.view = s.tasks.map SettleAttest.view := by
    show (s.tasks.set i t').map SettleAttest.view = s.tasks.map SettleAttest.view
    conv => rhs; rw [← C5Frames.set_getD_self s.tasks i]
    simp only [List.map_set, hv]
  unfold readInputs
  rw [SettleAttest.joinInputs_view hmap x, neededAttestationHeads_view hmap rfl x]

/-- **M4**: the read's answer that covers the task's own head ends the read's case. The engine takes the answer its
guard admits (`EngineWrite.readAnswer`: the plan attests, which the invariant gives of an attesting task, and the latest
run at its place stands, which a due read gives; `PullHeadRules.ReadAnswerOK`), writes it over the task's joined inputs
(`PullHeadRules.answered`) and records the digest of the inputs the read compared (`readCompared`, main's `read:<task>`);
where the joined inputs then hold the task's own head at its joined head, a read of it stands for the inputs it needs
(`readStands`: the write moves none of them, `readInputs_withTask`), so no read of the task it writes is due. -/
theorem read_releases (s : State) (i : Nat) (inputs : List Input) (hI : Inv s) (hi : i < s.tasks.length)
    (hA : Attesting (s.tasks.getD i default)) (hD : ReadDue s (s.tasks.getD i default))
    (hok : PullHeadRules.ReadAnswerOK s i inputs)
    (hc : headOf (PullHeadRules.answered (s.tasks.getD i default) inputs) ("head:" ++ (s.tasks.getD i default).id) =
      (s.tasks.getD i default).joinedHead) :
    let t := s.tasks.getD i default
    let t' := { t with joinedInputs := PullHeadRules.answered t inputs, readCompared := (readInputs s t).1,
                       readComparedKnown := true }
    EngineWrite s (withTask s i t') [] [] ∧ readStands (withTask s i t') t' = true ∧
      ¬ ReadDue (withTask s i t') t' := by
  intro t t'
  have hj : t.joinedHead ≠ "" := hok.1
  have hcov : ownHeadCovered t' = true := by
    have hc' : headOf t'.joinedInputs ("head:" ++ t'.id) = t'.joinedHead := hc
    simp only [ownHeadCovered, hc', beq_self_eq_true, Bool.and_true, bne_iff_ne, ne_eq]
    exact hj
  have hri : readInputs (withTask s i t') t' = readInputs s t := by
    rw [readInputs_fields]
    exact readInputs_withTask s i t' rfl t
  have hready : (readInputs s t).2 = true := by rw [LackingOnce.readInputs_ready]; exact hok.2.1
  have hst : readStands (withTask s i t') t' = true := by
    unfold readStands
    rw [hri, hready, hcov]
    show (true && true && true && (readInputs s t).1 == (readInputs s t).1) = true
    simp
  refine ⟨EngineWrite.readAnswer s i inputs hi (attests_of_attesting hI (getD_mem_of_lt hi) hA) hA hD.2.2 hok, hst,
    fun h => ?_⟩
  have h2 := h.2.1
  rw [hst] at h2
  exact absurd h2 (by decide)

/-- The answer of the read of a task's head that holds its own head at its joined head (`head:<task>`, the input
`attestationJoined` records first, `workflow/attestation.go:531-542`). -/
def ownHeadAnswer (t : Task) : List Input := [{ key := OwnHeadRead.ownKey t, head := t.joinedHead }]

/-- The engine's guard admits the own-head answer of the task at `i` wherever it admits any answer: the task's joined
head is not empty, its join is ready, and its pull request, where it has one, stands at its joined head. -/
theorem ownHead_admitted (s : State) (i : Nat) (hj : (s.tasks.getD i default).joinedHead ≠ "")
    (hready : (joinInputs s.tasks (s.tasks.getD i default)).2 = true)
    (hp : (s.tasks.getD i default).pullState = "" ∨
      (s.tasks.getD i default).pullHead = (s.tasks.getD i default).joinedHead) :
    PullHeadRules.ReadAnswerOK s i (ownHeadAnswer (s.tasks.getD i default)) := by
  refine ⟨hj, hready, fun x hx => Or.inl ?_, hp⟩
  simp only [ownHeadAnswer, List.mem_singleton] at hx
  subst hx
  exact ⟨rfl, rfl⟩

/-- Over a list of inputs sorted by key (the order the copy's `putInput` keeps, `C5Queue.put_pairwise`), the input
`putInput` writes is the one `headOf` finds at its key. -/
theorem headOf_putInput {l : List Input} (hl : l.Pairwise (fun a b => a.key < b.key)) (x : Input) :
    headOf (putInput l x) x.key = x.head := by
  have hlt : ∀ a b : Input, compare a.key b.key = .lt ↔ a.key < b.key := fun a b => string_compare_lt _ _
  have hsorted : (putInput l x).Pairwise (fun a b => a.key < b.key) := by
    refine put_pairwise (R := fun a b : Input => a.key < b.key) hlt (fun a b c => String.lt_trans) ?_ ?_ hl x
    · intro a b h1 h2
      have hne : compare a.key b.key ≠ .lt ∧ compare a.key b.key ≠ .eq := ⟨h1, h2⟩
      cases hc : compare a.key b.key with
      | lt => exact absurd hc hne.1
      | eq => exact absurd hc hne.2
      | gt => exact (string_compare_gt _ _).1 hc
    · intro a b h c
      have hab : a.key = b.key := Std.LawfulEqOrd.eq_of_compare h
      exact ⟨fun h' => hab ▸ h', fun h' => hab ▸ h'⟩
  generalize hL : putInput l x = L at hsorted
  have hmem : x ∈ L := by rw [← hL]; exact mem_put_self l x _
  have hget : ∀ q (h : q < L.length), L.getD q default = L[q] := fun q h => by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem h, Option.getD_some]
  have hR : ∀ q r (hq : q < L.length) (hr : r < L.length), q < r → L[q].key < L[r].key :=
    fun q r hq hr hqr => List.pairwise_iff_getElem.1 hsorted q r hq hr hqr
  have hmono : ∀ q r, q ≤ r → r < L.length → compare (L.getD r default).key x.key = .lt →
      compare (L.getD q default).key x.key = .lt := by
    intro q r hqr hr h
    rcases Nat.lt_or_eq_of_le hqr with hqr | rfl
    · rw [hget q (by omega)]
      rw [hget r hr] at h
      exact (string_compare_lt _ _).2 (String.lt_trans (hR q r (by omega) hr hqr) ((string_compare_lt _ _).1 h))
    · exact h
  obtain ⟨-, hlo, hhi, hfound⟩ := Queue.spec L x.key (fun a k => compare a.key k) hmono
  obtain ⟨p, hp, hpx⟩ := List.getElem_of_mem hmem
  generalize hb : binarySearchFunc L x.key (fun a k => compare a.key k) = res at hlo hhi hfound
  obtain ⟨j, found⟩ := res
  dsimp only at hlo hhi hfound
  have hpj : j ≤ p := by
    refine Nat.le_of_not_lt fun hjp => ?_
    have := hlo p hjp
    rw [hget p hp, hpx] at this
    exact absurd ((string_compare_lt _ _).1 this) (String.lt_irrefl _)
  have hjp : p ≤ j := by
    refine Nat.le_of_not_lt fun hpj' => ?_
    have h1 := hhi j (Nat.le_refl j) (by omega)
    rw [hget j (by omega)] at h1
    have h2 := hR j p (by omega) hp hpj'
    rw [hpx] at h2
    exact h1 ((string_compare_lt _ _).2 h2)
  have hjeq : j = p := Nat.le_antisymm hpj hjp
  subst hjeq
  have hf : found = true := by
    rw [hfound, hget j hp, hpx]
    simp [hp]
  unfold headOf
  simp only [hb, hf, ↓reduceIte, hget j hp, hpx]

/-- The sort premise of `headOf_putInput` is needed: over a list not sorted by key, the binary search `headOf` runs can
find an older input of the key `putInput` wrote, here at index 3 of six. -/
theorem headOf_putInput_unsorted :
    headOf (putInput [⟨"0", "o"⟩, ⟨"0", "o"⟩, ⟨"0", "o"⟩, ⟨"1", "o"⟩, ⟨"0", "o"⟩] ⟨"1", "N"⟩) "1" = "o" := by
  decide +kernel

/-- info: 'Workflow.Progress.headOf_putInput_unsorted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms headOf_putInput_unsorted

/-- Written over joined inputs sorted by key, the own-head answer covers the task's own head. -/
theorem ownHead_covers (t : Task) (hs : t.joinedInputs.Pairwise (fun a b => a.key < b.key)) :
    headOf (PullHeadRules.answered t (ownHeadAnswer t)) ("head:" ++ t.id) = t.joinedHead := by
  simp only [PullHeadRules.answered, ownHeadAnswer, List.foldl_cons, List.foldl_nil]
  exact headOf_putInput hs { key := OwnHeadRead.ownKey t, head := t.joinedHead }

/-- **M4, the own head**: where the engine's guard admits an answer of the task's read at all (its joined head not
empty, its join ready, its pull request, where it has one, at its joined head) and its joined inputs are sorted by key,
the answer holding its own head at its joined head is a write the engine makes, after which a read of the task stands
and none is due. -/
theorem read_releases_ownHead (s : State) (i : Nat) (hI : Inv s) (hi : i < s.tasks.length)
    (hA : Attesting (s.tasks.getD i default)) (hD : ReadDue s (s.tasks.getD i default))
    (hj : (s.tasks.getD i default).joinedHead ≠ "")
    (hready : (joinInputs s.tasks (s.tasks.getD i default)).2 = true)
    (hp : (s.tasks.getD i default).pullState = "" ∨
      (s.tasks.getD i default).pullHead = (s.tasks.getD i default).joinedHead)
    (hs : (s.tasks.getD i default).joinedInputs.Pairwise (fun a b => a.key < b.key)) :
    let t := s.tasks.getD i default
    let t' := { t with joinedInputs := PullHeadRules.answered t (ownHeadAnswer t), readCompared := (readInputs s t).1,
                       readComparedKnown := true }
    PullHeadRules.ReadAnswerOK s i (ownHeadAnswer t) ∧ EngineWrite s (withTask s i t') [] [] ∧
      readStands (withTask s i t') t' = true ∧ ¬ ReadDue (withTask s i t') t' :=
  ⟨ownHead_admitted s i hj hready hp,
    read_releases s i _ hI hi hA hD (ownHead_admitted s i hj hready hp) (ownHead_covers _ hs)⟩

/-! ## M5 -/

/-- The join's answer and the start of the run, of the task `T` at index `i` waiting for its join at a step: the
answer (`EngineWrite.joinAnswer`, on an attesting plan naming a head, `hhead`: Go asks the join again otherwise,
`workflow/task_copy.go:108-110`) ends the wait and leaves the start owed, and the engine's start of its step
(`EngineWrite.startRun`, `CloseAct.startRun`, of a run `r` of its id and place in the generation whose entry is at most
one above the role's) gives it: the task is idle with its run open (M3). -/
theorem join_run (s : State) (i : Nat) (T : Task) (head : String) (inputs : List Input) (blocked : Bool)
    (r : OpenRun) (hN : (s.tasks.map (·.id)).Nodup) (hi : i < s.tasks.length) (hT : s.tasks.getD i default = T)
    (hrun : T.state = TaskRunning) (hw : T.wait = WaitJoin) (hstep : (stepAt T T.«at»).2 = true)
    (hrg : r.generation = s.generation) (hrt : r.task = T.id) (hrp : r.place = T.«at»)
    (hM : phaseAt T = Merging → s.pullRequest.state = PullRequestMerged →
      s.pullRequest.mergedIntoIssueBase = true ∨ s.closeHeld = true)
    (hR : (stepAt T T.«at»).1.role = r.role)
    (hE : 0 < r.entry → r.entry ≤ max (highestEntry s.runs r.role) (roleEntry s.entries r.role) + 1)
    (hA : StartRunApart s r) (hhead : s.attests = true → head ≠ "") :
    let t1 := { T with wait := "", joinedHead := head, joinedInputs := inputs, joinBlocked := blocked }
    let s1 := withTask s i t1
    EngineWrite s s1 [(T.id, T.«at»)] [] ∧ EngineWrite s1 (started s1 r) [] [(T.id, T.«at»)] ∧
      CloseAct s1 (.write (started s1 r)) ∧ (started s1 r).tasks.getD i default = t1 ∧ Idle t1 ∧
      OpenRunAt (started s1 r) t1 := by
  subst hT
  intro t1 s1
  have hlt1 : i < s1.tasks.length := by show i < (s.tasks.set i t1).length; rw [List.length_set]; exact hi
  have hget : s1.tasks.getD i default = t1 := C5Frames.getD_set_self hi
  have hN1 : (s1.tasks.map (·.id)).Nodup := by
    show ((s.tasks.set i t1).map (·.id)).Nodup
    rw [C5Frames.map_id_set (l := s.tasks) (x := t1) rfl]; exact hN
  obtain ⟨hW2, hC2⟩ := started_write s1 r hrg
    ⟨t1, by rw [← hget]; exact getD_mem_of_lt hlt1, hrt.symm, hrp.symm⟩ (fun u hu hid _ => by
    have hu' : u = t1 := (task_at_index hN1 hlt1 hu (by rw [hid, hrt, hget])).trans hget
    subst hu'
    exact ⟨hrun, rfl, hstep, hM⟩) (fun u hu hid => by
    have hu' : u = t1 := (task_at_index hN1 hlt1 hu (by rw [hid, hrt, hget])).trans hget
    subst hu'
    rw [hrp]; exact hR) hE hA
  rw [hrt, hrp] at hW2
  exact ⟨EngineWrite.joinAnswer s i head inputs blocked hw (fun h0 => by
      have h0' : (s.tasks.getD i default).«at» = 0 := h0
      rw [h0', release_stepAt_zero] at hstep
      exact absurd hstep (by decide)) hhead, hW2, hC2, hget, ⟨hrun, rfl⟩,
    ⟨r, List.mem_append_right _ (List.mem_singleton_self _), hrt, hrp, hrg⟩⟩

/-- **M5**: the join's answer (`EngineWrite.joinAnswer`) ends the task's wait, and the engine's start of its step
(`EngineWrite.startRun`, `CloseAct.startRun`, of a run `r` of its id and place in the generation) opens its run: the
task is idle with its run open (M3), and the start the answer left owed is given. Both writes are allowed: the start's
premise holds of the answered task (its step stands, `Carried`; it is the one task of its id, `Contract`), but at a
merge whose pull request merged to main with no close held, where the engine takes the merge instead
(`engineMove_releases`), and its entry is the run's (`hE`: at most one above the role's); on an attesting plan the
answer names a head (`hhead`). -/
theorem join_releases (s : State) (i : Nat) (head : String) (inputs : List Input) (blocked : Bool) (r : OpenRun)
    (hI : Inv s) (hi : i < s.tasks.length) (hrun : (s.tasks.getD i default).state = TaskRunning)
    (hw : (s.tasks.getD i default).wait = WaitJoin) (hrg : r.generation = s.generation)
    (hrt : r.task = (s.tasks.getD i default).id) (hrp : r.place = (s.tasks.getD i default).«at»)
    (hM : phaseAt (s.tasks.getD i default) = Merging → s.pullRequest.state = PullRequestMerged →
      s.pullRequest.mergedIntoIssueBase = true ∨ s.closeHeld = true)
    (hR : (stepAt (s.tasks.getD i default) (s.tasks.getD i default).«at»).1.role = r.role)
    (hE : 0 < r.entry → r.entry ≤ max (highestEntry s.runs r.role) (roleEntry s.entries r.role) + 1)
    (hA : StartRunApart s r) (hhead : s.attests = true → head ≠ "") :
    let t := s.tasks.getD i default
    let t1 := { t with wait := "", joinedHead := head, joinedInputs := inputs, joinBlocked := blocked }
    let s1 := withTask s i t1
    EngineWrite s s1 [(t.id, t.«at»)] [] ∧ EngineWrite s1 (started s1 r) [] [(t.id, t.«at»)] ∧
      CloseAct s1 (.write (started s1 r)) ∧ (started s1 r).tasks.getD i default = t1 ∧ Idle t1 ∧
      OpenRunAt (started s1 r) t1 := by
  obtain ⟨⟨⟨hN, -, -⟩, -⟩, -, hL, -⟩ := hI
  have hmem : s.tasks.getD i default ∈ s.tasks := getD_mem_of_lt hi
  have hstep : (stepAt (s.tasks.getD i default) (s.tasks.getD i default).«at»).2 = true := by
    obtain ⟨-, -, h3, -⟩ := (hL _ hmem).2 (by simp)
    rcases h3 hrun with h | ⟨-, h⟩
    · exact h
    · exact absurd (hw.symm.trans h) (by decide)
  exact join_run s i _ head inputs blocked r hN hi rfl hrun hw hstep hrg hrt hrp hM hR hE hA hhead

/-! ## M6 -/

/-- **M6**: once the task waited for is finished, no wait on it stands. -/
theorem waitsOn_releases {s : State} {t u : Task} (hu : Finished u = true) : ¬ WaitsFor s t u := by
  intro h
  cases h <;> simp_all

/-- **M6 for a task that has not started** (`needsWait`): once the need is done the case's premise fails for it, and
once every need is done the task's case is M9 (`startReady`). -/
theorem needsWait_releases {s : State} {t u : Task} (hu : NeedDone s u) :
    ¬ ¬ NeedDone s u ∧ ∀ (reaches : Notice → Prop), Unstarted t →
      (∀ n ∈ t.needs, ∃ v ∈ s.tasks, v.id = n ∧ NeedDone s v) → NextMove reaches s t :=
  ⟨fun h => h hu, fun _ ht hn => NextMove.startReady ht hn⟩

/-! ## M7 -/

/-- The converse of `Heads.headRecordedAt_of_prem`: of a task of the shape `Heads.Shape`, `HeadRecordedAt` (the
premise `EngineWrite.engineMove` reads) is the heads' invariant's `Heads.Prem` (the recording places are the same
reading, and a line of that shape is shorter than `2 ^ 62`). -/
theorem prem_of_headRecordedAt {u : Task} (hS : Heads.Shape u) (h : HeadRecordedAt u) : Heads.Prem u := by
  rcases h with hsp | ⟨-, hall⟩
  · exact Or.inl hsp
  · refine Or.inr fun j hj hr => ?_
    have h1 : j + 1 < u.«at».toInt.toNat := hall j hj hr
    have h2 := Heads.toInt_ofNat_lt (show j + 1 < 2 ^ 62 by have := hS.1; omega)
    rw [Int64.lt_iff_toInt_lt, h2]
    omega

/-- The task the sign-off moves: one place on, its passed head `ph`, its join's queue mark cleared. -/
def signedOff (t : Task) (ph : String) : Task := { t with «at» := t.«at» + 1, passedHead := ph, joinUnqueued := false }

/-- What the sign-off of the task at `i` leaves, the moved task carrying the passed head `ph`: the engine's write
(`EngineWrite.engineMove`, its start left owed but at a merge whose own pull request merged into another issue's branch),
the task written at `i`, idle, and no acceptance notice owed of its old place. -/
def SignOffMoves (s : State) (i : Nat) (ph : String) : Prop :=
  let t := s.tasks.getD i default
  let t' := signedOff t ph
  let s' : State := { moveWrite s i t' false with runningAgents := s.runningAgents }
  EngineWrite s s' (if ¬ (phaseAt t' = Merging ∧ s.pullRequest.state = PullRequestMerged ∧
      s.pullRequest.mergedIntoIssueBase = true) then [(t.id, t.«at» + 1)] else []) [] ∧
    s'.tasks.getD i default = t' ∧ Idle t' ∧
    ∀ n, NoticeOwed s' t' n →
      n ≠ { (default : Notice) with to := s.owner, kind := NoticePhaseFinished, task := t.id, place := t.«at» }

/-- The sign-off's move with the passed head `ph`, wherever `engineMove`'s head premises hold of it. -/
theorem acceptance_move (s : State) (i : Nat) (ph : String) (hi : i < s.tasks.length)
    (hidle : Idle (s.tasks.getD i default)) (hacc : phaseAt (s.tasks.getD i default) = Accepting)
    (hna : (stepAt (s.tasks.getD i default) (s.tasks.getD i default).«at»).1.attests = false)
    (hp : (stepAt (s.tasks.getD i default) ((s.tasks.getD i default).«at» + 1)).2 = true)
    (hph : ph = (s.tasks.getD i default).passedHead ∨ ph ≠ "" ∧
      ((s.tasks.getD i default).«at» = lastImplementation (s.tasks.getD i default) ∨
        implements (s.tasks.getD i default) = false) ∧
      (phaseAt (s.tasks.getD i default) = Accepting → implements (s.tasks.getD i default) = false →
        ph = (s.tasks.getD i default).joinedHead))
    (hrec : s.attests = true → HeadRecordedAt (signedOff (s.tasks.getD i default) ph) → ph ≠ "") :
    SignOffMoves s i ph := by
  unfold SignOffMoves
  intro t t' s'
  have hst : (stepAt t' t'.«at»).2 = true := by
    show (stepAt t' (t.«at» + 1)).2 = true
    rw [Rows.stepAt_congr (a := t') (b := t) rfl]; exact hp
  have hrun : t'.state = TaskRunning := hidle.1
  have hd : isDone t' = false := by
    show (t.state == TaskVerifying || t.state == TaskDone) = false
    rw [hidle.1]; decide
  have hnd : ¬ isDone t' = true := by rw [hd]; decide
  have hnu : ¬ Unstarted t := not_unstarted_of_phase hacc (by decide)
  have hW := EngineWrite.engineMove s i t' false s.runningAgents hi rfl (Or.inl rfl) hph (Or.inr ⟨rfl, hna⟩)
    hrec (fun h => absurd (hrun.symm.trans h) (by decide)) (fun h => absurd h hnd) (fun hU => absurd hU hnu)
    (fun h => absurd h (not_passed_of_running hidle.1))
    (Or.inr (Or.inl ⟨hrun, hidle.2, hst⟩)) (fun h => absurd h (by decide)) (Or.inl rfl) (fun _ => Or.inl rfl)
    (by show (s.tasks.getD i default).wait ≠ WaitJoin; rw [hidle.2]; decide)
    (fun hw => absurd (hidle.2.symm.trans hw) (by decide))
    (fun hm => absurd (hacc.symm.trans hm) (by decide))
  rw [ite_eq_right hnd] at hW
  have hW' : EngineWrite s s' (if ¬ (phaseAt t' = Merging ∧ s.pullRequest.state = PullRequestMerged ∧
      s.pullRequest.mergedIntoIssueBase = true) then [(t.id, t.«at» + 1)] else []) [] := by
    by_cases hm : phaseAt t' = Merging ∧ s.pullRequest.state = PullRequestMerged ∧
        s.pullRequest.mergedIntoIssueBase = true
    · rw [ite_eq_right (fun h => h.2 hm)] at hW
      rw [ite_eq_right (fun h => h hm)]
      exact hW
    · rw [ite_eq_left ⟨hrun, hm⟩] at hW
      rw [ite_eq_left hm]
      exact hW
  refine ⟨hW', ?_, hidle, fun n hn he => ?_⟩
  · show (moveWrite s i t' false).tasks.getD i default = t'
    rw [moveWrite_running hrun hst, (clearHandoff_frame _ _).1]
    exact C5Frames.getD_set_self hi
  · have h1 := (noticeOwed_place hn).2
    rw [he] at h1
    exact release_succ_ne t.«at» h1.symm

/-- **M7, the acceptance**: the owner's sign-off is the engine's move of the task one place on from the acceptance,
which attests nothing (`record.AttestingStep` excludes it, `record/attestations.go:17-20`; `EngineMoveAhead`), to the
next step of its line, running and waiting for nothing, its handoff there cleared and its start left to the fact
(`EngineWrite.engineMove`, `moveWrite`), but where that step is a merge whose own pull request merged into another
issue's branch (then its case is M7's `mergedIntoIssueBase`); the acceptance notice of its place is owed no more (every
notice owed of the moved task names the next place) (`SignOffMoves`).

The move keeps the task's passed head, which the contract asks to be recorded once the place after the acceptance
stands past the places that record it (`engineMove`'s recorded-head premise). The heads' invariant
(`Heads.HeadsKept`, of lines of the loader's shape `Heads.Shape`) gives it wherever the task already stood past those
places. Where it did not, the acceptance is the task's last recording place, and the task implements nothing (an
acceptance implements nothing, `Rows.ImplementsAtSteps`): there the owner's sign-off writes as the passed head what the
task joined, its joined head (LEGION 2026-12-19 06:55:33Z: `passHead_signOff`, `sign_off_moves` in `SignOffRules.lean`;
`engineMove`'s second head disjunct, which writes the joined head at such a sign-off). The joined head of a task that
implements nothing is known at its sign-off: the field `JoinedHeadKept` (`ProgressJoinedHead.lean`) reads it, since the
acceptance is then the task's last step place (`LastAccept`), and the task, idle there, waits for no join and no
attestation (`JoinedHead.jg_of_kept`; it replaced the premise `hJ`, the loader contract `SignOffRules.SignOffMoves`
read). This replaces the named gap `head ≠ ""` (ClassifyB 21ff3a8e): today's two refusals of such a sign-off are the
planted faults `sign-off-no-commit` ('no commit', the line `planner acceptance:owner` with no pull request) and
`sign-off-no-step-before` (the line `acceptance:owner` alone), `Faults/SignOffRefused.lean`, each refuting
`SignOffRules.sign_off_moves`. -/
theorem acceptance_releases (s : State) (i : Nat) (hi : i < s.tasks.length)
    (hidle : Idle (s.tasks.getD i default)) (hacc : phaseAt (s.tasks.getD i default) = Accepting)
    (hna : (stepAt (s.tasks.getD i default) (s.tasks.getD i default).«at»).1.attests = false)
    (hp : (stepAt (s.tasks.getD i default) ((s.tasks.getD i default).«at» + 1)).2 = true)
    (hH : Heads.HeadsKept s) (hS : ∀ u ∈ s.tasks, Heads.Shape u) (hK : JoinedHead.JoinedHeadKept s) :
    ∃ ph, (ph = (s.tasks.getD i default).passedHead ∨
        implements (s.tasks.getD i default) = false ∧ ph = (s.tasks.getD i default).joinedHead) ∧
      SignOffMoves s i ph := by
  have htm : s.tasks.getD i default ∈ s.tasks := getD_mem_of_lt hi
  have hSt := hS _ htm
  rcases Classical.em (s.attests = true ∧
      HeadRecordedAt (signedOff (s.tasks.getD i default) (s.tasks.getD i default).passedHead) ∧
      (s.tasks.getD i default).passedHead = "") with hcase | hcase
  · obtain ⟨ha, hr, he⟩ := hcase
    have hacc' : (stepAt (s.tasks.getD i default) (s.tasks.getD i default).«at»).1.phase = Accepting := hacc
    have hok : (stepAt (s.tasks.getD i default) (s.tasks.getD i default).«at»).2 = true := by
      revert hacc'
      unfold stepAt
      split
      · intro h; exact absurd h (by decide)
      · intro _; rfl
    have hnp : ¬ Heads.PastRecord (s.tasks.getD i default) (s.tasks.getD i default).«at» := fun hpr => by
      by_cases hin : Heads.ImplementsNothing (s.tasks.getD i default)
      · exact Heads.not_pastRecord_stepPlace hSt hin hok (by unfold Heads.stepPlaced; rw [hacc']; decide) hpr
      · exact (hH.2.1 _ htm) ha hSt (Or.inr hpr) (Heads.notCarried_running hidle.1) hin he
    have hS0 : Heads.Shape (signedOff (s.tasks.getD i default) (s.tasks.getD i default).passedHead) :=
      (Heads.shape_congr (u := signedOff (s.tasks.getD i default) (s.tasks.getD i default).passedHead)
        (v := s.tasks.getD i default) rfl).2 hSt
    have hpast : Heads.PastRecord (s.tasks.getD i default) ((s.tasks.getD i default).«at» + 1) := by
      rcases prem_of_headRecordedAt hS0 hr with hsp | hpr
      · exfalso
        have hsp' : stepsPassed (s.tasks.getD i default) = true := hsp
        unfold stepsPassed at hsp'
        rw [hidle.1] at hsp'
        exact absurd hsp' (by decide)
      · exact (Heads.pastRecord_congr (u := signedOff (s.tasks.getD i default) (s.tasks.getD i default).passedHead)
          (v := s.tasks.getD i default) rfl _).1 hpr
    obtain ⟨j, hj, hrj, hat, hmax⟩ := Heads.last_record hSt hnp (Or.inl hpast)
    have hphj : ((s.tasks.getD i default).line.getD j default).phase = Accepting := by
      have h1 : phaseAt (s.tasks.getD i default) =
          (stepAt (s.tasks.getD i default) (s.tasks.getD i default).«at»).1.phase := rfl
      rw [h1, hat, Rows.stepAt_place _ hj hSt.1] at hacc
      exact hacc
    cases himp : implements (s.tasks.getD i default)
    · have hsj : Heads.stepPlaced ((s.tasks.getD i default).line.getD j default) = true := hrj.2 himp
      have hL : JoinedHead.LastAccept (s.tasks.getD i default) :=
        JoinedHead.lastAccept_of_nat hSt.1 ⟨j, hj, hsj⟩ fun k hk hsk hnext => by
          have hkj : k ≤ j := hmax k hk ⟨fun h => by rw [himp] at h; exact absurd h (by decide), fun _ => hsk⟩
          rcases Nat.lt_or_eq_of_le hkj with hlt | heq
          · exfalso
            have h2 : Heads.stepPlaced ((s.tasks.getD i default).line.getD (k + 1) default) = true := by
              rcases Nat.lt_or_eq_of_le (show k + 1 ≤ j by omega) with h3 | h3
              · exact hSt.2.2.2.1 j hj hsj (k + 1) h3
              · rw [h3]; exact hsj
            rw [hnext (by omega)] at h2
            exact absurd h2 (by decide)
          · rw [heq]; exact hphj
      have h0 : (s.tasks.getD i default).«at» ≠ 0 :=
        Heads.ne_zero_of_stepOk (by rw [hat, Rows.stepAt_place _ hj hSt.1])
      have hJ : (s.tasks.getD i default).joinedHead ≠ "" := by
        rcases JoinedHead.jg_of_kept hK htm ha himp hL h0 (by rw [hidle.1]; decide) (by rw [hidle.1]; decide)
          with h | hw | hw
        · exact h
        · rw [hidle.2] at hw; exact absurd hw (by decide)
        · rw [hidle.2] at hw; exact absurd hw (by decide)
      exact ⟨(s.tasks.getD i default).joinedHead, Or.inr ⟨rfl, rfl⟩,
        acceptance_move s i _ hi hidle hacc hna hp (Or.inr ⟨hJ, Or.inr himp, fun _ _ => rfl⟩)
          fun _ _ => hJ⟩
    · exfalso
      have hij : ((s.tasks.getD i default).line.getD j default).implements = true := hrj.1 himp
      have hmem : (s.tasks.getD i default).line.getD j default ∈ (s.tasks.getD i default).line := by
        generalize (s.tasks.getD i default).line = L at hj ⊢
        rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some]
        exact List.getElem_mem hj
      exact (hSt.2.1 _ hmem hij).1 hphj
  · refine ⟨(s.tasks.getD i default).passedHead, Or.inl rfl,
      acceptance_move s i _ hi hidle hacc hna hp (Or.inl rfl) fun ha hr hph0 => hcase ⟨ha, hr, hph0⟩⟩

/-- The own pull-request event, as `NewPullRequest` carries it. -/
def ownEvent (t : Task) (pr : PullRequest) : PullRequestEvent :=
  { (default : PullRequestEvent) with own := true, task := t.id, pullRequest := pr }

theorem endingOf_task (s : State) (t : Task) (stands : Phase) (row : Row) (entry : Run) :
    (endingOf s t stands row entry).2.task = t.id := by
  unfold endingOf
  dsimp only [Id.run]
  split <;> rfl

/-- **M7, the pull request at another head**: the owner moves the issue's own pull request to the head the
implementer reported (`EngineWrite.gitHub`), and the core's own pull-request event, which carries the pull request the
write left (`EventOK`), moves the implementing task on: the core's answer is `moveOn` of the task, whose step's run ends
(an `end_step` of the task) unless the merge's gate holds it waiting for its attestation (`SettleFrame.moveOn_frame`). -/
theorem pullRequestElsewhere_releases (s : State) (i : Nat) («at» : Core.Time) (pr : PullRequest) (hI : Inv s)
    (hi : i < s.tasks.length) (hidle : Idle (s.tasks.getD i default))
    (himp : phaseAt (s.tasks.getD i default) = Implementing)
    (hstep : (stepAt (s.tasks.getD i default) (s.tasks.getD i default).«at»).2 = true)
    (hhead : (rowAt s.rows (s.tasks.getD i default).id (rolePlace (s.tasks.getD i default) Implementer)
      Implementer).commit = pr.head)
    (hcommit : pr.head ≠ "") (hopen : pr.state = PullRequestOpen) (hmib : pr.mergedIntoIssueBase = false)
    (hnm : s.pullRequest.state ≠ PullRequestMerged) :
    let t := s.tasks.getD i default
    EngineWrite s { s with pullRequest := pr } (mergeTakes s pr) [] ∧
      EventOK { s with pullRequest := pr } (NewPullRequest «at» (ownEvent t pr)) ∧
      ∃ c n w, w.task = t.id ∧
        step { s with pullRequest := pr } (NewPullRequest «at» (ownEvent t pr)) =
          ((moveOn { s := { s with pullRequest := pr, movedAt := «at» }, effects := [], «at» } i c n w).s,
           (moveOn { s := { s with pullRequest := pr, movedAt := «at» }, effects := [], «at» } i c n w).effects) ∧
        ((((moveOn { s := { s with pullRequest := pr, movedAt := «at» }, effects := [], «at» } i c n w).s.tasks.getD i
            default).wait = WaitAttestation) ∨
          ∃ f ∈ (moveOn { s := { s with pullRequest := pr, movedAt := «at» }, effects := [], «at» } i c n w).effects,
            f.kind = EffectEndStep ∧ f.step.task = t.id) := by
  intro t
  have hidleT : Idle t := hidle
  have himpT : phaseAt t = Implementing := himp
  have hstepT : (stepAt t t.«at»).2 = true := hstep
  have hheadT : (rowAt s.rows t.id (rolePlace t Implementer) Implementer).commit = pr.head := hhead
  obtain ⟨⟨⟨hN, -, -⟩, -⟩, ⟨hl, -⟩, -, -⟩ := hI
  have hmem : t ∈ s.tasks := getD_mem_of_lt hi
  have hti : taskIndex s.tasks t.id = (i, true) := by
    obtain ⟨hf, hlt, hid⟩ := Workflow.taskIndex_found (List.mem_map_of_mem (f := (·.id)) hmem)
    have := Release.index_eq_of_id hN hlt hi hid
    exact Prod.ext this hf
  refine ⟨EngineWrite.gitHub _ _ (keepsBranchMerge_of_not_merged _ _ hnm)
    (gitHubWrite_pr s pr fun h => absurd h.1 hnm) (gitHubKeepsOwn_of_recorded (Or.inl hopen)), ?_, ?_⟩
  · unfold EventOK
    simp [NewPullRequest, ownEvent, EventAwaitAgent, EventDelivered, EventReport, EventPullRequest, hopen, hcommit]
  · have hstand : standing t = Implementing := by
      unfold standing
      simp only [hidleT.1, beq_self_eq_true, Bool.true_or, ↓reduceIte]
      rw [show stepAt t t.«at» = ((stepAt t t.«at»).1, true) from Prod.ext rfl hstepT]
      exact himpT
    have hsp : stepsPassed t = false := by
      simp [stepsPassed, hidleT.1, TaskRunning, TaskPassed, TaskVerifying, TaskDone]
    have hlets : appliesImplementation pr = true := by
      simp [appliesImplementation, letsImplementationMove, hopen, hmib]
    have hstand' : standing (s.tasks.getD i default) = Implementing := hstand
    have hsp' : stepsPassed (s.tasks.getD i default) = false := hsp
    have hc : (pr.head == "") = false := by simpa using hcommit
    refine ⟨?c, ?n, ?w, ?wtask, ?eq, ?frame⟩
    case eq =>
      show pullRequestEvent { s with pullRequest := pr } «at» (ownEvent t pr) = _
      unfold pullRequestEvent
      simp only [ownEvent, Bool.not_true, Bool.false_eq_true, ↓reduceIte, hti, hstand', bne_self_eq_false, hsp',
        Bool.and_false, Bool.false_or, hhead, hc, Bool.false_and, beq_self_eq_true, hl, Bool.not_false, hlets,
        Bool.and_self, Id.run_pure, Id.run_bind]
      rfl
    case wtask => exact endingOf_task _ _ _ _ _
    case frame =>
      have hlt : i < ({ s := { s with pullRequest := pr, movedAt := «at» }, effects := [], «at» } : Stepping).s.tasks.length := hi
      rcases (SettleFrame.moveOn_frame _ i _ _ _ hlt hN).2 with ⟨hw, -⟩ | ⟨l, hl', f, hf, hk, ht'⟩
      · exact Or.inl hw
      · refine Or.inr ⟨f, by rw [hl']; exact List.mem_append_right _ hf, hk, ?_⟩
        rw [ht']
        exact endingOf_task _ _ _ _ _

/-- **M7, the review round**: the reviewer's next report of the open run, where rule 17 takes it, is decided as M3
decides it (`report_releases`): its round is judged again on the row it completes. -/
theorem reviewRound_releases (s : State) (t : Task) («at» : Core.Time) (r : Report) (_hrev : phaseAt t = Reviewing)
    (hT : Taken s r) :
    step s (NewReport «at» r) = report.settleStep (afterTaken s «at» r) ∧
      Finishes s «at» r (step s (NewReport «at» r)) ∧
      ValidReportAdvancesRuleSettleOn (step s (NewReport «at» r)) s «at» r := by
  rw [step_report]
  exact ⟨report_afterTaken hT, report_taken hT, by
    have := valid_report_advances_rule_settle.at s «at» r
    rwa [ValidReportAdvancesRuleSettleAt, ValidReportAdvancesRuleWithAt, step_report] at this⟩

/-- **M8** and **M7**'s close held: the engine's own move takes the task out of its case, to finished (the take of the
merge; a finished task never moves again, the close on the checks being the leave), giving the start left owed at its
place (`EngineWrite.engineMove`'s done branch, with the running steps kept and no merger's completion owed), of a task
that has started; the task moved is not finished (`hfin`, the guard). A finished task has recorded its head, so the
contract asks it not empty: the heads' invariant gives it of the task before the move (`hG`, `Heads.Good`) where that
task stood past its recording places (`hP`) and implements, or the task carries a head already (`hhd`): a task that
implements nothing may have passed at `""` (the owner withdrew rule 16b, LEGION 2026-12-20 18:28Z), and at its merge
that is `NothingToMerge`'s state, which the finish of a task with no work closes (LEGION 18:32Z, t-g1-mnp); a head the
move writes is not empty by its own premise. The moved task keeps its joined head or writes one (`hjh`), waits for no
join (`hwj`, `engineMove`'s join-wait guard), and is no task that implements nothing waiting for its attestation with no
joined head (`hwa`, `engineMove`'s engine-path contract). -/
theorem engineMove_releases (s : State) (i : Nat) (t : Task) (hi : i < s.tasks.length)
    (ht : t = { taskAt s i with «at» := t.«at», state := t.state, wait := t.wait, pass := t.pass,
                                passedHead := t.passedHead, joinedHead := t.joinedHead, joinUnqueued := false })
    (hpass : t.pass = (s.tasks.getD i default).pass ∨ t.pass = (s.tasks.getD i default).pass + 1)
    (hhead : t.passedHead = (s.tasks.getD i default).passedHead ∨ t.passedHead ≠ "" ∧
      ((s.tasks.getD i default).«at» = lastImplementation (s.tasks.getD i default) ∨
        implements (s.tasks.getD i default) = false) ∧
      (phaseAt (s.tasks.getD i default) = Accepting → implements (s.tasks.getD i default) = false →
        t.passedHead = (s.tasks.getD i default).joinedHead))
    (hA : EngineMoveAhead (s.tasks.getD i default) t)
    (hG : Heads.Good s.attests (s.tasks.getD i default)) (hS : Heads.Shape (s.tasks.getD i default))
    (hhd : implements (s.tasks.getD i default) = true ∨ (s.tasks.getD i default).passedHead ≠ "")
    (hP : Heads.Prem (s.tasks.getD i default)) (hsU : ¬ Unstarted (s.tasks.getD i default))
    (hfin : ¬ ((s.tasks.getD i default).state = TaskPassed ∨ isDone (s.tasks.getD i default) = true))
    (hd : isDone t = true) (hw : t.wait = "")
    (hjh : implements (s.tasks.getD i default) = false →
      t.joinedHead = (s.tasks.getD i default).joinedHead ∨ t.joinedHead ≠ "")
    (hwj : (s.tasks.getD i default).wait ≠ WaitJoin)
    (hwa : (s.tasks.getD i default).wait = WaitAttestation → implements (s.tasks.getD i default) = false →
      (s.tasks.getD i default).joinedHead ≠ "") :
    EngineWrite s { moveWrite s i t false with runningAgents := s.runningAgents } []
      [((s.tasks.getD i default).id, (s.tasks.getD i default).«at»)] := by
  have hr : ¬ t.state = TaskRunning := by
    intro h
    have : isDone t = false := by unfold isDone; rw [h]; decide
    rw [this] at hd
    exact absurd hd (by decide)
  have hrec : s.attests = true → HeadRecordedAt t → t.passedHead ≠ "" := fun ha _ => by
    rcases hhead with h | h
    · rw [h]
      rcases hhd with himp | hne
      · exact hG ha hS hP (fun hc => hfin (Or.inr hc.1)) (by unfold Heads.ImplementsNothing; rw [himp]; decide)
      · exact hne
    · exact h.1
  have h := EngineWrite.engineMove s i t false s.runningAgents hi ht hpass hhead hA hrec
    (fun hp => absurd hd (by unfold isDone; rw [hp]; decide)) (fun _ => hsU) (fun hU => absurd hU hsU) hfin
    (Or.inl ⟨hd, hw⟩)
    (fun h => absurd h (by decide)) (Or.inl rfl) hjh hwj hwa (fun _ hr' => absurd hr' hr)
  rw [ite_eq_right (fun hc => hr hc.1), ite_eq_left hd] at h
  exact h

/-- **M7, the close held**: once nothing holds the close, the engine takes the merge (`workflow/pullrequest.go:1520-1531`
`setHolds`, `tellHolds`): its move of the task at its merge to verifying, finished, giving the start its merge left, its
passed head kept, which the heads' invariant gives not empty where the task implements (`Heads.HeadsKept`: a task at
its merge stands past every place that records its head, `Heads.pastRecord_merging`, of lines of the loader's shape
`Heads.Shape`), or which it carries already (`hhd`): a task that implements nothing passed at `""` stands at its merge in
`NothingToMerge`'s state, which the finish of a task with no work closes (LEGION 2026-12-20 18:32Z, t-g1-mnp). The copy's
`EngineWrite.engineMove` does not read the holds, so this move is allowed at any state; no write of the copy clears
`closeHeld`. -/
theorem closeHeld_releases (s : State) (i : Nat) (hi : i < s.tasks.length) (hw : (s.tasks.getD i default).wait = "")
    (hrun : (s.tasks.getD i default).state = TaskRunning)
    (hph : phaseAt (s.tasks.getD i default) = Merging) (hH : Heads.HeadsKept s)
    (hS : ∀ u ∈ s.tasks, Heads.Shape u)
    (hhd : implements (s.tasks.getD i default) = true ∨ (s.tasks.getD i default).passedHead ≠ "") :
    let t := s.tasks.getD i default
    let t' := { t with state := TaskVerifying, joinUnqueued := false }
    EngineWrite s { moveWrite s i t' false with runningAgents := s.runningAgents } [] [(t.id, t.«at»)] ∧
      Finished t' = true ∧
      ({ moveWrite s i t' false with runningAgents := s.runningAgents } : State).tasks.getD i default = t' := by
  intro t t'
  have hSt := hS _ (getD_mem_of_lt hi)
  refine ⟨engineMove_releases s i t' hi rfl (Or.inl rfl) (Or.inl rfl) (Or.inl (Int64.le_refl _))
      (hH.2.1 _ (getD_mem_of_lt hi)) hSt hhd (Or.inr (Heads.pastRecord_merging hSt hph))
      (not_unstarted_of_phase hph (by decide)) (fun h => absurd h (not_passed_of_running hrun))
      (by simp [t', isDone]) hw (fun _ => Or.inl rfl) (by rw [hw]; decide)
      (fun h => absurd (hw.symm.trans h) (by decide)),
    finished_verifying rfl, ?_⟩
  show (moveWrite s i t' false).tasks.getD i default = t'
  rw [moveWrite_verifying (t := t') rfl]
  exact C5Frames.getD_set_self hi

/-- `GitHubWrite` alone admits any pull request after a merge into another issue's branch: it keeps only a merge to main
(a later pull request of the branch, `record/store_pull_request_readers.go:106-184`). `EngineWrite.gitHub` reads
`KeepsBranchMerge` besides, which refuses that write while a task stands idle at its merge
(`mergedIntoIssueBase_refused`). -/
theorem mergedIntoIssueBase_reopens (s : State) (pr : PullRequest)
    (hmib : s.pullRequest.mergedIntoIssueBase = true) : GitHubWrite s { s with pullRequest := pr } :=
  gitHubWrite_pr s pr fun h => absurd (hmib.symm.trans h.2) (by decide)

/-- While a task stands idle at its merge and the issue's own pull request merged into another issue's branch, the
GitHub write of an open pull request is refused (`KeepsBranchMerge`, `EngineWrite.gitHub`'s premise): the change of
that task's own pull request is the core's `PullRequest` event's (rule 2, `MergePullRules`), not a GitHub write's. -/
theorem mergedIntoIssueBase_refused (s : State) (pr : PullRequest) (t : Task) (ht : t ∈ s.tasks) (hidle : Idle t)
    (hph : phaseAt t = Merging) (hm : s.pullRequest.state = PullRequestMerged)
    (hmib : s.pullRequest.mergedIntoIssueBase = true) (hopen : pr.state = PullRequestOpen) :
    ¬ KeepsBranchMerge s { s with pullRequest := pr } := fun hk =>
  absurd (hopen.symm.trans (hk ⟨t, ht, hidle, hph⟩ hm hmib).1) (by decide)

/-- **M7, the merge into another issue's branch**: no GitHub write turns that merge back while the task stands idle at
its merge (`KeepsBranchMerge`, the premise of every `EngineWrite.gitHub`), and no core event moves an idle task at its
merge but rule 2's answer to a new own pull request (`MergePullRules.starts_merger`, `told_not_started`); the engine
tells the architect, whose notice says "this merge closes nothing and moves no phase" and "a person closes the root
issue" (`otherIssueBaseReason`, `endRootWords`, `workflow/pullrequest.go:1054-1064`, `engine_acceptance.go:31-36` at
daemon-cutover 8ddf85a2), or, for a child, its own status write in Dispatch. That close takes the issue out of the
workflow (`EngineWrite.wanted`), where `Progressing` asks nothing of it. -/
theorem mergedIntoIssueBase_releases (s : State) (i : Nat) (reaches : Notice → Prop) (hi : i < s.tasks.length)
    (hidle : Idle (s.tasks.getD i default)) (hph : phaseAt (s.tasks.getD i default) = Merging)
    (hm : s.pullRequest.state = PullRequestMerged) (hmib : s.pullRequest.mergedIntoIssueBase = true) :
    (∀ s', KeepsBranchMerge s s' →
      s'.pullRequest.state = PullRequestMerged ∧ s'.pullRequest.mergedIntoIssueBase = true) ∧
      EngineWrite s { s with outOfWorkflow := true } [] [] ∧
      Progressing reaches { s with outOfWorkflow := true } :=
  ⟨fun _ hk => hk ⟨_, getD_mem_of_lt hi, hidle, hph⟩ hm hmib, EngineWrite.wanted s, fun h => absurd h (by simp)⟩

/-- **M7, the issue's pull request closed unmerged** (LEGION 2026-12-18 08:34Z, decision 7): the architect the engine
tells decides whether to reopen, reassign or cancel (`workflow/pullrequest.go:1616-1618` at daemon-cutover 3e5132c7).
A reopen is the engine's GitHub write of the pull request open again (`EngineWrite.gitHub`: `GitHubWrite` keeps only a
merge to main), which leaves no take owed and the task at its merge with its pull request open: its case
is M8 (`mergeQueued_releases`), and no notice of the closed pull request is owed. A cancel closes the issue, which takes
it out of the workflow (`EngineWrite.wanted`), where `Progressing` asks nothing of it. -/
theorem pullRequestClosed_releases (s : State) (i : Nat) (pr : PullRequest) (reaches : Notice → Prop)
    (hidle : Idle (s.tasks.getD i default)) (hph : phaseAt (s.tasks.getD i default) = Merging)
    (hcl : s.pullRequest.state = PullRequestClosed) (hopen : pr.state = PullRequestOpen) :
    let t := s.tasks.getD i default
    EngineWrite s { s with pullRequest := pr } (mergeTakes s pr) [] ∧ mergeTakes s pr = [] ∧
      MergeQueued { s with pullRequest := pr } t ∧
      (∀ n, NoticeOwed { s with pullRequest := pr } t n → n.kind ≠ NoticePullRequestClosed) ∧
      EngineWrite s { s with outOfWorkflow := true } [] [] ∧
      Progressing reaches { s with outOfWorkflow := true } := by
  intro t
  have hnm : s.pullRequest.state ≠ PullRequestMerged := by rw [hcl]; decide
  refine ⟨EngineWrite.gitHub _ _ (keepsBranchMerge_of_not_merged _ _ hnm)
      (gitHubWrite_pr s pr fun h => absurd h.1 hnm) (gitHubKeepsOwn_of_recorded (Or.inl hopen)), ?_,
    ⟨hidle, hph, hopen⟩,
    fun n hn => ?_, EngineWrite.wanted s, fun h => absurd h (by simp)⟩
  · unfold mergeTakes
    have hpm : pr.state ≠ PullRequestMerged := by rw [hopen]; decide
    simp [hpm]
  · cases hn with
    | pullRequestClosed _ _ hc => exact absurd (hopen.symm.trans hc) (by decide)
    | _ => dsimp only; decide

/-! ## M8 -/

/-- **M8**: GitHub's merge of the queued pull request to main is the engine's GitHub write (`EngineWrite.gitHub`),
which leaves the take of the task's merge owed (`mergeTakes` lists it); the engine's take (`EngineWrite.engineMove` to
verifying, where it stands, its passed head kept, which the heads' invariant gives not empty where the task implements:
a task at its merge stands past its recording places, `Heads.pastRecord_merging`; or which it carries already, `hhd`: a
task that implements nothing passed at `""` stands at its merge in `NothingToMerge`'s state, which the finish of a task
with no work closes, LEGION 2026-12-20 18:32Z, t-g1-mnp) gives it: the task is finished. -/
theorem mergeQueued_releases (s : State) (i : Nat) (pr : PullRequest) (hi : i < s.tasks.length)
    (hq : MergeQueued s (s.tasks.getD i default)) (hpr : pr.state = PullRequestMerged)
    (hmib : pr.mergedIntoIssueBase = false) (hH : Heads.HeadsKept s) (hS : ∀ u ∈ s.tasks, Heads.Shape u)
    (hhd : implements (s.tasks.getD i default) = true ∨ (s.tasks.getD i default).passedHead ≠ "") :
    let t := s.tasks.getD i default
    let s1 : State := { s with pullRequest := pr }
    let t' := { t with state := TaskVerifying, joinUnqueued := false }
    EngineWrite s s1 (mergeTakes s pr) [] ∧ (t.id, t.«at») ∈ mergeTakes s pr ∧
      EngineWrite s1 { moveWrite s1 i t' false with runningAgents := s1.runningAgents } [] [(t.id, t.«at»)] ∧
      Finished t' = true := by
  intro t s1 t'
  have hq' : MergeQueued s t := hq
  obtain ⟨hidle, hph, hopen⟩ := hq'
  have hnm : s.pullRequest.state ≠ PullRequestMerged := by rw [hopen]; decide
  refine ⟨EngineWrite.gitHub _ _ (keepsBranchMerge_of_not_merged _ _ hnm)
      (gitHubWrite_pr s pr fun h => absurd h.1 hnm) (gitHubKeepsOwn_of_recorded (Or.inr (Or.inl hpr))), ?_,
    engineMove_releases s1 i t' hi rfl (Or.inl rfl) (Or.inl rfl) (Or.inl (Int64.le_refl _))
      (hH.2.1 _ (getD_mem_of_lt hi)) (hS _ (getD_mem_of_lt hi)) hhd
      (Or.inr (Heads.pastRecord_merging (hS _ (getD_mem_of_lt hi)) hph))
      (not_unstarted_of_phase hph (by decide)) (fun h => absurd h (not_passed_of_running hidle.1))
      (by simp [t', isDone]) hidle.2 (fun _ => Or.inl rfl) (by show (s.tasks.getD i default).wait ≠ WaitJoin; rw [hidle.2]; decide)
      (fun h => absurd (hidle.2.symm.trans h) (by decide)),
    finished_verifying rfl⟩
  unfold mergeTakes
  simp only [ne_eq, hnm, not_false_eq_true, hpr, hmib, and_self, ↓reduceIte]
  refine List.mem_map.mpr ⟨t, List.mem_filter.mpr ⟨getD_mem_of_lt hi, ?_⟩, rfl⟩
  simp [hidle.1, hidle.2, hph]

/-! ## M9 -/

/-- **M9, the start that waits for nothing**: the engine's start of a ready task (`ReadyAt`) with no needs is the
close's `CloseAct.readyMove` (`readyWrite`), an `EngineWrite.engineMove` to its first step (place 1, one place on from
place 0, where no step attests: `readyWrite_engineMove`), running and waiting for nothing, its handoff cleared, its start
left to the fact but where its first step is a merge whose own pull request merged into another issue's branch; the
start of its run (`EngineWrite.startRun`, `CloseAct.startRun`) gives it: the task is started, idle, its run open (M3).
Restated 2026-12-19 with ProgressProof's narrowing of `readyMove` (`hN0`, no needs: Go joins a task with needs,
`workflow/line.go:532-546`, `joinsNeeds` `:617-619`); a ready task with needs is `startReady_join_releases`', so the two
still cover M9.

**M9's kept case** (`hV`; Main's classification of 2026-12-19, `ClassifyKeptChild`): the engine starts no task while
the issue stands in verifying. A task that waits at no act there is one a kept request added
(`EngineWrite.versionKept`), and its move is the judge's change at the controller's next tick
(`EngineWrite.keptChange`): the controller's tick reaches `statusRepairTick`, `judgeEachOnChecks`
(`workflow/status_repair.go:234`, the walk `workflow/close_wait.go:1517-1543`), `judgeClose` (`close_wait.go:1538`)
and `startChangeIfDue` (`close_wait.go:1266`, `workflow/next_change.go:737-777`), whose only tree test is
`record.TreeLingers` (`:772`) before `StartNextChange` (`:775`). The tick is the timed engine event, so the wait is at
most one controller interval, and the judge owes no notice. `Witnesses.HeadsRoutes.keptChange_moves` is the release,
kernel-checked: that change carries the plan, marks the ended change's work unmerged, and the added task's join answers
at once. -/
theorem startReady_releases (s : State) (i : Nat) (r : OpenRun) (hR : ReadyAt s i)
    (hN : (s.tasks.map (·.id)).Nodup) (hV : VersionRules.verifying s = false)
    (hM : (stepAt (s.tasks.getD i default) 1).1.phase = Merging → s.pullRequest.state = PullRequestMerged →
      s.pullRequest.mergedIntoIssueBase = true ∨ s.closeHeld = true)
    (hrg : r.generation = s.generation) (hrt : r.task = (s.tasks.getD i default).id) (hrp : r.place = 1)
    (hrr : (stepAt (s.tasks.getD i default) 1).1.role = r.role)
    (hE : 0 < r.entry → r.entry ≤ max (highestEntry s.runs r.role) (roleEntry s.entries r.role) + 1)
    (hA : StartRunApart s r) (hN0 : (s.tasks.getD i default).needs = []) :
    let t := s.tasks.getD i default
    let t1 := { t with «at» := 1, joinUnqueued := false }
    let s1 := readyWrite s i
    CloseAct s (.write s1) ∧
      EngineWrite s s1 (if ¬ (phaseAt t1 = Merging ∧ s.pullRequest.state = PullRequestMerged ∧
        s.pullRequest.mergedIntoIssueBase = true) then [(t.id, 1)] else []) [] ∧
      CloseAct s1 (.write (started s1 r)) ∧ EngineWrite s1 (started s1 r) [] [(t.id, 1)] ∧
      (started s1 r).tasks.getD i default = t1 ∧ Idle t1 ∧ ¬ Unstarted t1 ∧ OpenRunAt (started s1 r) t1 := by
  intro t t1 s1
  have hR' := hR
  obtain ⟨hi, hu, -, -, hstep⟩ := hR'
  have hstep1 : (stepAt t1 t1.«at»).2 = true := by
    show (stepAt t1 1).2 = true
    rw [Rows.stepAt_congr (a := t1) (b := t) rfl]; exact hstep
  have hs1 : s1 = clearHandoff (withTask s i t1) i := moveWrite_running (s := s) (i := i) (t := t1) (m := false) hu.1 hstep1
  obtain ⟨fT, fP, fC, fA, fR, fE, fO, fG, -⟩ := clearHandoff_frame (withTask s i t1) i
  have hT1 : s1.tasks = s.tasks.set i t1 := by rw [hs1]; exact fT
  have hpr1 : s1.pullRequest = s.pullRequest := by rw [hs1]; exact fP
  have hch1 : s1.closeHeld = s.closeHeld := by rw [hs1]; exact fC
  have hra1 : s1.runningAgents = s.runningAgents := by rw [hs1]; exact fA
  have hru1 : s1.runs = s.runs := by rw [hs1]; exact fR
  have hen1 : s1.entries = s.entries := by rw [hs1]; exact fE
  have hg1 : s1.generation = s.generation := by rw [hs1]; exact fG
  have hor1 : s1.openRuns = s.openRuns := by rw [hs1]; exact fO
  have hW1 : EngineWrite s s1 (if ¬ (phaseAt t1 = Merging ∧ s.pullRequest.state = PullRequestMerged ∧
      s.pullRequest.mergedIntoIssueBase = true) then [(t.id, 1)] else []) [] := by
    have h := readyWrite_engineMove s i hi hu hstep1 hN0 hV
    rw [← hra1] at h
    exact h
  have hlt1 : i < s1.tasks.length := by rw [hT1, List.length_set]; exact hi
  have hget : s1.tasks.getD i default = t1 := by rw [hT1]; exact C5Frames.getD_set_self hi
  have hN1 : (s1.tasks.map (·.id)).Nodup := by
    rw [hT1, C5Frames.map_id_set (l := s.tasks) (x := t1) rfl]; exact hN
  obtain ⟨hW2, hC2⟩ := started_write s1 r (hrg.trans hg1.symm)
    ⟨t1, by rw [← hget]; exact getD_mem_of_lt hlt1, hrt.symm, hrp.symm⟩ (fun u hu' hid _ => by
      have he : u = t1 := (task_at_index hN1 hlt1 hu' (by rw [hid, hrt, hget])).trans hget
      subst he
      refine ⟨hu.1, hu.2.1, hstep1, fun hph hm => ?_⟩
      have hph' : (stepAt t1 1).1.phase = Merging := hph
      rw [Rows.stepAt_congr (a := t1) (b := t) rfl] at hph'
      rw [hpr1] at hm
      rw [hpr1, hch1]
      exact hM hph' hm)
    (fun u hu' hid => by
      have he : u = t1 := (task_at_index hN1 hlt1 hu' (by rw [hid, hrt, hget])).trans hget
      subst he
      rw [hrp]
      rw [Rows.stepAt_congr (a := t1) (b := t) rfl]; exact hrr)
    (by rw [hru1, hen1]; exact hE) (fun o ho hgo => hA o (by rw [← hor1]; exact ho) (hgo.trans hg1))
  rw [hrt, hrp] at hW2
  exact ⟨CloseAct.readyMove s i hR hN0, hW1, hC2, hW2, hget, ⟨hu.1, hu.2.1⟩,
    fun h => by have h3 : (1 : Int64) = 0 := h.2.2; exact absurd h3 (by decide),
    ⟨r, List.mem_append_right _ (List.mem_singleton_self _), hrt, hrp, hrg.trans hg1.symm⟩⟩

/-- **M9, the start that waits for its join** (LEGION's core-start rule of 2026-12-18 16:53Z): the engine's start of a
ready task that joins its needs is the close's `CloseAct.readyJoin` (`EngineWrite.readyJoin`, `joinStart`): the task
runs at its first step (place 1), waiting for its join, its handoff cleared; its case is M5 (`NextMove.join`). The
join's answer (naming a head on an attesting plan, `hhead`) and the start of its run (`join_run`) then give the start:
the task is started, idle, its run open (M3). The engine starts no task while the issue stands in verifying (`hV`):
there the change is over, and a task waiting at no act is one a kept request added, whose move is the judge's change at
the controller's next tick (`EngineWrite.keptChange`, M9's kept case above, `startReady_releases`). The named gap "no
run of the task stands at its first step place" is dropped (ProgressProof 2026-12-20, after LEGION's rule 9a of
2026-12-19 18:27:35Z: a current report of a task that waits for its join is refused), so this statement is stronger. -/
theorem startReady_join_releases (s : State) (i : Nat) (head : String) (inputs : List Input) (blocked : Bool)
    (r : OpenRun) (hR : ReadyAt s i) (hN : (s.tasks.map (·.id)).Nodup) (hV : VersionRules.verifying s = false)
    (hM : (stepAt (s.tasks.getD i default) 1).1.phase = Merging → s.pullRequest.state = PullRequestMerged →
      s.pullRequest.mergedIntoIssueBase = true ∨ s.closeHeld = true)
    (hrg : r.generation = s.generation) (hrt : r.task = (s.tasks.getD i default).id) (hrp : r.place = 1)
    (hrr : (stepAt (s.tasks.getD i default) 1).1.role = r.role)
    (hE : 0 < r.entry → r.entry ≤ max (highestEntry s.runs r.role) (roleEntry s.entries r.role) + 1)
    (hA : StartRunApart s r) (hhead : s.attests = true → head ≠ "") :
    let t := s.tasks.getD i default
    let tj := { t with «at» := 1, wait := WaitJoin, joinAttempt := t.joinAttempt + 1, joinUnqueued := false }
    let s1 := joinStart s i
    let t1 := { tj with wait := "", joinedHead := head, joinedInputs := inputs, joinBlocked := blocked }
    let s2 := withTask s1 i t1
    CloseAct s (.write s1) ∧ EngineWrite s s1 [] [] ∧ s1.tasks.getD i default = tj ∧
      (∀ reaches, NextMove reaches s1 tj) ∧
      EngineWrite s1 s2 [(t.id, 1)] [] ∧ EngineWrite s2 (started s2 r) [] [(t.id, 1)] ∧
      CloseAct s2 (.write (started s2 r)) ∧ (started s2 r).tasks.getD i default = t1 ∧ Idle t1 ∧ ¬ Unstarted t1 ∧
      OpenRunAt (started s2 r) t1 := by
  intro t tj s1 t1 s2
  have hR' := hR
  obtain ⟨hi, hu, -, -, hstep⟩ := hR'
  obtain ⟨fT, fP, fC, -, fR, fE, fO, fG, -⟩ := clearHandoff_frame (withTask s i tj) i
  have hT1 : s1.tasks = s.tasks.set i tj := fT
  have hpr1 : s1.pullRequest = s.pullRequest := fP
  have hch1 : s1.closeHeld = s.closeHeld := fC
  have hru1 : s1.runs = s.runs := fR
  have hen1 : s1.entries = s.entries := fE
  have hg1 : s1.generation = s.generation := fG
  have hor1 : s1.openRuns = s.openRuns := fO
  have hat1 : s1.attests = s.attests := by
    show (clearHandoff (withTask s i tj) i).attests = s.attests
    unfold clearHandoff
    dsimp only
    split
    · rfl
    · split <;> rfl
  have hlt1 : i < s1.tasks.length := by rw [hT1, List.length_set]; exact hi
  have hget : s1.tasks.getD i default = tj := by rw [hT1]; exact C5Frames.getD_set_self hi
  have hN1 : (s1.tasks.map (·.id)).Nodup := by
    rw [hT1, C5Frames.map_id_set (l := s.tasks) (x := tj) rfl]; exact hN
  have hstepj : (stepAt tj tj.«at»).2 = true := by
    show (stepAt tj 1).2 = true
    rw [Rows.stepAt_congr (a := tj) (b := t) rfl]; exact hstep
  obtain ⟨hW2, hW3, hC3, hget3, hidle, hopen⟩ := join_run s1 i tj head inputs blocked r hN1 hlt1 hget hu.1 rfl
    hstepj (hrg.trans hg1.symm) hrt hrp
    (fun hph hm => by
      have hph' : (stepAt tj 1).1.phase = Merging := hph
      rw [Rows.stepAt_congr (a := tj) (b := t) rfl] at hph'
      rw [hpr1] at hm
      rw [hpr1, hch1]
      exact hM hph' hm)
    (by show (stepAt tj 1).1.role = r.role; rw [Rows.stepAt_congr (a := tj) (b := t) rfl]; exact hrr)
    (by rw [hru1, hen1]; exact hE) (fun o ho hgo => hA o (by rw [← hor1]; exact ho) (hgo.trans hg1))
    (fun ha => hhead (hat1 ▸ ha))
  exact ⟨CloseAct.readyJoin s i hR, EngineWrite.readyJoin s i hR hV, hget, fun _ => NextMove.join hu.1 rfl,
    hW2, hW3,
    hC3, hget3, hidle, fun h => by have h3 : (1 : Int64) = 0 := h.2.2; exact absurd h3 (by decide), hopen⟩

/-- **M9 for the run's task with no plan** (`noPlanTask`, id `""`, the one task a new generation with no plan rows
loads, `EngineWrite.newRun`): Go's `startReady` starts no task of a run with no plan rows (`workflow/tasks.go:97-99`), so
`ReadyAt` excludes it and the close's `readyMove` and `readyJoin` do not move it. The act that moves it is the plan's
first version (`EngineWrite.replan`: `takeFirstPlan`, `workflow/plan.go:164-190`, after the promotion that opens the
tree, `admit/admit.go:3705-3730`): the plan's tasks, each with an id and waiting at no act, take its place, and it is
no task of the state after; each of them is then M9's or M6's (`needsWait`) as its needs stand. The version meets the
plan contract (`hP`: a task with no implementer needs a task, `noImplementer`, `plan/validate_steps.go:99-108`; `hI`:
each step of an implementing phase implements, `ImplementingImplements`; `hAS`: each attesting step stands at a step
place, `AttestsAtSteps`), and its tasks hold no joined inputs where they hold no joined head (`hJI`: the version
writes no join, `record/plan.go:924-927`). -/
theorem noPlan_releases (s : State) (tasks : List Task) (planRoles : List String) (line : List LineStep)
    (hl : s.lingers = false) (hwf : s.outOfWorkflow = false) (hT : s.tasks = [noPlanTask TaskRunning 0 line])
    (hU : ∀ t' ∈ tasks, Unstarted t') (hN : (tasks.map (·.id)).Nodup) (hid : ∀ t' ∈ tasks, t'.id ≠ "")
    (hP : ∀ t' ∈ tasks, implements t' = false → t'.needs ≠ []) (hI : ∀ t' ∈ tasks, ImplementingImplements t')
    (hAS : ∀ t' ∈ tasks, AttestsAtSteps t')
    (hJI : ∀ t' ∈ tasks, t'.joinedHead = "" → t'.joinedInputs = []) :
    EngineWrite s { s with tasks, rows := [], planRoles } [] [] ∧ noPlanTask TaskRunning 0 line ∉ tasks := by
  have hV : VersionAtWork s tasks := by
    intro _ hv
    unfold VersionRules.verifying at hv
    rw [hT] at hv
    exact absurd hv (by simp [noPlanTask, TaskRunning, TaskVerifying])
  have hRows : RowsOnLines s tasks [] := by
    refine ⟨fun w hw => absurd hw List.not_mem_nil, fun w _ h => ?_⟩
    obtain ⟨t, ht, _, u, hu, huid, _⟩ := h
    rw [hT, List.mem_singleton] at hu
    subst hu
    exact absurd huid.symm (hid t ht)
  refine ⟨EngineWrite.replan s tasks [] planRoles hl hV (fun t ht hnu => ?_) (fun t' ht' _ => hU t' ht') hN hRows hP
    hI hAS (fun t' ht' _ => hJI t' ht')
    (fun w hw => absurd hw List.not_mem_nil) (fun t ht hnu => ?_), fun hm => hid _ hm rfl⟩
  all_goals
    rw [hT, List.mem_singleton] at ht
    subst ht
    exact (hnu ⟨rfl, rfl, rfl⟩).elim

/-! ### The route: the copy's `readyMove` starts a task that implements nothing with no join -/

def rmAccept : LineStep :=
  { (default : LineStep) with phase := Accepting, role := Architect, claim := "L-1/architect", type := "acceptance",
                              owner := true }
def rmMerge : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }
def rmImpl : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }
/-- `a`, the need, done at `ha`. -/
def rmA : Task :=
  { (default : Task) with id := "a", line := [rmImpl], «at» := 1, state := TaskDone, passedHead := "ha",
                          joinedHead := "ha" }
/-- `b` needs `a` and implements nothing; its one step is the owner's acceptance (ClassifyB's `acceptance:owner`
line); not started, it has joined nothing. -/
def rmB : Task := { (default : Task) with id := "b", line := [rmAccept, rmMerge], state := TaskRunning, needs := ["a"] }
def rmState : State :=
  { (default : State) with issue := "L-208", generation := 1, owner := "L-1/architect", attests := true,
                           tasks := [rmA, rmB] }

/-- **Route: the old `CloseAct.readyMove` started a task that implements nothing without its join.** `b` is ready
(`a` done), and the start that waits for nothing (`readyWrite`) puts it idle at its acceptance, its last step, with no
joined head and no passed head, on a plan that attests: the configuration where the owner's sign-off must write the
joined head (`acceptance_releases`' write case: `HeadRecordedAt` of the signed-off task holds and its passed head is
empty) and that head is empty. `readyMove` took `ReadyAt` alone; ProgressProof's narrowing of 2026-12-19 adds
`(taskAt s i).needs = []`, which `b` fails, so the close act no longer admits this write: Go never starts `b` so, the
start of a task with needs writes its join (`workflow/line.go:532-546`, `joinsNeeds` `:617-619`), and every task with
no implementer has a need (`noImplementer`, `plan/validate_steps.go:105-108`). -/
theorem readyMove_unjoined :
    ReadyAt rmState 1 ∧ (taskAt rmState 1).needs ≠ [] ∧
      Idle ((readyWrite rmState 1).tasks.getD 1 default) ∧
      phaseAt ((readyWrite rmState 1).tasks.getD 1 default) = Accepting ∧
      implements ((readyWrite rmState 1).tasks.getD 1 default) = false ∧
      ((readyWrite rmState 1).tasks.getD 1 default).needs ≠ [] ∧
      ((readyWrite rmState 1).tasks.getD 1 default).joinedHead = "" ∧
      ((readyWrite rmState 1).tasks.getD 1 default).passedHead = "" ∧
      HeadRecordedAt (signedOff ((readyWrite rmState 1).tasks.getD 1 default)
        ((readyWrite rmState 1).tasks.getD 1 default).passedHead) := by
  have hR : ReadyAt rmState 1 := by unfold ReadyAt; decide +kernel
  refine ⟨hR, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, Or.inr ⟨⟨0, by decide +kernel, by decide +kernel⟩, fun j hj hr => ?_⟩⟩
  match j, hj, hr with
  | 0, _, _ => decide +kernel
  | 1, _, hr => exact absurd hr.2 (by decide +kernel)
  | n + 2, hj, _ =>
    have hl : (signedOff ((readyWrite rmState 1).tasks.getD 1 default)
        ((readyWrite rmState 1).tasks.getD 1 default).passedHead).line.length = 2 := by decide +kernel
    omega

/--
info: 'Workflow.Progress.owed_releases' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms owed_releases
/--
info: 'Workflow.Progress.report_releases' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms report_releases
/--
info: 'Workflow.Progress.read_releases' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms read_releases
/--
info: 'Workflow.Progress.headOf_putInput' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms headOf_putInput
/--
info: 'Workflow.Progress.read_releases_ownHead' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms read_releases_ownHead
/--
info: 'Workflow.Progress.join_releases' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms join_releases
/--
info: 'Workflow.Progress.waitsOn_releases' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms waitsOn_releases
/--
info: 'Workflow.Progress.needsWait_releases' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms needsWait_releases
/--
info: 'Workflow.Progress.acceptance_releases' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms acceptance_releases
/--
info: 'Workflow.Progress.acceptance_move' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms acceptance_move
/--
info: 'Workflow.Progress.prem_of_headRecordedAt' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms prem_of_headRecordedAt
/--
info: 'Workflow.Progress.pullRequestElsewhere_releases' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms pullRequestElsewhere_releases
/--
info: 'Workflow.Progress.reviewRound_releases' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms reviewRound_releases
/--
info: 'Workflow.Progress.closeHeld_releases' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms closeHeld_releases
/--
info: 'Workflow.Progress.mergedIntoIssueBase_releases' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms mergedIntoIssueBase_releases
/--
info: 'Workflow.Progress.pullRequestClosed_releases' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms pullRequestClosed_releases
/--
info: 'Workflow.Progress.mergeQueued_releases' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms mergeQueued_releases
/--
info: 'Workflow.Progress.startReady_releases' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms startReady_releases
/--
info: 'Workflow.Progress.engineMove_releases' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms engineMove_releases
/--
info: 'Workflow.Progress.startReady_join_releases' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms startReady_join_releases
/--
info: 'Workflow.Progress.join_run' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms join_run
/--
info: 'Workflow.Progress.mergedIntoIssueBase_reopens' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms mergedIntoIssueBase_reopens
/--
info: 'Workflow.Progress.mergedIntoIssueBase_refused' depends on axioms: [propext]
-/
#guard_msgs in #print axioms mergedIntoIssueBase_refused
/--
info: 'Workflow.Progress.owed_entry_room' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms owed_entry_room
/--
info: 'Workflow.Progress.noPlan_releases' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms noPlan_releases
/--
info: 'Workflow.Progress.readyMove_unjoined' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms readyMove_unjoined

end Progress
end Workflow
