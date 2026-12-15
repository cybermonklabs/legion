import Lean
import Cores.Delivery.Frame
import Cores.Delivery.SeqProofs

/-!
# `Delivery.OpensBound`: each deliver Open names its task and its bound; the unblock opens

Every deliver Open of the copy is `St.openDeliver agent id`, which reads the agent's owner and
whether its session is up as it opens, while the task `(agent, id)` is held.

The expiry opens one when a task's turn or doubt runs out (`requeueOrDrop`); the expiry writes no
session's owner or `up` and adds no task, so the Open names a task of the state the step started
from, under that state's bound. Of the rows, only `up`, `down` and `facts` write a session's owner
or `up`, and only their event's agent's (`ChangesSession`); the dispatch, `tellWork` and
`updateAlarm` write none.

An Open of the event's row or of the dispatch names a task the step ends with, under the bound it
ends with: nothing after the Open writes that agent's owner or `up` or removes that task. The
`facts` and `down` rows write the session before they open; the dispatch removes no task; and
`down`'s loop removes at most the task of the number it is at, while each earlier Open of the loop
named the task of an earlier number, so with distinct numbers that task stays (`Holds` with the
numbers still to come).

`facts_open_of_nodup` follows the unblock's loop to the task: an obligation opened before it, in
the expiry or in the loop, is either of the task's subject (so its Open is the one wanted) or of
another subject, and with distinct numbers the loop meets the task itself.
-/

namespace Delivery
namespace OpensBound

/-! ## Lists -/

theorem mem_modifyFirst_of_mem {α : Type} (p : α → Bool) (f : α → α) {z : α} :
    ∀ xs : List α, z ∈ xs → z ∈ modifyFirst p f xs ∨ f z ∈ modifyFirst p f xs
  | [], h => by simp at h
  | y :: ys, h => by
    unfold modifyFirst
    split
    · simp only [List.mem_cons] at h ⊢
      rcases h with rfl | h
      · exact Or.inr (Or.inl rfl)
      · exact Or.inl (Or.inr h)
    · simp only [List.mem_cons] at h ⊢
      rcases h with rfl | h
      · exact Or.inl (Or.inl rfl)
      · rcases mem_modifyFirst_of_mem p f ys h with h | h
        · exact Or.inl (Or.inr h)
        · exact Or.inr (Or.inr h)

theorem mem_modifyFirst_src {α : Type} (p : α → Bool) (f : α → α) {z : α} :
    ∀ xs : List α, z ∈ modifyFirst p f xs → z ∈ xs ∨ ∃ y ∈ xs, z = f y
  | [], h => by simp [modifyFirst] at h
  | y :: ys, h => by
    unfold modifyFirst at h
    split at h
    · simp only [List.mem_cons] at h
      rcases h with rfl | h
      · exact Or.inr ⟨y, List.mem_cons_self, rfl⟩
      · exact Or.inl (List.mem_cons_of_mem _ h)
    · simp only [List.mem_cons] at h
      rcases h with rfl | h
      · exact Or.inl List.mem_cons_self
      · rcases mem_modifyFirst_src p f ys h with h | ⟨w, hw, rfl⟩
        · exact Or.inl (List.mem_cons_of_mem _ h)
        · exact Or.inr ⟨w, List.mem_cons_of_mem _ hw, rfl⟩

theorem map_modifyFirst {α κ : Type} (p : α → Bool) (f : α → α) (key : α → κ)
    (hk : ∀ x, key (f x) = key x) : ∀ xs : List α, (modifyFirst p f xs).map key = xs.map key
  | [] => rfl
  | y :: ys => by
    unfold modifyFirst
    split
    · simp [hk]
    · simp [map_modifyFirst p f key hk ys]

theorem find?_modifyFirst_self {α : Type} (p : α → Bool) (f : α → α) (hp : ∀ x, p (f x) = p x) :
    ∀ xs : List α, (modifyFirst p f xs).find? p = (xs.find? p).map f
  | [] => rfl
  | y :: ys => by
    unfold modifyFirst
    split
    · rename_i hy
      simp [hp, hy]
    · rename_i hy
      simp only [Bool.not_eq_true] at hy
      simp [hy, find?_modifyFirst_self p f hp ys]

theorem find?_modifyFirst_other {α : Type} (p q : α → Bool) (f : α → α)
    (hpq : ∀ x, p x = true → q x = false) (hq : ∀ x, q (f x) = q x) :
    ∀ xs : List α, (modifyFirst p f xs).find? q = xs.find? q
  | [] => rfl
  | y :: ys => by
    unfold modifyFirst
    split
    · rename_i hy
      simp [hq, hpq y hy]
    · simp [List.find?_cons, find?_modifyFirst_other p q f hpq hq ys]

theorem find?_map_key {α κ : Type} (q : α → Bool) (f : α → α) (k : α → κ) (hq : ∀ x, q (f x) = q x)
    (hk : ∀ x, k (f x) = k x) : ∀ xs : List α, ((xs.map f).find? q).map k = (xs.find? q).map k
  | [] => rfl
  | y :: ys => by
    rw [List.map_cons, List.find?_cons, List.find?_cons, hq]
    cases q y
    · exact find?_map_key q f k hq hk ys
    · exact congrArg some (hk y)

theorem find?_insertBy_none {α : Type} (lt : α → α → Bool) (x : α) (q : α → Bool) :
    ∀ xs : List α, xs.find? q = none → (insertBy lt x xs).find? q = if q x then some x else none
  | [], _ => by cases hq : q x <;> simp [insertBy, hq]
  | y :: ys, h => by
    rw [List.find?_eq_none] at h
    have hy : q y = false := by simpa using h y List.mem_cons_self
    have hys : ys.find? q = none := List.find?_eq_none.2 fun z hz => h z (List.mem_cons_of_mem _ hz)
    unfold insertBy
    split
    · simp [hy, find?_insertBy_none lt x q ys hys]
    · cases hq : q x <;> simp [hq, hy, hys]

theorem find?_insertBy_false {α : Type} (lt : α → α → Bool) (x : α) (q : α → Bool) (hx : q x = false) :
    ∀ xs : List α, (insertBy lt x xs).find? q = xs.find? q
  | [] => by simp [insertBy, hx]
  | y :: ys => by
    unfold insertBy
    split
    · simp [List.find?_cons, find?_insertBy_false lt x q hx ys]
    · simp [List.find?_cons, hx]

theorem removeFirst_sublist {α : Type} (p : α → Bool) : ∀ xs : List α, (removeFirst p xs).Sublist xs
  | [] => List.Sublist.slnil
  | y :: ys => by
    unfold removeFirst
    split
    · exact List.sublist_cons_self y ys
    · exact (removeFirst_sublist p ys).cons_cons y

theorem sublist_of_eq {α : Type} {l₁ l₂ : List α} (h : l₁ = l₂) : l₁.Sublist l₂ := by
  subst h; exact List.Sublist.refl _

theorem mem_modifyIdx_cases {α : Type} (g : α → α) :
    ∀ (i : Nat) (xs : List α) (z : α), z ∈ xs → z ∈ modifyIdx i g xs ∨ xs[i]? = some z
  | _, [], _, h => by simp at h
  | 0, y :: ys, z, h => by
    rcases List.mem_cons.1 h with rfl | h
    · exact Or.inr (by simp)
    · exact Or.inl (by simp [modifyIdx, h])
  | n + 1, y :: ys, z, h => by
    rcases List.mem_cons.1 h with rfl | h
    · exact Or.inl (by simp [modifyIdx])
    · rcases mem_modifyIdx_cases g n ys z h with h | h
      · exact Or.inl (by simp [modifyIdx, h])
      · exact Or.inr (by simpa using h)

theorem getD_key {α κ : Type} {k : α → κ} {o1 o2 : Option α} (d : α) (h : o1.map k = o2.map k) :
    k (o1.getD d) = k (o2.getD d) := by
  cases o1 <;> cases o2 <;> simp_all

theorem find?_seq_of_nodup : ∀ (T : List Task) (u : Task), (T.map (·.seq)).Nodup → u ∈ T →
    T.find? (·.seq == u.seq) = some u
  | [], _, _, h => by simp at h
  | v :: vs, u, hN, hu => by
    rw [List.map_cons, List.nodup_cons] at hN
    rcases List.mem_cons.1 hu with rfl | hu
    · simp
    · have hne : (v.seq == u.seq) = false := by
        rw [beq_eq_false_iff_ne]
        intro h
        exact hN.1 (List.mem_map.2 ⟨u, hu, h.symm⟩)
      rw [List.find?_cons, hne]
      exact find?_seq_of_nodup vs u hN.2 hu

theorem foldl_reach {α : Type} (g : St → α → St) (P Q : St → Prop) (k : α)
    (hP : ∀ st a, P st → P (g st a)) (hQ : ∀ st a, P st → Q st → Q (g st a))
    (hk : ∀ st, P st → Q (g st k)) :
    ∀ (L : List α) (st : St), P st → (Q st ∨ k ∈ L) → Q (L.foldl g st)
  | [], _, _, h => by
    rcases h with h | h
    · exact h
    · simp at h
  | a :: as, st, hp, h => by
    refine foldl_reach g P Q k hP hQ hk as _ (hP st a hp) ?_
    rcases h with h | h
    · exact Or.inl (hQ st a hp h)
    · rcases List.mem_cons.1 h with rfl | h
      · exact Or.inl (hk st hp)
      · exact Or.inr h

/-! ## Sessions -/

/-- What a row reads of a session to open a deliver obligation and name its owner and bound. -/
def sessKey (x : Session) : Bool × Facts × Bool := (x.known, x.facts, x.up)

theorem openedBy_of_key {x y : Session} (h : sessKey x = sessKey y) : openedBy x = openedBy y := by
  simp only [sessKey, Prod.mk.injEq] at h
  simp only [openedBy, h.2.1, h.2.2]

theorem sess_of_sessions {st st' : St} (h : st'.s.sessions = st.s.sessions) (a : String) :
    st'.sess a = st.sess a := by
  unfold St.sess St.session; rw [h]

theorem sess_onSession_key (st : St) (a b : String) (f : Session → Session) (ha : ∀ x, (f x).agent = x.agent)
    {κ : Type} (k : Session → κ) (hk : ∀ x, k (f x) = k x) : k ((st.onSession a f).sess b) = k (st.sess b) := by
  unfold St.sess St.session
  exact getD_key _ (find?_modifyFirst _ (·.agent == b) f k (fun x => by simp [ha]) hk _)

theorem sess_onSession_other (st : St) (a b : String) (f : Session → Session)
    (ha : ∀ x, (f x).agent = x.agent) (hab : a ≠ b) : (st.onSession a f).sess b = st.sess b := by
  unfold St.sess St.session
  show ((modifyFirst (·.agent == a) f st.s.sessions).find? (·.agent == b)).getD default = _
  rw [find?_modifyFirst_other _ _ f (fun x hx => by
      show (x.agent == b) = false
      simp only [beq_iff_eq] at hx
      rw [beq_eq_false_iff_ne, hx]
      exact hab) (fun x => by simp [ha])]

theorem sess_onSession_self (st : St) (a : String) (f : Session → Session) (ha : ∀ x, (f x).agent = x.agent)
    (hs : (st.session a).isSome = true) : (st.onSession a f).sess a = f (st.sess a) := by
  obtain ⟨x, hx⟩ := Option.isSome_iff_exists.1 hs
  unfold St.session at hx
  unfold St.sess St.session
  show ((modifyFirst (·.agent == a) f st.s.sessions).find? (·.agent == a)).getD default = _
  rw [find?_modifyFirst_self (fun x : Session => x.agent == a) f (fun y => by simp [ha]), hx]
  rfl

theorem ensureSession_none {st : St} {a : String} (hn : ¬ (st.session a).isSome = true) :
    st.s.sessions.find? (·.agent == a) = none := by
  unfold St.session at hn
  cases h : st.s.sessions.find? (·.agent == a) with
  | none => rfl
  | some y => rw [h] at hn; exact absurd rfl hn

theorem ensureSession_isSome (st : St) (a : String) : ((st.ensureSession a).session a).isSome = true := by
  unfold St.ensureSession
  split
  · assumption
  · rename_i hn
    have hf := ensureSession_none hn
    unfold St.session
    show ((insertBy sessionLt _ st.s.sessions).find? _).isSome = true
    rw [find?_insertBy_none _ _ _ _ hf]
    simp

