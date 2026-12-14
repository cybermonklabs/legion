import Cores.Workflow.Proofs

/-!
# Contract C5 over the workflow core: an obligation opened once, closed at its outcome, mooted at its withdrawal

The workflow core's part of contract C5, four statements over `Workflow.step`, each for every state
and every event:

- (a) `open_once`: each triggering event emits `Open` once. Every `owe_task` or `owe_entry` effect is
  followed at once by one `Open` of kind `step` whose subject is the owed run's
  `<issue>/<task>/<place>/<role>/<entry>`, episode the owe effect's id, owner `s.owner` (the issue's
  architect), work limit `DeliverBound`, until 0. The `stop` of a task stops (a failed step with no
  step to return to) is followed at once by one `Open` of kind `notice`, subject `<issue>/<task>`,
  episode the stop's id, owner `s.owner`, work limit `NoticeBound`, until 0. No other `Open` is
  emitted: each `Open` follows its trigger at once. An applied retry emits nothing, and a report the
  step takes is an applied retry after it, so a report applied twice opens nothing the second time.
- (b) `close_only_at_outcome`: a `Close` is emitted only for an owed task in `s.owed`, with outcome
  `delivered` only on a delivered event naming its effect, and `advanced` only on a taken report of
  that task's run.
- (c) `moot_only_at_withdrawal`: a `Moot` is emitted only for an owed task in `s.owed`, by
  `task stopped` where the step stops that task, or by `entry superseded` where the step owes that
  task's place and role again.
- (d) `work_point_closes_nothing`: on a `work_point` event the step emits nothing, so no `Close` and
  no `Moot`, and changes nothing.

A report is taken (`Taken`) when it passes doc.go's rules 1 to 16 (`Judged` and not
`RefusedLater`), so rule 17 completes its row and closes its run's owed task.

Each statement is a `def` over a step function, so a planted fault refutes it:
`Faults/OpenTwice.lean`, `Faults/CloseEarly.lean`, `Faults/MootAnyBy.lean` and
`Faults/WorkPointCloses.lean`.

The proof shows that every effect list the step emits is `Good`: a concatenation of blocks (a
refusal, a notice, the closes of `closeOwed`, the owe and `Open` of `owe`, the moots and owe of
`enter`, the moots, `stop` and `Open` of a stop), each of which meets (a) to (c) on its own.
-/

namespace Workflow

-- One list of `simp` facts unfolds `report` along every path of a case; each path uses part of it.
set_option linter.unusedSimpArgs false

/-! ## The statements' words -/

/-- `r` passes doc.go's rules 1 to 16, so rule 17 takes it. -/
def Taken (s : State) (r : Report) : Prop := Judged s r ∧ ¬ RefusedLater s r

instance (s : State) (r : Report) : Decidable (Taken s r) := by unfold Taken; infer_instance

/-- `o` is the owed task of `r`'s run: the task, place, role and entry `r` reports for. -/
def runMatch (s : State) (r : Report) (o : Owed) : Bool :=
  o.task == (Case.task s r).id && o.place == Case.place s r && o.role == r.role &&
    o.entry == (Case.entry s r).entry

/--
The `Open` that must follow `f` at once: an `owe_task` or `owe_entry` effect opens a `step`
obligation on the owed run, and the `stop` of a task stops opens a `notice` obligation, each with the
trigger's id as its episode and the issue's architect `s.owner` as its owner.
-/
def expects (s : State) (f : Effect) : Option Core.Open :=
  if f.kind = EffectOweTask ∨ f.kind = EffectOweEntry then
    some { kind := ObligationStep, subject := subjectOf s.issue f.owe.task f.owe.place f.owe.role f.owe.entry,
           episode := f.id, owner := s.owner, workLimit := Core.DeliverBound, «until» := 0 }
  else if f.kind = EffectStop ∧ f.notice.kind = NoticeTaskStopped then
    some { kind := ObligationNotice, subject := s.issue ++ "/" ++ f.notice.task, episode := f.id,
           owner := s.owner, workLimit := Core.NoticeBound, «until» := 0 }
  else none

/--
A `Close` the contract allows: of an owed task in `s.owed`, outcome `delivered` on a delivered event
naming its effect, or `advanced` on a taken report of that task's run.
-/
def CloseOK (s : State) (e : Event) (f : Effect) : Prop :=
  ∃ o ∈ s.owed,
    f.close = { kind := ObligationStep, subject := subjectOf s.issue o.task o.place o.role o.entry,
                episode := o.effect, outcome := f.close.outcome } ∧
    (f.close.outcome = OutcomeDelivered ∧ e.kind = EventDelivered ∧ o.effect = e.effect ∨
     f.close.outcome = OutcomeAdvanced ∧ e.kind = EventReport ∧ Taken s e.report ∧ runMatch s e.report o = true)

/--
A `Moot` the contract allows: of an owed task in `s.owed`, by `task stopped` where the effects stop
that task, or by `entry superseded` where they owe its place and role's task again.
-/
def MootOK (s : State) (effs : List Effect) (f : Effect) : Prop :=
  ∃ o ∈ s.owed,
    f.moot = { kind := ObligationStep, subject := subjectOf s.issue o.task o.place o.role o.entry,
               episode := o.effect, by_ := f.moot.by_ } ∧
    (f.moot.by_ = MootTaskStopped ∧
       (∃ g ∈ effs, g.kind = EffectStop ∧ g.notice.kind = NoticeTaskStopped ∧ g.notice.task = o.task) ∨
     f.moot.by_ = MootEntrySuperseded ∧
       (∃ g ∈ effs, g.kind = EffectOweTask ∧ g.owe.task = o.task ∧ g.owe.place = o.place ∧
         g.owe.role = o.role))

/-! ## The statements -/

/-- C5 (a) over a step function. -/
def OpenOnce (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event),
    let effs := (stepFn s e).2
    (∀ (i : Nat) (hi : i < effs.length) (o : Core.Open), expects s effs[i] = some o →
      ∃ g, effs[i + 1]? = some g ∧ g.kind = EffectOpen ∧ g.open = o) ∧
    (∀ (i : Nat) (hi : i < effs.length), effs[i].kind = EffectOpen →
      ∃ (j : Nat) (hj : j < effs.length) (o : Core.Open), j + 1 = i ∧ expects s effs[j] = some o ∧
        effs[i].open = o) ∧
    (e.kind = EventReport → AppliedSame s e.report → effs = []) ∧
    (e.kind = EventReport → Taken s e.report → AppliedSame (stepFn s e).1 e.report)

/-- C5 (b) over a step function. -/
def CloseOnlyAtOutcome (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), ∀ f ∈ (stepFn s e).2, f.kind = EffectClose → CloseOK s e f

/-- C5 (c) over a step function. -/
def MootOnlyAtWithdrawal (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), ∀ f ∈ (stepFn s e).2, f.kind = EffectMoot → MootOK s (stepFn s e).2 f

