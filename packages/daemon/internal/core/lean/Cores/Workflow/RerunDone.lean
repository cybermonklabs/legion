import Cores.Workflow.SettleStill
import Cores.Workflow.SettleWaits
import Cores.Workflow.SettleKeeps

/-!
# The rerun of the done attesters, the first step of each pass of the settle (INFRA-6532, #10082)

Each pass of the settle (`settlePassDone`, `Step.lean`) first reruns the done attesters `rerunsDone` takes
(`rerunDone`), then runs `settlePass`. `SettleFixpoint.lean` reads what the rerun does:

- `rerunDone_tasks`: the rerun rejoins in place exactly the tasks `rerunsDone` takes on its input, asks each one's
  join, and changes nothing else of the state but the owed starts, the last effect, and the round each rejoin clears
  (rows and linked pull requests' decisions).
- `rerunsDone_guard`: `rerunsDone` takes no task where the issue is out of the workflow or a task of it verifies.
- `rerunDone_keeps_done`: the rerun keeps each done task, but one `rerunsDone` takes.
- `rerunDone_fixed`: where `rerunsDone` takes no task, the rerun changes nothing; `rerunDone_clear`: after the rerun no
  task is one it takes, so `rerunDone_idem`: a second rerun changes nothing.
- `still_clear`: a pass that moves no task, from a state where the rerun takes no task, leaves a state where it takes
  none: the finish makes done only a covered task, whose evidence is then not stale, and a rejoin makes no join ready.
-/

namespace Workflow

namespace RerunDone

open SettleFrame SettleAttest RejoinMono SettleStill SettleWaits SettleRepeat

set_option linter.unusedSimpArgs false

/-! ## What `rerunsDone` reads -/

theorem rerunsDone_iff (s : State) (t : Task) :
    rerunsDone s t = true ↔ t.state = TaskDone ∧ implements t = false ∧
      (joinInputs s.tasks t).2 = true ∧ (stepAt t (firstAttesting t)).2 = true ∧ ownEvidenceStale s t = true ∧
      s.outOfWorkflow = false ∧ s.tasks.any (fun u => u.state == TaskVerifying) = false := by
  unfold rerunsDone
  simp only [Bool.and_eq_true, Bool.not_eq_true', beq_iff_eq, and_assoc]

/-- The rerun takes no task where the issue is out of the workflow or a task of it verifies. -/
theorem rerunsDone_guard {s : State} {t : Task} (h : rerunsDone s t = true) :
    s.outOfWorkflow = false ∧ ∀ u ∈ s.tasks, u.state ≠ TaskVerifying := by
  obtain ⟨-, -, -, -, -, ho, hv⟩ := (rerunsDone_iff s t).mp h
  refine ⟨ho, fun u hu he => ?_⟩
  have : s.tasks.any (fun u => u.state == TaskVerifying) = true := List.any_eq_true.mpr ⟨u, hu, by simp [he]⟩
  rw [hv] at this
  exact Bool.noConfusion this

theorem rejoined_verifying (t : Task) : (Rejoined t).state ≠ TaskVerifying := by
  show TaskRunning ≠ TaskVerifying
  decide

theorem any_verifying_rej {a b : List Task} (h : RejoinLe a b)
    (hb : b.any (fun u => u.state == TaskVerifying) = true) : a.any (fun u => u.state == TaskVerifying) = true := by
  obtain ⟨u, hu, hv⟩ := List.any_eq_true.mp hb
  obtain ⟨i, hi, hiu⟩ := List.getElem_of_mem hu
  have hbi : b.getD i default = u := by simp [List.getD_eq_getElem?_getD, hi, hiu]
  have hia : i < a.length := by rw [h.1]; exact hi
  refine List.any_eq_true.mpr ⟨a.getD i default, getD_mem hia, ?_⟩
  rcases h.2 i with he | he | he
  · rw [← he, hbi]; exact hv
  · rw [hbi] at he
    rw [he] at hv
    simp only [beq_iff_eq] at hv
    exact absurd hv (rejoined_verifying _)
  · rw [hbi] at he
    rw [he] at hv
    exact hv

/-- A rejoin that keeps every verifying task makes no task one the rerun takes: it makes no join ready and keeps every
stale read. -/
theorem rerunsDone_rej {sa sb : State} (h : Rej sa sb) (ho : sb.outOfWorkflow = sa.outOfWorkflow)
    (hv : sa.tasks.any (fun u => u.state == TaskVerifying) = true →
      sb.tasks.any (fun u => u.state == TaskVerifying) = true) (t : Task)
    (hb : rerunsDone sb t = true) : rerunsDone sa t = true := by
  obtain ⟨h1, h2, h4, h5, h6, h7, h8⟩ := (rerunsDone_iff sb t).mp hb
  refine (rerunsDone_iff sa t).mpr ⟨h1, h2, joinReady_rej h.tasks t h4, h5,
    by rw [← ownEvidenceStale_rej h t]; exact h6, by rw [← ho]; exact h7, ?_⟩
  cases hva : sa.tasks.any (fun u => u.state == TaskVerifying)
  · rfl
  · rw [hv hva] at h8; exact Bool.noConfusion h8

/-! ## What the rerun does -/

/-- The task `t` after the rerun that reads `s0`: rejoined where `rerunsDone` takes it, else as it was. -/
def rerunOf (s0 : State) (t : Task) : Task := if rerunsDone s0 t = true then Rejoined t else t

theorem rerunOf_id (s0 : State) (t : Task) : (rerunOf s0 t).id = t.id := by
  unfold rerunOf; split <;> rfl

theorem map_rerunOf_id (s0 : State) (l : List Task) : (l.map (rerunOf s0)).map (·.id) = l.map (·.id) := by
  simp [List.map_map, Function.comp_def, rerunOf_id]

/-- The rerun makes no task verify: it rejoins only done tasks, which then run. -/
theorem any_verifying_rerunOf (s0 : State) (l : List Task) :
    ((l.map (rerunOf s0)).any fun t => t.state == TaskVerifying) = (l.any fun t => t.state == TaskVerifying) := by
  induction l with
  | nil => rfl
  | cons t l ih =>
    simp only [List.map_cons, List.any_cons, ih]
    congr 1
    unfold rerunOf
    split
    · rename_i hr
      have hd := ((rerunsDone_iff s0 t).mp hr).1
      rw [show (Rejoined t).state = TaskRunning from rfl, hd]
      decide
    · rfl

/-- The fold of the rerun: each task `rerunsDone` takes on `s0` rejoined in place, its join asked, the state else kept
but its owed starts, last effect, and the round each rejoin clears. -/
theorem rerun_fold (s0 : State) (e0 : List Effect) (hN : (s0.tasks.map (·.id)).Nodup) :
    ∀ (rest pre : List Task) (x : Stepping), pre ++ rest = s0.tasks →
      x.s.tasks = pre.map (rerunOf s0) ++ rest →
      x.s = { s0 with tasks := x.s.tasks, owed := x.s.owed, lastEffect := x.s.lastEffect, rows := x.s.rows,
                      linked := x.s.linked } →
      (∃ m, x.effects = e0 ++ m ∧ ∀ t ∈ pre, rerunsDone s0 t = true → AsksJoin t m) →
      (rest.foldl (rerunStep s0) x).s.tasks = s0.tasks.map (rerunOf s0) ∧
      (rest.foldl (rerunStep s0) x).s =
        { s0 with tasks := (rest.foldl (rerunStep s0) x).s.tasks, owed := (rest.foldl (rerunStep s0) x).s.owed,
                  lastEffect := (rest.foldl (rerunStep s0) x).s.lastEffect,
                  rows := (rest.foldl (rerunStep s0) x).s.rows,
                  linked := (rest.foldl (rerunStep s0) x).s.linked } ∧
      ∃ m, (rest.foldl (rerunStep s0) x).effects = e0 ++ m ∧
        ∀ t ∈ s0.tasks, rerunsDone s0 t = true → AsksJoin t m
  | [], pre, x, hl, hx, hs, he => by
    simp only [List.append_nil] at hl
    subst hl
    simp only [List.foldl_nil]
    exact ⟨by simpa using hx, hs, he⟩
  | t :: rest, pre, x, hl, hx, hs, he => by
    rw [List.foldl_cons]
    have hids : x.s.tasks.map (·.id) = s0.tasks.map (·.id) := by
      rw [hx, ← hl, List.map_append, List.map_append, map_rerunOf_id]
    have hxN : (x.s.tasks.map (·.id)).Nodup := hids ▸ hN
    have hlen : pre.length < x.s.tasks.length := by rw [hx]; simp
    have hxt : x.s.tasks.getD pre.length default = t := by
      rw [hx, List.getD_eq_getElem?_getD]
      simp
    have hti : taskIndex x.s.tasks t.id = (pre.length, true) := by
      rw [← hxt]; exact taskIndex_nodup hxN hlen
    have hxv : rerunsDone s0 t = true → (x.s.tasks.any fun u => u.state == TaskVerifying) = false := fun hr => by
      rw [hx, List.any_append, any_verifying_rerunOf, ← List.any_append, hl]
      exact ((rerunsDone_iff s0 t).mp hr).2.2.2.2.2.2
    obtain ⟨m, hm, hma⟩ := he
    refine rerun_fold s0 e0 hN rest (pre ++ [t]) _ (by rw [List.append_assoc]; exact hl) ?_ ?_ ?_
    · unfold rerunStep
      split
      · rename_i hr
        obtain ⟨-, hi, -, hok, -⟩ := (rerunsDone_iff s0 t).mp hr
        rw [hti]
        dsimp only
        rw [rejoin_full x pre.length (hxv hr) (by rw [hxt]; exact hi) (by rw [hxt]; exact hok)]
        show x.s.tasks.set pre.length (Rejoined (x.s.tasks.getD pre.length default)) = _
        rw [hxt, hx]
        simp [rerunOf, hr, List.set_append_right]
      · rename_i hr
        rw [hx]
        simp [rerunOf, hr]
    · unfold rerunStep
      split
      · rename_i hr
        obtain ⟨-, hi, -, hok, -⟩ := (rerunsDone_iff s0 t).mp hr
        rw [hti]
        dsimp only
        rw [rejoin_full x pre.length (hxv hr) (by rw [hxt]; exact hi) (by rw [hxt]; exact hok)]
        simp only [rejoinedFrom]
        rw [hs]
        try rfl
      · exact hs
    · unfold rerunStep
      split
      · rename_i hr
        obtain ⟨-, hi, -, hok, -⟩ := (rerunsDone_iff s0 t).mp hr
        rw [hti]
        dsimp only
        obtain ⟨-, l, hl', hj⟩ :=
          rejoin_exact x pre.length hlen (hxv hr) (by rw [hxt]; exact hi) (by rw [hxt]; exact hok)
        rw [hxt] at hj
        refine ⟨m ++ l, by rw [hl', hm, List.append_assoc], fun u hu hur => ?_⟩
        rcases List.mem_append.mp hu with hu | hu
        · obtain ⟨f, hf, hf'⟩ := hma u hu hur
          exact ⟨f, List.mem_append_left _ hf, hf'⟩
        · rw [List.mem_singleton] at hu
          subst hu
          obtain ⟨f, hf, hf'⟩ := hj
          exact ⟨f, List.mem_append_right _ hf, hf'⟩
      · rename_i hr
        refine ⟨m, hm, fun u hu hur => ?_⟩
        rcases List.mem_append.mp hu with hu | hu
        · exact hma u hu hur
        · rw [List.mem_singleton] at hu
          subst hu
          simp only [Bool.not_eq_true] at hr
          rw [hr] at hur
          exact Bool.noConfusion hur

/-- A property every rejoin of a done task keeps, where no task verifies, the fold of the rerun keeps: each task it
rejoins is done, and none verifies while it runs (`rerunsDone`'s guard). -/
theorem rerun_fold_inv (s0 : State) (hN : (s0.tasks.map (·.id)).Nodup) (I : Stepping → Prop)
    (hR : ∀ x ti, I x → ti < x.s.tasks.length → (x.s.tasks.getD ti default).state = TaskDone →
      (x.s.tasks.any fun u => u.state == TaskVerifying) = false → I (rejoinAttester x ti)) :
    ∀ (rest pre : List Task) (x : Stepping), pre ++ rest = s0.tasks → x.s.tasks = pre.map (rerunOf s0) ++ rest →
      I x → I (rest.foldl (rerunStep s0) x)
  | [], _, _, _, _, h => h
  | t :: rest, pre, x, hl, hx, h => by
    rw [List.foldl_cons]
    have hids : x.s.tasks.map (·.id) = s0.tasks.map (·.id) := by
      rw [hx, ← hl, List.map_append, List.map_append, map_rerunOf_id]
    have hxN : (x.s.tasks.map (·.id)).Nodup := hids ▸ hN
    have hlen : pre.length < x.s.tasks.length := by rw [hx]; simp
    have hxt : x.s.tasks.getD pre.length default = t := by
      rw [hx, List.getD_eq_getElem?_getD]
      simp
    have hti : taskIndex x.s.tasks t.id = (pre.length, true) := by
      rw [← hxt]; exact taskIndex_nodup hxN hlen
    have hxv : rerunsDone s0 t = true → (x.s.tasks.any fun u => u.state == TaskVerifying) = false := fun hr => by
      rw [hx, List.any_append, any_verifying_rerunOf, ← List.any_append, hl]
      exact ((rerunsDone_iff s0 t).mp hr).2.2.2.2.2.2
    refine rerun_fold_inv s0 hN I hR rest (pre ++ [t]) _ (by rw [List.append_assoc]; exact hl) ?_ ?_
    · unfold rerunStep
      split
      · rename_i hr
        obtain ⟨-, hi, -, hok, -⟩ := (rerunsDone_iff s0 t).mp hr
        rw [hti]
        dsimp only
        rw [rejoin_full x pre.length (hxv hr) (by rw [hxt]; exact hi) (by rw [hxt]; exact hok)]
        show x.s.tasks.set pre.length (Rejoined (x.s.tasks.getD pre.length default)) = _
        rw [hxt, hx]
        simp [rerunOf, hr, List.set_append_right]
      · rename_i hr
        rw [hx]
        simp [rerunOf, hr]
    · unfold rerunStep
      split
      · rename_i hr
        rw [hti]
        exact hR x pre.length h hlen (by rw [hxt]; exact ((rerunsDone_iff s0 t).mp hr).1) (hxv hr)
      · exact h

/-- A property every rejoin of a done task keeps, where no task verifies, the rerun keeps. -/
theorem rerunDone_inv_done (I : Stepping → Prop)
    (hR : ∀ x ti, I x → ti < x.s.tasks.length → (x.s.tasks.getD ti default).state = TaskDone →
      (x.s.tasks.any fun u => u.state == TaskVerifying) = false → I (rejoinAttester x ti))
    (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (h : I st) : I (rerunDone st) := by
  unfold rerunDone
  split
  · exact h
  · exact rerun_fold_inv st.s hN I hR st.s.tasks [] st (by simp) (by simp) h

/-- **What the rerun does.** On a plan that attests and a tree that does not linger, the rerun rejoins in place
exactly the tasks `rerunsDone` takes on its input, asks each one's join, and keeps the rest of the state but its owed
starts, last effect, and the round each rejoin clears (rows and linked pull requests' decisions). -/
theorem rerunDone_tasks (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup)
    (hg : ¬ (st.s.attests = false ∨ st.s.lingers = true)) :
    (rerunDone st).s.tasks = st.s.tasks.map (rerunOf st.s) ∧
      (rerunDone st).s = { st.s with tasks := (rerunDone st).s.tasks, owed := (rerunDone st).s.owed,
                                     lastEffect := (rerunDone st).s.lastEffect, rows := (rerunDone st).s.rows,
                                     linked := (rerunDone st).s.linked } ∧
      ∃ m, (rerunDone st).effects = st.effects ++ m ∧ ∀ t ∈ st.s.tasks, rerunsDone st.s t = true → AsksJoin t m := by
  have hb : (!st.s.attests || st.s.lingers) = false := by
    cases ha : st.s.attests <;> cases hl : st.s.lingers <;> simp_all
  unfold rerunDone
  rw [if_neg (by rw [hb]; exact Bool.false_ne_true)]
  exact rerun_fold st.s st.effects hN st.s.tasks [] st (by simp) (by simp) rfl
    ⟨[], by simp, fun _ h => absurd h (List.not_mem_nil)⟩

theorem rerunOf_cases (s0 : State) (t : Task) :
    rerunOf s0 t = t ∧ rerunsDone s0 t = false ∨ rerunOf s0 t = Rejoined t ∧ rerunsDone s0 t = true := by
  unfold rerunOf
  cases h : rerunsDone s0 t
  · exact Or.inl ⟨by simp, rfl⟩
  · exact Or.inr ⟨by simp, rfl⟩

/-- The rerun of the done attesters from `st` to `R`, the first step of each pass of the settle: on a plan that does
not attest, or a tree that lingers, nothing; else each task `rerunsDone` takes on `st` (done, implementing nothing, its
join ready, its first attesting place on its line, its own evidence stale, its issue in the workflow and no task of it
verifying) rejoined in place, its join asked, and the rest of the state kept but the owed starts, the last effect, and
the round each rejoin clears. The copy's `rerunDone` is this rerun. -/
def DoneRerun (st R : Stepping) : Prop :=
  R = rerunDone st ∧ ((st.s.attests = false ∨ st.s.lingers = true) → R = st) ∧
  ((st.s.tasks.map (·.id)).Nodup → st.s.attests = true → st.s.lingers = false →
    R.s.tasks = st.s.tasks.map (rerunOf st.s) ∧
    R.s = { st.s with tasks := R.s.tasks, owed := R.s.owed, lastEffect := R.s.lastEffect, rows := R.s.rows,
                      linked := R.s.linked } ∧
    ∃ m, R.effects = st.effects ++ m ∧ ∀ t ∈ st.s.tasks, rerunsDone st.s t = true → AsksJoin t m)

/-- The copy's rerun meets `DoneRerun`. -/
theorem copy_rerun (st : Stepping) : DoneRerun st (rerunDone st) :=
  ⟨rfl, rerunDone_idle st, fun hN ha hl => rerunDone_tasks st hN (by simp [ha, hl])⟩

/-- The rerun is a rejoin, as the attestation readers read it. -/
theorem rerunDone_rej (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) : Rej st.s (rerunDone st).s := by
  by_cases hg : st.s.attests = false ∨ st.s.lingers = true
  · rw [rerunDone_idle st hg]
    exact ⟨RejoinLe.refl _, rfl, rfl⟩
  obtain ⟨ht, hs, -⟩ := rerunDone_tasks st hN hg
  refine ⟨⟨by rw [ht]; simp, fun i => ?_⟩, by rw [hs], by rw [hs]⟩
  rw [ht]
  by_cases hi : i < st.s.tasks.length
  · rw [List.getD_eq_getElem?_getD, List.getElem?_map, List.getD_eq_getElem?_getD]
    simp only [List.getElem?_eq_getElem hi, Option.map_some, Option.getD_some]
    rcases rerunOf_cases st.s st.s.tasks[i] with ⟨h, -⟩ | ⟨h, -⟩
    · exact Or.inl h
    · exact Or.inr (Or.inl h)
  · left
    simp [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_lt hi)]

theorem rerunDone_outOfWorkflow (st : Stepping) : (rerunDone st).s.outOfWorkflow = st.s.outOfWorkflow :=
  (SettleKeeps.Kept.rerunDone (SettleKeeps.Kept.refl st)).2.2.2.2.2.1

theorem rerunDone_lingers (st : Stepping) : (rerunDone st).s.lingers = st.s.lingers :=
  (SettleKeeps.Kept.rerunDone (SettleKeeps.Kept.refl st)).2.2.2.1

theorem rerunDone_ids (st : Stepping) : (rerunDone st).s.tasks.map (·.id) = st.s.tasks.map (·.id) :=
  (settled_rerun st).2.2.1

theorem rerunDone_attests (st : Stepping) : (rerunDone st).s.attests = st.s.attests :=
  rerunDone_inv (fun x => x.s.attests = st.s.attests) (fun x n hx => (rejoin_attests x n).trans hx) st rfl

/-- Each task of the rerun's output is its input's at its index, or that task rejoined where `rerunsDone` took it. -/
theorem rerunDone_task (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (j : Nat) :
    (rerunDone st).s.tasks.getD j default = st.s.tasks.getD j default ∨
      (rerunsDone st.s (st.s.tasks.getD j default) = true ∧ (st.s.attests = true ∧ st.s.lingers = false) ∧
        (rerunDone st).s.tasks.getD j default = Rejoined (st.s.tasks.getD j default)) := by
  by_cases hg : st.s.attests = false ∨ st.s.lingers = true
  · rw [rerunDone_idle st hg]
    exact Or.inl rfl
  have hg' : st.s.attests = true ∧ st.s.lingers = false := by
    cases ha : st.s.attests <;> cases hl : st.s.lingers <;> simp_all
  rw [(rerunDone_tasks st hN hg).1]
  by_cases hj : j < st.s.tasks.length
  · rw [List.getD_eq_getElem?_getD, List.getElem?_map, List.getD_eq_getElem?_getD]
    simp only [List.getElem?_eq_getElem hj, Option.map_some, Option.getD_some]
    rcases rerunOf_cases st.s st.s.tasks[j] with ⟨h, -⟩ | ⟨h, hr⟩
    · exact Or.inl h
    · exact Or.inr ⟨hr, hg', h⟩
  · left
    simp [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_lt hj)]

/-- **Done stays done across the rerun, but under its guard.** The rerun keeps each done task, but one `rerunsDone`
takes on its input: done, implementing nothing, its join ready and its evidence stale, its issue in the workflow and no
task of it verifying. -/
theorem rerunDone_keeps_done (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (j : Nat) :
    (rerunDone st).s.tasks.getD j default = st.s.tasks.getD j default ∨
      (rerunsDone st.s (st.s.tasks.getD j default) = true ∧ st.s.outOfWorkflow = false ∧
        (∀ u ∈ st.s.tasks, u.state ≠ TaskVerifying) ∧
        (rerunDone st).s.tasks.getD j default = Rejoined (st.s.tasks.getD j default)) := by
  rcases rerunDone_task st hN j with h | ⟨hr, -, h⟩
  · exact Or.inl h
  · exact Or.inr ⟨hr, (rerunsDone_guard hr).1, (rerunsDone_guard hr).2, h⟩

/-- A task the rerun takes runs and waits for its join. -/
theorem rerunDone_rejoined (t : Task) : (Rejoined t).state = TaskRunning ∧ (Rejoined t).wait = WaitJoin :=
  ⟨rfl, rfl⟩

theorem rejoined_rerunsDone (s : State) (t : Task) : rerunsDone s (Rejoined t) = false := by
  cases h : rerunsDone s (Rejoined t)
  · rfl
  · have := ((rerunsDone_iff s _).mp h).1
    exact absurd this (by show TaskRunning ≠ TaskDone; decide)

theorem rerunsDone_default (s : State) : rerunsDone s default = false := by
  cases h : rerunsDone s default
  · rfl
  · have := ((rerunsDone_iff s _).mp h).1
    exact absurd this (by decide)

theorem rerunOf_verifying {s0 : State} (hv : s0.tasks.any (fun u => u.state == TaskVerifying) = true) (t : Task) :
    rerunOf s0 t = t := by
  unfold rerunOf
  cases h : rerunsDone s0 t
  · rfl
  · have := ((rerunsDone_iff _ _).mp h).2.2.2.2.2.2
    rw [hv] at this; exact Bool.noConfusion this

theorem getD_beyond {l : List Task} {j : Nat} (h : l.length ≤ j) : l.getD j default = default := by
  simp [List.getD_eq_getElem?_getD, List.getElem?_eq_none h]

/-- **After the rerun no task is one it takes.** -/
theorem rerunDone_clear (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup)
    (hg : ¬ (st.s.attests = false ∨ st.s.lingers = true)) :
    ∀ j, rerunsDone (rerunDone st).s ((rerunDone st).s.tasks.getD j default) = false := by
  obtain ⟨ht, -, -⟩ := rerunDone_tasks st hN hg
  have hR := rerunDone_rej st hN
  have hv : st.s.tasks.any (fun u => u.state == TaskVerifying) = true →
      (rerunDone st).s.tasks.any (fun u => u.state == TaskVerifying) = true := fun hv => by
    rw [ht, List.map_congr_left (fun t _ => rerunOf_verifying hv t), List.map_id']
    exact hv
  intro j
  by_cases hj : j < st.s.tasks.length
  · have hget : (rerunDone st).s.tasks.getD j default = rerunOf st.s (st.s.tasks.getD j default) := by
      rw [ht]; simp [List.getD_eq_getElem?_getD, hj]
    rw [hget]
    rcases rerunOf_cases st.s (st.s.tasks.getD j default) with ⟨h, hr⟩ | ⟨h, -⟩
    · rw [h]
      cases hb : rerunsDone (rerunDone st).s (st.s.tasks.getD j default)
      · rfl
      · rw [rerunsDone_rej hR (rerunDone_outOfWorkflow st) hv _ hb] at hr
        exact Bool.noConfusion hr
    · rw [h]; exact rejoined_rerunsDone _ _
  · rw [getD_beyond (by rw [length_of_ids (rerunDone_ids st)]; omega)]
    exact rerunsDone_default _

/-- **Where the rerun takes no task, it changes nothing.** -/
theorem rerunDone_fixed (st : Stepping) (h : ∀ u ∈ st.s.tasks, rerunsDone st.s u = false) : rerunDone st = st := by
  unfold rerunDone
  split
  · rfl
  · exact foldl_fixed _ _ _ (fun t ht => by unfold rerunStep; simp [h t ht])

theorem all_of_getD {l : List Task} {P : Task → Prop} (h : ∀ j, P (l.getD j default)) : ∀ u ∈ l, P u := by
  intro u hu
  obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hu
  have := h j
  simpa [List.getD_eq_getElem?_getD, hj] using this

/-- A second rerun with nothing between changes nothing. -/
theorem rerunDone_idem (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    rerunDone (rerunDone st) = rerunDone st := by
  by_cases hg : st.s.attests = false ∨ st.s.lingers = true
  · rw [rerunDone_idle st hg, rerunDone_idle st hg]
  · exact rerunDone_fixed _ (all_of_getD (rerunDone_clear st hN hg))

/-! ## A pass that moves no task leaves no task the rerun takes -/

/-- **A still pass makes no task one the rerun takes.** From a state where the rerun takes no task, a pass that moves
no task leaves a state where it takes none: a task the finish makes done is covered, so its evidence is not stale; a
rejoin makes no join ready; no task comes to verify; the rest is the input's. -/
theorem still_clear (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) (ha : x.s.attests = true)
    (hl : x.s.lingers = false) (hm : NoMove x) (hc : ∀ u ∈ x.s.tasks, rerunsDone x.s u = false) :
    ∀ u ∈ (settlePass x).s.tasks, rerunsDone (settlePass x).s u = false := by
  have hL := settle_loop x hN ha hl
  have hlenF : (finishAttested x).s.tasks.length = x.s.tasks.length :=
    length_of_ids (whole_finishAttested x).1.2.2.1
  rw [hlenF] at hL
  have hY : settlePass x = settleAt x x.s.tasks.length := hL.2.2.2.2.1
  have hQ : Claim x x.s.tasks.length (settlePass x) := by rw [hY]; exact claim_all hN ha hl hm _ (Nat.le_refl _)
  have hK := (SettleKeeps.Kept.settlePass (SettleKeeps.Kept.refl x)).2.2.2.2.2.1
  have hW := (whole_finishAttested x).2
  have hver := claim_verifying hQ
  have hyj : ∀ j, j < x.s.tasks.length → (settlePass x).s.tasks.getD j default = after x j := fun j hj => by
    rw [hQ.2.1 j hj, if_pos hj]
  refine all_of_getD fun j => ?_
  by_cases hj : j < x.s.tasks.length
  · rw [hyj j hj]
    unfold after
    split
    · exact rejoined_rerunsDone _ _
    · split
      · rename_i hh
        cases hb : rerunsDone (settlePass x).s (waitedTask ((finishAttested x).s.tasks.getD j default))
        · rfl
        · exfalso
          have h8 := ((rerunsDone_iff _ _).mp hb).2.2.2.2.2.2
          rw [hver, hh.2] at h8
          exact Bool.noConfusion h8
      cases hb : rerunsDone (settlePass x).s ((finishAttested x).s.tasks.getD j default)
      · rfl
      · exfalso
        obtain ⟨h1, h2, h4, h5, h6, h7, h8⟩ := (rerunsDone_iff _ _).mp hb
        have h4' := joinInputs_back hQ _ h4
        have h6' := stale_back hQ ((finishAttested x).s.tasks.getD j default)
        rcases hW j with hF | ⟨hp, hF⟩
        · rw [hF] at h1 h2 h4 h4' h5 h6 h6'
          have := hc _ (getD_mem hj)
          rw [(rerunsDone_iff _ _).mpr ⟨h1, h2, by rw [← h4']; exact h4, h5, by rw [← h6']; exact h6,
            by rw [← hK]; exact h7, by rw [← hver]; exact h8⟩] at this
          exact Bool.noConfusion this
        · have hst : ownEvidenceStale x.s (x.s.tasks.getD j default) = true := by
            rw [h6', hF] at h6; exact h6
          have hk := finishAttested_keeps_stale x hj hst
          rw [hk] at hF
          have := congrArg Task.state hF
          simp only at this
          rw [hp] at this
          exact absurd this (by decide)
  · rw [getD_beyond (by rw [hQ.1]; omega)]
    exact rerunsDone_default _

end RerunDone

/-- info: 'Workflow.RerunDone.rerunDone_tasks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms RerunDone.rerunDone_tasks
/-- info: 'Workflow.RerunDone.rerunsDone_guard' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms RerunDone.rerunsDone_guard
/-- info: 'Workflow.RerunDone.rerunDone_keeps_done' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms RerunDone.rerunDone_keeps_done
/-- info: 'Workflow.RerunDone.rerunDone_clear' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms RerunDone.rerunDone_clear
/-- info: 'Workflow.RerunDone.rerunDone_fixed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms RerunDone.rerunDone_fixed
/-- info: 'Workflow.RerunDone.rerunDone_idem' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms RerunDone.rerunDone_idem
/-- info: 'Workflow.RerunDone.still_clear' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms RerunDone.still_clear

end Workflow
