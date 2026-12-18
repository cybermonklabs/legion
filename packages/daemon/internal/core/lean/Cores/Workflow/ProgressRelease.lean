import Cores.Workflow.ProgressRelease2
import Cores.Workflow.ReportRuleSettle
import Cores.Workflow.C5Queue

/-!
# The release lemmas: each next move is a move

LEGION's agreement of 2026-12-17 22:45Z asks, for each case of `NextMove`, a lemma that the act which meets it moves
the task, so that a case is a move and not a label. Each lemma below names that act, as the engine or the core makes
it, and what it leaves of the task:

- M1 `owed_releases`: the engine's start of the owed task opens its run (`EngineWrite.startRun`), and its delivery
  (`Delivered`) closes the owe: the task's case is now its open run (M3).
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
  (`EngineWrite.startRun`) opens its run: idle, its run open (M3). Both writes' premises come from the invariant.
- M6 `waitsOn_releases`: once the task waited for is finished, no wait on it stands; `needsWait_releases`: once the
  need is done, an unstarted task's wait on it ends, and once every need is done the task is M9's.
- M7, one per `NoticeOwed` constructor:
  `acceptance_releases` (the sign-off: the engine's move to the next step, running, its start left to the fact; the
  acceptance notice is owed no more), `pullRequestElsewhere_releases` (the owner's write of the pull request at the
  reported head, then the core's own pull-request event, which moves the implementing task on: `moveOn`),
  `reviewRound_releases` (the reviewer's next report, taken, as M3), `closeHeld_releases` (the engine's take of the
  merge, to verifying), `mergedIntoIssueBase_releases` (no GitHub write turns the merge back and no write but the
  engine's move moves the task; the act the engine tells the architect of is a person's close of the issue, which
  takes it out of the workflow, where `Progressing` asks nothing), `pullRequestClosed_releases` (the architect's
  reopen of the pull request, a GitHub write after which the task's case is M8, or the issue's close).
- M8 `mergeQueued_releases`: GitHub's merge of the queued pull request to main (`EngineWrite.gitHub`) leaves the task's
  take owed (`mergeTakes`), and the engine's take (`EngineWrite.engineMove` to verifying) gives it: finished.
- M9 `startReady_releases`: the engine's start of an unstarted task whose needs are done (`CloseAct.readyMove`, an
  `EngineWrite.engineMove` to place 1) and its run's start (`EngineWrite.startRun`): idle, started, its run open (M3).

`engineMove_releases` is the engine's move to finished that M7's `closeHeld`, M8 and an acceptance at the line's end
use.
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

/-- **M1**: the engine's start of an owed task opens its run, and the delivery closes the owe; the task, unchanged,
then has its open run: its case is M3 (its report is owed, or taken). -/
theorem owed_releases (s : State) (o : Owed) (t : Task) («at» : Core.Time) (ht : t ∈ s.tasks) (_ho : o ∈ s.owed)
    (hot : o.task = t.id) (hop : o.place = t.«at»)
    (hS : ∀ u ∈ s.tasks, u.id = o.task → u.«at» = o.place →
      u.state = TaskRunning ∧ u.wait = "" ∧ (stepAt u u.«at»).2 = true ∧
        (phaseAt u = Merging → s.pullRequest.state = PullRequestMerged →
          s.pullRequest.mergedIntoIssueBase = true ∨ s.closeHeld = true)) :
    EngineWrite s { s with openRuns := s.openRuns ++ [startedRun s o] } [] [(o.task, o.place)] ∧
      t ∈ (step { s with openRuns := s.openRuns ++ [startedRun s o] } (NewDelivered «at» o.effect)).1.tasks ∧
      OpenRunAt (step { s with openRuns := s.openRuns ++ [startedRun s o] } (NewDelivered «at» o.effect)).1 t ∧
      o ∉ (step { s with openRuns := s.openRuns ++ [startedRun s o] } (NewDelivered «at» o.effect)).1.owed := by
  rw [step_delivered, closeOwed_eq]
  refine ⟨EngineWrite.startRun s (startedRun s o) rfl hS, ht, ?_, ?_⟩
  · exact ⟨startedRun s o, by simp, hot, hop, rfl⟩
  · simp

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