/-- C5 (d) over a step function. -/
def WorkPointClosesNothing (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventWorkPoint → stepFn s e = (s, [])

/-! ## The proof -/

/-! ### Effect lists -/

/-- Each trigger is followed at once by the `Open` it expects, and each `Open` follows its trigger. -/
def Paired (s : State) : List Effect → Prop
  | [] => True
  | [f] => f.kind ≠ EffectOpen ∧ expects s f = none
  | f :: g :: rest =>
    f.kind ≠ EffectOpen ∧
      match expects s f with
      | some o => g.kind = EffectOpen ∧ g.open = o ∧ Paired s rest
      | none => Paired s (g :: rest)

theorem paired_cons_plain {s : State} {f : Effect} {l : List Effect} (hf : f.kind ≠ EffectOpen)
    (he : expects s f = none) (hl : Paired s l) : Paired s (f :: l) := by
  cases l with
  | nil => exact ⟨hf, he⟩
  | cons g rest => exact ⟨hf, by simp only [he]; exact hl⟩

theorem paired_pair {s : State} {f g : Effect} {o : Core.Open} {l : List Effect} (hf : f.kind ≠ EffectOpen)
    (he : expects s f = some o) (hg : g.kind = EffectOpen) (ho : g.open = o) (hl : Paired s l) :
    Paired s (f :: g :: l) := ⟨hf, by simp only [he]; exact ⟨hg, ho, hl⟩⟩

theorem paired_append (s : State) : ∀ (l1 l2 : List Effect), Paired s l1 → Paired s l2 → Paired s (l1 ++ l2)
  | [], _, _, h2 => h2
  | [_], _, ⟨hf, he⟩, h2 => paired_cons_plain hf he h2
  | f :: g :: rest, l2, ⟨hf, hm⟩, h2 => by
    cases he : expects s f with
    | none =>
      simp only [he] at hm
      exact paired_cons_plain hf he (paired_append s (g :: rest) l2 hm h2)
    | some o =>
      simp only [he] at hm
      obtain ⟨hg, ho, hr⟩ := hm
      exact paired_pair hf he hg ho (paired_append s rest l2 hr h2)

theorem expects_none {s : State} {f : Effect} (h1 : ¬ (f.kind = EffectOweTask ∨ f.kind = EffectOweEntry))
    (h2 : f.kind ≠ EffectStop) : expects s f = none := by
  unfold expects
  simp only [h1, h2, false_and, ↓reduceIte]

theorem expects_kind {s : State} {f : Effect} {k : EffectKind} (h : f.kind = k)
    (hk : ¬ (k = EffectOweTask ∨ k = EffectOweEntry) ∧ k ≠ EffectStop) : expects s f = none :=
  expects_none (by rw [h]; exact hk.1) (by rw [h]; exact hk.2)

theorem expects_open {s : State} {f : Effect} (h : f.kind = EffectOpen) : expects s f = none :=
  expects_kind h (by decide)

theorem paired_next (s : State) :
    ∀ (l : List Effect), Paired s l → ∀ (i : Nat) (hi : i < l.length) (o : Core.Open),
    expects s l[i] = some o → ∃ g, l[i + 1]? = some g ∧ g.kind = EffectOpen ∧ g.open = o
  | [], _, _, hi, _, _ => absurd hi (Nat.not_lt_zero _)
  | [f], ⟨_, he⟩, i, hi, o, h => by
    have : i = 0 := by simp at hi; omega
    subst this
    simp only [List.getElem_cons_zero] at h
    rw [he] at h
    cases h
  | f :: g :: rest, ⟨hf, hm⟩, i, hi, o, h => by
    cases he : expects s f with
    | none =>
      simp only [he] at hm
      match i, hi, h with
      | 0, _, h =>
        simp only [List.getElem_cons_zero] at h
        rw [he] at h
        cases h
      | k + 1, hi, h =>
        simp only [List.getElem_cons_succ] at h
        obtain ⟨g', hg', h'⟩ := paired_next s (g :: rest) hm k (by simpa using hi) o h
        exact ⟨g', by simpa using hg', h'⟩
    | some o' =>
      simp only [he] at hm
      obtain ⟨hg, ho, hr⟩ := hm
      match i, hi, h with
      | 0, _, h =>
        simp only [List.getElem_cons_zero] at h
        rw [he] at h
        cases h
        exact ⟨g, rfl, hg, ho⟩
      | 1, _, h =>
        simp only [List.getElem_cons_succ, List.getElem_cons_zero] at h
        rw [expects_open hg] at h
        cases h
      | k + 2, hi, h =>
        simp only [List.getElem_cons_succ] at h
        obtain ⟨g', hg', h'⟩ := paired_next s rest hr k (by simp at hi; omega) o h
        exact ⟨g', by simpa using hg', h'⟩

theorem paired_prev (s : State) : ∀ (l : List Effect), Paired s l → ∀ (i : Nat) (hi : i < l.length),
    l[i].kind = EffectOpen →
      ∃ (j : Nat) (hj : j < l.length) (o : Core.Open), j + 1 = i ∧ expects s l[j] = some o ∧ l[i].open = o
  | [], _, _, hi, _ => absurd hi (Nat.not_lt_zero _)
  | [f], ⟨hf, _⟩, i, hi, h => by
    have : i = 0 := by simp at hi; omega
    subst this
    exact absurd h hf
  | f :: g :: rest, ⟨hf, hm⟩, i, hi, h => by
    cases he : expects s f with
    | none =>
      simp only [he] at hm
      match i, hi, h with
      | 0, _, h => exact absurd h hf
      | k + 1, hi, h =>
        obtain ⟨j, hj, o, hjk, hje, hjo⟩ := paired_prev s (g :: rest) hm k (by simpa using hi) h
        exact ⟨j + 1, by simp at hj ⊢; omega, o, by omega, by simpa using hje, by simpa using hjo⟩
    | some o' =>
      simp only [he] at hm
      obtain ⟨hg, ho, hr⟩ := hm
      match i, hi, h with
      | 0, _, h => exact absurd h hf
      | 1, _, _ => exact ⟨0, by simp, o', rfl, he, ho⟩
      | k + 2, hi, h =>
        obtain ⟨j, hj, o, hjk, hje, hjo⟩ := paired_prev s rest hr k (by simp at hi; omega) h
        exact ⟨j + 2, by simp; omega, o, by omega, by simpa using hje, by simpa using hjo⟩

/-- The effects a step emits, checked against C5 (a) to (c) for the state and event before it. -/
def Good (s : State) (e : Event) (effs : List Effect) : Prop :=
  Paired s effs ∧ (∀ f ∈ effs, f.kind = EffectClose → CloseOK s e f) ∧
    (∀ f ∈ effs, f.kind = EffectMoot → MootOK s effs f)

theorem MootOK.mono {s : State} {l l' : List Effect} {f : Effect} (hs : ∀ g ∈ l, g ∈ l') (h : MootOK s l f) :
    MootOK s l' f := by
  obtain ⟨o, ho, hf, h⟩ := h
  exact ⟨o, ho, hf,
    h.imp (fun ⟨hb, g, hg, hk⟩ => ⟨hb, g, hs g hg, hk⟩) (fun ⟨hb, g, hg, hk⟩ => ⟨hb, g, hs g hg, hk⟩)⟩

theorem good_nil {s : State} {e : Event} : Good s e [] := ⟨trivial, by simp, by simp⟩

theorem good_append {s : State} {e : Event} {l1 l2 : List Effect} (h1 : Good s e l1) (h2 : Good s e l2) :
    Good s e (l1 ++ l2) := by
  refine ⟨paired_append s _ _ h1.1 h2.1, ?_, ?_⟩
  · intro f hf hk
    rcases List.mem_append.mp hf with hf | hf
    · exact h1.2.1 f hf hk
    · exact h2.2.1 f hf hk
  · intro f hf hk
    rcases List.mem_append.mp hf with hf | hf
    · exact (h1.2.2 f hf hk).mono fun g hg => List.mem_append_left _ hg
    · exact (h2.2.2 f hf hk).mono fun g hg => List.mem_append_right _ hg

/-- An effect that is no trigger, no `Open`, no `Close` and no `Moot`. -/
def Plain (s : State) (f : Effect) : Prop :=
  f.kind ≠ EffectOpen ∧ f.kind ≠ EffectClose ∧ f.kind ≠ EffectMoot ∧ expects s f = none

theorem good_plain {s : State} {e : Event} {f : Effect} (h : Plain s f) : Good s e [f] :=
  ⟨⟨h.1, h.2.2.2⟩, by simp [h.2.1], by simp [h.2.2.1]⟩

theorem plain_refuse {s : State} {f : Effect} (h : f.kind = EffectRefuse) : Plain s f :=
  ⟨by rw [h]; decide, by rw [h]; decide, by rw [h]; decide, expects_kind h (by decide)⟩

theorem plain_notice {s : State} {f : Effect} (h : f.kind = EffectNotice) : Plain s f :=
  ⟨by rw [h]; decide, by rw [h]; decide, by rw [h]; decide, expects_kind h (by decide)⟩

theorem plain_late {s : State} {f : Effect} (h : LateStop s f) : Plain s f := by
  obtain ⟨hk, hn, -⟩ := h
  refine ⟨by rw [hk]; decide, by rw [hk]; decide, by rw [hk]; decide, ?_⟩
  unfold expects
  simp only [hk, hn, show ¬ (EffectStop = EffectOweTask ∨ EffectStop = EffectOweEntry) by decide,
    show NoticeLateReport ≠ NoticeTaskStopped by decide, and_false, ↓reduceIte]

theorem paired_of_closes {s : State} :
    ∀ {l : List Effect}, (∀ f ∈ l, f.kind = EffectClose ∨ f.kind = EffectMoot) →
    Paired s l
  | [], _ => trivial
  | f :: l, h => by
    have hk := h f List.mem_cons_self
    have hne : f.kind ≠ EffectOpen := by rcases hk with hk | hk <;> rw [hk] <;> decide
    have he : expects s f = none := by rcases hk with hk | hk <;> exact expects_kind hk (by decide)
    exact paired_cons_plain hne he (paired_of_closes fun g hg => h g (List.mem_cons_of_mem _ hg))

/-- The closes of `closeOwed`, each of an owed task in `s.owed` its event allows to close. -/
theorem good_closes {s : State} {e : Event} {outcome : String} {m : Owed → Bool} {l : List Owed}
    (L : Core.EffectID)
    (hl : ∀ o ∈ l, m o = true → o ∈ s.owed ∧
      (outcome = OutcomeDelivered ∧ e.kind = EventDelivered ∧ o.effect = e.effect ∨
       outcome = OutcomeAdvanced ∧ e.kind = EventReport ∧ Taken s e.report ∧ runMatch s e.report o = true)) :
    Good s e (emitted (closeOf s.issue outcome) L (l.filter m)) := by
  refine ⟨paired_of_closes fun f hf => Or.inl (mem_emitted_close hf), ?_, ?_⟩
  · intro f hf _
    obtain ⟨o, ho, hfo⟩ := mem_emitted hf
    obtain ⟨hol, hm⟩ := List.mem_filter.mp ho
    obtain ⟨hown, hc⟩ := hl o hol hm
    have hfc : f.close = (closeOf s.issue outcome o).close := by rw [hfo]
    refine ⟨o, hown, by rw [hfc]; rfl, ?_⟩
    rw [hfc]
    exact hc
  · intro f hf hk
    exact absurd ((mem_emitted_close hf).symm.trans hk) (by decide)

/-- The owe and the `Open` of `owe`. -/
theorem good_owed {s s' : State} {e : Event} {k : EffectKind} (h1 : s'.issue = s.issue) (h2 : s'.owner = s.owner)
    (hk : k = EffectOweTask ∨ k = EffectOweEntry) (id : Core.EffectID) (o : Owe) :
    Good s e (owedEffects s' k id o) := by
  have hne : k ≠ EffectOpen := by rcases hk with rfl | rfl <;> decide
  have hc : k ≠ EffectClose := by rcases hk with rfl | rfl <;> decide
  have hmo : k ≠ EffectMoot := by rcases hk with rfl | rfl <;> decide
  refine ⟨paired_pair hne (o := ?_) ?_ rfl ?_ trivial, ?_, ?_⟩
  · exact { kind := ObligationStep, subject := subjectOf s.issue o.task o.place o.role o.entry,
            episode := id, owner := s.owner, workLimit := Core.DeliverBound, «until» := 0 }
  · simp only [expects, hk, ↓reduceIte]
  · simp only [owedEffects, h1, h2]
  · intro f hf hfk
    simp only [owedEffects, List.mem_cons, List.mem_nil_iff, or_false] at hf
    rcases hf with rfl | rfl
    · exact absurd hfk hc
    · exact absurd hfk (show EffectOpen ≠ EffectClose by decide)
  · intro f hf hfk
    simp only [owedEffects, List.mem_cons, List.mem_nil_iff, or_false] at hf
    rcases hf with rfl | rfl
    · exact absurd hfk hmo
    · exact absurd hfk (show EffectOpen ≠ EffectMoot by decide)


/-- The moots of `enter` and its owe: each withdrawn task is owed again at its place and role. -/
theorem good_enter_block {s s' : State} {e : Event} {issue : String} {m : Owed → Bool} (hi : issue = s.issue)
    (h1 : s'.issue = s.issue) (h2 : s'.owner = s.owner) {l : List Owed} (hl : ∀ o ∈ l, o ∈ s.owed)
    (L id : Core.EffectID) (ow : Owe)
    (hm : ∀ o, m o = true → o.task = ow.task ∧ o.place = ow.place ∧ o.role = ow.role) :
    Good s e (emitted (mootOf issue MootEntrySuperseded) L (l.filter m) ++ owedEffects s' EffectOweTask id ow) := by
  subst hi
  have hown := good_owed (e := e) h1 h2 (Or.inl rfl) id ow
  refine ⟨paired_append _ _ _ (paired_of_closes fun f hf => Or.inr (mem_emitted_moot hf).1) hown.1, ?_, ?_⟩
  · intro f hf hk
    rcases List.mem_append.mp hf with hf | hf
    · exact absurd ((mem_emitted_moot hf).1.symm.trans hk) (by decide)
    · exact hown.2.1 f hf hk
  · intro f hf hk
    rcases List.mem_append.mp hf with hf | hf
    · obtain ⟨o, ho, hfo⟩ := mem_emitted hf
      obtain ⟨hol, hmo⟩ := List.mem_filter.mp ho
      have hfm : f.moot = (mootOf s.issue MootEntrySuperseded o).moot := by rw [hfo]
      obtain ⟨ht, hp, hr⟩ := hm o hmo
      refine ⟨o, hl o hol, by rw [hfm]; rfl, Or.inr ⟨by rw [hfm]; rfl, ?_⟩⟩
      exact ⟨{ (default : Effect) with id, kind := EffectOweTask, owe := ow },
        List.mem_append_right _ List.mem_cons_self, rfl, ht.symm, hp.symm, hr.symm⟩
    · simp only [owedEffects, List.mem_cons, List.mem_nil_iff, or_false] at hf
      rcases hf with rfl | rfl
      · exact absurd hk (show EffectOweTask ≠ EffectMoot by decide)
      · exact absurd hk (show EffectOpen ≠ EffectMoot by decide)

/-- The moots of a stop, its `stop` and the `Open` of its notice. -/
theorem good_stop_block {s : State} {e : Event} {issue issue' owner : String} {m : Owed → Bool}
    (hi : issue = s.issue) (hi' : issue' = s.issue) (ho : owner = s.owner) {l : List Owed}
    (hl : ∀ o ∈ l, o ∈ s.owed) (L : Core.EffectID) (T : String) (hm : ∀ o, m o = true → o.task = T)
    (stopE openE : Effect)
    (hs : stopE.kind = EffectStop ∧ stopE.notice.kind = NoticeTaskStopped ∧ stopE.notice.task = T)
    (hop : openE.kind = EffectOpen ∧
      openE.open = { kind := ObligationNotice, subject := issue' ++ "/" ++ T, episode := stopE.id,
                     owner := owner, workLimit := Core.NoticeBound, «until» := 0 }) :
    Good s e (emitted (mootOf issue MootTaskStopped) L (l.filter m) ++ [stopE, openE]) := by
  subst hi hi' ho
  have hse : expects s stopE =
      some { kind := ObligationNotice, subject := s.issue ++ "/" ++ T, episode := stopE.id,
             owner := s.owner, workLimit := Core.NoticeBound, «until» := 0 } := by
    unfold expects
    simp only [hs.1, hs.2.1, hs.2.2, show ¬ (EffectStop = EffectOweTask ∨ EffectStop = EffectOweEntry) by decide,
      and_self, ↓reduceIte]
  have hsne : stopE.kind ≠ EffectOpen := by rw [hs.1]; decide
  refine ⟨paired_append _ _ _ (paired_of_closes fun f hf => Or.inr (mem_emitted_moot hf).1)
    (paired_pair hsne hse hop.1 hop.2 trivial), ?_, ?_⟩
  · intro f hf hk
    rcases List.mem_append.mp hf with hf | hf
    · exact absurd ((mem_emitted_moot hf).1.symm.trans hk) (by decide)
    · simp only [List.mem_cons, List.mem_nil_iff, or_false] at hf
      rcases hf with rfl | rfl
      · exact absurd (hs.1.symm.trans hk) (by decide)
      · exact absurd (hop.1.symm.trans hk) (by decide)
  · intro f hf hk
    rcases List.mem_append.mp hf with hf | hf
    · obtain ⟨o, ho, hfo⟩ := mem_emitted hf
      obtain ⟨hol, hmo⟩ := List.mem_filter.mp ho
      have hfm : f.moot = (mootOf s.issue MootTaskStopped o).moot := by rw [hfo]
      refine ⟨o, hl o hol, by rw [hfm]; rfl, Or.inl ⟨by rw [hfm]; rfl, ?_⟩⟩
      exact ⟨stopE, List.mem_append_right _ List.mem_cons_self, hs.1, hs.2.1, hs.2.2.trans (hm o hmo).symm⟩
    · simp only [List.mem_cons, List.mem_nil_iff, or_false] at hf
      rcases hf with rfl | rfl
      · exact absurd (hs.1.symm.trans hk) (by decide)
      · exact absurd (hop.1.symm.trans hk) (by decide)

/-- What a stepping keeps of the state its step began from. -/
structure Keeps (s : State) (st : Stepping) : Prop where
  issue : st.s.issue = s.issue
  owner : st.s.owner = s.owner
  owed : ∀ o ∈ st.s.owed, o ∈ s.owed

theorem enter_good {s : State} {e : Event} {st : Stepping} (hk : Keeps s st) (hg : Good s e st.effects)
    (T : Task) (mb : Bool) (c : Handoff) :
    Good s e (enter st T mb c).effects ∧ (enter st T mb c).s.applied = st.s.applied := by
  by_cases hacc : ((stepAt T T.«at»).1.phase == Accepting) = true
  · rw [enter_accepting _ _ _ _ hacc]
    exact ⟨hg, rfl⟩
  · have hacc' : ((stepAt T T.«at»).1.phase == Accepting) = false := Bool.eq_false_iff.mpr hacc
    unfold enter
    simp only [hacc', Bool.false_eq_true, ↓reduceIte]
    split
    · rw [Id.run_pure, mootOwed_eq, owe_eq]
      refine ⟨?_, rfl⟩
      rw [List.append_assoc]
      refine good_append hg (good_enter_block ?_ ?_ ?_ ?_ _ _ _ ?_)
      · exact hk.issue
      · exact hk.issue
      · exact hk.owner
      · exact hk.owed
      · intro o h
        simp only [Bool.and_eq_true, beq_iff_eq] at h
        exact ⟨h.1.1, h.1.2, h.2⟩
    · rw [Id.run_pure, mootOwed_eq, owe_eq]
      refine ⟨?_, rfl⟩
      rw [List.append_assoc]
      refine good_append hg (good_enter_block ?_ ?_ ?_ ?_ _ _ _ ?_)
      · exact hk.issue
      · exact hk.issue
      · exact hk.owner
      · exact hk.owed
      · intro o h
        simp only [Bool.and_eq_true, beq_iff_eq] at h
        exact ⟨h.1.1, h.1.2, h.2⟩

theorem moveOn_good {s : State} {e : Event} {st : Stepping} (hk : Keeps s st) (hg : Good s e st.effects)
    (ti : Nat) (c : Handoff) (n : Notice) :
    Good s e (moveOn st ti c n).effects ∧ (moveOn st ti c n).s.applied = st.s.applied := by
  by_cases h : (st.s.tasks.getD ti default).«at» + 1 > Int64.ofNat (st.s.tasks.getD ti default).line.length
  · rw [moveOn_done _ _ _ _ h]
    exact ⟨good_append hg (good_plain (plain_notice rfl)), rfl⟩
  · rw [moveOn_next _ _ _ _ rfl h]
    simp only [emit_eq]
    refine ⟨good_append (enter_good ?_ ?_ _ _ _).1 (good_plain (plain_notice rfl)),
      (enter_good (s := s) (e := e) ?_ ?_ _ _ _).2⟩
    · exact ⟨hk.issue, hk.owner, hk.owed⟩
    · exact hg
    · exact ⟨hk.issue, hk.owner, hk.owed⟩
    · exact hg

theorem returnWork_good {s : State} {e : Event} {st : Stepping} (hk : Keeps s st) (hg : Good s e st.effects)
    (ti : Nat) (rt : Int64) (c : Handoff) (n : Notice) :
    Good s e (returnWork st ti rt c n).effects ∧ (returnWork st ti rt c n).s.applied = st.s.applied := by
  by_cases h : (if rt == 0 then returnTarget (st.s.tasks.getD ti default) else rt) = 0
  · rw [returnWork_stop _ _ _ _ _ h]
    simp only [mootOwed_eq, emit_eq]
    refine ⟨?_, by first | rfl | trivial⟩
    rw [List.append_assoc, List.append_assoc, List.singleton_append]
    refine good_append hg (good_stop_block ?_ ?_ ?_ ?_ _ _ ?_ _ _ ⟨rfl, rfl, rfl⟩ ⟨rfl, rfl⟩)
    · exact hk.issue
    · exact hk.issue
    · exact hk.owner
    · exact hk.owed
    · intro o h
      exact beq_iff_eq.mp h
  · rw [returnWork_back _ _ _ _ _ h rfl]
    simp only [emit_eq]
    refine ⟨good_append (enter_good ?_ ?_ _ _ _).1 (good_plain (plain_notice rfl)),
      (enter_good (s := s) (e := e) ?_ ?_ _ _ _).2⟩
    · exact ⟨hk.issue, hk.owner, hk.owed⟩
    · exact hg
    · exact ⟨hk.issue, hk.owner, hk.owed⟩
    · exact hg

/-- The step once rule 17 took `r` with the completed row `row`. -/
def takenWith (s : State) (t : Core.Time) (r : Report) (row : Row) : Stepping :=
  closeOwed { s := { s with applied := putApplied s.applied { key := r.key, report := r.body },
                            rows := putRow s.rows row, movedAt := t }, effects := [] }
    (runMatch s r) OutcomeAdvanced

/-- What rule 17 does after the take: nothing more, the merger's flag down, a move on, a return, or a notice. -/
def Finishes (s : State) (t : Core.Time) (r : Report) (out : State × List Effect) : Prop :=
  ∃ row, let st := takenWith s t r row
    out = (st.s, st.effects) ∨ out = ({ st.s with mergerOwed := false }, st.effects) ∨
    (∃ c n, out = ((moveOn st (Case.index s r) c n).s, (moveOn st (Case.index s r) c n).effects)) ∨
    (∃ rt c n, out = ((returnWork st (Case.index s r) rt c n).s, (returnWork st (Case.index s r) rt c n).effects)) ∨
    (∃ nt, out = ((emit st { (default : Effect) with kind := EffectNotice, notice := nt }).2.s,
                  (emit st { (default : Effect) with kind := EffectNotice, notice := nt }).2.effects))

theorem finishes_ite {s : State} {t : Core.Time} {r : Report} {p : Prop} [Decidable p]
    {a b : Id (State × List Effect)} (ha : Finishes s t r a.run) (hb : Finishes s t r b.run) :
    Finishes s t r (if p then a else b).run := by
  split
  · exact ha
  · exact hb

theorem RefusedLater.left_bools {s : State} {r : Report} (h : ¬ RefusedLater s r) (hc : ¬ Current s r) :
    leftItsPhase s (Case.task s r) (Case.row s r) (Case.entry s r) r = true ∧ s.lingers = false ∧
    (r.returnTo > 0 →
      (returnRefusal s.issue (Case.task s r) (stepOfRole (Case.task s r) r.role) (Case.reported s r) r.returnTo
        != "") = false) ∧
    decide (r.failedTasks.length > 0) = false ∧
    ((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role &&
      r.body == "") = false ∧
    (!((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role) &&
      r.body != "") = false ∧
    (r.rating != 0) = false := by
  simp only [RefusedLater, not_or] at h
  obtain ⟨hA, hl, hLt, hrt, hft, hb, hrat⟩ := h
  have hlf : Left s r := Classical.byContradiction fun hlf => hA ⟨hc, hlf, hLt⟩
  have hsite : site s r = stepOfRole (Case.task s r) r.role := by simp only [site, hc, ↓reduceIte]
  refine ⟨hlf, by simpa only [Bool.not_eq_true] using hl, ?_, ?_, ?_, ?_, ?_⟩
  · intro hpos
    simp only [ReturnRefused, hsite, not_and, Decidable.not_not] at hrt
    simp only [hrt hpos, bne_self_eq_false]
  · simp only [decide_eq_false_iff_not, Nat.not_lt, Nat.le_zero, List.length_eq_zero_iff]
    exact Classical.byContradiction fun hn => hft ⟨hn, fun h' => hc h'.1⟩
  · simp only [Bool.and_eq_false_iff, bne_eq_false_iff_eq, beq_eq_false_iff_ne]
    by_cases ht : Takes s r
    · exact Or.inr fun hbody => hb (Or.inl ⟨ht, hbody⟩)
    · simp only [Takes, not_and] at ht
      by_cases h1 : (handoffOf (Case.reported s r)).fst = ""
      · exact Or.inl (Or.inl h1)
      · exact Or.inl (Or.inr (ht h1))
  · simp only [Bool.and_eq_false_iff, Bool.not_eq_false', Bool.and_eq_true, bne_iff_ne, beq_iff_eq,
      bne_eq_false_iff_eq]
    by_cases ht : Takes s r
    · exact Or.inl ht
    · exact Or.inr (Classical.byContradiction fun hbody => hb (Or.inr ⟨ht, hbody⟩))
  · simp only [bne_eq_false_iff_eq]
    exact Classical.byContradiction fun h0 => hrat (Or.inr ⟨fun h => hc h.1, h0⟩)

theorem fin_plain {s : State} {t : Core.Time} {r : Report} (st : Stepping) (row : Row)
    (h : st = takenWith s t r row) : Finishes s t r (st.s, st.effects) := ⟨row, by subst h; exact Or.inl rfl⟩

theorem fin_merger {s : State} {t : Core.Time} {r : Report} (st : Stepping) (row : Row)
    (h : st = takenWith s t r row) : Finishes s t r ({ st.s with mergerOwed := false }, st.effects) :=
  ⟨row, by subst h; exact Or.inr (Or.inl rfl)⟩

theorem fin_move {s : State} {t : Core.Time} {r : Report} {c : Handoff} {n : Notice} (st : Stepping) (row : Row)
    (h : st = takenWith s t r row) :
    Finishes s t r ((moveOn st (Case.index s r) c n).s, (moveOn st (Case.index s r) c n).effects) :=
  ⟨row, by subst h; exact Or.inr (Or.inr (Or.inl ⟨c, n, rfl⟩))⟩

theorem fin_return {s : State} {t : Core.Time} {r : Report} {rt : Int64} {c : Handoff} {n : Notice} (st : Stepping)
    (row : Row) (h : st = takenWith s t r row) :
    Finishes s t r ((returnWork st (Case.index s r) rt c n).s, (returnWork st (Case.index s r) rt c n).effects) :=
  ⟨row, by subst h; exact Or.inr (Or.inr (Or.inr (Or.inl ⟨rt, c, n, rfl⟩)))⟩

theorem fin_notice {s : State} {t : Core.Time} {r : Report} {nt : Notice} (st : Stepping) (row : Row)
    (h : st = takenWith s t r row) :
    Finishes s t r ((emit st { (default : Effect) with kind := EffectNotice, notice := nt }).2.s,
      (emit st { (default : Effect) with kind := EffectNotice, notice := nt }).2.effects) :=
  ⟨row, by subst h; exact Or.inr (Or.inr (Or.inr (Or.inr ⟨nt, rfl⟩)))⟩

theorem report_taken {s : State} {t : Core.Time} {r : Report} (h : Taken s r) : Finishes s t r (report s t r) := by
  obtain ⟨hJ, hR⟩ := h
  obtain ⟨f1, f2, f3, f4, f5, f6, f7⟩ := hJ.1.1.bools
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  by_cases hC : Current s r
  · have fc := hC.bool
    obtain ⟨g1, g2, g3, g4, g5, g6, g7⟩ := RefusedLater.current_bools hR hC
    simp only [report, Bool.false_eq_true, ↓reduceIte, Bool.not_true, Bool.not_false, Bool.true_and,
      Bool.and_true, Bool.false_and, Bool.and_false, Bool.true_or, Bool.or_true, Bool.false_or, Bool.or_false,
      Bool.and_self, bne_self_eq_false, Id.run_pure, f1, f2, f3, f4, f5, f6, f7, fc, g1, g3, g4, g5, g6, g7]
    rw [ite_worker fw1 fw2, ite_entry hJ.entry_bools, ite_return g2]
    repeat' (with_reducible apply finishes_ite)
    all_goals simp only [Id.run_pure]
    all_goals first
      | (with_reducible apply fin_move); rfl
      | (with_reducible apply fin_return); rfl
      | (with_reducible apply fin_notice); rfl
      | (with_reducible apply fin_merger); rfl
      | (with_reducible apply fin_plain); rfl
  · obtain ⟨hlf, hl, hw, hft, hb1, hb2, h0⟩ := RefusedLater.left_bools hR hC
    simp only [report, Bool.false_eq_true, ↓reduceIte, Bool.not_true, Bool.not_false, Bool.true_and,
      Bool.and_true, Bool.false_and, Bool.and_false, Bool.true_or, Bool.or_true, Bool.false_or, Bool.or_false,
      Bool.and_self, bne_self_eq_false, Id.run_pure, f1, f2, f3, f4, f5, f6, f7, current_false hC, hlf, hl,
      hft, hb1, hb2, h0]
    rw [ite_worker fw1 fw2, ite_entry hJ.entry_bools, ite_return hw]
    repeat' (with_reducible apply finishes_ite)
    all_goals simp only [Id.run_pure]
    all_goals first
      | (with_reducible apply fin_move); rfl
      | (with_reducible apply fin_return); rfl
      | (with_reducible apply fin_notice); rfl
      | (with_reducible apply fin_merger); rfl
      | (with_reducible apply fin_plain); rfl


/-! ### Every report falls in one case -/

theorem report_cases (s : State) (r : Report) :
    AppliedSame s r ∨ ChangedRetry s r ∨ StaleAttempt s r ∨ AnotherAuthor s r ∨ StaleEntryAhead s r ∨
      StaleEntryBehind s r ∨ Invalid s r ∨ Taken s r := by
  by_cases hA : (appliedOf s.applied r.key).2 = true
  · by_cases hb : (appliedOf s.applied r.key).1.report = r.body
    · exact Or.inl ⟨hA, hb⟩
    · exact Or.inr (Or.inl (Or.inl ⟨hA, hb⟩))
  have hA' : (appliedOf s.applied r.key).2 = false := Bool.eq_false_iff.mpr hA
  by_cases hk : r.write = WriteKeyReused
  · exact Or.inr (Or.inl (Or.inr ⟨hA', hk⟩))
  by_cases hf : r.write = WriteFailed
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl (Or.inl ⟨hA', hk, hf⟩)))))))
  have hF : Fresh s r := ⟨hA', hk, hf⟩
  by_cases hg : r.serving ≠ s.generation ∨ r.generation ≠ s.generation
  · exact Or.inr (Or.inr (Or.inl ⟨hF, hg⟩))
  have hg1 : r.serving = s.generation := Classical.byContradiction fun h => hg (Or.inl h)
  have hg2 : r.generation = s.generation := Classical.byContradiction fun h => hg (Or.inr h)
  by_cases hx : r.role = Architect ∨ (taskIndex s.tasks r.task).2 = false ∨ (Case.task s r).state = TaskPassed
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl (Or.inr (Or.inl ⟨hF, hg1, hg2, hx⟩))))))))
  have hO : OfTask s r :=
    ⟨hF, hg1, hg2, fun h => hx (Or.inl h), Classical.byContradiction fun h => hx (Or.inr (Or.inl
      (Bool.eq_false_iff.mpr h))), fun h => hx (Or.inr (Or.inr h))⟩
  by_cases hw : Case.worker s r ≠ "" ∧ r.claim ≠ "" ∧ r.claim ≠ Case.worker s r
  · exact Or.inr (Or.inr (Or.inr (Or.inl ⟨hO, hw⟩)))
  have hW : OfTheWorker s r := ⟨hO, by
    by_cases h1 : Case.worker s r = ""
    · exact Or.inl h1
    by_cases h2 : r.claim = ""
    · exact Or.inr (Or.inl h2)
    exact Or.inr (Or.inr (Classical.byContradiction fun h3 => hw ⟨h1, h2, h3⟩))⟩
  by_cases h5a : StaleEntryAhead s r
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl h5a))))
  by_cases h5b : StaleEntryBehind s r
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl h5b)))))
  by_cases hRL : RefusedLater s r
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl (Or.inr (Or.inr ⟨⟨hW, h5a, h5b⟩, hRL⟩))))))))
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr ⟨⟨hW, h5a, h5b⟩, hRL⟩))))))

