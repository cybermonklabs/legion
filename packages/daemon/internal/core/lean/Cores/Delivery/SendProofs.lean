import Cores.Delivery.SendFrame

/-!
# `Delivery.SendProofs`: `send_not_held_by_other_claim` (L14) for the copy

The dispatch of every step gives each session a send, in its turn, from whatever state the event
left. A session's send writes only its own tasks, and no step of the dispatch, of the work it tells
the sessions core or of its alarm changes whether an agent may be sent to. So after every step, an
agent that may be sent to and holds a ready task has a send under way: the first clause. The other
three, that a task leaves the queue only with its send's effect, waits only by a rule's time, and
that told facts change only by their `facts` event, are `send_frame_by_any_state`
(`Cores.Delivery.SendFrame`). The proof holds for every state, reachable or not, and every `Limits`.
-/

namespace Delivery

attribute [local simp] St.setState_eq St.setSessions_eq St.setTasks_eq St.setNotices_eq St.setOwed_eq
  St.setPending_eq St.emit_eq St.emitAwaited_eq St.onSession_eq St.onTask_eq St.onNotice_eq
  St.onNoticeIdx_eq St.addTask_eq St.removeTask_eq St.removeNotice_eq St.owe_eq

/-- What `Free` reads of a session. -/
def freeKey (x : Session) : Bool × Bool × Int64 × Int64 × Activity :=
  (x.facts.sendable, x.up, x.launch, x.facts.launch, x.activity)

