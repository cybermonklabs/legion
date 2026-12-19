import Cores.Workflow.C5
import Cores.Workflow.ProofsAttest
import Cores.Workflow.Rows.Inputs

/-!
# The walk: no function of the copy sends back a task whose own pull request merged to main

`KeepsMerged a b`: `b` keeps `a`'s task count, and of each task its shape (`MergedNeverBack.shape`: id, needs, line) and
its own pull request's merge, and of each task merged to main in `a` (`onMainByOwnPullRequest`), its count of returns, a
place no earlier, its pass and its done state (`MergedNeverBack.Back`). Every function of the copy keeps it
(`KeepsMerged.f`, through its body by `km_step`, the walk `kd_step` takes in `DoneOnlyWalk.lean`), with what each needs
of its arguments:

- a start (`enter` and what it calls) of a task the reference does not hold merged and passed (`Low`): a hold of the
  start (`holdRetro`, `awaitChildren`) or the merge's take (`takeMerge`) writes the task's state;
- a move on (`moveOn`) of a task at a step of its line, which the reference does not hold merged and passed: it
  raises the place by one and may write the state;
- a return (`returnInputStep`, `returnMoved`, `rejoinAttester`, `returnWork`) of a task not merged to main;
- since S3, a reviewer's round (`settleRound`) and the round after a pull request's event (`roundAfter`) of a task at a
  step of its line, which the reference does not hold merged and passed: a rejection returns work only where it is not
  on main (`onMain`), and moves it on or passes its rerun (`rerunPassed`) where it is. The review event (`reviewOn`)
  returns the task at its index only where it is not on main. A stale step's rerun (`oweRerun`) writes every task back
  as it stood, and the merge's reruns (`clearReruns`, `rerunPassed`) write no field `TaskOK` reads.

The statement over every step is `MergedNeverBackStep.lean`.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

namespace MergedNeverBack

/-- The fields of a task that say what it is and what it reads: its id, needs and line. -/
def shape (t : Task) : String × List String × List LineStep := (t.id, t.needs, t.line)

theorem shape_eq {u v : Task} (h : shape u = shape v) : u.id = v.id ∧ u.needs = v.needs ∧ u.line = v.line := by
  simpa [shape] using h

theorem ids_of_shape {a b : List Task} (h : a.map shape = b.map shape) : a.map (·.id) = b.map (·.id) := by
  have := congrArg (List.map Prod.fst) h
  simpa [List.map_map, Function.comp_def, shape] using this

theorem getD_default_of_le {l : List Task} {i : Nat} (h : l.length ≤ i) : l.getD i default = default := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none h]
  rfl

theorem taskIndex_ids {a b : List Task} (h : a.map (·.id) = b.map (·.id)) (id : String) :
    taskIndex a id = taskIndex b id := by
  rw [Rows.taskIndex_eq, Rows.taskIndex_eq, h]

/-- What a step may not change of a task merged to main, `A` in the reference, `T` now: its count of returns, an
earlier place, its pass, its done state. -/
def Back (A T : Task) : Prop :=
  T.pass = A.pass ∧ A.«at» ≤ T.«at» ∧ (stepsPassed A = true → stepsPassed T = true) ∧
    (isDone A = true → isDone T = true) ∧ (A.state = TaskDone → T.state = TaskDone)

/-- What no function writes of any task: its shape and its own pull request's merge. -/
def Kept (A T : Task) : Prop :=
  shape T = shape A ∧ T.pullState = A.pullState ∧ T.pullMergedIntoIssueBase = A.pullMergedIntoIssueBase

/-- `T`, written at index `i` of a stepping from `a`: `a`'s task there kept, and not sent back where it is merged. -/
def TaskOK (a : State) (i : Nat) (T : Task) : Prop :=
  Kept (a.tasks.getD i default) T ∧
    (onMainByOwnPullRequest (a.tasks.getD i default) = true → Back (a.tasks.getD i default) T)

/-- The reference does not hold task `i` merged and passed: a start or a move may then write its state. -/
def Low (a : State) (i : Nat) : Prop :=
  onMainByOwnPullRequest (a.tasks.getD i default) = true → stepsPassed (a.tasks.getD i default) = false

theorem onMain_kept {A T : Task} (h : Kept A T) : onMainByOwnPullRequest T = onMainByOwnPullRequest A := by
  unfold onMainByOwnPullRequest; rw [h.2.1, h.2.2]

/-- A task not on main (`onMain`, by either way) is not merged to main by its own pull request. -/
theorem own_false {T : Task} (h : onMain T = false) : onMainByOwnPullRequest T = false := by
  unfold onMain at h
  simp only [Bool.or_eq_false_iff] at h
  exact h.1

/-- A task that stands at a phase of a step stands at a place of its line (`Proofs.stepAt_ok_of_standing`, which this
module does not import). -/
theorem stepAt_ok_of_standing {T : Task} {X : Phase} (h : standing T = X) (hX : X ≠ Admitted) (hH : X ≠ Held)
    (hA : X ≠ AwaitingChildren) (hV : X ≠ Verifying) (hD : X ≠ Done) : (stepAt T T.«at»).2 = true := by
  unfold standing at h
  split at h
  · rcases hs : stepAt T T.«at» with ⟨step, ok⟩
    rw [hs] at h
    cases ok
    · exact absurd h.symm hX
    · rfl
  · split at h
    · exact absurd h.symm hH
    · split at h
      · exact absurd h.symm hA
      · split at h
        · exact absurd h.symm hV
        · exact absurd h.symm hD