/-! ### The effects of one report -/

theorem good_refuse {s : State} {e : Event} (st : Stepping) (hg : Good s e st.effects) (status : Int64)
    (code words : String) : Good s e (refuse st status code words).2 := by
  rw [refuse_eq]
  exact good_append hg (good_plain (plain_refuse rfl))

theorem takenWith_eq (s : State) (t : Core.Time) (r : Report) (row : Row) :
    (takenWith s t r row).effects =
      emitted (closeOf s.issue OutcomeAdvanced) s.lastEffect (s.owed.filter (runMatch s r)) ∧
    Keeps s (takenWith s t r row) ∧
    (takenWith s t r row).s.applied = putApplied s.applied { key := r.key, report := r.body } := by
  unfold takenWith
  rw [closeOwed_eq]
  exact ⟨rfl, ⟨rfl, rfl, fun o ho => (List.mem_filter.mp ho).1⟩, rfl⟩

theorem good_taken {s : State} {t : Core.Time} {e : Event} (h : Taken s e.report) (he : e.kind = EventReport)
    (row : Row) : Good s e (takenWith s t e.report row).effects := by
  rw [(takenWith_eq s t e.report row).1]
  exact good_closes _ fun o ho hm => ⟨ho, Or.inr ⟨rfl, he, h, hm⟩⟩

