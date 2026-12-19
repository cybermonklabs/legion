import Cores.Workflow.DoneKeptWalk

/-!
# No start stays owed where its task does not stand: the walk

LEGION's decision of 2026-12-19 04:37:14Z (#10082 design row 3): no obligation outlives its task's standing.
`OwesAtStanding s`: each start `Owed` holds is owed at the place of every task of its id (Proofs.lean, section "No
start stays owed at the place a move leaves"). The statement over every step is `OwesAtStandingStep.lean`.

`KeepsOwes a b`: `b` keeps `a`'s task ids, in order (`a`'s distinct), and `OwesAtStanding` holds of `b`. Every
function of the copy keeps it (`KeepsOwes.f` for each function `f`, through its body by `ko_step`, the dispatch of
`kp_step` in `DoneKeptWalk.lean`), with what each needs of its arguments. The relation reads the stepping it reaches,
not the reference, so what a function needs of a task it is handed is read at its own input:

- a write of a task at index `i` (`putTask`) keeps the id and the place there (`PutOK`), or keeps the id and writes a
  task every owe of whose id stands at its place (`PutFit`): the moves, below;
- an owe (`owe`) is of a task that stands at the owe's place: every task of its id stands there (`StandsAt`). The
  copy owes in two places: a move's entry (`enterReady`), at the place of the task it reads by its id
  (`EnterAt`: the task at its id's index has its id and place), and rule 8c's re-owe of a stale entry, at the place
  `runsFreeAt` reads the task at;
- `enter`, `enterReady`, `waitAgent`, `takeMerge` and `holdsStart` are handed a task `EnterAt` holds of; `holdRetro` and
  `awaitChildren` a task `PutOK` holds of at their index.

The moves write a task at another place, each from a stepping that holds no owe of its id at the place it leaves:

- `moveOn` moots every owe of the task at its place, and the task stands at its place, so no owe of its id is left
  (`moveOn_fit`, through the site lemma `moveOn_leaves_place`);
- `returnWork` and `returnInput` (`returnInputStep`, `returnMoved`) leave through `leftFrom` (`returnWork_fit`,
  `KeepsOwes.returned`, through `fit_leavesFor` and the site lemmas `returnWork_leaves_place` and
  `returnInput_leaves_place`): to another place, every owe of the task at its place is mooted; to its own place the task
  keeps its place;
- `rejoinAttester` moots every owe of its task (`fit_moot_task`).
-/

namespace Workflow

set_option linter.unusedSimpArgs false

/-- No start stays owed where its task does not stand: each start `Owed` holds is owed at the place of every task of
its id (LEGION's decision of 2026-12-19 04:37:14Z, #10082 design row 3). -/
def OwesAtStanding (s : State) : Prop :=
  ∀ o ∈ s.owed, ∀ t ∈ s.tasks, o.task = t.id → o.place = t.«at»

namespace OwesStanding

/-- Each owe of `T`'s id in `s` stands at `T`'s place: `T` may be written over the task of its id. -/
def OwesFit (s : State) (T : Task) : Prop := ∀ o ∈ s.owed, o.task = T.id → o.place = T.«at»

/-- Every task of `s` of the id `task` stands at `place`: a start of `task` at `place` may be owed. -/
def StandsAt (s : State) (task : String) (place : Int64) : Prop := ∀ u ∈ s.tasks, u.id = task → u.«at» = place

/-- `T`, written at index `i` of `x`, keeps the id and the place of the task there. -/
def PutOK (x : Stepping) (i : Nat) (T : Task) : Prop :=
  i < x.s.tasks.length → T.id = (x.s.tasks.getD i default).id ∧ T.«at» = (x.s.tasks.getD i default).«at»

/-- `T`, written at index `i` of `x` that holds no start owed where its task does not stand, keeps the id of the task
there, and each owe of its id stands at its place. -/
def PutFit (x : Stepping) (i : Nat) (T : Task) : Prop :=
  OwesAtStanding x.s → i < x.s.tasks.length → T.id = (x.s.tasks.getD i default).id ∧ OwesFit x.s T

/-- `t`, handed to an entry from `x`: the task at its id's index has its id and place. Irreducible, so that the
unifier never unfolds it into the `taskIndex` it reads while a closer tries a lemma. -/
@[irreducible] def EnterAt (x : Stepping) (t : Task) : Prop := PutOK x (taskIndex x.s.tasks t.id).1 t

theorem EnterAt.putOK {x : Stepping} {t : Task} (ht : EnterAt x t) : PutOK x (taskIndex x.s.tasks t.id).1 t := by
  unfold EnterAt at ht
  exact ht

theorem EnterAt.ofPutOK {x : Stepping} {t : Task} (ht : PutOK x (taskIndex x.s.tasks t.id).1 t) : EnterAt x t := by
  unfold EnterAt
  exact ht

theorem getD_mem {l : List Task} {i : Nat} (h : i < l.length) : l.getD i default ∈ l := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem h, Option.getD_some]
  exact List.getElem_mem h

theorem taskIndex_lt (l : List Task) (id : String) (hne : l ≠ []) : (taskIndex l id).1 < l.length :=
  (taskIndex_getD_self (id := id) hne).2

theorem PutOK.congr {x : Stepping} {i : Nat} {t T : Task} (h : PutOK x i t) (hid : T.id = t.id)
    (hat : T.«at» = t.«at») : PutOK x i T := fun hi => ⟨hid.trans (h hi).1, hat.trans (h hi).2⟩

theorem PutOK.same {x y : Stepping} {i : Nat} {T : Task} (h : PutOK x i T) (he : y.s.tasks = x.s.tasks) :
    PutOK y i T := by
  unfold PutOK
  rw [he]
  exact h

/-- A task written over the task of its id at its place fits every owe of its id. -/
theorem PutFit.ofOK {x : Stepping} {i : Nat} {T : Task} (h : PutOK x i T) : PutFit x i T := fun hO hi =>
  ⟨(h hi).1, fun o hoS hid => by rw [(h hi).2]; exact hO o hoS _ (getD_mem hi) (hid.trans (h hi).1)⟩

/-- A task of the id of a task `EnterAt` holds of, at its place, written at that id's index. -/
theorem PutOK.ofEnterAt {x : Stepping} {t T : Task} (ht : EnterAt x t) (hid : T.id = t.id) (hat : T.«at» = t.«at») :
    PutOK x (taskIndex x.s.tasks t.id).1 T :=
  PutOK.congr ht.putOK hid hat

theorem EnterAt.congr {x : Stepping} {t t' : Task} (ht : EnterAt x t) (hid : t'.id = t.id) (hat : t'.«at» = t.«at») :
    EnterAt x t' := by
  apply EnterAt.ofPutOK
  rw [hid]
  exact PutOK.congr ht.putOK hid hat

theorem EnterAt.same {x y : Stepping} {t : Task} (ht : EnterAt x t) (he : y.s.tasks = x.s.tasks) : EnterAt y t := by
  apply EnterAt.ofPutOK
  rw [he]
  exact PutOK.same ht.putOK he

/-- A task read by its id is at its id's index. -/
theorem EnterAt.fresh_id (x : Stepping) (id : String) :
    EnterAt x (x.s.tasks.getD (taskIndex x.s.tasks id).1 default) := by
  apply EnterAt.ofPutOK
  unfold PutOK
  rw [Rows.taskIndex_getD_self]
  exact fun _ => ⟨rfl, rfl⟩

/-- With distinct ids, a task read at an index is at its id's index; on an empty list, any index reads the zero task,
whose index is past the list. -/
theorem EnterAt.fresh_at {x : Stepping} {i : Nat} (hN : (x.s.tasks.map (·.id)).Nodup)
    (hi : x.s.tasks ≠ [] → i < x.s.tasks.length) : EnterAt x (x.s.tasks.getD i default) := by
  apply EnterAt.ofPutOK
  unfold PutOK
  by_cases hne : x.s.tasks = []
  · rw [hne]
    intro h
    exact absurd h (by simp)
  · rw [Rows.taskIndex_nodup hN (hi hne)]
    exact fun _ => ⟨rfl, rfl⟩

/-- A task written at index `i`, its id the one there, is at its id's index after the write. -/
theorem EnterAt.put_self {x : Stepping} {S : State} {E : List Effect} {at' : Core.Time} {i : Nat} {T : Task}
    (hN : (x.s.tasks.map (·.id)).Nodup) (ht : S.tasks = putTask x.s.tasks i T)
    (hid : i < x.s.tasks.length → T.id = (x.s.tasks.getD i default).id)
    (hi : x.s.tasks ≠ [] → i < x.s.tasks.length) : EnterAt { s := S, effects := E, «at» := at' } T := by
  apply EnterAt.ofPutOK
  unfold PutOK
  show (taskIndex S.tasks T.id).1 < S.tasks.length →
    T.id = (S.tasks.getD (taskIndex S.tasks T.id).1 default).id ∧
      T.«at» = (S.tasks.getD (taskIndex S.tasks T.id).1 default).«at»
  by_cases hne : x.s.tasks = []
  · rw [ht, putTask, hne]
    intro h
    exact absurd h (by simp)
  have hlt := hi hne
  have hids : S.tasks.map (·.id) = x.s.tasks.map (·.id) := by rw [ht, putTask]; exact ids_set (hid hlt)
  have hix : (taskIndex S.tasks T.id).1 = i := by
    rw [SettleAttest.taskIndex_ids hids, hid hlt, Rows.taskIndex_nodup hN hlt]
  rw [hix, ht, putTask, C5Frames.getD_set_self hlt]
  exact fun _ => ⟨rfl, rfl⟩

theorem StandsAt.same {s s' : State} {task : String} {place : Int64} (h : StandsAt s task place)
    (he : s'.tasks = s.tasks) : StandsAt s' task place := by
  unfold StandsAt
  rw [he]
  exact h

/-- With distinct ids, a task at its id's index stands where every task of its id stands. -/
theorem standsAt_of_enterAt {x : Stepping} {t : Task} (hN : (x.s.tasks.map (·.id)).Nodup) (ht : EnterAt x t) :
    StandsAt x.s t.id t.«at» := by
  intro u hu hid
  obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hu
  have hgj : x.s.tasks.getD j default = x.s.tasks[j] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some]
  have hix : (taskIndex x.s.tasks t.id).1 = j := by
    rw [← hid, ← hgj]
    exact Rows.taskIndex_nodup hN hj
  have h := ht.putOK (by rw [hix]; exact hj)
  rw [hix, hgj] at h
  exact h.2.symm

end OwesStanding

open OwesStanding

/-- `b` keeps `a`'s task ids, in order, `a`'s distinct, and holds no start owed where its task does not stand. -/
def KeepsOwes (a b : Stepping) : Prop :=
  (a.s.tasks.map (·.id)).Nodup ∧ b.s.tasks.map (·.id) = a.s.tasks.map (·.id) ∧ OwesAtStanding b.s

theorem KeepsOwes.refl (a : Stepping) (hN : (a.s.tasks.map (·.id)).Nodup) (hO : OwesAtStanding a.s) :
    KeepsOwes a a :=
  ⟨hN, rfl, hO⟩

theorem KeepsOwes.nodup {a b : Stepping} (h : KeepsOwes a b) : (b.s.tasks.map (·.id)).Nodup := by
  rw [h.2.1]; exact h.1

theorem KeepsOwes.inv {a b : Stepping} (h : KeepsOwes a b) : OwesAtStanding b.s := h.2.2

theorem KeepsOwes.index {a b : Stepping} (h : KeepsOwes a b) (id : String) :
    taskIndex b.s.tasks id = taskIndex a.s.tasks id :=
  SettleAttest.taskIndex_ids h.2.1 id

theorem KeepsOwes.length {a b : Stepping} (h : KeepsOwes a b) : b.s.tasks.length = a.s.tasks.length := by
  simpa using congrArg List.length h.2.1

/-- A task read from a stepping the walk reaches at the index another such stepping finds for an id is at its id's
index. -/
theorem OwesStanding.EnterAt.fresh_index {a x y : Stepping} {id : String} (hx : KeepsOwes a x) (hy : KeepsOwes a y) :
    EnterAt x (x.s.tasks.getD (taskIndex y.s.tasks id).1 default) := by
  rw [hy.index, ← hx.index]
  exact EnterAt.fresh_id x id

/-- `EnterAt.put_self`, its distinct ids read after the write, from a stepping the walk reaches. -/
theorem OwesStanding.EnterAt.put_self' {a x : Stepping} {S : State} {E : List Effect} {at' : Core.Time} {i : Nat}
    {T : Task} (hS : KeepsOwes a { s := S, effects := E, «at» := at' }) (ht : S.tasks = putTask x.s.tasks i T)
    (hid : i < x.s.tasks.length → T.id = (x.s.tasks.getD i default).id)
    (hi : x.s.tasks ≠ [] → i < x.s.tasks.length) : EnterAt { s := S, effects := E, «at» := at' } T := by
  have hN : (x.s.tasks.map (·.id)).Nodup := by
    have h1 : (S.tasks.map (·.id)).Nodup := hS.nodup
    by_cases hlt : i < x.s.tasks.length
    · rwa [ht, putTask, ids_set (hid hlt)] at h1
    · rwa [ht, putTask, List.set_eq_of_length_le (by omega)] at h1
  exact EnterAt.put_self hN ht hid hi

/-- A record update that keeps the tasks and drops owes, if any. -/
theorem KeepsOwes.sub {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : KeepsOwes a x)
    (ht : S.tasks = x.s.tasks) (ho : ∀ o ∈ S.owed, o ∈ x.s.owed) : KeepsOwes a { s := S, effects := E, «at» := t } := by
  refine ⟨h.1, ?_, fun o hoS u hu hid => h.2.2 o (ho o hoS) u ?_ hid⟩
  · show S.tasks.map _ = _
    rw [ht]; exact h.2.1
  · have hu' : u ∈ S.tasks := hu
    rw [ht] at hu'
    exact hu'

/-- A record update that keeps the tasks and the owes. -/
theorem KeepsOwes.mk {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : KeepsOwes a x)
    (ht : S.tasks = x.s.tasks) (ho : S.owed = x.s.owed) : KeepsOwes a { s := S, effects := E, «at» := t } :=
  KeepsOwes.sub h ht fun o hoS => by rw [← ho]; exact hoS

/-- A record update that writes one task `PutFit` holds of, keeping the owes. -/
theorem KeepsOwes.putFit {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {i : Nat} {T : Task}
    (h : KeepsOwes a x) (ht : S.tasks = putTask x.s.tasks i T) (ho : S.owed = x.s.owed) (hT : PutFit x i T) :
    KeepsOwes a { s := S, effects := E, «at» := t } := by
  by_cases hi : i < x.s.tasks.length
  · refine ⟨h.1, ?_, fun o hoS u hu hid => ?_⟩
    · show S.tasks.map _ = _
      rw [ht, putTask, ids_set (hT h.2.2 hi).1]
      exact h.2.1
    · have hoS' : o ∈ x.s.owed := by rw [← ho]; exact hoS
      have hu' : u ∈ x.s.tasks.set i T := by rw [← putTask, ← ht]; exact hu
      rcases List.mem_or_eq_of_mem_set hu' with hu' | rfl
      · exact h.2.2 o hoS' u hu' hid
      · exact (hT h.2.2 hi).2 o hoS' hid
  · have hS : S.tasks = x.s.tasks := by rw [ht, putTask, List.set_eq_of_length_le (by omega)]
    exact KeepsOwes.mk h hS ho

/-- A record update that writes one task `PutOK` holds of, keeping the owes. -/
theorem KeepsOwes.put {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {i : Nat} {T : Task}
    (h : KeepsOwes a x) (ht : S.tasks = putTask x.s.tasks i T) (ho : S.owed = x.s.owed) (hT : PutOK x i T) :
    KeepsOwes a { s := S, effects := E, «at» := t } :=
  KeepsOwes.putFit h ht ho (PutFit.ofOK hT)

/-! ### What a move writes: a task with no owe of its id at another place

The move sites read the per-site lemmas of Proofs.lean: the stepping a move leaves holds no start of the task at the
place it left (`moveOn_leaves_place`, `returnWork_leaves_place`, `returnInput_leaves_place`, from `Leaves_owed`), and
every start it holds of the task was owed in the stepping before, which holds none where the task does not stand: so no
owe of the task's id is left, and the task fits any place. A return to the task's own place leaves its owes, at the place
the task keeps. -/

/-- After the moot of every owe of `t`'s id, no owe of it is left. -/
theorem fit_moot_task {x : Stepping} {t T : Task} {by_ : Core.Withdrawal} (hid : T.id = t.id) :
    OwesFit (mootOwed x (fun o => o.task == t.id) by_).s T := by
  rw [mootOwed_eq]
  intro o ho hot
  obtain ⟨-, ho2⟩ := List.mem_filter.1 ho
  exfalso
  simp [hot.trans hid] at ho2

/-- `t`, a task of `B` that holds no start owed where its task does not stand, leaving for `d` (`LeavesFor`, the
closed form of `leftFrom`): where the place it leaves holds no start of it (`hleft`), a task of its id at `d` fits what
is left. -/
theorem fit_leavesFor {B : Stepping} {t T : Task} {d : Int64} (hO : OwesAtStanding B.s) (ht : t ∈ B.s.tasks)
    (hid : T.id = t.id) (hd : T.«at» = d)
    (hleft : d ≠ t.«at» → ∀ o ∈ (LeavesFor B t d).s.owed, ¬ (o.task = t.id ∧ o.place = t.«at»)) :
    OwesFit (LeavesFor B t d).s T := by
  intro o ho hot
  have hot' : o.task = t.id := hot.trans hid
  by_cases hsame : d = t.«at»
  · have ho' : o ∈ B.s.owed := by
      unfold LeavesFor at ho
      rw [ite_eq_left hsame] at ho
      exact ho
    rw [hd, hsame]
    exact hO o ho' t ht hot'
  · have ho' : o ∈ (Leaves B t.id t.«at»).s.owed := by
      unfold LeavesFor at ho
      rw [ite_eq_right hsame] at ho
      exact ho
    exact absurd ⟨hot', hO o ((Leaves_owed _ _ _ o).1 ho').1 t ht hot'⟩ (hleft hsame o ho)

/-! ### The functions that keep the tasks -/

theorem KeepsOwes.emit {a x : Stepping} {f : Effect} (h : KeepsOwes a x) : KeepsOwes a (emit x f).2 := by
  rw [emit_eq]; exact KeepsOwes.mk h rfl rfl

theorem KeepsOwes.spend {a x : Stepping} {r : Report} (h : KeepsOwes a x) : KeepsOwes a (spend x r) :=
  KeepsOwes.mk h rfl rfl

/-- An owe of a start of a task that stands at its place. -/
theorem KeepsOwes.owe {a x : Stepping} {k : EffectKind} {o : Owe} (h : KeepsOwes a x)
    (hs : StandsAt x.s o.task o.place) : KeepsOwes a (owe x k o) := by
  rw [owe_eq]
  refine ⟨h.1, h.2.1, fun o' ho' u hu hid => ?_⟩
  rcases List.mem_append.1 ho' with ho' | ho'
  · exact h.2.2 o' ho' u hu hid
  · rw [List.mem_singleton] at ho'
    subst ho'
    exact (hs u hu hid.symm).symm

theorem KeepsOwes.mootOwed {a x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : KeepsOwes a x) :
    KeepsOwes a (mootOwed x m by_) := by
  rw [mootOwed_eq]; exact KeepsOwes.sub h rfl fun o ho => (List.mem_filter.1 ho).1

theorem KeepsOwes.leftFrom {a x : Stepping} {t : Task} {d : Int64} (h : KeepsOwes a x) :
    KeepsOwes a (leftFrom x t d) := by
  unfold Workflow.leftFrom
  split
  · exact KeepsOwes.mootOwed h
  · exact h

theorem KeepsOwes.closeOwed {a x : Stepping} {m : Owed → Bool} {outcome : Core.Outcome} (h : KeepsOwes a x) :
    KeepsOwes a (closeOwed x m outcome) := by
  rw [closeOwed_eq]; exact KeepsOwes.sub h rfl fun o ho => (List.mem_filter.1 ho).1

theorem KeepsOwes.tellEnded {a x : Stepping} {n : Notice} (h : KeepsOwes a x) : KeepsOwes a (tellEnded x n) := by
  unfold Workflow.tellEnded
  split
  · exact KeepsOwes.emit h
  · exact h

theorem KeepsOwes.forgetRunningAgent {a x : Stepping} {task : String} (h : KeepsOwes a x) :
    KeepsOwes a (forgetRunningAgent x task) := by
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq x task
  rw [hra]
  exact KeepsOwes.mk h rfl rfl

theorem KeepsOwes.rememberRunningAgent {a x : Stepping} {t : Task} {step : LineStep} {claim : String}
    (h : KeepsOwes a x) : KeepsOwes a (rememberRunningAgent x t step claim) := by
  obtain ⟨ra, hra⟩ := rememberRunningAgent_eq x t step claim
  rw [hra]
  exact KeepsOwes.mk h rfl rfl

theorem KeepsOwes.rememberHeldRetroAgent {a x : Stepping} {task : String} (h : KeepsOwes a x) :
    KeepsOwes a (rememberHeldRetroAgent x task) := by
  obtain ⟨ra, hra⟩ := rememberHeldRetroAgent_eq x task
  rw [hra]
  exact KeepsOwes.mk h rfl rfl

theorem KeepsOwes.removeAgentWait {a x : Stepping} {i : Nat} (h : KeepsOwes a x) :
    KeepsOwes a (removeAgentWait x i) :=
  KeepsOwes.mk h rfl rfl

theorem KeepsOwes.mootAgentWait {a x : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : KeepsOwes a x) :
    KeepsOwes a (mootAgentWait x i by_) := by
  unfold Workflow.mootAgentWait
  exact KeepsOwes.removeAgentWait (KeepsOwes.emit h)

theorem KeepsOwes.setAgentWaitFailure {a x : Stepping} {episode : Core.EffectID} {failed : FailedInput}
    (h : KeepsOwes a x) : KeepsOwes a (setAgentWaitFailure x episode failed) := by
  rcases setAgentWaitFailure_spec x episode failed with he | ⟨j, w, -, -, he⟩
  · rw [he]; exact h
  · rw [he]; exact KeepsOwes.mk h rfl rfl

theorem KeepsOwes.markAgentWait {a q : Stepping} {from_ : Nat} {id : String} {why : FailedInput}
    (h : KeepsOwes a q) : KeepsOwes a (markAgentWait q from_ id why) := by
  obtain ⟨ws, hws⟩ := markAgentWait_eq q from_ id why
  rw [hws]
  exact KeepsOwes.mk h rfl rfl

theorem KeepsOwes.oweFailedFrom {a x : Stepping} {«from» : Nat} {id : String} {why : FailedInput}
    (h : KeepsOwes a x) : KeepsOwes a { x with effects := oweFailedFrom x.effects «from» id why } :=
  KeepsOwes.mk h rfl rfl

/-! ### The frames the closers read: the functions that write no task -/

theorem mootAgentWait_tasks (x : Stepping) (i : Nat) (by_ : Core.Withdrawal) :
    (mootAgentWait x i by_).s.tasks = x.s.tasks := rfl

theorem removeAgentWait_tasks (x : Stepping) (i : Nat) : (removeAgentWait x i).s.tasks = x.s.tasks := rfl

theorem spend_tasks (x : Stepping) (r : Report) : (spend x r).s.tasks = x.s.tasks := rfl

theorem closeOwed_tasks (x : Stepping) (m : Owed → Bool) (outcome : Core.Outcome) :
    (closeOwed x m outcome).s.tasks = x.s.tasks := by
  rw [closeOwed_eq]

theorem tasks_ite {c : Prop} [Decidable c] (A B : Stepping) :
    (if c then A else B).s.tasks = if c then A.s.tasks else B.s.tasks := by
  split <;> rfl

/-- The tasks of a stepping that a frame function leaves as they were. -/
macro "ko_frame" : tactic => `(tactic| simp only [C5Reach.emit_tasks, C5Reach.tellEnded_tasks,
  C5Reach.mootOwed_tasks, C5Reach.leftFrom_tasks, C5Reach.owe_tasks, C5Reach.forget_tasks, C5Reach.remember_tasks,
  C5Reach.rememberHeld_tasks, C5Reach.mootAgentTask_tasks', Workflow.mootAgentWait_tasks,
  Workflow.removeAgentWait_tasks, Workflow.spend_tasks, Workflow.closeOwed_tasks, Workflow.tasks_ite, ite_self,
  and_self])

/-- `ko_frame` at every hypothesis and the goal. -/
macro "ko_frame_all" : tactic => `(tactic| simp only [C5Reach.emit_tasks, C5Reach.tellEnded_tasks,
  C5Reach.mootOwed_tasks, C5Reach.leftFrom_tasks, C5Reach.owe_tasks, C5Reach.forget_tasks, C5Reach.remember_tasks,
  C5Reach.rememberHeld_tasks, C5Reach.mootAgentTask_tasks', Workflow.mootAgentWait_tasks,
  Workflow.removeAgentWait_tasks, Workflow.spend_tasks, Workflow.closeOwed_tasks, Workflow.tasks_ite, ite_self,
  and_self] at *)

/-- One closer of `PutOK x i T`: a task read at `i` from a stepping whose tasks are `x`'s, its id and place kept; or a
task of the id and place of a task `PutOK` or `EnterAt` holds of in the context. No closer asks the unifier to compare
two steppings: the frames rewrite one into the other first (`ko_frame`), and each lemma is matched at reducible
transparency, so a failed match never unfolds the copy. Each alternative is a plain sequence: a bullet would log its
failure and let `first` take the alternative as closed. -/
macro "ko_put1" : tactic => `(tactic| first
  | (intro _; ko_frame; done)
  | (apply Workflow.OwesStanding.PutOK.same; apply Workflow.OwesStanding.PutOK.congr; with_reducible assumption;
     with_reducible rfl; with_reducible rfl; ko_frame; done)
  | (with_reducible apply Workflow.OwesStanding.PutOK.ofEnterAt; apply Workflow.OwesStanding.EnterAt.same;
     with_reducible assumption; ko_frame; with_reducible rfl; with_reducible rfl; done))

/-- Closes `PutOK x i T` by `ko_put1`, or each task of a written `if` by it. -/
macro "ko_putok" : tactic => `(tactic| first | ko_put1 | (split <;> ko_put1))

/-- Closes `EnterAt x t` of a task read by its id, or at the index of its id, from a stepping whose tasks are `x`'s or
that the walk reaches, its id and place kept; of the id and place of a task `EnterAt` holds of in the context; or of
a task written at the index of its id. `done` checks every goal, so a step that leaves siblings runs `focus`ed. -/
macro "ko_enter" : tactic => `(tactic| first
  | (with_reducible apply Workflow.OwesStanding.EnterAt.fresh_index; with_reducible assumption;
     with_reducible assumption)
  | (apply Workflow.OwesStanding.EnterAt.same; with_reducible exact Workflow.OwesStanding.EnterAt.fresh_id _ _;
     ko_frame; done)
  | (apply Workflow.OwesStanding.EnterAt.same; apply Workflow.OwesStanding.EnterAt.congr;
     with_reducible exact Workflow.OwesStanding.EnterAt.fresh_id _ _; with_reducible rfl; with_reducible rfl;
     ko_frame; done)
  | (apply Workflow.OwesStanding.EnterAt.same; with_reducible assumption; ko_frame; done)
  | (apply Workflow.OwesStanding.EnterAt.same; apply Workflow.OwesStanding.EnterAt.congr;
     with_reducible assumption; with_reducible rfl; with_reducible rfl; ko_frame; done)
  | (with_reducible apply Workflow.OwesStanding.EnterAt.put_self'; with_reducible assumption; with_reducible rfl;
     (focus (intro _; ko_frame; done)); intro hne; (try ko_frame_all);
     with_reducible exact Workflow.OwesStanding.taskIndex_lt _ _ hne))

/-! ### Through the copy's `do` blocks: `kp_step`'s combinators (`DoneKeptWalk.lean`), for `KeepsOwes` -/

def KeepsOwesP (a : Stepping) (p : Bool × Stepping) : Prop := KeepsOwes a p.2

def KeepsOwesStep (a : Stepping) : ForInStep Stepping → Prop
  | .yield y => KeepsOwes a y
  | .done y => KeepsOwes a y

def KeepsOwesStepM (a : Stepping) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => KeepsOwes a z.1
  | .done z => KeepsOwes a z.1

def OptKeepsOwes (a : Stepping) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → KeepsOwesP a r

def OptKeepsOwesStep (a : Stepping) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptKeepsOwes a z.1
  | .done z => OptKeepsOwes a z.1

theorem ko_ite {a x y : Stepping} {c : Prop} [Decidable c] (hx : KeepsOwes a x) (hy : KeepsOwes a y) :
    KeepsOwes a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem ko_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id Stepping} (hm : KeepsOwes a m)
    (hk : ∀ y, KeepsOwes a y → KeepsOwes a (k y)) : KeepsOwes a (m >>= k) := hk _ hm

theorem koP_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : KeepsOwes a m)
    (hk : ∀ y, KeepsOwes a y → KeepsOwesP a (k y)) : KeepsOwesP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem ko_pure {a x : Stepping} (h : KeepsOwes a x) : KeepsOwes a (Pure.pure x : Id Stepping) := h

theorem ko_run {a : Stepping} {x : Id Stepping} (h : KeepsOwes a x) : KeepsOwes a (Id.run x) := h

theorem koP_run {a : Stepping} {x : Id (Bool × Stepping)} (h : KeepsOwesP a x) : KeepsOwesP a (Id.run x) := h

theorem koP_pure {a x : Stepping} {b : Bool} (h : KeepsOwes a x) :
    KeepsOwesP a (Pure.pure (b, x) : Id (Bool × Stepping)) := h

theorem koP_mk {a x : Stepping} {b : Bool} (h : KeepsOwes a x) : KeepsOwesP a (b, x) := h

theorem koP_ite {a : Stepping} {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : KeepsOwesP a x)
    (hy : KeepsOwesP a y) : KeepsOwesP a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem ko_forIn {α : Type} {a init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsOwes a init) (hf : ∀ x ∈ l, ∀ y, KeepsOwes a y → KeepsOwesStep a (f x y)) :
    KeepsOwes a (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem ko_forIn_range {a init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsOwes a init) (hf : ∀ x, ∀ y, KeepsOwes a y → KeepsOwesStep a (f x y)) :
    KeepsOwes a (forIn [:n] init f) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact ko_forIn h0 fun x _ y hy => hf x y hy

theorem ko_forIn_fst {α β : Type} {a : Stepping} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : KeepsOwes a init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, KeepsOwes a y.1 → KeepsOwesStepM a (f x y)) :
    KeepsOwes a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem ko_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : KeepsOwes a (Id.run m).1) (hk : ∀ y : Stepping × β, KeepsOwes a y.1 → KeepsOwes a (k y)) :
    KeepsOwes a (m >>= k : Id Stepping) := hk _ hm

theorem koStepM_yield {β : Type} {a x : Stepping} {b : β} (h : KeepsOwes a x) :
    KeepsOwesStepM a (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := h

theorem koStepM_done {β : Type} {a x : Stepping} {b : β} (h : KeepsOwes a x) :
    KeepsOwesStepM a (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := h

theorem koStepM_yield_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsOwes a y.1) :
    KeepsOwesStepM a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem koStepM_done_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsOwes a y.1) :
    KeepsOwesStepM a (Pure.pure (ForInStep.done y) : Id _) := h

theorem koStep_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)}
    (hm : KeepsOwes a m) (hk : ∀ y, KeepsOwes a y → KeepsOwesStep a (k y)) :
    KeepsOwesStep a (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem koStep_yield {a y : Stepping} (h : KeepsOwes a y) :
    KeepsOwesStep a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem koStep_done {a y : Stepping} (h : KeepsOwes a y) : KeepsOwesStep a (Pure.pure (ForInStep.done y) : Id _) := h

theorem koStep_ite {a : Stepping} {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : KeepsOwesStep a x)
    (hy : KeepsOwesStep a y) : KeepsOwesStep a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem optKo_forIn {α β : Type} {a : Stepping} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptKeepsOwes a init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptKeepsOwes a y.1 → OptKeepsOwesStep a (f x y)) :
    OptKeepsOwes a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem koP_bind_early {β : Type} {a : Stepping} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptKeepsOwes a (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptKeepsOwes a y.1 → KeepsOwesP a (k y)) :
    KeepsOwesP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem optKoStep_done {β : Type} {a x : Stepping} {b : Bool} {c : β} (h : KeepsOwes a x) :
    OptKeepsOwesStep a (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optKoStep_yield_none {β : Type} {a : Stepping} {c : β} :
    OptKeepsOwesStep a (Pure.pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optKoStep_yield_same {β : Type} {a : Stepping} {o : Option (Bool × Stepping)} {c : β}
    (h : OptKeepsOwes a o) : OptKeepsOwesStep a (Pure.pure (ForInStep.yield (o, c)) : Id _) := h

theorem optKo_some {a : Stepping} {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptKeepsOwes a o)
    (hr : o = some r) : KeepsOwesP a (Pure.pure r : Id (Bool × Stepping)) := h r hr

theorem optKo_none {a : Stepping} : OptKeepsOwes a none := by
  intro r hr
  cases hr

set_option hygiene false in
open Lean Elab Tactic Meta in
/-- One step of `KeepsOwes` and its kin by the head of the term the goal names: `kp_step`'s dispatch
(`DoneKeptWalk.lean`), with the lemma `KeepsOwes.f` for each function `f` of the copy, a record update by
`KeepsOwes.mk` or, where it writes a task, `KeepsOwes.put` (its id and place kept, `ko_putok`) or `KeepsOwes.putFit`,
and the closers `ko_putok` and `ko_enter` for what a function needs of a task it is handed. What they do not close is
left to the caller. -/
elab "ko_step" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do throwError "ko_step: no step for the goal {tgt}"
  let pred := tgt.getAppFn.constName?
  if pred == some ``Workflow.OwesStanding.PutOK then
    evalTactic (← `(tactic| ko_putok))
    return
  if pred == some ``Workflow.OwesStanding.EnterAt then
    evalTactic (← `(tactic| ko_enter))
    return
  if pred == some ``Workflow.OwesStanding.PutFit then
    evalTactic (← `(tactic| (refine Workflow.OwesStanding.PutFit.ofOK ?_; ko_putok)))
    return
  unless pred == some ``Workflow.KeepsOwes || pred == some ``Workflow.KeepsOwesP ||
      pred == some ``Workflow.KeepsOwesStep || pred == some ``Workflow.KeepsOwesStepM ||
      pred == some ``Workflow.OptKeepsOwes || pred == some ``Workflow.OptKeepsOwesStep do
    throwError "ko_step: no step for the goal {tgt}"
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if pred == some ``Workflow.KeepsOwes && tgt.appFn!.appArg!.consumeMData == x then
    evalTactic (← `(tactic| (refine KeepsOwes.refl _ ?_ ?_ <;> assumption)))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``Workflow.OptKeepsOwes then
    evalTactic (← `(tactic| first | exact optKo_none | apply optKo_forIn))
    return
  if pred == some ``Workflow.KeepsOwesStepM then
    let hd := x.getAppFn.constName?
    let y := if hd == some ``Pure.pure then x.appArg! else x
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | (apply koStepM_done_var; assumption) | apply koStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | (apply koStepM_yield_var; assumption) | apply koStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``Workflow.OptKeepsOwesStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optKoStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optKoStep_yield_none | apply optKoStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``Workflow.KeepsOwes then `(tactic| first | split | apply ko_ite)
      else if pred == some ``Workflow.KeepsOwesP then `(tactic| first | split | apply koP_ite)
      else if pred == some ``Workflow.KeepsOwesStep then `(tactic| first | split | apply koStep_ite)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``Workflow.KeepsOwesP then `(tactic| first | apply koP_bind | apply koP_bind_early)
        else if pred == some ``Workflow.KeepsOwesStep then `(tactic| apply koStep_bind)
        else `(tactic| first | apply ko_bind | apply ko_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply ko_forIn | apply ko_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply ko_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``Workflow.KeepsOwesP then `(tactic| apply koP_run) else `(tactic| apply ko_run)
      else if c == ``Pure.pure then
        if pred == some ``Workflow.KeepsOwesStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply koStep_yield)
          | _ => `(tactic| apply koStep_done)
        else if pred == some ``Workflow.KeepsOwesP then
          if x.appArg!.isFVar then `(tactic| (apply optKo_some <;> assumption)) else `(tactic| apply koP_pure)
        else `(tactic| apply ko_pure)
      else if c == ``Prod.mk then `(tactic| apply koP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| refine KeepsOwes.emit ?_)
        | some c' =>
          let lemma := mkIdent (Name.str `Workflow.KeepsOwes c'.componentsRev.head!.toString)
          `(tactic| (show KeepsOwesP _ _; apply $lemma))
        | none => throwError "ko_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then
        `(tactic| first
          | refine KeepsOwes.mk ?_ rfl rfl
          | refine KeepsOwes.putFit ?_ rfl rfl ?_
          | (refine KeepsOwes.mk (KeepsOwes.refl _ ?_ ?_) rfl rfl <;> assumption)
          | (refine KeepsOwes.putFit (KeepsOwes.refl _ ?_ ?_) rfl rfl ?_ <;> try assumption)
          | fail "ko_step: no step")
      else do
        let lemma := mkIdent (Name.str `Workflow.KeepsOwes c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "ko_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ### The functions of the copy, through their bodies -/

theorem KeepsOwes.mootAgentTask {a x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : KeepsOwes a x) :
    KeepsOwes a (mootAgentTask x task by_) := by
  ok_unfold [Workflow.mootAgentTask]
  repeat' ko_step

theorem KeepsOwes.tellInputHead {a x : Stepping} {input source verdict head : String} (h : KeepsOwes a x) :
    KeepsOwes a (tellInputHead x input source verdict head) := by
  ok_unfold [Workflow.tellInputHead]
  repeat' ko_step

theorem KeepsOwes.queueAttestationRead {a x : Stepping} {s' : State} {t : Task} (h : KeepsOwes a x) :
    KeepsOwes a (queueAttestationRead x s' t) := by
  ok_unfold [Workflow.queueAttestationRead]
  repeat' ko_step

theorem KeepsOwes.waitAttestation {a x : Stepping} {ti : Nat} (h : KeepsOwes a x) :
    KeepsOwes a (waitAttestation x ti) := by
  ok_unfold [Workflow.waitAttestation]
  repeat' ko_step

/-- The rejoin moots every owe of its task (`fit_moot_task`), then writes it at its first attesting place. -/
theorem KeepsOwes.rejoinAttester {a x : Stepping} {ti : Nat} (h : KeepsOwes a x) :
    KeepsOwes a (rejoinAttester x ti) := by
  ok_unfold [Workflow.rejoinAttester]
  repeat' ko_step
  all_goals exact fun _ _ => ⟨by ko_frame, fit_moot_task rfl⟩

theorem KeepsOwes.joinCarried {a x : Stepping} (h : KeepsOwes a x) : KeepsOwes a (joinCarried x) := by
  ok_unfold [Workflow.joinCarried]
  repeat' ko_step

theorem KeepsOwes.endOverRuns {a x : Stepping} {starting : Option StartPlace} (h : KeepsOwes a x) :
    KeepsOwes a (endOverRuns x starting) := by
  ok_unfold [Workflow.endOverRuns]
  repeat' ko_step

theorem KeepsOwes.tellPullRequestAtAnotherHead {a x : Stepping} {t : Task} {c : String} {pr : PullRequest}
    (h : KeepsOwes a x) : KeepsOwes a (tellPullRequestAtAnotherHead x t c pr) := by
  ok_unfold [Workflow.tellPullRequestAtAnotherHead]
  repeat' ko_step

theorem KeepsOwes.tellStuckMergeState {a x : Stepping} {t : Task} {row : Row} {r : Round} (h : KeepsOwes a x) :
    KeepsOwes a (tellStuckMergeState x t row r) := by
  ok_unfold [Workflow.tellStuckMergeState]
  repeat' ko_step

theorem KeepsOwes.openRound {a x : Stepping} {ti : Nat} {w : StepRecord} (h : KeepsOwes a x) :
    KeepsOwes a (openRound x ti w) := by
  ok_unfold [Workflow.openRound]
  repeat' ko_step

theorem KeepsOwes.stuckRound {a x : Stepping} {t : Task} {row : Row} {before r : Round} (h : KeepsOwes a x) :
    KeepsOwes a (stuckRound x t row before r) := by
  ok_unfold [Workflow.stuckRound]
  repeat' ko_step

theorem KeepsOwes.holdRetro {a x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice}
    (h : KeepsOwes a x) (ht : PutOK x ti t) : KeepsOwes a (holdRetro x ti t hold n) := by
  ok_unfold [Workflow.holdRetro]
  repeat' ko_step

theorem KeepsOwes.awaitChildren {a x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KeepsOwes a x) (ht : PutOK x ti t) : KeepsOwes a (awaitChildren x ti t mb c n) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' ko_step

theorem KeepsOwes.holdsStart {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KeepsOwes a x) (ht : KeepsOwes a x → EnterAt x t) : KeepsOwesP a (holdsStart x t mb c n) := by
  have hti : PutOK x (taskIndex x.s.tasks t.id).1 t := (ht h).putOK
  show KeepsOwesP a _
  ok_unfold [Workflow.holdsStart]
  repeat' ko_step

theorem KeepsOwes.takeMerge {a x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : KeepsOwes a x) (ht : KeepsOwes a x → EnterAt x t) : KeepsOwes a (takeMerge x t step claim n) := by
  have hti : PutOK x (taskIndex x.s.tasks t.id).1 t := (ht h).putOK
  ok_unfold [Workflow.takeMerge]
  repeat' ko_step

theorem KeepsOwes.waitAgent {a x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : KeepsOwes a x) (ht : KeepsOwes a x → EnterAt x t) : KeepsOwes a (waitAgent x t step start since) := by
  have ht := ht h
  ok_unfold [Workflow.waitAgent]
  repeat' ko_step

/-- A move's entry owes its start at the place of the task it is handed, which stands where every task of its id
stands (`standsAt_of_enterAt`). -/
theorem KeepsOwes.enterReady {a x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : KeepsOwes a x)
    (ht : KeepsOwes a x → EnterAt x t) :
    KeepsOwes a (enterReady x t step claim movedBack carried reason ended fromAgent failed) := by
  have ht := ht h
  ok_unfold [Workflow.enterReady]
  dsimp only
  repeat' ko_step
  all_goals exact StandsAt.same (standsAt_of_enterAt h.nodup ht) (by ko_frame)

theorem KeepsOwes.enter {a x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : KeepsOwes a x) (ht : KeepsOwes a x → EnterAt x t) :
    KeepsOwes a (enter x t movedBack carried reason ended) := by
  have ht := ht h
  ok_unfold [Workflow.enter]
  repeat' ko_step

theorem KeepsOwes.finishPass {a x : Stepping} (h : KeepsOwes a x) : KeepsOwes a (finishPass x) := by
  ok_unfold [Workflow.finishPass]
  repeat' ko_step

theorem KeepsOwes.finishRounds {a : Stepping} :
    ∀ {n : Nat} {x : Stepping}, KeepsOwes a x → KeepsOwes a (finishRounds n x)
  | 0, _, h => h
  | n + 1, x, h => by
    unfold Workflow.finishRounds
    have h1 := KeepsOwes.finishPass h
    dsimp only
    split
    · exact h1
    · exact KeepsOwes.finishRounds h1

theorem KeepsOwes.finishAttested {a x : Stepping} (h : KeepsOwes a x) : KeepsOwes a (finishAttested x) :=
  KeepsOwes.finishRounds h

set_option maxHeartbeats 1000000 in
theorem KeepsOwes.mergeAttested {a x : Stepping} {ti : Nat} (h : KeepsOwes a x) :
    KeepsOwesP a (mergeAttested x ti) := by
  show KeepsOwesP a _
  ok_unfold [Workflow.mergeAttested]
  repeat' ko_step

/-- `passAttested`'s second part, through its closed form (`SettleFrame.passGate_eq`): it writes only its task, at the
id and place of the task it is given, and calls the merge's gate and `waitAttestation`. The merge's result stays named,
so that the unifier does not reduce it. -/
theorem KeepsOwes.passGate {a x : Stepping} {j : Nat} {ls : Bool} {t : Task} {ch : Bool} (h : KeepsOwes a x)
    (ht : PutOK x j t) : KeepsOwes a (SettleFrame.passGate x j ls t ch).2 := by
  have hP : KeepsOwes a { x with s.tasks := putTask x.s.tasks j t } := KeepsOwes.put h rfl rfl ht
  have hM : KeepsOwes a (Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks j t } j).2 :=
    KeepsOwes.mergeAttested hP
  rw [SettleFrame.passGate_eq]
  generalize Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks j t } j = R at hM ⊢
  split
  · split
    · exact KeepsOwes.waitAttestation hM
    · split
      · exact KeepsOwes.put hM rfl rfl fun _ => ⟨rfl, rfl⟩
      · exact hM
  · split
    · exact KeepsOwes.put h rfl rfl (PutOK.congr ht rfl rfl)
    · exact h

/-- `passAttested` records the pass on its task at the task's id and place (`passRecorded_id`, `passRecorded_at`). -/
theorem KeepsOwes.passAttested {a x : Stepping} {ti : Nat} (h : KeepsOwes a x) :
    KeepsOwesP a (passAttested x ti) := by
  show KeepsOwes a (Workflow.passAttested x ti).2
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq]
  exact KeepsOwes.passGate h fun _ => ⟨SettleFrame.passRecorded_id x ti, C5Reach.passRecorded_at x ti⟩

/-- What `moveOn` writes one place on, from the stepping its moot of the task's place leaves (`mootOwed_leaves`): that
stepping holds no start of the task at the place it left (the site lemma `moveOn_leaves_place`), and every start it
holds was owed in the stepping its pass leaves, where the task stands at its place: so no owe of its id is left. -/
theorem moveOn_fit {a x : Stepping} {ti : Nat} {T : Task} (hp : KeepsOwes a (passAttested x ti).2)
    (hh : (passAttested x ti).1 = false) (hti : ti < (passAttested x ti).2.s.tasks.length)
    (hid : T.id = ((passAttested x ti).2.s.tasks.getD ti default).id) :
    PutFit (Workflow.mootOwed (passAttested x ti).2
      (fun o => o.task == ((passAttested x ti).2.s.tasks.getD ti default).id &&
        o.place == ((passAttested x ti).2.s.tasks.getD ti default).«at») Core.NoLongerWanted) ti T := by
  intro _ _
  refine ⟨by rw [C5Reach.mootOwed_tasks]; exact hid, fun o ho hot => ?_⟩
  rw [mootOwed_leaves] at ho
  have hot' := hot.trans hid
  exact absurd ⟨hot', hp.inv o ((Leaves_owed _ _ _ o).1 ho).1 _ (getD_mem hti) hot'⟩ (moveOn_leaves_place hh o ho)

/-- The task `moveOn` writes one place on, at its id's index after the write. -/
theorem moveOn_enter {a P : Stepping} {ti : Nat} {by_ : Core.Withdrawal} {T : Task} (hp : KeepsOwes a P)
    (hti : ti < P.s.tasks.length) (hid : T.id = (P.s.tasks.getD ti default).id) :
    EnterAt { Workflow.mootOwed P (fun o => o.task == (P.s.tasks.getD ti default).id &&
        o.place == (P.s.tasks.getD ti default).«at») by_ with
      s.tasks := putTask (Workflow.mootOwed P (fun o => o.task == (P.s.tasks.getD ti default).id &&
        o.place == (P.s.tasks.getD ti default).«at») by_).s.tasks ti T } T :=
  EnterAt.put_self (by rw [C5Reach.mootOwed_tasks]; exact hp.nodup) rfl
    (fun _ => by rw [C5Reach.mootOwed_tasks]; exact hid) (fun _ => by rw [C5Reach.mootOwed_tasks]; exact hti)

/-- What `returnWork` writes at the place it returns to, from the stepping its leaving leaves (`leftFrom_leavesFor`): to
another place, that stepping holds no start of the task at the place it left (the site lemma
`returnWork_leaves_place`); to its own place, the task keeps its place (`fit_leavesFor`). -/
theorem returnWork_fit {a R : Stepping} {ti : Nat} {rt : Int64} {T : Task} (hr : KeepsOwes a R)
    (hti : ti < R.s.tasks.length) (hid : T.id = (R.s.tasks.getD ti default).id)
    (hd : T.«at» = returnPlace (R.s.tasks.getD ti default) rt) :
    PutFit (Workflow.leftFrom R (R.s.tasks.getD ti default) (returnPlace (R.s.tasks.getD ti default) rt)) ti T := by
  intro _ _
  refine ⟨by rw [C5Reach.leftFrom_tasks]; exact hid, ?_⟩
  rw [leftFrom_leavesFor]
  exact fit_leavesFor hr.inv (getD_mem hti) hid hd fun hne o ho => returnWork_leaves_place hne o ho

/-- The task `returnWork` writes, at its id's index after the write. -/
theorem returnWork_enter {a R : Stepping} {ti : Nat} {d : Int64} {T : Task} (hr : KeepsOwes a R)
    (hti : ti < R.s.tasks.length) (hid : T.id = (R.s.tasks.getD ti default).id) :
    EnterAt { Workflow.leftFrom R (R.s.tasks.getD ti default) d with
      s.tasks := putTask (Workflow.leftFrom R (R.s.tasks.getD ti default) d).s.tasks ti T } T :=
  EnterAt.put_self (by rw [C5Reach.leftFrom_tasks]; exact hr.nodup) rfl
    (fun _ => by rw [C5Reach.leftFrom_tasks]; exact hid) (fun _ => by rw [C5Reach.leftFrom_tasks]; exact hti)

/-- A move on stands its task one place on only where the task is not past its line, which the zero task is: so the
task it moves is in the list. -/
theorem moveOn_ti {P : Stepping} {ti : Nat}
    (hc : ¬ (P.s.tasks.getD ti default).«at» + 1 > Int64.ofNat (P.s.tasks.getD ti default).line.length) :
    ti < P.s.tasks.length := by
  by_cases hlt : ti < P.s.tasks.length
  · exact hlt
  · exfalso
    rw [getD_default_of_le (by omega)] at hc
    exact hc (by decide)

/-- A move on: past the task's line it writes the task's done state at its place; else it moots every owe of the task
at its place, which a task of the stepping stands at, so no owe of its id is left (`moveOn_fit`, through the site
`moveOn_leaves_place`), and writes the task one place on, then enters it there. -/
theorem KeepsOwes.moveOn {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : KeepsOwes a x) : KeepsOwes a (moveOn x ti c n w) := by
  have hp : KeepsOwes a (Workflow.passAttested x ti).2 := KeepsOwes.passAttested h
  ok_unfold [Workflow.moveOn]
  repeat' ko_step
  all_goals first
    | (apply moveOn_fit hp; apply Bool.of_not_eq_true; assumption; apply moveOn_ti; assumption; with_reducible rfl)
    | (apply moveOn_enter hp; apply moveOn_ti; assumption; with_reducible rfl)

/-- The task of `id` written at its last implementing place (`returnedInput`) from the stepping its leaving leaves
(`leftFrom`): to another place, that stepping holds no start of the task at the place it left (the site lemma
`returnInput_leaves_place`); to its own place, the task keeps its place (`fit_leavesFor`). -/
theorem KeepsOwes.returned {a p : Stepping} (h : KeepsOwes a p) (id : String) :
    KeepsOwes a { Workflow.leftFrom p (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)
        (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)) with
      s.tasks := putTask (Workflow.leftFrom p (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)
        (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default))).s.tasks
        (taskIndex p.s.tasks id).1 (returnedInput p.s id) } := by
  refine KeepsOwes.putFit (KeepsOwes.leftFrom h) rfl rfl fun _ hi => ?_
  rw [C5Reach.leftFrom_tasks] at hi
  refine ⟨by rw [C5Reach.leftFrom_tasks]; rfl, ?_⟩
  rw [leftFrom_leavesFor]
  exact fit_leavesFor h.inv (getD_mem hi) rfl rfl fun hne o ho => by
    rw [← leftFrom_leavesFor] at ho
    exact returnInput_leaves_place hne o ho

/-- The returned task, at its id's index after the write. -/
theorem KeepsOwes.returned_enter {a p : Stepping} (h : KeepsOwes a p) (id : String) :
    EnterAt { Workflow.leftFrom p (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)
        (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)) with
      s.tasks := putTask (Workflow.leftFrom p (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)
        (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default))).s.tasks
        (taskIndex p.s.tasks id).1 (returnedInput p.s id) } (returnedInput p.s id) :=
  EnterAt.put_self (by rw [C5Reach.leftFrom_tasks]; exact h.nodup) rfl
    (fun _ => by rw [C5Reach.leftFrom_tasks]; rfl)
    (fun hne => by rw [C5Reach.leftFrom_tasks] at hne ⊢; exact taskIndex_lt _ _ hne)

/-- One failed input's return: its task written running at its last implementation step, then entered. -/
theorem KeepsOwes.returnInputStep {a p : Stepping} {t : Task} {row : Row} {carried : Handoff} {id : String}
    (h : KeepsOwes a p) : KeepsOwes a (returnInputStep p t row carried id) := by
  unfold Workflow.returnInputStep
  dsimp only
  split
  · exact h
  · exact KeepsOwes.markAgentWait (KeepsOwes.oweFailedFrom
      (KeepsOwes.enter (KeepsOwes.returned h id) fun _ => KeepsOwes.returned_enter h id))

/-- The settle's return of a task: written running at its last implementation step, then entered. -/
theorem KeepsOwes.returnMoved {a p : Stepping} {id : String} {why : FailedInput} (h : KeepsOwes a p) :
    KeepsOwes a (returnMoved p id why) := by
  unfold Workflow.returnMoved
  dsimp only
  exact KeepsOwes.markAgentWait (KeepsOwes.oweFailedFrom
    (KeepsOwes.enter (KeepsOwes.returned h id) fun _ => KeepsOwes.returned_enter h id))

/-- The settle's last pass returns or rejoins tasks. -/
theorem KeepsOwes.returnLacking {a x : Stepping} (h : KeepsOwes a x) : KeepsOwes a (returnLacking x) := by
  rw [returnLacking_eq]
  split
  · exact h
  · exact ko_forIn h fun t _ p hp => by
      show KeepsOwes a (lackingStep x.s t p)
      unfold lackingStep
      split
      · exact KeepsOwes.returnMoved hp
      · split
        · exact KeepsOwes.rejoinAttester hp
        · exact hp

/-- The return of attested work, through its trace (`returnAttested_input_trace`, `ProofsReturn.lean`). -/
theorem KeepsOwes.returnAttested {a x : Stepping} {ti : Nat} {c : Handoff} (h : KeepsOwes a x) :
    KeepsOwesP a (returnAttested x ti c) := by
  show KeepsOwes a (Workflow.returnAttested x ti c).2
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
  refine forIn_inv (KeepsOwes a) ?_ fun _ _ p hp => KeepsOwes.returnInputStep hp
  unfold failedTells
  exact forIn_inv (KeepsOwes a) (KeepsOwes.waitAttestation h) fun _ _ p hp => KeepsOwes.tellInputHead hp

/-- A return of the step's own task `ti`, which stands in the list: to another place it leaves its place through
`leftFrom` (`returnWork_fit`, through the site `returnWork_leaves_place`), and enters the place it returns to. -/
theorem KeepsOwes.returnWork {a x : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : KeepsOwes a x) (hti : ti < x.s.tasks.length) :
    KeepsOwes a (returnWork x ti rt c reason n w) := by
  have hr : KeepsOwes a (Workflow.returnAttested x ti c).2 := KeepsOwes.returnAttested h
  have hti' : ti < (Workflow.returnAttested x ti c).2.s.tasks.length := by rw [hr.length, ← h.length]; exact hti
  ok_unfold [Workflow.returnWork]
  repeat' ko_step
  all_goals first
    | exact returnWork_fit hr hti' rfl rfl
    | exact returnWork_enter hr hti' rfl

/-- The end of a hold as a refusal (`endHold`): the task, its wait cleared and its pass count raised, at its place,
entered again there. -/
theorem KeepsOwes.endHold {a x : Stepping} {ti : Nat} {reason : String} {w : StepRecord} (h : KeepsOwes a x)
    (hti : ti < x.s.tasks.length) : KeepsOwes a (endHold x ti reason w) := by
  unfold Workflow.endHold
  exact KeepsOwes.emit (KeepsOwes.enter (KeepsOwes.put h rfl rfl fun _ => ⟨rfl, rfl⟩)
    fun _ => EnterAt.put_self h.nodup rfl (fun _ => rfl) (fun _ => hti))

/-- The end of a hold as work on main (`applyOnMain`): a move on, then the moved task's passed head written, its place
kept. -/
theorem KeepsOwes.applyOnMain {a x : Stepping} {at' : Core.Time} {ti : Nat} {c : Handoff} {n : Notice}
    {w : StepRecord} {head : String} (h : KeepsOwes a x) : KeepsOwes a (applyOnMain x at' ti c n w head) := by
  have hm : KeepsOwes a (Workflow.moveOn { x with s.movedAt := at' } ti c n w) :=
    KeepsOwes.moveOn (KeepsOwes.mk h rfl rfl)
  unfold Workflow.applyOnMain
  exact KeepsOwes.put hm rfl rfl fun _ => ⟨rfl, rfl⟩

/-- The release of a held retro reads a task held for its children at a place of its line, which the zero task is not:
so the task it releases is in the list. -/
theorem releaseHeldRetro_ti {y : Stepping} {ti : Nat}
    (hc : ¬ (!(stepAt (y.s.tasks.getD ti default) (y.s.tasks.getD ti default).«at»).2 ||
      (y.s.tasks.getD ti default).state != TaskHeldForChildren) = true) : ti < y.s.tasks.length := by
  by_cases hlt : ti < y.s.tasks.length
  · exact hlt
  · exfalso
    rw [getD_default_of_le (by omega)] at hc
    exact hc (by decide)

/-- The release of a held retro: the task held for its children, written running at its place, then entered there. -/
theorem KeepsOwes.releaseHeldRetro {a x : Stepping} (h : KeepsOwes a x) : KeepsOwes a (releaseHeldRetro x) := by
  ok_unfold [Workflow.releaseHeldRetro]
  repeat' ko_step
  all_goals
    apply EnterAt.put_self'
    · assumption
    · rfl
    · intro _; rfl
    · intro _; apply releaseHeldRetro_ti; assumption

theorem KeepsOwes.settleAttestations {a x : Stepping} (h : KeepsOwes a x) :
    KeepsOwes a (settleAttestations x) := by
  ok_unfold [Workflow.settleAttestations]
  repeat' ko_step

theorem KeepsOwes.tellLateReview {a x : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row}
    (h : KeepsOwes a x) : KeepsOwes a (tellLateReview x ti entry c row) := by
  ok_unfold [Workflow.tellLateReview]
  repeat' ko_step

theorem KeepsOwes.mergerCompleted {a x : Stepping} {r : Report} {entry : Run} (h : KeepsOwes a x) :
    KeepsOwes a (mergerCompleted x r entry) := by
  ok_unfold [Workflow.mergerCompleted]
  repeat' ko_step

/-- A loop that writes a task's fields other than its id and place keeps its id and place. -/
theorem forIn_id_at {α : Type} (l : List α) (T : Task) (f : α → Task → Id (ForInStep Task))
    (hf : ∀ a b, (Id.run (f a b)).value.id = b.id ∧ (Id.run (f a b)).value.«at» = b.«at») :
    (Id.run (forIn l T f)).id = T.id ∧ (Id.run (forIn l T f)).«at» = T.«at» :=
  C5Reach.forIn_keep (fun u : Task => u.id = T.id ∧ u.«at» = T.«at») ⟨rfl, rfl⟩
    fun a _ b hb => ⟨(hf a b).1.trans hb.1, (hf a b).2.trans hb.2⟩

/-- The read's join writes the joined head and inputs of the report's task, at its id and place. -/
theorem KeepsOwes.keepAttestations {a x : Stepping} {ti : Nat} {r : Report} {kept : List Attestation}
    (h : KeepsOwes a x) : KeepsOwes a (keepAttestations x ti r kept) := by
  ok_unfold [Workflow.keepAttestations]
  repeat' ko_step
  all_goals
    refine PutFit.ofOK fun _ => forIn_id_at _ _ _ fun _ _ => ?_
    split <;> exact ⟨rfl, rfl⟩

end Workflow
