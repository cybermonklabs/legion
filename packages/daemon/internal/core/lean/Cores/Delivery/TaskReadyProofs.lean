import Lean
import Cores.Delivery.SendProofs
import Cores.Delivery.Witnesses

/-!
# `Delivery.TaskReadyProofs`: every case of a `task_ready`

The step runs the expiry, the row, the dispatch, the work told and the alarm. The expiry keeps what
the row of a `task_ready` reads: each session's facts and entries, each task's key, and each task
that is not withdrawn, a queued one still queued. It keeps every record, and the only records it adds
are those of started tasks it puts back in the queue (R7), each carried by its own subject and opened
among the expiry's effects. So the row meets at the expired state the case the statement reads at the
step's state. An ignored row leaves the state as it found it, as a `tick`'s does. A taken row's fold
passes each record a superseded task carries, the expiry's included, to the new task, and the row
opens the new task's record only where none passed. The dispatch after it keeps every record and
every effect, and adds only the record of a relaunch task, which goes to an agent that holds no task,
so never to the agent of the new task.

Two facts of every reachable state carry the cases where a record could otherwise meet the wrong
task: each task's agent has a session, so `SubjectOwn` reaches the agent of every task; and no two
tasks share an agent and an id, so the record the expiry opened for a superseded task's subject is
that task's own. No step removes a session, a step adds a task only for an agent with one, and it adds
a task only of an agent and id no task holds.
-/

namespace Delivery

/-! ## Lists -/

theorem map_modifyFirst {α β : Type} (p : α → Bool) (f : α → α) (g : α → β) (hg : ∀ x, g (f x) = g x) :
    ∀ xs : List α, (modifyFirst p f xs).map g = xs.map g
  | [] => rfl
  | y :: ys => by
    unfold modifyFirst
    split
    · simp [hg]
    · simp [map_modifyFirst p f g hg ys]

theorem map_modifyIdx {α β : Type} (f : α → α) (g : α → β) :
    ∀ (i : Nat) (xs : List α), (∀ y, xs[i]? = some y → g (f y) = g y) → (modifyIdx i f xs).map g = xs.map g
  | _, [], _ => by simp [modifyIdx]
  | 0, y :: ys, h => by simp [modifyIdx, h y rfl]
  | n + 1, y :: ys, h => by
    simp only [modifyIdx, List.map_cons]
    rw [map_modifyIdx f g n ys (fun z hz => h z (by simpa using hz))]

theorem mem_modifyFirst_keep {α : Type} (p : α → Bool) (f : α → α) :
    ∀ (xs : List α) (x : α), x ∈ xs → x ∈ modifyFirst p f xs ∨ f x ∈ modifyFirst p f xs
  | [], _, h => by simp at h
  | y :: ys, x, h => by
    unfold modifyFirst
    simp only [List.mem_cons] at h
    split
    · rcases h with rfl | h
      · exact Or.inr (List.mem_cons_self ..)
      · exact Or.inl (List.mem_cons_of_mem _ h)
    · rcases h with rfl | h
      · exact Or.inl (List.mem_cons_self ..)
      · rcases mem_modifyFirst_keep p f ys x h with h | h
        · exact Or.inl (List.mem_cons_of_mem _ h)
        · exact Or.inr (List.mem_cons_of_mem _ h)

theorem modifyFirst_mem_cases {α : Type} (p : α → Bool) (f : α → α) {z : α} :
    ∀ xs : List α, z ∈ modifyFirst p f xs → z ∈ xs ∨ ∃ y ∈ xs, z = f y
  | [], h => by simp [modifyFirst] at h
  | y :: ys, h => by
    unfold modifyFirst at h
    split at h
    · simp only [List.mem_cons] at h
      rcases h with rfl | h
      · exact Or.inr ⟨y, List.mem_cons_self .., rfl⟩
      · exact Or.inl (List.mem_cons_of_mem _ h)
    · simp only [List.mem_cons] at h
      rcases h with rfl | h
      · exact Or.inl (List.mem_cons_self ..)
      · rcases modifyFirst_mem_cases p f ys h with h | ⟨w, hw, rfl⟩
        · exact Or.inl (List.mem_cons_of_mem _ h)
        · exact Or.inr ⟨w, List.mem_cons_of_mem _ hw, rfl⟩

theorem find?_modifyFirst_self {α : Type} (p : α → Bool) (f : α → α) (hp : ∀ x, p (f x) = p x) :
    ∀ xs : List α, (modifyFirst p f xs).find? p = (xs.find? p).map f
  | [] => rfl
  | y :: ys => by
    unfold modifyFirst
    split
    · rename_i h
      simp [hp, h]
    · rename_i h
      simp [h, find?_modifyFirst_self p f hp ys]

theorem find?_insertBy {α : Type} (lt : α → α → Bool) (x : α) (q : α → Bool) (hx : q x = true) :
    ∀ xs : List α, (∀ y ∈ xs, q y = false) → (insertBy lt x xs).find? q = some x
  | [], _ => by simp [insertBy, hx]
  | y :: ys, h => by
    unfold insertBy
    split
    · rw [List.find?_cons, h y (List.mem_cons_self ..)]
      exact find?_insertBy lt x q hx ys (fun z hz => h z (List.mem_cons_of_mem _ hz))
    · simp [hx]

theorem removeFirst_sublist {α : Type} (p : α → Bool) : ∀ xs : List α, (removeFirst p xs).Sublist xs
  | [] => by simp [removeFirst]
  | y :: ys => by
    unfold removeFirst
    split
    · exact List.sublist_cons_self y ys
    · exact (removeFirst_sublist p ys).cons_cons y

theorem insertBy_perm {α : Type} (lt : α → α → Bool) (x : α) : ∀ xs : List α, (insertBy lt x xs).Perm (x :: xs)
  | [] => by simp [insertBy]
  | y :: ys => by
    unfold insertBy
    split
    · exact ((insertBy_perm lt x ys).cons y).trans (List.Perm.swap x y ys)
    · exact List.Perm.refl _

theorem nodup_map_inj {α β : Type} (f : α → β) :
    ∀ {l : List α}, (l.map f).Nodup → ∀ {x y : α}, x ∈ l → y ∈ l → f x = f y → x = y
  | [], _, _, _, hx, _, _ => absurd hx List.not_mem_nil
  | a :: l, h, x, y, hx, hy, hxy => by
    rw [List.map_cons, List.nodup_cons] at h
    simp only [List.mem_cons] at hx hy
    rcases hx with rfl | hx <;> rcases hy with rfl | hy
    · rfl
    · exact absurd (by rw [hxy]; exact List.mem_map.2 ⟨y, hy, rfl⟩) h.1
    · exact absurd (by rw [← hxy]; exact List.mem_map.2 ⟨x, hx, rfl⟩) h.1
    · exact nodup_map_inj f h.2 hx hy hxy

/-! ## Subjects -/

theorem deliverSubject_inj {a i j : String} (h : deliverSubject a i = deliverSubject a j) : i = j := by
  unfold deliverSubject at h
  have h2 := congrArg String.toList h
  simp only [String.toList_append] at h2
  exact String.toList_inj.1 (List.append_cancel_left h2)

/-- Two lists that each start with a part holding no '/', then '/', split there alike. -/
theorem slash_split : ∀ (l1 m1 l2 m2 : List Char), '/' ∉ l1 → '/' ∉ m1 →
    l1 ++ '/' :: l2 = m1 ++ '/' :: m2 → l1 = m1 ∧ l2 = m2
  | [], [], l2, m2, _, _, h => by simp only [List.nil_append, List.cons.injEq] at h; exact ⟨rfl, h.2⟩
  | [], c :: m1, l2, m2, _, hm, h => by
    simp only [List.nil_append, List.cons_append, List.cons.injEq] at h
    exact absurd (by rw [h.1]; exact List.mem_cons_self ..) hm
  | c :: l1, [], l2, m2, hl, _, h => by
    simp only [List.nil_append, List.cons_append, List.cons.injEq] at h
    exact absurd (by rw [← h.1]; exact List.mem_cons_self ..) hl
  | c :: l1, d :: m1, l2, m2, hl, hm, h => by
    simp only [List.cons_append, List.cons.injEq] at h
    obtain ⟨rfl, h⟩ := h
    obtain ⟨h1, h2⟩ := slash_split l1 m1 l2 m2 (fun h' => hl (List.mem_cons_of_mem _ h'))
      (fun h' => hm (List.mem_cons_of_mem _ h')) h
    exact ⟨by rw [h1], h2⟩

/-- `subjectOwn_of_named`: where every agent with a session, and the event's agent, is named
`<issue>/<role>` with no '/' in either part, no other agent's subject is one of the event's agent's,
whatever the task ids: the subject's first two parts are its agent's. -/
theorem subjectOwn_of_named (s : State) (ev : TaskReady) (hs : ∀ x ∈ s.sessions, AgentNamed x.agent)
    (he : AgentNamed ev.agent) : SubjectOwn s ev := by
  intro x hx hne id id' h
  obtain ⟨i, r, hxa, hi, hr⟩ := hs x hx
  obtain ⟨i', r', hea, hi', hr'⟩ := he
  apply hne
  unfold deliverSubject at h
  rw [hxa, hea] at h ⊢
  have h2 := congrArg String.toList h
  have hsl : "/".toList = ['/'] := by decide
  simp only [String.toList_append, hsl, List.append_assoc, List.singleton_append] at h2
  obtain ⟨h3, h4⟩ := slash_split _ _ _ _ hi hi' h2
  obtain ⟨h5, -⟩ := slash_split _ _ _ _ hr hr' h4
  rw [String.toList_inj.1 h3, String.toList_inj.1 h5]

/-! ## Effects -/

theorem opens_app (a b : List Effect) : opens (a ++ b) = opens a ++ opens b := by
  simp [opens, List.filter_append]

theorem opens_snoc_other (xs : List Effect) (x : Effect) (hk : x.kind ≠ EffectOpen) :
    opens (xs ++ [x]) = opens xs := by
  simp [opens, List.filter_append, hk]

theorem opens_snoc_open (xs : List Effect) (x : Effect) (hk : x.kind = EffectOpen) :
    opens (xs ++ [x]) = opens xs ++ [x] := by
  simp [opens, List.filter_append, hk]

theorem opens_single_other (x : Effect) (hk : x.kind ≠ EffectOpen) : opens [x] = [] := by
  simp [opens, hk]

theorem opens_mono {a b : List Effect} (h : ∃ new, b = a ++ new) {y : Effect} (hy : y ∈ opens a) :
    y ∈ opens b := by
  obtain ⟨new, rfl⟩ := h
  rw [opens_app]
  exact List.mem_append_left _ hy

theorem prefix_trans {a b c : List Effect} (h1 : ∃ n, b = a ++ n) (h2 : ∃ n, c = b ++ n) : ∃ n, c = a ++ n := by
  obtain ⟨n1, rfl⟩ := h1
  obtain ⟨n2, rfl⟩ := h2
  exact ⟨n1 ++ n2, List.append_assoc _ _ _⟩

theorem opens_emit (st : St) (x : Effect) (hk : x.kind ≠ EffectOpen) :
    opens (st.emit x).effects = opens st.effects :=
  opens_snoc_other st.effects { x with id := st.s.lastEffect + 1 } hk

theorem opens_emitAwaited (st : St) (x : Effect) (hk : x.kind ≠ EffectOpen) :
    opens (st.emitAwaited x).1.effects = opens st.effects :=
  opens_snoc_other st.effects { x with id := st.s.lastEffect + 1 } hk

/-! ## Peeling a chain for a relation of this file -/

/-- Proves that an effect constructor's kind is not `open`. -/
macro "rel_kind" : tactic => `(tactic| ((simp only [effect, renderEffect, prepareEffect, promptEffect,
  askStateEffect, compactEffect, publishEffect, taskStartedEffect, taskEndedEffect, invalidateEffect,
  noticeCarriedEffect, needEffect, noNeedEffect, replaceEffect, failEffect, progressEffect, workEffect,
  waitEndedEffect, alarmEffect, EffectRender, EffectPrepare, EffectPrompt, EffectAskState, EffectCompact,
  EffectPublish, EffectTaskStarted, EffectTaskEnded, EffectInvalidateWork, EffectNoticeCarried, EffectAlarm,
  EffectNeed, EffectNoNeed, EffectReplace, EffectFail, EffectProgress, EffectWork, EffectWaitEnded,
  EffectOpen]) <;> decide))

/-- Closes a side condition of a lemma `rel_peel` applies: an equation that holds by `rfl`, on each
element where it says each, or on each branch of the `if` it reads; or an effect's kind. -/
macro "rel_side" : tactic =>
  `(tactic| first | rfl | (intro _; rfl) | (intro _ _; rfl) | (intro _; split <;> rfl) | rel_kind)

open Lean Elab Tactic Meta in
/-- Peels the outermost call of the chain on the right of a goal `R st t`, for a relation `R` of
this file, by the lemma `R.<function>`, as `ext_peel` does for `Ext`; a fold by `R.foldl_st` or
`R.foldl_pair`. A side condition of the lemma is closed by `rel_side`. -/
elab "rel_peel" : tactic => withMainContext do
  let g ← getMainGoal
  let ty := (← instantiateMVars (← g.getType)).consumeMData
  let some r := ty.getAppFn.constName? | throwError "rel_peel: not a relation"
  let args := ty.getAppArgs
  unless args.size == 2 do throwError "rel_peel: not a relation of two states"
  let st := args[0]!
  let t := args[1]!.consumeMData.headBeta
  let lem := fun (n : String) => mkIdent (r ++ Name.mkSimple n)
  if t == st then
    evalTactic (← `(tactic| exact $(lem "refl") _))
    return
  if t.isAppOfArity ``Prod.fst 3 && t.appArg!.consumeMData.isAppOfArity ``Prod.mk 4 then
    evalTactic (← `(tactic| dsimp only))
    return
  let pair := t.isAppOfArity ``Prod.fst 3
  let call := if pair then t.appArg!.consumeMData.headBeta else t
  if call.isAppOfArity ``List.foldl 5 then
    let f := lem (if pair then "foldl_pair" else "foldl_st")
    evalTactic (← `(tactic| refine $(lem "trans") ?_ ($f _ ?_ _ _)))
    return
  let some h := call.getAppFn.constName? | throwError "rel_peel: no call"
  let name := r ++ Name.mkSimple h.getString!
  unless (← getEnv).contains name do throwError "rel_peel: no lemma {name}"
  let some x := call.getAppArgs[0]? | throwError "rel_peel: no argument"
  let xs ← Term.exprToSyntax x
  evalTactic (← `(tactic| refine $(lem "trans") (b := $xs) ?_ ?_))
  evalTactic (← `(tactic| rotate_left))
  evalTactic (← `(tactic| apply $(mkIdent name):ident <;> try rel_side))

/-- A body: peel where it is a call; else inline the `let`s, or split the outermost `if` or `match`. -/
macro "rel_body" : tactic => `(tactic| repeat' (first | rel_peel | dsimp only | split))

/-- A fold's step: its body for every accumulator and element. -/
macro "rel_fold" : tactic => `(tactic| (intro _ _; rel_body))

/-! ## Who has a session, and who holds a task -/

/-- `b` has a session in `st`. -/
def SessIn (st : St) (b : String) : Prop := b ∈ st.s.sessions.map (·.agent)

/-- `b` holds a task in `st`. -/
def TaskIn (st : St) (b : String) : Prop := b ∈ st.s.tasks.map (·.agent)

/-- A task's agent and id. -/
def tkey (u : Task) : String × String := (u.agent, u.id)

theorem agents_of_tkeys {xs ys : List Task} (h : xs.map tkey = ys.map tkey) :
    xs.map (·.agent) = ys.map (·.agent) := by
  have := congrArg (List.map Prod.fst) h
  simpa [List.map_map, Function.comp_def, tkey] using this

theorem sessIn_iff (st : St) (b : String) : SessIn st b ↔ (st.session b).isSome = true := by
  unfold SessIn St.session
  rw [List.find?_isSome, List.mem_map]
  simp

theorem sessIn_of_up (st : St) (b : String) (h : (st.sess b).up = true) : SessIn st b := by
  rw [sessIn_iff]
  unfold St.sess at h
  cases hs : st.session b with
  | none => rw [hs] at h; exact absurd h (by decide)
  | some x => rfl

theorem sess_of_sessions {st st' : St} (h : st'.s.sessions = st.s.sessions) (a : String) :
    st'.sess a = st.sess a := by
  unfold St.sess St.session; rw [h]