theorem finishes_good {s : State} {t : Core.Time} {e : Event} {out : State × List Effect} (h : Taken s e.report)
    (he : e.kind = EventReport) (hf : Finishes s t e.report out) :
    Good s e out.2 ∧ out.1.applied = putApplied s.applied { key := e.report.key, report := e.report.body } := by
  obtain ⟨row, hf⟩ := hf
  obtain ⟨-, hk, ha⟩ := takenWith_eq s t e.report row
  have hg := good_taken (t := t) h he row
  rcases hf with rfl | rfl | ⟨c, n, rfl⟩ | ⟨rt, c, n, rfl⟩ | ⟨nt, rfl⟩
  · exact ⟨hg, ha⟩
  · exact ⟨hg, ha⟩
  · obtain ⟨h1, h2⟩ := moveOn_good hk hg (Case.index s e.report) c n
    exact ⟨h1, h2.trans ha⟩
  · obtain ⟨h1, h2⟩ := returnWork_good hk hg (Case.index s e.report) rt c n
    exact ⟨h1, h2.trans ha⟩
  · simp only [emit_eq]
    exact ⟨good_append hg (good_plain (plain_notice rfl)), ha⟩

theorem report_good (s : State) (e : Event) (he : e.kind = EventReport) :
    Good s e (report s e.«at» e.report).2 := by
  rcases report_cases s e.report with h | h | h | h | h | h | h | h
  · rw [report_appliedSame h]
    exact good_nil
  · rw [report_changedRetry h]
    exact good_refuse _ good_nil _ _ _
  · obtain ⟨w, hw⟩ := report_stale (t := e.«at») h
    rw [hw]
    exact good_refuse _ good_nil _ _ _
  · obtain ⟨w, hw⟩ := report_author (t := e.«at») h
    rw [hw]
    exact good_refuse _ good_nil _ _ _
  · obtain ⟨code, w, hw⟩ := report_ahead (t := e.«at») h
    rw [hw]
    exact good_refuse _ good_nil _ _ _
  · obtain ⟨w, hw⟩ := report_behind (t := e.«at») h
    rw [hw]
    split
    · exact good_refuse _ good_nil _ _ _
    · refine good_refuse _ ?_ _ _ _
      rw [owe_eq]
      exact good_append good_nil (good_owed rfl rfl (Or.inr rfl) _ _)
  · obtain ⟨f, hf, hl | ⟨g, hg, hl⟩⟩ := (invalid (t := e.«at») h).2
    · rw [hl]
      exact good_plain (plain_refuse hf)
    · rw [hl]
      exact good_append (l1 := [g]) (good_plain (plain_late hg)) (good_plain (plain_refuse hf))
  · exact (finishes_good h he (report_taken h)).1