/-- Every agent's first session reads the same to `Free` in `s'` as in `s`, or neither has one. -/
def SessKeys (s s' : State) : Prop :=
  ∀ b, (s'.sessions.find? (·.agent == b)).map freeKey = (s.sessions.find? (·.agent == b)).map freeKey

theorem SessKeys.refl (s : State) : SessKeys s s := fun _ => rfl

theorem SessKeys.trans {s1 s2 s3 : State} (h1 : SessKeys s1 s2) (h2 : SessKeys s2 s3) : SessKeys s1 s3 :=
  fun b => (h2 b).trans (h1 b)

theorem free_iff {s s' : State} (h : SessKeys s s') (a : String) : Free s' a ↔ Free s a := by
  have hk : freeKey (s'.sessOf a) = freeKey (s.sessOf a) := by
    have := h a
    unfold State.sessOf
    cases h1 : s'.sessions.find? (·.agent == a) <;> cases h2 : s.sessions.find? (·.agent == a) <;>
      simp_all
  simp only [freeKey, Prod.mk.injEq] at hk
  obtain ⟨h1, h2, h3, h4, h5⟩ := hk
  simp only [Free, h1, h2, h3, h4, h5]

/-- A session write that keeps the agent and what `Free` reads keeps `SessKeys`. -/
theorem sessKeys_modifyFirst (s : State) (p : Session → Bool) (f : Session → Session)
    (ha : ∀ x, (f x).agent = x.agent) (hk : ∀ x, freeKey (f x) = freeKey x) :
    SessKeys s { s with sessions := modifyFirst p f s.sessions } := by
  intro b
  exact find?_modifyFirst p (·.agent == b) f freeKey (fun x => by simp [ha]) hk s.sessions

/-- The task list of `a` in order. -/
abbrev tasksOf (s : State) (a : String) : List Task := s.tasks.filter (·.agent == a)

theorem readyTask_iff (s : State) (a : String) : ReadyTask s a ↔
    ∃ u ∈ tasksOf s a, u.phase = TaskQueued ∧ u.withdrawn = "" ∧ (u.sendAt = 0 ∨ u.sendAt ≤ s.now) := by
  simp only [ReadyTask, tasksOf, List.mem_filter, beq_iff_eq]
  constructor
  · rintro ⟨u, hu, rfl, h⟩; exact ⟨u, ⟨hu, rfl⟩, h⟩
  · rintro ⟨u, ⟨hu, rfl⟩, h⟩; exact ⟨u, hu, rfl, h⟩

theorem inFlight_iff (s : State) (a : String) : InFlight s a ↔ ∃ u ∈ tasksOf s a, u.phase ≠ TaskQueued := by
  simp only [InFlight, tasksOf, List.mem_filter, beq_iff_eq]
  constructor
  · rintro ⟨u, hu, rfl, h⟩; exact ⟨u, ⟨hu, rfl⟩, h⟩
  · rintro ⟨u, ⟨hu, rfl⟩, h⟩; exact ⟨u, hu, rfl, h⟩

/-- `a` holds a ready task with no send under way while it may be sent to: the state the theorem
rules out. -/
def Stuck (s : State) (a : String) : Prop := Free s a ∧ ReadyTask s a ∧ ¬ InFlight s a

/-- `st'` reads the same to `Stuck` for `a` as `st`. -/
def Keeps (a : String) (s s' : State) : Prop :=
  SessKeys s s' ∧ s'.now = s.now ∧ tasksOf s' a = tasksOf s a

theorem Keeps.refl (a : String) (s : State) : Keeps a s s := ⟨SessKeys.refl s, rfl, rfl⟩

theorem Keeps.trans {a : String} {s1 s2 s3 : State} (h1 : Keeps a s1 s2) (h2 : Keeps a s2 s3) :
    Keeps a s1 s3 :=
  ⟨h1.1.trans h2.1, h2.2.1.trans h1.2.1, h2.2.2.trans h1.2.2⟩

theorem stuck_iff {a : String} {s s' : State} (h : Keeps a s s') : Stuck s' a ↔ Stuck s a := by
  obtain ⟨hk, hn, ht⟩ := h
  simp only [Stuck, free_iff hk, readyTask_iff, inFlight_iff, hn, ht]

/-- Keeps for every agent: no session read by `Free` and no task changes, nor the time. -/
def Same (s s' : State) : Prop := SessKeys s s' ∧ s'.now = s.now ∧ s'.tasks = s.tasks

theorem Same.refl (s : State) : Same s s := ⟨SessKeys.refl s, rfl, rfl⟩

theorem Same.trans {s1 s2 s3 : State} (h1 : Same s1 s2) (h2 : Same s2 s3) : Same s1 s3 :=
  ⟨h1.1.trans h2.1, h2.2.1.trans h1.2.1, h2.2.2.trans h1.2.2⟩

theorem Same.keeps {s s' : State} (h : Same s s') (a : String) : Keeps a s s' :=
  ⟨h.1, h.2.1, by simp only [tasksOf, h.2.2]⟩

/-- A state that changes no session list, task list or time is the same to `Stuck`. -/
theorem same_of_eq {s s' : State} (h1 : s'.sessions = s.sessions) (h2 : s'.now = s.now)
    (h3 : s'.tasks = s.tasks) : Same s s' :=
  ⟨fun b => by rw [h1], h2, h3⟩

/-! ## The primitives of the dispatch -/

theorem openDeliver_same (st : St) (a id : String) : Same st.s (st.openDeliver a id).s := by
  unfold St.openDeliver
  dsimp only
  split
  · exact Same.refl _
  · exact same_of_eq rfl rfl rfl

theorem ask_same (st : St) (b : String) : Same st.s (st.ask b).1.s := by
  unfold St.ask
  dsimp only
  split
  · exact Same.refl _
  · simp only [St.onSession_eq, St.emitAwaited_eq]
    refine Same.trans (same_of_eq rfl rfl rfl) ?_
    exact ⟨sessKeys_modifyFirst _ _ _ (fun _ => rfl) (fun _ => rfl), rfl, rfl⟩

theorem relaunchRecord_keeps (st : St) (a b : String) (hab : b ≠ a) :
    Keeps a st.s (st.relaunchRecord b).1.s := by
  unfold St.relaunchRecord
  dsimp only
  split
  · exact Keeps.refl _ _
  · split
    · exact Keeps.refl _ _
    · simp only [St.setState_eq, St.addTask_eq]
      refine Keeps.trans ?_ ((openDeliver_same _ _ _).keeps a)
      refine ⟨fun _ => rfl, rfl, ?_⟩
      simp only [tasksOf]
      exact filter_insertBy _ _ _ (by simp [hab]) _

/-- What `send` reads: the first task of `b` that is not withdrawn and is due. -/
abbrev dueOf (st : St) (b : String) (u : Task) : Bool :=
  u.agent == b && u.withdrawn == "" && (u.sendAt == 0 || u.sendAt <= st.s.now)

/-- `send` leaves the state as it was, because `b` may not be sent to, has a send under way, or has
no due task that is not withdrawn; or it writes the task at the index of the first due task of `b`
with a task of `b` past the queue, changing no session and not the time. -/
theorem send_cases (st : St) (b : String) :
    ((st.send b).1.s = st.s ∧
      (¬ Free st.s b ∨ InFlight st.s b ∨ ∀ u ∈ st.s.tasks, dueOf st b u = false)) ∨
    ∃ i u0 v, firstIdx (dueOf st b) st.s.tasks 0 = some (i, u0) ∧
      (st.send b).1.s.tasks = modifyIdx i (fun _ => v) st.s.tasks ∧ v.agent = u0.agent ∧
      v.phase ≠ TaskQueued ∧ (st.send b).1.s.sessions = st.s.sessions ∧ (st.send b).1.s.now = st.s.now := by
  unfold St.send
  dsimp only
  split
  · rename_i hg
    refine Or.inl ⟨rfl, Or.inl fun ⟨hf1, hf2, hf3, hf4⟩ => ?_⟩
    simp [St.sess_eq, hf1, hf2, hf3, hf4] at hg
  · split
    · rename_i hany
      refine Or.inl ⟨rfl, Or.inr (Or.inl ?_)⟩
      simp only [List.any_eq_true, List.mem_filter, beq_iff_eq, beyondQueued, bne_iff_ne, ne_eq] at hany
      obtain ⟨u, ⟨hu, ha⟩, hq⟩ := hany
      exact ⟨u, hu, ha, hq⟩
    · split
      · rename_i hnone
        exact Or.inl ⟨rfl, Or.inr (Or.inr (firstIdx_none _ _ _ hnone))⟩
      · rename_i i u0 hfirst
        refine Or.inr ⟨i, u0, ?_⟩
        repeat' split
        all_goals exact ⟨_, hfirst, rfl, rfl,
          by simp [TaskQueued, TaskRendering, TaskPreparing, TaskPrompting], rfl, rfl⟩

theorem send_keeps (st : St) (a b : String) (hab : b ≠ a) : Keeps a st.s (st.send b).1.s := by
  rcases send_cases st b with ⟨h, -⟩ | ⟨i, u0, v, hfirst, ht, hv, -, hs, hn⟩
  · rw [h]; exact Keeps.refl _ _
  · obtain ⟨-, hget, hdue⟩ := firstIdx_some _ _ _ _ _ hfirst
    have hb : u0.agent = b := by simp [dueOf] at hdue; exact hdue.1.1
    refine ⟨fun c => by rw [hs], hn, ?_⟩
    simp only [tasksOf, ht]
    refine filter_modifyIdx _ _ i _ fun y hy => ?_
    simp only [Nat.sub_zero] at hget
    rw [hget] at hy
    cases hy
    simp [hv, hb, hab]

/-- After `send b`, `b` is not stuck: its session may not be sent to, a send of its is under way, or
it holds no ready task. -/
theorem send_done (st : St) (b : String) : ¬ Stuck (st.send b).1.s b := by
  rintro ⟨hf, hr, hin⟩
  rcases send_cases st b with ⟨h, hwhy⟩ | ⟨i, u0, v, hfirst, ht, hv, hp, -, -⟩
  · rw [h] at hf hr hin
    rcases hwhy with hwhy | hwhy | hwhy
    · exact hwhy hf
    · exact hin hwhy
    · obtain ⟨u, hu, ha, hq, hw, hd⟩ := hr
      have := hwhy u hu
      rcases hd with hd | hd <;> simp_all [dueOf]
  · obtain ⟨-, hget, hdue⟩ := firstIdx_some _ _ _ _ _ hfirst
    simp only [Nat.sub_zero] at hget
    have hb : u0.agent = b := by simp [dueOf] at hdue; exact hdue.1.1
    apply hin
    refine ⟨v, ?_, by rw [hv, hb], hp⟩
    rw [ht]
    exact mem_modifyIdx (fun _ => v) i _ u0 hget

/-! ## The notices' dispatch: no task, no time, and no session that `Free` reads -/

/-! The session writes of the dispatch, of `tellWork` and of `ask` keep what `Free` reads. -/

@[simp] theorem freeKeys_needs (p : Session → Bool) (g : Session → List String) (b : String)
    (xs : List Session) :
    ((modifyFirst p (fun x => { x with needs := g x }) xs).find? (·.agent == b)).map freeKey =
      (xs.find? (·.agent == b)).map freeKey :=
  find?_modifyFirst p (·.agent == b) (fun x => { x with needs := g x }) freeKey (fun _ => rfl) (fun _ => rfl) xs

@[simp] theorem freeKeys_asked (p : Session → Bool) (g : Session → Core.EffectID) (b : String)
    (xs : List Session) :
    ((modifyFirst p (fun x => { x with asked := g x }) xs).find? (·.agent == b)).map freeKey =
      (xs.find? (·.agent == b)).map freeKey :=
  find?_modifyFirst p (·.agent == b) (fun x => { x with asked := g x }) freeKey (fun _ => rfl) (fun _ => rfl) xs

@[simp] theorem freeKeys_told (p : Session → Bool) (g : Session → Work) (b : String)
    (xs : List Session) :
    ((modifyFirst p (fun x => { x with told := g x }) xs).find? (·.agent == b)).map freeKey =
      (xs.find? (·.agent == b)).map freeKey :=
  find?_modifyFirst p (·.agent == b) (fun x => { x with told := g x }) freeKey (fun _ => rfl) (fun _ => rfl) xs

section
variable (st : St)

@[simp] theorem St.cancel_tasks (id : Core.EffectID) : (st.cancel id).1.s.tasks = st.s.tasks := by
  unfold St.cancel; split <;> (try split) <;> simp
@[simp] theorem St.cancel_now (id : Core.EffectID) : (st.cancel id).1.s.now = st.s.now := by
  unfold St.cancel; split <;> (try split) <;> simp
@[simp] theorem St.cancel_sessions (id : Core.EffectID) : (st.cancel id).1.s.sessions = st.s.sessions := by
  unfold St.cancel; split <;> (try split) <;> simp

@[simp] theorem St.unneed_tasks (n : Notice) : (st.unneed n).s.tasks = st.s.tasks := by
  unfold St.unneed; split <;> simp
@[simp] theorem St.unneed_now (n : Notice) : (st.unneed n).s.now = st.s.now := by
  unfold St.unneed; split <;> simp
@[simp] theorem St.unneed_keys (n : Notice) (b : String) :
    ((st.unneed n).s.sessions.find? (·.agent == b)).map freeKey =
      (st.s.sessions.find? (·.agent == b)).map freeKey := by
  unfold St.unneed; split <;> simp

@[simp] theorem St.voidPublishing_tasks (i : Nat) (n : Notice) :
    (st.voidPublishing i n).1.s.tasks = st.s.tasks := by
  unfold St.voidPublishing; dsimp only; repeat' split
  all_goals simp
@[simp] theorem St.voidPublishing_now (i : Nat) (n : Notice) :
    (st.voidPublishing i n).1.s.now = st.s.now := by
  unfold St.voidPublishing; dsimp only; repeat' split
  all_goals simp
@[simp] theorem St.voidPublishing_sessions (i : Nat) (n : Notice) :
    (st.voidPublishing i n).1.s.sessions = st.s.sessions := by
  unfold St.voidPublishing; dsimp only; repeat' split
  all_goals simp

theorem St.noticeRoute_same (i : Nat) (n : Notice) : Same st.s (st.noticeRoute i n).1.s := by
  unfold St.noticeRoute; dsimp only; repeat' split
  all_goals exact ⟨fun b => by simp, by simp, by simp⟩

theorem St.noticeVoid_same (i : Nat) : Same st.s (st.noticeVoid i).1.s := by
  unfold St.noticeVoid; dsimp only; repeat' split
  all_goals exact ⟨fun b => by simp, by simp, by simp⟩

theorem St.noticeSend_same (i : Nat) : Same st.s (st.noticeSend i).1.s := by
  unfold St.noticeSend; dsimp only; repeat' split
  all_goals exact ⟨fun b => by simp, by simp, by simp⟩

theorem St.dispatchNotice_same (i : Nat) : Same st.s (st.dispatchNotice i).1.s := by
  unfold St.dispatchNotice
  split
  · exact Same.refl _
  · exact (St.noticeRoute_same _ _ _).trans ((St.noticeVoid_same _ _).trans (St.noticeSend_same _ _))

theorem St.relaunchRecord_keys (b : String) : SessKeys st.s (st.relaunchRecord b).1.s := by
  unfold St.relaunchRecord; dsimp only; repeat' split
  all_goals first
    | exact SessKeys.refl _
    | exact (SessKeys.refl _).trans (openDeliver_same _ _ _).1

theorem St.send_keys (b : String) : SessKeys st.s (st.send b).1.s := by
  rcases send_cases st b with ⟨h, -⟩ | ⟨-, -, -, -, -, -, -, hs, -⟩
  · rw [h]; exact SessKeys.refl _
  · intro c; rw [hs]

theorem foldl_same_st (one : St → String → St) (hone : ∀ st b, Same st.s (one st b).s) :
    ∀ (ags : List String) (st : St), Same st.s (ags.foldl one st).s
  | [], _ => Same.refl _
  | b :: bs, st => by
    simp only [List.foldl_cons]
    exact (hone st b).trans (foldl_same_st one hone bs _)

theorem St.tellWork_same : Same st.s st.tellWork.s := by
  unfold St.tellWork
  dsimp only
  refine foldl_same_st _ (fun st b => ?_) _ _
  split
  · exact Same.refl _
  · exact ⟨fun c => by simp, by simp, by simp⟩

theorem St.updateAlarm_same : Same st.s st.updateAlarm.s := by
  unfold St.updateAlarm; dsimp only; split
  · exact Same.refl _
  · exact ⟨fun c => by simp, by simp, by simp⟩

end

/-! ## A round, the dispatch, the work told and the alarm -/

/-- One session's turn of a round leaves its agent not stuck and keeps every other agent's. -/
theorem turn_done (b : String) (st : St) (done : List String) (h : ∀ a ∈ done, ¬ Stuck st.s a) :
    ∀ a ∈ done ++ [b], ¬ Stuck (((st.ask b).1.relaunchRecord b).1.send b).1.s a := by
  intro a ha
  by_cases hab : b = a
  · subst hab; exact send_done _ _
  · have hk : Keeps a st.s (((st.ask b).1.relaunchRecord b).1.send b).1.s :=
      ((ask_same st b).keeps a).trans ((relaunchRecord_keeps _ a b hab).trans (send_keeps _ a b hab))
    rw [stuck_iff hk]
    simp only [List.mem_append, List.mem_singleton] at ha
    rcases ha with ha | rfl
    · exact h a ha
    · exact absurd rfl hab

theorem foldl_turns_done (one : St × Bool → String → St × Bool)
    (hone : ∀ acc b, (one acc b).1 = (((acc.1.ask b).1.relaunchRecord b).1.send b).1) :
    ∀ (ags : List String) (acc : St × Bool) (done : List String), (∀ a ∈ done, ¬ Stuck acc.1.s a) →
      ∀ a ∈ done ++ ags, ¬ Stuck (ags.foldl one acc).1.s a
  | [], _, _, h => by simpa using h
  | b :: bs, acc, done, h => by
    intro a ha
    simp only [List.foldl_cons]
    refine foldl_turns_done one hone bs _ (done ++ [b]) ?_ a (by simpa using ha)
    rw [hone]
    exact turn_done b acc.1 done h

theorem foldl_turns_keys (one : St × Bool → String → St × Bool)
    (hone : ∀ acc b, (one acc b).1 = (((acc.1.ask b).1.relaunchRecord b).1.send b).1) :
    ∀ (ags : List String) (acc : St × Bool), SessKeys acc.1.s (ags.foldl one acc).1.s
  | [], _ => SessKeys.refl _
  | b :: bs, acc => by
    simp only [List.foldl_cons]
    refine SessKeys.trans ?_ (foldl_turns_keys one hone bs _)
    rw [hone]
    exact (ask_same _ b).1.trans ((St.relaunchRecord_keys _ b).trans (St.send_keys _ b))

theorem not_free_of_none {s : State} {a : String} (h : s.sessions.find? (·.agent == a) = none) :
    ¬ Free s a := by
  rintro ⟨hf, -⟩
  simp [State.sessOf, h] at hf
  exact absurd hf (by decide)

theorem roundSessions_done (st : St) (ch : Bool) (a : String) : ¬ Stuck (st.roundSessions ch).1.s a := by
  unfold St.roundSessions
  dsimp only
  by_cases ha : a ∈ st.s.sessions.map (·.agent)
  · refine foldl_turns_done _ ?_ _ (st, ch) [] (by simp) a (by simpa using ha)
    intro acc b; rfl
  · rintro ⟨hf, -⟩
    have hnone : st.s.sessions.find? (·.agent == a) = none := by
      rw [List.find?_eq_none]
      intro x hx hxa
      exact ha (List.mem_map.2 ⟨x, hx, by simpa using hxa⟩)
    refine not_free_of_none hnone ((free_iff (foldl_turns_keys _ ?_ _ (st, ch)) a).1 hf)
    intro acc b; rfl

theorem foldl_same (one : St × Bool → Nat → St × Bool) (hone : ∀ acc i, Same acc.1.s (one acc i).1.s) :
    ∀ (is : List Nat) (acc : St × Bool), Same acc.1.s (is.foldl one acc).1.s
  | [], _ => Same.refl _
  | i :: is, acc => by
    simp only [List.foldl_cons]
    exact (hone acc i).trans (foldl_same one hone is _)

theorem roundNotices_same (st : St) (ch : Bool) : Same st.s (st.roundNotices ch).1.s := by
  unfold St.roundNotices
  dsimp only
  refine foldl_same _ ?_ _ (st, ch)
  intro acc i
  exact St.dispatchNotice_same acc.1 i

theorem round_done (st : St) (a : String) : ¬ Stuck st.round.1.s a := by
  unfold St.round
  dsimp only
  rw [stuck_iff ((roundNotices_same _ _).keeps a)]
  exact roundSessions_done st false a

theorem dispatchN_done : ∀ (n : Nat) (st : St) (a : String), ¬ Stuck (dispatchN (n + 1) st).s a
  | 0, st, a => by
    unfold dispatchN; dsimp only
    split
    · exact round_done st a
    · exact round_done st a
  | n + 1, st, a => by
    unfold dispatchN; dsimp only
    split
    · exact dispatchN_done n _ a
    · exact round_done st a

theorem dispatch_done (st : St) (a : String) : ¬ Stuck st.dispatch.s a :=
  dispatchN_done _ st a

/-! ## The theorem -/

/-- After every step, from every state, under every `Limits`: an agent that may be sent to and
holds a ready task has a send under way. -/
theorem send_not_held_by_any_state (l : Limits) (s : State) (e : Event) (a : String) :
    ¬ Stuck (step l s e).1 a := by
  unfold step
  dsimp only
  rw [stuck_iff (((St.tellWork_same _).trans (St.updateAlarm_same _)).keeps a)]
  exact dispatch_done _ a

/-- `send_not_held_by_other_claim` for the copy: the first clause by `send_not_held_by_any_state`, the
other three by `send_frame_by_any_state`, each for every state and every `Limits`. -/
theorem send_not_held_by_other_claim : SendNotHeld step := by
  intro l s e _
  exact ⟨fun a hf hr => Classical.byContradiction fun hin => send_not_held_by_any_state l s e a ⟨hf, hr, hin⟩,
    send_frame_by_any_state l s e⟩

/-- info: 'Delivery.send_not_held_by_other_claim' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms send_not_held_by_other_claim

end Delivery