theorem ensureSession_key (st : St) (a b : String) :
    sessKey ((st.ensureSession a).sess b) = sessKey (st.sess b) := by
  unfold St.ensureSession
  split
  · rfl
  · rename_i hn
    have hf := ensureSession_none hn
    unfold St.sess St.session
    show sessKey (((insertBy sessionLt { (default : Session) with agent := a, activity := ActivityUnknown }
      st.s.sessions).find? (·.agent == b)).getD default) = _
    by_cases hab : a = b
    · subst hab
      rw [find?_insertBy_none _ _ _ _ hf, hf]
      simp [sessKey]
    · rw [find?_insertBy_false _ _ _ (by simp [hab])]

theorem ensureSession_tasks (st : St) (a : String) : (st.ensureSession a).s.tasks = st.s.tasks := by
  unfold St.ensureSession; split <;> rfl

theorem ensureSession_effects (st : St) (a : String) : (st.ensureSession a).effects = st.effects := by
  unfold St.ensureSession; split <;> rfl

theorem ensureSession_owed (st : St) (a : String) : (st.ensureSession a).s.owed = st.s.owed := by
  unfold St.ensureSession; split <;> rfl

theorem entry_tasks (st : St) (a role : String) (f : RoleEntry → RoleEntry) :
    (st.entry a role f).s.tasks = st.s.tasks := by
  unfold St.entry; dsimp only; split <;> rfl

/-! ## `openDeliver` -/

theorem openDeliver_cases (st : St) (a t : String) :
    st.openDeliver a t = st ∨
    ((st.openDeliver a t).effects = st.effects ++ [{ openEffect ⟨KindDeliver, deliverSubject a t,
        st.s.lastEpisode + 1, (st.sess a).facts.owner,
        if (st.sess a).up then Core.DeliverBound else Core.StartBound, 0⟩ with id := st.s.lastEffect + 1 }] ∧
      (st.openDeliver a t).s.tasks = st.s.tasks ∧ (st.openDeliver a t).s.sessions = st.s.sessions ∧
      (st.openDeliver a t).s.owed =
        insertBy owedLt ⟨KindDeliver, deliverSubject a t, st.s.lastEpisode + 1, deliverSubject a t⟩ st.s.owed) := by
  unfold St.openDeliver
  dsimp only
  split
  · exact Or.inl rfl
  · exact Or.inr ⟨rfl, rfl, rfl, rfl⟩

theorem openDeliver_opens (st : St) (a t : String) (hk : (st.sess a).known = true)
    (hb : (st.sess a).facts.blocked = "") (ho : (st.owedOf KindDeliver (deliverSubject a t)).isSome = false) :
    (st.openDeliver a t).effects = st.effects ++ [{ openEffect ⟨KindDeliver, deliverSubject a t,
        st.s.lastEpisode + 1, (st.sess a).facts.owner,
        if (st.sess a).up then Core.DeliverBound else Core.StartBound, 0⟩ with id := st.s.lastEffect + 1 }] := by
  unfold St.openDeliver
  simp only [hk, hb, ho, Bool.not_true, bne_self_eq_false, Bool.or_false, Bool.false_eq_true, ↓reduceIte]
  rfl

/-! ## What a write keeps -/