/-- The step's effects, checked against C5 (a) to (c). -/
theorem step_good (s : State) (e : Event) : Good s e (step s e).2 := by
  unfold step
  by_cases h1 : (e.kind == EventReport) = true
  · simp only [h1, ↓reduceIte]
    exact report_good s e (beq_iff_eq.mp h1)
  · by_cases h2 : (e.kind == EventDelivered) = true
    · simp only [h1, h2, Bool.false_eq_true, ↓reduceIte, closeOwed_eq, List.nil_append]
      exact good_closes _ fun o ho hm => ⟨ho, Or.inl ⟨rfl, beq_iff_eq.mp h2, beq_iff_eq.mp hm⟩⟩
    · simp only [h1, h2, Bool.false_eq_true, ↓reduceIte]
      exact good_nil

/-! ### A taken report, applied again -/

theorem appliedOf_cons (a : Applied) (l : List Applied) (k : String) :
    appliedOf (a :: l) k = if (a.key == k) = true then (a, true) else appliedOf l k := by
  unfold appliedOf
  simp only [List.forIn_cons]
  split <;> rfl

theorem appliedOf_absent : ∀ {l : List Applied} {k : String}, (appliedOf l k).2 = false → ∀ a ∈ l, a.key ≠ k
  | [], _, _, a, ha, _ => by simp at ha
  | b :: l, k, h, a, ha, hk => by
    rw [appliedOf_cons] at h
    split at h
    · simp at h
    · rename_i hb
      rcases List.mem_cons.mp ha with rfl | ha
      · exact hb (beq_iff_eq.mpr hk)
      · exact appliedOf_absent h a ha hk

