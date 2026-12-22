import Cores.Workflow.C5Reach

/-!
# A task never leaves its merge while a rerun is owed (INFRA-6532 S3)

LEGION, 2026-12-18 15:32Z (R24's order; A8): a step whose pass went stale runs again in place while its task stands at
its merge, and the merger merges only once each of them passed again. So a task with a rerun owed (`Task.reruns`) never
leaves its merge: it stands there until its reruns are done, or a return leaves the merge, which drops them first
(LEGION's Q2: "that return leaves the merge"). At a review step that runs again at the merge, a request for changes on
work already on main passes that run (`rerunPassed`), as the copy's `settleRound` reads the rerun first.

- `KeepsMerge`: a task stands at its merge, or owes no rerun.
- `SettleKeepsMerge`: the round settled at a review step that runs again at the merge leaves its task `KeepsMerge`
  (`settleRound_keeps_merge`). `Faults/RoundRerunsDropped.lean` plants the order before 15:32Z and refutes it.
-/

namespace Workflow.MergeKept

open Workflow Workflow.C5Reach

/-- A task stands at its merge, or owes no rerun. -/
def KeepsMerge (u : Task) : Prop := standing u = Merging ∨ u.reruns = []

/-- `u` owes no rerun where it has the id `id`. -/
def FreeOf (id : String) (u : Task) : Prop := u.id = id → u.reruns = []

/-- No task of `l` with the id `id` owes a rerun. -/
def NoReruns (id : String) (l : List Task) : Prop := ∀ T ∈ l, FreeOf id T

theorem FreeOf.fields {id : String} {t u : Task} (h : FreeOf id t) (h1 : u.id = t.id) (h2 : u.reruns = t.reruns) :
    FreeOf id u := fun hu => h2.trans (h (h1.symm.trans hu))

theorem freeOf_default (id : String) : FreeOf id (default : Task) := fun _ => rfl

theorem NoReruns.getD {id : String} {l : List Task} (h : NoReruns id l) (i : Nat) : FreeOf id (l.getD i default) := by
  rw [List.getD_eq_getElem?_getD]
  cases hi : l[i]? with
  | none => exact freeOf_default id
  | some T => exact h T (List.mem_of_getElem? hi)

theorem NoReruns.set {id : String} {l : List Task} {i : Nat} {u : Task} (h : NoReruns id l) (hu : FreeOf id u) :
    NoReruns id (l.set i u) := by
  intro T hT
  rcases List.mem_or_eq_of_mem_set hT with hT | rfl
  · exact h T hT
  · exact hu

set_option hygiene false in
/-- Closes a `FreeOf` goal of a task the step helpers write. -/
macro "freeok" : tactic => `(tactic| first
  | assumption
  | exact FreeOf.fields (by assumption) rfl rfl
  | exact FreeOf.fields (NoReruns.getD (by assumption) _) rfl rfl
  | exact NoReruns.getD (by assumption) _)

set_option hygiene false in
/-- Closes a `NoReruns` goal on a list built from a `NoReruns` list by the step helpers. -/
macro "free_close" : tactic => `(tactic| (
  (try simp only [emit_tasks, tellEnded_tasks, mootOwed_tasks, owe_tasks, forget_tasks, remember_tasks,
    rememberHeld_tasks, mootAgentTask_tasks', putTask])
  repeat (first
    | assumption
    | (apply NoReruns.set (by assumption); freeok)
    | (apply NoReruns.set; freeok))))

variable {id : String}

theorem free_holdsStart {x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : NoReruns id x.s.tasks) (ht : FreeOf id t) : NoReruns id (holdsStart x t mb c reason n).2.s.tasks := by
  unfold holdsStart holdRetro awaitChildren
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals free_close

theorem free_waitAgent {x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : NoReruns id x.s.tasks) (ht : FreeOf id t) : NoReruns id (waitAgent x t step start since).s.tasks := by
  unfold waitAgent
  dsimp only [Id.run, pure, bind]
  simp only [emit_tasks, mootAgentTask_tasks', putTask]
  exact h.set (FreeOf.fields ht rfl rfl)

theorem free_takeMerge {x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : NoReruns id x.s.tasks) (ht : FreeOf id t) : NoReruns id (takeMerge x t step claim n).s.tasks := by
  unfold takeMerge
  dsimp only [Id.run, pure, bind]
  free_close

set_option backward.split false in
theorem free_enterReady {x : Stepping} {t : Task} {step : LineStep} {claim reason : String} {mb fromAgent : Bool}
    {c : Handoff} {n : Notice} {failed : FailedInput} (h : NoReruns id x.s.tasks) (ht : FreeOf id t) :
    NoReruns id (enterReady x t step claim mb c reason n fromAgent failed).s.tasks := by
  unfold enterReady
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals (try simp only [emit_tasks, tellEnded_tasks, mootOwed_tasks, owe_tasks, remember_tasks,
    mootAgentTask_tasks'])
  all_goals first
    | exact h
    | exact free_takeMerge (by (try simp only [mootOwed_tasks, mootAgentTask_tasks']); exact h) ht

theorem free_enter {x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : NoReruns id x.s.tasks) (ht : FreeOf id t) : NoReruns id (enter x t mb c reason n).s.tasks := by
  have h1 : NoReruns id (holdsStart (forgetRunningAgent x t.id) t mb c reason n).2.s.tasks :=
    free_holdsStart (by rw [forget_tasks]; exact h) ht
  unfold enter
  simp only []
  generalize holdsStart (forgetRunningAgent x t.id) t mb c reason n = q at h1 ⊢
  obtain ⟨b, st'⟩ := q
  cases b <;> dsimp only [Id.run, pure, bind] at h1 ⊢
  · simp only [Bool.false_eq_true, ↓reduceIte]
    repeat' split
    all_goals (try simp only [tellEnded_tasks, Rows.afterEntry_tasks])
    all_goals first
      | with_reducible exact h1
      | with_reducible exact free_waitAgent (by (try simp only [mootOwed_tasks]); exact h1) (NoReruns.getD h1 _)
      | with_reducible exact free_enterReady h1 (NoReruns.getD h1 _)
  · simp only [↓reduceIte]
    rw [rememberHeld_tasks]
    exact h1

theorem NoReruns.setAt {l : List Task} {i : Nat} {u : Task} (h : NoReruns id l) (hu : i < l.length → FreeOf id u) :
    NoReruns id (l.set i u) := by
  by_cases hi : i < l.length
  · exact h.set (hu hi)
  · rw [List.set_eq_of_length_le (Nat.le_of_not_gt hi)]
    exact h

theorem free_waitAttestation {st : Stepping} {ti : Nat} (h : NoReruns id st.s.tasks) :
    NoReruns id (waitAttestation st ti).s.tasks := by
  unfold waitAttestation
  dsimp only
  split
  · show NoReruns id ((forgetRunningAgent _ _).s.tasks.set ti _)
    rw [forget_tasks, mootOwed_tasks]
    exact h.set (FreeOf.fields (h.getD ti) rfl rfl)
  · exact h

/-- One failed input's return keeps every task of an id that owes no rerun free of reruns. Since S3's Go c2101c3a the
input's owe carries the return's review words (`reviewBody`), which write no task. -/
theorem free_returnInputStep {p : Stepping} {t : Task} {row : Row} {c : Handoff} {reviewBody : String} {i : String}
    (h : NoReruns id p.s.tasks) : NoReruns id (returnInputStep p t row c reviewBody i).s.tasks := by
  unfold returnInputStep
  dsimp only
  split
  · exact h
  · have hw : FreeOf id (returnedInput p.s i) := fun _ => rfl
    generalize returnedInput p.s i = mv at hw ⊢
    generalize hL : leftFrom p (p.s.tasks.getD (taskIndex p.s.tasks i).1 default)
      (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks i).1 default)) = L
    have hLt : L.s.tasks = p.s.tasks := by rw [← hL]; exact C5Reach.leftFrom_tasks _ _ _
    have h1 : NoReruns id (enter { L with s.tasks := putTask L.s.tasks (taskIndex p.s.tasks i).1 mv } mv true c ""
        default).s.tasks :=
      free_enter (by rw [hLt]; exact h.set hw) hw
    generalize enter { L with s.tasks := putTask L.s.tasks (taskIndex p.s.tasks i).1 mv } mv true c "" default
      = P at h1 ⊢
    obtain ⟨ws, hws⟩ := markAgentWait_eq
      { P with effects := (oweFailedFrom P.effects L.effects.length i (returnWhy p.s t row reviewBody i)) }
      L.effects.length i (returnWhy p.s t row reviewBody i)
    rw [hws]
    exact h1

/-- Since S3's Go c2101c3a `returnAttested` takes the return's `reason`, which a return that carries no report gives
each failed input as its review words. -/
theorem free_returnAttested {st : Stepping} {ti : Nat} {c : Handoff} {reason : String} (h : NoReruns id st.s.tasks) :
    NoReruns id (returnAttested st ti c reason).2.s.tasks := by
  by_cases hg : (!st.s.attests || implements (st.s.tasks.getD ti default) ||
      (attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).length == 0) = true
  · unfold Workflow.returnAttested
    simp only [Id.run_pure, hg, ↓reduceIte]
    exact h
  by_cases hf : (failedFor st ti).length == 0
  · unfold Workflow.returnAttested
    simp only [hg, Bool.false_eq_true, ↓reduceIte]
    simp only [failedFor] at hf
    simp only [hf, ↓reduceIte]
    exact h
  have hg' := Bool.of_not_eq_true hg
  simp only [Bool.or_eq_false_iff, Bool.not_eq_false', beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff] at hg'
  obtain ⟨⟨ha, himp⟩, hins⟩ := hg'
  have hf' : failedFor st ti ≠ [] := by
    intro hn; rw [hn] at hf; exact hf rfl
  rw [returnAttested_input_trace st ti c reason ha himp hins hf']
  rw [returnInputTrace_loop]
  refine forIn_keep (fun q : Stepping => NoReruns id q.s.tasks) ?_ fun _ _ p hp => free_returnInputStep hp
  unfold failedTells
  refine forIn_keep (fun q : Stepping => NoReruns id q.s.tasks) (free_waitAttestation h) fun _ _ p hp => ?_
  show NoReruns id (tellInputHead p _ _ _ _).s.tasks
  rw [(SettleFrame.same_tellInputHead _ _ _ _ _).1]
  exact hp

set_option backward.split false in
/-- A return keeps every task of an id that owes no rerun free of reruns: it writes each task it moves from the task it
read at that index (`returnInput`, `enter`). -/
theorem free_returnWork {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : NoReruns id st.s.tasks) :
    NoReruns id (returnWork st ti rt c reason n w).s.tasks := by
  have hr := free_returnAttested (ti := ti) (c := c) (reason := reason) h
  unfold returnWork
  dsimp only [Id.run, pure, bind]
  generalize hra : returnAttested st ti c reason = p at hr ⊢
  obtain ⟨returned, P⟩ := p
  dsimp only at hr ⊢
  cases returned
  · have hP : P = st := by
      have := returnAttested_false (c := c) (reason := reason) (st := st) (ti := ti) (by rw [hra])
      rw [hra] at this
      exact this
    subst hP
    simp only [Bool.false_eq_true, ↓reduceIte]
    repeat' split
    all_goals repeat' (first
      | with_reducible exact h
      | with_reducible refine free_enter ?_ (FreeOf.fields (h.getD ti) rfl rfl)
      | with_reducible refine NoReruns.setAt ?_ (fun _ => FreeOf.fields (h.getD ti) rfl rfl)
      | simp only [emit_tasks, putTask, C5Reach.leftFrom_tasks])
  · simp only [↓reduceIte]
    split <;> (try simp only [emit_tasks]) <;> exact hr

/-- Clearing the reruns of the task at `ti`, with the ids of the tasks distinct, leaves no task of its id owing one. -/
theorem noReruns_clear {l : List Task} {ti : Nat} (hN : (l.map (·.id)).Nodup) (hti : ti < l.length) :
    NoReruns (l.getD ti default).id (putTask l ti { l.getD ti default with reruns := [] }) := by
  intro T hT hid
  unfold putTask at hT
  obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hT
  have hj' : j < l.length := by rw [List.length_set] at hj; exact hj
  by_cases hji : ti = j
  · subst hji
    simp
  · rw [List.getElem_set_ne hji] at hid ⊢
    exfalso
    have hg : (l.getD ti default) = l[ti] := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hti, Option.getD_some]
    have hid2 : l[j].id = l[ti].id := hid.trans (congrArg Task.id hg)
    have hP := List.pairwise_iff_getElem.mp hN
    rcases Nat.lt_or_gt_of_ne hji with hlt | hlt
    · exact hP ti j (by simpa using hti) (by simpa using hj') hlt (by simpa using hid2.symm)
    · exact hP j ti (by simpa using hj') (by simpa using hti) hlt (by simpa using hid2)

/-- A task written back with only its reruns changed stands where it stood. -/
theorem standing_reruns (t : Task) (l : List Int64) : standing { t with reruns := l } = standing t := rfl

/-- A task written back with only its round changed stands where it stood. -/
theorem standing_round (t : Task) (r : Int64) : standing { t with round := r } = standing t := rfl

/-- LEGION 2026-12-18 15:32Z over the settle: the round settled at a review step that runs again at the task's merge
(`reviewRerun`) leaves the task at `ti` standing at its merge, or owing no rerun. The task ids are distinct (the
loader's contract, `TestLoadOnlyIncludesTasksOfTheCurrentGeneration`). -/
def SettleKeepsMerge
    (settle : Stepping → Nat → Row → String → Core.Time → Handoff → Notice → StepRecord → Stepping) : Prop :=
  ∀ st ti row by_ «at» c n w, (st.s.tasks.map (·.id)).Nodup → ti < st.s.tasks.length →
    reviewRerun (st.s.tasks.getD ti default) = true →
    KeepsMerge ((settle st ti row by_ «at» c n w).s.tasks.getD ti default)

/-- LEGION's Q2 over a return out of the merge: the return of the task at `ti` from a stepping with its reruns left
(`clearReruns`) leaves it owing no rerun. The task ids are distinct. -/
theorem returnWork_cleared (X : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String) (n : Notice)
    (w : StepRecord) (hNX : (X.s.tasks.map (·.id)).Nodup) (hl : ti < X.s.tasks.length) :
    ((returnWork (clearReruns X ti) ti rt c reason n w).s.tasks.getD ti default).reruns = [] := by
  have hC := noReruns_clear hNX hl
  have hNC : (ids (clearReruns X ti).s.tasks).Nodup := by rw [ids_clearReruns]; exact hNX
  have hlC : ti < (clearReruns X ti).s.tasks.length := by rw [clearReruns_length]; exact hl
  have hI := ids_returnWork (clearReruns X ti) ti rt c reason n w hNC hlC
  have hF := free_returnWork (ti := ti) (rt := rt) (c := c) (reason := reason) (n := n) (w := w)
    (show NoReruns (X.s.tasks.getD ti default).id (clearReruns X ti).s.tasks from hC)
  have hlO : ti < (returnWork (clearReruns X ti) ti rt c reason n w).s.tasks.length := by
    have := congrArg List.length hI
    simp only [ids, List.length_map] at this
    rw [this]; exact hlC
  apply hF _ (by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hlO, Option.getD_some]
    exact List.getElem_mem hlO)
  have hidO := congrArg (fun l => l.getD ti "") hI
  simp only [ids, List.getD_eq_getElem?_getD, List.getElem?_map, List.getElem?_eq_getElem hlO,
    List.getElem?_eq_getElem hlC, Option.map_some, Option.getD_some] at hidO
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hlO, Option.getD_some, hidO]
  show ((putTask X.s.tasks ti _)[ti]'hlC).id = _
  simp only [putTask, List.getElem_set_self]

/-- LEGION 2026-12-18 16:54Z, answer (a), over the settle's rejoin of an attester: a rejoin of a task at its merge that
owes a rerun leaves it standing at its merge or owing no rerun (a rejoin is a return out of the merge, LEGION's Q2). -/
def RejoinKeepsMerge (rejoin : Stepping → Nat → Stepping) : Prop :=
  ∀ st ti, standing (st.s.tasks.getD ti default) = Merging → (st.s.tasks.getD ti default).reruns ≠ [] →
    KeepsMerge ((rejoin st ti).s.tasks.getD ti default)

/-- The copy's rejoin drops the owed reruns with the rest of the task's return fields (and its open round, INFRA-6532
spec R7 revised 2026-12-19, which writes no task beyond it). -/
theorem rejoinAttester_keeps_merge : RejoinKeepsMerge rejoinAttester := by
  intro st ti hstand _
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · exact Or.inl hstand
  · split
    all_goals
      simp only [emit_tasks, clearRejoinedRound_eq, mootOwed_tasks, putTask]
      rcases Nat.lt_or_ge ti st.s.tasks.length with hi | hi
      · right
        rw [List.getD_eq_getElem?_getD, List.getElem?_set_self (by simpa using hi), Option.getD_some]
      · rw [List.set_eq_of_length_le (by simpa using hi)]
        exact Or.inl hstand

set_option maxHeartbeats 4000000 in
set_option backward.split false in
/-- The copy's settle keeps a task at its merge while a rerun is owed: an approval, or at the reviewer's completion a
request for changes on work already on main, passes the rerun (`rerunPassed`, which keeps the task's place, or, where it
passes the last rerun of a task whose own pull request merged to main, takes that merge and leaves the task owing no
rerun, CoreDeletions-2's bc1627a4), and at another fact such a request only tells (`tellRejection`); a request for
changes that returns the task drops its reruns first (`clearReruns`); every other round writes at most the task's round
(`roundOpens`, INFRA-6532 spec R7 revised 2026-12-19), which keeps where it stands. -/
theorem settleRound_keeps_merge : SettleKeepsMerge settleRound := by
  intro st ti row by_ at_ c n w hN hti hrr
  have hstand : standing (st.s.tasks.getD ti default) = Merging := by
    unfold reviewRerun at hrr
    simp only [Bool.and_eq_true, beq_iff_eq] at hrr
    exact hrr.1
  have keep : ∀ X : Stepping, X.s.tasks = st.s.tasks → KeepsMerge (X.s.tasks.getD ti default) :=
    fun X hX => by rw [hX]; exact Or.inl hstand
  have keepP : ∀ (X : Stepping) (place : Int64), X.s.tasks = st.s.tasks →
      KeepsMerge ((rerunPassed X ti place w).s.tasks.getD ti default) := by
    intro X place hX
    rcases Rows.rerunPassed_tasks X ti place w with e | e | ⟨ht, hlt, e⟩
    · rw [e, hX]; exact Or.inl hstand
    · have hti' : ti < X.s.tasks.length := by rw [hX]; exact hti
      rw [e, putTask, SettleFrame.getD_set_self hti']
      -- Since 08819779 the passed task may also drop its reruns' reason (`Rows.passedRerun`), which `standing` reads not.
      exact Or.inl ((show standing (Rows.passedRerun X ti) = standing (X.s.tasks.getD ti default) from rfl).trans
        (by rw [hX]; exact hstand))
    · rw [e]
      exact Or.inr (Rows.reruns_take ht hlt _)
  have hrej := (rejectedAttestation_shape st (st.s.tasks.getD ti default) row).1
  have happ := (approveAttestation_shape st (st.s.tasks.getD ti default) row).1
  have hrt : (rejectedAttestation st (st.s.tasks.getD ti default) row).2.s.tasks = st.s.tasks := by rw [hrej.2]
  have hat : (approveAttestation st (st.s.tasks.getD ti default) row).2.s.tasks = st.s.tasks := by rw [happ.2]
  have keepO : ∀ (Y : Stepping) (b : String), Y.s.tasks = st.s.tasks →
      KeepsMerge ((roundOpens Y ti b).s.tasks.getD ti default) := by
    intro Y b hY
    obtain ⟨y, hy⟩ := (roundOpens_tasks Y ti b).getD ti
    rw [hy, hY]
    exact Or.inl ((standing_round _ _).trans hstand)
  -- Since S3's Go c2101c3a a rejection carries no handoff where the reviewer's row holds neither commit nor record
  -- (`review.go:429-432`), so the return is read for any handoff.
  have back : ∀ (X : Stepping) (rt : Int64) (c' : Handoff) (reason : String), X.s.tasks = st.s.tasks →
      KeepsMerge ((returnWork (clearReruns X ti) ti rt c' reason n w).s.tasks.getD ti default) :=
    fun X rt c' reason hX => Or.inr (returnWork_cleared X ti rt c' reason n w (by rw [hX]; exact hN)
      (by rw [hX]; exact hti))
  -- Since main's a9cc8390 the attester whose input is held for a verifying then waits for it (`waitVerifying`), which
  -- writes its wait alone.
  have backV : ∀ (X : Stepping) (rt : Int64) (c' : Handoff) (reason : String), X.s.tasks = st.s.tasks →
      KeepsMerge ((waitVerifying (returnWork (clearReruns X ti) ti rt c' reason n w) ti).s.tasks.getD ti default) := by
    intro X rt c' reason hX
    have hb := returnWork_cleared X ti rt c' reason n w (by rw [hX]; exact hN) (by rw [hX]; exact hti)
    generalize returnWork (clearReruns X ti) ti rt c' reason n w = Y at hb ⊢
    right
    unfold waitVerifying
    split
    · exact hb
    · show ((putTask Y.s.tasks ti { Y.s.tasks.getD ti default with wait := WaitVerifying }).getD ti default).reruns = []
      unfold putTask
      rcases Nat.lt_or_ge ti Y.s.tasks.length with hi | hi
      · rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hi, Option.getD_some]
        exact hb
      · rw [List.set_eq_of_length_le hi]
        exact hb
  unfold settleRound
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals first
    | with_reducible exact keep _ (tellRejection_tasks _ _ _ _ _)
    | with_reducible exact keepP _ _ (tellRejection_tasks _ _ _ _ _)
    | with_reducible exact keepP _ _ rfl
    | with_reducible exact back _ _ _ _ hrt
    | with_reducible exact backV _ _ _ _ hrt
    | (with_reducible refine keepO _ _ ?_; rw [tellRejection_tasks, hrt]; done)
    | (with_reducible refine keepO _ _ ?_; rw [tellStuck_tasks]; done)
    | (with_reducible refine keepO _ _ ?_; rw [hat]; done)
    | (with_reducible refine keepO _ _ ?_; rfl)
    -- A branch where the review step does not run again at the merge contradicts `hrr`.
    | exact absurd hrr (by assumption)
    | (rename_i h; exfalso; simp only [hrr, Bool.not_true, Bool.false_eq_true, not_true_eq_false] at h)

/-- LEGION 2026-12-18 16:27Z (decision (b)) over an entry: an entry (`enterReady`) of a task at its merge that owes a
rerun, from a held start or not, leaves the task standing at its merge: it takes no merge already made until every owed
rerun passed. The task stands in the list at its id's index (`taskIndex`), and the ids are distinct. -/
def EntryKeepsMerge (entry : Stepping → Task → LineStep → String → Bool → Handoff → String → Notice → Bool →
    FailedInput → Stepping) : Prop :=
  ∀ st t step claim mb c reason n fromAgent failed,
    (taskIndex st.s.tasks t.id).2 = true → st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default = t →
    standing t = Merging → t.reruns ≠ [] →
    KeepsMerge ((entry st t step claim mb c reason n fromAgent failed).s.tasks.getD (taskIndex st.s.tasks t.id).1
      default)

set_option maxHeartbeats 1000000 in
/-- An entry of a task that owes a rerun takes no merge (`takesMergeNow` reads the task's reruns), so it writes no
task. -/
theorem enterReady_tasks_rerun (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) (fromAgent : Bool) (failed : FailedInput) (h : t.reruns.isEmpty = false) :
    (enterReady st t step claim mb c reason n fromAgent failed).s.tasks = st.s.tasks := by
  have hno : ∀ s : State, takesMergeNow s t = false := fun s => by simp [takesMergeNow, h]
  unfold enterReady
  simp only [Rows.id_pure, Rows.id_run, hno, Bool.and_false,
    Bool.false_eq_true, ↓reduceIte, Rows.ite_id_s_tasks, ite_self, emit_tasks, tellEnded_tasks,
    owe_tasks, Rows.rememberRunningAgent_tasks, mootOwed_tasks, Rows.mootAgentTask_tasks]

/-- The copy's entry keeps a task that owes a rerun at its merge (decision (b), `takesMergeNow`). -/
theorem enterReady_keeps_merge : EntryKeepsMerge enterReady := by
  intro st t step claim mb c reason n fromAgent failed _ ht hstand hre
  have hno : t.reruns.isEmpty = false := by
    cases hr : t.reruns with
    | nil => exact absurd hr hre
    | cons _ _ => rfl
  rw [enterReady_tasks_rerun st t step claim mb c reason n fromAgent failed hno, ht]
  exact Or.inl hstand

/-- info: 'Workflow.MergeKept.FreeOf.fields' does not depend on any axioms -/
#guard_msgs in #print axioms FreeOf.fields
/-- info: 'Workflow.MergeKept.freeOf_default' does not depend on any axioms -/
#guard_msgs in #print axioms freeOf_default
/-- info: 'Workflow.MergeKept.NoReruns.getD' depends on axioms: [propext] -/
#guard_msgs in #print axioms NoReruns.getD
/-- info: 'Workflow.MergeKept.NoReruns.set' depends on axioms: [propext] -/
#guard_msgs in #print axioms NoReruns.set
/-- info: 'Workflow.MergeKept.free_holdsStart' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms free_holdsStart
/-- info: 'Workflow.MergeKept.free_waitAgent' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms free_waitAgent
/-- info: 'Workflow.MergeKept.free_takeMerge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms free_takeMerge
/-- info: 'Workflow.MergeKept.free_enterReady' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms free_enterReady
/-- info: 'Workflow.MergeKept.free_enter' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms free_enter
/-- info: 'Workflow.MergeKept.NoReruns.setAt' depends on axioms: [propext] -/
#guard_msgs in #print axioms NoReruns.setAt
/-- info: 'Workflow.MergeKept.free_waitAttestation' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms free_waitAttestation
/-- info: 'Workflow.MergeKept.free_returnInputStep' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms free_returnInputStep
/-- info: 'Workflow.MergeKept.free_returnAttested' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms free_returnAttested
/-- info: 'Workflow.MergeKept.free_returnWork' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms free_returnWork
/-- info: 'Workflow.MergeKept.noReruns_clear' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms noReruns_clear
/-- info: 'Workflow.MergeKept.standing_reruns' depends on axioms: [propext] -/
#guard_msgs in #print axioms standing_reruns
/-- info: 'Workflow.MergeKept.standing_round' depends on axioms: [propext] -/
#guard_msgs in #print axioms standing_round
/-- info: 'Workflow.MergeKept.settleRound_keeps_merge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleRound_keeps_merge
/-- info: 'Workflow.MergeKept.enterReady_tasks_rerun' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enterReady_tasks_rerun
/-- info: 'Workflow.MergeKept.enterReady_keeps_merge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enterReady_keeps_merge
/-- info: 'Workflow.MergeKept.returnWork_cleared' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnWork_cleared
/-- info: 'Workflow.MergeKept.rejoinAttester_keeps_merge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejoinAttester_keeps_merge

end Workflow.MergeKept
