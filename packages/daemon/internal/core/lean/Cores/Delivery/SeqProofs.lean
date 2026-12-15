import Lean
import Cores.Delivery.Frame

/-!
# `Delivery.SeqProofs`: task numbers stay distinct while `lastSeq` has room

`seqsBelow_of_reachBelow`: a state `ReachBelow step` reaches holds distinct task numbers, each at
most `lastSeq`. `Mints c ds dn st st'` bounds what `st'` added to `st`: at most `c` numbers, `ds`
sessions and `dn` notices. One lemma for each function of the copy proves its bound from the lemmas
of the functions it calls; the dispatch's bound counts its rounds over the sessions the row left, so
the sessions and notices a row adds are part of the bound. With distinct numbers, the copy's lookup
by number finds the task the Go's lookup by agent and id, effect, or agent and number found
(`St.taskBySeq_of_taskOfID` and its kin).
-/

namespace Delivery

/-! ## The bound a write keeps -/

theorem toInt_succ (L : Int64) (h : L.toInt + 1 ≤ 2 ^ 63 - 1) : (L + 1).toInt = L.toInt + 1 := by
  have h0 := Int64.le_toInt L
  rw [Int64.toInt_add, Int64.toInt_one]
  unfold Int.bmod
  dsimp only
  split <;> omega

/-- `k` more numbers fit below `Int64`'s maximum. -/
def SeqsFit (k : Nat) (st : St) : Prop := SeqsBelow st.s ∧ st.s.lastSeq.toInt + k ≤ 2 ^ 63 - 1

/-- `st'` took at most `c` numbers after `st`'s, and added at most `ds` sessions and `dn` notices. -/
def Mints (c ds dn : Nat) (st st' : St) : Prop :=
  (∀ k, SeqsFit (k + c) st → SeqsFit k st') ∧
    st'.s.sessions.length ≤ st.s.sessions.length + ds ∧ st'.s.notices.length ≤ st.s.notices.length + dn

theorem SeqsFit.mono {k k' : Nat} {st : St} (h : SeqsFit k' st) (hk : k ≤ k') : SeqsFit k st :=
  ⟨h.1, by have := h.2; omega⟩

theorem Mints.refl {c ds dn : Nat} (st : St) : Mints c ds dn st st :=
  ⟨fun _ h => h.mono (by omega), by omega, by omega⟩

theorem Mints.mono {c ds dn c' ds' dn' : Nat} {a b : St} (h : Mints c ds dn a b) (hc : c ≤ c')
    (hs : ds ≤ ds') (hn : dn ≤ dn') : Mints c' ds' dn' a b :=
  ⟨fun k hk => h.1 k (hk.mono (by omega)), by have := h.2.1; omega, by have := h.2.2; omega⟩

theorem Mints.trans {c ds dn c' ds' dn' : Nat} {a b b' : St} (h : Mints c ds dn a b)
    (h' : Mints c' ds' dn' b b') : Mints (c + c') (ds + ds') (dn + dn') a b' :=
  ⟨fun k hk => h'.1 k (h.1 (k + c') (by rw [show k + c' + c = k + (c + c') by omega]; exact hk)),
   by have := h.2.1; have := h'.2.1; omega, by have := h.2.2; have := h'.2.2; omega⟩