theorem appliedOf_append_absent : ∀ (l1 l2 : List Applied) (k : String), (∀ a ∈ l1, a.key ≠ k) →
    appliedOf (l1 ++ l2) k = appliedOf l2 k
  | [], _, _, _ => rfl
  | b :: l1, l2, k, h => by
    have hb : (b.key == k) = false := beq_eq_false_iff_ne.mpr (h b List.mem_cons_self)
    rw [List.cons_append, appliedOf_cons, hb]
    exact appliedOf_append_absent l1 l2 k fun a ha => h a (List.mem_cons_of_mem _ ha)

theorem appliedOf_putApplied {l : List Applied} {k b : String} (h : (appliedOf l k).2 = false) :
    appliedOf (putApplied l { key := k, report := b }) k = ({ key := k, report := b }, true) := by
  have habs := appliedOf_absent h
  have hf := @binarySearchFunc_found _ _ l { key := k, report := b } (fun x y => compare x.key y.key)
  unfold putApplied put
  rcases hb : binarySearchFunc l { key := k, report := b } (fun x y => compare x.key y.key) with ⟨i, found⟩
  rw [hb] at hf
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte]
    rw [appliedOf_append_absent _ _ _ fun a ha => habs a (List.mem_of_mem_take ha), appliedOf_cons]
    simp
  · exfalso
    obtain ⟨hi, heq⟩ := hf rfl
    have hkey := Std.LawfulEqOrd.eq_of_compare heq
    have hmem : l.getD i default ∈ l := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi]
      exact List.getElem_mem hi
    exact habs _ hmem hkey

