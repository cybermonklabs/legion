import Cores.Delivery.C5Proofs

/-!
# `Delivery.C5Triggers`: the triggering events open their obligation, and a show carries its notice

`C5Proofs` shows what a step may emit; this file shows what it must. The step runs the expiry, the
event's row, the dispatch, the work told and the alarm. The expiry touches no notice, no obligation,
no episode and opens nothing; it keeps what the row reads of each session, and it adds no task. So
the row of a `task_ready` or a `notice_ready` meets the state its hypotheses describe and emits its
Open first, and the row of a `notice_shown` meets its notice and emits `notice_carried`; the phases
after the row only append (`Ext`).
-/

namespace Delivery

/-! ## Lists -/

theorem mem_modifyFirst_cases {α : Type} (p : α → Bool) (f : α → α) {z : α} :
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
      · rcases mem_modifyFirst_cases p f ys h with h | ⟨w, hw, rfl⟩
        · exact Or.inl (List.mem_cons_of_mem _ h)
        · exact Or.inr ⟨w, List.mem_cons_of_mem _ hw, rfl⟩

theorem mem_removeFirst {α : Type} (p : α → Bool) {z : α} : ∀ xs : List α, z ∈ removeFirst p xs → z ∈ xs
  | [], h => by simp [removeFirst] at h
  | y :: ys, h => by
    unfold removeFirst at h
    split at h
    · exact List.mem_cons_of_mem _ h
    · simp only [List.mem_cons] at h ⊢
      rcases h with h | h
      · exact Or.inl h
      · exact Or.inr (mem_removeFirst p ys h)

theorem opens_append_single (xs : List Effect) (x : Effect) (hk : x.kind ≠ EffectOpen) :
    opens (xs ++ [x]) = opens xs := by
  simp [opens, List.filter_append, hk]

/-! ## The expiry keeps what the rows read -/

/-- What a row of a trigger reads of a session. -/
def trigKey (x : Session) : Bool × Facts × Bool := (x.known, x.facts, x.up)

