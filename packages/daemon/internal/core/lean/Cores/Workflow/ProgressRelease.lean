import Cores.Workflow.ProgressRelease2
import Cores.Workflow.ReportRuleSettle
import Cores.Workflow.C5Queue
import Cores.Workflow.OwnHeadRead
import Cores.Workflow.ProgressCloseSettle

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
  (`valid_report_advances_rule_settle`), and the row rule 17 writes for it is completed at the report's time
  (`ratedRow`: #10082 writes the time as it is; main's `max(at, 1)` is the SHARED row "Review handler: ..., completion
  time max(t, 1)"), so not at 0 where that time is not 0.
- M4 `read_releases`: the read's answer the engine's guard takes (`EngineWrite.readAnswer`, `ReadAnswerOK`), written
  over the task's joined inputs with the digest of the inputs it compared (`answeredTask`, main's E1), that covers the
  task's own head makes the read stand for the inputs the task needs now (`readStands`) and ends the read's case;
  `read_releases_ownHead`: the answer holding the task's own head at its joined head (`ownHeadAnswer`) is one the guard
  takes (`ownHead_admitted`) wherever it takes any, and covers the own head (`ownHead_covers`, `headOf_mem`).
- M5 `join_releases`: the join's answer (`EngineWrite.joinAnswer`, `joinedTask`), whatever it joined and whether it
  conflicted, ends the wait, and the engine's start of the step (`EngineWrite.startRun`) opens its run: idle, its run
  open (M3). Both writes' premises come from the invariant.
- M6 `waitsOn_releases`: once the task waited for is finished, no wait on it stands; `needsWait_releases`: once the
  need is done, an unstarted task's wait on it ends, and once every need is done the task is M9's.
- M7, one per `NoticeOwed` constructor but the three gate constructors:
  `acceptance_releases` (the sign-off: the engine's move to the next step, running, its start left to the fact; the
  acceptance notice is owed no more), `pullRequestElsewhere_releases` (the owner's write of the pull request at the
  reported head, then the core's own pull-request event, which moves the implementing task on: `moveOn`),
  `reviewRound_releases` (the reviewer's next report, taken, as M3; `NoticeOwed` has no round case on #10082, whose
  runner drops the round effect: the SHARED row "Review round"), `closeHeld_releases` (the engine's take of the merge,
  to verifying), `mergedIntoIssueBase_releases` (no GitHub write turns the task's own merge back and no write but the
  engine's move moves the task; the act the engine tells the architect of is a person's close of the issue, which
  takes it out of the workflow, where `Progressing` asks nothing), `pullRequestClosed_releases` (the architect's
  reopen of the task's own pull request, a GitHub write after which the task's case is M8, or the issue's close).
  The gate constructors have no release lemma in this file: `gateStalled` (the architect told that a gate join still
  lacks its attestation heads, `gateStalledNotice`, where `SettleAttest.TellsWorkStalled` does not hold),
  `gateUnreadStalled` (the same notice, where no read of the task's head stands and its join is blocked,
  `SettleAttest.TellsUnreadStalled`) and `gateWorkStalled` (the architect told the work a blocked join lacks,
  `gateWorkStalledNotice`, `SettleAttest.TellsWorkStalled`).
- M8 `mergeQueued_releases`: GitHub's merge of the task's own queued pull request to main (`EngineWrite.gitHub`) leaves
  the task's take owed where no link holds the close (`mergeTakes`), else the close held is M7's; the engine's take
  (`EngineWrite.engineMove` to verifying) gives it: finished.
- M9 `startReady_releases`, `startReadyJoin_releases`: the engine's start of an unstarted task whose needs are done.
  Where it needs no task and holds the issue's own branch, it waits for no join (`CloseAct.readyMove`, an
  `EngineWrite.engineMove` to place 1), and its run's start (`EngineWrite.startRun`, after its hand-off) leaves it idle,
  started, its run open (M3); otherwise it waits for its join at place 1 (`CloseAct.readyJoin`, `EngineWrite.readyJoin`:
  M5), whose answer (`EngineWrite.joinAnswer`) ends the wait and leaves its start owed to the fact.
- `heldByVerifying_releases`: the verifying's end, after which the next `Settle`'s first pass (`releaseVerifying`)
  finds no task verifying and gives the task back its wait: running, it waits for its attestation again; passed, for
  nothing (`releasedTask`), and the passes after it rejoin or return it as the verifying held back.
- `pendingHold_releases`: the next `Settle` from the state leaves the task waiting for the verifying
  (`Close.settle_holds_pending`, the hold before any tell), its case then `heldByVerifying` while a task
  verifies (Go: `TestTheHoldWhileATaskVerifiesStandsTheIssueInVerifyingAndCloses`).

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
        (phaseAt u = Merging → u.pullState = PullRequestMerged →
          u.pullMergedIntoIssueBase = true ∨ s.closeHeld = true)) :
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

/-- The row rule 17 writes for a report is completed at the report's time (`ratedRow`; #10082 writes the time as it
is, where main writes `max(at, 1)`), so not at 0 where that time is not 0, at the report's role. -/
theorem completedRow_completed (s : State) («at» : Core.Time) (r : Report) :
    (completedRow s «at» r).completed = «at» ∧ («at» ≠ 0 → (completedRow s «at» r).completed ≠ 0) ∧
      (completedRow s «at» r).role = r.role := by
  have hrole : (Case.row s r).role = r.role := by
    unfold Case.row
    split
    · exact (rowAt_key _ _ _ _).2.2
    · exact (rowAt_key _ _ _ _).2.2
  have hc : (completedRow s «at» r).completed = «at» := by
    unfold completedRow ratedRow
    split <;> split <;> rfl
  refine ⟨hc, fun h0 => by rw [hc]; exact h0, ?_⟩
  unfold completedRow ratedRow
  split <;> split <;> exact hrole