/-! ## The theorems -/

/--
C5 (a): each trigger emits its `Open` once. An `owe_task` or `owe_entry` effect is followed at once
by one `Open` of kind `step` of the owed run's subject, episode the owe's id, owner the issue's
architect, work limit `DeliverBound`, until 0; the `stop` of a task stops is followed at once by one
`Open` of kind `notice`, episode the stop's id, owner the architect, `NoticeBound`; every `Open` is so
preceded; an applied retry emits nothing; and a report the step takes is an applied retry after it.
-/
theorem open_once : OpenOnce step := by
  intro s e
  have hg := step_good s e
  refine ⟨paired_next s _ hg.1, paired_prev s _ hg.1, fun hk hA => ?_, fun hk hT => ?_⟩
  · have : step s e = report s e.«at» e.report := by simp only [step, hk, beq_self_eq_true, ↓reduceIte]
    rw [this, report_appliedSame hA]
  · have : step s e = report s e.«at» e.report := by simp only [step, hk, beq_self_eq_true, ↓reduceIte]
    rw [this]
    have ha := (finishes_good hT hk (report_taken (t := e.«at») hT)).2
    have hap := appliedOf_putApplied (b := e.report.body) hT.1.1.1.1.1
    exact ⟨by rw [ha, hap], by rw [ha, hap]⟩