/-- Two states whose first sessions of `a` have the same key read the same key for `a`. -/
theorem key_sess {κ : Type} (key : Session → κ) {st st' : St} {a : String}
    (h : (st'.s.sessions.find? (·.agent == a)).map key = (st.s.sessions.find? (·.agent == a)).map key) :
    key (st'.sess a) = key (st.sess a) := by
  unfold St.sess St.session
  cases h1 : st'.s.sessions.find? (·.agent == a) <;> cases h2 : st.s.sessions.find? (·.agent == a) <;>
    simp_all

/-- What `openDeliver` reads of a session. -/
def factsKey (x : Session) : Bool × Facts × Bool := (x.known, x.facts, x.up)

/-- What the row of a `task_ready` reads of a session. -/
def sessKey (x : Session) : Bool × Facts × Bool × List RoleEntry := (x.known, x.facts, x.up, x.entries)

/-- What the row of a `task_ready` reads of a task, but its phase. -/
def taskKey (u : Task) : String × String × String × String × Int64 × Bool × String :=
  (u.agent, u.id, u.run, u.role, u.entry, u.newsOnly, u.withdrawn)

theorem taskKey_parts {u v : Task} (h : taskKey u = taskKey v) :
    u.agent = v.agent ∧ u.id = v.id ∧ u.withdrawn = v.withdrawn := by
  simp only [taskKey, Prod.mk.injEq] at h
  exact ⟨h.1, h.2.1, h.2.2.2.2.2.2⟩

/-- `openDeliver` of an agent the sessions core told of, not blocked, holding no obligation of that
subject, emits the Open of the next episode. -/
theorem openDeliver_emits (st : St) (a id : String) (hk : (st.sess a).known = true)
    (hb : (st.sess a).facts.blocked = "") (ho : (st.owedOf KindDeliver (deliverSubject a id)).isSome = false) :
    (st.openDeliver a id).effects = st.effects ++
      [{ openEffect ⟨KindDeliver, deliverSubject a id, st.s.lastEpisode + 1, (st.sess a).facts.owner,
          if (st.sess a).up then Core.DeliverBound else Core.StartBound, 0⟩ with id := st.s.lastEffect + 1 }] := by
  unfold St.openDeliver
  simp only [hk, hb, ho, Bool.not_true, bne_self_eq_false, Bool.or_false, Bool.false_eq_true, ↓reduceIte]
  rfl

/-- `openDeliver` keeps the sessions, the tasks and every record, appends at most its Open, and adds
at most its record, carried by its own subject. -/
theorem openDeliver_frame (st : St) (a id : String) :
    (st.openDeliver a id).s.sessions = st.s.sessions ∧ (st.openDeliver a id).s.tasks = st.s.tasks ∧
    (∀ o ∈ st.s.owed, o ∈ (st.openDeliver a id).s.owed) ∧
    (∀ o ∈ (st.openDeliver a id).s.owed, o ∈ st.s.owed ∨ o.carrier = deliverSubject a id) ∧
    ∃ new, (st.openDeliver a id).effects = st.effects ++ new ∧
      ∀ y ∈ opens new, y.«open».subject = deliverSubject a id := by
  unfold St.openDeliver
  dsimp only
  split
  · exact ⟨rfl, rfl, fun o h => h, fun o h => Or.inl h, ⟨[], (List.append_nil _).symm, fun y hy => absurd hy List.not_mem_nil⟩⟩
  · refine ⟨rfl, rfl, fun o h => mem_insertBy_of_mem _ _ _ h, fun o h => ?_, ⟨_, rfl, fun y hy => ?_⟩⟩
    · rcases mem_insertBy_cases _ _ _ h with rfl | h
      · exact Or.inr rfl
      · exact Or.inl h
    · have := (List.mem_filter.1 hy).1
      rw [List.mem_singleton] at this
      subst this
      rfl

theorem apply_of_taskReady (st : St) (e : Event) (hk : e.kind = EventTaskReady) :
    st.apply e = st.taskReady e.taskReady := by
  unfold St.apply; simp [hk]

theorem apply_tick (st : St) (t : Core.Time) : st.apply (tickAt t) = st := by
  unfold St.apply; simp +decide [tickAt]

/-! ## The expiry keeps what the row reads -/

/-- The expiry from `st` to `st'` opened the deliver record of subject `sub` and episode `ep`: its
Open is among `st'`'s effects, its record among `st'`'s obligations carried by its own subject, and
the subject is that of a task of `st`, not withdrawn, that waits in the queue in `st'`. -/
def Reopened (st st' : St) (sub : String) (ep : Int64) : Prop :=
  (∃ y ∈ opens st'.effects, y.«open».kind = KindDeliver ∧ y.«open».subject = sub ∧ y.«open».episode = ep) ∧
  (∃ o ∈ st'.s.owed, o.kind = KindDeliver ∧ o.subject = sub ∧ o.episode = ep ∧ o.carrier = sub) ∧
  ∃ v ∈ st.s.tasks, v.withdrawn = "" ∧ sub = deliverSubject v.agent v.id ∧
    ∃ w ∈ st'.s.tasks, taskKey w = taskKey v ∧ w.phase = TaskQueued

/-- `st'` reads the same of each agent's session as `st`, holds only tasks whose key `st` held, and
holds each task of `st` that is not withdrawn, under its key, still queued where it was queued. It
appends effects, keeps every record, and adds only records it opened (`Reopened`), whose Opens are
the only Opens it appends. -/
def ExpKeeps (st st' : St) : Prop :=
  (∀ b, (st'.s.sessions.find? (·.agent == b)).map sessKey = (st.s.sessions.find? (·.agent == b)).map sessKey) ∧
  (∀ u ∈ st'.s.tasks, ∃ v ∈ st.s.tasks, taskKey v = taskKey u) ∧
  (∀ v ∈ st.s.tasks, v.withdrawn = "" →
    ∃ u ∈ st'.s.tasks, taskKey u = taskKey v ∧ (v.phase = TaskQueued → u.phase = TaskQueued)) ∧
  (∃ new, st'.effects = st.effects ++ new) ∧
  (∀ o ∈ st.s.owed, o ∈ st'.s.owed) ∧
  (∀ o ∈ st'.s.owed, o ∈ st.s.owed ∨
    (o.kind = KindDeliver ∧ o.carrier = o.subject ∧ Reopened st st' o.subject o.episode)) ∧
  ∀ y ∈ opens st'.effects, y ∈ opens st.effects ∨
    (y.«open».kind = KindDeliver ∧ Reopened st st' y.«open».subject y.«open».episode)

theorem Reopened.lift_left {a b c : St} (h : ExpKeeps a b) {sub : String} {ep : Int64} (r : Reopened b c sub ep) :
    Reopened a c sub ep := by
  obtain ⟨hy, ho, v, hv, hw, hs, w, hw', hk, hq⟩ := r
  obtain ⟨v0, hv0, hk0⟩ := h.2.1 v hv
  obtain ⟨ha, hi, hwd⟩ := taskKey_parts hk0
  exact ⟨hy, ho, v0, hv0, hwd.trans hw, by rw [hs, ha, hi], w, hw', hk.trans hk0.symm, hq⟩

theorem Reopened.lift_right {a b c : St} {sub : String} {ep : Int64} (r : Reopened a b sub ep) (h : ExpKeeps b c) :
    Reopened a c sub ep := by
  obtain ⟨⟨y, hy, hy1, hy2, hy3⟩, ⟨o, ho, ho1⟩, v, hv, hw, hs, w, hw', hk, hq⟩ := r
  obtain ⟨-, -, k2, p2, o2, -, -⟩ := h
  have hww : w.withdrawn = "" := (taskKey_parts hk).2.2.trans hw
  obtain ⟨w', hw'', hk', hq'⟩ := k2 w hw' hww
  exact ⟨⟨y, opens_mono p2 hy, hy1, hy2, hy3⟩, ⟨o, o2 o ho, ho1⟩, v, hv, hw, hs, w', hw'', hk'.trans hk, hq' hq⟩

theorem ExpKeeps.refl (st : St) : ExpKeeps st st :=
  ⟨fun _ => rfl, fun u hu => ⟨u, hu, rfl⟩, fun v hv _ => ⟨v, hv, rfl, id⟩, ⟨[], (List.append_nil _).symm⟩, fun _ h => h,
    fun _ h => Or.inl h, fun _ h => Or.inl h⟩

theorem ExpKeeps.trans {a b c : St} (h1 : ExpKeeps a b) (h2 : ExpKeeps b c) : ExpKeeps a c := by
  obtain ⟨s1, t1, k1, p1, o1, n1, x1⟩ := h1
  obtain ⟨s2, t2, k2, p2, o2, n2, x2⟩ := h2
  refine ⟨fun x => (s2 x).trans (s1 x), fun u hu => ?_, fun v hv hw => ?_, prefix_trans p1 p2,
    fun o h => o2 o (o1 o h), fun o h => ?_, fun y hy => ?_⟩
  · obtain ⟨v, hv, hk⟩ := t2 u hu
    obtain ⟨w, hw, hk'⟩ := t1 v hv
    exact ⟨w, hw, hk'.trans hk⟩
  · obtain ⟨u, hu, hk, hq⟩ := k1 v hv hw
    obtain ⟨w, hw2, hk2, hq2⟩ := k2 u hu ((taskKey_parts hk).2.2.trans hw)
    exact ⟨w, hw2, hk2.trans hk, fun h => hq2 (hq h)⟩
  · rcases n2 o h with h | ⟨hk, hc, r⟩
    · rcases n1 o h with h | ⟨hk, hc, r⟩
      · exact Or.inl h
      · exact Or.inr ⟨hk, hc, r.lift_right ⟨s2, t2, k2, p2, o2, n2, x2⟩⟩
    · exact Or.inr ⟨hk, hc, r.lift_left ⟨s1, t1, k1, p1, o1, n1, x1⟩⟩
  · rcases x2 y hy with h | ⟨hk, r⟩
    · rcases x1 y h with h | ⟨hk, r⟩
      · exact Or.inl h
      · exact Or.inr ⟨hk, r.lift_right ⟨s2, t2, k2, p2, o2, n2, x2⟩⟩
    · exact Or.inr ⟨hk, r.lift_left ⟨s1, t1, k1, p1, o1, n1, x1⟩⟩

theorem ExpKeeps.foldl_st {α : Type} (g : St → α → St) (hg : ∀ st a, ExpKeeps st (g st a)) :
    ∀ (L : List α) (st : St), ExpKeeps st (L.foldl g st)
  | [], _ => ExpKeeps.refl _
  | a :: as, st => (hg st a).trans (ExpKeeps.foldl_st g hg as _)

theorem ExpKeeps.sessIn {st st' : St} (h : ExpKeeps st st') (b : String) : SessIn st' b ↔ SessIn st b := by
  rw [sessIn_iff, sessIn_iff]
  have := congrArg Option.isSome (h.1 b)
  simp only [Option.isSome_map] at this
  unfold St.session
  rw [this]

section
variable (st : St)

theorem ExpKeeps.emit (x : Effect) (hk : x.kind ≠ EffectOpen) : ExpKeeps st (st.emit x) :=
  ⟨fun _ => rfl, fun u hu => ⟨u, hu, rfl⟩, fun v hv _ => ⟨v, hv, rfl, id⟩, ⟨_, rfl⟩, fun _ h => h,
    fun _ h => Or.inl h, fun y hy => Or.inl (by rw [opens_emit st x hk] at hy; exact hy)⟩

theorem ExpKeeps.onSession (a : String) (f : Session → Session) (ha : ∀ x, (f x).agent = x.agent)
    (hk : ∀ x, sessKey (f x) = sessKey x) : ExpKeeps st (st.onSession a f) :=
  ⟨fun b => find?_modifyFirst _ (·.agent == b) f sessKey (fun x => by simp [ha]) hk _,
    fun u hu => ⟨u, hu, rfl⟩, fun v hv _ => ⟨v, hv, rfl, id⟩, ⟨[], (List.append_nil _).symm⟩, fun _ h => h,
    fun _ h => Or.inl h, fun _ h => Or.inl h⟩

theorem ExpKeeps.onTask (seq : Int64) (f : Task → Task) (hk : ∀ v, taskKey (f v) = taskKey v)
    (hq : ∀ v, v.phase = TaskQueued → (f v).phase = TaskQueued) : ExpKeeps st (st.onTask seq f) := by
  refine ⟨fun _ => rfl, fun u hu => ?_, fun v hv _ => ?_, ⟨[], (List.append_nil _).symm⟩, fun _ h => h,
    fun _ h => Or.inl h, fun _ h => Or.inl h⟩
  · rcases modifyFirst_mem_cases _ f st.s.tasks hu with h | ⟨v, hv, rfl⟩
    · exact ⟨u, h, rfl⟩
    · exact ⟨v, hv, (hk v).symm⟩
  · rcases mem_modifyFirst_keep (·.seq == seq) f st.s.tasks v hv with h | h
    · exact ⟨v, h, rfl, id⟩
    · exact ⟨f v, h, hk v, hq v⟩

theorem ExpKeeps.dropWithdrawn (seq : Int64) : ExpKeeps st (st.dropWithdrawn seq).1 := by
  unfold St.dropWithdrawn
  split
  · rename_i u hu
    split
    · rename_i hc
      refine ⟨fun _ => rfl, fun w hw => ⟨w, mem_removeFirst_subset _ _ _ hw, rfl⟩, fun v hv hw => ?_,
        ⟨[], (List.append_nil _).symm⟩, fun _ h => h, fun _ h => Or.inl h, fun _ h => Or.inl h⟩
      rcases mem_removeFirst_or_find (·.seq == seq) st.s.tasks v hv with h | h
      · exact ⟨v, h, rfl, id⟩
      · have : v = u := Option.some.inj (h.symm.trans hu)
        subst this
        simp [hw] at hc
    · exact ExpKeeps.refl _
  · exact ExpKeeps.refl _

theorem ExpKeeps.chargePrompt (a : String) : ExpKeeps st (st.chargePrompt a) := by
  unfold St.chargePrompt; rel_body

/-- An Open of a deliver record of a task of `st`, not withdrawn and queued, with its record. -/
theorem ExpKeeps.open_owe (s' : State) (o : Core.Open) (ow : Owed) (u : Task) (hu : u ∈ st.s.tasks)
    (hq : u.phase = TaskQueued) (hw : u.withdrawn = "")
    (h1 : s'.sessions = st.s.sessions) (h2 : s'.tasks = st.s.tasks) (h3 : s'.owed = st.s.owed)
    (hok : o.kind = KindDeliver) (hos : o.subject = deliverSubject u.agent u.id)
    (hw1 : ow.kind = o.kind) (hw2 : ow.subject = o.subject) (hw3 : ow.episode = o.episode)
    (hw4 : ow.carrier = o.subject) :
    ExpKeeps st (((st.setState s').emit (openEffect o)).owe ow) := by
  have hR : Reopened st (((st.setState s').emit (openEffect o)).owe ow) o.subject o.episode := by
    refine ⟨⟨{ openEffect o with id := s'.lastEffect + 1 }, ?_, hok, rfl, rfl⟩,
      ⟨ow, mem_insertBy _ _ _, hw1.trans hok, hw2, hw3, hw4⟩, u, hu, hw, hos, u, ?_, rfl, hq⟩
    · show _ ∈ opens (st.effects ++ [_])
      rw [opens_snoc_open _ _ rfl]
      exact List.mem_append_right _ (List.mem_singleton_self _)
    · show u ∈ s'.tasks
      rw [h2]; exact hu
  refine ⟨fun b => ?_, fun v hv => ⟨v, ?_, rfl⟩, fun v hv _ => ⟨v, ?_, rfl, id⟩, ⟨_, rfl⟩,
    fun o' h => ?_, fun o' h => ?_, fun y hy => ?_⟩
  · show (s'.sessions.find? _).map _ = _
    rw [h1]
  · show v ∈ st.s.tasks
    rw [← h2]; exact hv
  · show v ∈ s'.tasks
    rw [h2]; exact hv
  · show o' ∈ insertBy owedLt ow s'.owed
    rw [h3]; exact mem_insertBy_of_mem _ _ _ h
  · change o' ∈ insertBy owedLt ow s'.owed at h
    rcases mem_insertBy_cases _ _ _ h with rfl | h
    · exact Or.inr ⟨hw1.trans hok, hw4.trans hw2.symm, by rw [hw2, hw3]; exact hR⟩
    · rw [h3] at h; exact Or.inl h
  · change y ∈ opens (st.effects ++ [_]) at hy
    rw [opens_snoc_open _ _ rfl] at hy
    rcases List.mem_append.1 hy with hy | hy
    · exact Or.inl hy
    · simp only [List.mem_singleton] at hy
      subst hy
      exact Or.inr ⟨hok, hR⟩

theorem ExpKeeps.reopen (u : Task) (hu : u ∈ st.s.tasks) (hq : u.phase = TaskQueued) (hw : u.withdrawn = "") :
    ExpKeeps st (st.openDeliver u.agent u.id) := by
  unfold St.openDeliver
  dsimp only
  split
  · exact ExpKeeps.refl _
  · exact ExpKeeps.open_owe st _ _ _ u hu hq hw rfl rfl rfl rfl rfl rfl rfl rfl rfl

theorem dropWithdrawn_fst (seq : Int64) (h : (st.dropWithdrawn seq).2 = false) : (st.dropWithdrawn seq).1 = st := by
  unfold St.dropWithdrawn at h ⊢
  split at h
  · split at h
    · simp at h
    · rename_i heq
      simp only [heq, ↓reduceIte, Bool.false_eq_true]
  · simp only

/-- A task set back in the queue by the expiry, then dropped where withdrawn or owed again where
started (`requeueOrDrop`). -/
theorem ExpKeeps.queue_requeue (seq : Int64) (f : Task → Task) (hk : ∀ v, taskKey (f v) = taskKey v)
    (hs : ∀ v, (f v).seq = v.seq) (hq : ∀ v, (f v).phase = TaskQueued) :
    ExpKeeps st ((st.onTask seq f).requeueOrDrop seq) := by
  refine (ExpKeeps.onTask st seq f hk (fun v _ => hq v)).trans ?_
  unfold St.requeueOrDrop
  dsimp only
  split
  · exact ExpKeeps.dropWithdrawn _ _
  · rename_i hnd
    rw [dropWithdrawn_fst _ _ (by simpa using hnd)]
    unfold St.requeued
    split
    · exact ExpKeeps.refl _
    · rename_i u hu
      split
      · exact ExpKeeps.refl _
      · rename_i hc
        have hmem : u ∈ (st.onTask seq f).s.tasks := List.mem_of_find?_eq_some hu
        have hfind : (st.onTask seq f).taskBySeq seq = (st.s.tasks.find? (·.seq == seq)).map f :=
          find?_modifyFirst_self _ f (fun v => by simp [hs]) st.s.tasks
        rw [hfind] at hu
        obtain ⟨v, -, rfl⟩ := Option.map_eq_some_iff.1 hu
        refine ExpKeeps.reopen _ (f v) hmem (hq v) ?_
        simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq, not_or] at hc
        simpa using hc.1.2

theorem ExpKeeps.expireOne (d : Due) : ExpKeeps st (st.expireOne d) := by
  unfold St.expireOne; rel_body
  all_goals exact ExpKeeps.queue_requeue _ _ _ (fun _ => rfl) (fun _ => rfl) (fun _ => rfl)

theorem ExpKeeps.expire : ExpKeeps st st.expire := by
  unfold St.expire; rel_body
  all_goals rel_fold

end

/-! ## No step removes a session, a task is added only for an agent with one, and no two tasks share
an agent and an id -/

/-- Each agent with a session in `st` has one in `st'`; each agent holding a task in `st'` held one
in `st` or has a session in `st'`; and where no two tasks of `st` share an agent and an id, no two of
`st'` do. -/
def Grows (st st' : St) : Prop :=
  (∀ b, SessIn st b → SessIn st' b) ∧ (∀ b, TaskIn st' b → TaskIn st b ∨ SessIn st' b) ∧
  ((st.s.tasks.map tkey).Nodup → (st'.s.tasks.map tkey).Nodup)

theorem Grows.refl (st : St) : Grows st st := ⟨fun _ h => h, fun _ h => Or.inl h, id⟩

theorem Grows.trans {a b c : St} (h1 : Grows a b) (h2 : Grows b c) : Grows a c :=
  ⟨fun x h => h2.1 x (h1.1 x h), fun x h => by
    rcases h2.2.1 x h with h | h
    · rcases h1.2.1 x h with h | h
      · exact Or.inl h
      · exact Or.inr (h2.1 x h)
    · exact Or.inr h, fun h => h2.2.2 (h1.2.2 h)⟩

theorem Grows.of_eq {st st' : St} (h1 : st'.s.sessions = st.s.sessions) (h2 : st'.s.tasks = st.s.tasks) :
    Grows st st' :=
  ⟨fun b h => by unfold SessIn; rw [h1]; exact h, fun b h => by unfold TaskIn at h; rw [h2] at h; exact Or.inl h,
    fun h => by rw [h2]; exact h⟩

theorem Grows.of_tkeys {st st' : St} (h1 : st'.s.sessions.map (·.agent) = st.s.sessions.map (·.agent))
    (h2 : st'.s.tasks.map tkey = st.s.tasks.map tkey) : Grows st st' :=
  ⟨fun b h => by unfold SessIn; rw [h1]; exact h,
    fun b h => by unfold TaskIn at h; rw [agents_of_tkeys h2] at h; exact Or.inl h,
    fun h => by rw [h2]; exact h⟩

theorem Grows.foldl_st {α : Type} (g : St → α → St) (hg : ∀ st a, Grows st (g st a)) :
    ∀ (L : List α) (st : St), Grows st (L.foldl g st)
  | [], _ => Grows.refl _
  | a :: as, st => (hg st a).trans (Grows.foldl_st g hg as _)

theorem Grows.foldl_pair {α : Type} (g : St × Bool → α → St × Bool) (hg : ∀ acc a, Grows acc.1 (g acc a).1) :
    ∀ (L : List α) (acc : St × Bool), Grows acc.1 (L.foldl g acc).1
  | [], _ => Grows.refl _
  | a :: as, acc => (hg acc a).trans (Grows.foldl_pair g hg as _)

theorem Grows.of_ite {st a b : St} {c : Prop} [Decidable c] (ha : c → Grows st a) (hb : ¬ c → Grows st b) :
    Grows st (if c then a else b) := by
  split
  · rename_i h; exact ha h
  · rename_i h; exact hb h

section
variable (st : St)

theorem Grows.emit (x : Effect) : Grows st (st.emit x) := Grows.of_eq rfl rfl
theorem Grows.emitAwaited (x : Effect) : Grows st (st.emitAwaited x).1 := Grows.of_eq rfl rfl
theorem Grows.setState (s : State) (h1 : s.sessions = st.s.sessions) (h2 : s.tasks = st.s.tasks) :
    Grows st (st.setState s) := Grows.of_eq h1 h2
theorem Grows.setOwed (os : List Owed) : Grows st (st.setOwed os) := Grows.of_eq rfl rfl
theorem Grows.setPending (ps : List Pending) : Grows st (st.setPending ps) := Grows.of_eq rfl rfl
theorem Grows.begin (id : Core.EffectID) : Grows st (st.begin id) := Grows.of_eq rfl rfl
theorem Grows.removeNotice (id : String) : Grows st (st.removeNotice id) := Grows.of_eq rfl rfl
theorem Grows.onNotice (id : String) (f : Notice → Notice) : Grows st (st.onNotice id f) := Grows.of_eq rfl rfl
theorem Grows.onNoticeIdx (i : Nat) (f : Notice → Notice) : Grows st (st.onNoticeIdx i f) :=
  Grows.of_eq rfl rfl
theorem Grows.owe (o : Owed) : Grows st (st.owe o) := Grows.of_eq rfl rfl

theorem Grows.takePending (id : Core.EffectID) : Grows st (st.takePending id).1 := by
  unfold St.takePending; split <;> exact Grows.of_eq rfl rfl

theorem Grows.cancel (id : Core.EffectID) : Grows st (st.cancel id).1 := by
  unfold St.cancel; split <;> (try split) <;> exact Grows.of_eq rfl rfl

theorem Grows.onSession (a : String) (f : Session → Session) (ha : ∀ x, (f x).agent = x.agent) :
    Grows st (st.onSession a f) :=
  Grows.of_tkeys (map_modifyFirst _ f (·.agent) ha st.s.sessions) rfl

theorem Grows.onTask (seq : Int64) (f : Task → Task) (ha : ∀ v, tkey (f v) = tkey v) :
    Grows st (st.onTask seq f) :=
  Grows.of_tkeys rfl (map_modifyFirst _ f tkey ha st.s.tasks)

theorem Grows.setTasks (f : Task → Task) (ha : ∀ v, tkey (f v) = tkey v) :
    Grows st (st.setTasks (st.s.tasks.map f)) :=
  Grows.of_tkeys rfl (by show (st.s.tasks.map f).map tkey = _; simp [List.map_map, Function.comp_def, ha])

theorem Grows.setSessions (f : Session → Session) (ha : ∀ x, (f x).agent = x.agent) :
    Grows st (st.setSessions (st.s.sessions.map f)) :=
  Grows.of_tkeys (by show (st.s.sessions.map f).map _ = _; simp [List.map_map, Function.comp_def, ha]) rfl

theorem Grows.removeTask (seq : Int64) : Grows st (st.removeTask seq) :=
  ⟨fun b hb => hb, fun b hb => by
    obtain ⟨u, hu, rfl⟩ := List.mem_map.1 hb
    exact Or.inl (List.mem_map.2 ⟨u, mem_removeFirst_subset _ _ _ hu, rfl⟩),
    fun h => h.sublist ((removeFirst_sublist _ st.s.tasks).map tkey)⟩

/-- A task added for an agent with a session, of an agent and id no task holds. -/
theorem Grows.addTask (u : Task) (h : SessIn st u.agent) (hk : tkey u ∉ st.s.tasks.map tkey) :
    Grows st (st.addTask u) :=
  ⟨fun b hb => hb, fun b hb => by
    obtain ⟨v, hv, rfl⟩ := List.mem_map.1 hb
    rcases mem_insertBy_cases _ _ _ hv with rfl | hv
    · exact Or.inr h
    · exact Or.inl (List.mem_map.2 ⟨v, hv, rfl⟩),
    fun hn => by
      show ((insertBy compareTasksLt u st.s.tasks).map tkey).Nodup
      rw [((insertBy_perm compareTasksLt u st.s.tasks).map tkey).nodup_iff, List.map_cons, List.nodup_cons]
      exact ⟨hk, hn⟩⟩

theorem Grows.ensureSession (a : String) : Grows st (st.ensureSession a) := by
  unfold St.ensureSession
  split
  · exact Grows.refl _
  · refine ⟨fun b hb => ?_, fun b hb => Or.inl hb, id⟩
    obtain ⟨x, hx, rfl⟩ := List.mem_map.1 hb
    exact List.mem_map.2 ⟨x, mem_insertBy_of_mem _ _ _ hx, rfl⟩

theorem Grows.observe (a : String) (obs : Obs) : Grows st (st.observe a obs).1 := by
  unfold St.observe; rel_body
theorem Grows.endOwed (p : Owed → Bool) (mk : Owed → Effect) : Grows st (st.endOwed p mk) := by
  unfold St.endOwed; rel_body
  all_goals rel_fold
theorem Grows.dropWithdrawn (seq : Int64) : Grows st (st.dropWithdrawn seq).1 := by
  unfold St.dropWithdrawn; rel_body
theorem Grows.unneed (n : Notice) : Grows st (st.unneed n) := by unfold St.unneed; rel_body
theorem Grows.entry (a role : String) (f : RoleEntry → RoleEntry) : Grows st (st.entry a role f) := by
  unfold St.entry; rel_body
theorem Grows.busy (a task : String) (newer : Bool) : Grows st (st.busy a task newer) := by
  unfold St.busy; rel_body
theorem Grows.chargePrompt (a : String) : Grows st (st.chargePrompt a) := by
  unfold St.chargePrompt; rel_body
theorem Grows.closeCarried (u : Task) (outcome : String) : Grows st (st.closeCarried u outcome) := by
  unfold St.closeCarried; rel_body
theorem Grows.mootCarried (u : Task) (by_ : String) : Grows st (st.mootCarried u by_) := by
  unfold St.mootCarried; rel_body
theorem Grows.mootAgent (a by_ : String) : Grows st (st.mootAgent a by_) := by
  unfold St.mootAgent; rel_body
theorem Grows.confirm (seq : Int64) : Grows st (st.confirm seq) := by unfold St.confirm; rel_body
theorem Grows.openDeliver (a id : String) : Grows st (st.openDeliver a id) := by
  unfold St.openDeliver; rel_body
theorem Grows.requeued (seq : Int64) : Grows st (st.requeued seq) := by unfold St.requeued; rel_body
theorem Grows.requeueOrDrop (seq : Int64) : Grows st (st.requeueOrDrop seq) := by
  unfold St.requeueOrDrop; rel_body
theorem Grows.addNotice (id to issue cause : String) (telling : Bool) :
    Grows st (st.addNotice id to issue cause telling) := by
  unfold St.addNotice; rel_body
theorem Grows.answerRejected (u : Task) (ev : PromptAnswer) (newer : Bool) :
    Grows st (st.answerRejected u ev newer).1 := by
  unfold St.answerRejected; rel_body
theorem Grows.answerOutcome (u : Task) (ev : PromptAnswer) (newer : Bool) :
    Grows st (st.answerOutcome u ev newer) := by
  unfold St.answerOutcome; rel_body
theorem Grows.resultError (u : Task) (ev : PromptResult) (cls : ResultClass) (now : Core.Time) :
    Grows st (st.resultError u ev cls now) := by
  unfold St.resultError; rel_body
theorem Grows.resultOutcome (u : Task) (ev : PromptResult) (newer : Bool) :
    Grows st (st.resultOutcome u ev newer) := by
  unfold St.resultOutcome; rel_body
theorem Grows.replayedStart (ev : Turn) : Grows st (st.replayedStart ev) := by
  unfold St.replayedStart; rel_body
theorem Grows.downNotices (agent : String) (launch : Int64) : Grows st (st.downNotices agent launch) := by
  unfold St.downNotices; rel_body
  all_goals rel_fold
theorem Grows.taskWithdrawn (w : Withdrawn) : Grows st (st.taskWithdrawn w) := by
  unfold St.taskWithdrawn; rel_body
theorem Grows.noticeWithdrawn (w : Withdrawn) : Grows st (st.noticeWithdrawn w) := by
  unfold St.noticeWithdrawn; rel_body
theorem Grows.compactAsked (ev : CompactAsked) : Grows st (st.compactAsked ev) := by
  unfold St.compactAsked; rel_body
theorem Grows.workPoint (ev : WorkPoint) : Grows st (st.workPoint ev) := by
  unfold St.workPoint; rel_body
theorem Grows.connected (ev : Connected) : Grows st (st.connected ev) := by
  unfold St.connected; rel_body
theorem Grows.turnStarted (ev : Turn) : Grows st (st.turnStarted ev) := by
  unfold St.turnStarted; rel_body
theorem Grows.turnEnded (ev : Turn) : Grows st (st.turnEnded ev) := by
  unfold St.turnEnded; rel_body
theorem Grows.stepSeen (ev : Turn) : Grows st (st.stepSeen ev) := by
  unfold St.stepSeen; rel_body
theorem Grows.activityReported (ev : Background) : Grows st (st.activityReported ev) := by
  unfold St.activityReported; rel_body
theorem Grows.promptResult (ev : PromptResult) : Grows st (st.promptResult ev) := by
  unfold St.promptResult; rel_body
theorem Grows.lateRefusal (ev : LateRefusal) : Grows st (st.lateRefusal ev) := by
  unfold St.lateRefusal; rel_body
theorem Grows.turnOutcome (ev : TurnOutcome) : Grows st (st.turnOutcome ev) := by
  unfold St.turnOutcome; rel_body
theorem Grows.noticeShown (ev : NoticeShown) : Grows st (st.noticeShown ev) := by
  unfold St.noticeShown; rel_body
theorem Grows.rendered (ev : Rendered) : Grows st (st.rendered ev) := by
  unfold St.rendered; rel_body
theorem Grows.prepared (ev : Prepared) : Grows st (st.prepared ev) := by
  unfold St.prepared; rel_body
theorem Grows.promptAnswer (ev : PromptAnswer) : Grows st (st.promptAnswer ev) := by
  unfold St.promptAnswer; rel_body
theorem Grows.agentState (ev : AgentState) : Grows st (st.agentState ev) := by
  unfold St.agentState; rel_body
theorem Grows.published (ev : Published) : Grows st (st.published ev) := by
  unfold St.published; rel_body
theorem Grows.compactEnded (id : Core.EffectID) (ok : Bool) : Grows st (st.compactEnded id ok) := by
  unfold St.compactEnded; rel_body
theorem Grows.up (ev : Up) : Grows st (st.up ev) := by unfold St.up; rel_body
theorem Grows.down (ev : Down) : Grows st (st.down ev) := by
  unfold St.down; rel_body
  all_goals rel_fold
theorem Grows.facts (ev : AgentFacts) : Grows st (st.facts ev) := by
  unfold St.facts; rel_body
  all_goals rel_fold
theorem Grows.restart : Grows st st.restart := by unfold St.restart; rel_body
theorem Grows.expireOne (d : Due) : Grows st (st.expireOne d) := by unfold St.expireOne; rel_body
theorem Grows.expire : Grows st st.expire := by
  unfold St.expire; rel_body
  all_goals rel_fold

end

/-! ## The row of a `task_ready`, by its parts -/

/-- The row's test of a task that `ev` supersedes while it waits in the queue. -/
def queuedSuperseded (ev : TaskReady) (u : Task) : Bool :=
  u.agent == ev.agent && u.phase == TaskQueued &&
    (u.newsOnly || (u.run == ev.run && u.role == ev.role && u.entry > 0 && u.entry < ev.entry))

/-- A record the superseded task `u` carries, passed to the task of `ev`. -/
def moveTo (ev : TaskReady) (u : Task) (o : Owed) : Owed :=
  if carriedBy u o then { o with carrier := deliverSubject ev.agent ev.task } else o

/-- The step of the row's fold over the superseded tasks: the task's pending effect is cancelled,
the records it carries pass to the task of `ev`, and it leaves the queue; the flag says whether a
record passed. -/
def takeOf (ev : TaskReady) (acc : St × Bool) (u : Task) : St × Bool :=
  let (st, carried) := acc
  let st := if u.effect != 0 then (st.cancel u.effect).1 else st
  let carried := carried || st.s.owed.any (carriedBy u)
  let moved := st.s.owed.map fun o =>
    if carriedBy u o then { o with carrier := deliverSubject ev.agent ev.task } else o
  ((st.setOwed moved).removeTask u.seq, carried)

/-- The end of the wait the agent's facts say, which the row emits. -/
def waitEnd (st : St) (ev : TaskReady) : St :=
  if (st.sess ev.agent).facts.waiting then st.emit (waitEndedEffect ⟨ev.agent, "task", ev.task⟩) else st

/-- The row's fold over the tasks `ev` supersedes. -/
def supersede (st : St) (ev : TaskReady) : St × Bool :=
  (st.s.tasks.filter (queuedSuperseded ev)).foldl (takeOf ev) (st, false)

/-- The task the row adds for `ev`, numbered `seq`. -/
def takenTask (ev : TaskReady) (seq : Int64) : Task :=
  { (default : Task) with
    id := ev.task, agent := ev.agent, seq := seq, run := ev.run, role := ev.role, entry := ev.entry,
    newsOnly := ev.newsOnly, wait := ev.wait, assignment := ev.assignment, phase := TaskQueued }

/-- The entry of `ev`'s role, recorded as given. -/
def enterGiven (st : St) (ev : TaskReady) : St :=
  if ev.entry > 0 then st.entry ev.agent ev.role (fun e => { e with given := max e.given ev.entry }) else st

/-- The row adds the task of `ev` and records its entry as given. -/
def addTaken (st : St) (ev : TaskReady) : St :=
  enterGiven ((st.setState { st.s with lastSeq := st.s.lastSeq + 1 }).addTask (takenTask ev (st.s.lastSeq + 1))) ev

/-- What the row does once it takes `ev`, from the state that has the agent's session. -/
def taken (st : St) (ev : TaskReady) : St :=
  if (supersede (waitEnd st ev) ev).2 then addTaken (supersede (waitEnd st ev) ev).1 ev
  else (addTaken (supersede (waitEnd st ev) ev).1 ev).openDeliver ev.agent ev.task

/-- The row of a `task_ready`, by the parts above. -/
theorem taskReady_eq (st : St) (ev : TaskReady) : st.taskReady ev =
    if (st.taskOfID ev.agent ev.task).isSome then st else
    let st := st.ensureSession ev.agent
    if (ev.entry > 0 && !ev.resend && ev.entry <= st.given ev.agent ev.role) ||
        (ev.newsOnly && st.holdsNonNews ev.agent) || (ev.resend && (st.sess ev.agent).facts.waiting) then st
    else taken st ev := rfl

theorem cancel_eq (st : St) (id : Core.EffectID) : ∃ ps, (st.cancel id).1 = st.setPending ps := by
  unfold St.cancel
  split
  · exact ⟨st.s.pending, rfl⟩
  · split
    · exact ⟨_, rfl⟩
    · exact ⟨_, rfl⟩

theorem takeOf_frame (ev : TaskReady) (acc : St × Bool) (u : Task) :
    (takeOf ev acc u).1.s.owed = acc.1.s.owed.map (moveTo ev u) ∧
    (takeOf ev acc u).2 = (acc.2 || acc.1.s.owed.any (carriedBy u)) ∧
    (takeOf ev acc u).1.s.sessions = acc.1.s.sessions ∧
    (takeOf ev acc u).1.s.tasks = removeFirst (·.seq == u.seq) acc.1.s.tasks ∧
    (takeOf ev acc u).1.s.lastEpisode = acc.1.s.lastEpisode ∧
    (takeOf ev acc u).1.effects = acc.1.effects := by
  obtain ⟨st, c⟩ := acc
  unfold takeOf
  dsimp only
  split
  · obtain ⟨ps, h⟩ := cancel_eq st u.effect
    rw [h]
    exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  · exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩

/-- What names an obligation. -/
def recKey (o : Owed) : String × String × Int64 := (o.kind, o.subject, o.episode)

theorem recKey_moveTo (ev : TaskReady) (u : Task) (o : Owed) : recKey (moveTo ev u o) = recKey o := by
  unfold moveTo; split <;> rfl

theorem moveTo_of_not (ev : TaskReady) (u : Task) (o : Owed) (h : ¬ carriedBy u o = true) :
    moveTo ev u o = o := by
  unfold moveTo; simp [h]

/-- The fold over the superseded tasks keeps the sessions, the last episode and the effects, only
removes tasks, and keeps each record by its key, its carrier changed only where a task of the fold
carried it: a record that a task of the fold carries, or that the new task carries already, ends
carried by the new task, and the flag is set once a task of the fold carries a record. -/
theorem foldl_takeOf (ev : TaskReady) : ∀ (L : List Task) (acc : St × Bool),
    (L.foldl (takeOf ev) acc).1.s.sessions = acc.1.s.sessions ∧
    (L.foldl (takeOf ev) acc).1.s.lastEpisode = acc.1.s.lastEpisode ∧
    (L.foldl (takeOf ev) acc).1.effects = acc.1.effects ∧
    (L.foldl (takeOf ev) acc).1.s.tasks.Sublist acc.1.s.tasks ∧
    (acc.2 = true → (L.foldl (takeOf ev) acc).2 = true) ∧
    (∀ o' ∈ (L.foldl (takeOf ev) acc).1.s.owed, ∃ o ∈ acc.1.s.owed, recKey o = recKey o' ∧
      (o'.carrier = o.carrier ∨ ∃ w ∈ L, carriedBy w o = true)) ∧
    (∀ o ∈ acc.1.s.owed, ∀ u ∈ L, carriedBy u o = true → (L.foldl (takeOf ev) acc).2 = true) ∧
    (∀ o ∈ acc.1.s.owed, (o.carrier = deliverSubject ev.agent ev.task ∨ ∃ u ∈ L, carriedBy u o = true) →
      ∃ o' ∈ (L.foldl (takeOf ev) acc).1.s.owed, recKey o' = recKey o ∧
        o'.carrier = deliverSubject ev.agent ev.task) ∧
    ((∀ u ∈ L, ∀ o ∈ acc.1.s.owed, carriedBy u o = false) →
      (L.foldl (takeOf ev) acc).1.s.owed = acc.1.s.owed ∧ (L.foldl (takeOf ev) acc).2 = acc.2)
  | [], _ => ⟨rfl, rfl, rfl, List.Sublist.refl _, id, fun o h => ⟨o, h, rfl, Or.inl rfl⟩,
      fun _ _ _ hu _ => absurd hu List.not_mem_nil,
      fun o ho h => by
        rcases h with h | ⟨_, hu, _⟩
        · exact ⟨o, ho, rfl, h⟩
        · exact absurd hu List.not_mem_nil,
      fun _ => ⟨rfl, rfl⟩⟩
  | w :: L, acc => by
    rw [List.foldl_cons]
    obtain ⟨ho1, hf1, hs1, ht1, hl1, he1⟩ := takeOf_frame ev acc w
    obtain ⟨hs, hl, he, ht, hf, hsrc, hflag, hnew, hnone⟩ := foldl_takeOf ev L (takeOf ev acc w)
    have hmem : ∀ o ∈ acc.1.s.owed, moveTo ev w o ∈ (takeOf ev acc w).1.s.owed := fun o ho => by
      rw [ho1]; exact List.mem_map.2 ⟨o, ho, rfl⟩
    refine ⟨hs.trans hs1, hl.trans hl1, he.trans he1, ?_, fun h => hf (by simp [hf1, h]),
      fun o' ho' => ?_, fun o ho u hu hc => ?_, fun o ho h => ?_, fun h => ?_⟩
    · rw [ht1] at ht
      exact ht.trans (removeFirst_sublist _ _)
    · obtain ⟨o1, ho1', hk, hc⟩ := hsrc o' ho'
      rw [ho1] at ho1'
      obtain ⟨o, ho, rfl⟩ := List.mem_map.1 ho1'
      refine ⟨o, ho, (recKey_moveTo ev w o).symm.trans hk, ?_⟩
      by_cases hw : carriedBy w o = true
      · exact Or.inr ⟨w, List.mem_cons_self .., hw⟩
      · rw [moveTo_of_not ev w o hw] at hc
        rcases hc with hc | ⟨w', hw', hc⟩
        · exact Or.inl hc
        · exact Or.inr ⟨w', List.mem_cons_of_mem _ hw', hc⟩
    · by_cases hw : carriedBy w o = true
      · apply hf
        rw [hf1]
        simp only [Bool.or_eq_true, List.any_eq_true]
        exact Or.inr ⟨o, ho, hw⟩
      · simp only [List.mem_cons] at hu
        rcases hu with rfl | hu
        · exact absurd hc hw
        · have hm := hmem o ho
          rw [moveTo_of_not ev w o hw] at hm
          exact hflag o hm u hu hc
    · have hk := recKey_moveTo ev w o
      by_cases hw : carriedBy w o = true
      · have hc : (moveTo ev w o).carrier = deliverSubject ev.agent ev.task := by
          unfold moveTo; simp [hw]
        obtain ⟨o', ho', hk', hc'⟩ := hnew _ (hmem o ho) (Or.inl hc)
        exact ⟨o', ho', hk'.trans hk, hc'⟩
      · have hm := hmem o ho
        rw [moveTo_of_not ev w o hw] at hm
        rcases h with h | ⟨u, hu, hc⟩
        · exact hnew o hm (Or.inl h)
        · simp only [List.mem_cons] at hu
          rcases hu with rfl | hu
          · exact absurd hc hw
          · exact hnew o hm (Or.inr ⟨u, hu, hc⟩)
    · have hw : ∀ o ∈ acc.1.s.owed, carriedBy w o = false := h w (List.mem_cons_self ..)
      have hmap : (takeOf ev acc w).1.s.owed = acc.1.s.owed := by
        rw [ho1, List.map_congr_left (g := id) (fun o ho => moveTo_of_not ev w o (by simp [hw o ho])),
          List.map_id]
      have hany : (takeOf ev acc w).2 = acc.2 := by
        rw [hf1]
        have : acc.1.s.owed.any (carriedBy w) = false := by
          rw [List.any_eq_false]; intro o ho; simp [hw o ho]
        rw [this, Bool.or_false]
      obtain ⟨h1, h2⟩ := hnone (fun u hu o ho => h u (List.mem_cons_of_mem _ hu) o (by rw [hmap] at ho; exact ho))
      exact ⟨h1.trans hmap, h2.trans hany⟩

theorem supersede_frame (st : St) (ev : TaskReady) :
    (supersede st ev).1.s.sessions = st.s.sessions ∧ (supersede st ev).1.s.lastEpisode = st.s.lastEpisode ∧
    (supersede st ev).1.effects = st.effects ∧ (supersede st ev).1.s.tasks.Sublist st.s.tasks ∧
    (∀ o' ∈ (supersede st ev).1.s.owed, ∃ o ∈ st.s.owed, recKey o = recKey o' ∧
      (o'.carrier = o.carrier ∨ ∃ w ∈ st.s.tasks, queuedSuperseded ev w = true ∧ carriedBy w o = true)) ∧
    (∀ o ∈ st.s.owed, ∀ u ∈ st.s.tasks, queuedSuperseded ev u = true → carriedBy u o = true →
      (supersede st ev).2 = true ∧
      ∃ o' ∈ (supersede st ev).1.s.owed, recKey o' = recKey o ∧ o'.carrier = deliverSubject ev.agent ev.task) ∧
    ((∀ u ∈ st.s.tasks, queuedSuperseded ev u = true → ∀ o ∈ st.s.owed, carriedBy u o = false) →
      (supersede st ev).1.s.owed = st.s.owed ∧ (supersede st ev).2 = false) := by
  obtain ⟨hs, hl, he, ht, -, hsrc, hflag, hnew, hnone⟩ :=
    foldl_takeOf ev (st.s.tasks.filter (queuedSuperseded ev)) (st, false)
  refine ⟨hs, hl, he, ht, fun o' ho' => ?_,
    fun o ho u hu hq hc => ⟨hflag o ho u (List.mem_filter.2 ⟨hu, hq⟩) hc,
      hnew o ho (Or.inr ⟨u, List.mem_filter.2 ⟨hu, hq⟩, hc⟩)⟩, fun h => hnone fun u hu o ho => ?_⟩
  · obtain ⟨o, ho, hk, hc⟩ := hsrc o' ho'
    refine ⟨o, ho, hk, ?_⟩
    rcases hc with hc | ⟨w, hw, hc⟩
    · exact Or.inl hc
    · rw [List.mem_filter] at hw
      exact Or.inr ⟨w, hw.1, hw.2, hc⟩
  · rw [List.mem_filter] at hu
    exact h u hu.1 hu.2 o ho

theorem waitEnd_frame (st : St) (ev : TaskReady) :
    (waitEnd st ev).s.sessions = st.s.sessions ∧ (waitEnd st ev).s.tasks = st.s.tasks ∧
    (waitEnd st ev).s.owed = st.s.owed ∧ (waitEnd st ev).s.lastEpisode = st.s.lastEpisode ∧
    ∃ new, (waitEnd st ev).effects = st.effects ++ new ∧ opens new = [] := by
  unfold waitEnd
  split
  · exact ⟨rfl, rfl, rfl, rfl, _, rfl, opens_single_other _ (by rel_kind)⟩
  · exact ⟨rfl, rfl, rfl, rfl, [], (List.append_nil _).symm, rfl⟩

theorem entry_eq (st : St) (a role : String) (f : RoleEntry → RoleEntry) :
    ∃ g : Session → List RoleEntry, st.entry a role f = st.onSession a (fun y => { y with entries := g y }) := by
  unfold St.entry
  dsimp only
  split
  · exact ⟨_, rfl⟩
  · exact ⟨_, rfl⟩

theorem enterGiven_frame (st : St) (ev : TaskReady) :
    (enterGiven st ev).s.owed = st.s.owed ∧ (enterGiven st ev).s.lastEpisode = st.s.lastEpisode ∧
    (enterGiven st ev).effects = st.effects ∧ (enterGiven st ev).s.tasks = st.s.tasks ∧
    (enterGiven st ev).s.sessions.map (·.agent) = st.s.sessions.map (·.agent) ∧
    ∀ b, factsKey ((enterGiven st ev).sess b) = factsKey (st.sess b) := by
  unfold enterGiven
  split
  · obtain ⟨g, h⟩ := entry_eq st ev.agent ev.role (fun e => { e with given := max e.given ev.entry })
    rw [h]
    exact ⟨rfl, rfl, rfl, rfl,
      map_modifyFirst (fun x : Session => x.agent == ev.agent) (fun y : Session => { y with entries := g y })
        (fun x : Session => x.agent) (fun _ => rfl) _,
      fun b => key_sess factsKey (find?_modifyFirst (fun x : Session => x.agent == ev.agent)
        (fun x : Session => x.agent == b) (fun y : Session => { y with entries := g y }) factsKey
        (fun _ => rfl) (fun _ => rfl) _)⟩
  · exact ⟨rfl, rfl, rfl, rfl, rfl, fun _ => rfl⟩

theorem addTaken_frame (st : St) (ev : TaskReady) :
    (addTaken st ev).s.owed = st.s.owed ∧ (addTaken st ev).s.lastEpisode = st.s.lastEpisode ∧
    (addTaken st ev).effects = st.effects ∧
    (addTaken st ev).s.tasks = insertBy compareTasksLt (takenTask ev (st.s.lastSeq + 1)) st.s.tasks ∧
    (addTaken st ev).s.sessions.map (·.agent) = st.s.sessions.map (·.agent) ∧
    ∀ b, factsKey ((addTaken st ev).sess b) = factsKey (st.sess b) :=
  enterGiven_frame _ ev

/-- The taken row adds no session, holds the new task (of `ev`'s agent and id) among a sublist of
the tasks it found, appends effects whose only Open is the new task's, keeps the obligations of a
row where a record passed, and adds at most the new task's record where none did. -/
theorem taken_frame (st : St) (ev : TaskReady) :
    (taken st ev).s.sessions.map (·.agent) = st.s.sessions.map (·.agent) ∧
    (∃ l seq, l.Sublist st.s.tasks ∧ (taken st ev).s.tasks = insertBy compareTasksLt (takenTask ev seq) l) ∧
    ∃ new, (taken st ev).effects = st.effects ++ new ∧
      ∀ y ∈ opens new, y.«open».subject = deliverSubject ev.agent ev.task := by
  obtain ⟨hws, hwt, -, -, wn, hwe, hwo⟩ := waitEnd_frame st ev
  obtain ⟨hs, -, he, ht, -⟩ := supersede_frame (waitEnd st ev) ev
  obtain ⟨-, -, hae, hat, ha, -⟩ := addTaken_frame (supersede (waitEnd st ev) ev).1 ev
  have hA : (addTaken (supersede (waitEnd st ev) ev).1 ev).s.sessions.map (·.agent) =
      st.s.sessions.map (·.agent) := by
    rw [ha, hs, hws]
  have hT : ∃ l seq, l.Sublist st.s.tasks ∧
      (addTaken (supersede (waitEnd st ev) ev).1 ev).s.tasks = insertBy compareTasksLt (takenTask ev seq) l :=
    ⟨_, _, by rw [← hwt]; exact ht, hat⟩
  have hE : ∃ new, (addTaken (supersede (waitEnd st ev) ev).1 ev).effects = st.effects ++ new ∧
      ∀ y ∈ opens new, y.«open».subject = deliverSubject ev.agent ev.task :=
    ⟨wn, by rw [hae, he, hwe], fun y hy => by rw [hwo] at hy; exact absurd hy List.not_mem_nil⟩
  unfold taken
  split
  · exact ⟨hA, hT, hE⟩
  · obtain ⟨h1, h2, -, -, dn, hde, hdo⟩ :=
      openDeliver_frame (addTaken (supersede (waitEnd st ev) ev).1 ev) ev.agent ev.task
    obtain ⟨n, hn, hno⟩ := hE
    refine ⟨by rw [h1]; exact hA, by rw [h2]; exact hT, n ++ dn, by rw [hde, hn, List.append_assoc], fun y hy => ?_⟩
    rw [opens_app] at hy
    rcases List.mem_append.1 hy with hy | hy
    · exact hno y hy
    · exact hdo y hy

theorem taken_holds (st : St) (ev : TaskReady) : TaskIn (taken st ev) ev.agent := by
  obtain ⟨-, ⟨l, seq, -, ht⟩, -⟩ := taken_frame st ev
  unfold TaskIn
  rw [ht]
  exact List.mem_map.2 ⟨_, mem_insertBy _ _ _, rfl⟩

/-- Where no superseded task carries a record, the taken row's Opens are the state's and the new
task's deliver obligation of the next episode, for an agent the sessions core told of that is not
blocked and holds no record of that subject. -/
theorem taken_opens (st : St) (ev : TaskReady)
    (hnc : ∀ u ∈ st.s.tasks, queuedSuperseded ev u = true → ∀ o ∈ st.s.owed, carriedBy u o = false)
    (hk : (st.sess ev.agent).known = true) (hb : (st.sess ev.agent).facts.blocked = "")
    (ho : ∀ o ∈ st.s.owed, o.kind = KindDeliver → o.subject ≠ deliverSubject ev.agent ev.task) :
    ∃ x, opens (taken st ev).effects = opens st.effects ++ [x] ∧
      x.«open» = ⟨KindDeliver, deliverSubject ev.agent ev.task, st.s.lastEpisode + 1,
        (st.sess ev.agent).facts.owner, if (st.sess ev.agent).up then Core.DeliverBound else Core.StartBound, 0⟩ := by
  obtain ⟨hws, hwt, hwo, hwl, wn, hwe, hwn⟩ := waitEnd_frame st ev
  obtain ⟨hs, hl, he, -, -, -, hnone⟩ := supersede_frame (waitEnd st ev) ev
  obtain ⟨hro, hrf⟩ := hnone (fun u hu hq o hoo => hnc u (by rw [← hwt]; exact hu) hq o (by rw [← hwo]; exact hoo))
  obtain ⟨hao, hal, hae, -, -, hak⟩ := addTaken_frame (supersede (waitEnd st ev) ev).1 ev
  have hkey : factsKey ((addTaken (supersede (waitEnd st ev) ev).1 ev).sess ev.agent) = factsKey (st.sess ev.agent) := by
    rw [hak, sess_of_sessions hs, sess_of_sessions hws]
  simp only [factsKey, Prod.mk.injEq] at hkey
  obtain ⟨hk1, hf1, hu1⟩ := hkey
  have howed : ((addTaken (supersede (waitEnd st ev) ev).1 ev).owedOf KindDeliver
      (deliverSubject ev.agent ev.task)).isSome = false := by
    unfold St.owedOf
    rw [hao, hro, hwo]
    simp only [Option.isSome_eq_false_iff, Option.isNone_iff_eq_none, List.find?_eq_none,
      Bool.and_eq_true, beq_iff_eq, not_and]
    intro o hoo hkd
    exact ho o hoo hkd
  unfold taken
  rw [hrf, ite_eq_right (by decide), openDeliver_emits _ _ _ (by rw [hk1]; exact hk) (by rw [hf1]; exact hb) howed,
    opens_snoc_open _ _ rfl, hae, he, hwe, opens_app, hwn, List.append_nil]
  refine ⟨_, rfl, ?_⟩
  rw [hal, hl, hwl, hf1, hu1]
  rfl

/-- Where a superseded task carries a record, the taken row holds that record carried by the new
task, and every record it holds the state held by its key, with its carrier, or carried by a
superseded task. -/
theorem taken_carried (st : St) (ev : TaskReady) (u : Task) (o : Owed) (hu : u ∈ st.s.tasks)
    (hq : queuedSuperseded ev u = true) (ho : o ∈ st.s.owed) (hc : carriedBy u o = true) :
    (∃ o' ∈ (taken st ev).s.owed, recKey o' = recKey o ∧ o'.carrier = deliverSubject ev.agent ev.task) ∧
    ∀ o' ∈ (taken st ev).s.owed, ∃ o ∈ st.s.owed, recKey o = recKey o' ∧
      (o'.carrier = o.carrier ∨ ∃ w ∈ st.s.tasks, queuedSuperseded ev w = true ∧ carriedBy w o = true) := by
  obtain ⟨-, hwt, hwo, -, -⟩ := waitEnd_frame st ev
  obtain ⟨-, -, -, -, hsrc, hcar, -⟩ := supersede_frame (waitEnd st ev) ev
  obtain ⟨hflag, hnew⟩ := hcar o (by rw [hwo]; exact ho) u (by rw [hwt]; exact hu) hq hc
  obtain ⟨hao, -⟩ := addTaken_frame (supersede (waitEnd st ev) ev).1 ev
  unfold taken
  rw [hflag, ite_eq_left rfl, hao]
  refine ⟨hnew, fun o' ho' => ?_⟩
  obtain ⟨o0, ho0, hk, hc0⟩ := hsrc o' ho'
  refine ⟨o0, by rw [← hwo]; exact ho0, hk, ?_⟩
  rcases hc0 with hc0 | ⟨w, hw, hq, hc⟩
  · exact Or.inl hc0
  · exact Or.inr ⟨w, by rw [← hwt]; exact hw, hq, hc⟩

/-! ## The row at the expired state -/

theorem ensureSession_frame (st : St) (a : String) :
    (st.ensureSession a).s.tasks = st.s.tasks ∧ (st.ensureSession a).s.owed = st.s.owed ∧
    (st.ensureSession a).s.lastEpisode = st.s.lastEpisode ∧ (st.ensureSession a).effects = st.effects := by
  unfold St.ensureSession; split <;> exact ⟨rfl, rfl, rfl, rfl⟩

/-- The session the row reads after `ensureSession` reads as the one before it: a new session
knows nothing, as the default does. -/
theorem ensureSession_sess (st : St) (a : String) :
    sessKey ((st.ensureSession a).sess a) = sessKey (st.sess a) := by
  unfold St.ensureSession
  split
  · rfl
  · rename_i h
    have hn : st.s.sessions.find? (·.agent == a) = none := Option.not_isSome_iff_eq_none.1 h
    have hf := find?_insertBy sessionLt { (default : Session) with agent := a, activity := ActivityUnknown }
      (fun x : Session => x.agent == a) (by simp) st.s.sessions
      (fun y hy => by simpa using List.find?_eq_none.1 hn y hy)
    show sessKey (((insertBy sessionLt _ st.s.sessions).find? (·.agent == a)).getD default) =
      sessKey ((st.s.sessions.find? (·.agent == a)).getD default)
    rw [hf, hn]
    rfl

theorem sessIn_ensureSession (st : St) (a : String) : SessIn (st.ensureSession a) a := by
  unfold St.ensureSession
  split
  · rename_i hs; exact (sessIn_iff st a).2 hs
  · exact List.mem_map.2 ⟨_, mem_insertBy _ _ _, rfl⟩

theorem sessIn_ensureSession_cases (st : St) (a b : String) (h : SessIn (st.ensureSession a) b) :
    b = a ∨ SessIn st b := by
  unfold St.ensureSession at h
  split at h
  · exact Or.inr h
  · obtain ⟨x, hx, rfl⟩ := List.mem_map.1 h
    rcases mem_insertBy_cases _ _ _ hx with rfl | hx
    · exact Or.inl rfl
    · exact Or.inr (List.mem_map.2 ⟨x, hx, rfl⟩)

theorem supersedes_of_key {ev : TaskReady} {u v : Task} (hk : taskKey v = taskKey u)
    (hq : queuedSuperseded ev u = true) : Supersedes ev v := by
  simp only [taskKey, Prod.mk.injEq] at hk
  obtain ⟨ha, -, hrun, hrole, hent, hnews, -⟩ := hk
  simp only [queuedSuperseded, Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq, decide_eq_true_eq] at hq
  unfold Supersedes
  rw [ha, hrun, hrole, hent, hnews]
  rcases hq.2 with h | ⟨⟨⟨h1, h2⟩, h3⟩, h4⟩
  · exact ⟨hq.1.1, Or.inl h⟩
  · exact ⟨hq.1.1, Or.inr ⟨h1, h2, h3, h4⟩⟩

theorem queuedSuperseded_of_key {ev : TaskReady} {u v : Task} (hk : taskKey v = taskKey u)
    (hs : Supersedes ev u) (hq : v.phase = TaskQueued) : queuedSuperseded ev v = true := by
  simp only [taskKey, Prod.mk.injEq] at hk
  obtain ⟨ha, -, hrun, hrole, hent, hnews, -⟩ := hk
  obtain ⟨hsa, hs⟩ := hs
  simp only [queuedSuperseded, Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq, decide_eq_true_eq]
  rw [ha, hrun, hrole, hent, hnews, hq]
  refine ⟨⟨hsa, rfl⟩, ?_⟩
  rcases hs with h | ⟨h1, h2, h3, h4⟩
  · exact Or.inl h
  · exact Or.inr ⟨⟨⟨h1, h2⟩, h3⟩, h4⟩

theorem carriedBy_of_key {u v : Task} {o : Owed} (hk : taskKey v = taskKey u) (hok : o.kind = KindDeliver)
    (hoc : o.carrier = deliverSubject u.agent u.id) : carriedBy v o = true := by
  obtain ⟨ha, hi, -⟩ := taskKey_parts hk
  simp [carriedBy, hok, hoc, ha, hi]

/-- At the state `st1` the expiry leaves from `st0`, the row ignores a `task_ready` the statement
reads as ignored at `st0`, and leaves `st1` as it found it. -/
theorem taskReady_ignored (st0 st1 : St) (h : ExpKeeps st0 st1)
    (hinv : ∀ u ∈ st0.s.tasks, ∃ x ∈ st0.s.sessions, x.agent = u.agent) (ev : TaskReady)
    (hi : IgnoredReady st0.s ev) : st1.taskReady ev = st1 := by
  have hsk : sessKey (st1.sess ev.agent) = sessKey (st0.sess ev.agent) := key_sess sessKey (h.1 ev.agent)
  simp only [sessKey, Prod.mk.injEq] at hsk
  obtain ⟨-, hfacts, -, hent⟩ := hsk
  have hsome : (st0.session ev.agent).isSome = true → (st1.session ev.agent).isSome = true := fun h0 =>
    (sessIn_iff st1 ev.agent).1 ((h.sessIn ev.agent).2 ((sessIn_iff st0 ev.agent).2 h0))
  have hgiven : st1.given ev.agent ev.role = st0.s.givenOf ev.agent ev.role := by
    unfold St.given State.givenOf
    rw [hent]
    try rfl
  have hhold : ∀ u ∈ st0.s.tasks, u.withdrawn = "" → ∃ u' ∈ st1.s.tasks, taskKey u' = taskKey u :=
    fun u hu hw => let ⟨u', hu', hk, _⟩ := h.2.2.1 u hu hw; ⟨u', hu', hk⟩
  rw [taskReady_eq]
  split
  · rfl
  · rename_i hnone
    have hcond : (st1.session ev.agent).isSome = true ∧
        ((ev.entry > 0 && !ev.resend && ev.entry <= st1.given ev.agent ev.role) ||
          (ev.newsOnly && st1.holdsNonNews ev.agent) || (ev.resend && (st1.sess ev.agent).facts.waiting)) = true := by
      rcases hi with ⟨u, hu, ha, hid, hw⟩ | ⟨hpos, hres, hle⟩ | ⟨hn, u, hu, ha, hnn, hw⟩ | ⟨hres, hwait⟩
      · exfalso
        apply hnone
        obtain ⟨u', hu', hk⟩ := hhold u hu hw
        simp only [taskKey, Prod.mk.injEq] at hk
        unfold St.taskOfID
        exact List.find?_isSome.2 ⟨u', hu', by simp [hk.1, hk.2.1, ha, hid]⟩
      · refine ⟨hsome ?_, ?_⟩
        · cases hf : st0.session ev.agent
          · exfalso
            have h0 : st0.s.givenOf ev.agent ev.role = 0 := by
              unfold State.givenOf State.sessOf
              unfold St.session at hf
              rw [hf]
              rfl
            rw [h0] at hle
            exact Int64.lt_irrefl (Int64.lt_of_lt_of_le hpos hle)
          · rfl
        · rw [hgiven]
          simp [hpos, hres, hle]
      · obtain ⟨x, hx, hxa⟩ := hinv u hu
        refine ⟨hsome ((sessIn_iff st0 ev.agent).1 (List.mem_map.2 ⟨x, hx, hxa.trans ha⟩)), ?_⟩
        obtain ⟨u', hu', hk⟩ := hhold u hu hw
        simp only [taskKey, Prod.mk.injEq] at hk
        have : st1.holdsNonNews ev.agent = true := by
          unfold St.holdsNonNews
          exact List.any_eq_true.2 ⟨u', hu', by simp [hk.1, hk.2.2.2.2.2.1, ha, hnn]⟩
        simp [hn, this]
      · have hw' : (st0.sess ev.agent).facts.waiting = true := hwait
        refine ⟨hsome ?_, ?_⟩
        · cases hf : st0.session ev.agent
          · exfalso
            have h1 : (st0.sess ev.agent).facts.waiting = false := by unfold St.sess; rw [hf]; rfl
            rw [h1] at hw'
            exact absurd hw' (by decide)
          · rfl
        · rw [hfacts]
          simp [hres, hw']
    have he : st1.ensureSession ev.agent = st1 := by
      unfold St.ensureSession; simp [hcond.1]
    simp only [he, hcond.2, ↓reduceIte]

/-- At the state `st1` the expiry leaves from `st0`, the row takes a `task_ready` the statement
reads as taken at `st0`. -/
theorem taskReady_taken (st0 st1 : St) (h : ExpKeeps st0 st1) (ev : TaskReady) (ht : TakenReady st0.s ev) :
    st1.taskReady ev = taken (st1.ensureSession ev.agent) ev := by
  have hsk : sessKey ((st1.ensureSession ev.agent).sess ev.agent) = sessKey (st0.sess ev.agent) :=
    (ensureSession_sess st1 ev.agent).trans (key_sess sessKey (h.1 ev.agent))
  simp only [sessKey, Prod.mk.injEq] at hsk
  obtain ⟨-, hfacts, -, hent⟩ := hsk
  have hnone : st1.taskOfID ev.agent ev.task = none := by
    unfold St.taskOfID
    rw [List.find?_eq_none]
    intro u hu hc
    simp only [Bool.and_eq_true, beq_iff_eq] at hc
    obtain ⟨v, hv, hk⟩ := h.2.1 u hu
    simp only [taskKey, Prod.mk.injEq] at hk
    exact ht.1 v hv (hk.1.trans hc.1) (hk.2.1.trans hc.2)
  have hgiven : (st1.ensureSession ev.agent).given ev.agent ev.role = st0.s.givenOf ev.agent ev.role := by
    unfold St.given State.givenOf
    rw [hent]
    try rfl
  have hA : (ev.entry > 0 && !ev.resend && ev.entry <= (st1.ensureSession ev.agent).given ev.agent ev.role) =
      false := by
    rw [hgiven]
    rcases ht.2.1 with h' | h' | h'
    · have : ¬ (ev.entry > 0) := fun h'' => Int64.lt_irrefl (Int64.lt_of_lt_of_le h'' h')
      simp [this]
    · simp [h']
    · have : ¬ (ev.entry ≤ st0.s.givenOf ev.agent ev.role) := Int64.not_le.2 h'
      simp [this]
  have hB : (ev.newsOnly && (st1.ensureSession ev.agent).holdsNonNews ev.agent) = false := by
    cases hn : ev.newsOnly
    · rfl
    · have : (st1.ensureSession ev.agent).holdsNonNews ev.agent = false := by
        unfold St.holdsNonNews
        rw [(ensureSession_frame st1 ev.agent).1, List.any_eq_false]
        intro u hu hc
        simp at hc
        obtain ⟨v, hv, hk⟩ := h.2.1 u hu
        simp only [taskKey, Prod.mk.injEq] at hk
        have := ht.2.2.1 hn v hv (hk.1.trans hc.1)
        rw [hk.2.2.2.2.2.1, hc.2] at this
        exact absurd this (by decide)
      rw [this]
      rfl
  have hC : (ev.resend && ((st1.ensureSession ev.agent).sess ev.agent).facts.waiting) = false := by
    cases hr : ev.resend
    · rfl
    · rw [hfacts]
      have : (st0.sess ev.agent).facts.waiting = false := ht.2.2.2 hr
      rw [this]
      rfl
  rw [taskReady_eq]
  simp only [hnone, Option.isSome_none, Bool.false_eq_true, ↓reduceIte, hA, hB, hC, Bool.or_self]

/-! ## Every reachable state has a session for each task's agent and no two tasks of one agent and id -/

theorem Grows.taken (st : St) (ev : TaskReady) (h : SessIn st ev.agent)
    (hk : ∀ u ∈ st.s.tasks, tkey u ≠ (ev.agent, ev.task)) : Grows st (taken st ev) := by
  obtain ⟨hA, ⟨l, seq, hl, ht⟩, -⟩ := taken_frame st ev
  refine ⟨fun b hb => by unfold SessIn; rw [hA]; exact hb, fun b hb => ?_, fun hn => ?_⟩
  · unfold TaskIn at hb
    rw [ht] at hb
    obtain ⟨u, hu, rfl⟩ := List.mem_map.1 hb
    rcases mem_insertBy_cases _ _ _ hu with rfl | hu
    · right; unfold SessIn; rw [hA]; exact h
    · exact Or.inl (List.mem_map.2 ⟨u, hl.subset hu, rfl⟩)
  · rw [ht, ((insertBy_perm compareTasksLt _ l).map tkey).nodup_iff, List.map_cons, List.nodup_cons]
    refine ⟨fun hm => ?_, hn.sublist (hl.map tkey)⟩
    obtain ⟨u, hu, hku⟩ := List.mem_map.1 hm
    exact hk u (hl.subset hu) hku

theorem Grows.taskReady (st : St) (ev : TaskReady) : Grows st (st.taskReady ev) := by
  rw [taskReady_eq]
  split
  · exact Grows.refl _
  · rename_i hnone
    dsimp only
    refine (Grows.ensureSession st ev.agent).trans ?_
    split
    · exact Grows.refl _
    · refine Grows.taken _ _ (sessIn_ensureSession st ev.agent) fun u hu hk => hnone ?_
      rw [(ensureSession_frame st ev.agent).1] at hu
      unfold St.taskOfID
      simp only [tkey, Prod.mk.injEq] at hk
      exact List.find?_isSome.2 ⟨u, hu, by simp [hk.1, hk.2]⟩

/-- Every row of `apply`, by the event's kind its branch tested. -/
theorem Grows.apply (st : St) (e : Event) : Grows st (st.apply e) := by
  unfold St.apply
  repeat' with_reducible refine Grows.of_ite (fun _ => ?_) (fun _ => ?_)
  all_goals rel_body

/-- `st'` has a session for the same agents as `st`, keeps each agent's task, holds a task for no
agent but one that held one or has a session, keeps every record and every effect, and adds only
records, and Opens, of a subject of an agent that has a session and held no task; where no two tasks
of `st` share an agent and an id, no two of `st'` do. -/
def DispatchKeeps (st st' : St) : Prop :=
  (∀ b, SessIn st' b ↔ SessIn st b) ∧ (∀ b, TaskIn st b → TaskIn st' b) ∧
  (∀ b, TaskIn st' b → TaskIn st b ∨ SessIn st b) ∧ (∀ o ∈ st.s.owed, o ∈ st'.s.owed) ∧
  (∀ o ∈ st'.s.owed, o ∈ st.s.owed ∨ ∃ b tid, SessIn st b ∧ ¬ TaskIn st b ∧ o.carrier = deliverSubject b tid) ∧
  (∃ new, st'.effects = st.effects ++ new) ∧
  (∀ y ∈ opens st'.effects, y ∈ opens st.effects ∨
    ∃ b tid, SessIn st b ∧ ¬ TaskIn st b ∧ y.«open».subject = deliverSubject b tid) ∧
  ((st.s.tasks.map tkey).Nodup → (st'.s.tasks.map tkey).Nodup)

theorem DispatchKeeps.refl (st : St) : DispatchKeeps st st :=
  ⟨fun _ => Iff.rfl, fun _ h => h, fun _ h => Or.inl h, fun _ h => h, fun _ h => Or.inl h, ⟨[], (List.append_nil _).symm⟩,
    fun _ h => Or.inl h, id⟩

theorem DispatchKeeps.trans {a b c : St} (h1 : DispatchKeeps a b) (h2 : DispatchKeeps b c) :
    DispatchKeeps a c := by
  obtain ⟨s1, t1, n1, o1, r1, p1, y1, u1⟩ := h1
  obtain ⟨s2, t2, n2, o2, r2, p2, y2, u2⟩ := h2
  refine ⟨fun x => (s2 x).trans (s1 x), fun x h => t2 x (t1 x h), fun x h => ?_, fun o h => o2 o (o1 o h),
    fun o h => ?_, prefix_trans p1 p2, fun y h => ?_, fun h => u2 (u1 h)⟩
  · rcases n2 x h with h | h
    · exact n1 x h
    · exact Or.inr ((s1 x).1 h)
  · rcases r2 o h with h | ⟨z, tid, hs, hn, hc⟩
    · exact r1 o h
    · exact Or.inr ⟨z, tid, (s1 z).1 hs, fun h' => hn (t1 z h'), hc⟩
  · rcases y2 y h with h | ⟨z, tid, hs, hn, hc⟩
    · exact y1 y h
    · exact Or.inr ⟨z, tid, (s1 z).1 hs, fun h' => hn (t1 z h'), hc⟩

theorem DispatchKeeps.of_eq {st st' : St} (h1 : st'.s.sessions = st.s.sessions) (h2 : st'.s.tasks = st.s.tasks)
    (h3 : st'.s.owed = st.s.owed) (h4 : st'.effects = st.effects) : DispatchKeeps st st' := by
  refine ⟨fun b => ?_, fun b h => ?_, fun b h => ?_, fun o h => ?_, fun o h => ?_, ⟨[], by rw [h4, List.append_nil]⟩,
    fun y h => Or.inl (by rw [h4] at h; exact h), fun h => by rw [h2]; exact h⟩
  · unfold SessIn; rw [h1]
  · unfold TaskIn at h ⊢; rw [h2]; exact h
  · unfold TaskIn at h ⊢; rw [h2] at h; exact Or.inl h
  · rw [h3]; exact h
  · rw [h3] at h; exact Or.inl h

theorem DispatchKeeps.foldl_st {α : Type} (g : St → α → St) (hg : ∀ st a, DispatchKeeps st (g st a)) :
    ∀ (L : List α) (st : St), DispatchKeeps st (L.foldl g st)
  | [], _ => DispatchKeeps.refl _
  | a :: as, st => (hg st a).trans (DispatchKeeps.foldl_st g hg as _)

theorem DispatchKeeps.foldl_pair {α : Type} (g : St × Bool → α → St × Bool)
    (hg : ∀ acc a, DispatchKeeps acc.1 (g acc a).1) :
    ∀ (L : List α) (acc : St × Bool), DispatchKeeps acc.1 (L.foldl g acc).1
  | [], _ => DispatchKeeps.refl _
  | a :: as, acc => (hg acc a).trans (DispatchKeeps.foldl_pair g hg as _)

/-- A relaunch task added for an agent with a session and no task, and its record. -/
theorem DispatchKeeps.relaunch (st : St) (s' : State) (u : Task) (tid : String) (hs : SessIn st u.agent)
    (hnt : ¬ TaskIn st u.agent) (h1 : s'.sessions = st.s.sessions) (h2 : s'.tasks = st.s.tasks)
    (h3 : s'.owed = st.s.owed) : DispatchKeeps st (((st.setState s').addTask u).openDeliver u.agent tid) := by
  obtain ⟨o1, o2, o3, o4, dn, hde, hdo⟩ := openDeliver_frame ((st.setState s').addTask u) u.agent tid
  have ht : ((st.setState s').addTask u).s.tasks = insertBy compareTasksLt u st.s.tasks := by
    show insertBy compareTasksLt u s'.tasks = _
    rw [h2]
  refine ⟨fun c => ?_, fun c hc => ?_, fun c hc => ?_, fun o ho => o3 o ?_, fun o ho => ?_, ⟨dn, hde⟩,
    fun y hy => ?_, fun hn => ?_⟩
  · unfold SessIn
    rw [o1]
    show c ∈ s'.sessions.map _ ↔ _
    rw [h1]
  · unfold TaskIn at hc ⊢
    rw [o2, ht]
    obtain ⟨v, hv, rfl⟩ := List.mem_map.1 hc
    exact List.mem_map.2 ⟨v, mem_insertBy_of_mem _ _ _ hv, rfl⟩
  · unfold TaskIn at hc
    rw [o2, ht] at hc
    obtain ⟨v, hv, rfl⟩ := List.mem_map.1 hc
    rcases mem_insertBy_cases _ _ _ hv with rfl | hv
    · exact Or.inr hs
    · exact Or.inl (List.mem_map.2 ⟨v, hv, rfl⟩)
  · show o ∈ s'.owed
    rw [h3]
    exact ho
  · rcases o4 o ho with h | h
    · left
      change o ∈ s'.owed at h
      rw [h3] at h
      exact h
    · exact Or.inr ⟨u.agent, tid, hs, hnt, h⟩
  · rw [hde, opens_app] at hy
    rcases List.mem_append.1 hy with hy | hy
    · exact Or.inl hy
    · exact Or.inr ⟨u.agent, tid, hs, hnt, hdo y hy⟩
  · rw [o2, ht, ((insertBy_perm compareTasksLt u st.s.tasks).map tkey).nodup_iff, List.map_cons, List.nodup_cons]
    refine ⟨fun hm => hnt ?_, hn⟩
    obtain ⟨v, hv, hkv⟩ := List.mem_map.1 hm
    exact List.mem_map.2 ⟨v, hv, congrArg Prod.fst hkv⟩

/-- `send` appends effects with no Open, writes one task of the same agent and id, and keeps the
sessions and the obligations. -/
theorem send_frame (st : St) (b : String) :
    (∃ new, (st.send b).1.effects = st.effects ++ new ∧ opens new = []) ∧
    (st.send b).1.s.tasks.map tkey = st.s.tasks.map tkey ∧
    (st.send b).1.s.sessions = st.s.sessions ∧ (st.send b).1.s.owed = st.s.owed := by
  unfold St.send
  dsimp only
  split
  · exact ⟨⟨[], (List.append_nil _).symm, rfl⟩, rfl, rfl, rfl⟩
  · split
    · exact ⟨⟨[], (List.append_nil _).symm, rfl⟩, rfl, rfl, rfl⟩
    · split
      · exact ⟨⟨[], (List.append_nil _).symm, rfl⟩, rfl, rfl, rfl⟩
      · rename_i i u0 hfirst
        obtain ⟨-, hget, -⟩ := firstIdx_some _ _ _ _ _ hfirst
        simp only [Nat.sub_zero] at hget
        have hkey : ∀ v : Task, tkey v = tkey u0 →
            (modifyIdx i (fun _ => v) st.s.tasks).map tkey = st.s.tasks.map tkey :=
          fun v hv => map_modifyIdx _ _ i _ (fun y hy => by rw [hget] at hy; cases hy; exact hv)
        repeat' split
        all_goals exact ⟨⟨_, rfl, opens_single_other _ (by rel_kind)⟩,
          hkey _ (by first | rfl | (simp only [tkey]; split <;> rfl)), rfl, rfl⟩

section
variable (st : St)

theorem DispatchKeeps.emit (x : Effect) (hk : x.kind ≠ EffectOpen) : DispatchKeeps st (st.emit x) :=
  ⟨fun _ => Iff.rfl, fun _ h => h, fun _ h => Or.inl h, fun _ h => h, fun _ h => Or.inl h, ⟨_, rfl⟩,
    fun y hy => Or.inl (by rw [opens_emit st x hk] at hy; exact hy), id⟩
theorem DispatchKeeps.emitAwaited (x : Effect) (hk : x.kind ≠ EffectOpen) :
    DispatchKeeps st (st.emitAwaited x).1 :=
  ⟨fun _ => Iff.rfl, fun _ h => h, fun _ h => Or.inl h, fun _ h => h, fun _ h => Or.inl h, ⟨_, rfl⟩,
    fun y hy => Or.inl (by rw [opens_emitAwaited st x hk] at hy; exact hy), id⟩
theorem DispatchKeeps.setState (s : State) (h1 : s.sessions = st.s.sessions) (h2 : s.tasks = st.s.tasks)
    (h3 : s.owed = st.s.owed) : DispatchKeeps st (st.setState s) := DispatchKeeps.of_eq h1 h2 h3 rfl
theorem DispatchKeeps.onNotice (id : String) (f : Notice → Notice) : DispatchKeeps st (st.onNotice id f) :=
  DispatchKeeps.of_eq rfl rfl rfl rfl
theorem DispatchKeeps.onNoticeIdx (i : Nat) (f : Notice → Notice) : DispatchKeeps st (st.onNoticeIdx i f) :=
  DispatchKeeps.of_eq rfl rfl rfl rfl

theorem DispatchKeeps.cancel (id : Core.EffectID) : DispatchKeeps st (st.cancel id).1 := by
  unfold St.cancel; split <;> (try split) <;> exact DispatchKeeps.of_eq rfl rfl rfl rfl

theorem DispatchKeeps.onSession (a : String) (f : Session → Session) (ha : ∀ x, (f x).agent = x.agent) :
    DispatchKeeps st (st.onSession a f) := by
  have h : (st.onSession a f).s.sessions.map (·.agent) = st.s.sessions.map (·.agent) :=
    map_modifyFirst _ f (·.agent) ha st.s.sessions
  exact ⟨fun b => by unfold SessIn; rw [h], fun _ h => h, fun _ h => Or.inl h, fun _ h => h, fun _ h => Or.inl h,
    ⟨[], (List.append_nil _).symm⟩, fun _ h => Or.inl h, id⟩

theorem DispatchKeeps.unneed (n : Notice) : DispatchKeeps st (st.unneed n) := by unfold St.unneed; rel_body
theorem DispatchKeeps.ask (b : String) : DispatchKeeps st (st.ask b).1 := by unfold St.ask; rel_body

theorem DispatchKeeps.relaunchRecord (b : String) : DispatchKeeps st (st.relaunchRecord b).1 := by
  unfold St.relaunchRecord
  dsimp only
  split
  · exact DispatchKeeps.refl _
  · rename_i hup
    split
    · exact DispatchKeeps.refl _
    · rename_i hany
      dsimp only
      refine DispatchKeeps.relaunch st _ _ _ (sessIn_of_up st b ?_) ?_ rfl rfl rfl
      · cases hu : (st.sess b).up
        · simp [hu] at hup
        · rfl
      · intro h
        obtain ⟨u, hu, hua⟩ := List.mem_map.1 h
        exact hany (List.any_eq_true.2 ⟨u, hu, by simp [hua]⟩)

theorem DispatchKeeps.send (b : String) : DispatchKeeps st (st.send b).1 := by
  obtain ⟨⟨new, hne, hno⟩, hm, hs, ho⟩ := send_frame st b
  have ha := agents_of_tkeys hm
  refine ⟨fun c => by unfold SessIn; rw [hs], fun c hc => ?_, fun c hc => ?_, fun o h => by rw [ho]; exact h,
    fun o h => Or.inl (by rw [ho] at h; exact h), ⟨new, hne⟩, fun y hy => ?_, fun h => by rw [hm]; exact h⟩
  · unfold TaskIn at hc ⊢; rw [ha]; exact hc
  · unfold TaskIn at hc; rw [ha] at hc; exact Or.inl hc
  · rw [hne, opens_app, hno, List.append_nil] at hy
    exact Or.inl hy

theorem DispatchKeeps.voidPublishing (i : Nat) (n : Notice) : DispatchKeeps st (st.voidPublishing i n).1 := by
  unfold St.voidPublishing; rel_body
theorem DispatchKeeps.noticeRoute (i : Nat) (n : Notice) : DispatchKeeps st (st.noticeRoute i n).1 := by
  unfold St.noticeRoute; rel_body
theorem DispatchKeeps.noticeVoid (i : Nat) : DispatchKeeps st (st.noticeVoid i).1 := by
  unfold St.noticeVoid; rel_body
theorem DispatchKeeps.noticeSend (i : Nat) : DispatchKeeps st (st.noticeSend i).1 := by
  unfold St.noticeSend; rel_body
theorem DispatchKeeps.dispatchNotice (i : Nat) : DispatchKeeps st (st.dispatchNotice i).1 := by
  unfold St.dispatchNotice; rel_body
theorem DispatchKeeps.roundSessions (ch : Bool) : DispatchKeeps st (st.roundSessions ch).1 := by
  unfold St.roundSessions; rel_body
  all_goals rel_fold
theorem DispatchKeeps.roundNotices (ch : Bool) : DispatchKeeps st (st.roundNotices ch).1 := by
  unfold St.roundNotices; rel_body
  all_goals rel_fold
theorem DispatchKeeps.round : DispatchKeeps st st.round.1 := by unfold St.round; rel_body
theorem DispatchKeeps.tellWork : DispatchKeeps st st.tellWork := by
  unfold St.tellWork; rel_body
  all_goals rel_fold
theorem DispatchKeeps.updateAlarm : DispatchKeeps st st.updateAlarm := by unfold St.updateAlarm; rel_body

end

theorem dispatchKeeps_dispatchN : ∀ (n : Nat) (st : St), DispatchKeeps st (dispatchN n st)
  | 0, _ => DispatchKeeps.refl _
  | n + 1, st => by
    unfold dispatchN; dsimp only; split
    · exact (DispatchKeeps.round st).trans (dispatchKeeps_dispatchN n _)
    · exact DispatchKeeps.round st

/-- The phases of the step after the row. -/
theorem DispatchKeeps.after (st : St) : DispatchKeeps st st.dispatch.tellWork.updateAlarm :=
  ((dispatchKeeps_dispatchN _ st).trans (DispatchKeeps.tellWork _)).trans (DispatchKeeps.updateAlarm _)

theorem Grows.of_dispatchKeeps {st st' : St} (h : DispatchKeeps st st') : Grows st st' :=
  ⟨fun b hb => (h.1 b).2 hb, fun b hb => (h.2.2.1 b hb).imp id (h.1 b).2, h.2.2.2.2.2.2.2⟩

/-- Each task's agent has a session in `s`, and no two tasks of `s` share an agent and an id. -/
def TasksInv (s : State) : Prop :=
  (∀ u ∈ s.tasks, ∃ x ∈ s.sessions, x.agent = u.agent) ∧ (s.tasks.map tkey).Nodup

theorem TasksInv.of_grows {st st' : St} (h : Grows st st') (hs : TasksInv st.s) : TasksInv st'.s := by
  refine ⟨fun u hu => ?_, h.2.2 hs.2⟩
  have hS : SessIn st' u.agent := by
    rcases h.2.1 _ (List.mem_map.2 ⟨u, hu, rfl⟩) with h1 | h1
    · obtain ⟨v, hv, hva⟩ := List.mem_map.1 h1
      obtain ⟨x, hx, hxa⟩ := hs.1 v hv
      exact h.1 _ (List.mem_map.2 ⟨x, hx, hxa.trans hva⟩)
    · exact h1
  exact List.mem_map.1 hS

theorem step_fst (l : Limits) (s : State) (e : Event) :
    (step l s e).1 =
      ((St.expire ⟨l, { s with now := max s.now e.at }, []⟩).apply e).dispatch.tellWork.updateAlarm.s := by
  unfold step
  dsimp only

theorem step_snd (l : Limits) (s : State) (e : Event) :
    (step l s e).2 =
      ((St.expire ⟨l, { s with now := max s.now e.at }, []⟩).apply e).dispatch.tellWork.updateAlarm.effects := by
  unfold step
  dsimp only

theorem tasksInv_after (l : Limits) (s : State) (t : Core.Time) (e : Event) (h : TasksInv s) :
    TasksInv ((St.expire ⟨l, { s with now := t }, []⟩).apply e).dispatch.tellWork.updateAlarm.s :=
  TasksInv.of_grows ((Grows.expire ⟨l, { s with now := t }, []⟩).trans
    ((Grows.apply _ e).trans (Grows.of_dispatchKeeps (DispatchKeeps.after _)))) h

theorem tasksInv_step (l : Limits) (s : State) (e : Event) (h : TasksInv s) : TasksInv (step l s e).1 := by
  rw [step_fst]
  exact tasksInv_after l s _ e h

/-- `delivery_tasks_invariant`: in every state the step reaches, each task's agent has a session,
and no two tasks share an agent and an id. No step removes a session, and a step adds a task only for
an agent that has one, of an agent and id no task holds. -/
theorem delivery_tasks_invariant (l : Limits) : ∀ {s : State}, Reach step l s → TasksInv s
  | _, .init => ⟨fun _ hu => absurd hu List.not_mem_nil, List.nodup_nil⟩
  | _, .step e h => tasksInv_step l _ e (delivery_tasks_invariant l h)

/-! ## The theorem -/

/-- A step whose row leaves the expired state as it found it is the step of a `tick` at its time. -/
theorem step_eq_tick (l : Limits) (s : State) (e : Event)
    (h : (St.expire ⟨l, { s with now := max s.now e.at }, []⟩).apply e =
      St.expire ⟨l, { s with now := max s.now e.at }, []⟩) :
    step l s e = step l s (tickAt e.at) := by
  have h2 : (St.expire ⟨l, { s with now := max s.now (tickAt e.at).at }, []⟩).apply (tickAt e.at) =
      St.expire ⟨l, { s with now := max s.now e.at }, []⟩ := apply_tick _ _
  unfold step
  dsimp only
  rw [h, h2]

/-- A task of the state whose subject is one of the event's agent's is the event's agent's, where
`SubjectOwn` holds. -/
theorem agent_of_subject {s : State} {ev : TaskReady} (hown : SubjectOwn s ev) (hinv : TasksInv s)
    {v : Task} (hv : v ∈ s.tasks) {id' : String} (h : deliverSubject v.agent v.id = deliverSubject ev.agent id') :
    v.agent = ev.agent := by
  by_cases hne : v.agent = ev.agent
  · exact hne
  · exfalso
    obtain ⟨x, hx, hxa⟩ := hinv.1 v hv
    exact hown x hx (by rw [hxa]; exact hne) v.id id' (by rw [hxa]; exact h)

/-- The row of a `task_ready` at the state `st1` the expiry leaves at time `t`, and the phases after
it, for each case the statement reads at the state `s` before the step. -/
theorem taskReady_step (l : Limits) (s : State) (t : Core.Time) (st1 : St)
    (hek : ExpKeeps ⟨l, { s with now := t }, []⟩ st1) (ev : TaskReady) (hinv : TasksInv s) :
    (IgnoredReady s ev → st1.taskReady ev = st1) ∧
    (TakenReady s ev → NoneCarried s ev → (s.sessOf ev.agent).known = true →
      (s.sessOf ev.agent).facts.blocked = "" →
      (∀ o ∈ s.owed, o.kind = KindDeliver → o.subject ≠ deliverSubject ev.agent ev.task) →
      SubjectOwn s ev →
      (∀ u ∈ s.tasks, Supersedes ev u → ¬ OpenedFor (st1.taskReady ev).dispatch.tellWork.updateAlarm.effects u) →
      OpensOne (st1.taskReady ev).dispatch.tellWork.updateAlarm.effects KindDeliver (deliverSubject ev.agent ev.task)
        (s.sessOf ev.agent).facts.owner
        (if (s.sessOf ev.agent).up then Core.DeliverBound else Core.StartBound)) ∧
    (TakenReady s ev → ∀ u sub ep, PassesOver s (st1.taskReady ev).dispatch.tellWork.updateAlarm.effects ev u →
      CarriedOrOpened s (st1.taskReady ev).dispatch.tellWork.updateAlarm.effects u sub ep →
      ((u.phase = TaskQueued ∧ HeldBy s u sub ep) ∨ SubjectOwn s ev) →
      ∃ o' ∈ (st1.taskReady ev).dispatch.tellWork.updateAlarm.s.owed, o'.kind = KindDeliver ∧ o'.subject = sub ∧
        o'.episode = ep ∧ o'.carrier = deliverSubject ev.agent ev.task) ∧
    (TakenReady s ev →
      (∃ u sub ep, PassesOver s (st1.taskReady ev).dispatch.tellWork.updateAlarm.effects ev u ∧
        CarriedOrOpened s (st1.taskReady ev).dispatch.tellWork.updateAlarm.effects u sub ep) →
      SubjectOwn s ev →
      ∀ o' ∈ (st1.taskReady ev).dispatch.tellWork.updateAlarm.s.owed, o'.carrier = deliverSubject ev.agent ev.task →
        (∃ o ∈ s.owed, o.kind = o'.kind ∧ o.subject = o'.subject ∧ o.episode = o'.episode) ∨
        ∃ u ∈ s.tasks, Supersedes ev u ∧
          ∃ y ∈ opens (st1.taskReady ev).dispatch.tellWork.updateAlarm.effects, y.«open».kind = o'.kind ∧
            y.«open».subject = deliverSubject u.agent u.id ∧ y.«open».subject = o'.subject ∧
            y.«open».episode = o'.episode) := by
  have ⟨hS1, hsrc1, hkeep1, ⟨en, hen⟩, hO1, hO2, hX⟩ := hek
  have he0 : st1.effects = en := by simpa using hen
  have hR0 : ∀ y ∈ opens st1.effects, y.«open».kind = KindDeliver ∧
      Reopened ⟨l, { s with now := t }, []⟩ st1 y.«open».subject y.«open».episode := fun y hy => by
    rcases hX y hy with h | h
    · exact absurd h List.not_mem_nil
    · exact h
  obtain ⟨hXt, hXo, -, hXe⟩ := ensureSession_frame st1 ev.agent
  have hsk : sessKey ((st1.ensureSession ev.agent).sess ev.agent) = sessKey (s.sessOf ev.agent) :=
    (ensureSession_sess st1 _).trans (key_sess sessKey (hek.1 _))
  simp only [sessKey, Prod.mk.injEq] at hsk
  obtain ⟨hkn, hfa, hup, -⟩ := hsk
  have hafter : ∀ (ht : TakenReady s ev),
      (∃ n, (taken (st1.ensureSession ev.agent) ev).dispatch.tellWork.updateAlarm.effects =
        (taken (st1.ensureSession ev.agent) ev).effects ++ n) ∧
      (∀ y ∈ opens st1.effects, y ∈ opens (taken (st1.ensureSession ev.agent) ev).dispatch.tellWork.updateAlarm.effects) := by
    intro _
    have hd := DispatchKeeps.after (taken (st1.ensureSession ev.agent) ev)
    obtain ⟨-, -, rn, hrn, -⟩ := taken_frame (st1.ensureSession ev.agent) ev
    refine ⟨hd.2.2.2.2.2.1, fun y hy => opens_mono hd.2.2.2.2.2.1 (opens_mono ⟨rn, ?_⟩ hy)⟩
    rw [hrn, hXe]
  have horigin : ∀ (ht : TakenReady s ev), SubjectOwn s ev → ∀ u ∈ s.tasks, u.agent = ev.agent →
      ∀ y ∈ opens (taken (st1.ensureSession ev.agent) ev).dispatch.tellWork.updateAlarm.effects,
      y.«open».kind = KindDeliver → y.«open».subject = deliverSubject u.agent u.id →
      Reopened ⟨l, { s with now := t }, []⟩ st1 y.«open».subject y.«open».episode ∧
        ∃ w ∈ st1.s.tasks, taskKey w = taskKey u ∧ w.phase = TaskQueued := by
    intro ht hown u hu hua y hy hyk hys
    have hd := DispatchKeeps.after (taken (st1.ensureSession ev.agent) ev)
    obtain ⟨hA, -, rn, hrn, hro⟩ := taken_frame (st1.ensureSession ev.agent) ev
    have hT := taken_holds (st1.ensureSession ev.agent) ev
    have hrow : y ∈ opens (taken (st1.ensureSession ev.agent) ev).effects := by
      rcases hd.2.2.2.2.2.2.1 y hy with h | ⟨b, tid, hsb, hnt, hyb⟩
      · exact h
      · exfalso
        have hb : b ≠ ev.agent := fun h => hnt (by rw [h]; exact hT)
        have hsX : SessIn (st1.ensureSession ev.agent) b := by
          unfold SessIn at hsb ⊢; rw [hA] at hsb; exact hsb
        rcases sessIn_ensureSession_cases st1 _ b hsX with h | h
        · exact hb h
        · obtain ⟨x, hx, hxa⟩ := List.mem_map.1 ((ExpKeeps.sessIn hek b).1 h)
          exact hown x hx (by rw [hxa]; exact hb) tid u.id (by rw [hxa, ← hyb, hys, hua])
    rw [hrn, hXe, opens_app] at hrow
    rcases List.mem_append.1 hrow with hrow | hrow
    · obtain ⟨-, hR⟩ := hR0 y hrow
      refine ⟨hR, ?_⟩
      obtain ⟨-, -, v, hv, -, hvs, w, hw, hkw, hqw⟩ := hR
      have h1 : deliverSubject v.agent v.id = deliverSubject u.agent u.id := hvs.symm.trans hys
      have hva : v.agent = ev.agent := agent_of_subject (id' := u.id) hown hinv hv (by rw [h1, hua])
      rw [hva, hua] at h1
      have hvi : v.id = u.id := deliverSubject_inj h1
      have hvu : v = u := nodup_map_inj tkey hinv.2 hv hu (by simp [tkey, hva, hua, hvi])
      exact ⟨w, hw, by rw [hkw, hvu], hqw⟩
    · exfalso
      have := hro y hrow
      rw [hys, hua] at this
      exact ht.1 u hu hua (deliverSubject_inj this)
  have htwin : ∀ (ht : TakenReady s ev) u sub ep,
      PassesOver s (taken (st1.ensureSession ev.agent) ev).dispatch.tellWork.updateAlarm.effects ev u →
      CarriedOrOpened s (taken (st1.ensureSession ev.agent) ev).dispatch.tellWork.updateAlarm.effects u sub ep →
      ((u.phase = TaskQueued ∧ HeldBy s u sub ep) ∨ SubjectOwn s ev) →
      ∃ w ∈ st1.s.tasks, queuedSuperseded ev w = true ∧ ∃ o ∈ st1.s.owed, carriedBy w o = true ∧
        o.kind = KindDeliver ∧ o.subject = sub ∧ o.episode = ep := by
    intro ht u sub ep ⟨hu, hsup, hw, hpass⟩ hco hcase
    rcases hcase with ⟨hq, ⟨o, ho, hok, hoc, hos, hoe⟩⟩ | hown
    · obtain ⟨w, hw', hkw, hqw⟩ := hkeep1 u hu hw
      exact ⟨w, hw', queuedSuperseded_of_key hkw hsup (hqw hq), o, hO1 o ho, carriedBy_of_key hkw hok hoc,
        hok, hos, hoe⟩
    · obtain ⟨w, hw', hkw, hqw⟩ : ∃ w ∈ st1.s.tasks, taskKey w = taskKey u ∧ w.phase = TaskQueued := by
        rcases hpass with hq | ⟨y, hy, hyk, hys⟩
        · obtain ⟨w, hw', hkw, hqw⟩ := hkeep1 u hu hw
          exact ⟨w, hw', hkw, hqw hq⟩
        · exact (horigin ht hown u hu hsup.1 y hy hyk hys).2
      refine ⟨w, hw', queuedSuperseded_of_key hkw hsup hqw, ?_⟩
      rcases hco with ⟨o, ho, hok, hoc, hos, hoe⟩ | ⟨y, hy, hyk, hys, hysub, hyep⟩
      · exact ⟨o, hO1 o ho, carriedBy_of_key hkw hok hoc, hok, hos, hoe⟩
      · obtain ⟨⟨-, ⟨o, ho, hok, hos, hoe, hoc⟩, -⟩, -⟩ := horigin ht hown u hu hsup.1 y hy hyk hys
        exact ⟨o, ho, carriedBy_of_key hkw hok (by rw [hoc, hys]), hok, hos.trans hysub, hoe.trans hyep⟩
  refine ⟨fun hi => taskReady_ignored _ st1 hek hinv.1 ev hi,
    fun ht hnc hknown hblocked hsubj hown hno => ?_, fun ht u sub ep hpass hco hcase => ?_,
    fun ht hex hown => ?_⟩
  · rw [taskReady_taken _ st1 hek ev ht] at hno ⊢
    obtain ⟨hpre, hst1⟩ := hafter ht
    have hnc' : ∀ w ∈ (st1.ensureSession ev.agent).s.tasks, queuedSuperseded ev w = true →
        ∀ o ∈ (st1.ensureSession ev.agent).s.owed, carriedBy w o = false := by
      intro w hw hq o hoo
      rw [hXt] at hw
      rw [hXo] at hoo
      obtain ⟨v, hv, hkey⟩ := hsrc1 w hw
      have hsup := supersedes_of_key hkey hq
      cases hcb : carriedBy w o
      · rfl
      · exfalso
        simp only [carriedBy, Bool.and_eq_true, beq_iff_eq] at hcb
        obtain ⟨hva, hvi, -⟩ := taskKey_parts hkey
        rcases hO2 o hoo with ho | ⟨-, hoc, ⟨y, hy, hyk, hys, -⟩, -⟩
        · exact hnc v hv hsup o ho hcb.1 (by rw [hcb.2, hva, hvi])
        · exact hno v hv hsup ⟨y, hst1 y hy, hyk, by rw [hys, ← hoc, hcb.2, hva, hvi]⟩
    have ho' : ∀ o ∈ (st1.ensureSession ev.agent).s.owed, o.kind = KindDeliver →
        o.subject ≠ deliverSubject ev.agent ev.task := by
      intro o hoo hok hos
      rw [hXo] at hoo
      rcases hO2 o hoo with ho | ⟨-, -, -, -, v, hv, -, hvs, -⟩
      · exact hsubj o ho hok hos
      · have h1 : deliverSubject v.agent v.id = deliverSubject ev.agent ev.task := hvs.symm.trans hos
        have hva : v.agent = ev.agent := agent_of_subject hown hinv hv h1
        rw [hva] at h1
        exact ht.1 v hv hva (deliverSubject_inj h1)
    obtain ⟨x, hx, hxo⟩ := taken_opens _ _ hnc' (by rw [hkn]; exact hknown) (by rw [hfa]; exact hblocked) ho'
    have hxin : x ∈ opens (taken (st1.ensureSession ev.agent) ev).dispatch.tellWork.updateAlarm.effects := by
      refine opens_mono hpre ?_
      rw [hx]
      exact List.mem_append_right _ (List.mem_singleton_self _)
    refine ⟨x, hxin, ?_⟩
    rw [hxo]
    exact ⟨rfl, rfl, congrArg Facts.owner hfa,
      by show (if ((st1.ensureSession ev.agent).sess ev.agent).up then Core.DeliverBound else Core.StartBound) = _
         rw [hup], rfl⟩
  · rw [taskReady_taken _ st1 hek ev ht] at hpass hco ⊢
    obtain ⟨w, hw, hq, o, ho, hc, hok, hos, hoe⟩ := htwin ht u sub ep hpass hco hcase
    obtain ⟨⟨o', ho', hk', hc'⟩, -⟩ := taken_carried _ _ w o (by rw [hXt]; exact hw) hq (by rw [hXo]; exact ho) hc
    have hd := DispatchKeeps.after (taken (st1.ensureSession ev.agent) ev)
    refine ⟨o', hd.2.2.2.1 o' ho', ?_⟩
    simp only [recKey, Prod.mk.injEq] at hk'
    exact ⟨hk'.1.trans hok, hk'.2.1.trans hos, hk'.2.2.trans hoe, hc'⟩
  · rw [taskReady_taken _ st1 hek ev ht] at hex ⊢
    obtain ⟨u, sub, ep, hpass, hco⟩ := hex
    obtain ⟨hpre, hst1⟩ := hafter ht
    obtain ⟨w, hw, hq, o, ho, hc, -⟩ := htwin ht u sub ep hpass hco (Or.inr hown)
    obtain ⟨-, hsrc⟩ := taken_carried _ _ w o (by rw [hXt]; exact hw) hq (by rw [hXo]; exact ho) hc
    obtain ⟨hA, -, -⟩ := taken_frame (st1.ensureSession ev.agent) ev
    have hT := taken_holds (st1.ensureSession ev.agent) ev
    have hd := DispatchKeeps.after (taken (st1.ensureSession ev.agent) ev)
    intro o' ho' hcar
    rcases hd.2.2.2.2.1 o' ho' with h | ⟨b, tid, hsb, hnt, hcb'⟩
    · obtain ⟨o0, ho0, hk0, hc0⟩ := hsrc o' h
      rw [hXo] at ho0
      simp only [recKey, Prod.mk.injEq] at hk0
      rcases hO2 o0 ho0 with hs0 | ⟨hk0d, hoc0, ⟨y, hy, hyk, hys, hye⟩, -, v, hv, -, hvs, -⟩
      · exact Or.inl ⟨o0, hs0, hk0.1, hk0.2.1, hk0.2.2⟩
      · rcases hc0 with hc0 | ⟨w', hw', hq', hcw⟩
        · exfalso
          have h1 : deliverSubject v.agent v.id = deliverSubject ev.agent ev.task :=
            hvs.symm.trans (hoc0.symm.trans (hc0.symm.trans hcar))
          have hva : v.agent = ev.agent := agent_of_subject hown hinv hv h1
          rw [hva] at h1
          exact ht.1 v hv hva (deliverSubject_inj h1)
        · rw [hXt] at hw'
          obtain ⟨w0, hw0, hkw0⟩ := hsrc1 w' hw'
          obtain ⟨ha0, hi0, -⟩ := taskKey_parts hkw0
          simp only [carriedBy, Bool.and_eq_true, beq_iff_eq] at hcw
          refine Or.inr ⟨w0, hw0, supersedes_of_key hkw0 hq', y, hst1 y hy, hyk.trans (hk0d.symm.trans hk0.1),
            by rw [hys, ← hoc0, hcw.2, ha0, hi0], hys.trans hk0.2.1, hye.trans hk0.2.2⟩
    · exfalso
      have hb : b ≠ ev.agent := fun h => hnt (by rw [h]; exact hT)
      have hsX : SessIn (st1.ensureSession ev.agent) b := by
        unfold SessIn at hsb ⊢
        rw [hA] at hsb
        exact hsb
      rcases sessIn_ensureSession_cases st1 _ b hsX with h | h
      · exact hb h
      · obtain ⟨x, hx, hxa⟩ := List.mem_map.1 ((ExpKeeps.sessIn hek b).1 h)
        exact hown x hx (by rw [hxa]; exact hb) tid ev.task (by rw [hxa, ← hcb', hcar])

theorem delivery_task_ready_cases : TaskReadyCases step := by
  intro l s e hr hk
  obtain ⟨hig, hop, hcar, hown⟩ := taskReady_step l s (max s.now e.at) _
    (ExpKeeps.expire ⟨l, { s with now := max s.now e.at }, []⟩) e.taskReady (delivery_tasks_invariant l hr)
  refine ⟨fun hi => step_eq_tick l s e (by rw [apply_of_taskReady _ _ hk]; exact hig hi), ?_, ?_, ?_⟩ <;>
    simp only [step_fst, step_snd, apply_of_taskReady _ _ hk]
  · exact hop
  · exact hcar
  · exact hown

/-! ## Reachable states of the cases -/

section

local instance (ev : TaskReady) (u : Task) : Decidable (Supersedes ev u) := by
  unfold Supersedes; infer_instance
local instance (s : State) (ev : TaskReady) : Decidable (TakenReady s ev) := by
  unfold TakenReady; infer_instance
local instance (s : State) (ev : TaskReady) : Decidable (NoneCarried s ev) := by
  unfold NoneCarried; infer_instance
local instance (fx : List Effect) (u : Task) : Decidable (OpenedFor fx u) := by
  unfold OpenedFor; infer_instance
local instance (s : State) (fx : List Effect) (ev : TaskReady) (u : Task) : Decidable (PassesOver s fx ev u) := by
  unfold PassesOver; infer_instance
local instance (s : State) (u : Task) (sub : String) (ep : Int64) : Decidable (HeldBy s u sub ep) := by
  unfold HeldBy; infer_instance
local instance (fx : List Effect) (k sub o : String) (b : Core.Bound) : Decidable (OpensOne fx k sub o b) := by
  unfold OpensOne; infer_instance

/-- A rendered result of the effect `eff`. -/
def renderedOf (at_ : Core.Time) (eff : Core.EffectID) : Event :=
  { (default : Event) with kind := EventRendered, «at» := at_, rendered := ⟨eff, false, "d"⟩ }

/-- An accepted answer to the prompt effect `eff`. -/
def acceptedOf (at_ : Core.Time) (eff : Core.EffectID) : Event :=
  { (default : Event) with kind := EventPromptAnswer, «at» := at_, promptAnswer := ⟨eff, ⟨1, 1⟩, AnswerAccepted⟩ }

/-- The end of a turn of `agent`'s launch 1. -/
def turnEndedOf (at_ : Core.Time) (agent : String) (frame : Int64) : Event :=
  { (default : Event) with kind := EventTurnEnded, «at» := at_, turn := ⟨agent, 1, ⟨1, frame⟩, false, ""⟩ }

/-- `agent`'s news `task`. -/
def newsReady (task agent : String) : TaskReady :=
  { (default : TaskReady) with task := task, agent := agent, newsOnly := true }

/-- `agent`'s news `task` ready. -/
def newsOf (at_ : Core.Time) (task agent : String) : Event :=
  { (default : Event) with kind := EventTaskReady, «at» := at_, taskReady := newsReady task agent }

/-- Agent `x` up and told of, its task `y/T` started and its turn ended, its result bound running
out at 7400; agent `x/y` told of and not up. -/
def collision : List Event :=
  [Witness.factsOf 1000 "x" Witness.readyFacts, Witness.upOf 1000 "x", Witness.factsOf 1000 "x/y" Witness.readyFacts,
   Witness.taskReadyOf 2000 "y/T" "x", renderedOf 2100 5, acceptedOf 2200 7, Witness.turnStartedOf 2300 "x" 2,
   turnEndedOf 2400 "x" 3]

set_option maxRecDepth 100000 in
/-- Where two agents' subjects meet, a `task_ready` meets every hypothesis of the second case of
`delivery_task_ready_cases` but `SubjectOwn`, and its step opens no record under its agent's bound:
the expiry opens `x`'s task `y/T` again, of subject `x/y/T`, under `x`'s deliver bound, and the row of
`x/y`'s task `T`, of the same subject, opens nothing. The agent `x` is not `<issue>/<role>`. -/
theorem subject_collision_breaks_open :
    let s := runOf step Witness.defaults default collision
    let e := Witness.taskReadyOf 10000 "T" "x/y"
    TakenReady s e.taskReady ∧ NoneCarried s e.taskReady ∧ (s.sessOf "x/y").known = true ∧
      (s.sessOf "x/y").facts.blocked = "" ∧
      (∀ o ∈ s.owed, o.kind = KindDeliver → o.subject ≠ deliverSubject "x/y" "T") ∧
      (∀ u ∈ s.tasks, Supersedes e.taskReady u → ¬ OpenedFor (step Witness.defaults s e).2 u) ∧
      ¬ OpensOne (step Witness.defaults s e).2 KindDeliver (deliverSubject "x/y" "T") (s.sessOf "x/y").facts.owner
        (if (s.sessOf "x/y").up then Core.DeliverBound else Core.StartBound) := by
  decide +kernel

/-- The worker told of and not up, and its news `N1` ready: `N1` waits in the queue and carries its
deliver record. -/
def newsQueued : List Event := [Witness.factsOf 1000 Witness.worker Witness.readyFacts, newsOf 2000 "N1" Witness.worker]

set_option maxRecDepth 100000 in
/-- The case of `delivery_task_ready_cases` of a queued superseded task carrying a record is met at a
reachable state: the worker's task `T2` is taken while its queued news carries a record, and the step
passes that record to `T2`. -/
theorem carried_reached :
    let s := runOf step Witness.defaults default newsQueued
    let e := Witness.taskReadyOf 3000 "T2" Witness.worker
    s.tasks ≠ [] ∧ s.owed ≠ [] ∧ TakenReady s e.taskReady ∧
      (∀ u ∈ s.tasks, ∀ o ∈ s.owed, u.phase = TaskQueued ∧ PassesOver s (step Witness.defaults s e).2 e.taskReady u ∧
        HeldBy s u o.subject o.episode) ∧
      ∀ o ∈ s.owed, ∃ o' ∈ (step Witness.defaults s e).1.owed, o'.kind = o.kind ∧ o'.subject = o.subject ∧
        o'.episode = o.episode ∧ o'.carrier = deliverSubject Witness.worker "T2" := by
  decide +kernel

/-- The worker up, its news `N0` started and its turn ended, its result bound running out at 7400. -/
def newsRan : List Event :=
  [Witness.factsOf 1000 Witness.worker Witness.readyFacts, Witness.upOf 1000 Witness.worker,
    newsOf 2000 "N0" Witness.worker, renderedOf 2100 4, acceptedOf 2200 6,
    Witness.turnStartedOf 2300 Witness.worker 2, turnEndedOf 2400 Witness.worker 3]

set_option maxRecDepth 100000 in
/-- The case of `delivery_task_ready_cases` of a record the step opened for a superseded task is met
at a reachable state: at the worker's task `T`, the expiry puts its started news `N0` back in the
queue and opens its record, which the row passes to `T`. -/
theorem reopened_passes :
    let s := runOf step Witness.defaults default newsRan
    let e := Witness.taskReadyOf 10000 "T" Witness.worker
    s.sessions.map (·.agent) = [Witness.worker] ∧ TakenReady s e.taskReady ∧
      (∀ u ∈ s.tasks, u.phase ≠ TaskQueued ∧ PassesOver s (step Witness.defaults s e).2 e.taskReady u) ∧
      ∃ u ∈ s.tasks, ∃ y ∈ opens (step Witness.defaults s e).2, y.«open».kind = KindDeliver ∧
        y.«open».subject = deliverSubject u.agent u.id ∧
        ∃ o' ∈ (step Witness.defaults s e).1.owed, o'.kind = KindDeliver ∧ o'.subject = y.«open».subject ∧
          o'.episode = y.«open».episode ∧ o'.carrier = deliverSubject Witness.worker "T" := by
  decide +kernel

end

/-- info: 'Delivery.subjectOwn_of_named' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms subjectOwn_of_named
/-- info: 'Delivery.delivery_tasks_invariant' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms delivery_tasks_invariant
/-- info: 'Delivery.delivery_task_ready_cases' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms delivery_task_ready_cases
/-- info: 'Delivery.subject_collision_breaks_open' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms subject_collision_breaks_open
/-- info: 'Delivery.carried_reached' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms carried_reached
/-- info: 'Delivery.reopened_passes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reopened_passes

end Delivery