/-- **M3**: the worker's report of the open run, where rule 17 takes it (`Taken`), is the core's answer from rule 17 on
(`report_afterTaken`: `afterTaken` starts from `takenSt`, which writes `completedRow` into the rows and closes the run's
owe as advanced), some stepping rule 17 reaches (`report_taken`), and meets R9 read from doc.go, the settle read
through `settle_moves` (`valid_report_advances_rule_settle`); the row it writes is completed at the report's time, so
not at 0 where that time is not 0. -/
theorem report_releases (s : State) (t : Task) («at» : Core.Time) (r : Report) (_hown : ReportOwed s t)
    (hT : Taken s r) :
    step s (NewReport «at» r) = report.settleStep (afterTaken s «at» r) ∧
      Finishes s «at» r (step s (NewReport «at» r)) ∧
      ValidReportAdvancesRuleSettleOn (step s (NewReport «at» r)) s «at» r ∧
      (completedRow s «at» r).completed = «at» ∧ («at» ≠ 0 → (completedRow s «at» r).completed ≠ 0) ∧
      (completedRow s «at» r).role = r.role := by
  rw [step_report]
  exact ⟨report_afterTaken hT, report_taken hT, by
    have := valid_report_advances_rule_settle.at s «at» r
    rwa [ValidReportAdvancesRuleSettleAt, ValidReportAdvancesRuleWithAt, step_report] at this,
    completedRow_completed s «at» r⟩

/-! ## M4 -/

/-- The inputs a read of `t`'s head compares (`readInputs`) read of the tasks only their views (`SettleAttest.view`),
the evidence, and `t`'s id and needs. -/
theorem readInputs_view {a b : State} {t u : Task} (hv : a.tasks.map SettleAttest.view = b.tasks.map SettleAttest.view)
    (he : a.evidence = b.evidence) (hid : t.id = u.id) (hn : t.needs = u.needs) : readInputs a t = readInputs b u := by
  have hJ : workInputs a.tasks t = workInputs b.tasks u := by
    rw [OwnHeadRead.workInputs_needs hn, SettleAttest.workInputs_view hv]
  have hI : implementationInputs a.tasks t = implementationInputs b.tasks u := by
    rw [implementationInputs_congr_needs hn, SettleAttest.implementationInputs_view hv]
  have hR : ∀ x y, reads a.tasks x y = reads b.tasks x y := OwnHeadRead.reads_view hv
  have hok : ∀ id, (taskOf a.tasks id).2 = (taskOf b.tasks id).2 := fun id => (SettleAttest.taskOf_view hv id).1
  have hph : ∀ id, (taskOf a.tasks id).1.passedHead = (taskOf b.tasks id).1.passedHead := fun id =>
    (SettleAttest.view_eq (SettleAttest.taskOf_view hv id).2).2.2.2.1
  have hN : neededAttestationHeads a t = neededAttestationHeads b u := by
    unfold neededAttestationHeads
    simp only [Id.run, hI, hR, hok, hph, he, hid, SettleAttest.attestationNamed_view hv]
  unfold readInputs
  rw [hJ, hN]

/-- The read's answer (`answeredTask`) keeps what the readers of the attestation read of the task. -/
theorem view_answered (s : State) (t : Task) (inputs : List Input) (digest compared : String) :
    SettleAttest.view (answeredTask s t inputs digest compared) = SettleAttest.view t := rfl

/-- The read's answer changes no input a read compares: the inputs the task needs now (`readInputs`) read alike on the
state the write leaves. -/
theorem readInputs_answered (s : State) (i : Nat) (inputs : List Input) (digest compared : String) :
    readInputs (withTask s i (answeredTask s (s.tasks.getD i default) inputs digest compared))
        (answeredTask s (s.tasks.getD i default) inputs digest compared) = readInputs s (s.tasks.getD i default) := by
  refine readInputs_view ?_ rfl rfl rfl
  apply List.ext_getElem (by simp [withTask])
  intro k h1 h2
  simp only [withTask, List.getElem_map, List.getElem_set]
  split
  · rename_i hk
    subst hk
    rw [view_answered]
    simp only [List.length_map] at h2
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem h2, Option.getD_some]
  · rfl