theorem Mints.post {c ds dn : Nat} {a b b' : St} (h : Mints c ds dn a b) (h' : Mints 0 0 0 b b') :
    Mints c ds dn a b' :=
  ⟨fun k hk => h'.1 k (h.1 k hk), by have := h.2.1; have := h'.2.1; omega,
   by have := h.2.2; have := h'.2.2; omega⟩

theorem Mints.ite {c ds dn : Nat} {st a b : St} {p : Prop} [Decidable p] (ha : p → Mints c ds dn st a)
    (hb : ¬ p → Mints c ds dn st b) : Mints c ds dn st (if p then a else b) := by
  split
  · rename_i hp; exact ha hp
  · rename_i hp; exact hb hp

theorem sublist_of_eq {α : Type} {l₁ l₂ : List α} (h : l₁ = l₂) : l₁.Sublist l₂ := h ▸ List.Sublist.refl _

theorem Mints.of_same {c ds dn : Nat} {st st' : St} (hl : st'.s.lastSeq = st.s.lastSeq)
    (ht : (st'.s.tasks.map (·.seq)).Sublist (st.s.tasks.map (·.seq)))
    (hs : st'.s.sessions.length ≤ st.s.sessions.length + ds)
    (hn : st'.s.notices.length ≤ st.s.notices.length + dn) : Mints c ds dn st st' := by
  refine ⟨fun k ⟨⟨hnd, hle⟩, hr⟩ => ⟨⟨hnd.sublist ht, fun u hu => ?_⟩, by rw [hl]; omega⟩, hs, hn⟩
  have hm := ht.subset (List.mem_map_of_mem (f := (·.seq)) hu)
  simp only [List.mem_map] at hm
  obtain ⟨v, hv, he⟩ := hm
  rw [hl, ← he]
  exact hle v hv

theorem Mints.same {st st' : St} (hl : st'.s.lastSeq = st.s.lastSeq) (ht : st'.s.tasks = st.s.tasks)
    (hs : st'.s.sessions.length = st.s.sessions.length) (hn : st'.s.notices.length ≤ st.s.notices.length) :
    Mints 0 0 0 st st' :=
  Mints.of_same hl (sublist_of_eq (congrArg (List.map (·.seq)) ht)) (by rw [hs]; exact Nat.le_add_right _ _)
    (Nat.le_trans hn (Nat.le_add_right _ _))

/-- A write that takes the next number for no task, as a new notice does. -/
theorem Mints.bump {st st' : St} (hl : st'.s.lastSeq = st.s.lastSeq + 1) (ht : st'.s.tasks = st.s.tasks)
    (hs : st'.s.sessions = st.s.sessions) (hn : st'.s.notices.length ≤ st.s.notices.length + 1) :
    Mints 1 0 1 st st' := by
  refine ⟨fun k hk => ?_, by rw [hs]; omega, hn⟩
  obtain ⟨⟨hnd, hle⟩, hr⟩ := hk
  have hL := toInt_succ st.s.lastSeq (by omega)
  refine ⟨⟨by rw [ht]; exact hnd, fun u hu => ?_⟩, by rw [hl, hL]; omega⟩
  rw [ht] at hu
  have := hle u hu
  rw [hl, hL]
  omega

/-! ## The lists the writes keep -/

theorem perm_insertBy {α : Type} (lt : α → α → Bool) (x : α) :
    ∀ xs : List α, (insertBy lt x xs).Perm (x :: xs)
  | [] => List.Perm.refl _
  | y :: ys => by
    unfold insertBy
    split
    · exact ((perm_insertBy lt x ys).cons y).trans (List.Perm.swap x y ys)
    · exact List.Perm.refl _

theorem length_insertBy {α : Type} (lt : α → α → Bool) (x : α) (xs : List α) :
    (insertBy lt x xs).length = xs.length + 1 :=
  (perm_insertBy lt x xs).length_eq

theorem length_modifyFirst {α : Type} (p : α → Bool) (f : α → α) :
    ∀ xs : List α, (modifyFirst p f xs).length = xs.length
  | [] => rfl
  | y :: ys => by
    unfold modifyFirst
    split
    · rfl
    · simp [length_modifyFirst p f ys]

theorem length_modifyIdx {α : Type} (f : α → α) :
    ∀ (i : Nat) (xs : List α), (modifyIdx i f xs).length = xs.length
  | i, [] => by cases i <;> rfl
  | 0, _ :: _ => rfl
  | n + 1, _ :: ys => by simp [modifyIdx, length_modifyIdx f n ys]

theorem removeFirst_sublist {α : Type} (p : α → Bool) : ∀ xs : List α, (removeFirst p xs).Sublist xs
  | [] => List.Sublist.slnil
  | y :: ys => by
    unfold removeFirst
    split
    · exact List.sublist_cons_self y ys
    · exact (removeFirst_sublist p ys).cons_cons y

theorem map_seq_modifyFirst (p : Task → Bool) (f : Task → Task) (hf : ∀ v, (f v).seq = v.seq) :
    ∀ xs : List Task, (modifyFirst p f xs).map (·.seq) = xs.map (·.seq)
  | [] => rfl
  | y :: ys => by
    unfold modifyFirst
    split
    · simp [hf]
    · simp [map_seq_modifyFirst p f hf ys]

theorem map_seq_map (f : Task → Task) (hf : ∀ u, (f u).seq = u.seq) :
    ∀ xs : List Task, (xs.map f).map (·.seq) = xs.map (·.seq)
  | [] => rfl
  | u :: us => by simp [hf, map_seq_map f hf us]

theorem map_seq_sublist (f : Task → Task) (hf : ∀ u, (f u).seq = u.seq) (xs : List Task) :
    ((xs.map f).map (·.seq)).Sublist (xs.map (·.seq)) :=
  sublist_of_eq (map_seq_map f hf xs)

theorem modifyIdx_map_seq (v : Task) :
    ∀ (i : Nat) (xs : List Task), (∀ y, xs[i]? = some y → v.seq = y.seq) →
      (modifyIdx i (fun _ => v) xs).map (·.seq) = xs.map (·.seq)
  | i, [], _ => by cases i <;> rfl
  | 0, y :: ys, h => by simp [modifyIdx, h y rfl]
  | n + 1, y :: ys, h => by
    simp only [modifyIdx, List.map_cons]
    rw [modifyIdx_map_seq v n ys (fun z hz => h z (by simpa using hz))]

/-! ## Folds -/

theorem foldl_seq_st {α : Type} (g : St → α → St) (hg : ∀ st a, Mints 0 0 0 st (g st a)) :
    ∀ (L : List α) (st : St), Mints 0 0 0 st (L.foldl g st)
  | [], st => Mints.refl st
  | a :: as, st => (hg st a).post (foldl_seq_st g hg as _)

theorem foldl_seq_pair {α : Type} (g : St × Bool → α → St × Bool)
    (hg : ∀ acc a, Mints 0 0 0 acc.1 (g acc a).1) :
    ∀ (L : List α) (acc : St × Bool), Mints 0 0 0 acc.1 (L.foldl g acc).1
  | [], acc => Mints.refl acc.1
  | a :: as, acc => (hg acc a).post (foldl_seq_pair g hg as _)

theorem foldl_seq_cost {α : Type} (g : St × Bool → α → St × Bool)
    (hg : ∀ acc a, Mints 1 0 0 acc.1 (g acc a).1) :
    ∀ (L : List α) (acc : St × Bool), Mints L.length 0 0 acc.1 (L.foldl g acc).1
  | [], acc => Mints.refl acc.1
  | a :: as, acc => ((hg acc a).trans (foldl_seq_cost g hg as _)).mono
      (by simp only [List.length_cons]; omega) (by omega) (by omega)

/-! ## Peeling a chain of writes -/

/-- The functions `seq_peel` peels by their lemma `<function>_seq`, a write that takes no number,
adds no session and no notice. -/
def seqKept : List Lean.Name :=
  [``St.requeueOrDrop, ``St.requeued, ``St.openDeliver, ``St.chargePrompt, ``St.busy, ``St.unneed,
   ``St.dropWithdrawn, ``St.entry, ``St.observe, ``St.cancel, ``St.takePending, ``St.begin,
   ``St.removeNotice, ``St.removeTask, ``St.onSession, ``St.onTask, ``St.onNotice, ``St.onNoticeIdx,
   ``St.setSessions, ``St.setTasks, ``St.setPending, ``St.setState, ``St.emit, ``St.emitAwaited,
   ``St.confirm, ``St.closeCarried, ``St.mootCarried, ``St.mootAgent, ``St.answerRejected,
   ``St.answerOutcome, ``St.resultError, ``St.resultOutcome, ``St.replayedStart, ``St.endOwed,
   ``St.setOwed, ``St.owe, ``St.downNotices, ``St.roundNotices, ``St.dispatchNotice, ``St.noticeRoute,
   ``St.noticeVoid, ``St.noticeSend, ``St.voidPublishing, ``St.ask, ``St.send, ``St.expireOne]

/-- The functions `seq_peel` peels by their lemma `<function>_seq'`, which adds the function's cost
to the bound of the chain before it. -/
def seqCostly : List Lean.Name := [``St.ensureSession, ``St.addNotice, ``St.relaunchRecord]

open Lean Elab Tactic Meta in
def mintsFirst : TacticM Unit := do
  let gs ← getGoals
  let isMints := fun (g : MVarId) => do return (← instantiateMVars (← g.getType)).isAppOf ``Mints
  let ms ← gs.filterM isMints
  let others ← gs.filterM fun g => do return !(← isMints g)
  setGoals (ms ++ others)

open Lean Elab Tactic Meta in
/-- Peels the outermost call of the chain on the right of a `Mints` goal, as `ext_peel` of
`C5Proofs` does. An `addTask` after the `setState` that took its number is one mint. -/
elab "seq_peel" : tactic => withMainContext do
  let g ← getMainGoal
  let ty := (← instantiateMVars (← g.getType)).consumeMData
  unless ty.isAppOfArity ``Mints 5 do throwError "seq_peel: not a Mints goal"
  let args := ty.getAppArgs
  let st := args[3]!
  let t := args[4]!.consumeMData.headBeta
  if t == st then
    evalTactic (← `(tactic| exact Mints.refl _))
    return
  if t.isAppOfArity ``Prod.fst 3 && t.appArg!.consumeMData.isAppOfArity ``Prod.mk 4 then
    evalTactic (← `(tactic| dsimp only))
    return
  let call := if t.isAppOfArity ``Prod.fst 3 then t.appArg!.consumeMData.headBeta else t
  if call.isAppOfArity ``List.foldl 5 then
    if t.isAppOfArity ``Prod.fst 3 then
      evalTactic (← `(tactic| refine Mints.post ?_ (foldl_seq_pair _ ?_ _ _)))
    else
      evalTactic (← `(tactic| refine Mints.post ?_ (foldl_seq_st _ ?_ _ _)))
    mintsFirst
    return
  let some h := call.getAppFn.constName? | throwError "seq_peel: no call in {call}"
  if h == ``St.addTask then
    let inner := call.getAppArgs[0]!.consumeMData
    unless inner.isAppOfArity ``St.setState 2 do throwError "seq_peel: an addTask after no setState"
    let xs ← Term.exprToSyntax inner.getAppArgs[0]!
    let lem := mkIdent `Delivery.St.addTask_mint
    evalTactic (← `(tactic| refine $lem (st := $xs) _ ?_ ?_))
    mintsFirst
    return
  if seqCostly.contains h then
    let lem := mkIdent (Name.mkStr h.getPrefix (h.getString! ++ "_seq'"))
    evalTactic (← `(tactic| apply $lem:ident))
    return
  unless seqKept.contains h do throwError "seq_peel: {h} is not peeled"
  let some x := call.getAppArgs[0]? | throwError "seq_peel: no argument"
  let xs ← Term.exprToSyntax x
  let lem := mkIdent (Name.mkStr h.getPrefix (h.getString! ++ "_seq"))
  evalTactic (← `(tactic| refine Mints.post (b := $xs) ?_ ?_))
  evalTactic (← `(tactic| rotate_left))
  evalTactic (← `(tactic| apply $lem:ident))
  mintsFirst

open Lean Elab Tactic Meta in
/-- Peeling comes first, so `split` never looks inside a call. -/
elab "seq_step" : tactic => withMainContext do
  let ty := (← instantiateMVars (← (← getMainGoal).getType)).consumeMData
  unless ty.isAppOf ``Mints do throwError "seq_step: not a Mints goal"
  evalTactic (← `(tactic| first | seq_peel | dsimp only | split))

/-- The side conditions of the peeled lemmas: a write by number keeps every number, a `setState`
writes no number, task or session list, and a map of the tasks keeps their numbers. -/
macro "seq_side" : tactic => `(tactic| first
  | exact ⟨rfl, rfl, rfl, rfl⟩
  | (intro _; rfl)
  | simp only [List.length_map]
  | (apply map_seq_sublist; intro _; (try dsimp only); split <;> rfl)
  | rfl)

macro "seq_body" : tactic => `(tactic| repeat' seq_step)

macro "seq_fold" : tactic => `(tactic| (intro _ _; seq_body; all_goals seq_side))

macro "seq_auto" : tactic => `(tactic| (seq_body; all_goals first | seq_fold | seq_side))

/-! ## The primitives -/

section
variable (st : St)

theorem St.setState_seq (s : State)
    (h : s.lastSeq = st.s.lastSeq ∧ s.tasks = st.s.tasks ∧ s.sessions = st.s.sessions ∧
      s.notices = st.s.notices) : Mints 0 0 0 st (st.setState s) := by
  obtain ⟨hl, ht, hs, hn⟩ := h
  exact Mints.same hl ht (congrArg List.length hs) (Nat.le_of_eq (congrArg List.length hn))

theorem St.setSessions_seq (xs : List Session) (h : xs.length = st.s.sessions.length) :
    Mints 0 0 0 st (st.setSessions xs) := Mints.same rfl rfl h (Nat.le_refl _)
theorem St.setTasks_seq (us : List Task) (h : (us.map (·.seq)).Sublist (st.s.tasks.map (·.seq))) :
    Mints 0 0 0 st (st.setTasks us) := Mints.of_same rfl h (Nat.le_add_right _ _) (Nat.le_add_right _ _)
theorem St.setOwed_seq (os : List Owed) : Mints 0 0 0 st (st.setOwed os) :=
  Mints.same rfl rfl rfl (Nat.le_refl _)
theorem St.setPending_seq (ps : List Pending) : Mints 0 0 0 st (st.setPending ps) :=
  Mints.same rfl rfl rfl (Nat.le_refl _)
theorem St.emit_seq (x : Effect) : Mints 0 0 0 st (st.emit x) := Mints.same rfl rfl rfl (Nat.le_refl _)
theorem St.emitAwaited_seq (x : Effect) : Mints 0 0 0 st (st.emitAwaited x).1 :=
  Mints.same rfl rfl rfl (Nat.le_refl _)
theorem St.owe_seq (o : Owed) : Mints 0 0 0 st (st.owe o) := Mints.same rfl rfl rfl (Nat.le_refl _)
theorem St.begin_seq (id : Core.EffectID) : Mints 0 0 0 st (st.begin id) :=
  Mints.same rfl rfl rfl (Nat.le_refl _)

theorem St.takePending_seq (id : Core.EffectID) : Mints 0 0 0 st (st.takePending id).1 := by
  unfold St.takePending
  split <;> exact Mints.same rfl rfl rfl (Nat.le_refl _)

theorem St.cancel_seq (id : Core.EffectID) : Mints 0 0 0 st (st.cancel id).1 := by
  unfold St.cancel
  split
  · exact Mints.refl _
  · split <;> exact Mints.same rfl rfl rfl (Nat.le_refl _)

theorem St.onSession_seq (a : String) (f : Session → Session) : Mints 0 0 0 st (st.onSession a f) :=
  Mints.same rfl rfl (length_modifyFirst _ _ _) (Nat.le_refl _)
theorem St.onNotice_seq (id : String) (f : Notice → Notice) : Mints 0 0 0 st (st.onNotice id f) :=
  Mints.same rfl rfl rfl (Nat.le_of_eq (length_modifyFirst _ _ _))
theorem St.onNoticeIdx_seq (i : Nat) (f : Notice → Notice) : Mints 0 0 0 st (st.onNoticeIdx i f) :=
  Mints.same rfl rfl rfl (Nat.le_of_eq (length_modifyIdx _ _ _))
theorem St.removeNotice_seq (id : String) : Mints 0 0 0 st (st.removeNotice id) :=
  Mints.same rfl rfl rfl (removeFirst_sublist _ _).length_le
theorem St.removeTask_seq (seq : Int64) : Mints 0 0 0 st (st.removeTask seq) :=
  Mints.of_same rfl ((removeFirst_sublist _ _).map _) (Nat.le_add_right _ _) (Nat.le_add_right _ _)
theorem St.onTask_seq (seq : Int64) (f : Task → Task) (hf : ∀ v, (f v).seq = v.seq) :
    Mints 0 0 0 st (st.onTask seq f) :=
  Mints.of_same rfl (sublist_of_eq (map_seq_modifyFirst _ f hf _)) (Nat.le_add_right _ _)
    (Nat.le_add_right _ _)

theorem St.observe_seq (a : String) (obs : Obs) : Mints 0 0 0 st (st.observe a obs).1 := by
  unfold St.observe
  split
  · exact St.onSession_seq _ _ _
  · exact Mints.refl _

/-! ## The writes that take a number or add a session or a notice -/

theorem St.ensureSession_seq' {c ds dn : Nat} {a : St} (x : String) (h : Mints c ds dn a st) :
    Mints c (ds + 1) dn a (st.ensureSession x) := by
  unfold St.ensureSession
  split
  · exact h.mono (by omega) (by omega) (by omega)
  · dsimp only
    refine (h.trans (Mints.of_same (c := 0) (ds := 1) (dn := 0) ?_ ?_ ?_ ?_)).mono ?_ ?_ ?_
    all_goals first
      | rfl
      | omega
      | exact List.Sublist.refl _
      | exact Nat.le_of_eq (length_insertBy _ _ _)
      | exact Nat.le_add_right _ _

theorem St.addNotice_seq' {c ds dn : Nat} {a : St} (id to issue cause : String) (telling : Bool)
    (h : Mints c ds dn a st) : Mints (c + 1) ds (dn + 1) a (st.addNotice id to issue cause telling) := by
  unfold St.addNotice
  split
  · exact h.mono (by omega) (by omega) (by omega)
  · dsimp only
    split <;> refine (h.trans (Mints.bump ?_ ?_ ?_ ?_)).mono ?_ ?_ ?_ <;>
      first | rfl | omega | simp [St.owe_eq, St.emit_eq, St.setState_eq]

theorem St.addNotice_seq (id to issue cause : String) (telling : Bool) :
    Mints 1 0 1 st (st.addNotice id to issue cause telling) :=
  St.addNotice_seq' st id to issue cause telling (Mints.refl st)

/-- A task that takes the next number: under the room, the number does not wrap, so it is above
every number the state holds. -/
theorem St.mint_seq (u : Task) (hu : u.seq = st.s.lastSeq + 1) :
    Mints 1 0 0 st ((st.setState { st.s with lastSeq := st.s.lastSeq + 1 }).addTask u) := by
  refine ⟨fun k hk => ?_, Nat.le_add_right _ _, Nat.le_add_right _ _⟩
  obtain ⟨⟨hnd, hle⟩, hr⟩ := hk
  have hL := toInt_succ st.s.lastSeq (by omega)
  refine ⟨⟨?_, fun w hw => ?_⟩, ?_⟩
  · show ((insertBy compareTasksLt u st.s.tasks).map (·.seq)).Nodup
    rw [((perm_insertBy _ u st.s.tasks).map _).nodup_iff, List.map_cons, List.nodup_cons]
    refine ⟨fun hm => ?_, hnd⟩
    simp only [List.mem_map] at hm
    obtain ⟨v, hv, he⟩ := hm
    have := hle v hv
    rw [he, hu, hL] at this
    omega
  · change w ∈ insertBy compareTasksLt u st.s.tasks at hw
    show w.seq.toInt ≤ (st.s.lastSeq + 1).toInt
    rcases mem_insertBy_cases _ _ _ hw with rfl | hw
    · rw [hu]
      exact Int.le_refl _
    · have := hle w hw
      rw [hL]
      omega
  · show (st.s.lastSeq + 1).toInt + k ≤ 2 ^ 63 - 1
    rw [hL]
    omega

theorem St.addTask_mint {c ds dn : Nat} {a : St} (u : Task) (hu : u.seq = st.s.lastSeq + 1)
    (h : Mints c ds dn a st) :
    Mints (c + 1) ds dn a ((st.setState { st.s with lastSeq := st.s.lastSeq + 1 }).addTask u) :=
  (h.trans (St.mint_seq st u hu)).mono (Nat.le_refl _) (by omega) (by omega)

/-! ## Writes of no number -/

theorem St.entry_seq (a role : String) (f : RoleEntry → RoleEntry) : Mints 0 0 0 st (st.entry a role f) := by
  unfold St.entry; seq_auto

theorem St.endOwed_seq (p : Owed → Bool) (mk : Owed → Effect) : Mints 0 0 0 st (st.endOwed p mk) := by
  unfold St.endOwed; seq_auto

theorem St.closeCarried_seq (u : Task) (outcome : String) : Mints 0 0 0 st (st.closeCarried u outcome) := by
  unfold St.closeCarried; seq_auto

theorem St.mootCarried_seq (u : Task) (by_ : String) : Mints 0 0 0 st (st.mootCarried u by_) := by
  unfold St.mootCarried; seq_auto

theorem St.mootAgent_seq (a by_ : String) : Mints 0 0 0 st (st.mootAgent a by_) := by
  unfold St.mootAgent; seq_auto

theorem St.unneed_seq (n : Notice) : Mints 0 0 0 st (st.unneed n) := by
  unfold St.unneed; seq_auto

theorem St.openDeliver_seq (a id : String) : Mints 0 0 0 st (st.openDeliver a id) := by
  unfold St.openDeliver; seq_auto

theorem St.dropWithdrawn_seq (seq : Int64) : Mints 0 0 0 st (st.dropWithdrawn seq).1 := by
  unfold St.dropWithdrawn; seq_auto

theorem St.confirm_seq (seq : Int64) : Mints 0 0 0 st (st.confirm seq) := by
  unfold St.confirm; seq_auto

theorem St.requeued_seq (seq : Int64) : Mints 0 0 0 st (st.requeued seq) := by
  unfold St.requeued; seq_auto

theorem St.requeueOrDrop_seq (seq : Int64) : Mints 0 0 0 st (st.requeueOrDrop seq) := by
  unfold St.requeueOrDrop; seq_auto

theorem St.chargePrompt_seq (a : String) : Mints 0 0 0 st (st.chargePrompt a) := by
  unfold St.chargePrompt; seq_auto

theorem St.busy_seq (a task : String) (newer : Bool) : Mints 0 0 0 st (st.busy a task newer) := by
  unfold St.busy; seq_auto

theorem St.answerRejected_seq (u : Task) (ev : PromptAnswer) (newer : Bool) :
    Mints 0 0 0 st (st.answerRejected u ev newer).1 := by
  unfold St.answerRejected; seq_auto

theorem St.answerOutcome_seq (u : Task) (ev : PromptAnswer) (newer : Bool) :
    Mints 0 0 0 st (st.answerOutcome u ev newer) := by
  unfold St.answerOutcome; seq_auto

theorem St.resultError_seq (u : Task) (ev : PromptResult) (cls : ResultClass) (now : Core.Time) :
    Mints 0 0 0 st (st.resultError u ev cls now) := by
  unfold St.resultError; seq_auto

theorem St.resultOutcome_seq (u : Task) (ev : PromptResult) (newer : Bool) :
    Mints 0 0 0 st (st.resultOutcome u ev newer) := by
  unfold St.resultOutcome; seq_auto

theorem St.replayedStart_seq (ev : Turn) : Mints 0 0 0 st (st.replayedStart ev) := by
  unfold St.replayedStart; seq_auto

theorem St.downNotices_seq (agent : String) (launch : Int64) : Mints 0 0 0 st (st.downNotices agent launch) := by
  unfold St.downNotices; seq_auto

theorem St.expireOne_seq (d : Due) : Mints 0 0 0 st (st.expireOne d) := by
  unfold St.expireOne; seq_auto

/-! ## The rows of the events -/

theorem St.taskReady_seq (ev : TaskReady) : Mints 1 1 0 st (st.taskReady ev) := by
  unfold St.taskReady; seq_auto

theorem St.taskWithdrawn_seq (w : Withdrawn) : Mints 0 0 0 st (st.taskWithdrawn w) := by
  unfold St.taskWithdrawn; seq_auto

theorem St.rendered_seq (ev : Rendered) : Mints 0 0 0 st (st.rendered ev) := by
  unfold St.rendered; seq_auto

theorem St.prepared_seq (ev : Prepared) : Mints 1 0 1 st (st.prepared ev) := by
  unfold St.prepared; seq_auto

theorem St.promptAnswer_seq (ev : PromptAnswer) : Mints 0 0 0 st (st.promptAnswer ev) := by
  unfold St.promptAnswer; seq_auto

theorem St.promptResult_seq (ev : PromptResult) : Mints 0 0 0 st (st.promptResult ev) := by
  unfold St.promptResult; seq_auto

theorem St.lateRefusal_seq (ev : LateRefusal) : Mints 0 0 0 st (st.lateRefusal ev) := by
  unfold St.lateRefusal; seq_auto

theorem St.turnOutcome_seq (ev : TurnOutcome) : Mints 0 0 0 st (st.turnOutcome ev) := by
  unfold St.turnOutcome; seq_auto

theorem St.up_seq (ev : Up) : Mints 0 1 0 st (st.up ev) := by
  unfold St.up; seq_auto

theorem St.down_seq (ev : Down) : Mints 0 0 0 st (st.down ev) := by
  unfold St.down; seq_auto

theorem St.facts_seq (ev : AgentFacts) : Mints 0 1 0 st (st.facts ev) := by
  unfold St.facts; seq_auto

theorem St.turnStarted_seq (ev : Turn) : Mints 0 0 0 st (st.turnStarted ev) := by
  unfold St.turnStarted; seq_auto

theorem St.turnEnded_seq (ev : Turn) : Mints 0 0 0 st (st.turnEnded ev) := by
  unfold St.turnEnded; seq_auto

theorem St.stepSeen_seq (ev : Turn) : Mints 0 0 0 st (st.stepSeen ev) := by
  unfold St.stepSeen; seq_auto

theorem St.connected_seq (ev : Connected) : Mints 0 0 0 st (st.connected ev) := by
  unfold St.connected; seq_auto

theorem St.agentState_seq (ev : AgentState) : Mints 0 0 0 st (st.agentState ev) := by
  unfold St.agentState; seq_auto

theorem St.restart_seq : Mints 0 0 0 st st.restart := by
  unfold St.restart; seq_auto

theorem St.activityReported_seq (ev : Background) : Mints 0 0 0 st (st.activityReported ev) := by
  unfold St.activityReported; seq_auto

theorem St.compactAsked_seq (ev : CompactAsked) : Mints 0 0 0 st (st.compactAsked ev) := by
  unfold St.compactAsked; seq_auto

theorem St.compactEnded_seq (id : Core.EffectID) (ok : Bool) : Mints 0 0 0 st (st.compactEnded id ok) := by
  unfold St.compactEnded; seq_auto

theorem St.noticeWithdrawn_seq (w : Withdrawn) : Mints 0 0 0 st (st.noticeWithdrawn w) := by
  unfold St.noticeWithdrawn; seq_auto

theorem St.published_seq (ev : Published) : Mints 0 0 0 st (st.published ev) := by
  unfold St.published; seq_auto

theorem St.noticeShown_seq (ev : NoticeShown) : Mints 0 0 0 st (st.noticeShown ev) := by
  unfold St.noticeShown; seq_auto

theorem St.workPoint_seq (ev : WorkPoint) : Mints 0 0 0 st (st.workPoint ev) := by
  unfold St.workPoint; seq_auto

open Lean Elab Tactic Meta in
/-- Closes a row of `apply` by the row's lemma `<row>_seq`, chosen by the row's name, at the bound
of the most any row takes. A failed `exact` of another row's lemma would unfold both rows to report
the mismatch. -/
elab "seq_row" : tactic => withMainContext do
  let ty := (← instantiateMVars (← (← getMainGoal).getType)).consumeMData
  unless ty.isAppOfArity ``Mints 5 do throwError "seq_row: not a Mints goal"
  let args := ty.getAppArgs
  let t := args[4]!.consumeMData.headBeta
  if t == args[3]! then
    evalTactic (← `(tactic| exact Mints.refl _))
    return
  let some h := t.getAppFn.constName? | throwError "seq_row: no row in {t}"
  let lem := mkIdent (Name.mkStr h.getPrefix (h.getString! ++ "_seq"))
  evalTactic (← `(tactic| apply Mints.mono))
  evalTactic (← `(tactic| case h => apply $lem:ident))
  evalTactic (← `(tactic| all_goals omega))

/-- Each row takes at most one number and adds at most one session and one notice. -/
theorem St.apply_seq (e : Event) : Mints 1 1 1 st (st.apply e) := by
  unfold St.apply
  repeat' with_reducible refine Mints.ite (fun _ => ?_) (fun _ => ?_)
  all_goals (try dsimp only); seq_row

theorem St.expire_seq : Mints 0 0 0 st st.expire := by
  unfold St.expire; seq_auto

/-! ## The dispatch -/

theorem St.ask_seq (b : String) : Mints 0 0 0 st (st.ask b).1 := by
  unfold St.ask; seq_auto

theorem St.relaunchRecord_seq (b : String) : Mints 1 0 0 st (st.relaunchRecord b).1 := by
  unfold St.relaunchRecord; seq_auto

theorem St.relaunchRecord_seq' {c ds dn : Nat} {a : St} (b : String) (h : Mints c ds dn a st) :
    Mints (c + 1) ds dn a (st.relaunchRecord b).1 :=
  (h.trans (St.relaunchRecord_seq st b)).mono (Nat.le_refl _) (by omega) (by omega)

/-- `send` writes the task at the index its `firstIdx` found, keeping its number. -/
theorem St.send_seq (b : String) : Mints 0 0 0 st (st.send b).1 := by
  unfold St.send
  repeat' seq_step
  all_goals
    obtain ⟨-, hget, -⟩ := firstIdx_some _ _ _ _ _ (by assumption)
    refine sublist_of_eq (modifyIdx_map_seq _ _ _ fun y hy => ?_)
    obtain rfl := Option.some.inj (hget.symm.trans hy)
    first | rfl | (split <;> rfl)

theorem St.voidPublishing_seq (i : Nat) (n : Notice) : Mints 0 0 0 st (st.voidPublishing i n).1 := by
  unfold St.voidPublishing; seq_auto

theorem St.noticeRoute_seq (i : Nat) (n : Notice) : Mints 0 0 0 st (st.noticeRoute i n).1 := by
  unfold St.noticeRoute; seq_auto

theorem St.noticeVoid_seq (i : Nat) : Mints 0 0 0 st (st.noticeVoid i).1 := by
  unfold St.noticeVoid; seq_auto

theorem St.noticeSend_seq (i : Nat) : Mints 0 0 0 st (st.noticeSend i).1 := by
  unfold St.noticeSend; seq_auto

theorem St.dispatchNotice_seq (i : Nat) : Mints 0 0 0 st (st.dispatchNotice i).1 := by
  unfold St.dispatchNotice; seq_auto

theorem St.roundNotices_seq (ch : Bool) : Mints 0 0 0 st (st.roundNotices ch).1 := by
  unfold St.roundNotices; seq_auto

/-- A round takes at most one number for each session it walks, by `relaunchRecord`. -/
theorem St.roundSessions_seq (ch : Bool) : Mints st.s.sessions.length 0 0 st (st.roundSessions ch).1 := by
  unfold St.roundSessions
  dsimp only
  refine (foldl_seq_cost _ ?_ _ (st, ch)).mono (by simp) (Nat.le_refl _) (Nat.le_refl _)
  intro _ _
  repeat' seq_step

theorem St.round_seq : Mints st.s.sessions.length 0 0 st st.round.1 := by
  unfold St.round
  dsimp only
  exact (St.roundSessions_seq st false).post (St.roundNotices_seq _ _)

end

theorem dispatchN_seq : ∀ (n : Nat) (st : St), Mints (n * st.s.sessions.length) 0 0 st (dispatchN n st)
  | 0, st => Mints.refl st
  | n + 1, st => by
    unfold dispatchN
    dsimp only
    have hr := St.round_seq st
    have hS : st.round.1.s.sessions.length ≤ st.s.sessions.length := by have := hr.2.1; omega
    split
    · refine (hr.trans (dispatchN_seq n st.round.1)).mono ?_ (by omega) (by omega)
      have := Nat.mul_le_mul_left n hS
      rw [Nat.add_one_mul]
      omega
    · exact hr.mono (by rw [Nat.add_one_mul]; omega) (by omega) (by omega)

section
variable (st : St)

/-- The dispatch runs at most `3·sessions + 3·notices + 2` rounds over the sessions it starts with,
since no round adds one. -/
theorem St.dispatch_seq :
    Mints ((3 * st.s.sessions.length + 3 * st.s.notices.length + 2) * st.s.sessions.length) 0 0 st st.dispatch :=
  dispatchN_seq _ st

theorem St.tellWork_seq : Mints 0 0 0 st st.tellWork := by
  unfold St.tellWork; seq_auto

theorem St.updateAlarm_seq : Mints 0 0 0 st st.updateAlarm := by
  unfold St.updateAlarm; seq_auto

end

/-! ## The step -/

theorem seqsBelow_step (l : Limits) (s : State) (e : Event) (h : SeqsBelow s) (hr : SeqRoom s) :
    SeqsBelow (step l s e).1 := by
  dsimp only [step]
  have m1 := St.expire_seq ⟨l, { s with now := max s.now e.at }, []⟩
  have g1 : SeqsFit (mintBound s) (St.expire ⟨l, { s with now := max s.now e.at }, []⟩) := m1.1 _ ⟨h, hr⟩
  have hs1 : (St.expire ⟨l, { s with now := max s.now e.at }, []⟩).s.sessions.length ≤ s.sessions.length :=
    m1.2.1
  have hn1 : (St.expire ⟨l, { s with now := max s.now e.at }, []⟩).s.notices.length ≤ s.notices.length :=
    m1.2.2
  generalize St.expire ⟨l, { s with now := max s.now e.at }, []⟩ = st1 at g1 hs1 hn1 ⊢
  have m2 := St.apply_seq st1 e
  have hs2 : (st1.apply e).s.sessions.length ≤ s.sessions.length + 1 := by have := m2.2.1; omega
  have hn2 : (st1.apply e).s.notices.length ≤ s.notices.length + 1 := by have := m2.2.2; omega
  have hD : (3 * (st1.apply e).s.sessions.length + 3 * (st1.apply e).s.notices.length + 2) *
        (st1.apply e).s.sessions.length ≤
      (3 * (s.sessions.length + 1) + 3 * (s.notices.length + 1) + 2) * (s.sessions.length + 1) :=
    Nat.mul_le_mul (by omega) hs2
  have g2 : SeqsFit ((3 * (st1.apply e).s.sessions.length + 3 * (st1.apply e).s.notices.length + 2) *
      (st1.apply e).s.sessions.length) (st1.apply e) :=
    m2.1 _ (g1.mono (by unfold mintBound; omega))
  have g3 := (St.dispatch_seq (st1.apply e)).1 0 (by rw [Nat.zero_add]; exact g2)
  exact ((St.updateAlarm_seq _).1 0 ((St.tellWork_seq _).1 0 g3)).1

theorem seqsBelow_of_reachBelow (l : Limits) (s : State) (h : ReachBelow step l s) : SeqsBelow s := by
  induction h with
  | init => exact ⟨List.nodup_nil, fun _ hu => nomatch hu⟩
  | step e _ hr ih => exact seqsBelow_step l _ e ih hr

/-! ## The lookup by number finds the task the Go's lookup found -/

theorem find?_key_of_nodup {α κ : Type} [BEq κ] [LawfulBEq κ] (key : α → κ) :
    ∀ (xs : List α), (xs.map key).Nodup → ∀ {u : α}, u ∈ xs → xs.find? (fun v => key v == key u) = some u
  | [], _, _, hu => nomatch hu
  | y :: ys, hnd, u, hu => by
    rw [List.map_cons, List.nodup_cons] at hnd
    rcases List.mem_cons.1 hu with rfl | hu
    · simp
    · have hne : key y ≠ key u := fun he => hnd.1 (he ▸ List.mem_map_of_mem hu)
      rw [List.find?_cons_of_neg (by simpa using hne)]
      exact find?_key_of_nodup key ys hnd.2 hu

theorem St.taskBySeq_of_mem (st : St) (h : (st.s.tasks.map (·.seq)).Nodup) {u : Task}
    (hu : u ∈ st.s.tasks) : st.taskBySeq u.seq = some u :=
  find?_key_of_nodup (fun v : Task => v.seq) _ h hu

/-- With distinct numbers, the task the Go found by agent and id is the one its number finds. -/
theorem St.taskBySeq_of_taskOfID (st : St) (h : (st.s.tasks.map (·.seq)).Nodup) {a id : String} {u : Task}
    (hu : st.taskOfID a id = some u) : st.taskBySeq u.seq = some u :=
  st.taskBySeq_of_mem h (List.mem_of_find?_eq_some hu)

/-- With distinct numbers, the task the Go found by the effect it awaits is the one its number finds. -/
theorem St.taskBySeq_of_taskByEffect (st : St) (h : (st.s.tasks.map (·.seq)).Nodup) {id : Core.EffectID}
    {u : Task} (hu : st.taskByEffect id = some u) : st.taskBySeq u.seq = some u :=
  st.taskBySeq_of_mem h (List.mem_of_find?_eq_some hu)

/-- With distinct numbers, the task the Go found by agent and number is the one its number finds. -/
theorem St.taskBySeq_of_taskOf (st : St) (h : (st.s.tasks.map (·.seq)).Nodup) {a : String} {seq : Int64}
    {u : Task} (hu : st.taskOf a seq = some u) : st.taskBySeq u.seq = some u :=
  st.taskBySeq_of_mem h (List.mem_of_find?_eq_some hu)

/-! ## The bound is needed -/

instance seqsBelowDecidable (s : State) : Decidable (SeqsBelow s) := by unfold SeqsBelow; infer_instance

def wrapState : State :=
  { (default : State) with
    lastSeq := Int64.maxValue
    tasks := [{ (default : Task) with id := "T0", agent := "a", seq := Int64.minValue, phase := TaskQueued }] }

def wrapReady : Event :=
  { (default : Event) with
    kind := EventTaskReady, taskReady := { (default : TaskReady) with task := "T1", agent := "b" } }

set_option maxRecDepth 100000 in
/-- Without the room, one `task_ready` wraps `lastSeq` to the number the state's task holds. -/
theorem wrap_breaks_numbers :
    SeqsBelow wrapState ∧ ¬ SeqRoom wrapState ∧ ¬ SeqsBelow (step default wrapState wrapReady).1 := by
  decide +kernel

/-- info: 'Delivery.seqsBelow_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms seqsBelow_step
/-- info: 'Delivery.seqsBelow_of_reachBelow' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms seqsBelow_of_reachBelow
/-- info: 'Delivery.St.taskBySeq_of_mem' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms St.taskBySeq_of_mem
/-- info: 'Delivery.St.taskBySeq_of_taskOfID' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms St.taskBySeq_of_taskOfID
/-- info: 'Delivery.St.taskBySeq_of_taskByEffect' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms St.taskBySeq_of_taskByEffect
/-- info: 'Delivery.St.taskBySeq_of_taskOf' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms St.taskBySeq_of_taskOf
/-- info: 'Delivery.wrap_breaks_numbers' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wrap_breaks_numbers

end Delivery