/-- A task whose round stands (at its review step, or at its review step's rerun at its merge) stands at a place of its
line. -/
theorem stepAt_of_roundStands {T : Task} {b : Bool} (h : (roundStands T && b) = true) :
    (stepAt T T.«at»).2 = true := by
  unfold roundStands reviewRerun at h
  simp only [Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq] at h
  rcases h.1 with h | h
  · exact stepAt_ok_of_standing h (by decide) (by decide) (by decide) (by decide) (by decide)
  · exact stepAt_ok_of_standing h.1 (by decide) (by decide) (by decide) (by decide) (by decide)

theorem stepsPassed_of_isDone {T : Task} (h : isDone T = true) : stepsPassed T = true := by
  unfold isDone at h; unfold stepsPassed
  simp only [Bool.or_eq_true, beq_iff_eq] at h ⊢
  rcases h with h | h <;> simp [h]

theorem stepsPassed_of_done {T : Task} (h : T.state = TaskDone) : stepsPassed T = true := by
  unfold stepsPassed; simp [h]

theorem TaskOK.congr {a : State} {i : Nat} {T T' : Task} (hT : TaskOK a i T) (hsh : shape T' = shape T)
    (hps : T'.pullState = T.pullState) (hpm : T'.pullMergedIntoIssueBase = T.pullMergedIntoIssueBase)
    (hpass : T'.pass = T.pass) (hat : T'.«at» = T.«at») (hst : T'.state = T.state) : TaskOK a i T' := by
  refine ⟨⟨hsh.trans hT.1.1, hps.trans hT.1.2.1, hpm.trans hT.1.2.2⟩, fun hm => ?_⟩
  obtain ⟨h1, h2, h3, h4, h5⟩ := hT.2 hm
  have hsp : stepsPassed T' = stepsPassed T := by unfold stepsPassed; rw [hst]
  have hid : isDone T' = isDone T := by unfold isDone; rw [hst]
  exact ⟨hpass.trans h1, hat ▸ h2, hsp ▸ h3, hid ▸ h4, hst ▸ h5⟩

/-- A state written to a task the reference does not hold merged and passed. -/
theorem TaskOK.low {a : State} {i : Nat} {T T' : Task} (hT : TaskOK a i T) (hl : Low a i) (hsh : shape T' = shape T)
    (hps : T'.pullState = T.pullState) (hpm : T'.pullMergedIntoIssueBase = T.pullMergedIntoIssueBase)
    (hpass : T'.pass = T.pass) (hat : T'.«at» = T.«at») : TaskOK a i T' := by
  refine ⟨⟨hsh.trans hT.1.1, hps.trans hT.1.2.1, hpm.trans hT.1.2.2⟩, fun hm => ?_⟩
  obtain ⟨h1, h2, -, -, -⟩ := hT.2 hm
  have hn := hl hm
  refine ⟨hpass.trans h1, hat ▸ h2, fun h => absurd h (by rw [hn]; decide), fun h => ?_, fun h => ?_⟩
  · exact absurd (stepsPassed_of_isDone h) (by rw [hn]; decide)
  · exact absurd (stepsPassed_of_done h) (by rw [hn]; decide)

/-- A task written that is not merged to main. -/
theorem TaskOK.unmerged {a : State} {i : Nat} {T T' : Task} (hT : TaskOK a i T)
    (hm : onMainByOwnPullRequest T = false) (hsh : shape T' = shape T) (hps : T'.pullState = T.pullState)
    (hpm : T'.pullMergedIntoIssueBase = T.pullMergedIntoIssueBase) : TaskOK a i T' := by
  refine ⟨⟨hsh.trans hT.1.1, hps.trans hT.1.2.1, hpm.trans hT.1.2.2⟩, fun hA => ?_⟩
  rw [← onMain_kept hT.1, hm] at hA
  exact absurd hA (by decide)

/-- A task made done. -/
theorem TaskOK.done {a : State} {i : Nat} {T : Task} (hT : TaskOK a i T) :
    TaskOK a i { T with state := TaskDone, wait := "" } := by
  refine ⟨hT.1, fun hm => ?_⟩
  obtain ⟨h1, h2, -, -, -⟩ := hT.2 hm
  exact ⟨h1, h2, fun _ => rfl, fun _ => rfl, fun _ => rfl⟩

/-- A task that runs gives `Low` at its index. -/
theorem TaskOK.low_of {a : State} {i : Nat} {T : Task} (hT : TaskOK a i T) (hp : stepsPassed T = false) : Low a i :=
  fun hm => by
    cases h : stepsPassed (a.tasks.getD i default)
    · rfl
    · rw [(hT.2 hm).2.2.1 h] at hp; exact absurd hp (by decide)

theorem stepsPassed_running {T : Task} (h : T.state = TaskRunning) : stepsPassed T = false := by
  unfold stepsPassed; rw [h]; decide

/-- A place of a step of a line shorter than `2 ^ 62` steps, as an integer. -/
theorem stepAt_bounds {t : Task} {p : Int64} (h : (stepAt t p).2 = true) (hN : t.line.length < 2 ^ 62) :
    1 ≤ p.toInt ∧ p.toInt ≤ t.line.length := by
  unfold stepAt at h
  split at h
  · exact absurd h (by decide)
  · rename_i hc
    simp only [Bool.or_eq_true, decide_eq_true_eq, not_or, Int64.not_lt] at hc
    rw [Int64.le_iff_toInt_le, Int64.le_iff_toInt_le, Int64.toInt_ofNat_of_lt (by omega)] at hc
    exact ⟨by simpa using hc.1, hc.2⟩

/-- One place on from a place of a step. -/
theorem le_succ_of_step {A p : Int64} {t : Task} (h : A ≤ p) (hok : (stepAt t p).2 = true)
    (hN : t.line.length < 2 ^ 62) : A ≤ p + 1 := by
  obtain ⟨h1, h2⟩ := stepAt_bounds hok hN
  rw [Int64.le_iff_toInt_le] at h ⊢
  have e : (p + 1).toInt = p.toInt + 1 := by
    rw [Int64.toInt_add]
    have : (1 : Int64).toInt = 1 := rfl
    rw [this]
    unfold Int.bmod
    dsimp only
    split <;> omega
  omega

/-- A task moved on one place from a step of its line. -/
theorem TaskOK.forward {a : State} {i : Nat} {T : Task} (hT : TaskOK a i T) (hok : (stepAt T T.«at»).2 = true)
    (hN : T.line.length < 2 ^ 62) : TaskOK a i { T with «at» := T.«at» + 1 } := by
  refine ⟨hT.1, fun hm => ?_⟩
  obtain ⟨h1, h2, h3, h4, h5⟩ := hT.2 hm
  exact ⟨h1, le_succ_of_step h2 hok hN, h3, h4, h5⟩

theorem Back.refl (A : Task) : Back A A :=
  ⟨rfl, Int64.le_refl _, id, id, id⟩

theorem TaskOK.refl (a : State) (i : Nat) : TaskOK a i (a.tasks.getD i default) :=
  ⟨⟨rfl, rfl, rfl⟩, fun _ => Back.refl _⟩

end MergedNeverBack

open MergedNeverBack

/-- `b` keeps `a`'s task count, and each task as `TaskOK` says. -/
def KeepsMerged (a b : Stepping) : Prop :=
  (a.s.tasks.map (·.id)).Nodup ∧ b.s.tasks.length = a.s.tasks.length ∧ ∀ i, TaskOK a.s i (b.s.tasks.getD i default)

/-- A task the stepping from `a` starts: `a`'s task of its id kept and not sent back, and not held merged and passed
by the reference. -/
def StartOK (a : Stepping) (t : Task) : Prop :=
  TaskOK a.s (taskIndex a.s.tasks t.id).1 t ∧ Low a.s (taskIndex a.s.tasks t.id).1

theorem KeepsMerged.refl (a : Stepping) (hN : (a.s.tasks.map (·.id)).Nodup) : KeepsMerged a a :=
  ⟨hN, rfl, fun i => TaskOK.refl _ i⟩

theorem KeepsMerged.task {a b : Stepping} (h : KeepsMerged a b) (i : Nat) : TaskOK a.s i (b.s.tasks.getD i default) :=
  h.2.2 i

theorem KeepsMerged.shapes {a b : Stepping} (h : KeepsMerged a b) : b.s.tasks.map shape = a.s.tasks.map shape := by
  refine List.ext_getElem (by simp [h.2.1]) fun i h1 h2 => ?_
  have := (h.task i).1.1
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by simpa using h1),
    List.getElem?_eq_getElem (by simpa using h2), Option.getD_some] at this
  simpa using this

theorem KeepsMerged.ids {a b : Stepping} (h : KeepsMerged a b) : b.s.tasks.map (·.id) = a.s.tasks.map (·.id) :=
  ids_of_shape h.shapes

theorem KeepsMerged.index {a b : Stepping} (h : KeepsMerged a b) (id : String) :
    taskIndex b.s.tasks id = taskIndex a.s.tasks id :=
  taskIndex_ids h.ids id

theorem KeepsMerged.nodup {a b : Stepping} (h : KeepsMerged a b) : (b.s.tasks.map (·.id)).Nodup := by
  rw [h.ids]; exact h.1

/-- An index of the reference's tasks stands in every stepping the walk reached. -/
theorem KeepsMerged.lt {a x y : Stepping} (hx : KeepsMerged a x) (hy : KeepsMerged a y) {i : Nat}
    (h : i < x.s.tasks.length) : i < y.s.tasks.length := by
  rw [hy.2.1, ← hx.2.1]; exact h

/-- A task not on main in one stepping the walk reached is not merged to main in another: no step writes its merge. -/
theorem KeepsMerged.own_false_at {a x y : Stepping} (hx : KeepsMerged a x) (hy : KeepsMerged a y) {i : Nat}
    (h : onMain (x.s.tasks.getD i default) = false) : onMainByOwnPullRequest (y.s.tasks.getD i default) = false := by
  rw [onMain_kept (hy.task i).1, ← onMain_kept (hx.task i).1]; exact own_false h

/-- The line of a task the walk reached is the reference's, shorter than `2 ^ 62` steps where the reference's are. -/
theorem KeepsMerged.line_lt {a y : Stepping} (hy : KeepsMerged a y) {i : Nat} (hi : i < y.s.tasks.length)
    (hL : ∀ u ∈ a.s.tasks, u.line.length < 2 ^ 62) : (y.s.tasks.getD i default).line.length < 2 ^ 62 := by
  rw [(shape_eq (hy.task i).1.1).2.2]
  exact hL _ (Rows.getD_mem (by rw [← hy.2.1]; exact hi))

/-- A record update that keeps the tasks. -/
theorem KeepsMerged.mk {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : KeepsMerged a x)
    (ht : S.tasks = x.s.tasks) : KeepsMerged a { s := S, effects := E, «at» := t } :=
  ⟨h.1, by rw [ht]; exact h.2.1, fun i => by rw [ht]; exact h.task i⟩

/-- A record update that writes one task `TaskOK` holds of. -/
theorem KeepsMerged.put {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {i : Nat} {T : Task}
    (h : KeepsMerged a x) (ht : S.tasks = putTask x.s.tasks i T) (hT : TaskOK a.s i T) :
    KeepsMerged a { s := S, effects := E, «at» := t } := by
  refine ⟨h.1, by rw [ht, putTask, List.length_set]; exact h.2.1, fun j => ?_⟩
  rw [ht, putTask]
  by_cases hij : i = j
  · subst hij
    by_cases hi : i < x.s.tasks.length
    · rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hi, Option.getD_some]
      exact hT
    · rw [List.set_eq_of_length_le (by omega)]
      exact h.task i
  · rw [List.getD_eq_getElem?_getD, List.getElem?_set_ne hij, ← List.getD_eq_getElem?_getD]
    exact h.task j

theorem KeepsMerged.fresh_id {a x : Stepping} (h : KeepsMerged a x) (id : String) :
    TaskOK a.s (taskIndex a.s.tasks (x.s.tasks.getD (taskIndex x.s.tasks id).1 default).id).1
      (x.s.tasks.getD (taskIndex x.s.tasks id).1 default) := by
  have hi := Rows.taskIndex_getD_self x.s.tasks id
  rw [← h.index, hi]
  exact h.task _

theorem KeepsMerged.fresh_at {a x : Stepping} (h : KeepsMerged a x) {ti : Nat} (hti : ti < x.s.tasks.length) :
    TaskOK a.s (taskIndex a.s.tasks (x.s.tasks.getD ti default).id).1 (x.s.tasks.getD ti default) := by
  rw [← h.index, Rows.taskIndex_nodup h.nodup hti]
  exact h.task ti

/-- The index a fresh read of a task by its id stands at, from the reference. -/
theorem KeepsMerged.fresh_index {a x : Stepping} (h : KeepsMerged a x) (id : String) :
    (taskIndex a.s.tasks (x.s.tasks.getD (taskIndex x.s.tasks id).1 default).id).1 = (taskIndex a.s.tasks id).1 := by
  rw [← h.index, Rows.taskIndex_getD_self, h.index]

theorem StartOK.congr {a : Stepping} {t t' : Task} (ht : StartOK a t) (hsh : shape t' = shape t)
    (hps : t'.pullState = t.pullState) (hpm : t'.pullMergedIntoIssueBase = t.pullMergedIntoIssueBase)
    (hpass : t'.pass = t.pass) (hat : t'.«at» = t.«at») (hst : t'.state = t.state) : StartOK a t' := by
  have hid : t'.id = t.id := (shape_eq hsh).1
  unfold StartOK
  rw [hid]
  exact ⟨TaskOK.congr ht.1 hsh hps hpm hpass hat hst, ht.2⟩

/-- A task read fresh by an id, where the reference does not hold that id's task merged and passed. -/
theorem StartOK.fresh {a y z : Stepping} (hy : KeepsMerged a y) (hz : KeepsMerged a z) (id : String)
    (hl : Low a.s (taskIndex a.s.tasks id).1) :
    StartOK a (y.s.tasks.getD (taskIndex z.s.tasks id).1 default) := by
  rw [hz.index, ← hy.index]
  refine ⟨KeepsMerged.fresh_id hy id, ?_⟩
  rw [KeepsMerged.fresh_index hy id]
  exact hl

/-- A task read fresh at an index, where the reference does not hold it merged and passed. -/
theorem StartOK.fresh_at {a x : Stepping} (h : KeepsMerged a x) {ti : Nat} (hti : ti < x.s.tasks.length)
    (hl : Low a.s ti) : StartOK a (x.s.tasks.getD ti default) := by
  refine ⟨KeepsMerged.fresh_at h hti, ?_⟩
  rw [← h.index, Rows.taskIndex_nodup h.nodup hti]
  exact hl

/-- `Low` at the index of a task, from its `TaskOK` there and its not having passed. -/
theorem StartOK.of_task {a : Stepping} {t : Task} (ht : TaskOK a.s (taskIndex a.s.tasks t.id).1 t)
    (hp : stepsPassed t = false) : StartOK a t :=
  ⟨ht, TaskOK.low_of ht hp⟩

/-- A task written at its own id's index. -/
theorem KeepsMerged.putId {a x : Stepping} {S : State} {E : List Effect} {at' : Core.Time} {t T : Task}
    (h : KeepsMerged a x) (htk : S.tasks = putTask x.s.tasks (taskIndex x.s.tasks t.id).1 T)
    (hT : TaskOK a.s (taskIndex a.s.tasks t.id).1 T) : KeepsMerged a { s := S, effects := E, «at» := at' } := by
  refine KeepsMerged.put h htk ?_
  rw [h.index]
  exact hT

/-! ### The functions that keep the tasks -/

theorem KeepsMerged.emit {a x : Stepping} {f : Effect} (h : KeepsMerged a x) : KeepsMerged a (emit x f).2 := by
  rw [emit_eq]; exact KeepsMerged.mk h rfl

theorem KeepsMerged.spend {a x : Stepping} {r : Report} (h : KeepsMerged a x) : KeepsMerged a (spend x r) :=
  KeepsMerged.mk h rfl

theorem KeepsMerged.owe {a x : Stepping} {k : EffectKind} {o : Owe} (h : KeepsMerged a x) :
    KeepsMerged a (owe x k o) := by
  rw [owe_eq]; exact KeepsMerged.mk h rfl

theorem KeepsMerged.mootOwed {a x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : KeepsMerged a x) :
    KeepsMerged a (mootOwed x m by_) := by
  rw [mootOwed_eq]; exact KeepsMerged.mk h rfl

theorem KeepsMerged.closeOwed {a x : Stepping} {m : Owed → Bool} {outcome : Core.Outcome} (h : KeepsMerged a x) :
    KeepsMerged a (closeOwed x m outcome) := by
  rw [closeOwed_eq]; exact KeepsMerged.mk h rfl

theorem KeepsMerged.tellEnded {a x : Stepping} {n : Notice} (h : KeepsMerged a x) : KeepsMerged a (tellEnded x n) := by
  unfold Workflow.tellEnded
  split
  · exact KeepsMerged.emit h
  · exact h

theorem KeepsMerged.forgetRunningAgent {a x : Stepping} {task : String} (h : KeepsMerged a x) :
    KeepsMerged a (forgetRunningAgent x task) := by
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq x task
  rw [hra]
  exact KeepsMerged.mk h rfl

theorem KeepsMerged.rememberRunningAgent {a x : Stepping} {t : Task} {step : LineStep} {claim : String}
    (h : KeepsMerged a x) : KeepsMerged a (rememberRunningAgent x t step claim) := by
  obtain ⟨ra, hra⟩ := rememberRunningAgent_eq x t step claim
  rw [hra]
  exact KeepsMerged.mk h rfl

theorem KeepsMerged.rememberHeldRetroAgent {a x : Stepping} {task : String} (h : KeepsMerged a x) :
    KeepsMerged a (rememberHeldRetroAgent x task) := by
  obtain ⟨ra, hra⟩ := rememberHeldRetroAgent_eq x task
  rw [hra]
  exact KeepsMerged.mk h rfl

theorem KeepsMerged.removeAgentWait {a x : Stepping} {i : Nat} (h : KeepsMerged a x) :
    KeepsMerged a (removeAgentWait x i) :=
  KeepsMerged.mk h rfl

theorem KeepsMerged.mootAgentWait {a x : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : KeepsMerged a x) :
    KeepsMerged a (mootAgentWait x i by_) := by
  unfold Workflow.mootAgentWait
  exact KeepsMerged.removeAgentWait (KeepsMerged.emit h)

theorem KeepsMerged.markAgentWait {a q : Stepping} {from_ : Nat} {id : String} {why : FailedInput}
    (h : KeepsMerged a q) : KeepsMerged a (markAgentWait q from_ id why) := by
  obtain ⟨ws, hws⟩ := markAgentWait_eq q from_ id why
  rw [hws]
  exact KeepsMerged.mk h rfl

theorem KeepsMerged.oweFailedFrom {a x : Stepping} {«from» : Nat} {id : String} {why : FailedInput}
    (h : KeepsMerged a x) : KeepsMerged a { x with effects := oweFailedFrom x.effects «from» id why } :=
  KeepsMerged.mk h rfl

/-! ### Through the copy's `do` blocks: `kd_step`'s combinators, for `KeepsMerged` -/

def KeepsMergedP (a : Stepping) (p : Bool × Stepping) : Prop := KeepsMerged a p.2

def KeepsMergedStep (a : Stepping) : ForInStep Stepping → Prop
  | .yield y => KeepsMerged a y
  | .done y => KeepsMerged a y

def KeepsMergedStepM (a : Stepping) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => KeepsMerged a z.1
  | .done z => KeepsMerged a z.1

def OptKeepsMerged (a : Stepping) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → KeepsMergedP a r

def OptKeepsMergedStep (a : Stepping) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptKeepsMerged a z.1
  | .done z => OptKeepsMerged a z.1

theorem km_ite {a x y : Stepping} {c : Prop} [Decidable c] (hx : KeepsMerged a x) (hy : KeepsMerged a y) :
    KeepsMerged a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem km_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id Stepping} (hm : KeepsMerged a m)
    (hk : ∀ y, KeepsMerged a y → KeepsMerged a (k y)) : KeepsMerged a (m >>= k) := hk _ hm

theorem kmP_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : KeepsMerged a m)
    (hk : ∀ y, KeepsMerged a y → KeepsMergedP a (k y)) : KeepsMergedP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem km_pure {a x : Stepping} (h : KeepsMerged a x) : KeepsMerged a (Pure.pure x : Id Stepping) := h

theorem km_run {a : Stepping} {x : Id Stepping} (h : KeepsMerged a x) : KeepsMerged a (Id.run x) := h

theorem kmP_run {a : Stepping} {x : Id (Bool × Stepping)} (h : KeepsMergedP a x) : KeepsMergedP a (Id.run x) := h

theorem kmP_pure {a x : Stepping} {b : Bool} (h : KeepsMerged a x) :
    KeepsMergedP a (Pure.pure (b, x) : Id (Bool × Stepping)) := h

theorem kmP_mk {a x : Stepping} {b : Bool} (h : KeepsMerged a x) : KeepsMergedP a (b, x) := h

theorem kmP_ite {a : Stepping} {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : KeepsMergedP a x)
    (hy : KeepsMergedP a y) : KeepsMergedP a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem km_forIn {α : Type} {a init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsMerged a init) (hf : ∀ x ∈ l, ∀ y, KeepsMerged a y → KeepsMergedStep a (f x y)) :
    KeepsMerged a (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem km_forIn_range {a init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsMerged a init) (hf : ∀ x, ∀ y, KeepsMerged a y → KeepsMergedStep a (f x y)) :
    KeepsMerged a (forIn [:n] init f) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact km_forIn h0 fun x _ y hy => hf x y hy

theorem km_forIn_fst {α β : Type} {a : Stepping} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : KeepsMerged a init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, KeepsMerged a y.1 → KeepsMergedStepM a (f x y)) :
    KeepsMerged a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem km_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : KeepsMerged a (Id.run m).1) (hk : ∀ y : Stepping × β, KeepsMerged a y.1 → KeepsMerged a (k y)) :
    KeepsMerged a (m >>= k : Id Stepping) := hk _ hm

theorem kmStepM_yield {β : Type} {a x : Stepping} {b : β} (h : KeepsMerged a x) :
    KeepsMergedStepM a (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := h

theorem kmStepM_done {β : Type} {a x : Stepping} {b : β} (h : KeepsMerged a x) :
    KeepsMergedStepM a (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := h

theorem kmStepM_yield_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsMerged a y.1) :
    KeepsMergedStepM a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem kmStepM_done_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsMerged a y.1) :
    KeepsMergedStepM a (Pure.pure (ForInStep.done y) : Id _) := h

theorem kmStep_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)}
    (hm : KeepsMerged a m) (hk : ∀ y, KeepsMerged a y → KeepsMergedStep a (k y)) :
    KeepsMergedStep a (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem kmStep_yield {a y : Stepping} (h : KeepsMerged a y) :
    KeepsMergedStep a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem kmStep_done {a y : Stepping} (h : KeepsMerged a y) :
    KeepsMergedStep a (Pure.pure (ForInStep.done y) : Id _) := h

theorem kmStep_ite {a : Stepping} {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c]
    (hx : KeepsMergedStep a x) (hy : KeepsMergedStep a y) : KeepsMergedStep a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem optKm_forIn {α β : Type} {a : Stepping} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptKeepsMerged a init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptKeepsMerged a y.1 → OptKeepsMergedStep a (f x y)) :
    OptKeepsMerged a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem kmP_bind_early {β : Type} {a : Stepping} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptKeepsMerged a (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptKeepsMerged a y.1 → KeepsMergedP a (k y)) :
    KeepsMergedP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem optKmStep_done {β : Type} {a x : Stepping} {b : Bool} {c : β} (h : KeepsMerged a x) :
    OptKeepsMergedStep a (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optKmStep_yield_none {β : Type} {a : Stepping} {c : β} :
    OptKeepsMergedStep a (Pure.pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optKmStep_yield_same {β : Type} {a : Stepping} {o : Option (Bool × Stepping)} {c : β}
    (h : OptKeepsMerged a o) : OptKeepsMergedStep a (Pure.pure (ForInStep.yield (o, c)) : Id _) := h

theorem optKm_some {a : Stepping} {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptKeepsMerged a o)
    (hr : o = some r) : KeepsMergedP a (Pure.pure r : Id (Bool × Stepping)) := h r hr

theorem optKm_none {a : Stepping} : OptKeepsMerged a none := by
  intro r hr
  cases hr

set_option hygiene false in
open Lean Elab Tactic Meta in
/-- One step of `KeepsMerged` and its kin by the head of the term the goal names: `kd_step`'s dispatch
(`DoneOnlyWalk.lean`), with the lemma `KeepsMerged.f` for each function `f` of the copy, a record update by
`KeepsMerged.mk` or, where it writes a task, `KeepsMerged.put`, and a written task that keeps every field `TaskOK` reads
(`TaskOK.congr`). A task written otherwise, and a start's `Low`, are left to the caller. -/
elab "km_step" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do throwError "km_step: no step for the goal {tgt}"
  let pred := tgt.getAppFn.constName?
  if pred == some ``Workflow.MergedNeverBack.TaskOK then
    let T := tgt.appArg!.consumeMData
    let env ← getEnv
    let hd := T.getAppFn.constName?
    if T.isLet then
      evalTactic (← `(tactic| dsimp only))
      return
    if hd == some ``ite || hd == some ``dite || (hd.map (isMatcherCore env)).getD false then
      evalTactic (← `(tactic| split))
      return
    if hd == some ``List.getD then
      evalTactic (← `(tactic| refine KeepsMerged.task ?_ _))
      return
    if hd == some ``Workflow.Task.mk then
      evalTactic (← `(tactic| refine TaskOK.congr (KeepsMerged.task ?_ _) rfl rfl rfl rfl rfl rfl))
      return
    throwError "km_step: no closer for {T}"
  if pred == some ``Workflow.StartOK then
    let T := tgt.appArg!.consumeMData
    let hd := T.getAppFn.constName?
    if hd == some ``List.getD then
      evalTactic (← `(tactic| refine StartOK.fresh ?_ ?_ _ ?_))
      return
    if hd == some ``Workflow.Task.mk then
      evalTactic (← `(tactic| refine StartOK.congr (StartOK.fresh ?_ ?_ _ ?_) rfl rfl rfl rfl rfl rfl))
      return
    throwError "km_step: no closer for {T}"
  unless pred == some ``Workflow.KeepsMerged || pred == some ``Workflow.KeepsMergedP ||
      pred == some ``Workflow.KeepsMergedStep || pred == some ``Workflow.KeepsMergedStepM ||
      pred == some ``Workflow.OptKeepsMerged || pred == some ``Workflow.OptKeepsMergedStep do
    throwError "km_step: no step for the goal {tgt}"
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if pred == some ``Workflow.KeepsMerged && tgt.appFn!.appArg!.consumeMData == x then
    evalTactic (← `(tactic| exact KeepsMerged.refl _ (by assumption)))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``Workflow.OptKeepsMerged then
    evalTactic (← `(tactic| first | exact optKm_none | apply optKm_forIn))
    return
  if pred == some ``Workflow.KeepsMergedStepM then
    let hd := x.getAppFn.constName?
    let y := if hd == some ``Pure.pure then x.appArg! else x
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | (apply kmStepM_done_var; assumption) | apply kmStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | (apply kmStepM_yield_var; assumption) | apply kmStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``Workflow.OptKeepsMergedStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optKmStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optKmStep_yield_none | apply optKmStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``Workflow.KeepsMerged then `(tactic| first | split | apply km_ite)
      else if pred == some ``Workflow.KeepsMergedP then `(tactic| first | split | apply kmP_ite)
      else if pred == some ``Workflow.KeepsMergedStep then `(tactic| first | split | apply kmStep_ite)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``Workflow.KeepsMergedP then `(tactic| first | apply kmP_bind | apply kmP_bind_early)
        else if pred == some ``Workflow.KeepsMergedStep then `(tactic| apply kmStep_bind)
        else `(tactic| first | apply km_bind | apply km_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply km_forIn | apply km_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply km_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``Workflow.KeepsMergedP then `(tactic| apply kmP_run) else `(tactic| apply km_run)
      else if c == ``Pure.pure then
        if pred == some ``Workflow.KeepsMergedStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply kmStep_yield)
          | _ => `(tactic| apply kmStep_done)
        else if pred == some ``Workflow.KeepsMergedP then
          if x.appArg!.isFVar then `(tactic| (apply optKm_some <;> assumption)) else `(tactic| apply kmP_pure)
        else `(tactic| apply km_pure)
      else if c == ``Prod.mk then `(tactic| apply kmP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| refine KeepsMerged.emit ?_)
        | some c' =>
          let lemma := mkIdent (Name.str `Workflow.KeepsMerged c'.componentsRev.head!.toString)
          `(tactic| (show KeepsMergedP _ _; apply $lemma))
        | none => throwError "km_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then
        `(tactic| first
          | refine KeepsMerged.mk ?_ rfl
          | refine KeepsMerged.put ?_ rfl ?_
          | exact KeepsMerged.mk (KeepsMerged.refl _ (by assumption)) rfl
          | refine KeepsMerged.put (KeepsMerged.refl _ (by assumption)) rfl ?_)
      else do
        let lemma := mkIdent (Name.str `Workflow.KeepsMerged c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "km_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ### The functions of the copy that write no place, pass or state -/

theorem KeepsMerged.mootAgentTask {a x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : KeepsMerged a x) :
    KeepsMerged a (mootAgentTask x task by_) := by
  ok_unfold [Workflow.mootAgentTask]
  repeat' km_step

theorem KeepsMerged.tellInputHead {a x : Stepping} {input source verdict head : String} (h : KeepsMerged a x) :
    KeepsMerged a (tellInputHead x input source verdict head) := by
  ok_unfold [Workflow.tellInputHead]
  repeat' km_step

theorem KeepsMerged.queueAttestationRead {a x : Stepping} {s' : State} {t : Task} (h : KeepsMerged a x) :
    KeepsMerged a (queueAttestationRead x s' t) := by
  ok_unfold [Workflow.queueAttestationRead]
  repeat' km_step

theorem KeepsMerged.waitAttestation {a x : Stepping} {ti : Nat} (h : KeepsMerged a x) :
    KeepsMerged a (waitAttestation x ti) := by
  ok_unfold [Workflow.waitAttestation]
  repeat' km_step

theorem KeepsMerged.joinCarried {a x : Stepping} (h : KeepsMerged a x) : KeepsMerged a (joinCarried x) := by
  ok_unfold [Workflow.joinCarried]
  repeat' km_step

theorem KeepsMerged.endOverRuns {a x : Stepping} {starting : Option StartPlace} (h : KeepsMerged a x) :
    KeepsMerged a (endOverRuns x starting) := by
  ok_unfold [Workflow.endOverRuns]
  repeat' km_step

theorem KeepsMerged.tellPullRequestAtAnotherHead {a x : Stepping} {t : Task} {c : String} {pr : PullRequest}
    (h : KeepsMerged a x) : KeepsMerged a (tellPullRequestAtAnotherHead x t c pr) := by
  ok_unfold [Workflow.tellPullRequestAtAnotherHead]
  repeat' km_step

theorem KeepsMerged.tellStuckMergeState {a x : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String}
    (h : KeepsMerged a x) : KeepsMerged a (tellStuckMergeState x t row r by_) := by
  ok_unfold [Workflow.tellStuckMergeState]
  repeat' km_step

theorem KeepsMerged.tellLateReview {a x : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row}
    (h : KeepsMerged a x) : KeepsMerged a (tellLateReview x ti entry c row) := by
  ok_unfold [Workflow.tellLateReview]
  repeat' km_step

theorem KeepsMerged.mergerCompleted {a x : Stepping} {r : Report} {entry : Run} (h : KeepsMerged a x) :
    KeepsMerged a (mergerCompleted x r entry) := by
  ok_unfold [Workflow.mergerCompleted]
  repeat' km_step

theorem KeepsMerged.openRound {a x : Stepping} {ti : Nat} {w : StepRecord} (h : KeepsMerged a x) :
    KeepsMerged a (openRound x ti w) := by
  ok_unfold [Workflow.openRound]
  repeat' km_step

theorem KeepsMerged.stuckRound {a x : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String}
    (h : KeepsMerged a x) : KeepsMerged a (stuckRound x t row r by_) := by
  ok_unfold [Workflow.stuckRound]
  repeat' km_step

theorem KeepsMerged.roundOpens {a x : Stepping} {ti : Nat} {by_ : String} {w : StepRecord} (h : KeepsMerged a x) :
    KeepsMerged a (roundOpens x ti by_ w) := by
  unfold Workflow.roundOpens
  split
  · exact KeepsMerged.openRound h
  · exact h

/-- INFRA-6532 spec R7 (revised 2026-12-19): the completion's clear of the task's round obligation writes only the
task's `round`. -/
theorem KeepsMerged.clearRound {a x : Stepping} {ti : Nat} (h : KeepsMerged a x) : KeepsMerged a (clearRound x ti) :=
  KeepsMerged.put (i := ti) h rfl (TaskOK.congr (h.task ti) rfl rfl rfl rfl rfl rfl)

/-- The end of the round obligation emits its moot and writes only the task's `round`. -/
theorem KeepsMerged.endRound {a x : Stepping} {ti : Nat} (h : KeepsMerged a x) : KeepsMerged a (endRound x ti) := by
  ok_unfold [Workflow.endRound]
  repeat' km_step

theorem KeepsMerged.waitOnGitHub {a x : Stepping} {ti : Nat} (h : KeepsMerged a x) :
    KeepsMerged a (waitOnGitHub x ti) := by
  ok_unfold [Workflow.waitOnGitHub]
  repeat' km_step

/-- S3: telling the merger writes no task. -/
theorem KeepsMerged.tellMerger {a x : Stepping} {ti : Nat} (h : KeepsMerged a x) : KeepsMerged a (tellMerger x ti) := by
  ok_unfold [Workflow.tellMerger]
  repeat' km_step

/-- S3 (points 1-3): the start of the first stale step keeps every task as it stood. -/
theorem KeepsMerged.oweRerun {a x : Stepping} {ti : Nat} {why : String} (h : KeepsMerged a x) :
    KeepsMerged a (oweRerun x ti why) := by
  unfold Workflow.oweRerun
  dsimp only
  split
  · exact h
  · split
    · exact KeepsMerged.mk h rfl
    · exact h

/-- S3 (R1): what follows an entry keeps every task as it stood. -/
theorem KeepsMerged.afterEntry {a x : Stepping} {t : Task} {step : LineStep} (h : KeepsMerged a x) :
    KeepsMerged a (afterEntry x t step) := by
  unfold Workflow.afterEntry
  split
  · exact KeepsMerged.tellMerger (KeepsMerged.oweRerun h)
  · exact h

/-- S3: leaving the merge's reruns writes only the task's reruns. -/
theorem KeepsMerged.clearReruns {a x : Stepping} {ti : Nat} (h : KeepsMerged a x) :
    KeepsMerged a (clearReruns x ti) :=
  KeepsMerged.put (i := ti) h rfl (TaskOK.congr (h.task ti) rfl rfl rfl rfl rfl rfl)

/-- S3 (point 2): a stale step's pass at the merge writes only the task's reruns, then the next rerun starts. -/
theorem KeepsMerged.rerunPassed {a x : Stepping} {ti : Nat} {place : Int64} {w : StepRecord} (h : KeepsMerged a x) :
    KeepsMerged a (rerunPassed x ti place w) := by
  unfold Workflow.rerunPassed
  simp only [Id.run_pure, Id.run_bind]
  split
  · exact h
  · have hp : KeepsMerged a
        { x with s.tasks := putTask x.s.tasks ti { x.s.tasks.getD ti default with
          reruns := (x.s.tasks.getD ti default).reruns.drop 1 } } :=
      KeepsMerged.put (i := ti) h rfl (TaskOK.congr (h.task ti) rfl rfl rfl rfl rfl rfl)
    exact KeepsMerged.tellMerger (KeepsMerged.oweRerun (KeepsMerged.emit hp))

/-! ### A start: its holds and its merge write the started task's state, which `Low` allows -/

theorem StartOK.at_index {a x : Stepping} {t : Task} (h : KeepsMerged a x) (ht : StartOK a t) :
    TaskOK a.s (taskIndex x.s.tasks t.id).1 t ∧ Low a.s (taskIndex x.s.tasks t.id).1 := by
  rw [h.index]; exact ht

theorem KeepsMerged.holdRetro {a x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice}
    (h : KeepsMerged a x) (ht : TaskOK a.s ti t) (hl : Low a.s ti) : KeepsMerged a (holdRetro x ti t hold n) := by
  ok_unfold [Workflow.holdRetro]
  repeat' km_step
  all_goals first
    | exact TaskOK.low ht hl rfl rfl rfl rfl rfl
    | (split <;> exact TaskOK.low ht hl rfl rfl rfl rfl rfl)

theorem KeepsMerged.awaitChildren {a x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KeepsMerged a x) (ht : TaskOK a.s ti t) (hl : Low a.s ti) : KeepsMerged a (awaitChildren x ti t mb c n) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' km_step
  all_goals exact TaskOK.low ht hl rfl rfl rfl rfl rfl

theorem KeepsMerged.holdsStart {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KeepsMerged a x) (ht : StartOK a t) : KeepsMergedP a (holdsStart x t mb c n) := by
  obtain ⟨hti, hlo⟩ := StartOK.at_index h ht
  show KeepsMergedP a _
  ok_unfold [Workflow.holdsStart]
  repeat' km_step
  all_goals first
    | exact hti
    | exact hlo
    | exact TaskOK.congr hti rfl rfl rfl rfl rfl rfl

theorem KeepsMerged.takeMerge {a x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : KeepsMerged a x) (ht : StartOK a t) : KeepsMerged a (takeMerge x t step claim n) := by
  obtain ⟨hti, hlo⟩ := StartOK.at_index h ht
  ok_unfold [Workflow.takeMerge]
  repeat' km_step
  all_goals exact TaskOK.low hti hlo rfl rfl rfl rfl rfl

theorem KeepsMerged.waitAgent {a x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : KeepsMerged a x) (ht : StartOK a t) : KeepsMerged a (waitAgent x t step start since) := by
  ok_unfold [Workflow.waitAgent]
  repeat' km_step
  all_goals (rw [(KeepsMerged.emit (KeepsMerged.mootAgentTask h)).index]; exact TaskOK.congr ht.1 rfl rfl rfl rfl rfl rfl)

theorem KeepsMerged.enterReady {a x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : KeepsMerged a x)
    (ht : StartOK a t) : KeepsMerged a (enterReady x t step claim movedBack carried reason ended fromAgent failed) := by
  ok_unfold [Workflow.enterReady]
  dsimp only
  repeat' km_step
  all_goals exact ht

theorem KeepsMerged.enter {a x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : KeepsMerged a x) (ht : StartOK a t) : KeepsMerged a (enter x t movedBack carried reason ended) := by
  ok_unfold [Workflow.enter]
  repeat' km_step
  all_goals first
    | (guard_target =ₛ StartOK a t; exact ht)
    | exact ht.2

theorem km_foldl {α : Type} {a init : Stepping} {l : List α} {f : Stepping → α → Stepping}
    (h0 : KeepsMerged a init) (hf : ∀ y t, KeepsMerged a y → KeepsMerged a (f y t)) :
    KeepsMerged a (l.foldl f init) := by
  induction l generalizing init with
  | nil => exact h0
  | cons t l ih => exact ih (hf _ _ h0)

/-! ### The settle's finish: it makes a passed task done, which keeps what `Back` reads -/

theorem KeepsMerged.finishPass {a x : Stepping} (h : KeepsMerged a x) : KeepsMerged a (finishPass x) := by
  ok_unfold [Workflow.finishPass]
  repeat' km_step
  all_goals exact TaskOK.done (KeepsMerged.task (by repeat' km_step) _)

theorem KeepsMerged.finishRounds {a : Stepping} :
    ∀ {n : Nat} {x : Stepping}, KeepsMerged a x → KeepsMerged a (finishRounds n x)
  | 0, _, h => h
  | n + 1, x, h => by
    unfold Workflow.finishRounds
    have h1 := KeepsMerged.finishPass h
    dsimp only
    split
    · exact h1
    · exact KeepsMerged.finishRounds h1

theorem KeepsMerged.finishAttested {a x : Stepping} (h : KeepsMerged a x) : KeepsMerged a (finishAttested x) :=
  KeepsMerged.finishRounds h

theorem KeepsMerged.mergeAttested {a x : Stepping} {ti : Nat} (h : KeepsMerged a x) :
    KeepsMergedP a (mergeAttested x ti) := by
  show KeepsMergedP a _
  ok_unfold [Workflow.mergeAttested]
  repeat' km_step

/-! ### The pass recorded and the merge's gate keep what `TaskOK` reads -/

theorem MergedNeverBack.passRecorded_shape (st : Stepping) (ti : Nat) :
    shape (SettleFrame.passRecorded st ti).1 = shape (st.s.tasks.getD ti default) := by
  unfold SettleFrame.passRecorded
  dsimp only
  split
  · split <;> split <;> split <;> rfl
  · rfl

theorem MergedNeverBack.passRecorded_kept (st : Stepping) (ti : Nat) :
    (SettleFrame.passRecorded st ti).1.pass = (st.s.tasks.getD ti default).pass ∧
      (SettleFrame.passRecorded st ti).1.pullState = (st.s.tasks.getD ti default).pullState ∧
      (SettleFrame.passRecorded st ti).1.pullMergedIntoIssueBase =
        (st.s.tasks.getD ti default).pullMergedIntoIssueBase := by
  unfold SettleFrame.passRecorded
  dsimp only
  split
  · split <;> split <;> split <;> exact ⟨rfl, rfl, rfl⟩
  · exact ⟨rfl, rfl, rfl⟩

/-- `passAttested`'s second part: it writes only its task, which keeps what `TaskOK` reads, and calls the merge's
gate and `waitAttestation`. -/
theorem KeepsMerged.passGate {a x : Stepping} {j : Nat} {ls : Bool} {t : Task} {ch : Bool} (h : KeepsMerged a x)
    (ht : TaskOK a.s j t) : KeepsMerged a (SettleFrame.passGate x j ls t ch).2 := by
  have hP : KeepsMerged a { x with s.tasks := putTask x.s.tasks j t } := KeepsMerged.put h rfl ht
  have hM : KeepsMerged a (Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks j t } j).2 :=
    KeepsMerged.mergeAttested hP
  rw [SettleFrame.passGate_eq]
  generalize Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks j t } j = R at hM ⊢
  split
  · split
    · exact KeepsMerged.waitAttestation hM
    · split
      · exact KeepsMerged.put hM rfl (TaskOK.congr (hM.task j) rfl rfl rfl rfl rfl rfl)
      · exact hM
  · split
    · exact KeepsMerged.put h rfl (TaskOK.congr ht rfl rfl rfl rfl rfl rfl)
    · exact h

theorem KeepsMerged.passAttested {a x : Stepping} {ti : Nat} (h : KeepsMerged a x) :
    KeepsMergedP a (passAttested x ti) := by
  show KeepsMerged a (Workflow.passAttested x ti).2
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq]
  obtain ⟨hpass, hps, hpm⟩ := MergedNeverBack.passRecorded_kept x ti
  exact KeepsMerged.passGate h
    (TaskOK.congr (h.task ti) (MergedNeverBack.passRecorded_shape x ti) hps hpm hpass (C5Reach.passRecorded_at x ti)
      (SettleFrame.passRecorded_state x ti))

/-- A move on of task `ti`, which stands at a step of its line and which the reference does not hold merged and
passed: it moves one place on, or past its line, passed or done. -/
theorem KeepsMerged.moveOn {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : KeepsMerged a x) (hti : ti < x.s.tasks.length) (hl : Low a.s ti)
    (hok : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).2 = true)
    (hN : (x.s.tasks.getD ti default).line.length < 2 ^ 62) : KeepsMerged a (moveOn x ti c n w) := by
  have hp : KeepsMerged a (Workflow.passAttested x ti).2 := KeepsMerged.passAttested h
  have hti' : ti < (Workflow.passAttested x ti).2.s.tasks.length := by rw [hp.2.1, ← h.2.1]; exact hti
  have hline : ((Workflow.passAttested x ti).2.s.tasks.getD ti default).line = (x.s.tasks.getD ti default).line :=
    (shape_eq ((hp.task ti).1.1.trans (h.task ti).1.1.symm)).2.2
  have hat : ((Workflow.passAttested x ti).2.s.tasks.getD ti default).«at» = (x.s.tasks.getD ti default).«at» :=
    C5Reach.passAttested_at x ti hti
  have hok' : (stepAt ((Workflow.passAttested x ti).2.s.tasks.getD ti default)
      ((Workflow.passAttested x ti).2.s.tasks.getD ti default).«at»).2 = true := by
    rw [hat, Rows.stepAt_congr hline]; exact hok
  have hN' : ((Workflow.passAttested x ti).2.s.tasks.getD ti default).line.length < 2 ^ 62 := by rw [hline]; exact hN
  have hfw := TaskOK.forward (hp.task ti) hok' hN'
  have hidx : (taskIndex a.s.tasks ((Workflow.passAttested x ti).2.s.tasks.getD ti default).id).1 = ti := by
    rw [← hp.index, Rows.taskIndex_nodup hp.nodup hti']
  ok_unfold [Workflow.moveOn]
  repeat' km_step
  all_goals first
    | exact TaskOK.low (hp.task ti) hl rfl rfl rfl rfl rfl
    | exact hfw
    | (refine ⟨?_, ?_⟩ <;> (first | (show TaskOK a.s _ _; rw [hidx]; exact hfw) | (show Low a.s _; rw [hidx]; exact hl)))

/-- What a release reads of a task held for its children at a step of its line: it stands in the list, the reference
does not hold it merged and passed, and running it keeps what `TaskOK` reads. -/
theorem MergedNeverBack.release_facts {a y : Stepping} (hy : KeepsMerged a y) {ti : Nat}
    (hc : ¬(!(stepAt (y.s.tasks.getD ti default) (y.s.tasks.getD ti default).«at»).snd ||
        (y.s.tasks.getD ti default).state != TaskHeldForChildren) = true) :
    Low a.s ti ∧ TaskOK a.s ti { y.s.tasks.getD ti default with state := TaskRunning } ∧
      StartOK a { y.s.tasks.getD ti default with state := TaskRunning } := by
  simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq, not_or, Bool.not_eq_false, Decidable.not_not]
    at hc
  obtain ⟨hok, hst⟩ := hc
  have hti : ti < y.s.tasks.length := by
    by_cases hn : ti < y.s.tasks.length
    · exact hn
    · rw [getD_default_of_le (by omega)] at hok
      exact absurd hok (by decide)
  have hlow : Low a.s ti := TaskOK.low_of (hy.task ti) (by unfold stepsPassed; rw [hst]; decide)
  have hT : TaskOK a.s ti { y.s.tasks.getD ti default with state := TaskRunning } :=
    TaskOK.low (hy.task ti) hlow rfl rfl rfl rfl rfl
  have hidx : (taskIndex a.s.tasks (y.s.tasks.getD ti default).id).1 = ti := by
    rw [← hy.index, Rows.taskIndex_nodup hy.nodup hti]
  exact ⟨hlow, hT, by show TaskOK a.s _ _ ∧ Low a.s _; rw [hidx]; exact ⟨hT, hlow⟩⟩

/-- The release of each task held for its children at its retro: held again, or running and started. -/
theorem KeepsMerged.releaseHeldRetro {a x : Stepping} (h : KeepsMerged a x) : KeepsMerged a (releaseHeldRetro x) := by
  ok_unfold [Workflow.releaseHeldRetro]
  repeat' km_step
  all_goals first
    | exact (MergedNeverBack.release_facts (by assumption) (by assumption)).1
    | exact (MergedNeverBack.release_facts (by assumption) (by assumption)).2.1
    | exact (MergedNeverBack.release_facts (by assumption) (by assumption)).2.2

/-! ### The returns: each writes a task not merged to main -/

theorem MergedNeverBack.not_onMain_of_revocable {X : Task} (h : revocable X = true) :
    onMainByOwnPullRequest X = false := by
  unfold revocable at h
  simp only [Bool.and_eq_true, Bool.not_eq_true'] at h
  exact own_false h.2

theorem KeepsMerged.putReturned {a p : Stepping} {id : String} (h : KeepsMerged a p)
    (hm : onMainByOwnPullRequest (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) = false) :
    KeepsMerged a { p with s.tasks := putTask p.s.tasks (taskIndex p.s.tasks id).1 (returnedInput p.s id) } ∧
      StartOK a (returnedInput p.s id) := by
  have hT : TaskOK a.s (taskIndex p.s.tasks id).1 (returnedInput p.s id) :=
    TaskOK.unmerged (h.task _) hm rfl rfl rfl
  have hidx : (taskIndex a.s.tasks (returnedInput p.s id).id).1 = (taskIndex p.s.tasks id).1 := by
    show (taskIndex a.s.tasks (p.s.tasks.getD (taskIndex p.s.tasks id).1 default).id).1 = _
    rw [KeepsMerged.fresh_index h id, h.index]
  refine ⟨KeepsMerged.put h rfl hT, ?_, ?_⟩
  · rw [hidx]; exact hT
  · rw [hidx]
    intro hA
    rw [← onMain_kept (h.task _).1, hm] at hA
    exact absurd hA (by decide)

/-- One failed input's return: an input not revocable stays; a revocable one is not merged to main. -/
theorem KeepsMerged.returnInputStep {a p : Stepping} {t : Task} {row : Row} {carried : Handoff} {id : String}
    (h : KeepsMerged a p) : KeepsMerged a (returnInputStep p t row carried id) := by
  unfold Workflow.returnInputStep
  dsimp only
  split
  · exact h
  · rename_i hc
    simp only [Bool.or_eq_true, Bool.not_eq_true', beq_iff_eq, not_or] at hc
    obtain ⟨hput, hst⟩ := KeepsMerged.putReturned (id := id) h
      (MergedNeverBack.not_onMain_of_revocable (by simpa using hc.1))
    exact KeepsMerged.markAgentWait (KeepsMerged.oweFailedFrom (KeepsMerged.enter hput hst))

/-- The settle's return of a task not merged to main. -/
theorem KeepsMerged.returnMoved {a p : Stepping} {id : String} {why : FailedInput} (h : KeepsMerged a p)
    (hm : onMainByOwnPullRequest (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) = false) :
    KeepsMerged a (returnMoved p id why) := by
  unfold Workflow.returnMoved
  dsimp only
  obtain ⟨hput, hst⟩ := KeepsMerged.putReturned h hm
  exact KeepsMerged.markAgentWait (KeepsMerged.oweFailedFrom (KeepsMerged.enter hput hst))

/-- A rejoin of a task not merged to main. -/
theorem KeepsMerged.rejoinAttester {a x : Stepping} {ti : Nat} (h : KeepsMerged a x)
    (hm : onMainByOwnPullRequest (x.s.tasks.getD ti default) = false) : KeepsMerged a (rejoinAttester x ti) := by
  ok_unfold [Workflow.rejoinAttester]
  repeat' km_step
  all_goals exact TaskOK.unmerged (h.task ti) hm rfl rfl rfl

/-- A task of the list, read back at its own id's index. -/
theorem MergedNeverBack.getD_index_of_mem {l : List Task} (hN : (l.map (·.id)).Nodup) {t : Task} (ht : t ∈ l) :
    l.getD (taskIndex l t.id).1 default = t := by
  obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem ht
  have e : l.getD j default = l[j] := by rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some]
  have hi := Rows.taskIndex_nodup hN hj
  rw [e] at hi
  rw [hi, e]

/-- A task of the stepping `x` the walk reached, by its id in another stepping `p` it reached: merged to main in `p` as
it is in `x`. -/
theorem MergedNeverBack.onMain_at {a x p : Stepping} (hx : KeepsMerged a x) (hp : KeepsMerged a p) {t : Task}
    (ht : t ∈ x.s.tasks) :
    onMainByOwnPullRequest (p.s.tasks.getD (taskIndex p.s.tasks t.id).1 default) = onMainByOwnPullRequest t := by
  have e := MergedNeverBack.getD_index_of_mem hx.nodup ht
  rw [onMain_kept (hp.task _).1, hp.index, ← hx.index, ← onMain_kept (hx.task _).1, e]

/-- The settle's last pass returns or rejoins only tasks not merged to main. -/
theorem KeepsMerged.returnLacking {a x : Stepping} (h : KeepsMerged a x) : KeepsMerged a (returnLacking x) := by
  rw [returnLacking_eq]
  split
  · exact h
  · refine km_forIn h fun t ht p hp => ?_
    show KeepsMerged a (lackingStep x.s t p)
    unfold lackingStep
    split
    · rename_i hc
      simp only [Bool.and_eq_true] at hc
      have hm : onMainByOwnPullRequest t = false := by
        have := hc.1
        unfold returnsLacking at this
        simp only [Bool.and_eq_true, Bool.not_eq_true'] at this
        exact own_false this.1.1.2
      exact KeepsMerged.returnMoved hp (by rw [MergedNeverBack.onMain_at h hp ht, hm])
    · split
      · rename_i _ hc
        have hm : onMainByOwnPullRequest t = false := by
          unfold rejoinsUnread at hc
          simp only [Bool.and_eq_true, Bool.not_eq_true'] at hc
          exact own_false hc.1.1.1.2
        exact KeepsMerged.rejoinAttester hp (by rw [MergedNeverBack.onMain_at h hp ht, hm])
      · exact hp

/-- The return of attested work, through its trace: the attester waits, each revocable failed input returns. -/
theorem KeepsMerged.returnAttested {a x : Stepping} {ti : Nat} {c : Handoff} (h : KeepsMerged a x) :
    KeepsMergedP a (returnAttested x ti c) := by
  show KeepsMerged a (Workflow.returnAttested x ti c).2
  by_cases hg : (!x.s.attests || implements (x.s.tasks.getD ti default) ||
      (attestedInputs x.s (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).length == 0) = true
  · unfold Workflow.returnAttested
    simp only [Id.run_pure, hg, ↓reduceIte]
    exact h
  by_cases hf : (failedFor x ti).length == 0
  · unfold Workflow.returnAttested
    simp only [hg, Bool.false_eq_true, ↓reduceIte]
    simp only [failedFor] at hf
    simp only [hf, ↓reduceIte]
    exact h
  have hg' := Bool.of_not_eq_true hg
  simp only [Bool.or_eq_false_iff, Bool.not_eq_false', beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff] at hg'
  obtain ⟨⟨ha, himp⟩, hins⟩ := hg'
  have hf' : failedFor x ti ≠ [] := by
    intro hn
    rw [hn] at hf
    exact hf rfl
  rw [returnAttested_input_trace x ti c ha himp hins hf', returnInputTrace_loop]
  refine forIn_inv (KeepsMerged a) ?_ fun _ _ p hp => KeepsMerged.returnInputStep hp
  unfold failedTells
  exact forIn_inv (KeepsMerged a) (KeepsMerged.waitAttestation h) fun _ _ p hp => KeepsMerged.tellInputHead hp

/-- A return of the reporting task `ti`, not merged to main. -/
theorem KeepsMerged.returnWork {a x : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : KeepsMerged a x) (hti : ti < x.s.tasks.length)
    (hm : onMainByOwnPullRequest (x.s.tasks.getD ti default) = false) :
    KeepsMerged a (returnWork x ti rt c reason n w) := by
  have hr : KeepsMerged a (Workflow.returnAttested x ti c).2 := KeepsMerged.returnAttested h
  have hti' : ti < (Workflow.returnAttested x ti c).2.s.tasks.length := by rw [hr.2.1, ← h.2.1]; exact hti
  have hm' : onMainByOwnPullRequest ((Workflow.returnAttested x ti c).2.s.tasks.getD ti default) = false := by
    rw [onMain_kept (hr.task ti).1, ← onMain_kept (h.task ti).1, hm]
  have hidx : (taskIndex a.s.tasks ((Workflow.returnAttested x ti c).2.s.tasks.getD ti default).id).1 = ti := by
    rw [← hr.index, Rows.taskIndex_nodup hr.nodup hti']
  have hlow : Low a.s ti := fun hA => by
    rw [← onMain_kept (hr.task ti).1, hm'] at hA; exact absurd hA (by decide)
  ok_unfold [Workflow.returnWork]
  repeat' km_step
  all_goals first
    | exact TaskOK.unmerged (hr.task ti) hm' rfl rfl rfl
    | (refine ⟨?_, ?_⟩ <;> first
        | (show TaskOK a.s _ _; rw [hidx]; exact TaskOK.unmerged (hr.task ti) hm' rfl rfl rfl)
        | (show Low a.s _; rw [hidx]; exact hlow))

/-! ### What rule 17 writes before a move: evidence and the joined head -/

/-- `keepAttestations`' first loop: the evidence kept. -/
def MergedNeverBack.keepEvidence (st : Stepping) (kept : List Attestation) : Stepping := Id.run do
  let mut st := st
  for a in kept do
    st := { st with s.evidence := putAttestation st.s.evidence a }
  return st

/-- `keepAttestations`' second loop: the task's joined head and the inputs the report read. -/
def MergedNeverBack.joinedOf (t : Task) (r : Report) : Task := Id.run do
  let mut t := { t with joinedHead := r.commit, joinedInputs := [] }
  for «in» in r.read.inputs do
    if «in».key != t.id then
      t := { t with joinedInputs := t.joinedInputs ++ [«in»] }
  return t

theorem MergedNeverBack.keepAttestations_eq (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation) :
    keepAttestations st ti r kept =
      if (r.read.head == "") = true then MergedNeverBack.keepEvidence st kept
      else { MergedNeverBack.keepEvidence st kept with
        s.tasks := putTask (MergedNeverBack.keepEvidence st kept).s.tasks ti
          (MergedNeverBack.joinedOf ((MergedNeverBack.keepEvidence st kept).s.tasks.getD ti default) r) } := by
  unfold keepAttestations MergedNeverBack.keepEvidence MergedNeverBack.joinedOf
  split <;> rfl

theorem MergedNeverBack.keepEvidence_tasks (st : Stepping) (kept : List Attestation) :
    (MergedNeverBack.keepEvidence st kept).s.tasks = st.s.tasks := by
  unfold MergedNeverBack.keepEvidence
  exact forIn_inv (fun x : Stepping => x.s.tasks = st.s.tasks) rfl fun _ _ b hb => hb

theorem MergedNeverBack.joinedOf_kept (u : Task) (r : Report) :
    shape (MergedNeverBack.joinedOf u r) = shape u ∧ (MergedNeverBack.joinedOf u r).pullState = u.pullState ∧
      (MergedNeverBack.joinedOf u r).pullMergedIntoIssueBase = u.pullMergedIntoIssueBase ∧
      (MergedNeverBack.joinedOf u r).pass = u.pass ∧ (MergedNeverBack.joinedOf u r).«at» = u.«at» ∧
      (MergedNeverBack.joinedOf u r).state = u.state := by
  unfold MergedNeverBack.joinedOf
  refine forIn_inv (fun t : Task => shape t = shape u ∧ t.pullState = u.pullState ∧
    t.pullMergedIntoIssueBase = u.pullMergedIntoIssueBase ∧ t.pass = u.pass ∧ t.«at» = u.«at» ∧ t.state = u.state)
    ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩ ?_
  intro a _ b hb
  dsimp only
  split
  · exact hb
  · exact hb

theorem KeepsMerged.keepAttestations {a x : Stepping} {ti : Nat} {r : Report} {kept : List Attestation}
    (h : KeepsMerged a x) : KeepsMerged a (keepAttestations x ti r kept) := by
  have hK : KeepsMerged a (MergedNeverBack.keepEvidence x kept) :=
    KeepsMerged.mk h (MergedNeverBack.keepEvidence_tasks x kept)
  rw [MergedNeverBack.keepAttestations_eq]
  split
  · exact hK
  · obtain ⟨h1, h2, h3, h4, h5, h6⟩ :=
      MergedNeverBack.joinedOf_kept ((MergedNeverBack.keepEvidence x kept).s.tasks.getD ti default) r
    exact KeepsMerged.put hK rfl (TaskOK.congr (hK.task ti) h1 h2 h3 h4 h5 h6)

theorem KeepsMerged.approveAttestation {a x : Stepping} {t : Task} {row : Row} (h : KeepsMerged a x) :
    KeepsMergedP a (approveAttestation x t row) := by
  show KeepsMergedP a _
  ok_unfold [Workflow.approveAttestation]
  repeat' km_step

theorem KeepsMerged.rejectedAttestation {a x : Stepping} {t : Task} {row : Row} (h : KeepsMerged a x) :
    KeepsMergedP a (rejectedAttestation x t row) := by
  show KeepsMergedP a _
  ok_unfold [Workflow.rejectedAttestation]
  repeat' km_step

/-! ### A reviewer's round: a rejection that returns names a task not merged to main -/

theorem KeepsMerged.of_tasks {a x y : Stepping} (h : KeepsMerged a x) (ht : y.s.tasks = x.s.tasks) : KeepsMerged a y :=
  ⟨h.1, by rw [ht]; exact h.2.1, fun i => by rw [ht]; exact h.task i⟩

theorem KeepsMerged.tellRejection {a x : Stepping} {t : Task} {row : Row} {other : Nat} (h : KeepsMerged a x) :
    KeepsMerged a (tellRejection x t row other) :=
  KeepsMerged.of_tasks h (tellRejection_tasks x t row other)

set_option maxHeartbeats 1000000 in
/-- A reviewer's round of task `ti`, which stands at a step of its line and which the reference does not hold merged
and passed. A rejection that returns work names a task not on main (`onMain`, the branch S3's copy reads first); a
rejection on work on main moves the task on, or passes its rerun (`rerunPassed`, LEGION 2026-12-18 15:32Z). -/
theorem KeepsMerged.settleRound {a x : Stepping} {ti : Nat} {row : Row} {by_ : String} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} (h : KeepsMerged a x) (hti : ti < x.s.tasks.length)
    (hl : Low a.s ti) (hok : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).2 = true)
    (hN : (x.s.tasks.getD ti default).line.length < 2 ^ 62) :
    KeepsMerged a (settleRound x ti row by_ at' c n w) := by
  have hmove : ∀ X : Stepping, X.s.tasks = x.s.tasks → KeepsMerged a X → ∀ c n w,
      KeepsMerged a (Workflow.moveOn X ti c n w) := fun X hX hk c n w =>
    KeepsMerged.moveOn hk (by rw [hX]; exact hti) hl (by rw [hX]; exact hok) (by rw [hX]; exact hN)
  have hret : ∀ X : Stepping, KeepsMerged a X → onMain (x.s.tasks.getD ti default) = false →
      ∀ rt c reason n w, KeepsMerged a (Workflow.returnWork X ti rt c reason n w) := fun X hk hm rt c reason n w =>
    KeepsMerged.returnWork hk (KeepsMerged.lt h hk hti) (KeepsMerged.own_false_at h hk hm)
  unfold Workflow.settleRound
  dsimp only
  obtain ⟨⟨-, heR⟩, -, -⟩ := rejectedAttestation_shape x (x.s.tasks.getD ti default) row
  obtain ⟨⟨-, heA⟩, -, -⟩ := approveAttestation_shape x (x.s.tasks.getD ti default) row
  have hR : KeepsMerged a (Workflow.rejectedAttestation x (x.s.tasks.getD ti default) row).2 :=
    KeepsMerged.of_tasks h (by rw [heR])
  have htA : (Workflow.approveAttestation x (x.s.tasks.getD ti default) row).2.s.tasks = x.s.tasks := by rw [heA]
  have hP : KeepsMerged a (Workflow.approveAttestation x (x.s.tasks.getD ti default) row).2 := KeepsMerged.of_tasks h htA
  generalize Workflow.rejectedAttestation x (x.s.tasks.getD ti default) row = R at hR ⊢
  generalize Workflow.approveAttestation x (x.s.tasks.getD ti default) row = P at hP htA ⊢
  obtain ⟨rb, R2⟩ := R
  obtain ⟨pb, P2⟩ := P
  dsimp only at hR hP htA ⊢
  repeat' split
  all_goals (try dsimp only [Id.run_pure])
  all_goals first
    | with_reducible exact KeepsMerged.rerunPassed (KeepsMerged.tellRejection h)
    | with_reducible exact hmove _ (tellRejection_tasks _ _ _ _) (KeepsMerged.tellRejection h) _ _ _
    | with_reducible exact KeepsMerged.roundOpens (KeepsMerged.tellRejection hR)
    | with_reducible exact hret _ (KeepsMerged.clearReruns hR) (Bool.eq_false_iff.mpr ‹_›) _ _ _ _ _
    | with_reducible exact hret _ hR (Bool.eq_false_iff.mpr ‹_›) _ _ _ _ _
    | with_reducible exact KeepsMerged.rerunPassed h
    | with_reducible exact KeepsMerged.roundOpens hP
    | with_reducible exact hmove _ htA hP _ _ _
    | with_reducible exact KeepsMerged.roundOpens (KeepsMerged.tellStuckMergeState h)
    | with_reducible exact KeepsMerged.roundOpens (KeepsMerged.stuckRound h)
    | with_reducible exact KeepsMerged.roundOpens h

/-! ### S3: the widened `pull_request` event (the review event, the change), then the round

Each writes at most the reruns of its task (`resetApproval`) and the round's records, but the review event's return out of
the merge, which the fixed copy takes only for work not on main (LEGION 2026-12-18 07:39Z, S3 rule 1; 15:32Z). The
round after reads the reference's `Low` of the task, which the event's guard gives (`roundEvent`, 22:52Z). -/

theorem KeepsMerged.resetApproval {a x : Stepping} {ti : Nat} {why : String} {stale : List Int64}
    (h : KeepsMerged a x) : KeepsMerged a (resetApproval x ti why stale) := by
  ok_unfold [Workflow.resetApproval]
  repeat' km_step

theorem KeepsMerged.resetOn {a x : Stepping} {ti : Nat} {o : OwnEvent} (h : KeepsMerged a x) :
    KeepsMerged a (resetOn x ti o) := by
  ok_unfold [Workflow.resetOn]
  repeat' km_step

theorem KeepsMerged.startApproval {a x : Stepping} {d : ReviewDecision} {rv : Review} (h : KeepsMerged a x) :
    KeepsMerged a (startApproval x d rv) := by
  ok_unfold [Workflow.startApproval]
  repeat' km_step

theorem KeepsMerged.decideEach {a x : Stepping} {t : Task} {rv : Review} {d : ReviewDecision} {own : Bool} {li : Nat}
    {linked : Bool} {entry : Run} (h : KeepsMerged a x) : KeepsMerged a (decideEach x t rv d own li linked entry) := by
  ok_unfold [Workflow.decideEach]
  repeat' km_step

theorem KeepsMerged.changeOn {a x : Stepping} {ti : Nat} {p : PullRequestEvent} (h : KeepsMerged a x) :
    KeepsMerged a (changeOn x ti p) := by
  ok_unfold [Workflow.changeOn]
  repeat' km_step

set_option maxHeartbeats 4000000 in
/-- The review event: its return out of the merge (`clearReruns`, `returnWork`) names the task at `ti`, which stands and
is not on main (the fixed copy tells the reviewer instead on work on main). -/
theorem KeepsMerged.reviewOn {a x : Stepping} {ti : Nat} {rv : Review} (h : KeepsMerged a x)
    (hti : ti < x.s.tasks.length) : KeepsMerged a (reviewOn x ti rv) := by
  ok_unfold [Workflow.reviewOn]
  repeat' km_step
  all_goals first
    | exact KeepsMerged.lt h (by repeat' km_step) hti
    | exact KeepsMerged.own_false_at h (by repeat' km_step) (Bool.eq_false_iff.mpr ‹_›)

/-- The round after a pull request's event, where the reference does not hold the task at `ti` merged and passed: its
round settles where it stands (at a step of its line), then its wait on GitHub. -/
theorem KeepsMerged.roundAfter {a x : Stepping} {ti : Nat} {by_ : String} (h : KeepsMerged a x)
    (hti : ti < x.s.tasks.length) (hl : Low a.s ti) (hL : ∀ u ∈ a.s.tasks, u.line.length < 2 ^ 62) :
    KeepsMerged a (roundAfter x ti by_) := by
  ok_unfold [Workflow.roundAfter]
  repeat' km_step
  all_goals first
    | exact hl
    | exact hti
    | (split <;> exact hti)
    | exact KeepsMerged.line_lt h hti hL
    | (split <;> exact KeepsMerged.line_lt h hti hL)
    | exact MergedNeverBack.stepAt_of_roundStands ‹_›
    | (split <;> exact MergedNeverBack.stepAt_of_roundStands ‹_›)

/-! ### The settle of the attestations: a rejoin names a task not merged to main, a move one that runs -/

/-- The body of `settleAttestations`'s loop in the fixed copy's own words (`GateRules.settleBody` reads the loop
before LEGION's guards of 2026-12-17 22:52Z). -/
def MergedNeverBack.settleBody (settled : State) (t : Task) (st : Stepping) : Id (ForInStep Stepping) := do
  let (ti, _) := taskIndex st.s.tasks t.id
  let (_, ready) := joinInputs settled.tasks t
  if !implements t && !onMain t && ready &&
      (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
      !joinedCurrent settled.tasks t then
    return .yield (rejoinAttester st ti)
  let (step, ok) := stepAt t t.«at»
  if t.state != TaskRunning || t.wait != WaitAttestation || !ready || !ok then
    return .yield st
  let row := rowAt st.s.rows t.id t.«at» step.role
  if row.completed == 0 && (row.decision.state != DecisionApproved || row.decision.person) then
    return .yield st
  let rejected := row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested
  if !implements t && !onMain t && (rejected || !joinedCurrent settled.tasks t) then
    return .yield (rejoinAttester st ti)
  if step.phase == Reviewing && !onMain t &&
      !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead) then
    return .yield st
  if step.phase == Merging && !t.reruns.isEmpty then
    return .yield st
  let (word, writer) := handoffOf step.phase
  let word := if writer != row.role then "" else word
  let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
  let (ended, worked) := endingOf st.s t step.phase row entry
  return .yield (moveOn st ti { word, version := row.version, role := row.role, session := row.session,
                                head := row.commit, verdict := row.verdict, summary := row.summary,
                                body := row.report } ended worked)

theorem MergedNeverBack.settleAttestations_eq (st : Stepping) :
    settleAttestations st = if (!st.s.attests || st.s.lingers) = true then st
      else Id.run (forIn (finishAttested st).s.tasks (finishAttested st)
        (MergedNeverBack.settleBody (finishAttested st).s)) := by
  unfold settleAttestations
  rfl

/-- One pass of the loop: it leaves the stepping, rejoins a task not merged to main, or moves on a task that runs at a
step of its line. -/
theorem MergedNeverBack.settleBody_cases (settled : State) (t : Task) (st : Stepping) :
    ∃ y, MergedNeverBack.settleBody settled t st = ForInStep.yield y ∧
      (y = st ∨ onMainByOwnPullRequest t = false ∧ y = rejoinAttester st (taskIndex st.s.tasks t.id).1 ∨
        t.state = TaskRunning ∧ (stepAt t t.«at»).2 = true ∧
          ∃ c e w, y = moveOn st (taskIndex st.s.tasks t.id).1 c e w) := by
  unfold MergedNeverBack.settleBody
  simp only [Id.run_pure, Id.run_bind, bind, pure]
  repeat' split
  all_goals first
    | exact ⟨_, rfl, Or.inl rfl⟩
    | (rename_i hc
       refine ⟨_, rfl, Or.inr (Or.inl ⟨MergedNeverBack.own_false ?_, rfl⟩)⟩
       simp only [Bool.and_eq_true, Bool.not_eq_true'] at hc
       first | exact hc.1.1.1.2 | exact hc.1.2 | (simp_all))
    | (refine ⟨_, rfl, Or.inr (Or.inr ⟨?_, ?_, _, _, _, rfl⟩)⟩ <;> simp_all)

/-- The settle of the attestations, from a stepping the walk reached, the reference's lines shorter than `2 ^ 62`
steps. -/
theorem KeepsMerged.settleAttestations {a x : Stepping} (h : KeepsMerged a x)
    (hL : ∀ u ∈ a.s.tasks, u.line.length < 2 ^ 62) : KeepsMerged a (settleAttestations x) := by
  rw [MergedNeverBack.settleAttestations_eq]
  split
  · exact h
  have hF : KeepsMerged a (Workflow.finishAttested x) := KeepsMerged.finishAttested h
  generalize hS : Workflow.finishAttested x = S at hF ⊢
  have hNS : (S.s.tasks.map (·.id)).Nodup := hF.nodup
  let P : List Task → Stepping → Prop := fun done y =>
    KeepsMerged a y ∧ ∀ u ∈ S.s.tasks, u.id ∉ done.map (·.id) →
      (y.s.tasks.getD (taskIndex y.s.tasks u.id).1 default).«at» = u.«at»
  have hP : P S.s.tasks (Id.run (forIn S.s.tasks S (MergedNeverBack.settleBody S.s))) := by
    refine Rows.forIn_prefix S.s.tasks S (MergedNeverBack.settleBody S.s) P ⟨hF, fun u hu _ => by
      rw [MergedNeverBack.getD_index_of_mem hNS hu]⟩ ?_
    intro done t rest y hl ⟨hy, hat⟩
    have ht : t ∈ S.s.tasks := by rw [hl]; simp
    have hnd : (done ++ t :: rest).map (·.id) |>.Nodup := by rw [← hl]; exact hNS
    have htd : t.id ∉ done.map (·.id) := by
      intro hm
      simp only [List.map_append, List.map_cons] at hnd
      exact (List.nodup_append.1 hnd).2.2 _ hm _ (List.mem_cons_self) rfl
    have hfound : t.id ∈ y.s.tasks.map (·.id) := by rw [hy.ids, ← hF.ids]; exact List.mem_map_of_mem ht
    obtain ⟨hti, hid⟩ := Rows.taskIndex_mem hfound
    have hSt : S.s.tasks.getD (taskIndex S.s.tasks t.id).1 default = t := MergedNeverBack.getD_index_of_mem hNS ht
    have hidx : (taskIndex y.s.tasks t.id).1 = (taskIndex a.s.tasks t.id).1 := by rw [hy.index]
    have hidxS : (taskIndex S.s.tasks t.id).1 = (taskIndex a.s.tasks t.id).1 := by rw [hF.index]
    -- the other tasks keep their places under a write of task `t`'s index
    have hother : ∀ y' : Stepping, SettleFrame.Frame (taskIndex y.s.tasks t.id).1 y y' →
        ∀ u ∈ S.s.tasks, u.id ∉ (done ++ [t]).map (·.id) →
          (y'.s.tasks.getD (taskIndex y'.s.tasks u.id).1 default).«at» = u.«at» := by
      intro y' hfr u hu hud
      have hud' : u.id ∉ done.map (·.id) := fun hm => hud (by simp only [List.map_append]; exact List.mem_append_left _ hm)
      have hne : u.id ≠ t.id := fun he => hud (by simp [he])
      have hix : taskIndex y'.s.tasks u.id = taskIndex y.s.tasks u.id := taskIndex_ids hfr.1.2.2.1 u.id
      rw [hix]
      have hfu : u.id ∈ y.s.tasks.map (·.id) := by rw [hy.ids, ← hF.ids]; exact List.mem_map_of_mem hu
      obtain ⟨hui, huid⟩ := Rows.taskIndex_mem hfu
      have hij : (taskIndex y.s.tasks u.id).1 ≠ (taskIndex y.s.tasks t.id).1 := by
        intro he; rw [he, hid] at huid; exact hne huid.symm
      rcases hfr.2 _ hij with e | ⟨-, e⟩ <;> rw [e] <;> exact hat u hu hud'
    obtain ⟨y', hb, hc⟩ := MergedNeverBack.settleBody_cases S.s t y
    refine ⟨y', hb, ?_⟩
    rcases hc with rfl | ⟨hm, rfl⟩ | ⟨hrun, hok, c, e, w, rfl⟩
    · exact ⟨hy, fun u hu hud => hat u hu (fun hm => hud (by simp only [List.map_append]; exact List.mem_append_left _ hm))⟩
    · refine ⟨KeepsMerged.rejoinAttester hy (by rw [MergedNeverBack.onMain_at hF hy ht, hm]), ?_⟩
      exact hother _ (SettleFrame.rejoin_frame y _).1
    · have hlow : Low a.s (taskIndex y.s.tasks t.id).1 := by
        have := TaskOK.low_of (hF.task (taskIndex S.s.tasks t.id).1) (by rw [hSt]; exact stepsPassed_running hrun)
        rwa [hidxS, ← hidx] at this
      have hat' : (y.s.tasks.getD (taskIndex y.s.tasks t.id).1 default).«at» = t.«at» := hat t ht htd
      have hline : (y.s.tasks.getD (taskIndex y.s.tasks t.id).1 default).line = t.line := by
        have h1 := (hy.task (taskIndex y.s.tasks t.id).1).1.1
        have h2 := (hF.task (taskIndex S.s.tasks t.id).1).1.1
        rw [hSt, hidxS, ← hidx] at h2
        exact (shape_eq (h1.trans h2.symm)).2.2
      have hok' : (stepAt (y.s.tasks.getD (taskIndex y.s.tasks t.id).1 default)
          (y.s.tasks.getD (taskIndex y.s.tasks t.id).1 default).«at»).2 = true := by
        rw [hat', Rows.stepAt_congr hline]; exact hok
      have hN : (y.s.tasks.getD (taskIndex y.s.tasks t.id).1 default).line.length < 2 ^ 62 := by
        have hsh := (hy.task (taskIndex y.s.tasks t.id).1).1.1
        have hli := (shape_eq hsh).2.2
        rw [hli]
        have hai : (taskIndex y.s.tasks t.id).1 < a.s.tasks.length := by rw [← hy.2.1]; exact hti
        exact hL _ (Rows.getD_mem hai)
      refine ⟨KeepsMerged.moveOn hy hti hlow hok' hN, ?_⟩
      exact hother _ (SettleFrame.moveOn_frame y _ c e w hti hy.nodup).1
  exact hP.1

end Workflow