/-- `st'` holds the notices, obligations and last episode of `st`, opened nothing more, reads the
same of every agent's session, and holds no task of an agent that held none. -/
def TrigKeeps (st st' : St) : Prop :=
  st'.s.notices = st.s.notices ∧ st'.s.owed = st.s.owed ∧ st'.s.lastEpisode = st.s.lastEpisode ∧
  opens st'.effects = opens st.effects ∧
  (∀ b, (st'.s.sessions.find? (·.agent == b)).map trigKey = (st.s.sessions.find? (·.agent == b)).map trigKey) ∧
  ∀ u ∈ st'.s.tasks, ∃ v ∈ st.s.tasks, v.agent = u.agent

theorem TrigKeeps.refl (st : St) : TrigKeeps st st :=
  ⟨rfl, rfl, rfl, rfl, fun _ => rfl, fun u hu => ⟨u, hu, rfl⟩⟩

theorem TrigKeeps.trans {a b c : St} (h1 : TrigKeeps a b) (h2 : TrigKeeps b c) : TrigKeeps a c := by
  obtain ⟨n1, o1, l1, e1, s1, t1⟩ := h1
  obtain ⟨n2, o2, l2, e2, s2, t2⟩ := h2
  refine ⟨n2.trans n1, o2.trans o1, l2.trans l1, e2.trans e1, fun b => (s2 b).trans (s1 b), fun u hu => ?_⟩
  obtain ⟨v, hv, hva⟩ := t2 u hu
  obtain ⟨w, hw, hwa⟩ := t1 v hv
  exact ⟨w, hw, hwa.trans hva⟩

theorem TrigKeeps.onSession (st : St) (a : String) (f : Session → Session)
    (ha : ∀ x, (f x).agent = x.agent) (hk : ∀ x, trigKey (f x) = trigKey x) : TrigKeeps st (st.onSession a f) :=
  ⟨rfl, rfl, rfl, rfl, fun b => find?_modifyFirst _ (·.agent == b) f trigKey (fun x => by simp [ha]) hk _,
    fun u hu => ⟨u, hu, rfl⟩⟩

theorem TrigKeeps.onTask (st : St) (seq : Int64) (f : Task → Task) (ha : ∀ v, (f v).agent = v.agent) :
    TrigKeeps st (st.onTask seq f) := by
  refine ⟨rfl, rfl, rfl, rfl, fun _ => rfl, fun u hu => ?_⟩
  rcases mem_modifyFirst_cases _ f st.s.tasks hu with h | ⟨v, hv, rfl⟩
  · exact ⟨u, h, rfl⟩
  · exact ⟨v, hv, (ha v).symm⟩

theorem TrigKeeps.removeTask (st : St) (seq : Int64) : TrigKeeps st (st.removeTask seq) :=
  ⟨rfl, rfl, rfl, rfl, fun _ => rfl, fun u hu => ⟨u, mem_removeFirst _ st.s.tasks hu, rfl⟩⟩

theorem TrigKeeps.emit (st : St) (x : Effect) (hk : x.kind ≠ EffectOpen) : TrigKeeps st (st.emit x) :=
  ⟨rfl, rfl, rfl, opens_append_single _ _ hk, fun _ => rfl, fun u hu => ⟨u, hu, rfl⟩⟩

theorem TrigKeeps.dropWithdrawn (st : St) (seq : Int64) : TrigKeeps st (st.dropWithdrawn seq).1 := by
  unfold St.dropWithdrawn
  split
  · split
    · exact TrigKeeps.removeTask st seq
    · exact TrigKeeps.refl st
  · exact TrigKeeps.refl st

/-- The functions `trig_peel` peels, each by its lemma `TrigKeeps.<function>`. -/
def trigPeelable : List Lean.Name :=
  [``St.onSession, ``St.onTask, ``St.removeTask, ``St.emit, ``St.dropWithdrawn, ``St.chargePrompt]

open Lean Elab Tactic Meta in
/-- Peels the outermost call of the chain on the right of a `TrigKeeps` goal, as `ext_peel` does for
`Ext`; a side condition of the call's lemma is closed by `rfl` on each element or by `kinds`. -/
elab "trig_peel" : tactic => withMainContext do
  let g ← getMainGoal
  let ty := (← instantiateMVars (← g.getType)).consumeMData
  unless ty.isAppOf ``TrigKeeps do throwError "trig_peel: not a TrigKeeps goal"
  let args := ty.getAppArgs
  let st := args[0]!
  let t := args[1]!.consumeMData.headBeta
  if t == st then
    evalTactic (← `(tactic| exact TrigKeeps.refl _))
    return
  if t.isAppOfArity ``Prod.fst 3 && t.appArg!.consumeMData.isAppOfArity ``Prod.mk 4 then
    evalTactic (← `(tactic| dsimp only))
    return
  let call := if t.isAppOfArity ``Prod.fst 3 then t.appArg!.consumeMData.headBeta else t
  let some h := call.getAppFn.constName? | throwError "trig_peel: no call"
  unless trigPeelable.contains h do throwError "trig_peel: {h} is not peeled"
  let some x := call.getAppArgs[0]? | throwError "trig_peel: no argument"
  let xs ← Term.exprToSyntax x
  let lem := mkIdent (Name.mkStr `Delivery.TrigKeeps h.getString!)
  evalTactic (← `(tactic| refine TrigKeeps.trans (b := $xs) ?_ ?_))
  evalTactic (← `(tactic| rotate_left))
  evalTactic (← `(tactic| apply $lem:ident <;> try (first | (intro _; rfl) | kinds)))

/-- A body: peel where it is a call; else inline the `let`s, or split the outermost `if` or `match`. -/
macro "trig_body" : tactic => `(tactic| repeat' (first | trig_peel | dsimp only | split))

theorem TrigKeeps.chargePrompt (st : St) (a : String) : TrigKeeps st (st.chargePrompt a) := by
  unfold St.chargePrompt; trig_body

theorem TrigKeeps.expireOne (st : St) (d : Due) : TrigKeeps st (st.expireOne d) := by
  unfold St.expireOne; trig_body

theorem TrigKeeps.expire (st : St) : TrigKeeps st st.expire := by
  unfold St.expire
  dsimp only
  suffices h : ∀ (L : List Due) (st' : St), TrigKeeps st st' → TrigKeeps st (L.foldl St.expireOne st') from
    h _ _ (TrigKeeps.refl st)
  intro L
  induction L with
  | nil => intro st' h; exact h
  | cons d ds ih => intro st' h; exact ih _ (h.trans (TrigKeeps.expireOne _ _))

/-! ## The step's phases -/

/-- The step's effects are the effects of its row, on the expired state, and what the phases after
it append; those open no notice obligation, since only a row opens one. Stated with the step's own
terms, so no definition of the copy is unfolded to match. -/
theorem step_after_row (l : Limits) (s : State) (e : Event) :
    ∃ new, (step l s e).2 =
      ((St.expire ⟨l, { s with now := max s.now e.at }, []⟩).apply e).effects ++ new ∧
      ∀ x ∈ new, x.kind = EffectOpen → x.«open».kind ≠ KindNotice := by
  obtain ⟨st', hst, hx⟩ : ∃ st' : St, step l s e = (st'.s, st'.effects) ∧
      Ext (Allowed (default : State) (default : Event)) ((St.expire ⟨l, { s with now := max s.now e.at }, []⟩).apply e) st' :=
    ⟨_, rfl, (St.dispatch_ext _).trans ((St.tellWork_ext _).trans (St.updateAlarm_ext _))⟩
  obtain ⟨new, he, hall, -⟩ := hx
  refine ⟨new, by rw [hst]; exact he, fun x hx hk hn => ?_⟩
  rcases (hall x hx).2.2.2.2 hk hn with ⟨h, -⟩ | h <;> exact absurd h (by decide)

theorem sessOf_eq_of_keys {s : State} {st : St} {a : String}
    (hk : (st.s.sessions.find? (·.agent == a)).map trigKey = (s.sessions.find? (·.agent == a)).map trigKey)
    (hknown : (s.sessOf a).known = true) :
    (st.sess a).known = (s.sessOf a).known ∧ (st.sess a).facts = (s.sessOf a).facts ∧
      (st.sess a).up = (s.sessOf a).up ∧ (st.session a).isSome := by
  unfold State.sessOf at hknown ⊢
  unfold St.sess St.session
  cases h1 : s.sessions.find? (·.agent == a) with
  | none => simp [h1] at hknown; exact absurd hknown (by decide)
  | some x =>
    rw [h1] at hk
    cases h2 : st.s.sessions.find? (·.agent == a) with
    | none => rw [h2] at hk; simp at hk
    | some y =>
      rw [h2] at hk
      simp only [Option.map_some, Option.some.injEq, trigKey, Prod.mk.injEq] at hk
      simp [hk.1, hk.2.1, hk.2.2]

/-! ## A `task_ready` opens its deliver obligation first -/

theorem opens_append_open (xs : List Effect) (x : Effect) (hk : x.kind = EffectOpen) :
    opens (xs ++ [x]) = opens xs ++ [x] := by
  simp [opens, List.filter_append, hk]

/-- `openDeliver` of an agent the sessions core told of, not blocked, holding no obligation of that
subject, emits the Open of the next episode. -/
theorem openDeliver_effects (st : St) (a id : String) (hk : (st.sess a).known = true)
    (hb : (st.sess a).facts.blocked = "") (ho : (st.owedOf KindDeliver (deliverSubject a id)).isSome = false) :
    (st.openDeliver a id).effects = st.effects ++
      [{ openEffect ⟨KindDeliver, deliverSubject a id, st.s.lastEpisode + 1, (st.sess a).facts.owner,
          if (st.sess a).up then Core.DeliverBound else Core.StartBound, 0⟩ with id := st.s.lastEffect + 1 }] := by
  unfold St.openDeliver
  simp only [hk, hb, ho, Bool.not_true, bne_self_eq_false, Bool.or_false, Bool.false_eq_true, ↓reduceIte]
  rfl

theorem taskReady_opens (st : St) (ev : TaskReady)
    (hnt : ∀ u ∈ st.s.tasks, u.agent ≠ ev.agent) (hsome : (st.session ev.agent).isSome)
    (hknown : (st.sess ev.agent).known = true) (hblocked : (st.sess ev.agent).facts.blocked = "")
    (hwait : (st.sess ev.agent).facts.waiting = false) (hent : ev.entry ≤ 0)
    (howe : ∀ o ∈ st.s.owed, o.kind = KindDeliver → o.subject ≠ deliverSubject ev.agent ev.task) :
    opens (st.taskReady ev).effects = opens st.effects ++
      [{ openEffect ⟨KindDeliver, deliverSubject ev.agent ev.task, st.s.lastEpisode + 1,
          (st.sess ev.agent).facts.owner,
          if (st.sess ev.agent).up then Core.DeliverBound else Core.StartBound, 0⟩ with
        id := st.s.lastEffect + 1 }] := by
  have hnone : st.taskOfID ev.agent ev.task = none := by
    unfold St.taskOfID
    rw [List.find?_eq_none]
    intro u hu h
    simp only [Bool.and_eq_true, beq_iff_eq] at h
    exact hnt u hu h.1
  have hens : st.ensureSession ev.agent = st := by
    unfold St.ensureSession; simp [hsome]
  have hnn : st.holdsNonNews ev.agent = false := by
    unfold St.holdsNonNews
    simp only [List.any_eq_false, Bool.and_eq_true, beq_iff_eq, not_and]
    intro u hu h; exact absurd h (hnt u hu)
  have hsup : st.s.tasks.filter (fun u => u.agent == ev.agent && u.phase == TaskQueued &&
      (u.newsOnly || (u.run == ev.run && u.role == ev.role && u.entry > 0 && u.entry < ev.entry))) = [] := by
    rw [List.filter_eq_nil_iff]
    intro u hu h
    simp only [Bool.and_eq_true, beq_iff_eq] at h
    exact hnt u hu h.1.1
  have hentb : (ev.entry > 0) = False := by
    apply propext; constructor
    · intro h; exact (Int64.lt_irrefl (Int64.lt_of_lt_of_le h hent)).elim
    · intro h; exact h.elim
  have howed : (st.owedOf KindDeliver (deliverSubject ev.agent ev.task)).isSome = false := by
    unfold St.owedOf
    simp only [Option.isSome_eq_false_iff, Option.isNone_iff_eq_none, List.find?_eq_none,
      Bool.and_eq_true, beq_iff_eq, not_and]
    intro o ho hk; exact howe o ho hk
  unfold St.taskReady
  simp only [hnone, Option.isSome_none, Bool.false_eq_true, ↓reduceIte, hens, hwait, hnn, hentb,
    decide_false, Bool.false_and, Bool.and_false, Bool.or_false, hsup, List.foldl_nil]
  refine Eq.trans (congrArg opens (openDeliver_effects _ _ _ ?_ ?_ ?_)) ?_
  · exact hknown
  · exact hblocked
  · exact howed
  · exact opens_append_open _ _ rfl

/-! ## A `notice_ready` opens its notice obligation first and nothing twice; a show carries -/

/-- A new notice that tells no obligation emits the Open of the next episode. -/
theorem addNotice_effects (st : St) (id to issue cause : String) (hn : st.noticeOf id = none) :
    (st.addNotice id to issue cause false).effects = st.effects ++
      [{ openEffect ⟨KindNotice, Core.deliveryNoticeSubject to id, st.s.lastEpisode + 1, to, Core.NoticeBound, 0⟩ with
        id := st.s.lastEffect + 1 }] := by
  unfold St.addNotice
  simp only [hn, Option.isSome_none, Bool.false_eq_true, ↓reduceIte]
  rfl

/-- A telling notice, or a notice the state holds, emits nothing. -/
theorem addNotice_quiet (st : St) (id to issue cause : String) (telling : Bool)
    (h : telling = true ∨ (st.noticeOf id).isSome = true) :
    (st.addNotice id to issue cause telling).effects = st.effects := by
  unfold St.addNotice
  rcases h with h | h
  · subst h
    split <;> rfl
  · simp [h]

/-- A report for a different attempt leaves the step under way unchanged: it emits no carriage. -/
theorem noticeShown_ignores_wrong_attempt (st : St) (ev : NoticeShown) (n : Notice)
    (h : st.noticeOf ev.notice = some n) (ha : n.attempt.n ≠ ev.attempt) :
    st.noticeShown ev = st := by
  unfold St.noticeShown
  simp [h, ha]

/-- A show of the sent attempt, by its recipient's launch, emits `notice_carried`. -/
theorem noticeShown_carries (st : St) (ev : NoticeShown) (n : Notice) (h : st.noticeOf ev.notice = some n)
    (hp : n.phase ≠ NoticeWaiting) (ha : n.attempt.n = ev.attempt) (hr : n.attempt.recipient = ev.agent)
    (hl : n.attempt.launch = ev.launch) :
    ∃ x ∈ (st.noticeShown ev).effects, x.kind = EffectNoticeCarried ∧
      x.noticeCarried.notice = n.id ∧ x.noticeCarried.agent = ev.agent ∧ x.noticeCarried.launch = ev.launch := by
  unfold St.noticeShown
  have hc : (n.phase == NoticeWaiting || n.attempt.n != ev.attempt || n.attempt.recipient != ev.agent ||
      n.attempt.launch != ev.launch) = false := by simp [hp, ha, hr, hl]
  simp only [h, hc, Bool.false_eq_true, ↓reduceIte]
  split <;> exact ⟨_, List.mem_append_right _ (List.mem_singleton_self _), rfl, rfl, rfl, rfl⟩

theorem apply_taskReady (st : St) (e : Event) (hk : e.kind = EventTaskReady) :
    st.apply e = st.taskReady e.taskReady := by
  unfold St.apply; simp [hk]

theorem apply_noticeReady (st : St) (e : Event) (hk : e.kind = EventNoticeReady) :
    st.apply e = st.addNotice e.noticeReady.notice e.noticeReady.to e.noticeReady.issue e.noticeReady.cause
      e.noticeReady.telling := by
  unfold St.apply; simp +decide [hk]

theorem apply_noticeShown (st : St) (e : Event) (hk : e.kind = EventNoticeShown) :
    st.apply e = st.noticeShown e.noticeShown := by
  unfold St.apply; simp +decide [hk]

/-- An extension whose allowed event is the default event cannot append a carried notice. -/
theorem Ext.carried_was_present {a b : St}
    (h : Ext (Allowed (default : State) (default : Event)) a b) (x : Effect)
    (hx : x ∈ b.effects) (hk : x.kind = EffectNoticeCarried) : x ∈ a.effects := by
  obtain ⟨new, he, hall, -⟩ := h
  rw [he] at hx
  rcases List.mem_append.1 hx with hx | hx
  · exact hx
  · have hkind := ((hall x hx).2.2.2.1 hk).1
    change ("" : String) = "notice_shown" at hkind
    contradiction

/-- Any effect newly appended by `noticeShown` comes from the selected, matching attempt. -/
theorem noticeShown_new_source (st : St) (ev : NoticeShown) (x : Effect)
    (hx : x ∈ (st.noticeShown ev).effects) (hnew : x ∉ st.effects) :
    ∃ n, st.noticeOf ev.notice = some n ∧ n.phase ≠ NoticeWaiting ∧
      n.attempt.n = ev.attempt ∧ n.attempt.recipient = ev.agent ∧ n.attempt.launch = ev.launch := by
  cases hn : st.noticeOf ev.notice with
  | none =>
    have heq : st.noticeShown ev = st := by simp [St.noticeShown, hn]
    rw [heq] at hx
    exact (hnew hx).elim
  | some n =>
    by_cases hp : n.phase = NoticeWaiting
    · have heq : st.noticeShown ev = st := by simp [St.noticeShown, hn, hp]
      rw [heq] at hx
      exact (hnew hx).elim
    by_cases ha : n.attempt.n = ev.attempt
    · by_cases hr : n.attempt.recipient = ev.agent
      · by_cases hl : n.attempt.launch = ev.launch
        · exact ⟨n, by simp, hp, ha, hr, hl⟩
        · have heq : st.noticeShown ev = st := by simp [St.noticeShown, hn, hl]
          rw [heq] at hx
          exact (hnew hx).elim
      · have heq : st.noticeShown ev = st := by simp [St.noticeShown, hn, hr]
        rw [heq] at hx
        exact (hnew hx).elim
    · have heq : st.noticeShown ev = st := by simp [St.noticeShown, hn, ha]
      rw [heq] at hx
      exact (hnew hx).elim

/-- Every public-step carriage comes from a notice held at the start and the exact shown attempt, and
names that notice's obligation. -/
theorem delivery_carried_matches_attempt : CarriedMatchesAttempt step := by
  intro l s e x hx hk
  have hc := ((step_new l s e).1 x hx).2.2.2.1 hk
  let initial : St := ⟨l, { s with now := max s.now e.at }, []⟩
  have hkeep := TrigKeeps.expire initial
  generalize hi : initial.expire = st1 at hkeep
  obtain ⟨st', hst, hpost⟩ : ∃ st' : St, step l s e = (st'.s, st'.effects) ∧
      Ext (Allowed (default : State) (default : Event)) (initial.expire.apply e) st' :=
    ⟨_, rfl, (St.dispatch_ext _).trans ((St.tellWork_ext _).trans (St.updateAlarm_ext _))⟩
  rw [hi] at hpost
  have hxrow : x ∈ (st1.apply e).effects := by
    apply hpost.carried_was_present x _ hk
    rw [hst] at hx
    exact hx
  have hprior : x ∉ st1.effects := by
    intro hx1
    have hexp : Ext (Allowed (default : State) (default : Event)) initial st1 := by
      rw [← hi]
      exact St.expire_ext _
    have := hexp.carried_was_present x hx1 hk
    simp [initial] at this
  rw [apply_noticeShown _ _ hc.1] at hxrow
  obtain ⟨n, hn, hp, ha, hr, hl⟩ := noticeShown_new_source st1 e.noticeShown x hxrow hprior
  obtain ⟨hk1, hn1, ha1, hl1, n0, hn0, hcn⟩ := hc
  refine ⟨hk1, ⟨n, ?_, hp, ha, hr, hl⟩, hn1, ha1, hl1, fun n' hn' => ?_⟩
  · simpa [St.noticeOf, hkeep.1, initial] using hn
  · rw [hn0] at hn'
    cases hn'
    exact hcn

/-! ## The theorems -/

theorem delivery_opens_at_trigger : OpensAtTrigger step := by
  intro l s e _
  obtain ⟨new, hstep, hnew⟩ := step_after_row l s e
  have hkeep := TrigKeeps.expire (⟨l, { s with now := max s.now e.at }, []⟩ : St)
  generalize St.expire (⟨l, { s with now := max s.now e.at }, []⟩ : St) = st1 at hstep hkeep
  obtain ⟨hn, ho, hl, he, hs, ht⟩ := hkeep
  have he0 : opens st1.effects = [] := he
  refine ⟨fun hk hnt howe hknown hblocked hwait hent => ?_, fun hk htell hnn => ?_, fun hk hcase => ?_⟩
  · have hsess := sessOf_eq_of_keys (st := st1) (hs e.taskReady.agent) hknown
    have hnt1 : ∀ u ∈ st1.s.tasks, u.agent ≠ e.taskReady.agent := fun u hu h => by
      obtain ⟨v, hv, hva⟩ := ht u hu
      exact hnt v hv (hva.trans h)
    have howe1 : ∀ o ∈ st1.s.owed, o.kind = KindDeliver →
        o.subject ≠ deliverSubject e.taskReady.agent e.taskReady.task := by
      rw [ho]; exact howe
    have hk1 : (st1.sess e.taskReady.agent).known = true := hsess.1.trans hknown
    have hb1 : (st1.sess e.taskReady.agent).facts.blocked = "" := by rw [hsess.2.1]; exact hblocked
    have hw1 : (st1.sess e.taskReady.agent).facts.waiting = false := by rw [hsess.2.1]; exact hwait
    rw [hstep, apply_taskReady _ _ hk, opens_append,
      taskReady_opens st1 _ hnt1 hsess.2.2.2 hk1 hb1 hw1 hent howe1, he0]
    simp only [List.nil_append, List.cons_append, List.head?_cons, Option.map_some]
    rw [hl, hsess.2.1, hsess.2.2.1]
    rfl
  · have hnone : st1.noticeOf e.noticeReady.notice = none := by
      unfold St.noticeOf
      rw [hn, List.find?_eq_none]
      intro n hm h
      exact hnn n hm (by simpa using h)
    rw [hstep, apply_noticeReady _ _ hk, htell, opens_append, addNotice_effects _ _ _ _ _ hnone,
      opens_append_open _ _ rfl, he0]
    simp only [List.nil_append, List.cons_append, List.head?_cons, Option.map_some]
    rw [hl]
    rfl
  · intro x hx hkx hkn
    rw [hstep] at hx
    rcases List.mem_append.1 hx with hx | hx
    · have hq : (st1.addNotice e.noticeReady.notice e.noticeReady.to e.noticeReady.issue e.noticeReady.cause
          e.noticeReady.telling).effects = st1.effects := by
        refine addNotice_quiet _ _ _ _ _ _ ?_
        rcases hcase with h | ⟨n, hm, hid⟩
        · exact Or.inl h
        · right
          unfold St.noticeOf
          rw [hn, List.find?_isSome]
          exact ⟨n, hm, by simp [hid]⟩
      rw [apply_noticeReady _ _ hk, hq] at hx
      have hop : x ∈ opens st1.effects := List.mem_filter.2 ⟨hx, by simpa using hkx⟩
      rw [he0] at hop
      exact absurd hop List.not_mem_nil
    · exact hnew x hx hkx hkn

theorem delivery_show_carries : ShowCarries step := by
  intro l s e _ hk n hfind hp ha hr hl
  obtain ⟨new, hstep, -⟩ := step_after_row l s e
  have hkeep := TrigKeeps.expire (⟨l, { s with now := max s.now e.at }, []⟩ : St)
  generalize St.expire (⟨l, { s with now := max s.now e.at }, []⟩ : St) = st1 at hstep hkeep
  have hnote : st1.noticeOf e.noticeShown.notice = some n := by
    unfold St.noticeOf; rw [hkeep.1]; exact hfind
  obtain ⟨x, hx, hxk, hxc⟩ := noticeShown_carries st1 _ n hnote hp ha hr hl
  have hxs : x ∈ (step l s e).2 := by
    rw [hstep, apply_noticeShown _ _ hk]
    exact List.mem_append_left _ hx
  obtain ⟨-, -, -, -, n0, hn0, hcn⟩ := ((step_new l s e).1 x hxs).2.2.2.1 hxk
  rw [hfind] at hn0
  cases hn0
  exact ⟨x, hxs, hxk, hxc.1, hxc.2.1, hxc.2.2, hcn⟩

/-- info: 'Delivery.delivery_opens_at_trigger' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms delivery_opens_at_trigger
/-- info: 'Delivery.delivery_show_carries' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms delivery_show_carries
/-- info: 'Delivery.delivery_carried_matches_attempt' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms delivery_carried_matches_attempt

end Delivery