/-- **M4**: the read's answer that covers the task's own head ends the read's case. The engine takes the answer its
guard admits (`EngineWrite.readAnswer`, `PullHeadRules.ReadAnswerOK`) and writes it over the task's joined inputs
(`PullHeadRules.answered`); where those then hold the task's own head at its joined head, no read of the task it
writes is due. -/
theorem read_releases (s : State) (i : Nat) (inputs : List Input) (hi : i < s.tasks.length)
    (hA : Attesting (s.tasks.getD i default)) (hD : ReadDue s (s.tasks.getD i default))
    (hok : PullHeadRules.ReadAnswerOK s i inputs)
    (hc : headOf (PullHeadRules.answered (s.tasks.getD i default) inputs) ("head:" ++ (s.tasks.getD i default).id) =
      (s.tasks.getD i default).joinedHead) (s' : State) :
    let t := s.tasks.getD i default
    let t' := { t with joinedInputs := PullHeadRules.answered t inputs }
    EngineWrite s (withTask s i t') [] [] ∧ ¬ ReadDue s' t' := by
  intro t t'
  refine ⟨EngineWrite.readAnswer s i inputs hi hA hD hok, fun h => ?_⟩
  have hj : t.joinedHead ≠ "" := hok.1
  have : ownHeadCovered t' = true := by
    have hc' : headOf t'.joinedInputs ("head:" ++ t'.id) = t'.joinedHead := hc
    simp only [ownHeadCovered, hc', beq_self_eq_true, Bool.and_true, bne_iff_ne, ne_eq]
    exact hj
  rw [h.2.1] at this
  exact Bool.false_ne_true this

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
the answer holding its own head at its joined head is a write the engine makes, and ends the read's case. -/
theorem read_releases_ownHead (s : State) (i : Nat) (hi : i < s.tasks.length)
    (hA : Attesting (s.tasks.getD i default)) (hD : ReadDue s (s.tasks.getD i default))
    (hj : (s.tasks.getD i default).joinedHead ≠ "")
    (hready : (joinInputs s.tasks (s.tasks.getD i default)).2 = true)
    (hp : (s.tasks.getD i default).pullState = "" ∨
      (s.tasks.getD i default).pullHead = (s.tasks.getD i default).joinedHead)
    (hs : (s.tasks.getD i default).joinedInputs.Pairwise (fun a b => a.key < b.key)) (s' : State) :
    let t := s.tasks.getD i default
    let t' := { t with joinedInputs := PullHeadRules.answered t (ownHeadAnswer t) }
    PullHeadRules.ReadAnswerOK s i (ownHeadAnswer t) ∧ EngineWrite s (withTask s i t') [] [] ∧ ¬ ReadDue s' t' :=
  ⟨ownHead_admitted s i hj hready hp,
    read_releases s i _ hi hA hD (ownHead_admitted s i hj hready hp) (ownHead_covers _ hs) s'⟩

/-! ## M5 -/

/-- **M5**: the join's answer (`EngineWrite.joinAnswer`) ends the task's wait, and the engine's start of its step
(`EngineWrite.startRun`, of a run `r` of its id and place in the generation) opens its run: the task is idle with its
run open (M3), and the start the answer left owed is given. Both writes are allowed: the start's premise holds of the
answered task (its step stands, `Carried`; it is the one task of its id, `Contract`), but at a merge whose pull request
merged to main with no close held, where the engine takes the merge instead (`engineMove_releases`). -/
theorem join_releases (s : State) (i : Nat) (head : String) (inputs : List Input) (r : OpenRun) (hI : Inv s)
    (hi : i < s.tasks.length) (hrun : (s.tasks.getD i default).state = TaskRunning)
    (hw : (s.tasks.getD i default).wait = WaitJoin) (hrg : r.generation = s.generation)
    (hrt : r.task = (s.tasks.getD i default).id) (hrp : r.place = (s.tasks.getD i default).«at»)
    (hM : phaseAt (s.tasks.getD i default) = Merging → s.pullRequest.state = PullRequestMerged →
      s.pullRequest.mergedIntoIssueBase = true ∨ s.closeHeld = true) :
    let t := s.tasks.getD i default
    let t1 := { t with wait := "", joinedHead := head, joinedInputs := inputs }
    let s1 := withTask s i t1
    EngineWrite s s1 [(t.id, t.«at»)] [] ∧ EngineWrite s1 { s1 with openRuns := s1.openRuns ++ [r] } [] [(t.id, t.«at»)] ∧
      ({ s1 with openRuns := s1.openRuns ++ [r] } : State).tasks.getD i default = t1 ∧ Idle t1 ∧
      OpenRunAt { s1 with openRuns := s1.openRuns ++ [r] } t1 := by
  intro t t1 s1
  obtain ⟨⟨⟨hN, -, -⟩, -⟩, -, hL, -⟩ := hI
  have hmem : t ∈ s.tasks := getD_mem_of_lt hi
  have hstep : (stepAt t t.«at»).2 = true := by
    obtain ⟨-, -, h3, -⟩ := (hL t hmem).2 (by simp)
    rcases h3 hrun with h | ⟨-, h⟩
    · exact h
    · exact absurd (hw.symm.trans h) (by decide)
  have hlt1 : i < s1.tasks.length := by show i < (s.tasks.set i t1).length; rw [List.length_set]; exact hi
  have hget : s1.tasks.getD i default = t1 := C5Frames.getD_set_self hi
  have hN1 : (s1.tasks.map (·.id)).Nodup := by
    show ((s.tasks.set i t1).map (·.id)).Nodup
    rw [C5Frames.map_id_set (l := s.tasks) (x := t1) rfl]; exact hN
  have hW2 : EngineWrite s1 { s1 with openRuns := s1.openRuns ++ [r] } [] [(r.task, r.place)] := by
    refine EngineWrite.startRun s1 r hrg fun u hu hid _ => ?_
    have hu' : u = t1 := (task_at_index hN1 hlt1 hu (by rw [hid, hrt, hget])).trans hget
    subst hu'
    exact ⟨hrun, rfl, hstep, hM⟩
  rw [hrt, hrp] at hW2
  exact ⟨EngineWrite.joinAnswer s i head inputs hw, hW2, hget, ⟨hrun, rfl⟩,
    ⟨r, List.mem_append_right _ (List.mem_singleton_self _), hrt, hrp, hrg⟩⟩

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

/-- **M7, the acceptance**: the owner's sign-off is the engine's move of the task to a later step `p` of its line,
running and waiting for nothing, its start left to the fact (`EngineWrite.engineMove`); the acceptance notice of its
place is owed no more (every notice owed of the moved task names `p`). At the line's end the sign-off finishes it
(`engineMove_releases`). -/
theorem acceptance_releases (s : State) (i : Nat) (p : Int64) (hi : i < s.tasks.length)
    (hidle : Idle (s.tasks.getD i default)) (_hacc : phaseAt (s.tasks.getD i default) = Accepting)
    (hp : (stepAt (s.tasks.getD i default) p).2 = true) (hne : p ≠ (s.tasks.getD i default).«at») :
    let t := s.tasks.getD i default
    let t' := { t with «at» := p }
    EngineWrite s (withTask s i t') [(t.id, p)] [] ∧ (withTask s i t').tasks.getD i default = t' ∧ Idle t' ∧
      ∀ n, NoticeOwed (withTask s i t') t' n →
        n ≠ { (default : Notice) with to := s.owner, kind := NoticePhaseFinished, task := t.id, place := t.«at» } := by
  intro t t'
  have hW := EngineWrite.engineMove s i t' hi rfl rfl (Or.inr ⟨hidle.1, hidle.2, hp⟩)
  simp only [finished_running (show t'.state = TaskRunning from hidle.1), Bool.false_eq_true, ↓reduceIte] at hW
  refine ⟨hW, C5Frames.getD_set_self hi, hidle, fun n hn he => hne ?_⟩
  have := (noticeOwed_place hn).2
  rw [he] at this
  exact this.symm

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
  have hG : GitHubWrite s pr s.rows s.tasks :=
    ⟨fun h => absurd h hnm, rfl, fun _ _ => rfl, rfl, fun _ _ => ⟨rfl, fun h => ⟨h, rfl⟩⟩⟩
  refine ⟨EngineWrite.gitHub s pr s.linked s.rows s.tasks hG, ?_, ?_⟩
  · unfold EventOK
    simp [NewPullRequest, ownEvent, EventAwaitAgent, EventDelivered, EventReport, EventPullRequest]
  · have hstand : standing t = Implementing := by
      unfold standing
      simp only [hidleT.1, beq_self_eq_true, Bool.true_or, ↓reduceIte]
      rw [show stepAt t t.«at» = ((stepAt t t.«at»).1, true) from Prod.ext rfl hstepT]
      exact himpT
    have hsp : stepsPassed t = false := by
      simp [stepsPassed, hidleT.1, TaskRunning, TaskPassed, TaskVerifying, TaskDone]
    have hlets : letsImplementationMove pr = true := by simp [letsImplementationMove, hopen, hmib]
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

/-- **M8** and **M7**'s close held: the engine's own move takes the task out of its case: to finished (the take of the
merge), or to a step where it runs, its start given in the same fact (the sign-off). -/
theorem engineMove_releases (s : State) (i : Nat) (t : Task) (hi : i < s.tasks.length)
    (hid : t.id = (s.tasks.getD i default).id)
    (hl : t.line = (s.tasks.getD i default).line) (hd : isDone t = true) (hw : t.wait = "") :
    EngineWrite s (withTask s i t) [] [((s.tasks.getD i default).id, (s.tasks.getD i default).«at»)] := by
  have hf : Finished t = true := by simp [Finished, inputDone, hd]
  have := EngineWrite.engineMove s i t hi hid hl (Or.inl ⟨hd, hw⟩)
  simpa [hf] using this

/-- **M7, the close held**: once nothing holds the close, the engine takes the merge (`workflow/pullrequest.go:1520-1531`
`setHolds`, `tellHolds`): its move of the task to verifying, finished, giving the start its merge left. The copy's
`EngineWrite.engineMove` does not read the holds, so this move is allowed at any state; no write of the copy clears
`closeHeld`. -/
theorem closeHeld_releases (s : State) (i : Nat) (hi : i < s.tasks.length) (hw : (s.tasks.getD i default).wait = "") :
    let t := s.tasks.getD i default
    EngineWrite s (withTask s i { t with state := TaskVerifying }) [] [(t.id, t.«at»)] ∧
      Finished { t with state := TaskVerifying } = true ∧
      (withTask s i { t with state := TaskVerifying }).tasks.getD i default = { t with state := TaskVerifying } :=
  ⟨engineMove_releases s i _ hi rfl rfl (by simp [isDone]) hw, finished_verifying rfl, C5Frames.getD_set_self hi⟩

/-- **M7, the merge into another issue's branch**: no GitHub write turns that merge back (`GitHubWrite`'s first
clause), and no core event moves an idle task at its merge; the engine tells the architect, whose notice says "this
merge closes nothing and moves no phase" and "a person closes the root issue" (`otherIssueBaseReason`, `endRootWords`,
`workflow/pullrequest.go:1054-1064`, `engine_acceptance.go:31-36` at daemon-cutover 8ddf85a2), or, for a child, its
own status write in Dispatch. That close takes the issue out of the workflow (`EngineWrite.wanted`), where
`Progressing` asks nothing of it. -/
theorem mergedIntoIssueBase_releases (s : State) (reaches : Notice → Prop) :
    (∀ pr rows tasks, GitHubWrite s pr rows tasks → s.pullRequest.state = PullRequestMerged →
      pr.state = PullRequestMerged ∧ pr.mergedIntoIssueBase = s.pullRequest.mergedIntoIssueBase) ∧
      EngineWrite s { s with outOfWorkflow := true } (handOffs s) [] ∧
      Progressing reaches { s with outOfWorkflow := true } :=
  ⟨fun _ _ _ h => h.1, EngineWrite.wanted s true, fun h => absurd h (by simp)⟩

/-- **M7, the issue's pull request closed unmerged** (LEGION 2026-12-18 08:34Z, decision 7): the architect the engine
tells decides whether to reopen, reassign or cancel (`workflow/pullrequest.go:1616-1618` at daemon-cutover 3e5132c7).
A reopen is the engine's GitHub write of the pull request open again (`EngineWrite.gitHub`: `GitHubWrite` keeps only a
merged pull request merged), which leaves no take owed and the task at its merge with its pull request open: its case
is M8 (`mergeQueued_releases`), and no notice of the closed pull request is owed. A cancel closes the issue, which takes
it out of the workflow (`EngineWrite.wanted`), where `Progressing` asks nothing of it. -/
theorem pullRequestClosed_releases (s : State) (i : Nat) (pr : PullRequest) (reaches : Notice → Prop)
    (hidle : Idle (s.tasks.getD i default)) (hph : phaseAt (s.tasks.getD i default) = Merging)
    (hcl : s.pullRequest.state = PullRequestClosed) (hopen : pr.state = PullRequestOpen) :
    let t := s.tasks.getD i default
    EngineWrite s { s with pullRequest := pr } (mergeTakes s pr) [] ∧ mergeTakes s pr = [] ∧
      MergeQueued { s with pullRequest := pr } t ∧
      (∀ n, NoticeOwed { s with pullRequest := pr } t n → n.kind ≠ NoticePullRequestClosed) ∧
      EngineWrite s { s with outOfWorkflow := true } (handOffs s) [] ∧
      Progressing reaches { s with outOfWorkflow := true } := by
  intro t
  have hnm : s.pullRequest.state ≠ PullRequestMerged := by rw [hcl]; decide
  have hG : GitHubWrite s pr s.rows s.tasks :=
    ⟨fun h => absurd h hnm, rfl, fun _ _ => rfl, rfl, fun _ _ => ⟨rfl, fun h => ⟨h, rfl⟩⟩⟩
  refine ⟨EngineWrite.gitHub s pr s.linked s.rows s.tasks hG, ?_, ⟨hidle, hph, hopen⟩, fun n hn => ?_,
    EngineWrite.wanted s true, fun h => absurd h (by simp)⟩
  · unfold mergeTakes
    have hpm : pr.state ≠ PullRequestMerged := by rw [hopen]; decide
    simp [hpm]
  · cases hn with
    | pullRequestClosed _ _ hc => exact absurd (hopen.symm.trans hc) (by decide)
    | _ => dsimp only; decide

/-! ## M8 -/

/-- **M8**: GitHub's merge of the queued pull request to main is the engine's GitHub write (`EngineWrite.gitHub`),
which leaves the take of the task's merge owed (`mergeTakes` lists it); the engine's take (`EngineWrite.engineMove` to
verifying) gives it: the task is finished. -/
theorem mergeQueued_releases (s : State) (i : Nat) (pr : PullRequest) (hi : i < s.tasks.length)
    (hq : MergeQueued s (s.tasks.getD i default)) (hpr : pr.state = PullRequestMerged)
    (hmib : pr.mergedIntoIssueBase = false) :
    let t := s.tasks.getD i default
    let s1 : State := { s with pullRequest := pr }
    EngineWrite s s1 (mergeTakes s pr) [] ∧ (t.id, t.«at») ∈ mergeTakes s pr ∧
      EngineWrite s1 (withTask s1 i { t with state := TaskVerifying }) [] [(t.id, t.«at»)] ∧
      Finished { t with state := TaskVerifying } = true := by
  intro t s1
  have hq' : MergeQueued s t := hq
  obtain ⟨hidle, hph, hopen⟩ := hq'
  have hnm : s.pullRequest.state ≠ PullRequestMerged := by rw [hopen]; decide
  have hG : GitHubWrite s pr s.rows s.tasks :=
    ⟨fun h => absurd h hnm, rfl, fun _ _ => rfl, rfl, fun _ _ => ⟨rfl, fun h => ⟨h, rfl⟩⟩⟩
  refine ⟨EngineWrite.gitHub s pr s.linked s.rows s.tasks hG, ?_,
    engineMove_releases s1 i _ hi rfl rfl (by simp [isDone]) hidle.2, finished_verifying rfl⟩
  unfold mergeTakes
  simp only [ne_eq, hnm, not_false_eq_true, hpr, hmib, and_self, ↓reduceIte]
  refine List.mem_map.mpr ⟨t, List.mem_filter.mpr ⟨getD_mem_of_lt hi, ?_⟩, rfl⟩
  simp [hidle.1, hidle.2, hph]

/-! ## M9 -/

/-- **M9**: the engine's start of an unstarted task whose needs are done is the close's `CloseAct.readyMove`, an
`EngineWrite.engineMove` to its first step (place 1), running and waiting for nothing, its start left to the fact; the
start of its run (`EngineWrite.startRun`) gives it: the task is started, idle, its run open (M3). -/
theorem startReady_releases (s : State) (i : Nat) (r : OpenRun) (hi : i < s.tasks.length)
    (hN : (s.tasks.map (·.id)).Nodup) (hu : Unstarted (s.tasks.getD i default))
    (hneeds : ∀ n ∈ (s.tasks.getD i default).needs, ∃ u ∈ s.tasks, u.id = n ∧ NeedDone s u)
    (hstep : (stepAt (s.tasks.getD i default) 1).2 = true)
    (hM : (stepAt (s.tasks.getD i default) 1).1.phase = Merging → s.pullRequest.state = PullRequestMerged →
      s.pullRequest.mergedIntoIssueBase = true ∨ s.closeHeld = true)
    (hrg : r.generation = s.generation) (hrt : r.task = (s.tasks.getD i default).id) (hrp : r.place = 1) :
    let t := s.tasks.getD i default
    let t1 := { t with «at» := 1 }
    let s1 := withTask s i t1
    CloseAct s (.write s1) ∧ EngineWrite s s1 [(t.id, 1)] [] ∧
      EngineWrite s1 { s1 with openRuns := s1.openRuns ++ [r] } [] [(t.id, 1)] ∧
      ({ s1 with openRuns := s1.openRuns ++ [r] } : State).tasks.getD i default = t1 ∧ Idle t1 ∧ ¬ Unstarted t1 ∧
      OpenRunAt { s1 with openRuns := s1.openRuns ++ [r] } t1 := by
  intro t t1 s1
  have hW1 := EngineWrite.engineMove s i t1 hi rfl rfl (Or.inr ⟨hu.1, hu.2.1, hstep⟩)
  simp only [finished_running (show t1.state = TaskRunning from hu.1), Bool.false_eq_true, ↓reduceIte] at hW1
  have hlt1 : i < s1.tasks.length := by show i < (s.tasks.set i t1).length; rw [List.length_set]; exact hi
  have hget : s1.tasks.getD i default = t1 := C5Frames.getD_set_self hi
  have hN1 : (s1.tasks.map (·.id)).Nodup := by
    show ((s.tasks.set i t1).map (·.id)).Nodup
    rw [C5Frames.map_id_set (l := s.tasks) (x := t1) rfl]; exact hN
  have hW2 : EngineWrite s1 { s1 with openRuns := s1.openRuns ++ [r] } [] [(r.task, r.place)] := by
    refine EngineWrite.startRun s1 r hrg fun u hu' hid _ => ?_
    have he : u = t1 := (task_at_index hN1 hlt1 hu' (by rw [hid, hrt, hget])).trans hget
    subst he
    exact ⟨hu.1, hu.2.1, hstep, hM⟩
  rw [hrt, hrp] at hW2
  exact ⟨CloseAct.readyMove s i hi hu hneeds, hW1, hW2, hget, ⟨hu.1, hu.2.1⟩,
    fun h => by have h3 : (1 : Int64) = 0 := h.2.2; exact absurd h3 (by decide),
    ⟨r, List.mem_append_right _ (List.mem_singleton_self _), hrt, hrp, hrg⟩⟩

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

end Progress
end Workflow
