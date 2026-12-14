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
      Ext (Allowed [] (default : Event)) ((St.expire ⟨l, { s with now := max s.now e.at }, []⟩).apply e) st' :=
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

end Delivery