/--
C5 (b): a `Close` is emitted only for an owed task in `s.owed`, with outcome `delivered` only on a
delivered event naming its effect, and `advanced` only on a taken report of that task's run.
-/
theorem close_only_at_outcome : CloseOnlyAtOutcome step := fun s e => (step_good s e).2.1

/--
C5 (c): a `Moot` is emitted only for an owed task in `s.owed`, by `task stopped` where the step stops
that task, or by `entry superseded` where the step owes its place and role's task again.
-/
theorem moot_only_at_withdrawal : MootOnlyAtWithdrawal step := fun s e => (step_good s e).2.2

/-- C5 (d): a work point changes nothing and emits nothing, so no `Close` and no `Moot`. -/
theorem work_point_closes_nothing : WorkPointClosesNothing step := by
  intro s e hk
  simp only [step, hk, show (EventWorkPoint == EventReport) = false by decide,
    show (EventWorkPoint == EventDelivered) = false by decide, Bool.false_eq_true, ↓reduceIte]



/-! ## Coverage: each statement's cases occur -/

namespace Witness

/-- Task `a` at `place`, with the owed task `o` of effect 9. -/
def owing (s : State) (o : Owed) : State := { s with owed := [o] }

def owedAt (place : Int64) (role claim : String) (task : String := "a") : Owed :=
  { effect := 9, claim, task, place, role, entry := 1 }

end Witness

open Witness in
/--
Each trigger of C5 (a) occurs: a planner's pass owes the implementer's task (`owe_task`), a stale
tester's pass owes its current entry again (`owe_entry`), and a failed step with no implementing step
before it stops its task (`stop`), each followed by its `Open`; an applied retry and a taken report
occur.
-/
theorem open_once_coverage :
    ((step (at_ 1) (NewReport 200 planner)).2.getD 0 default).kind = EffectOweTask ∧
    (expects (at_ 1) ((step (at_ 1) (NewReport 200 planner)).2.getD 0 default)).isSome ∧
    ((step (at_ 1) (NewReport 200 planner)).2.getD 1 default).kind = EffectOpen ∧
    ((step reentered (NewReport 200 { tester VerdictPass with commit := "h1" })).2.getD 0 default).kind =
      EffectOweEntry ∧
    ((step reentered (NewReport 200 { tester VerdictPass with commit := "h1" })).2.getD 1 default).kind =
      EffectOpen ∧
    ((step auditing (NewReport 200 (auditor VerdictFail))).2.getD 0 default).kind = EffectStop ∧
    (expects auditing ((step auditing (NewReport 200 (auditor VerdictFail))).2.getD 0 default)).isSome ∧
    ((step auditing (NewReport 200 (auditor VerdictFail))).2.getD 1 default).kind = EffectOpen ∧
    AppliedSame { at_ 1 with applied := [{ key := planner.key, report := planner.body }] } planner ∧
    Taken (at_ 1) planner := by
  decide

open Witness in
/-- A delivered event closes its owed task `delivered`, and a taken report closes its run's `advanced`. -/
theorem close_only_at_outcome_coverage :
    (step (owing (at_ 2) (owedAt 2 Implementer "i")) (NewDelivered 300 9)).2.any
      (fun f => f.kind == EffectClose && f.close.outcome == OutcomeDelivered) ∧
    (step (owing (at_ 1) (owedAt 1 Planner "p")) (NewReport 200 planner)).2.any
      (fun f => f.kind == EffectClose && f.close.outcome == OutcomeAdvanced) := by
  decide

open Witness in
/--
A stop withdraws an owed task of its task `task stopped`, and a return to a step withdraws the task
owed there `entry superseded`.
-/
theorem moot_only_at_withdrawal_coverage :
    (step (owing auditing (owedAt 2 Implementer "i" "b")) (NewReport 200 (auditor VerdictFail))).2.any
      (fun f => f.kind == EffectMoot && f.moot.by_ == MootTaskStopped) ∧
    (step (owing (at_ 3) (owedAt 2 Implementer "i")) (NewReport 200 (tester VerdictFail))).2.any
      (fun f => f.kind == EffectMoot && f.moot.by_ == MootEntrySuperseded) := by
  decide

open Witness in
/-- A work point names an owed task's episode while that task is owed. -/
theorem work_point_closes_nothing_coverage :
    (NewWorkPoint 300 ObligationStep (subjectOf "L-7" "a" 2 Implementer 1) 9).kind = EventWorkPoint ∧
    (owing (at_ 2) (owedAt 2 Implementer "i")).owed.any (fun o => o.effect == 9) := by
  decide

/-! ## The axioms check: `lake build` fails when a theorem rests on any other axiom -/

/-- info: 'Workflow.open_once' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms open_once
/-- info: 'Workflow.close_only_at_outcome' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_only_at_outcome
/-- info: 'Workflow.moot_only_at_withdrawal' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moot_only_at_withdrawal
/-- info: 'Workflow.work_point_closes_nothing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms work_point_closes_nothing
/-- info: 'Workflow.open_once_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms open_once_coverage
/-- info: 'Workflow.close_only_at_outcome_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_only_at_outcome_coverage
/-- info: 'Workflow.moot_only_at_withdrawal_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moot_only_at_withdrawal_coverage
/-- info: 'Workflow.work_point_closes_nothing_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms work_point_closes_nothing_coverage

end Workflow