/-- **M4**: the read's answer that covers the task's own head ends the read's case. The engine takes the answer its
guard admits (`EngineWrite.readAnswer`, `ReadAnswerOK`) and writes it over the task's joined inputs with the digest of
the inputs the read compared (`answeredTask`, main's E1, which #10082 carries): those are the inputs the task needs now
on the state the write leaves (`readInputs_answered`), so where the answer holds the task's own head at its joined
head, the read stands (`readStands`) and no read of the task it writes is due. -/
theorem read_releases (s : State) (i : Nat) (inputs : List Input) (digest compared : String) (hi : i < s.tasks.length)
    (hA : Attesting (s.tasks.getD i default)) (hD : ReadDue s (s.tasks.getD i default))
    (hok : ReadAnswerOK s i inputs)
    (hc : headOf (answeredTask s (s.tasks.getD i default) inputs digest compared).joinedInputs
      ("head:" ++ (s.tasks.getD i default).id) = (s.tasks.getD i default).joinedHead) :
    let t := s.tasks.getD i default
    let t' := answeredTask s t inputs digest compared
    EngineWrite s (withTask s i t') [] [] ∧ readStands (withTask s i t') t' = true ∧
      ¬ ReadDue (withTask s i t') t' := by
  intro t t'
  have hj : t.joinedHead ≠ "" := hok.1
  have hown : ownHeadCovered t' = true := by
    have hc' : headOf t'.joinedInputs ("head:" ++ t'.id) = t'.joinedHead := hc
    simp only [ownHeadCovered, hc', beq_self_eq_true, Bool.and_true, bne_iff_ne, ne_eq]
    exact hj
  have hrs : readStands (withTask s i t') t' = true := by
    unfold readStands
    rw [readInputs_answered s i inputs digest compared, hown, hok.2.1]
    show (true && true && true && ((readInputs s t).1 == (readInputs s t).1)) = true
    simp
  exact ⟨EngineWrite.readAnswer s i inputs digest compared hi hA hD hok, hrs, fun h => by
    rw [h.2.1] at hrs; exact Bool.false_ne_true hrs⟩

/-- The answer of the read of a task's head that holds its own head at its joined head (`head:<task>`, the input
`attestationJoined` records first, `workflow/attestation.go`). -/
def ownHeadAnswer (t : Task) : List Input := [{ key := OwnHeadRead.ownKey t, head := t.joinedHead }]

/-- The engine's guard admits the own-head answer of the task at `i` wherever it admits any answer: the task's joined
head is not empty, and the inputs its read compares are ready. Where its pull request stands does not fence the read
of its joined head (`ReadAnswerOK`). -/
theorem ownHead_admitted (s : State) (i : Nat) (hj : (s.tasks.getD i default).joinedHead ≠ "")
    (hready : (readInputs s (s.tasks.getD i default)).2 = true)
    (_hp : (s.tasks.getD i default).pullState = "" ∨
      (s.tasks.getD i default).pullHead = (s.tasks.getD i default).joinedHead) :
    ReadAnswerOK s i (ownHeadAnswer (s.tasks.getD i default)) := by
  refine ⟨hj, hready, fun x hx => Or.inl ?_⟩
  simp only [ownHeadAnswer, List.mem_singleton] at hx
  subst hx
  exact ⟨rfl, rfl⟩

/-- `putInput` keeps a list of inputs sorted by key (`C5Queue.put_pairwise`). -/
theorem putInput_sorted {l : List Input} (hl : l.Pairwise (fun a b => a.key < b.key)) (x : Input) :
    (putInput l x).Pairwise (fun a b => a.key < b.key) := by
  have hlt : ∀ a b : Input, compare a.key b.key = .lt ↔ a.key < b.key := fun a b => string_compare_lt _ _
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

/-- Over a list of inputs sorted by key (the order the copy's `putInput` keeps), `headOf` finds each input of the list
at its key. -/
theorem headOf_mem {L : List Input} (hsorted : L.Pairwise (fun a b => a.key < b.key)) {x : Input} (hmem : x ∈ L) :
    headOf L x.key = x.head := by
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

/-- Over a list of inputs sorted by key, the input `putInput` writes is the one `headOf` finds at its key. -/
theorem headOf_putInput {l : List Input} (hl : l.Pairwise (fun a b => a.key < b.key)) (x : Input) :
    headOf (putInput l x) x.key = x.head :=
  headOf_mem (putInput_sorted hl x) (mem_put_self l x _)

/-- The sort premise of `headOf_putInput` is needed: over a list not sorted by key, the binary search `headOf` runs can
find an older input of the key `putInput` wrote, here at index 3 of six. -/
theorem headOf_putInput_unsorted :
    headOf (putInput [⟨"0", "o"⟩, ⟨"0", "o"⟩, ⟨"0", "o"⟩, ⟨"1", "o"⟩, ⟨"0", "o"⟩] ⟨"1", "N"⟩) "1" = "o" := by
  decide +kernel

/-- info: 'Workflow.Progress.headOf_putInput_unsorted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms headOf_putInput_unsorted

/-- The own-head answer covers the task's own head: the write replaces the task's joined inputs with the answer, then
puts the digest under the read's key (`readKey`) and the compared inputs' value under `readComparedKey`, two other
keys. -/
theorem ownHead_covers (s : State) (t : Task) (digest compared : String) :
    headOf (answeredTask s t (ownHeadAnswer t) digest compared).joinedInputs ("head:" ++ t.id) = t.joinedHead := by
  have hkey : OwnHeadRead.ownKey t ≠ readKey t := fun h => by
    have h2 := congrArg String.toList h
    simp only [OwnHeadRead.ownKey, readKey, String.toList_append] at h2
    exact absurd (List.append_cancel_right h2) (by decide)
  have hkey2 : OwnHeadRead.ownKey t ≠ readComparedKey t := fun h => by
    have h2 := congrArg String.length h
    simp only [OwnHeadRead.ownKey, readComparedKey, String.length_append] at h2
    have l1 : "head:".length = 5 := by decide
    have l2 : "read:".length = 5 := by decide
    have l3 : ".compared".length = 9 := by decide
    omega
  have hne : compare (OwnHeadRead.ownKey t) (readKey t) ≠ .eq := fun h => hkey (Std.LawfulEqOrd.eq_of_compare h)
  have hne2 : compare (OwnHeadRead.ownKey t) (readComparedKey t) ≠ .eq :=
    fun h => hkey2 (Std.LawfulEqOrd.eq_of_compare h)
  generalize hx : ({ key := OwnHeadRead.ownKey t, head := t.joinedHead } : Input) = x
  generalize hy : ({ key := readKey t, head := digest } : Input) = y
  generalize hz : ({ key := readComparedKey t, head := compared } : Input) = z
  have hJ : (answeredTask s t (ownHeadAnswer t) digest compared).joinedInputs =
      putInput (putInput (putInput [] x) y) z := by
    rw [← hx, ← hy, ← hz]
    simp only [answeredTask, ownHeadAnswer, List.foldl_cons, List.foldl_nil]
  have hsorted := putInput_sorted (putInput_sorted (putInput_sorted List.Pairwise.nil x) y) z
  have hmem : x ∈ putInput (putInput (putInput [] x) y) z := by
    refine mem_put_of_mem (mem_put_of_mem (mem_put_self _ _ _) ?_) ?_
    · rw [← hx, ← hy]
      exact hne
    · rw [← hx, ← hz]
      exact hne2
  have hk : x.key = "head:" ++ t.id := by rw [← hx]; rfl
  have hh : x.head = t.joinedHead := by rw [← hx]
  rw [hJ, ← hk, headOf_mem hsorted hmem, hh]

/-- **M4, the own head**: where the engine's guard admits an answer of the task's read at all (its joined head not
empty, the inputs its read compares ready, its pull request, where it has one, at its joined head), the answer holding
its own head at its joined head is a write the engine makes, and ends the read's case. -/
theorem read_releases_ownHead (s : State) (i : Nat) (digest compared : String) (hi : i < s.tasks.length)
    (hA : Attesting (s.tasks.getD i default)) (hD : ReadDue s (s.tasks.getD i default))
    (hj : (s.tasks.getD i default).joinedHead ≠ "")
    (hready : (readInputs s (s.tasks.getD i default)).2 = true)
    (hp : (s.tasks.getD i default).pullState = "" ∨
      (s.tasks.getD i default).pullHead = (s.tasks.getD i default).joinedHead) :
    let t := s.tasks.getD i default
    let t' := answeredTask s t (ownHeadAnswer t) digest compared
    ReadAnswerOK s i (ownHeadAnswer t) ∧ EngineWrite s (withTask s i t') [] [] ∧
      readStands (withTask s i t') t' = true ∧ ¬ ReadDue (withTask s i t') t' :=
  ⟨ownHead_admitted s i hj hready hp,
    read_releases s i _ digest compared hi hA hD (ownHead_admitted s i hj hready hp) (ownHead_covers s _ digest compared)⟩

/-! ## M5 -/

/-- **M5**: the join's answer (`EngineWrite.joinAnswer`, `joinedTask`), whatever it joined and whether the join
conflicted, ends the task's wait, and the engine's start of its step (`EngineWrite.startRun`, of a run `r` of its id and
place in the generation) opens its run: the task is idle with its run open (M3), and the start the answer left owed is
given. Both writes are allowed: the start's premise holds of the answered task (its step stands, `Carried`; it is the
one task of its id, `Contract`), but at a merge whose own pull request merged to main with no close held, where the
engine takes the merge instead (`engineMove_releases`). The answer keeps every field the start reads
(`joinedTask_eq`). -/
theorem join_releases (s : State) (i : Nat) (head : String) (inputs : List Input) (blocked : Bool) (r : OpenRun)
    (hI : Inv s) (hi : i < s.tasks.length) (hrun : (s.tasks.getD i default).state = TaskRunning)
    (hw : (s.tasks.getD i default).wait = WaitJoin) (hrg : r.generation = s.generation)
    (hrt : r.task = (s.tasks.getD i default).id) (hrp : r.place = (s.tasks.getD i default).«at»)
    (hM : phaseAt (s.tasks.getD i default) = Merging → (s.tasks.getD i default).pullState = PullRequestMerged →
      (s.tasks.getD i default).pullMergedIntoIssueBase = true ∨ s.closeHeld = true) :
    let t := s.tasks.getD i default
    let t1 := joinedTask t head inputs blocked
    let s1 := withTask s i t1
    EngineWrite s s1 [(t.id, t.«at»)] [] ∧ EngineWrite s1 { s1 with openRuns := s1.openRuns ++ [r] } [] [(t.id, t.«at»)] ∧
      ({ s1 with openRuns := s1.openRuns ++ [r] } : State).tasks.getD i default = t1 ∧ Idle t1 ∧
      OpenRunAt { s1 with openRuns := s1.openRuns ++ [r] } t1 := by
  intro t t1 s1
  obtain ⟨⟨⟨hN, -, -⟩, -⟩, -, hL, -⟩ := hI
  have hmem : t ∈ s.tasks := getD_mem_of_lt hi
  have hstep : (stepAt t t.«at»).2 = true := by
    obtain ⟨-, -, h3, -⟩ := (hL t hmem).2.2 (by simp)
    rcases h3 hrun with h | ⟨-, h⟩
    · exact h
    · exact absurd (hw.symm.trans h) (by decide)
  have hc : t1 = _ := joinedTask_eq t head inputs blocked
  have hid1 : t1.id = t.id := by rw [hc]
  have hat1 : t1.«at» = t.«at» := by rw [hc]
  have hidle1 : Idle t1 := by
    rw [hc]
    exact ⟨hrun, rfl⟩
  have hstep1 : (stepAt t1 t1.«at»).2 = true := by
    rw [hc]
    exact hstep
  have hM1 : phaseAt t1 = Merging → t1.pullState = PullRequestMerged →
      t1.pullMergedIntoIssueBase = true ∨ s.closeHeld = true := by
    rw [hc]
    exact hM
  have hlt1 : i < s1.tasks.length := by show i < (s.tasks.set i t1).length; rw [List.length_set]; exact hi
  have hget : s1.tasks.getD i default = t1 := C5Frames.getD_set_self hi
  have hN1 : (s1.tasks.map (·.id)).Nodup := by
    show ((s.tasks.set i t1).map (·.id)).Nodup
    rw [C5Frames.map_id_set (l := s.tasks) (x := t1) hid1.symm]; exact hN
  have hW2 : EngineWrite s1 { s1 with openRuns := s1.openRuns ++ [r] } [] [(r.task, r.place)] := by
    refine EngineWrite.startRun s1 r hrg fun u hu hid _ => ?_
    have hu' : u = t1 := (task_at_index hN1 hlt1 hu (by rw [hid, hrt, hget, hid1])).trans hget
    subst hu'
    exact ⟨hidle1.1, hidle1.2, hstep1, hM1⟩
  rw [hrt, hrp] at hW2
  exact ⟨EngineWrite.joinAnswer s i head inputs blocked hw, hW2, hget, hidle1,
    ⟨r, List.mem_append_right _ (List.mem_singleton_self _), hrt.trans hid1.symm, hrp.trans hat1.symm, hrg⟩⟩

/-! ## M6 -/

/-- **M6**: once the task waited for is finished, no wait on it stands. -/
theorem waitsOn_releases {s : State} {t u : Task} (hu : Finished u = true) : ¬ WaitsFor s t u := by
  intro h
  cases h <;> simp_all

/-- **M6 for a task that has not started** (`needsWait`): once the need is done the case's premise fails for it, and
once every need is done, in a tree that does not linger, the task's case is M9 (`startReady`). -/
theorem needsWait_releases {s : State} {t u : Task} (hu : NeedDone s u) :
    ¬ ¬ NeedDone s u ∧ ∀ (reaches : Notice → Prop), s.lingers = false → Unstarted t →
      (∀ n ∈ t.needs, ∃ v ∈ s.tasks, v.id = n ∧ NeedDone s v) → NextMove reaches s t :=
  ⟨fun h => h hu, fun _ hl ht hn => NextMove.startReady hl ht hn⟩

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

/-- The task's pull-request event of `pr`, as `NewPullRequest` carries it: its own wherever the state holds `pr`
(`own_of_held`). -/
def ownEvent (t : Task) (pr : PullRequest) : PullRequestEvent :=
  { (default : PullRequestEvent) with task := t.id, pullRequest := pr }

/-- The core derives a pull request the task's own where the state holds it (`State.ownsPullRequest`, `Held.lean`). -/
theorem own_of_held (s : State) (pr : PullRequest) (h : pr.state ≠ "") :
    State.ownsPullRequest { s with pullRequest := pr } pr = true := by
  simp [State.ownsPullRequest, h]

theorem endingOf_task (s : State) (t : Task) (stands : Phase) (row : Row) (entry : Run) :
    (endingOf s t stands row entry).2.task = t.id := by
  unfold endingOf
  dsimp only [Id.run]
  split <;> rfl

/-- **M7, the pull request at another head**: the owner moves the issue's own pull request to the head the task's
implementing step reported in its own row (`stepRow`, `EngineWrite.gitHub`), and the core's own pull-request event,
which carries the pull request the write left (`EventOK`), moves the implementing task on: an open pull request at the
reported head ends no hold (`endHold`, `applyOnMain` read a closed or merged one) and applies the implementation
(`appliesImplementation`), so the core's answer is `moveOn` of the task, whose step's run ends (an `end_step` of the
task) unless the merge's gate holds it waiting for its attestation (`SettleFrame.moveOn_frame`). -/
theorem pullRequestElsewhere_releases (s : State) (i : Nat) («at» : Core.Time) (pr : PullRequest) (hI : Inv s)
    (hi : i < s.tasks.length) (hidle : Idle (s.tasks.getD i default))
    (himp : phaseAt (s.tasks.getD i default) = Implementing)
    (hstep : (stepAt (s.tasks.getD i default) (s.tasks.getD i default).«at»).2 = true)
    (hhead : (stepRow s (s.tasks.getD i default)).commit = pr.head)
    (hcommit : pr.head ≠ "") (hopen : pr.state = PullRequestOpen) (hmib : pr.mergedIntoIssueBase = false)
    (hnm : s.pullRequest.state ≠ PullRequestMerged) :
    let t := s.tasks.getD i default
    EngineWrite s { s with pullRequest := pr } (mergeTakes s s.tasks) [] ∧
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
  have hhead' : (rowAt s.rows (s.tasks.getD i default).id (s.tasks.getD i default).«at»
      (stepAt (s.tasks.getD i default) (s.tasks.getD i default).«at»).1.role).commit = pr.head := hhead
  obtain ⟨⟨⟨hN, -, -⟩, -⟩, ⟨hl, -⟩, -, -⟩ := hI
  have hmem : t ∈ s.tasks := getD_mem_of_lt hi
  have hti : taskIndex s.tasks t.id = (i, true) := by
    obtain ⟨hf, hlt, hid⟩ := Workflow.taskIndex_found (List.mem_map_of_mem (f := (·.id)) hmem)
    have := Release.index_eq_of_id hN hlt hi hid
    exact Prod.ext this hf
  have hG : GitHubWrite s pr s.rows s.tasks :=
    ⟨⟨fun h => absurd h hnm, fun _ h => absurd (hopen.symm.trans h) (by decide)⟩, rfl, fun _ _ => rfl, rfl,
      fun _ _ => ⟨rfl, fun h => ⟨h, rfl⟩, fun h => h.elim Or.inl fun h' => Or.inr (Or.inl h')⟩⟩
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
    have hlets : appliesImplementation pr = true := by
      simp [appliesImplementation, letsImplementationMove, hopen, hmib, PullRequestOpen]
    have hcl : (pr.state == PullRequestClosed) = false := by rw [hopen]; decide
    have hmg : (pr.state == PullRequestMerged) = false := by rw [hopen]; decide
    have hstand' : standing (s.tasks.getD i default) = Implementing := hstand
    have hsp' : stepsPassed (s.tasks.getD i default) = false := hsp
    have hc : (pr.head == "") = false := by simpa using hcommit
    refine ⟨?c, ?n, ?w, ?wtask, ?eq, ?frame⟩
    case eq =>
      show pullRequestEvent { s with pullRequest := pr } «at» (ownEvent t pr) = _
      have hown : State.ownsPullRequest { s with pullRequest := pr } (ownEvent t pr).pullRequest = true :=
        own_of_held s pr (by rw [hopen]; decide)
      unfold pullRequestEvent
      rw [hown]
      simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte, ownEvent, hti, hstand', bne_self_eq_false, hsp',
        Bool.and_false, Bool.false_or, hcl, hmg, Bool.or_false, stepRow, hhead', hc, Bool.false_and, beq_self_eq_true,
        hl, Bool.not_false, hlets, Bool.and_self, Id.run_pure, Id.run_bind]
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
decides it (`report_releases`): its round is judged again on the row it completes. `NoticeOwed` has no round case on
#10082, whose runner drops the round effect: a review idle with its report taken is the SHARED stall
`Close.ReviewRoundOpen` (row "Review round"). -/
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

/-- **M7, the merge into another issue's branch**: no GitHub write turns the task's own merge back (`GitHubWrite`'s
clause on each task's own pull request), and no core event moves an idle task at its merge; the engine tells the
architect, whose notice says "this merge closes nothing and moves no phase" and "a person closes the root issue"
(`otherIssueBaseReason`, `endRootWords`, `workflow/pullrequest.go:1054-1064`, `engine_acceptance.go:31-36` at
daemon-cutover 8ddf85a2), or, for a child, its own status write in Dispatch. That close takes the issue out of the
workflow (`EngineWrite.wanted`), which gives the core no start, and where `Progressing` asks nothing of it. -/
theorem mergedIntoIssueBase_releases (s : State) (reaches : Notice → Prop) :
    (∀ pr rows tasks, GitHubWrite s pr rows tasks → ∀ k < tasks.length,
      (s.tasks.getD k default).pullState = PullRequestMerged →
        (tasks.getD k default).pullState = PullRequestMerged ∧
          (tasks.getD k default).pullMergedIntoIssueBase = (s.tasks.getD k default).pullMergedIntoIssueBase) ∧
      EngineWrite s { s with outOfWorkflow := true } [] [] ∧
      Progressing reaches { s with outOfWorkflow := true } :=
  ⟨fun _ _ _ h k hk hm => (h.2.2.2.2 k hk).2.1 hm, EngineWrite.wanted s true, fun h => absurd h (by simp)⟩

/-- The tasks of a GitHub write of one task's own pull request: the others as they were. -/
theorem getD_set_ne {l : List Task} {i k : Nat} {x : Task} (h : k ≠ i) : (l.set i x).getD k default = l.getD k default := by
  simp [List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm h)]

/-- **M7, the task's own pull request closed unmerged** (LEGION 2026-12-18 08:34Z, decision 7): the architect the
engine tells decides whether to reopen, reassign or cancel (`workflow/pullrequest.go:1616-1618` at daemon-cutover
3e5132c7). A reopen is the engine's GitHub write of the task's own pull request open again (`EngineWrite.gitHub`:
`GitHubWrite` lets a closed pull request open), which leaves no take owed and the task at its merge with its own pull
request open: its case is M8 (`mergeQueued_releases`), and no notice of the closed pull request is owed. A cancel closes
the issue, which takes it out of the workflow (`EngineWrite.wanted`), which gives the core no start, and where
`Progressing` asks nothing of it. -/
theorem pullRequestClosed_releases (s : State) (i : Nat) (reaches : Notice → Prop) (hi : i < s.tasks.length)
    (hidle : Idle (s.tasks.getD i default)) (hph : phaseAt (s.tasks.getD i default) = Merging)
    (hcl : (s.tasks.getD i default).pullState = PullRequestClosed) :
    let t := s.tasks.getD i default
    let t' := { t with pullState := PullRequestOpen }
    let s' : State := { s with tasks := s.tasks.set i t' }
    EngineWrite s s' (mergeTakes s (s.tasks.set i t')) [] ∧ mergeTakes s (s.tasks.set i t') = [] ∧
      s'.tasks.getD i default = t' ∧ MergeQueued s' t' ∧
      (∀ n, NoticeOwed s' t' n → n.kind ≠ NoticePullRequestClosed) ∧
      EngineWrite s { s with outOfWorkflow := true } [] [] ∧
      Progressing reaches { s with outOfWorkflow := true } := by
  intro t t' s'
  have hget : (s.tasks.set i t').getD i default = t' := C5Frames.getD_set_self hi
  have hG : GitHubWrite s s.pullRequest s.rows (s.tasks.set i t') := by
    refine ⟨⟨fun h => ⟨h, rfl⟩, fun hn h => absurd h hn⟩, rfl, fun _ _ => rfl, by simp, fun k hk => ?_⟩
    dsimp only
    by_cases hki : k = i
    · subst hki
      rw [hget]
      exact ⟨rfl, fun h => absurd (hcl.symm.trans h) (by decide), fun _ => Or.inl rfl⟩
    · rw [getD_set_ne hki]
      exact ⟨rfl, fun h => ⟨h, rfl⟩, fun h => h.elim Or.inl fun h' => Or.inr (Or.inl h')⟩
  have hnone : mergeTakes s (s.tasks.set i t') = [] := by
    unfold mergeTakes
    split
    · rfl
    · rw [List.map_eq_nil_iff, List.filter_eq_nil_iff]
      intro p hp
      obtain ⟨k, hk, hpk⟩ := List.getElem_of_mem hp
      rw [List.getElem_zip] at hpk
      subst hpk
      simp only [List.getElem_set]
      split
      · simp [t', onMainByOwnPullRequest, PullRequestOpen, PullRequestMerged]
      · simp
  refine ⟨EngineWrite.gitHub s s.pullRequest s.linked s.rows (s.tasks.set i t') hG, hnone, hget,
    ⟨hidle, hph, rfl⟩, fun n hn => ?_, EngineWrite.wanted s true, fun h => absurd h (by simp)⟩
  cases hn with
  | pullRequestClosed _ _ hc =>
    have h2 : (PullRequestOpen : String) = PullRequestClosed := hc
    exact absurd h2 (by decide)
  | gateStalled _ =>
    simp only [gateStalledNotice]
    decide
  | gateUnreadStalled _ _ =>
    simp only [gateStalledNotice]
    decide
  | gateWorkStalled _ _ =>
    simp only [gateWorkStalledNotice]
    decide
  | _ => dsimp only; decide

/-! ## M8 -/

/-- **M8**: GitHub's merge of the task's own queued pull request to main is the engine's GitHub write
(`EngineWrite.gitHub`), which leaves the take of the task's merge owed where no link holds the issue's close
(`mergeTakes` lists it; the take rule, LEGION 2026-12-18 01:51Z, which #10082 carries), and else owes the close held
(M7 `closeHeld`); the engine's take (`EngineWrite.engineMove` to verifying) gives it: the task is finished. -/
theorem mergeQueued_releases (s : State) (i : Nat) (hi : i < s.tasks.length)
    (hq : MergeQueued s (s.tasks.getD i default)) :
    let t := s.tasks.getD i default
    let t' := { t with pullState := PullRequestMerged, pullMergedIntoIssueBase := false }
    let s1 : State := { s with tasks := s.tasks.set i t' }
    EngineWrite s s1 (mergeTakes s (s.tasks.set i t')) [] ∧
      (s.closeHeld = false → (t.id, t.«at») ∈ mergeTakes s (s.tasks.set i t')) ∧
      (s.closeHeld = true → NoticeOwed s1 t'
        { (default : Notice) with to := s.owner, kind := NoticePhaseFinished, task := t.id, place := t.«at» }) ∧
      EngineWrite s1 (withTask s1 i { t' with state := TaskVerifying }) [] [(t.id, t.«at»)] ∧
      Finished { t' with state := TaskVerifying } = true := by
  intro t t' s1
  have hq' : MergeQueued s t := hq
  obtain ⟨hidle, hph, hopen⟩ := hq'
  have hget : (s.tasks.set i t').getD i default = t' := C5Frames.getD_set_self hi
  have hG : GitHubWrite s s.pullRequest s.rows (s.tasks.set i t') := by
    refine ⟨⟨fun h => ⟨h, rfl⟩, fun hn h => absurd h hn⟩, rfl, fun _ _ => rfl, by simp, fun k hk => ?_⟩
    dsimp only
    by_cases hki : k = i
    · subst hki
      rw [hget]
      exact ⟨rfl, fun h => absurd (hopen.symm.trans h) (by decide), fun _ => Or.inr (Or.inr rfl)⟩
    · rw [getD_set_ne hki]
      exact ⟨rfl, fun h => ⟨h, rfl⟩, fun h => h.elim Or.inl fun h' => Or.inr (Or.inl h')⟩
  have hown : onMainByOwnPullRequest t' = true := by simp [t', onMainByOwnPullRequest]
  have hi1 : i < s1.tasks.length := by show i < (s.tasks.set i t').length; rw [List.length_set]; exact hi
  have hget1 : s1.tasks.getD i default = t' := hget
  have hW := engineMove_releases s1 i { t' with state := TaskVerifying } hi1 (by rw [hget1])
    (by rw [hget1]) (by simp [isDone]) hidle.2
  rw [hget1] at hW
  refine ⟨EngineWrite.gitHub s s.pullRequest s.linked s.rows (s.tasks.set i t') hG, fun hch => ?_,
    fun hch => NoticeOwed.closeHeld hidle hph hown hch, hW, finished_verifying rfl⟩
  have hz : (t, t') ∈ s.tasks.zip (s.tasks.set i t') := by
    refine List.mem_iff_getElem.mpr ⟨i, by simp [hi], ?_⟩
    simp [List.getElem_zip, t, List.getD_eq_getElem?_getD, hi]
  unfold mergeTakes
  simp only [hch, Bool.false_eq_true, ↓reduceIte]
  refine List.mem_map.mpr ⟨(t, t'), List.mem_filter.mpr ⟨hz, ?_⟩, rfl⟩
  simp [hidle.1, hidle.2, hph, onMainByOwnPullRequest, hopen, t', PullRequestOpen, PullRequestMerged]

/-! ## M9 -/

/-- **M9**: the engine's start of an unstarted task that needs no task (and holds the issue's own branch, so waits for no
join, `workflow/line.go:616-619`) is the close's `CloseAct.readyMove`, an `EngineWrite.engineMove` to its first step
(place 1), running and waiting for nothing, its start left to the fact; the start of its run (`EngineWrite.startRun`)
gives it: the task is started, idle, its run open (M3). -/
theorem startReady_releases (s : State) (i : Nat) (r : OpenRun) (hi : i < s.tasks.length)
    (hN : (s.tasks.map (·.id)).Nodup) (hu : Unstarted (s.tasks.getD i default))
    (hnone : (s.tasks.getD i default).needs = [])
    (hstep : (stepAt (s.tasks.getD i default) 1).2 = true)
    (hM : (stepAt (s.tasks.getD i default) 1).1.phase = Merging →
      (s.tasks.getD i default).pullState = PullRequestMerged →
      (s.tasks.getD i default).pullMergedIntoIssueBase = true ∨ s.closeHeld = true)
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
  exact ⟨CloseAct.readyMove s i hi hu hnone, hW1, hW2, hget, ⟨hu.1, hu.2.1⟩,
    fun h => by have h3 : (1 : Int64) = 0 := h.2.2; exact absurd h3 (by decide),
    ⟨r, List.mem_append_right _ (List.mem_singleton_self _), hrt, hrp, hrg⟩⟩

/-- **M9, a start that waits for its join**: the engine's start of an unstarted task whose needs are done, whose branch
is not the issue's own or which needs another task (`joinsNeeds`, `workflow/line.go:616-619`), is the close's
`CloseAct.readyJoin` (`EngineWrite.readyJoin`): the task stands at its first step, running, waiting for its join (M5),
and the join's answer (`EngineWrite.joinAnswer`), whatever it joined and whether it conflicted, ends the wait and
leaves its start owed to the fact, which its hand-off or run gives. -/
theorem startReadyJoin_releases (s : State) (i : Nat) (hi : i < s.tasks.length)
    (hu : Unstarted (s.tasks.getD i default))
    (hneeds : ∀ n ∈ (s.tasks.getD i default).needs, ∃ u ∈ s.tasks, u.id = n ∧ NeedDone s u)
    (hstep : (stepAt (s.tasks.getD i default) 1).2 = true) :
    let t1 := joinWaiting (s.tasks.getD i default)
    let s1 := withTask s i t1
    CloseAct s (.write s1) ∧ EngineWrite s s1 [] [] ∧ s1.tasks.getD i default = t1 ∧ t1.state = TaskRunning ∧
      t1.wait = WaitJoin ∧ ∀ head inputs blocked,
        EngineWrite s1 (withTask s1 i (joinedTask t1 head inputs blocked))
          [(t1.id, 1)] [] := by
  intro t1 s1
  have hget : s1.tasks.getD i default = t1 := C5Frames.getD_set_self hi
  refine ⟨CloseAct.readyJoin s i hi hu hneeds hstep, EngineWrite.readyJoin s i hi hu hneeds hstep, hget, hu.1, rfl,
    fun head inputs blocked => ?_⟩
  have h := EngineWrite.joinAnswer s1 i head inputs blocked (by rw [hget]; rfl)
  rw [hget] at h
  exact h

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
info: 'Workflow.Progress.startReadyJoin_releases' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms startReadyJoin_releases
/--
info: 'Workflow.Progress.engineMove_releases' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms engineMove_releases

/-! ## The hold for a verifying -/

/-- `heldByVerifying`: the verifying's end, after which the next `Settle`'s first pass (`releaseVerifying`, Go's
`settle.go`) finds no task verifying and ends the wait of each task that waits for a verifying: it runs and waits for its
attestation again, or passed and waits for nothing (`releasedTask`), so the passes after it read it as the verifying
held back (LEGION's ruling (a)). -/
theorem heldByVerifying_releases (C : Stepping) (hv : aTaskVerifies C.s.tasks = false) (j : Nat)
    (hw : (C.s.tasks.getD j default).wait = WaitVerifying) :
    (releaseVerifying C).s.tasks.getD j default = releasedTask (C.s.tasks.getD j default) ∧
      ((releaseVerifying C).s.tasks.getD j default).wait ≠ WaitVerifying := by
  have hj : j < C.s.tasks.length := by
    refine Classical.byContradiction fun hj => ?_
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hj)] at hw
    exact absurd hw (by decide)
  have he : (releaseVerifying C).s.tasks.getD j default = releasedTask (C.s.tasks.getD j default) := by
    rw [releaseVerifying_eq, if_neg (show ¬ (aTaskVerifies C.s.tasks = true) by rw [hv]; decide)]
    show (C.s.tasks.map releasedTask).getD j default = _
    simp [List.getD_eq_getElem?_getD, hj]
  exact ⟨he, by rw [he]; exact releasedTask_wait _⟩

/--
info: 'Workflow.Progress.heldByVerifying_releases' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms heldByVerifying_releases

/-! ## The pending hold for a verifying -/

/-- **`pendingHold`**: a task whose stall at its merge's gate the settle would tell (`SettleAttest.TellsUnreadStalled`,
`SettleAttest.TellsWorkStalled`) while a task verifies is held by the next settle: the core's `Settle` from `s` leaves
the task as it was but waiting for the verifying (`Close.settle_holds_pending`: the settle holds it before any queued
read or tell), and where a task of that result verifies, its case is `heldByVerifying`, whose release is
`heldByVerifying_releases`. Go: `TestTheHoldWhileATaskVerifiesStandsTheIssueInVerifyingAndCloses`
(`workflow/verifying_split_record_test.go`): the hold while a task verifies moves no task, only the waits change. -/
theorem pendingHold_releases (reaches : Notice → Prop) (s : State) («at» : Core.Time) (hI : Inv s)
    (hid : IdsPositive (step s (NewSettle «at»)).2) {j : Nat} (hj : j < s.tasks.length)
    (hv : aTaskVerifies s.tasks = true)
    (ht : SettleAttest.TellsUnreadStalled s (s.tasks.getD j default) ∨
      SettleAttest.TellsWorkStalled s (s.tasks.getD j default)) :
    (step s (NewSettle «at»)).1.tasks.getD j default = { s.tasks.getD j default with wait := WaitVerifying } ∧
      (aTaskVerifies (step s (NewSettle «at»)).1.tasks = true →
        NextMove reaches (step s (NewSettle «at»)).1 ((step s (NewSettle «at»)).1.tasks.getD j default)) := by
  have hh := Close.settle_holds_pending s «at» hI hid hj hv ht
  refine ⟨hh, fun hv' => ?_⟩
  obtain ⟨u, hu, hs⟩ := List.any_eq_true.mp hv'
  exact NextMove.heldByVerifying (by rw [hh]) ⟨u, hu, beq_iff_eq.mp hs⟩

/--
info: 'Workflow.Progress.pendingHold_releases' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms pendingHold_releases

/-! ## The conflict a merge leaves -/

/-- The engine's GitHub write that makes the issue's own pull request merged (`markMerged`, `workflow/pullrequest.go`)
leaves it in no confirmed conflict and no first conflicting read: no round reads the merged pull request as held in a
conflict (`conflictRound`), and no approval of its head waits for a second read (`mergeOutcomeOf`). -/
theorem gitHubMerge_keepsNoConflict {s : State} {pr : PullRequest} {rows : List Row} {tasks : List Task}
    (h : GitHubWrite s pr rows tasks) (hwas : s.pullRequest.state ≠ PullRequestMerged)
    (hnow : pr.state = PullRequestMerged) :
    conflictRound pr = false ∧ pr.conflictRead = "" := by
  obtain ⟨⟨-, hc⟩, -⟩ := h
  obtain ⟨hh, hr⟩ := hc hwas hnow
  exact ⟨by simp [conflictRound, hh], hr⟩

/--
info: 'Workflow.Progress.gitHubMerge_keepsNoConflict' depends on axioms: [propext]
-/
#guard_msgs in #print axioms gitHubMerge_keepsNoConflict

/-- An issue whose own pull request is open and held in a confirmed conflict at its head, as two conflicting reads
leave it. -/
def mergeWitnessOpen : State :=
  { (default : State) with
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h1", conflictingHead := "h1" } }

/-- GitHub's merge of that pull request at its head as `markMerged` writes it. -/
def mergeWitnessCleared : PullRequest :=
  { mergeWitnessOpen.pullRequest with state := PullRequestMerged, conflictingHead := "" }

/-- The same merge written with the conflict kept, which `GitHubWrite` refuses. -/
def mergeWitnessKept : PullRequest :=
  { mergeWitnessOpen.pullRequest with state := PullRequestMerged }

/-- `GitHubWrite`'s clause on a merge is not vacuous: the write of the merge that drops the conflict is a GitHub write,
and by `gitHubMerge_keepsNoConflict` it leaves no conflict round, while the same merge that keeps the conflict, which
is in a conflict round, is no GitHub write. -/
theorem gitHubMerge_keepsNoConflict_witness :
    GitHubWrite mergeWitnessOpen mergeWitnessCleared [] [] ∧ conflictRound mergeWitnessCleared = false ∧
      ¬ GitHubWrite mergeWitnessOpen mergeWitnessKept [] [] ∧ conflictRound mergeWitnessKept = true := by
  have hw : GitHubWrite mergeWitnessOpen mergeWitnessCleared [] [] := by unfold GitHubWrite; decide +kernel
  refine ⟨hw, (gitHubMerge_keepsNoConflict hw (by decide +kernel) rfl).1, ?_, by decide +kernel⟩
  unfold GitHubWrite
  decide +kernel

/--
info: 'Workflow.Progress.gitHubMerge_keepsNoConflict_witness' depends on axioms: [propext]
-/
#guard_msgs in #print axioms gitHubMerge_keepsNoConflict_witness

end Progress
end Workflow
