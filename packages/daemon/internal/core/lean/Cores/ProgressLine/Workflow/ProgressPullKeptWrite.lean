import Cores.ProgressLine.Workflow.ProgressPullKeptEngine
import Cores.ProgressLine.Workflow.ProgressWrites

namespace ProgressLine
open _root_.Workflow

/-!
# `MergerKept` over every engine write (INFRA-6532)

`write_mergerKept`: every engine write (`EngineWrite`, `Fact.lean`) from a state that keeps `PullKept`, with distinct
task ids, to one whose lines name their merges (`MergeRoles`, the loader's contract `PullLoaded` reads after each write)
keeps `MergerKept`. A write keeps the pull request's state, the tasks that run at a merge and the completions of their
merger's rows, or writes the row of the task a move enters afresh (`clearHandoff`), or leaves no task running at a merge
(the end of every task, a new generation, a first start, a join's start at place 1), or reads rows the record held
(`rowWrite`, `replan`, `readmitCarried`, `startRun`, a sign-off taken: a sublist or a copy of the input's rows), or
clears every row's completion (`treeClear`), or writes a pull request the record holds where a task runs at its merge
(`gitHub`: `GitHubKeepsOwn`); the review handler and the round's settle are the walk (`KeepsPQ`,
`ProgressPullKeptEngine.lean`).
-/

namespace Workflow

open DoneOnly PassedNoMerge Progress PullKeptWalk

namespace PullKeptWrite

/-! ## Rows -/

theorem rowOf_mem : ∀ {l : List Row} {task : String} {p : Int64} {role : String},
    (rowOf l task p role).2 = true → (rowOf l task p role).1 ∈ l
  | [], _, _, _, h => by simp [rowOf] at h
  | x :: l, task, p, role, h => by
    rw [rowOf_cons] at h ⊢
    split at h
    · rename_i hc
      rw [ite_eq_left hc]
      exact List.mem_cons_self
    · rename_i hc
      rw [ite_eq_right hc]
      exact List.mem_cons_of_mem _ (rowOf_mem h)

/-- A completed row read of rows each of which stands, with its key and its completion, among sorted rows: the same
completion there. -/
theorem completed_of_sub {rows rows' : List Row} (hs : Heads.RowsSorted rows)
    (hsub : ∀ w ∈ rows', ∃ v ∈ rows, v.task = w.task ∧ v.place = w.place ∧ v.role = w.role ∧ v.completed = w.completed)
    {task : String} {p : Int64} {role : String} (h : (rowAt rows' task p role).completed ≠ 0) :
    (rowAt rows task p role).completed ≠ 0 := by
  cases hf : (rowOf rows' task p role).2
  · exact absurd (rowAt_completed_of_not_found hf) h
  · rw [rowAt_of_found hf] at h
    obtain ⟨v, hv, h1, h2, h3, h4⟩ := hsub _ (rowOf_mem hf)
    obtain ⟨k1, k2, k3⟩ := rowOf_key hf
    have hu := Heads.rowOf_unique hs hv
    rw [h1, h2, h3, k1, k2, k3] at hu
    rw [rowAt_of_found (by rw [hu]), hu, h4]
    exact h

theorem sub_of_mem {rows rows' : List Row} (h : ∀ w ∈ rows', w ∈ rows) :
    ∀ w ∈ rows', ∃ v ∈ rows, v.task = w.task ∧ v.place = w.place ∧ v.role = w.role ∧ v.completed = w.completed :=
  fun w hw => ⟨w, h w hw, rfl, rfl, rfl, rfl⟩

/-- No row of a list holds a key: `rowOf` finds none. -/
theorem rowOf_none_of {task : String} {p : Int64} {role : String} : ∀ {l : List Row},
    (∀ w ∈ l, (w.task == task && w.place == p && w.role == role) = false) → (rowOf l task p role).2 = false
  | [], _ => rfl
  | x :: l, h => by
    rw [rowOf_cons, ite_eq_right (by rw [h x List.mem_cons_self]; decide)]
    exact rowOf_none_of fun w hw => h w (List.mem_cons_of_mem _ hw)

/-- The rows a filter leaves of no key hold no row of a key it drops. -/
theorem rowAt_filterOut_completed (rows : List Row) (task : String) (p : Int64) (role : String) :
    (rowAt (rows.filter fun w => !(w.task == task && w.place == p && w.role == role)) task p role).completed = 0 := by
  apply rowAt_completed_of_not_found
  refine rowOf_none_of fun w hw => ?_
  have h := (List.mem_filter.1 hw).2
  revert h
  generalize (w.task == task && w.place == p && w.role == role) = b
  cases b <;> decide

/-- A fresh row of no completion leaves its key with none. -/
theorem rowAt_putFresh_self {rows : List Row} {w : Row} (hw : w.completed = 0) :
    (rowAt (putFresh rows w) w.task w.place w.role).completed = 0 := by
  unfold putFresh
  split
  · exact rowAt_filterOut_completed rows w.task w.place w.role
  · rcases rowAt_putRow_cases (rows.filter fun r => !(r.task == w.task && r.place == w.place && r.role == w.role))
      w w.task w.place w.role with h | h
    · rw [h]; exact hw
    · rw [h]; exact rowAt_filterOut_completed rows w.task w.place w.role

/-- A fresh row of no completion completes no key: every completion of the rows it leaves is one of the rows'. -/
theorem completed_putFresh {rows : List Row} {w : Row} (hs : Heads.RowsSorted rows) (hw : w.completed = 0)
    {task : String} {p : Int64} {role : String} (h : (rowAt (putFresh rows w) task p role).completed ≠ 0) :
    (rowAt rows task p role).completed ≠ 0 := by
  have hsub : ∀ x ∈ rows.filter (fun r => !(r.task == w.task && r.place == w.place && r.role == w.role)),
      x ∈ rows := fun x hx => (List.mem_filter.1 hx).1
  unfold putFresh at h
  split at h
  · exact completed_of_sub hs (sub_of_mem hsub) h
  · rcases rowAt_putRow_cases _ w task p role with he | he
    · rw [he] at h; exact absurd hw h
    · rw [he] at h; exact completed_of_sub hs (sub_of_mem hsub) h

/-- Rows each of which clears its completion complete no key. -/
theorem rowAt_cleared {rows : List Row} (h : ClearedRows rows) (task : String) (p : Int64) (role : String) :
    (rowAt rows task p role).completed = 0 := by
  cases hf : (rowOf rows task p role).2
  · exact rowAt_completed_of_not_found hf
  · rw [rowAt_of_found hf]
    exact (h _ (rowOf_mem hf)).2.2.2.2.2.2.2.2.2.2

/-! ## The clear of a handoff -/

theorem clearHandoff_tasks (s : State) (i : Nat) : (clearHandoff s i).tasks = s.tasks := by
  unfold clearHandoff
  dsimp only
  split
  · rfl
  · split <;> rfl

theorem clearHandoff_pullRequest (s : State) (i : Nat) : (clearHandoff s i).pullRequest = s.pullRequest := by
  unfold clearHandoff
  dsimp only
  split
  · rfl
  · split <;> rfl

/-- The clear of a handoff completes no key: it writes the step's row afresh, of no completion. -/
theorem clearHandoff_rows {s : State} {i : Nat} (hs : Heads.RowsSorted s.rows) {task : String} {p : Int64}
    {role : String} (h : (rowAt (clearHandoff s i).rows task p role).completed ≠ 0) :
    (rowAt s.rows task p role).completed ≠ 0 := by
  unfold clearHandoff at h
  dsimp only at h
  split at h
  · exact h
  · split at h
    · exact h
    · exact completed_putFresh hs rfl h

/-- A completed row is held (`handoffHeld`). -/
theorem handoffHeld_of_completed {r : Row} (h : r.completed ≠ 0) : handoffHeld r = true := by
  have hb : (r.completed != 0) = true := by simp [h]
  unfold handoffHeld
  simp [hb]

/-- The clear of the handoff of a task at a step of a working role leaves that step's row with no completion. -/
theorem clearHandoff_self {s : State} {i : Nat} (h1 : (stepAt (taskAt s i) (taskAt s i).«at»).1.role ≠ "")
    (h2 : (stepAt (taskAt s i) (taskAt s i).«at»).1.role ≠ Architect) :
    (rowAt (clearHandoff s i).rows (taskAt s i).id (taskAt s i).«at»
      (stepAt (taskAt s i) (taskAt s i).«at»).1.role).completed = 0 := by
  unfold clearHandoff
  dsimp only
  have hc : ((stepAt (taskAt s i) (taskAt s i).«at»).1.role == "" ||
      (stepAt (taskAt s i) (taskAt s i).«at»).1.role == Architect) = false := by
    simp only [Bool.or_eq_false_iff, beq_eq_false_iff_ne, ne_eq]
    exact ⟨h1, h2⟩
  rw [hc]
  simp only [Bool.false_eq_true, ↓reduceIte]
  split
  · rename_i hh
    by_cases hc0 : (rowAt s.rows (taskAt s i).id (taskAt s i).«at»
        (stepAt (taskAt s i) (taskAt s i).«at»).1.role).completed = 0
    · exact hc0
    · exfalso
      have hheld := handoffHeld_of_completed hc0
      rw [hheld] at hh
      exact absurd hh (by decide)
  · exact rowAt_putFresh_self rfl

/-! ## Tasks -/

/-- A task at place 0 stands at no merge. -/
theorem phaseAt_zero {t : Task} (h : t.«at» = 0) : phaseAt t ≠ Merging := by
  unfold phaseAt
  rw [h, Progress.Writes.stepAt_zero]
  decide

/-- A task at place 1 stands at its line's first step, which is no merge where the line does not start with one. -/
theorem phaseAt_one {t : Task} (hl : (t.line.getD 0 default).phase ≠ Merging) (h : t.«at» = 1) :
    phaseAt t ≠ Merging := by
  unfold phaseAt stepAt
  rw [h]
  split
  · decide
  · exact hl

/-- A task whose step at its place is a merge steps there. -/
theorem stepAt_ok_of_merging {t : Task} (h : phaseAt t = Merging) : (stepAt t t.«at»).2 = true :=
  _root_.ProgressLine.Workflow.stepAt_ok_of_merging h

theorem mergerKept_congr {s s' : State} (ht : s.tasks = s'.tasks) (hr : s.rows = s'.rows)
    (hp : s.pullRequest.state = s'.pullRequest.state) (h : MergerKept s') : MergerKept s := by
  intro u hu hd
  rw [hp]
  rw [ht] at hu
  refine h u hu ⟨hd.1, hd.2.1, ?_⟩
  have h3 := hd.2.2
  change (rowAt s.rows u.id u.«at» Merger).completed ≠ 0 at h3
  rw [hr] at h3
  exact h3

/-- `MergerKept` of a write that keeps the pull request's state, each task it holds running at a merge of a task of the
input with its id, place, state and line, and the completions of the merger's rows at the input's. -/
theorem mk_of {s s' : State} (hK : MergerKept s) (hp : s'.pullRequest.state = s.pullRequest.state)
    (hrows : ∀ task p, (rowAt s'.rows task p Merger).completed ≠ 0 → (rowAt s.rows task p Merger).completed ≠ 0)
    (ht : ∀ u ∈ s'.tasks, u.state = TaskRunning → phaseAt u = Merging →
      ∃ v ∈ s.tasks, v.id = u.id ∧ v.«at» = u.«at» ∧ v.state = u.state ∧ v.line = u.line) : MergerKept s' := by
  rintro u hu ⟨h1, h2, h3⟩
  obtain ⟨v, hv, e1, e2, e3, e4⟩ := ht u hu h1 h2
  rw [hp]
  refine hK v hv ⟨e3.trans h1, (PullKeptReport.phaseAt_congr e2 e4).trans h2, ?_⟩
  change (rowAt s.rows v.id v.«at» Merger).completed ≠ 0
  rw [e1, e2]
  exact hrows _ _ h3

/-- The tasks of a write of one task with the id, place, state and line of the task there. -/
theorem tasks_withTask_same {s : State} {i : Nat} {T : Task}
    (hT : T.id = (taskAt s i).id ∧ T.«at» = (taskAt s i).«at» ∧ T.state = (taskAt s i).state ∧
      T.line = (taskAt s i).line) :
    ∀ u ∈ (withTask s i T).tasks, u.state = TaskRunning → phaseAt u = Merging →
      ∃ v ∈ s.tasks, v.id = u.id ∧ v.«at» = u.«at» ∧ v.state = u.state ∧ v.line = u.line := by
  intro u hu hr _
  rcases List.mem_or_eq_of_mem_set hu with hu | rfl
  · exact ⟨u, hu, rfl, rfl, rfl, rfl⟩
  · rcases Heads.getD_mem_or (l := s.tasks) i with hm | hm
    · exact ⟨_, hm, hT.1.symm, hT.2.1.symm, hT.2.2.1.symm, hT.2.2.2.symm⟩
    · exfalso
      rw [hT.2.2.1] at hr
      unfold taskAt at hr
      rw [hm] at hr
      exact absurd hr (by decide)

/-- Tasks each of a task of the input index by index, with its id, place, state and line. -/
theorem tasks_pointwise {l l' : List Task} (hlen : l'.length = l.length)
    (hk : ∀ k, k < l.length → (l'.getD k default).id = (l.getD k default).id ∧
      (l'.getD k default).«at» = (l.getD k default).«at» ∧ (l'.getD k default).state = (l.getD k default).state ∧
      (l'.getD k default).line = (l.getD k default).line) :
    ∀ u ∈ l', u.state = TaskRunning → phaseAt u = Merging →
      ∃ v ∈ l, v.id = u.id ∧ v.«at» = u.«at» ∧ v.state = u.state ∧ v.line = u.line := by
  intro u hu _ _
  obtain ⟨k, hk', rfl⟩ := List.mem_iff_getElem.1 hu
  have hks : k < l.length := hlen ▸ hk'
  obtain ⟨e1, e2, e3, e4⟩ := hk k hks
  have hg : l'.getD k default = l'[k] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk', Option.getD_some]
  rw [hg] at e1 e2 e3 e4
  exact ⟨l.getD k default, Rows.getD_mem hks, e1.symm, e2.symm, e3.symm, e4.symm⟩

/-- A merge a task stands at is the merger's step. -/
theorem role_of_merging {t : Task} (hM : ∀ st ∈ t.line, st.phase = Merging → st.role = Merger ∧ st.attests = false)
    (hN : t.line.length < 2 ^ 62) (h : phaseAt t = Merging) : (stepAt t t.«at»).1.role = Merger :=
  (hM _ (Heads.stepAt_mem hN (stepAt_ok_of_merging h)) h).1

/-! ## A version of the plan -/

/-- A version keeps a started task's place within its line where the line changes, so the task stands at the step it
stood at, or at no step. -/
theorem replan_phase {t u : Task} (heq : u = { t with line := u.line }) (hpre : t.line <+: u.line)
    (hN : u.line.length < 2 ^ 62) (hle : u.line ≠ t.line → t.«at» ≤ Int64.ofNat t.line.length)
    (h : phaseAt u = Merging) : phaseAt t = Merging := by
  have hat : u.«at» = t.«at» := by rw [heq]
  by_cases hok : (stepAt t t.«at»).2 = true
  · rw [← h]
    unfold phaseAt
    rw [hat, Progress.Writes.stepAt_prefix hpre hN hok]
  · exfalso
    by_cases hl : u.line = t.line
    · have he : stepAt u u.«at» = stepAt t t.«at» := by rw [hat]; exact Progress.Writes.stepAt_line hl _
      exact hok (he ▸ stepAt_ok_of_merging h)
    · have hle' := hle hl
      have hcond : (t.«at» < 1 || t.«at» > Int64.ofNat t.line.length) = true := by
        unfold stepAt at hok
        by_cases hcn : (t.«at» < 1 || t.«at» > Int64.ofNat t.line.length) = true
        · exact hcn
        · rw [ite_eq_right hcn] at hok
          exact absurd rfl hok
      have hlt : t.«at» < 1 := by
        simp only [Bool.or_eq_true, decide_eq_true_eq] at hcond
        rcases hcond with h1 | h1
        · exact h1
        · exact absurd hle' (Int64.not_le.2 h1)
      have hu0 : stepAt u u.«at» = (default, false) := by
        unfold stepAt
        rw [ite_eq_left (by simp [hat, hlt])]
      unfold phaseAt at h
      rw [hu0] at h
      exact absurd h (by decide)

/-! ## Every engine write -/

set_option maxHeartbeats 800000 in
/-- **Every engine write keeps `MergerKept`**, from a state that keeps `PullKept` with distinct task ids, to one whose
lines name their merges. -/
theorem write_mergerKept {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R)
    (hK : PullKept s) (hN : (s.tasks.map (·.id)).Nodup) (hM' : MergeRoles s') : MergerKept s' := by
  have hsame : ∀ {s'' : State}, s''.tasks = s.tasks → s''.rows = s.rows →
      s''.pullRequest.state = s.pullRequest.state → MergerKept s'' := fun ht hr hp =>
    mk_of hK.merger hp (fun _ _ h => by rw [hr] at h; exact h) (fun u hu _ _ => ⟨u, ht ▸ hu, rfl, rfl, rfl, rfl⟩)
  have hwith : ∀ {i : Nat} {T : Task}, T.id = (taskAt s i).id → T.«at» = (taskAt s i).«at» →
      T.state = (taskAt s i).state → T.line = (taskAt s i).line → MergerKept (withTask s i T) :=
    fun h1 h2 h3 h4 => mk_of hK.merger rfl (fun _ _ h => h) (tasks_withTask_same ⟨h1, h2, h3, h4⟩)
  have hfresh : ∀ {rows : List Row}, (∀ task p,
      (rowAt rows task p Merger).completed ≠ 0 → (rowAt s.rows task p Merger).completed ≠ 0) →
      MergerKept { s with rows } := fun hr =>
    mk_of hK.merger rfl hr (fun u hu _ _ => ⟨u, hu, rfl, rfl, rfl, rfl⟩)
  have hnone : ∀ {s'' : State}, (∀ u ∈ s''.tasks, u.state = TaskRunning → phaseAt u ≠ Merging) → MergerKept s'' :=
    fun h u hu hd => absurd hd.2.1 (h u hu hd.1)
  cases hw with
  | readAnswer i inputs => exact hwith rfl rfl rfl rfl
  | joinAnswer i head inputs blocked => exact hwith rfl rfl rfl rfl
  | startRun r run rows =>
    have hrows : StartRows s r rows := by assumption
    refine mk_of hK.merger rfl (fun task p h => ?_) (fun u hu _ _ => ⟨u, hu, rfl, rfl, rfl, rfl⟩)
    have hsub : ∀ x ∈ withoutSignOffAt s r.task r.place, x ∈ s.rows := fun x hx => (List.mem_filter.1 hx).1
    rcases hrows with rfl | ⟨-, -, c, rh, rv, rfl⟩
    · exact completed_of_sub hK.sorted (sub_of_mem hsub) h
    · exact completed_of_sub hK.sorted (sub_of_mem hsub) (completed_putFresh
        (List.Pairwise.sublist List.filter_sublist hK.sorted) rfl h)
  | retroStart r run => exact hsame rfl rfl rfl
  | retroRestart r run => exact hsame rfl rfl rfl
  | runEnd r => exact hsame rfl rfl rfl
  | gitHub s' hB hW hO =>
    obtain ⟨-, hrows, hlen, htk, -⟩ := hW
    have hT := tasks_pointwise (l := s.tasks) (l' := s'.tasks) hlen fun k hk => by
      obtain ⟨he, -⟩ := htk k hk
      change s'.tasks.getD k default = _ at he
      rw [he]
      exact ⟨rfl, rfl, rfl, rfl⟩
    rintro u hu ⟨h1, h2, h3⟩
    obtain ⟨v, hv, e1, e2, e3, e4⟩ := hT u hu h1 h2
    have hv' : MergerDone s v := by
      refine ⟨e3.trans h1, (PullKeptReport.phaseAt_congr e2 e4).trans h2, ?_⟩
      change (rowAt s.rows v.id v.«at» Merger).completed ≠ 0
      have hc := congrArg Row.completed (hrows u.id u.«at» Merger)
      change (rowAt s'.rows u.id u.«at» Merger).completed ≠ 0 at h3
      rw [hc] at h3
      rw [e1, e2]
      exact h3
    exact hO.2 ⟨v, hv, hv'.1, hv'.2.1⟩ (hK.merger v hv hv')
  | snapshot ra => exact hsame rfl rfl rfl
  | ancestry tasks hA =>
    refine mk_of hK.merger rfl (fun _ _ h => h) (tasks_pointwise hA.1 fun k hk => ?_)
    have h2 := hA.2 k (by rw [hA.1]; exact hk)
    dsimp only at h2
    rw [h2.1]
    exact ⟨rfl, rfl, rfl, rfl⟩
  | engineMove i t merger ra hi heq =>
    have hl : t.line = (taskAt s i).line := by rw [heq]
    have hroles := hK.roles _ (Rows.getD_mem hi)
    refine mergerKept_congr (s' := moveWrite s i t merger) rfl rfl rfl ?_
    have hS : ∀ S : State, S.tasks = (withTask s i t).tasks → S.rows = s.rows →
        S.pullRequest = s.pullRequest → MergerKept (if t.state = TaskRunning ∧ (stepAt t t.«at»).2 = true then
          clearHandoff S i else S) := by
      intro S hSt hSr hSp
      have hti : taskAt S i = t := by
        unfold taskAt
        rw [hSt]
        show (s.tasks.set i t).getD i default = t
        simp [List.getD_eq_getElem?_getD, hi]
      split
      · intro u hu ⟨h1, h2, h3⟩
        rw [clearHandoff_pullRequest, hSp]
        rw [clearHandoff_tasks, hSt] at hu
        rcases List.mem_or_eq_of_mem_set hu with hu | rfl
        · refine hK.merger u hu ⟨h1, h2, ?_⟩
          have h3' := clearHandoff_rows (hSr ▸ hK.sorted) h3
          rw [hSr] at h3'
          exact h3'
        · have hrole := role_of_merging (hl ▸ hroles.1) (hl ▸ hroles.2.2) h2
          have h0 := clearHandoff_self (s := S) (i := i) (by rw [hti, hrole]; decide) (by rw [hti, hrole]; decide)
          rw [hti, hrole] at h0
          exact (h3 h0).elim
      · rename_i hc
        intro u hu ⟨h1, h2, h3⟩
        rw [hSp]
        rw [hSt] at hu
        rcases List.mem_or_eq_of_mem_set hu with hu | rfl
        · refine hK.merger u hu ⟨h1, h2, ?_⟩
          change (rowAt S.rows u.id u.«at» Merger).completed ≠ 0 at h3
          rw [hSr] at h3
          exact h3
        · exact (hc ⟨h1, stepAt_ok_of_merging h2⟩).elim
    unfold moveWrite
    dsimp only
    exact hS _ (by split <;> rfl) (by split <;> rfl) (by split <;> rfl)
  | wanted => exact hsame rfl rfl rfl
  | endTasks ts leave hlen hts =>
    refine hnone fun u hu hr => absurd hr ?_
    obtain ⟨k, hk, rfl⟩ := List.mem_iff_getElem.1 hu
    have hg : ts.getD k default = ts[k] := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some]
    rw [← hg, hts k (hlen ▸ hk)]
    dsimp only
    split <;> decide
  | reviewHandler at_ v => exact PullKeptEngine.reviewHandler_mergerKept s at_ v hK hN
  | roundSettle at_ task before said answered =>
    exact PullKeptEngine.roundSettle_mergerKept s at_ task before said answered hK hN
  | moved m => exact hsame rfl rfl rfl
  | closeHeldWrite held => exact hsame rfl rfl rfl
  | tell m => exact hsame rfl rfl rfl
  | waitAttest i ra => exact mergerKept_congr rfl rfl rfl (hwith rfl rfl rfl rfl)
  | passHead i head passed => exact hwith rfl rfl rfl rfl
  | joinAgain i => exact hwith rfl rfl rfl rfl
  | readyJoin i =>
    rintro u hu ⟨h1, h2, h3⟩
    have hu' : u ∈ (joinStart s i).tasks := hu
    unfold joinStart at hu h3 ⊢
    rw [clearHandoff_pullRequest]
    rw [clearHandoff_tasks] at hu
    rcases List.mem_or_eq_of_mem_set hu with hu | rfl
    · exact hK.merger u hu ⟨h1, h2, clearHandoff_rows (s := withTask s i _) hK.sorted h3⟩
    · exact absurd h2 (phaseAt_one (hM' _ hu').2.1 rfl)
  | runStarted tasks hatt hlen htk hst =>
    refine hnone fun u hu hr => ?_
    obtain ⟨k, hk, rfl⟩ := List.mem_iff_getElem.1 hu
    have hks : k < s.tasks.length := hlen ▸ hk
    have hg : tasks.getD k default = tasks[k] := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some]
    have he := (htk k hks).1
    rw [hg] at he
    rcases hst _ (Rows.getD_mem hks) with hU | ⟨h1, -⟩
    · exact phaseAt_zero (by rw [he]; exact hU.2.2)
    · exact phaseAt_one (hM' _ hu).2.1 (by rw [he]; exact h1)
  | signedOff i c hi hc hrun hacc =>
    rintro u hu ⟨h1, h2, h3⟩
    change (rowAt (putRow s.rows (signOffRow s i c)) u.id u.«at» Merger).completed ≠ 0 at h3
    rcases rowAt_putRow_cases s.rows (signOffRow s i c) u.id u.«at» Merger with he | he
    · have hk := rowAt_key (putRow s.rows (signOffRow s i c)) u.id u.«at» Merger
      rw [he] at hk
      have hu' : u = taskAt s i := C5Frames.eq_of_ids_nodup hN hu (Rows.getD_mem hi) hk.1.symm
      rw [hu', hacc] at h2
      exact absurd h2 (by decide)
    · rw [he] at h3
      exact hK.merger u hu ⟨h1, h2, h3⟩
  | signOffTaken i =>
    exact hfresh fun _ _ h => completed_of_sub hK.sorted (sub_of_mem fun x hx => (List.mem_filter.1 hx).1) h
  | retroOpens g b rs => exact hsame rfl rfl rfl
  | rowWrite rows h =>
    refine hfresh fun _ _ hc => ?_
    rcases h with h | ⟨task, place, role, reviews, rfl⟩
    · exact completed_of_sub hK.sorted (sub_of_mem fun x hx => h.1.subset hx) hc
    · exact completed_putFresh hK.sorted rfl hc
  | replan tasks rows planRoles h1 h2 h3 h4 h5 =>
    have h7 : ∀ w ∈ rows, w ∈ s.rows := by assumption
    have h8 : ∀ t ∈ s.tasks, ¬ Unstarted t → ∀ t' ∈ tasks, t'.id = t.id → t'.line ≠ t.line →
        t.«at» ≤ Int64.ofNat t.line.length := by assumption
    rintro u hu ⟨hr, hph, hc⟩
    have hc' : (rowAt s.rows u.id u.«at» Merger).completed ≠ 0 := completed_of_sub hK.sorted (sub_of_mem h7) hc
    rcases Classical.em (∃ t ∈ s.tasks, t.id = u.id ∧ ¬ Unstarted t) with ⟨t, ht, htid, hnu⟩ | hex
    · obtain ⟨t', ht', heq, hpre, -, -⟩ := h3 t ht hnu
      have ht'id : t'.id = t.id := by rw [heq]
      have hut : u = t' := C5Frames.eq_of_ids_nodup h5 hu ht' (htid.symm.trans ht'id.symm)
      rw [← hut] at heq hpre
      have hat : u.«at» = t.«at» := by rw [heq]
      have hst : u.state = t.state := by rw [heq]
      have hph' := replan_phase heq hpre (hM' u hu).2.2 (fun hl => h8 t ht hnu u hu htid.symm hl) hph
      refine hK.merger t ht ⟨hst ▸ hr, hph', ?_⟩
      change (rowAt s.rows t.id t.«at» Merger).completed ≠ 0
      rw [htid, ← hat]
      exact hc'
    · have hU : Unstarted u := h4 u hu fun t ht htid =>
        Classical.byContradiction fun hnu => hex ⟨t, ht, htid, hnu⟩
      exact (phaseAt_zero hU.2.2 hph).elim
  | versionChange v =>
    intro u _ hd
    exact (hd.2.2 (rowAt_completed_of_not_found (by unfold VersionRules.openChange; rfl))).elim
  | versionKept v =>
    refine mk_of hK.merger rfl (fun _ _ h => h) fun u hu _ hph => ?_
    rcases Progress.written_mem_or_unstarted hu with hm | hU
    · exact ⟨u, hm, rfl, rfl, rfl, rfl⟩
    · exact absurd hph (phaseAt_zero hU.2.2)
  | keptChange =>
    intro u _ hd
    exact (hd.2.2 (rowAt_completed_of_not_found (by unfold VersionRules.openChange; rfl))).elim
  | newRun s' st at_ line rs h1 h2 h3 hcr =>
    intro u _ hd
    exact absurd (rowAt_cleared hcr _ _ _) hd.2.2
  | readmitCarried s' rs hl hg hlen htk hrc hrr hmv heq =>
    have hp : s'.pullRequest.state = s.pullRequest.state := by rw [heq]
    refine mk_of hK.merger hp (fun _ _ h => ?_) (tasks_pointwise hlen fun k hk => ?_)
    · refine completed_of_sub hK.sorted (fun w hw => ?_) h
      obtain ⟨v, hv, hwv⟩ := hrc w hw
      exact ⟨v, hv, by rw [hwv], by rw [hwv], by rw [hwv], by rw [hwv]⟩
    · have he := htk k hk
      change s'.tasks.getD k default = _ at he
      rw [he]
      exact ⟨rfl, rfl, rfl, rfl⟩
  | treeClear s' hcr =>
    intro u _ hd
    exact absurd (rowAt_cleared hcr _ _ _) hd.2.2
  | owner o => exact hsame rfl rfl rfl
  | tree tr o => exact hsame rfl rfl rfl
  | treeWaits b => exact hsame rfl rfl rfl
  | childrenWaitEnd => exact hsame rfl rfl rfl
  | defaultPlanAtClose st at_ old line =>
    refine hnone fun u hu _ => ?_
    rw [List.mem_singleton] at hu
    subst hu
    exact phaseAt_zero rfl
  | joinUnqueue i => exact hwith rfl rfl rfl rfl

end PullKeptWrite

end Workflow

/--
info: 'ProgressLine.Workflow.PullKeptWrite.write_mergerKept' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.PullKeptWrite.write_mergerKept

end ProgressLine