def Quiet (st st' : St) : Prop :=
  ∀ x ∈ st'.effects, x.kind = EffectOpen → x.«open».kind = KindDeliver → x ∈ st.effects

def Silent (B : List Effect) (st : St) : Prop :=
  ∀ x ∈ st.effects, x.kind = EffectOpen → x.«open».kind = KindDeliver → x ∈ B

def NamedOpen (K : List Int64) (st : St) (x : Effect) : Prop :=
  ∃ v ∈ st.s.tasks, v.seq ∉ K ∧ x.«open».subject = deliverSubject v.agent v.id ∧
    (x.«open».owner, x.«open».workLimit) = openedBy (st.sess v.agent)

def Named (B : List Effect) (K : List Int64) (st : St) : Prop :=
  ∀ x ∈ st.effects, x.kind = EffectOpen → x.«open».kind = KindDeliver → x ∈ B ∨ NamedOpen K st x

def SessFrame (A : List String) (st st' : St) : Prop :=
  ∀ a, a ∉ A → openedBy (st'.sess a) = openedBy (st.sess a)

def Grows (st st' : St) : Prop := ∀ x ∈ st.effects, x ∈ st'.effects

/-- A write that keeps every Open named: it opens nothing, keeps a task under each number outside
`K` by its agent and id, and keeps every session's owner and bound. -/
def Holds (K : List Int64) (st st' : St) : Prop :=
  Quiet st st' ∧
    (∀ v ∈ st.s.tasks, v.seq ∉ K → ∃ w ∈ st'.s.tasks, w.seq = v.seq ∧ w.agent = v.agent ∧ w.id = v.id) ∧
    SessFrame [] st st' ∧ Grows st st'

def OpensFor (S : String) (st : St) : Prop :=
  ∃ x ∈ st.effects, x.kind = EffectOpen ∧ x.«open».kind = KindDeliver ∧ x.«open».subject = S

def OwesNone (S : String) (st : St) : Prop :=
  ∀ o ∈ st.s.owed, o.kind = KindDeliver → o.carrier ≠ S ∧ o.subject ≠ S

/-- What the expiry keeps, for the Opens it makes before the row and for the unblock's loop after it. -/
def XKeeps (st st' : St) : Prop :=
  (st'.s.tasks.map (·.seq)).Sublist (st.s.tasks.map (·.seq)) ∧
    (∀ u ∈ st.s.tasks, u.withdrawn = "" → u.phase ≠ TaskRunning →
      ∃ w ∈ st'.s.tasks, w.seq = u.seq ∧ w.agent = u.agent ∧ w.id = u.id ∧ w.withdrawn = "" ∧
        w.phase ≠ TaskRunning) ∧
    (∀ v ∈ st'.s.tasks, ∃ w ∈ st.s.tasks, w.agent = v.agent ∧ w.id = v.id) ∧
    (∀ a, sessKey (st'.sess a) = sessKey (st.sess a)) ∧
    Grows st st' ∧
    (∀ x ∈ st'.effects, x.kind = EffectOpen → x.«open».kind = KindDeliver → x ∈ st.effects ∨ NamedOpen [] st x) ∧
    ∀ S, OwesNone S st → OpensFor S st' ∨ OwesNone S st'

/-! ## Peeling a chain of writes -/

/-- Proves that an effect constructor's kind is not `open`. -/
macro "ob_kinds" : tactic => `(tactic| (simp only [effect, renderEffect, prepareEffect, promptEffect,
  askStateEffect, compactEffect, publishEffect, taskStartedEffect, taskEndedEffect, invalidateEffect,
  noticeCarriedEffect, needEffect, noNeedEffect, replaceEffect, failEffect, progressEffect, workEffect,
  waitEndedEffect, alarmEffect, EffectRender, EffectPrepare, EffectPrompt, EffectAskState, EffectCompact,
  EffectPublish, EffectTaskStarted, EffectTaskEnded, EffectInvalidateWork, EffectAlarm, EffectNeed,
  EffectNoNeed, EffectReplace, EffectFail, EffectProgress, EffectWork, EffectWaitEnded]) <;> decide)

/-- The side conditions of the lemmas `ob_peel` applies. -/
macro "ob_side" : tactic => `(tactic| first
  | (intro _; rfl)
  | rfl
  | ob_kinds
  | (intro _; exact Or.inr rfl)
  | exact Or.inr (fun _ => rfl)
  | exact Or.inl (by simp)
  | (intro _; simp [mooting, closing, mootEffect, closeEffect, effect, EffectMoot, EffectClose, EffectOpen])
  | (simp; done))

open Lean Elab Tactic Meta in
/-- Peels the outermost call of the chain on the right of a `Quiet`, `SessFrame`, `Holds`, `XKeeps`
or `Grows` goal by the call's lemma of that relation, `<relation>.<function>`, as `ext_peel` does for
`Ext`. -/
elab "ob_peel" : tactic => withMainContext do
  let g ← getMainGoal
  let ty := (← instantiateMVars (← g.getType)).consumeMData
  let some rel := ty.getAppFn.constName? | throwError "ob_peel: no relation"
  unless [``Quiet, ``SessFrame, ``Holds, ``XKeeps, ``Grows].contains rel do
    throwError "ob_peel: {rel} is not peeled"
  let args := ty.getAppArgs
  if args.size < 2 then throwError "ob_peel: no states"
  let st := args[args.size - 2]!
  let t := args[args.size - 1]!.consumeMData.headBeta
  if t == st then
    evalTactic (← `(tactic| apply $(mkIdent (rel ++ `refl))))
    return
  if t.isAppOfArity ``Prod.fst 3 && t.appArg!.consumeMData.isAppOfArity ``Prod.mk 4 then
    evalTactic (← `(tactic| dsimp only))
    return
  let pair := t.isAppOfArity ``Prod.fst 3
  let call := if pair then t.appArg!.consumeMData.headBeta else t
  let trans := mkIdent (rel ++ `trans)
  if call.isAppOfArity ``List.foldl 5 then
    let lem := mkIdent (rel ++ (if pair then `foldl_pair else `foldl_st))
    evalTactic (← `(tactic| refine $trans ?_ ($lem _ ?_ _ _)))
    return
  let some h := call.getAppFn.constName? | throwError "ob_peel: no call"
  let lem := rel ++ Name.mkSimple h.getString!
  unless (← getEnv).contains lem do throwError "ob_peel: no {lem}"
  let some x := call.getAppArgs[0]? | throwError "ob_peel: no argument"
  let xs ← Term.exprToSyntax x
  evalTactic (← `(tactic| refine $trans (b := $xs) ?_ ?_))
  evalTactic (← `(tactic| rotate_left))
  evalTactic (← `(tactic| apply $(mkIdent lem) <;> try ob_side))

macro "ob_body" : tactic => `(tactic| repeat' (first | ob_peel | dsimp only | split))

/-- A body, and the body of each fold in it. -/
syntax "ob_auto" : tactic
macro_rules | `(tactic| ob_auto) => `(tactic| (ob_body <;> (intro _ _; ob_auto)))

/-! ## `Quiet`: a write that opens no deliver obligation -/

theorem Quiet.refl (st : St) : Quiet st st := fun _ hx _ _ => hx

theorem Quiet.trans {a b c : St} (h1 : Quiet a b) (h2 : Quiet b c) : Quiet a c :=
  fun x hx hk hd => h1 x (h2 x hx hk hd) hk hd

theorem Quiet.of_eff {st st' : St} (h : st'.effects = st.effects) : Quiet st st' :=
  fun x hx _ _ => by rw [← h]; exact hx

theorem Quiet.foldl_st {α : Type} (g : St → α → St) (hg : ∀ st a, Quiet st (g st a)) :
    ∀ (L : List α) (st : St), Quiet st (L.foldl g st)
  | [], _ => Quiet.refl _
  | a :: as, st => (hg st a).trans (Quiet.foldl_st g hg as _)

theorem Quiet.foldl_pair {α : Type} (g : St × Bool → α → St × Bool) (hg : ∀ acc a, Quiet acc.1 (g acc a).1) :
    ∀ (L : List α) (acc : St × Bool), Quiet acc.1 (L.foldl g acc).1
  | [], _ => Quiet.refl _
  | a :: as, acc => (hg acc a).trans (Quiet.foldl_pair g hg as _)

theorem Quiet.emit (st : St) (x : Effect) (hk : x.kind ≠ EffectOpen) : Quiet st (st.emit x) := by
  intro y hy hyk _
  change y ∈ st.effects ++ [{ x with id := st.s.lastEffect + 1 }] at hy
  rcases List.mem_append.1 hy with hy | hy
  · exact hy
  · rw [List.mem_singleton] at hy
    subst hy
    exact absurd hyk hk

theorem Quiet.emitAwaited (st : St) (x : Effect) (hk : x.kind ≠ EffectOpen) : Quiet st (st.emitAwaited x).1 := by
  intro y hy hyk _
  change y ∈ st.effects ++ [{ x with id := st.s.lastEffect + 1 }] at hy
  rcases List.mem_append.1 hy with hy | hy
  · exact hy
  · rw [List.mem_singleton] at hy
    subst hy
    exact absurd hyk hk

theorem Quiet.setState (st : St) (s : State) : Quiet st (st.setState s) := Quiet.of_eff rfl
theorem Quiet.setSessions (st : St) (xs : List Session) : Quiet st (st.setSessions xs) := Quiet.of_eff rfl
theorem Quiet.setTasks (st : St) (us : List Task) : Quiet st (st.setTasks us) := Quiet.of_eff rfl
theorem Quiet.setNotices (st : St) (ns : List Notice) : Quiet st (st.setNotices ns) := Quiet.of_eff rfl
theorem Quiet.setOwed (st : St) (os : List Owed) : Quiet st (st.setOwed os) := Quiet.of_eff rfl
theorem Quiet.setPending (st : St) (ps : List Pending) : Quiet st (st.setPending ps) := Quiet.of_eff rfl
theorem Quiet.onSession (st : St) (a : String) (f : Session → Session) : Quiet st (st.onSession a f) :=
  Quiet.of_eff rfl
theorem Quiet.onTask (st : St) (seq : Int64) (f : Task → Task) : Quiet st (st.onTask seq f) := Quiet.of_eff rfl
theorem Quiet.onNotice (st : St) (id : String) (f : Notice → Notice) : Quiet st (st.onNotice id f) :=
  Quiet.of_eff rfl
theorem Quiet.onNoticeIdx (st : St) (i : Nat) (f : Notice → Notice) : Quiet st (st.onNoticeIdx i f) :=
  Quiet.of_eff rfl
theorem Quiet.addTask (st : St) (u : Task) : Quiet st (st.addTask u) := Quiet.of_eff rfl
theorem Quiet.removeTask (st : St) (seq : Int64) : Quiet st (st.removeTask seq) := Quiet.of_eff rfl
theorem Quiet.removeNotice (st : St) (id : String) : Quiet st (st.removeNotice id) := Quiet.of_eff rfl
theorem Quiet.begin (st : St) (id : Core.EffectID) : Quiet st (st.begin id) := Quiet.of_eff rfl
theorem Quiet.owe (st : St) (o : Owed) : Quiet st (st.owe o) := Quiet.of_eff rfl

theorem Quiet.ensureSession (st : St) (a : String) : Quiet st (st.ensureSession a) := by
  unfold St.ensureSession; ob_body
theorem Quiet.takePending (st : St) (id : Core.EffectID) : Quiet st (st.takePending id).1 := by
  unfold St.takePending; ob_body
theorem Quiet.cancel (st : St) (id : Core.EffectID) : Quiet st (st.cancel id).1 := by
  unfold St.cancel; ob_body
theorem Quiet.observe (st : St) (a : String) (obs : Obs) : Quiet st (st.observe a obs).1 := by
  unfold St.observe; ob_body
theorem Quiet.entry (st : St) (a role : String) (f : RoleEntry → RoleEntry) : Quiet st (st.entry a role f) := by
  unfold St.entry; ob_body
theorem Quiet.busy (st : St) (a task : String) (newer : Bool) : Quiet st (st.busy a task newer) := by
  unfold St.busy; ob_body
theorem Quiet.dropWithdrawn (st : St) (seq : Int64) : Quiet st (st.dropWithdrawn seq).1 := by
  unfold St.dropWithdrawn; ob_body
theorem Quiet.unneed (st : St) (n : Notice) : Quiet st (st.unneed n) := by
  unfold St.unneed; ob_body
theorem Quiet.chargePrompt (st : St) (a : String) : Quiet st (st.chargePrompt a) := by
  unfold St.chargePrompt; ob_body

theorem Quiet.endOwed (st : St) (p : Owed → Bool) (mk : Owed → Effect) (hmk : ∀ o, (mk o).kind ≠ EffectOpen) :
    Quiet st (st.endOwed p mk) := by
  unfold St.endOwed
  dsimp only
  refine Quiet.trans ?_ (Quiet.of_eff rfl)
  refine Quiet.foldl_st _ (fun st' o => ?_) _ _
  split
  · exact Quiet.emit _ _ (hmk o)
  · exact Quiet.refl _

theorem Quiet.closeCarried (st : St) (u : Task) (outcome : String) : Quiet st (st.closeCarried u outcome) :=
  Quiet.endOwed _ _ _ fun _ => by simp [closing, closeEffect, effect, EffectClose, EffectOpen]
theorem Quiet.mootCarried (st : St) (u : Task) (by_ : String) : Quiet st (st.mootCarried u by_) :=
  Quiet.endOwed _ _ _ fun _ => by simp [mooting, mootEffect, effect, EffectMoot, EffectOpen]
theorem Quiet.mootAgent (st : St) (a by_ : String) : Quiet st (st.mootAgent a by_) := by
  unfold St.mootAgent
  exact Quiet.endOwed _ _ _ fun _ => by simp [mooting, mootEffect, effect, EffectMoot, EffectOpen]

theorem Quiet.addNotice (st : St) (id to issue cause : String) (telling : Bool) :
    Quiet st (st.addNotice id to issue cause telling) := by
  unfold St.addNotice
  split
  · exact Quiet.refl st
  · dsimp only
    split
    · exact Quiet.of_eff rfl
    · intro x hx _ hd
      change x ∈ st.effects ++ [_] at hx
      rcases List.mem_append.1 hx with hx | hx
      · exact hx
      · rw [List.mem_singleton] at hx
        subst hx
        exact absurd hd (show ¬ KindNotice = KindDeliver by decide)

theorem Quiet.confirm (st : St) (seq : Int64) : Quiet st (st.confirm seq) := by
  unfold St.confirm; ob_body
theorem Quiet.answerRejected (st : St) (u : Task) (ev : PromptAnswer) (newer : Bool) :
    Quiet st (st.answerRejected u ev newer).1 := by
  unfold St.answerRejected; ob_body
theorem Quiet.answerOutcome (st : St) (u : Task) (ev : PromptAnswer) (newer : Bool) :
    Quiet st (st.answerOutcome u ev newer) := by
  unfold St.answerOutcome; ob_body
theorem Quiet.replayedStart (st : St) (ev : Turn) : Quiet st (st.replayedStart ev) := by
  unfold St.replayedStart; ob_body

theorem Quiet.taskWithdrawn (st : St) (w : Withdrawn) : Quiet st (st.taskWithdrawn w) := by
  unfold St.taskWithdrawn; ob_body
theorem Quiet.noticeWithdrawn (st : St) (w : Withdrawn) : Quiet st (st.noticeWithdrawn w) := by
  unfold St.noticeWithdrawn; ob_body
theorem Quiet.compactAsked (st : St) (ev : CompactAsked) : Quiet st (st.compactAsked ev) := by
  unfold St.compactAsked; ob_body
theorem Quiet.workPoint (st : St) (ev : WorkPoint) : Quiet st (st.workPoint ev) := by
  unfold St.workPoint; ob_body
theorem Quiet.connected (st : St) (ev : Connected) : Quiet st (st.connected ev) := by
  unfold St.connected; ob_body
theorem Quiet.turnStarted (st : St) (ev : Turn) : Quiet st (st.turnStarted ev) := by
  unfold St.turnStarted; ob_body
theorem Quiet.turnEnded (st : St) (ev : Turn) : Quiet st (st.turnEnded ev) := by
  unfold St.turnEnded; ob_body
theorem Quiet.stepSeen (st : St) (ev : Turn) : Quiet st (st.stepSeen ev) := by
  unfold St.stepSeen; ob_body
theorem Quiet.activityReported (st : St) (ev : Background) : Quiet st (st.activityReported ev) := by
  unfold St.activityReported; ob_body
theorem Quiet.turnOutcome (st : St) (ev : TurnOutcome) : Quiet st (st.turnOutcome ev) := by
  unfold St.turnOutcome; ob_body
theorem Quiet.noticeShown (st : St) (ev : NoticeShown) : Quiet st (st.noticeShown ev) := by
  unfold St.noticeShown; ob_body
theorem Quiet.rendered (st : St) (ev : Rendered) : Quiet st (st.rendered ev) := by
  unfold St.rendered; ob_body
theorem Quiet.prepared (st : St) (ev : Prepared) : Quiet st (st.prepared ev) := by
  unfold St.prepared; ob_body
theorem Quiet.promptAnswer (st : St) (ev : PromptAnswer) : Quiet st (st.promptAnswer ev) := by
  unfold St.promptAnswer; ob_body
theorem Quiet.agentState (st : St) (ev : AgentState) : Quiet st (st.agentState ev) := by
  unfold St.agentState; ob_body
theorem Quiet.published (st : St) (ev : Published) : Quiet st (st.published ev) := by
  unfold St.published; ob_body
theorem Quiet.compactEnded (st : St) (id : Core.EffectID) (ok : Bool) : Quiet st (st.compactEnded id ok) := by
  unfold St.compactEnded; ob_body
theorem Quiet.up (st : St) (ev : Up) : Quiet st (st.up ev) := by
  unfold St.up; ob_body
theorem Quiet.restart (st : St) : Quiet st st.restart := by
  unfold St.restart; ob_body

/-! ## `SessFrame`: a write that keeps the owner and bound of each agent's session but `A`'s -/

theorem SessFrame.refl (A : List String) (st : St) : SessFrame A st st := fun _ _ => rfl

theorem SessFrame.trans {A : List String} {a b c : St} (h1 : SessFrame A a b) (h2 : SessFrame A b c) :
    SessFrame A a c := fun x hx => (h2 x hx).trans (h1 x hx)

theorem SessFrame.of_sessions {A : List String} {st st' : St} (h : st'.s.sessions = st.s.sessions) :
    SessFrame A st st' := fun a _ => by rw [sess_of_sessions h]

theorem SessFrame.foldl_st {A : List String} {α : Type} (g : St → α → St) (hg : ∀ st a, SessFrame A st (g st a)) :
    ∀ (L : List α) (st : St), SessFrame A st (L.foldl g st)
  | [], _ => SessFrame.refl _ _
  | a :: as, st => (hg st a).trans (SessFrame.foldl_st g hg as _)

theorem SessFrame.foldl_pair {A : List String} {α : Type} (g : St × Bool → α → St × Bool)
    (hg : ∀ acc a, SessFrame A acc.1 (g acc a).1) :
    ∀ (L : List α) (acc : St × Bool), SessFrame A acc.1 (L.foldl g acc).1
  | [], _ => SessFrame.refl _ _
  | a :: as, acc => (hg acc a).trans (SessFrame.foldl_pair g hg as _)

theorem SessFrame.setState (A : List String) (st : St) (s : State) (hs : s.sessions = st.s.sessions) :
    SessFrame A st (st.setState s) := SessFrame.of_sessions hs
theorem SessFrame.setTasks (A : List String) (st : St) (us : List Task) : SessFrame A st (st.setTasks us) :=
  SessFrame.of_sessions rfl
theorem SessFrame.setNotices (A : List String) (st : St) (ns : List Notice) :
    SessFrame A st (st.setNotices ns) := SessFrame.of_sessions rfl
theorem SessFrame.setOwed (A : List String) (st : St) (os : List Owed) : SessFrame A st (st.setOwed os) :=
  SessFrame.of_sessions rfl
theorem SessFrame.setPending (A : List String) (st : St) (ps : List Pending) :
    SessFrame A st (st.setPending ps) := SessFrame.of_sessions rfl
theorem SessFrame.onTask (A : List String) (st : St) (seq : Int64) (f : Task → Task) :
    SessFrame A st (st.onTask seq f) := SessFrame.of_sessions rfl
theorem SessFrame.onNotice (A : List String) (st : St) (id : String) (f : Notice → Notice) :
    SessFrame A st (st.onNotice id f) := SessFrame.of_sessions rfl
theorem SessFrame.onNoticeIdx (A : List String) (st : St) (i : Nat) (f : Notice → Notice) :
    SessFrame A st (st.onNoticeIdx i f) := SessFrame.of_sessions rfl
theorem SessFrame.addTask (A : List String) (st : St) (u : Task) : SessFrame A st (st.addTask u) :=
  SessFrame.of_sessions rfl
theorem SessFrame.removeTask (A : List String) (st : St) (seq : Int64) : SessFrame A st (st.removeTask seq) :=
  SessFrame.of_sessions rfl
theorem SessFrame.removeNotice (A : List String) (st : St) (id : String) :
    SessFrame A st (st.removeNotice id) := SessFrame.of_sessions rfl
theorem SessFrame.begin (A : List String) (st : St) (id : Core.EffectID) : SessFrame A st (st.begin id) :=
  SessFrame.of_sessions rfl
theorem SessFrame.owe (A : List String) (st : St) (o : Owed) : SessFrame A st (st.owe o) :=
  SessFrame.of_sessions rfl
theorem SessFrame.emit (A : List String) (st : St) (x : Effect) : SessFrame A st (st.emit x) :=
  SessFrame.of_sessions rfl
theorem SessFrame.emitAwaited (A : List String) (st : St) (x : Effect) : SessFrame A st (st.emitAwaited x).1 :=
  SessFrame.of_sessions rfl

theorem SessFrame.onSession (A : List String) (st : St) (a : String) (f : Session → Session)
    (ha : ∀ x, (f x).agent = x.agent) (hf : a ∈ A ∨ ∀ x, openedBy (f x) = openedBy x) :
    SessFrame A st (st.onSession a f) := by
  intro b hb
  rcases hf with hm | hk
  · have hab : a ≠ b := fun h => hb (by rw [← h]; exact hm)
    rw [sess_onSession_other st a b f ha hab]
  · exact sess_onSession_key st a b f ha openedBy hk

theorem SessFrame.ensureSession (A : List String) (st : St) (a : String) : SessFrame A st (st.ensureSession a) :=
  fun b _ => openedBy_of_key (ensureSession_key st a b)

theorem SessFrame.openDeliver (A : List String) (st : St) (a t : String) : SessFrame A st (st.openDeliver a t) := by
  rcases openDeliver_cases st a t with he | ⟨-, -, hs, -⟩
  · rw [he]; exact SessFrame.refl A st
  · exact SessFrame.of_sessions hs

theorem SessFrame.restart (A : List String) (st : St) : SessFrame A st st.restart := by
  have h : st.restart.s.sessions = st.s.sessions.map fun x =>
      { x with activity := ActivityUnknown, turnBy := "", seen := default } := rfl
  intro a _
  unfold St.sess St.session
  rw [h]
  exact getD_key _ (find?_map_key (·.agent == a)
    (fun x : Session => { x with activity := ActivityUnknown, turnBy := "", seen := default }) openedBy
    (fun _ => rfl) (fun _ => rfl) _)

theorem SessFrame.takePending (A : List String) (st : St) (id : Core.EffectID) :
    SessFrame A st (st.takePending id).1 := by unfold St.takePending; ob_body
theorem SessFrame.cancel (A : List String) (st : St) (id : Core.EffectID) : SessFrame A st (st.cancel id).1 := by
  unfold St.cancel; ob_body
theorem SessFrame.observe (A : List String) (st : St) (a : String) (obs : Obs) :
    SessFrame A st (st.observe a obs).1 := by unfold St.observe; ob_body
theorem SessFrame.entry (A : List String) (st : St) (a role : String) (f : RoleEntry → RoleEntry) :
    SessFrame A st (st.entry a role f) := by unfold St.entry; ob_body
theorem SessFrame.busy (A : List String) (st : St) (a task : String) (newer : Bool) :
    SessFrame A st (st.busy a task newer) := by unfold St.busy; ob_body
theorem SessFrame.dropWithdrawn (A : List String) (st : St) (seq : Int64) :
    SessFrame A st (st.dropWithdrawn seq).1 := by unfold St.dropWithdrawn; ob_body
theorem SessFrame.unneed (A : List String) (st : St) (n : Notice) : SessFrame A st (st.unneed n) := by
  unfold St.unneed; ob_body
theorem SessFrame.chargePrompt (A : List String) (st : St) (a : String) : SessFrame A st (st.chargePrompt a) := by
  unfold St.chargePrompt; ob_body
theorem SessFrame.endOwed (A : List String) (st : St) (p : Owed → Bool) (mk : Owed → Effect) :
    SessFrame A st (st.endOwed p mk) := by unfold St.endOwed; ob_auto
theorem SessFrame.closeCarried (A : List String) (st : St) (u : Task) (outcome : String) :
    SessFrame A st (st.closeCarried u outcome) := by unfold St.closeCarried; ob_body
theorem SessFrame.mootCarried (A : List String) (st : St) (u : Task) (by_ : String) :
    SessFrame A st (st.mootCarried u by_) := by unfold St.mootCarried; ob_body
theorem SessFrame.mootAgent (A : List String) (st : St) (a by_ : String) :
    SessFrame A st (st.mootAgent a by_) := by unfold St.mootAgent; ob_body
theorem SessFrame.addNotice (A : List String) (st : St) (id to issue cause : String) (telling : Bool) :
    SessFrame A st (st.addNotice id to issue cause telling) := by unfold St.addNotice; ob_body
theorem SessFrame.confirm (A : List String) (st : St) (seq : Int64) : SessFrame A st (st.confirm seq) := by
  unfold St.confirm; ob_body
theorem SessFrame.answerRejected (A : List String) (st : St) (u : Task) (ev : PromptAnswer) (newer : Bool) :
    SessFrame A st (st.answerRejected u ev newer).1 := by unfold St.answerRejected; ob_body
theorem SessFrame.answerOutcome (A : List String) (st : St) (u : Task) (ev : PromptAnswer) (newer : Bool) :
    SessFrame A st (st.answerOutcome u ev newer) := by unfold St.answerOutcome; ob_body
theorem SessFrame.replayedStart (A : List String) (st : St) (ev : Turn) : SessFrame A st (st.replayedStart ev) := by
  unfold St.replayedStart; ob_body
theorem SessFrame.requeued (A : List String) (st : St) (seq : Int64) : SessFrame A st (st.requeued seq) := by
  unfold St.requeued; ob_body
theorem SessFrame.requeueOrDrop (A : List String) (st : St) (seq : Int64) :
    SessFrame A st (st.requeueOrDrop seq) := by unfold St.requeueOrDrop; ob_body
theorem SessFrame.resultError (A : List String) (st : St) (u : Task) (ev : PromptResult) (cls : ResultClass)
    (now : Core.Time) : SessFrame A st (st.resultError u ev cls now) := by unfold St.resultError; ob_body
theorem SessFrame.resultOutcome (A : List String) (st : St) (u : Task) (ev : PromptResult) (newer : Bool) :
    SessFrame A st (st.resultOutcome u ev newer) := by unfold St.resultOutcome; ob_body
theorem SessFrame.downNotices (A : List String) (st : St) (agent : String) (launch : Int64) :
    SessFrame A st (st.downNotices agent launch) := by unfold St.downNotices; ob_auto

theorem SessFrame.taskReady (A : List String) (st : St) (ev : TaskReady) : SessFrame A st (st.taskReady ev) := by
  unfold St.taskReady; ob_auto
theorem SessFrame.taskWithdrawn (A : List String) (st : St) (w : Withdrawn) :
    SessFrame A st (st.taskWithdrawn w) := by unfold St.taskWithdrawn; ob_body
theorem SessFrame.noticeWithdrawn (A : List String) (st : St) (w : Withdrawn) :
    SessFrame A st (st.noticeWithdrawn w) := by unfold St.noticeWithdrawn; ob_body
theorem SessFrame.compactAsked (A : List String) (st : St) (ev : CompactAsked) :
    SessFrame A st (st.compactAsked ev) := by unfold St.compactAsked; ob_body
theorem SessFrame.workPoint (A : List String) (st : St) (ev : WorkPoint) : SessFrame A st (st.workPoint ev) := by
  unfold St.workPoint; ob_body
theorem SessFrame.connected (A : List String) (st : St) (ev : Connected) : SessFrame A st (st.connected ev) := by
  unfold St.connected; ob_body
theorem SessFrame.turnStarted (A : List String) (st : St) (ev : Turn) : SessFrame A st (st.turnStarted ev) := by
  unfold St.turnStarted; ob_body
theorem SessFrame.turnEnded (A : List String) (st : St) (ev : Turn) : SessFrame A st (st.turnEnded ev) := by
  unfold St.turnEnded; ob_body
theorem SessFrame.stepSeen (A : List String) (st : St) (ev : Turn) : SessFrame A st (st.stepSeen ev) := by
  unfold St.stepSeen; ob_body
theorem SessFrame.activityReported (A : List String) (st : St) (ev : Background) :
    SessFrame A st (st.activityReported ev) := by unfold St.activityReported; ob_body
theorem SessFrame.promptResult (A : List String) (st : St) (ev : PromptResult) :
    SessFrame A st (st.promptResult ev) := by unfold St.promptResult; ob_body
theorem SessFrame.lateRefusal (A : List String) (st : St) (ev : LateRefusal) :
    SessFrame A st (st.lateRefusal ev) := by unfold St.lateRefusal; ob_body
theorem SessFrame.turnOutcome (A : List String) (st : St) (ev : TurnOutcome) :
    SessFrame A st (st.turnOutcome ev) := by unfold St.turnOutcome; ob_body
theorem SessFrame.noticeShown (A : List String) (st : St) (ev : NoticeShown) :
    SessFrame A st (st.noticeShown ev) := by unfold St.noticeShown; ob_body
theorem SessFrame.rendered (A : List String) (st : St) (ev : Rendered) : SessFrame A st (st.rendered ev) := by
  unfold St.rendered; ob_body
theorem SessFrame.prepared (A : List String) (st : St) (ev : Prepared) : SessFrame A st (st.prepared ev) := by
  unfold St.prepared; ob_body
theorem SessFrame.promptAnswer (A : List String) (st : St) (ev : PromptAnswer) :
    SessFrame A st (st.promptAnswer ev) := by unfold St.promptAnswer; ob_body
theorem SessFrame.agentState (A : List String) (st : St) (ev : AgentState) :
    SessFrame A st (st.agentState ev) := by unfold St.agentState; ob_body
theorem SessFrame.published (A : List String) (st : St) (ev : Published) : SessFrame A st (st.published ev) := by
  unfold St.published; ob_body
theorem SessFrame.compactEnded (A : List String) (st : St) (id : Core.EffectID) (ok : Bool) :
    SessFrame A st (st.compactEnded id ok) := by unfold St.compactEnded; ob_body
theorem SessFrame.up (st : St) (ev : Up) : SessFrame [ev.agent] st (st.up ev) := by
  unfold St.up; ob_body
theorem SessFrame.down (st : St) (ev : Down) : SessFrame [ev.agent] st (st.down ev) := by
  unfold St.down; ob_auto
theorem SessFrame.facts (st : St) (ev : AgentFacts) : SessFrame [ev.agent] st (st.facts ev) := by
  unfold St.facts; ob_auto

theorem SessFrame.ask (A : List String) (st : St) (b : String) : SessFrame A st (st.ask b).1 := by
  unfold St.ask; ob_body
theorem SessFrame.relaunchRecord (A : List String) (st : St) (b : String) :
    SessFrame A st (st.relaunchRecord b).1 := by unfold St.relaunchRecord; ob_body
theorem SessFrame.send (A : List String) (st : St) (b : String) : SessFrame A st (st.send b).1 := by
  unfold St.send; ob_body
theorem SessFrame.voidPublishing (A : List String) (st : St) (i : Nat) (n : Notice) :
    SessFrame A st (st.voidPublishing i n).1 := by unfold St.voidPublishing; ob_body
theorem SessFrame.noticeRoute (A : List String) (st : St) (i : Nat) (n : Notice) :
    SessFrame A st (st.noticeRoute i n).1 := by unfold St.noticeRoute; ob_body
theorem SessFrame.noticeVoid (A : List String) (st : St) (i : Nat) : SessFrame A st (st.noticeVoid i).1 := by
  unfold St.noticeVoid; ob_body
theorem SessFrame.noticeSend (A : List String) (st : St) (i : Nat) : SessFrame A st (st.noticeSend i).1 := by
  unfold St.noticeSend; ob_body
theorem SessFrame.dispatchNotice (A : List String) (st : St) (i : Nat) :
    SessFrame A st (st.dispatchNotice i).1 := by unfold St.dispatchNotice; ob_body
theorem SessFrame.roundSessions (A : List String) (st : St) (ch : Bool) :
    SessFrame A st (st.roundSessions ch).1 := by unfold St.roundSessions; ob_auto
theorem SessFrame.roundNotices (A : List String) (st : St) (ch : Bool) :
    SessFrame A st (st.roundNotices ch).1 := by unfold St.roundNotices; ob_auto
theorem SessFrame.round (A : List String) (st : St) : SessFrame A st st.round.1 := by
  unfold St.round; ob_body

theorem SessFrame.dispatchN (A : List String) : ∀ (n : Nat) (st : St), SessFrame A st (dispatchN n st)
  | 0, _ => SessFrame.refl _ _
  | n + 1, st => by
    unfold Delivery.dispatchN; dsimp only; split
    · exact (SessFrame.round A st).trans (SessFrame.dispatchN A n _)
    · exact SessFrame.round A st

theorem SessFrame.dispatch (A : List String) (st : St) : SessFrame A st st.dispatch := SessFrame.dispatchN A _ _
theorem SessFrame.tellWork (A : List String) (st : St) : SessFrame A st st.tellWork := by
  unfold St.tellWork; ob_auto
theorem SessFrame.updateAlarm (A : List String) (st : St) : SessFrame A st st.updateAlarm := by
  unfold St.updateAlarm; ob_body

theorem not_changes {e : Event} {a : String} (h : ¬ ChangesSession e a) :
    (e.kind = EventUp → a ∉ [e.up.agent]) ∧ (e.kind = EventDown → a ∉ [e.down.agent]) ∧
      (e.kind = EventFacts → a ∉ [e.facts.agent]) :=
  ⟨fun hk hm => h (Or.inl ⟨hk, (List.mem_singleton.1 hm).symm⟩),
    fun hk hm => h (Or.inr (Or.inl ⟨hk, (List.mem_singleton.1 hm).symm⟩)),
    fun hk hm => h (Or.inr (Or.inr ⟨hk, (List.mem_singleton.1 hm).symm⟩))⟩

theorem sess_ite {st x y : St} {a : String} {c : Prop} [Decidable c]
    (hx : c → openedBy (x.sess a) = openedBy (st.sess a)) (hy : ¬ c → openedBy (y.sess a) = openedBy (st.sess a)) :
    openedBy ((if c then x else y).sess a) = openedBy (st.sess a) := by
  split
  · exact hx ‹_›
  · exact hy ‹_›

theorem apply_sess (st : St) (e : Event) (a : String) (h : ¬ ChangesSession e a) :
    openedBy ((st.apply e).sess a) = openedBy (st.sess a) := by
  have hn := not_changes h
  unfold St.apply
  repeat' with_reducible refine sess_ite (fun _ => ?_) (fun _ => ?_)
  all_goals first
    | (refine (show SessFrame [] _ _ from ?_) a List.not_mem_nil; ob_auto; done)
    | exact SessFrame.up _ _ a (hn.1 (beq_iff_eq.1 ‹_›))
    | exact SessFrame.down _ _ a (hn.2.1 (beq_iff_eq.1 ‹_›))
    | exact SessFrame.facts _ _ a (hn.2.2 (beq_iff_eq.1 ‹_›))

/-! ## `Grows` and `Holds` -/

theorem Grows.refl (st : St) : Grows st st := fun _ hx => hx

theorem Grows.trans {a b c : St} (h1 : Grows a b) (h2 : Grows b c) : Grows a c := fun x hx => h2 x (h1 x hx)

theorem Holds.refl (K : List Int64) (st : St) : Holds K st st :=
  ⟨Quiet.refl st, fun v hv _ => ⟨v, hv, rfl, rfl, rfl⟩, SessFrame.refl _ _, Grows.refl _⟩

theorem Holds.trans {K : List Int64} {a b c : St} (h1 : Holds K a b) (h2 : Holds K b c) : Holds K a c := by
  obtain ⟨n1, t1, s1, g1⟩ := h1
  obtain ⟨n2, t2, s2, g2⟩ := h2
  refine ⟨n1.trans n2, fun v hv hK => ?_, s1.trans s2, g1.trans g2⟩
  obtain ⟨w, hw, hs, ha, hi⟩ := t1 v hv hK
  obtain ⟨w', hw', hs', ha', hi'⟩ := t2 w hw (by rw [hs]; exact hK)
  exact ⟨w', hw', hs'.trans hs, ha'.trans ha, hi'.trans hi⟩

theorem Holds.of_same {K : List Int64} {st st' : St} (he : st'.effects = st.effects)
    (ht : st'.s.tasks = st.s.tasks) (hs : st'.s.sessions = st.s.sessions) : Holds K st st' :=
  ⟨Quiet.of_eff he, fun v hv _ => ⟨v, by rw [ht]; exact hv, rfl, rfl, rfl⟩, SessFrame.of_sessions hs,
    fun x hx => by rw [he]; exact hx⟩

theorem Holds.foldl_st {K : List Int64} {α : Type} (g : St → α → St) (hg : ∀ st a, Holds K st (g st a)) :
    ∀ (L : List α) (st : St), Holds K st (L.foldl g st)
  | [], _ => Holds.refl _ _
  | a :: as, st => (hg st a).trans (Holds.foldl_st g hg as _)

theorem Holds.foldl_pair {K : List Int64} {α : Type} (g : St × Bool → α → St × Bool)
    (hg : ∀ acc a, Holds K acc.1 (g acc a).1) : ∀ (L : List α) (acc : St × Bool), Holds K acc.1 (L.foldl g acc).1
  | [], _ => Holds.refl _ _
  | a :: as, acc => (hg acc a).trans (Holds.foldl_pair g hg as _)

theorem Holds.setState (K : List Int64) (st : St) (s : State) (ht : s.tasks = st.s.tasks)
    (hs : s.sessions = st.s.sessions) : Holds K st (st.setState s) := Holds.of_same rfl ht hs
theorem Holds.setPending (K : List Int64) (st : St) (ps : List Pending) : Holds K st (st.setPending ps) :=
  Holds.of_same rfl rfl rfl
theorem Holds.onNotice (K : List Int64) (st : St) (id : String) (f : Notice → Notice) :
    Holds K st (st.onNotice id f) := Holds.of_same rfl rfl rfl
theorem Holds.onNoticeIdx (K : List Int64) (st : St) (i : Nat) (f : Notice → Notice) :
    Holds K st (st.onNoticeIdx i f) := Holds.of_same rfl rfl rfl

theorem Holds.emit (K : List Int64) (st : St) (x : Effect) (hk : x.kind ≠ EffectOpen) : Holds K st (st.emit x) :=
  ⟨Quiet.emit st x hk, fun v hv _ => ⟨v, hv, rfl, rfl, rfl⟩, SessFrame.of_sessions rfl,
    fun _ hx => List.mem_append_left _ hx⟩

theorem Holds.emitAwaited (K : List Int64) (st : St) (x : Effect) (hk : x.kind ≠ EffectOpen) :
    Holds K st (st.emitAwaited x).1 :=
  ⟨Quiet.emitAwaited st x hk, fun v hv _ => ⟨v, hv, rfl, rfl, rfl⟩, SessFrame.of_sessions rfl,
    fun _ hx => List.mem_append_left _ hx⟩

theorem Holds.onSession (K : List Int64) (st : St) (a : String) (f : Session → Session)
    (ha : ∀ x, (f x).agent = x.agent) (hk : ∀ x, openedBy (f x) = openedBy x) : Holds K st (st.onSession a f) :=
  ⟨Quiet.onSession st a f, fun v hv _ => ⟨v, hv, rfl, rfl, rfl⟩,
    SessFrame.onSession [] st a f ha (Or.inr hk), Grows.refl _⟩

theorem Holds.onTask (K : List Int64) (st : St) (seq : Int64) (f : Task → Task) (hs : ∀ v, (f v).seq = v.seq)
    (ha : ∀ v, (f v).agent = v.agent) (hi : ∀ v, (f v).id = v.id) : Holds K st (st.onTask seq f) := by
  refine ⟨Quiet.onTask st seq f, fun v hv _ => ?_, SessFrame.of_sessions rfl, Grows.refl _⟩
  rcases mem_modifyFirst_of_mem (fun x : Task => x.seq == seq) f st.s.tasks hv with h | h
  · exact ⟨v, h, rfl, rfl, rfl⟩
  · exact ⟨f v, h, hs v, ha v, hi v⟩

theorem Holds.removeTask {K : List Int64} (st : St) (seq : Int64) (hk : seq ∈ K) :
    Holds K st (st.removeTask seq) := by
  refine ⟨Quiet.removeTask st seq, fun v hv hK => ⟨v, ?_, rfl, rfl, rfl⟩, SessFrame.of_sessions rfl,
    Grows.refl _⟩
  rcases mem_removeFirst_or_match (fun x : Task => x.seq == seq) st.s.tasks v hv with h | h
  · exact h
  · simp only [beq_iff_eq] at h
    exact (hK (by rw [h]; exact hk)).elim

theorem Holds.dropWithdrawn {K : List Int64} (st : St) (seq : Int64) (hk : seq ∈ K) :
    Holds K st (st.dropWithdrawn seq).1 := by
  unfold St.dropWithdrawn
  split
  · split
    · exact Holds.removeTask st seq hk
    · exact Holds.refl K st
  · exact Holds.refl K st

theorem Holds.addTask (K : List Int64) (st : St) (u : Task) : Holds K st (st.addTask u) :=
  ⟨Quiet.addTask st u, fun v hv _ => ⟨v, mem_insertBy_of_mem _ _ _ hv, rfl, rfl, rfl⟩, SessFrame.of_sessions rfl,
    Grows.refl _⟩

/-- `send`'s write of the task at its index: the task keeps its number, agent and id. -/
theorem Holds.write (K : List Int64) (st : St) (i : Nat) (v w : Task) (hget : st.s.tasks[i]? = some w)
    (hs : v.seq = w.seq) (ha : v.agent = w.agent) (hi : v.id = w.id) :
    Holds K st (st.setTasks (modifyIdx i (fun _ => v) st.s.tasks)) := by
  refine ⟨Quiet.of_eff rfl, fun z hz _ => ?_, SessFrame.of_sessions rfl, Grows.refl _⟩
  rcases mem_modifyIdx_cases (fun _ => v) i st.s.tasks z hz with h | h
  · exact ⟨z, h, rfl, rfl, rfl⟩
  · have hzw : z = w := Option.some.inj (h.symm.trans hget)
    subst hzw
    exact ⟨v, mem_modifyIdx _ i st.s.tasks z h, hs, ha, hi⟩

theorem Holds.cancel (K : List Int64) (st : St) (id : Core.EffectID) : Holds K st (st.cancel id).1 := by
  unfold St.cancel; ob_body
theorem Holds.unneed (K : List Int64) (st : St) (n : Notice) : Holds K st (st.unneed n) := by
  unfold St.unneed; ob_body
theorem Holds.downNotices (K : List Int64) (st : St) (agent : String) (launch : Int64) :
    Holds K st (st.downNotices agent launch) := by unfold St.downNotices; ob_auto
theorem Holds.ask (K : List Int64) (st : St) (b : String) : Holds K st (st.ask b).1 := by
  unfold St.ask; ob_body

theorem Holds.send (K : List Int64) (st : St) (b : String) : Holds K st (st.send b).1 := by
  unfold St.send
  dsimp only
  repeat' split
  all_goals first
    | exact Holds.refl _ _
    | (obtain ⟨-, hget, -⟩ := firstIdx_some _ _ _ _ _ ‹firstIdx _ _ _ = some _›
       rw [Nat.sub_zero] at hget
       exact (Holds.emitAwaited _ _ _ (by ob_kinds)).trans (Holds.write _ _ _ _ _ hget rfl rfl rfl))

theorem Holds.voidPublishing (K : List Int64) (st : St) (i : Nat) (n : Notice) :
    Holds K st (st.voidPublishing i n).1 := by unfold St.voidPublishing; ob_body
theorem Holds.noticeRoute (K : List Int64) (st : St) (i : Nat) (n : Notice) :
    Holds K st (st.noticeRoute i n).1 := by unfold St.noticeRoute; ob_body
theorem Holds.noticeVoid (K : List Int64) (st : St) (i : Nat) : Holds K st (st.noticeVoid i).1 := by
  unfold St.noticeVoid; ob_body
theorem Holds.noticeSend (K : List Int64) (st : St) (i : Nat) : Holds K st (st.noticeSend i).1 := by
  unfold St.noticeSend; ob_body
theorem Holds.dispatchNotice (K : List Int64) (st : St) (i : Nat) : Holds K st (st.dispatchNotice i).1 := by
  unfold St.dispatchNotice; ob_body
theorem Holds.roundNotices (K : List Int64) (st : St) (ch : Bool) : Holds K st (st.roundNotices ch).1 := by
  unfold St.roundNotices; ob_auto
theorem Holds.tellWork (K : List Int64) (st : St) : Holds K st st.tellWork := by
  unfold St.tellWork; ob_auto
theorem Holds.updateAlarm (K : List Int64) (st : St) : Holds K st st.updateAlarm := by
  unfold St.updateAlarm; ob_body

theorem Grows.foldl_st {α : Type} (g : St → α → St) (hg : ∀ st a, Grows st (g st a)) :
    ∀ (L : List α) (st : St), Grows st (L.foldl g st)
  | [], _ => Grows.refl _
  | a :: as, st => (hg st a).trans (Grows.foldl_st g hg as _)

theorem Grows.foldl_pair {α : Type} (g : St × Bool → α → St × Bool) (hg : ∀ acc a, Grows acc.1 (g acc a).1) :
    ∀ (L : List α) (acc : St × Bool), Grows acc.1 (L.foldl g acc).1
  | [], _ => Grows.refl _
  | a :: as, acc => (hg acc a).trans (Grows.foldl_pair g hg as _)

theorem Grows.setState (st : St) (s : State) : Grows st (st.setState s) := Grows.refl _
theorem Grows.addTask (st : St) (u : Task) : Grows st (st.addTask u) := Grows.refl _

theorem Grows.openDeliver (st : St) (a t : String) : Grows st (st.openDeliver a t) := by
  rcases openDeliver_cases st a t with he | ⟨he, -⟩
  · rw [he]; exact Grows.refl st
  · intro x hx; rw [he]; exact List.mem_append_left _ hx

theorem Grows.ask (st : St) (b : String) : Grows st (st.ask b).1 := (Holds.ask [] st b).2.2.2
theorem Grows.send (st : St) (b : String) : Grows st (st.send b).1 := (Holds.send [] st b).2.2.2
theorem Grows.roundNotices (st : St) (ch : Bool) : Grows st (st.roundNotices ch).1 :=
  (Holds.roundNotices [] st ch).2.2.2
theorem Grows.relaunchRecord (st : St) (b : String) : Grows st (st.relaunchRecord b).1 := by
  unfold St.relaunchRecord; ob_body
theorem Grows.roundSessions (st : St) (ch : Bool) : Grows st (st.roundSessions ch).1 := by
  unfold St.roundSessions; ob_auto
theorem Grows.round (st : St) : Grows st st.round.1 := by
  unfold St.round; ob_body

theorem Grows.dispatchN : ∀ (n : Nat) (st : St), Grows st (dispatchN n st)
  | 0, _ => Grows.refl _
  | n + 1, st => by
    unfold Delivery.dispatchN; dsimp only; split
    · exact (Grows.round st).trans (Grows.dispatchN n _)
    · exact Grows.round st

theorem Grows.dispatch (st : St) : Grows st st.dispatch := Grows.dispatchN _ _

/-! ## Deliver obligations of one subject -/

theorem OpensFor.grows {S : String} {st st' : St} (h : OpensFor S st) (hg : Grows st st') : OpensFor S st' :=
  let ⟨x, hx, hk⟩ := h
  ⟨x, hg x hx, hk⟩

theorem openDeliver_owes {S : String} {st : St} (h : OwesNone S st) (a t : String) :
    OpensFor S (st.openDeliver a t) ∨ OwesNone S (st.openDeliver a t) := by
  rcases openDeliver_cases st a t with he | ⟨he, -, -, ho⟩
  · rw [he]; exact Or.inr h
  · by_cases hS : deliverSubject a t = S
    · left
      unfold OpensFor
      rw [he]
      exact ⟨_, List.mem_append_right _ (List.mem_singleton_self _), rfl, rfl, hS⟩
    · refine Or.inr fun o hoo hk => ?_
      rw [ho] at hoo
      rcases mem_insertBy_cases _ _ _ hoo with rfl | hoo
      · exact ⟨hS, hS⟩
      · exact h o hoo hk

/-! ## `XKeeps`: what the expiry keeps -/

theorem XKeeps.refl (st : St) : XKeeps st st :=
  ⟨List.Sublist.refl _, fun u hu hw hp => ⟨u, hu, rfl, rfl, rfl, hw, hp⟩, fun v hv => ⟨v, hv, rfl, rfl⟩,
    fun _ => rfl, Grows.refl _, fun _ hx _ _ => Or.inl hx, fun _ hS => Or.inr hS⟩

theorem XKeeps.trans {a b c : St} (h1 : XKeeps a b) (h2 : XKeeps b c) : XKeeps a c := by
  obtain ⟨s1, t1, o1, k1, g1, n1, w1⟩ := h1
  obtain ⟨s2, t2, o2, k2, g2, n2, w2⟩ := h2
  refine ⟨s2.trans s1, fun u hu hw hp => ?_, fun v hv => ?_, fun x => (k2 x).trans (k1 x), g1.trans g2,
    fun x hx hk hd => ?_, fun S hS => ?_⟩
  · obtain ⟨w, hw', hs, ha, hi, hww, hwp⟩ := t1 u hu hw hp
    obtain ⟨w', hw'', hs', ha', hi', hww', hwp'⟩ := t2 w hw' hww hwp
    exact ⟨w', hw'', hs'.trans hs, ha'.trans ha, hi'.trans hi, hww', hwp'⟩
  · obtain ⟨w, hw, ha, hi⟩ := o2 v hv
    obtain ⟨w', hw', ha', hi'⟩ := o1 w hw
    exact ⟨w', hw', ha'.trans ha, hi'.trans hi⟩
  · rcases n2 x hx hk hd with hb | ⟨v, hv, -, hs, hp⟩
    · exact n1 x hb hk hd
    · obtain ⟨w, hw, ha, hi⟩ := o1 v hv
      refine Or.inr ⟨w, hw, List.not_mem_nil, by rw [ha, hi]; exact hs, ?_⟩
      rw [ha]; exact hp.trans (openedBy_of_key (k1 v.agent))
  · rcases w1 S hS with h | h
    · exact Or.inl (h.grows g2)
    · exact w2 S h

theorem XKeeps.foldl_st {α : Type} (g : St → α → St) (hg : ∀ st a, XKeeps st (g st a)) :
    ∀ (L : List α) (st : St), XKeeps st (L.foldl g st)
  | [], _ => XKeeps.refl _
  | a :: as, st => (hg st a).trans (XKeeps.foldl_st g hg as _)

theorem XKeeps.onSession (st : St) (a : String) (f : Session → Session) (ha : ∀ x, (f x).agent = x.agent)
    (hk : ∀ x, sessKey (f x) = sessKey x) : XKeeps st (st.onSession a f) :=
  ⟨List.Sublist.refl _, fun u hu hw hp => ⟨u, hu, rfl, rfl, rfl, hw, hp⟩, fun v hv => ⟨v, hv, rfl, rfl⟩,
    fun b => sess_onSession_key st a b f ha sessKey hk, Grows.refl _, fun _ hx _ _ => Or.inl hx,
    fun _ hS => Or.inr hS⟩

theorem XKeeps.emit (st : St) (x : Effect) (hk : x.kind ≠ EffectOpen) : XKeeps st (st.emit x) :=
  ⟨List.Sublist.refl _, fun u hu hw hp => ⟨u, hu, rfl, rfl, rfl, hw, hp⟩, fun v hv => ⟨v, hv, rfl, rfl⟩,
    fun _ => rfl, fun _ hy => List.mem_append_left _ hy, fun y hy hyk hd => Or.inl (Quiet.emit st x hk y hy hyk hd),
    fun _ hS => Or.inr hS⟩

theorem XKeeps.onTask (st : St) (seq : Int64) (f : Task → Task) (hs : ∀ v, (f v).seq = v.seq)
    (ha : ∀ v, (f v).agent = v.agent) (hi : ∀ v, (f v).id = v.id) (hw : ∀ v, (f v).withdrawn = v.withdrawn)
    (hp : ∀ v, (f v).phase = v.phase ∨ (f v).phase = TaskQueued) : XKeeps st (st.onTask seq f) := by
  refine ⟨sublist_of_eq (map_modifyFirst _ f (·.seq) hs _), fun u hu hwd hph => ?_, fun v hv => ?_, fun _ => rfl,
    Grows.refl _, fun x hx _ _ => Or.inl hx, fun _ hS => Or.inr hS⟩
  · rcases mem_modifyFirst_of_mem (fun x : Task => x.seq == seq) f st.s.tasks hu with h | h
    · exact ⟨u, h, rfl, rfl, rfl, hwd, hph⟩
    · refine ⟨f u, h, hs u, ha u, hi u, (hw u).trans hwd, ?_⟩
      rcases hp u with h' | h'
      · rw [h']; exact hph
      · rw [h']; decide
  · rcases mem_modifyFirst_src (fun x : Task => x.seq == seq) f st.s.tasks hv with h | ⟨y, hy, rfl⟩
    · exact ⟨v, h, rfl, rfl⟩
    · exact ⟨y, hy, (ha y).symm, (hi y).symm⟩

theorem XKeeps.dropWithdrawn (st : St) (seq : Int64) : XKeeps st (st.dropWithdrawn seq).1 := by
  unfold St.dropWithdrawn
  split
  · rename_i u hu
    split
    · rename_i hc
      refine ⟨(removeFirst_sublist _ _).map _, fun v hv hw hp => ⟨v, ?_, rfl, rfl, rfl, hw, hp⟩,
        fun v hv => ⟨v, mem_removeFirst_subset _ _ _ hv, rfl, rfl⟩, fun _ => rfl, Grows.refl _,
        fun x hx _ _ => Or.inl hx, fun _ hS => Or.inr hS⟩
      rcases mem_removeFirst_or_find (fun x : Task => x.seq == seq) st.s.tasks v hv with h | h
      · exact h
      · have : u = v := Option.some.inj (hu.symm.trans h)
        subst this
        simp [hw] at hc
    · exact XKeeps.refl st
  · exact XKeeps.refl st

theorem XKeeps.openDeliver_of {st : St} {a t : String} (hw : ∃ v ∈ st.s.tasks, v.agent = a ∧ v.id = t) :
    XKeeps st (st.openDeliver a t) := by
  rcases openDeliver_cases st a t with he | ⟨he, ht, hs, -⟩
  · rw [he]; exact XKeeps.refl st
  · obtain ⟨v, hv, rfl, rfl⟩ := hw
    refine ⟨sublist_of_eq (by rw [ht]), fun u hu hwd hph => ⟨u, by rw [ht]; exact hu, rfl, rfl, rfl, hwd, hph⟩,
      fun w hw => ⟨w, by rw [← ht]; exact hw, rfl, rfl⟩, fun b => by rw [sess_of_sessions hs],
      fun x hx => by rw [he]; exact List.mem_append_left _ hx, fun x hx _ _ => ?_,
      fun S hS => openDeliver_owes hS _ _⟩
    rw [he] at hx
    rcases List.mem_append.1 hx with hx | hx
    · exact Or.inl hx
    · rw [List.mem_singleton] at hx
      subst hx
      exact Or.inr ⟨v, hv, List.not_mem_nil, rfl, rfl⟩

theorem XKeeps.requeued (st : St) (seq : Int64) : XKeeps st (st.requeued seq) := by
  unfold St.requeued
  split
  · exact XKeeps.refl st
  · rename_i u hu
    split
    · exact XKeeps.refl st
    · exact XKeeps.openDeliver_of ⟨u, List.mem_of_find?_eq_some hu, rfl, rfl⟩

theorem XKeeps.requeueOrDrop (st : St) (seq : Int64) : XKeeps st (st.requeueOrDrop seq) := by
  unfold St.requeueOrDrop; ob_body
theorem XKeeps.chargePrompt (st : St) (a : String) : XKeeps st (st.chargePrompt a) := by
  unfold St.chargePrompt; ob_body
theorem XKeeps.expireOne (st : St) (d : Due) : XKeeps st (st.expireOne d) := by
  unfold St.expireOne; ob_body
theorem XKeeps.expire (st : St) : XKeeps st st.expire := by
  unfold St.expire; ob_auto

/-! ## `Named`: the Opens of the row and of the dispatch -/

theorem Named.of_silent {B : List Effect} {K : List Int64} {st : St} (h : Silent B st) : Named B K st :=
  fun x hx hk hd => Or.inl (h x hx hk hd)

theorem Silent.of_quiet {B : List Effect} {st st' : St} (h : Silent B st) (hq : Quiet st st') : Silent B st' :=
  fun x hx hk hd => h x (hq x hx hk hd) hk hd

theorem Named.keeps {B : List Effect} {K : List Int64} {st st' : St} (h : Named B K st) (hf : Holds K st st') :
    Named B K st' := by
  intro x hx hk hd
  rcases h x (hf.1 x hx hk hd) hk hd with hB | ⟨v, hv, hK, hs, hp⟩
  · exact Or.inl hB
  · obtain ⟨w, hw, hws, hwa, hwi⟩ := hf.2.1 v hv hK
    refine Or.inr ⟨w, hw, by rw [hws]; exact hK, by rw [hwa, hwi]; exact hs, ?_⟩
    rw [hwa]; exact hp.trans (hf.2.2.1 v.agent List.not_mem_nil).symm

theorem Named.mono {B : List Effect} {k : Int64} {K : List Int64} {st : St} (h : Named B (k :: K) st) :
    Named B K st := by
  intro x hx hk hd
  rcases h x hx hk hd with hB | ⟨v, hv, hK, rest⟩
  · exact Or.inl hB
  · exact Or.inr ⟨v, hv, fun hm => hK (List.mem_cons_of_mem _ hm), rest⟩

theorem Named.openDeliver {B : List Effect} {K : List Int64} {st : St} {a t : String} (h : Named B K st)
    (hw : ∃ v ∈ st.s.tasks, v.seq ∉ K ∧ v.agent = a ∧ v.id = t) : Named B K (st.openDeliver a t) := by
  rcases openDeliver_cases st a t with he | ⟨he, ht, hs, -⟩
  · rw [he]; exact h
  · obtain ⟨v, hv, hK, rfl, rfl⟩ := hw
    have hsess := sess_of_sessions hs
    intro x hx hk hd
    rw [he] at hx
    rcases List.mem_append.1 hx with hx | hx
    · rcases h x hx hk hd with hB | ⟨w, hw, hK', hsub, hp⟩
      · exact Or.inl hB
      · exact Or.inr ⟨w, by rw [ht]; exact hw, hK', hsub, hp.trans (congrArg openedBy (hsess w.agent)).symm⟩
    · rw [List.mem_singleton] at hx
      subst hx
      exact Or.inr ⟨v, by rw [ht]; exact hv, hK, rfl, (congrArg openedBy (hsess v.agent)).symm⟩

theorem Named.foldl {B : List Effect} {K : List Int64} {α : Type} (g : St → α → St)
    (hg : ∀ st a, Named B K st → Named B K (g st a)) :
    ∀ (L : List α) (st : St), Named B K st → Named B K (L.foldl g st)
  | [], _, h => h
  | a :: as, st, h => Named.foldl g hg as _ (hg st a h)

theorem Named.foldl_pair {B : List Effect} {K : List Int64} {α : Type} (g : St × Bool → α → St × Bool)
    (hg : ∀ acc a, Named B K acc.1 → Named B K (g acc a).1) :
    ∀ (L : List α) (acc : St × Bool), Named B K acc.1 → Named B K (L.foldl g acc).1
  | [], _, h => h
  | a :: as, acc, h => Named.foldl_pair g hg as _ (hg acc a h)

/-- A fold that may take away, at each number, only that number's task: an Open made before keeps
its task while the numbers to come are distinct and not its own. -/
theorem Named.fold_avoid {B : List Effect} (g : St → Int64 → St)
    (hg : ∀ (st : St) (k : Int64) (K : List Int64), k ∉ K → Named B (k :: K) st → Named B K (g st k)) :
    ∀ (L : List Int64) (st : St), L.Nodup → Named B L st → Named B [] (L.foldl g st)
  | [], _, _, h => h
  | k :: K, st, hN, h => by
    rw [List.nodup_cons] at hN
    exact Named.fold_avoid g hg K _ hN.2 (hg st k K hN.1 h)

theorem Named.requeued {B : List Effect} {k : Int64} {K : List Int64} {st : St} (h : Named B (k :: K) st)
    (hk : k ∉ K) : Named B K (st.requeued k) := by
  unfold St.requeued
  split
  · exact h.mono
  · rename_i u hu
    split
    · exact h.mono
    · refine Named.openDeliver h.mono ⟨u, List.mem_of_find?_eq_some hu, ?_, rfl, rfl⟩
      have := List.find?_some hu
      simp only [beq_iff_eq] at this
      rw [this]; exact hk

theorem Named.requeueOrDrop {B : List Effect} {k : Int64} {K : List Int64} {st : St} (h : Named B (k :: K) st)
    (hk : k ∉ K) : Named B K (st.requeueOrDrop k) := by
  unfold St.requeueOrDrop
  dsimp only
  have hd := h.keeps (Holds.dropWithdrawn st k List.mem_cons_self)
  split
  · exact hd.mono
  · exact Named.requeued hd hk

theorem witness_addTask (st : St) (u : Task) :
    ∃ v ∈ (st.addTask u).s.tasks, v.seq ∉ ([] : List Int64) ∧ v.agent = u.agent ∧ v.id = u.id :=
  ⟨u, mem_insertBy _ _ _, List.not_mem_nil, rfl, rfl⟩

theorem witness_entry {st : St} {a t : String}
    (h : ∃ v ∈ st.s.tasks, v.seq ∉ ([] : List Int64) ∧ v.agent = a ∧ v.id = t) (b role : String)
    (f : RoleEntry → RoleEntry) :
    ∃ v ∈ (st.entry b role f).s.tasks, v.seq ∉ ([] : List Int64) ∧ v.agent = a ∧ v.id = t := by
  rw [entry_tasks]; exact h

theorem Named.relaunchRecord {B : List Effect} {st : St} (h : Named B [] st) (b : String) :
    Named B [] (st.relaunchRecord b).1 := by
  unfold St.relaunchRecord
  dsimp only
  split
  · exact h
  · split
    · exact h
    · exact Named.openDeliver (h.keeps (by ob_body)) (witness_addTask _ _)

theorem Named.roundSessions {B : List Effect} {st : St} (h : Named B [] st) (ch : Bool) :
    Named B [] (st.roundSessions ch).1 := by
  unfold St.roundSessions
  dsimp only
  refine Named.foldl_pair _ (fun acc b hacc => ?_) _ _ h
  rcases acc with ⟨st1, c1⟩
  dsimp only
  exact (Named.relaunchRecord (Named.keeps hacc (Holds.ask [] st1 b)) b).keeps (Holds.send [] _ b)

theorem Named.round {B : List Effect} {st : St} (h : Named B [] st) : Named B [] st.round.1 := by
  unfold St.round
  dsimp only
  exact (Named.roundSessions h false).keeps (Holds.roundNotices _ _ _)

theorem Named.dispatchN {B : List Effect} : ∀ (n : Nat) {st : St}, Named B [] st → Named B [] (dispatchN n st)
  | 0, _, h => h
  | n + 1, st, h => by
    unfold Delivery.dispatchN; dsimp only; split
    · exact Named.dispatchN n (Named.round h)
    · exact Named.round h

theorem Named.dispatch {B : List Effect} {st : St} (h : Named B [] st) : Named B [] st.dispatch :=
  Named.dispatchN _ h

/-- One leaf of a row: silent, or opening by `requeueOrDrop` or for a task the row just added. The
unifications run at reducible transparency, so a leaf that does not match fails without unfolding
the copy. -/
macro "named_leaf " h:ident : tactic => `(tactic| first
  | with_reducible exact Named.of_silent $h
  | ((with_reducible refine Named.of_silent (Silent.of_quiet $h ?_)); ob_auto; done)
  | ((with_reducible refine Named.requeueOrDrop (Named.of_silent (Silent.of_quiet $h ?_)) List.not_mem_nil);
      ob_auto; done)
  | ((with_reducible refine Named.openDeliver (Named.of_silent (Silent.of_quiet $h ?_)) (witness_addTask _ _));
      ob_auto; done)
  | ((with_reducible refine (Named.openDeliver (Named.of_silent (Silent.of_quiet $h ?_))
      (witness_entry (witness_addTask _ _) _ _ _))); ob_auto; done))

macro "named_body " h:ident : tactic => `(tactic| repeat' (first | named_leaf $h | dsimp only | split))

theorem Named.resultError {B : List Effect} {st : St} (h0 : Silent B st) (u : Task) (ev : PromptResult)
    (cls : ResultClass) (now : Core.Time) : Named B [] (st.resultError u ev cls now) := by
  unfold St.resultError; named_body h0

theorem Named.resultOutcome {B : List Effect} {st : St} (h0 : Silent B st) (u : Task) (ev : PromptResult)
    (newer : Bool) : Named B [] (st.resultOutcome u ev newer) := by
  unfold St.resultOutcome
  named_body h0
  all_goals ((with_reducible refine Named.resultError (Silent.of_quiet h0 ?_) _ _ _ _); ob_auto)

theorem Named.promptResult {B : List Effect} {st : St} (h0 : Silent B st) (ev : PromptResult) :
    Named B [] (st.promptResult ev) := by
  unfold St.promptResult
  named_body h0
  all_goals ((with_reducible refine Named.resultOutcome (Silent.of_quiet h0 ?_) _ _ _); ob_auto)

theorem Named.lateRefusal {B : List Effect} {st : St} (h0 : Silent B st) (ev : LateRefusal) :
    Named B [] (st.lateRefusal ev) := by
  unfold St.lateRefusal; named_body h0

theorem Named.taskReady {B : List Effect} {st : St} (h0 : Silent B st) (ev : TaskReady) :
    Named B [] (st.taskReady ev) := by
  unfold St.taskReady; named_body h0

theorem Named.ite {B : List Effect} {K : List Int64} {a b : St} {c : Prop} [Decidable c]
    (ha : c → Named B K a) (hb : ¬ c → Named B K b) : Named B K (if c then a else b) := by
  split
  · exact ha ‹_›
  · exact hb ‹_›

/-- `down`'s loop over the numbers of the tasks the row started with. -/
theorem Named.down_loop {B : List Effect} {st0 st1 : St} (h0 : Silent B st0)
    (hN : (st0.s.tasks.map (·.seq)).Nodup) (ht : st1.s.tasks = st0.s.tasks) (hq : Quiet st0 st1)
    (g : St → Int64 → St)
    (hg : ∀ (st : St) (k : Int64) (K : List Int64), k ∉ K → Named B (k :: K) st → Named B K (g st k)) :
    Named B [] ((st1.s.tasks.map (·.seq)).foldl g st1) :=
  Named.fold_avoid g hg _ st1 (by rw [ht]; exact hN) (Named.of_silent (Silent.of_quiet h0 hq))

/-- The hypotheses of `Named.down_loop` for `down`: the first write keeps the tasks and opens
nothing, and each step writes and may take away only the task of its number. -/
macro "down_cases" : tactic => `(tactic| first
  | (split <;> rfl)
  | (split <;> exact Quiet.of_eff rfl)
  | (intro st' k K hk h
     try dsimp only
     repeat' split
     all_goals first
       | exact h.mono
       | (refine Named.mono (Named.keeps h ?_); ob_body; done)
       | (refine Named.requeueOrDrop (Named.keeps h ?_) hk; ob_body; done)))

theorem Named.down {B : List Effect} {st : St} (h0 : Silent B st) (hN : (st.s.tasks.map (·.seq)).Nodup)
    (ev : Down) : Named B [] (st.down ev) := by
  unfold St.down
  split
  · exact Named.of_silent h0
  · dsimp only
    refine Named.keeps ?_ (Holds.downNotices _ _ _ _)
    split
    · refine Named.keeps (Named.down_loop h0 hN ?_ ?_ _ ?_) (Holds.onSession _ _ _ _ ?_ ?_)
      all_goals first
        | (intro _; rfl)
        | down_cases
    · refine Named.down_loop h0 hN ?_ ?_ _ ?_
      all_goals down_cases

theorem Named.facts {B : List Effect} {st : St} (h0 : Silent B st) (ev : AgentFacts) :
    Named B [] (st.facts ev) := by
  unfold St.facts
  dsimp only
  split
  · exact Named.of_silent (Silent.of_quiet h0 (by ob_auto))
  · split
    · refine Named.foldl _ (fun st' k h => ?_) _ _ (Named.of_silent (Silent.of_quiet h0 (by ob_auto)))
      try dsimp only
      split
      · exact h
      · rename_i v hv
        split
        · exact Named.openDeliver h ⟨v, List.mem_of_find?_eq_some hv, List.not_mem_nil, rfl, rfl⟩
        · exact h
    · exact Named.of_silent (Silent.of_quiet h0 (by ob_auto))

theorem Named.apply {B : List Effect} {st : St} (h0 : Silent B st) (hN : (st.s.tasks.map (·.seq)).Nodup)
    (e : Event) : Named B [] (st.apply e) := by
  unfold St.apply
  repeat' with_reducible refine Named.ite (fun _ => ?_) (fun _ => ?_)
  all_goals first
    | ((with_reducible refine Named.of_silent (Silent.of_quiet h0 ?_)); ob_auto; done)
    | with_reducible exact Named.taskReady h0 _
    | with_reducible exact Named.promptResult h0 _
    | with_reducible exact Named.lateRefusal h0 _
    | with_reducible exact Named.down h0 hN _
    | with_reducible exact Named.facts h0 _

/-! ## The unblock's loop -/

/-- What the unblock's loop keeps: the tasks, the agent's session told and unblocked, and an Open of
`S` or no obligation of `S`. -/
def FactsInv (T : List Task) (a S : String) (st : St) : Prop :=
  st.s.tasks = T ∧ (st.sess a).known = true ∧ (st.sess a).facts.blocked = "" ∧ (OpensFor S st ∨ OwesNone S st)

theorem FactsInv.openDeliver {T : List Task} {a S : String} {st : St} (h : FactsInv T a S st) (b t : String) :
    FactsInv T a S (st.openDeliver b t) := by
  obtain ⟨ht, hk, hbl, hor⟩ := h
  rcases openDeliver_cases st b t with he | ⟨-, ht', hs', -⟩
  · rw [he]; exact ⟨ht, hk, hbl, hor⟩
  · have hsess := sess_of_sessions hs' a
    refine ⟨ht'.trans ht, by rw [hsess]; exact hk, by rw [hsess]; exact hbl, ?_⟩
    rcases hor with h | h
    · exact Or.inl (h.grows (Grows.openDeliver st b t))
    · exact openDeliver_owes h b t

theorem facts_sess (st : St) (a : String) (fs : Facts) :
    (((st.ensureSession a).onSession a fun x => { x with facts := fs, known := true }).sess a).known = true ∧
    (((st.ensureSession a).onSession a fun x => { x with facts := fs, known := true }).sess a).facts = fs := by
  rw [sess_onSession_self (st.ensureSession a) a (fun x => { x with facts := fs, known := true }) (fun _ => rfl)
    (ensureSession_isSome st a)]
  exact ⟨rfl, rfl⟩

theorem facts_opens_row (st : St) (ev : AgentFacts) (hN : (st.s.tasks.map (·.seq)).Nodup)
    (hb : ev.facts.blocked = "")
    (hkb : (st.sess ev.agent).known = false ∨ (st.sess ev.agent).facts.blocked ≠ "")
    (u : Task) (hu : u ∈ st.s.tasks) (ha : u.agent = ev.agent) (hw : u.withdrawn = "")
    (hp : u.phase ≠ TaskRunning)
    (hor : OpensFor (deliverSubject u.agent u.id) st ∨ OwesNone (deliverSubject u.agent u.id) st) :
    OpensFor (deliverSubject u.agent u.id) (st.facts ev) := by
  have hens := ensureSession_key st ev.agent ev.agent
  simp only [sessKey, Prod.mk.injEq] at hens
  have hfs := facts_sess st ev.agent ev.facts
  unfold St.facts
  dsimp only
  split
  · rename_i hc
    simp [hb] at hc
  · split
    · refine foldl_reach _ (FactsInv st.s.tasks ev.agent (deliverSubject u.agent u.id))
        (OpensFor (deliverSubject u.agent u.id)) u.seq ?_ ?_ ?_ _ _ ?_ (Or.inr ?_)
      · intro st' j hinv
        split
        · exact hinv
        · split
          · exact hinv.openDeliver _ _
          · exact hinv
      · intro st' j _ hq
        split
        · exact hq
        · split
          · exact hq.grows (Grows.openDeliver _ _ _)
          · exact hq
      · intro st' hinv
        obtain ⟨ht, hk, hbl, hor'⟩ := hinv
        rcases hor' with hq | hq
        · split
          · exact hq
          · split
            · exact hq.grows (Grows.openDeliver _ _ _)
            · exact hq
        · have hfind : st'.taskBySeq u.seq = some u := by
            unfold St.taskBySeq; rw [ht]; exact find?_seq_of_nodup _ u hN hu
          have hcar : st'.carries u = false := by
            unfold St.carries
            rw [List.any_eq_false]
            intro o hoo hc
            simp only [carriedBy, Bool.and_eq_true, beq_iff_eq] at hc
            exact (hq o hoo hc.1).1 hc.2
          have hown : (st'.owedOf KindDeliver (deliverSubject u.agent u.id)).isSome = false := by
            unfold St.owedOf
            cases h : List.find? (fun o => o.kind == KindDeliver && o.subject == deliverSubject u.agent u.id)
                st'.s.owed with
            | none => rfl
            | some o =>
              have h1 := List.find?_some h
              have h2 := List.mem_of_find?_eq_some h
              simp only [Bool.and_eq_true, beq_iff_eq] at h1
              exact absurd h1.2 (hq o h2 h1.1).2
          have hc : (u.agent == ev.agent && u.withdrawn == "" && u.phase != TaskRunning && !st'.carries u) = true := by
            simp [ha, hw, hp, hcar]
          rw [hfind]
          dsimp only
          simp only [hc, ↓reduceIte]
          unfold OpensFor
          rw [openDeliver_opens st' u.agent u.id (by rw [ha]; exact hk) (by rw [ha]; exact hbl) hown]
          exact ⟨_, List.mem_append_right _ (List.mem_singleton_self _), rfl, rfl, rfl⟩
      · refine ⟨ensureSession_tasks st ev.agent, hfs.1, by rw [hfs.2]; exact hb, ?_⟩
        rcases hor with h | h
        · exact Or.inl (h.grows fun x hx => by
            show x ∈ (st.ensureSession ev.agent).effects
            rw [ensureSession_effects]; exact hx)
        · refine Or.inr fun o hoo => h o ?_
          have hoo' : o ∈ (st.ensureSession ev.agent).s.owed := hoo
          rw [ensureSession_owed] at hoo'
          exact hoo'
      · refine List.mem_map.2 ⟨u, ?_, rfl⟩
        show u ∈ (st.ensureSession ev.agent).s.tasks
        rw [ensureSession_tasks]; exact hu
    · rename_i hc
      exfalso
      rw [hens.1, hens.2.1] at hc
      rcases hkb with h | h <;> simp [h, hb] at hc

theorem apply_facts (st : St) (e : Event) (hk : e.kind = EventFacts) : st.apply e = st.facts e.facts := by
  unfold St.apply; simp +decide [hk]

end OpensBound

open OpensBound

/-! ## The theorems -/

theorem opens_bound_of_nodup (l : Limits) (s : State) (e : Event) (hN : (s.tasks.map (·.seq)).Nodup) :
    ∀ x ∈ (step l s e).2, x.kind = EffectOpen → x.«open».kind = KindDeliver →
      ∃ u ∈ s.tasks ++ (step l s e).1.tasks, x.«open».subject = deliverSubject u.agent u.id ∧
        ((x.«open».owner, x.«open».workLimit) = openedBy ((step l s e).1.sessOf u.agent) ∨
          ChangesSession e u.agent ∧ (x.«open».owner, x.«open».workLimit) = openedBy (s.sessOf u.agent)) := by
  have hX := XKeeps.expire (⟨l, { s with now := max s.now e.at }, []⟩ : St)
  have hN1 := hX.1.nodup hN
  obtain ⟨st5, hst, hD, hS⟩ : ∃ st5 : St, step l s e = (st5.s, st5.effects) ∧
      Named (St.expire (⟨l, { s with now := max s.now e.at }, []⟩ : St)).effects [] st5 ∧
      ∀ a, ¬ ChangesSession e a →
        openedBy (st5.sess a) = openedBy ((St.expire (⟨l, { s with now := max s.now e.at }, []⟩ : St)).sess a) :=
    ⟨_, rfl, ((Named.dispatch (Named.apply (fun _ h _ _ => h) hN1 e)).keeps (Holds.tellWork _ _)).keeps
        (Holds.updateAlarm _ _),
      fun a ha => ((SessFrame.updateAlarm [] _) a List.not_mem_nil).trans
        (((SessFrame.tellWork [] _) a List.not_mem_nil).trans
          (((SessFrame.dispatch [] _) a List.not_mem_nil).trans (apply_sess _ e a ha)))⟩
  rw [hst]
  generalize St.expire (⟨l, { s with now := max s.now e.at }, []⟩ : St) = st1 at hX hD hS
  intro x hx hk hd
  rcases hD x hx hk hd with hB | ⟨v, hv, -, hs, hp⟩
  · rcases hX.2.2.2.2.2.1 x hB hk hd with h0 | ⟨w, hw, -, hs, hp⟩
    · exact absurd h0 List.not_mem_nil
    · refine ⟨w, List.mem_append_left _ hw, hs, ?_⟩
      by_cases hc : ChangesSession e w.agent
      · exact Or.inr ⟨hc, hp⟩
      · exact Or.inl (hp.trans ((hS w.agent hc).trans (openedBy_of_key (hX.2.2.2.1 w.agent))).symm)
  · exact ⟨v, List.mem_append_right _ hv, hs, Or.inl hp⟩

theorem facts_open_of_nodup (l : Limits) (s : State) (e : Event) (hN : (s.tasks.map (·.seq)).Nodup) :
    e.kind = EventFacts → e.facts.facts.blocked = "" →
    ((s.sessOf e.facts.agent).known = false ∨ (s.sessOf e.facts.agent).facts.blocked ≠ "") →
    ∀ u ∈ s.tasks, u.agent = e.facts.agent → u.withdrawn = "" → u.phase ≠ TaskRunning →
      (∀ o ∈ s.owed, o.kind = KindDeliver →
        o.carrier ≠ deliverSubject u.agent u.id ∧ o.subject ≠ deliverSubject u.agent u.id) →
      ∃ x ∈ (step l s e).2, x.kind = EffectOpen ∧ x.«open».kind = KindDeliver ∧
        x.«open».subject = deliverSubject u.agent u.id := by
  intro hk hb hkb u hu ha hw hp ho
  have hX := XKeeps.expire (⟨l, { s with now := max s.now e.at }, []⟩ : St)
  obtain ⟨st5, hst, hG⟩ : ∃ st5 : St, step l s e = (st5.s, st5.effects) ∧
      Grows ((St.expire (⟨l, { s with now := max s.now e.at }, []⟩ : St)).apply e) st5 :=
    ⟨_, rfl, ((Grows.dispatch _).trans (Holds.tellWork [] _).2.2.2).trans (Holds.updateAlarm [] _).2.2.2⟩
  rw [hst]
  generalize St.expire (⟨l, { s with now := max s.now e.at }, []⟩ : St) = st1 at hX hG
  obtain ⟨hsub, htrack, -, hkey, -, -, howe⟩ := hX
  obtain ⟨u1, hu1, -, ha1, hi1, hw1, hp1⟩ := htrack u hu hw hp
  have hk1 := hkey e.facts.agent
  simp only [sessKey, Prod.mk.injEq] at hk1
  have hkb1 : (st1.sess e.facts.agent).known = false ∨ (st1.sess e.facts.agent).facts.blocked ≠ "" := by
    rw [hk1.1, hk1.2.1]; exact hkb
  have hor : OpensFor (deliverSubject u1.agent u1.id) st1 ∨ OwesNone (deliverSubject u1.agent u1.id) st1 := by
    rw [ha1, hi1]; exact howe _ fun o hoo hko => ho o hoo hko
  obtain ⟨x, hx, hxk⟩ := facts_opens_row st1 e.facts (hsub.nodup hN) hb hkb1 u1 hu1 (ha1.trans ha) hw1 hp1 hor
  rw [apply_facts _ _ hk] at hG
  refine ⟨x, hG x hx, ?_⟩
  rw [← ha1, ← hi1]; exact hxk

theorem delivery_opens_bound_of (h : ∀ l s, ReachBelow step l s → SeqsBelow s) : DeliverOpensBound step :=
  fun l s e hr => opens_bound_of_nodup l s e (h l s hr).1

theorem delivery_facts_open_of (h : ∀ l s, ReachBelow step l s → SeqsBelow s) : FactsOpens step :=
  fun l s e hr => facts_open_of_nodup l s e (h l s hr).1

/-- `delivery_opens_bound`, on every state reached under the counter bound. -/
theorem delivery_opens_bound : DeliverOpensBound step :=
  delivery_opens_bound_of fun l s h => seqsBelow_of_reachBelow l s h

/-- `delivery_facts_open`, on every state reached under the counter bound. -/
theorem delivery_facts_open : FactsOpens step :=
  delivery_facts_open_of fun l s h => seqsBelow_of_reachBelow l s h

/-- info: 'Delivery.opens_bound_of_nodup' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms opens_bound_of_nodup
/-- info: 'Delivery.facts_open_of_nodup' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms facts_open_of_nodup
/-- info: 'Delivery.delivery_opens_bound_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms delivery_opens_bound_of
/-- info: 'Delivery.delivery_facts_open_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms delivery_facts_open_of
/-- info: 'Delivery.delivery_opens_bound' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms delivery_opens_bound
/-- info: 'Delivery.delivery_facts_open' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms delivery_facts_open

end Delivery
