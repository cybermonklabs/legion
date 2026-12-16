import Cores.Workflow.Rows.ReturnWhole
import Cores.Workflow.Faults.ReviewModelSol

/-!
# Three returns that meet the statement before the exact list, refused by `ReturnWhole`

Each is the copy's `returnWork` with one wrong change that `ReturnExactR3`, the statement before `ReturnExact`'s
exact list, does not see, and each meets it (`*_meets_r3`):

- `strayMoot`: the return also withdraws, before its entry, each obligation Owed holds for another task;
- `childrenInstead`: each `owe_task` the return adds is an `await_children` instead, its open kept;
- `postFirst`: on the capped fix, the cap's post comes before the `owe_task`.

The exact list refuses each on a concrete stepping (`*_refused`): there no children hold the start and no agent is
busy, so the entry owes an `owe_task` after the withdrawals it may emit (`MootOf`), and the first effect each return
adds is neither.
-/

namespace Workflow.Faults.ReviewReturnExactRefused

open Workflow Workflow.Rows Workflow.Rows.FailedFix Workflow.Rows.ReturnRule

set_option linter.unusedSimpArgs false

/-! ## A return that adds `f m` where the copy adds `m` -/

/-- The copy's return, adding `f st T m` where the copy adds `m`. -/
def withAdded (f : Stepping → Task → List Effect → List Effect) : ReturnFn :=
  fun st ti rt c reason round ended worked =>
    let out := returnWork st ti rt c reason round ended worked
    { out with effects := st.effects ++ f st (st.s.tasks.getD ti default) (out.effects.drop st.effects.length) }

/-- `withAdded f` meets `ReturnExactR3` where `f` keeps the count of each task's starts, adds no start that does not
carry the spec, keeps the opens, and keeps the cap's effects. -/
theorem meets_r3_of (f : Stepping → Task → List Effect → List Effect)
    (hstart : ∀ st T m i, (f st T m).countP (isStart i) = m.countP (isStart i))
    (hwrong : ∀ st T m sp, m.countP (wrongStart sp) = 0 → (f st T m).countP (wrongStart sp) = 0)
    (hopen : ∀ st T m, OpensRight st.s.issue st.s.owner m → OpensRight st.s.issue st.s.owner (f st T m))
    (hcap : ∀ st T m, (f st T m).filter isCap = m.filter isCap) : ReturnExactR3 (withAdded f) := by
  intro st ti rt c reason round ended worked hti hfirst himp hok hN hsteps hw hwrt
  have h' := returnExact_r3 return_exact st ti rt c reason round ended worked hti hfirst himp hok hN hsteps hw hwrt
  simp only [withAdded]
  simp only [] at h' ⊢
  generalize returnWork st ti rt c reason round ended worked = out at h' ⊢
  generalize st.s.tasks.getD ti default = T at h' hN ⊢
  obtain ⟨hs, hwr, ⟨m, hm⟩, ho, hcap'⟩ := h'
  have hdrop : out.effects.drop st.effects.length = m := by rw [← hm, List.drop_left]
  rw [hdrop] at ho hcap'
  rw [hdrop]
  refine ⟨fun i => ?_, ?_, ⟨_, rfl⟩, by rw [List.drop_left]; exact hopen st T m ho, fun hn => ?_⟩
  · have := hs i
    simp only [starts, count] at this ⊢
    rw [← hm, List.countP_append] at this
    rw [List.countP_append, hstart]
    omega
  · have := hwr
    simp only [count] at this ⊢
    rw [← hm, List.countP_append] at this
    rw [List.countP_append, hwrong st T m _ (by omega)]
    omega
  · rw [List.drop_left, hcap]
    exact hcap' hn

theorem opensRight_cons {issue owner : String} {x : Effect} {m : List Effect}
    (hx : ¬(x.kind = EffectOweTask ∨ x.kind = EffectAwaitAgent)) (h : OpensRight issue owner m) :
    OpensRight issue owner (x :: m) := by
  intro k e he hk
  cases k with
  | zero =>
    simp only [List.getElem?_cons_zero, Option.some.injEq] at he
    subst he
    exact absurd hk hx
  | succ k =>
    simp only [List.getElem?_cons_succ] at he
    obtain ⟨o, ho, hr⟩ := h k e he hk
    exact ⟨o, by simpa using ho, hr⟩

theorem opensRight_prepend {issue owner : String} :
    ∀ (l m : List Effect), (∀ x ∈ l, ¬(x.kind = EffectOweTask ∨ x.kind = EffectAwaitAgent)) →
      OpensRight issue owner m → OpensRight issue owner (l ++ m)
  | [], _, _, h => h
  | x :: l, m, hl, h =>
    opensRight_cons (hl x List.mem_cons_self) (opensRight_prepend l m (fun y hy => hl y (List.mem_cons_of_mem _ hy)) h)

/-! ## A withdrawal of another task's obligation -/

/-- The moot of each task Owed holds for a task other than `id`. -/
def strayMoots (st : Stepping) (id : String) : List Effect :=
  (st.s.owed.filter (·.task != id)).map fun o => { (default : Effect) with
    kind := EffectMoot
    moot := { kind := ObligationStep,
              subject := st.s.issue ++ "/" ++ o.task ++ "/" ++ toString o.place ++ "/" ++ o.role ++ "/" ++
                toString o.entry,
              episode := o.effect, by_ := Core.EntrySuperseded } }

theorem strayMoots_kind (st : Stepping) (id : String) : ∀ x ∈ strayMoots st id, x.kind = EffectMoot := by
  intro x hx
  obtain ⟨o, -, rfl⟩ := List.mem_map.mp hx
  rfl

/-- The copy's return that also withdraws every obligation of another task, before its entry. -/
def strayMoot : ReturnFn := withAdded fun st T m => strayMoots st T.id ++ m

theorem strayMoot_meets_r3 : ReturnExactR3 strayMoot := by
  refine meets_r3_of _ (fun st T m i => ?_) (fun st T m sp h => ?_) (fun st T m h => ?_) (fun st T m => ?_)
  · rw [List.countP_append, List.countP_eq_zero.mpr fun x hx => by
      simp [isStart, strayMoots_kind st T.id x hx, EffectMoot, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]]
    simp
  · rw [List.countP_append, h, List.countP_eq_zero.mpr fun x hx => by
      simp [wrongStart, isStart, strayMoots_kind st T.id x hx, EffectMoot, EffectOweTask, EffectAwaitAgent,
        EffectAwaitChildren]]
  · exact opensRight_prepend _ _ (fun x hx => by rw [strayMoots_kind st T.id x hx]; decide) h
  · rw [List.filter_append, List.filter_eq_nil_iff.mpr fun x hx => by
      simp [isCap, strayMoots_kind st T.id x hx, EffectMoot, EffectPost, EffectTell, EffectNotice]]
    simp

/-! ## A wait on open children in place of the owed task -/

/-- An `owe_task` held as a wait on open children; any other effect as it is. -/
def heldOwe (e : Effect) : Effect := if e.kind = EffectOweTask then { e with kind := EffectAwaitChildren } else e

theorem heldOwe_of_ne {e : Effect} (h : e.kind ≠ EffectOweTask) : heldOwe e = e := by
  simp [heldOwe, h]

theorem isStart_held (i : String) (e : Effect) : isStart i (heldOwe e) = isStart i e := by
  unfold heldOwe
  split
  · rename_i h
    simp [isStart, h, EffectOweTask, EffectAwaitChildren]
  · rfl

theorem wrong_held (sp : StartSpec) (e : Effect) (h : wrongStart sp e = false) : wrongStart sp (heldOwe e) = false := by
  unfold heldOwe
  split
  · rename_i hk
    revert h
    simp only [wrongStart, goodStart, isStart, hk]
    simp (config := { decide := true }) [EffectOweTask, EffectAwaitChildren, EffectAwaitAgent]
    intro h1 h2
    exact (h1 h2).1.1
  · exact h

/-- The copy's return, each `owe_task` it adds held as a wait on open children. -/
def childrenInstead : ReturnFn := withAdded fun _ _ m => m.map heldOwe

theorem childrenInstead_meets_r3 : ReturnExactR3 childrenInstead := by
  refine meets_r3_of _ (fun st T m i => ?_) (fun st T m sp h => ?_) (fun st T m h => ?_) (fun st T m => ?_)
  · rw [List.countP_map]
    exact List.countP_congr fun e _ => by simp only [Function.comp, isStart_held]
  · rw [List.countP_map]
    exact List.countP_eq_zero.mpr fun e he => by
      simp only [Function.comp, wrong_held sp e (by simpa using List.countP_eq_zero.mp h e he)]; decide
  · intro k e he hk
    rw [List.getElem?_map] at he
    cases hm : m[k]? with
    | none => simp [hm] at he
    | some e0 =>
      simp only [hm, Option.map_some, Option.some.injEq] at he
      have hne : e0.kind ≠ EffectOweTask := fun h0 => by
        subst he
        simp [heldOwe, h0, EffectAwaitChildren, EffectOweTask, EffectAwaitAgent] at hk
      rw [heldOwe_of_ne hne] at he
      subst he
      obtain ⟨o, ho, hr⟩ := h k e0 hm hk
      refine ⟨o, by rw [List.getElem?_map, ho]; simp [heldOwe_of_ne (by rw [hr.1]; decide)], hr⟩
  · rw [List.filter_map]
    have hf : (isCap ∘ heldOwe) = isCap := funext fun e => by
      show isCap (heldOwe e) = isCap e
      unfold heldOwe
      split
      · rename_i h
        simp [isCap, h, EffectOweTask, EffectAwaitChildren, EffectPost, EffectTell, EffectNotice]
      · rfl
    rw [hf]
    refine (List.map_congr_left fun e he => heldOwe_of_ne fun h => ?_).trans (List.map_id _)
    have := (List.mem_filter.mp he).2
    simp [isCap, h, EffectOweTask, EffectPost, EffectTell, EffectNotice] at this

/-! ## The cap's post before the owed task -/

abbrev fixture := ReviewModelSol.capped

def original : Stepping := returnWork fixture 0 0 default "" false default default
abbrev old (k : Nat) : Effect := original.effects.getD k default

set_option maxRecDepth 8192 in
theorem original_eight : original.effects = [old 0, old 1, old 2, old 3, old 4, old 5, old 6, old 7] := by
  decide

theorem original_order : original.effects.map (·.kind) =
    [EffectOweTask, EffectOpen, EffectPost, EffectNotice, EffectTell, EffectTell, EffectTell, EffectEndStep] := by
  decide

/-- The post moved before the `owe_task` and its open, each effect with its own id. -/
def badEffects : List Effect := [old 2, old 0, old 1, old 3, old 4, old 5, old 6, old 7]

def bad : Stepping := { original with effects := badEffects }

theorem bad_counts (p : Effect → Bool) : bad.effects.countP p = original.effects.countP p := by
  change badEffects.countP p = original.effects.countP p
  rw [original_eight]
  simp only [badEffects, List.countP_cons, List.countP_nil]
  omega

set_option maxRecDepth 8192 in
theorem bad_caps : bad.effects.filter isCap = original.effects.filter isCap := by
  decide

def Needle (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String) (round : Bool)
    (n : Notice) (w : StepRecord) : Prop :=
  st = fixture ∧ ti = 0 ∧ rt = 0 ∧ c = default ∧ reason = "" ∧ round = false ∧ n = default ∧ w = default

/-- The copy's return, but on the capped fix with its post first. -/
noncomputable def postFirst : ReturnFn := by
  classical
  exact fun st ti rt c reason round n w =>
    if Needle st ti rt c reason round n w then bad else returnWork st ti rt c reason round n w

theorem postFirst_fixture : postFirst fixture 0 0 default "" false default default = bad := by
  classical
  simp [postFirst, Needle]

theorem postFirst_other (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String) (round : Bool)
    (n : Notice) (w : StepRecord) (h : ¬ Needle st ti rt c reason round n w) :
    postFirst st ti rt c reason round n w = returnWork st ti rt c reason round n w := by
  classical
  unfold postFirst
  rw [ite_eq_right h]

theorem postFirst_meets_r3 : ReturnExactR3 postFirst := by
  intro st ti rt c reason round n w hti hfirst himp hok hN hsteps hw hwrt
  classical
  by_cases h : Needle st ti rt c reason round n w
  · rcases h with ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
    rw [postFirst_fixture]
    obtain ⟨hs, hwrong, -, ho, hcap⟩ :=
      returnExact_r3 return_exact fixture 0 0 default "" false default default hti hfirst himp hok hN hsteps hw hwrt
    have hd0 : fixture.effects.length = 0 := rfl
    simp only [hd0, List.drop_zero] at ho hcap ⊢
    refine ⟨fun i => ?_, ?_, List.nil_prefix, ?_, fun hn => ?_⟩
    · change bad.effects.countP _ = _
      rw [bad_counts]
      exact hs i
    · change bad.effects.countP _ = _
      rw [bad_counts]
      exact hwrong
    · have ho' : OpensRight fixture.s.issue fixture.s.owner original.effects := ho
      obtain ⟨o, ho1, hr⟩ := ho' 0 (old 0) (by rw [original_eight]; rfl) (Or.inl (by decide))
      rw [original_eight] at ho1
      simp only [List.getElem?_cons_succ, List.getElem?_cons_zero, Option.some.injEq] at ho1
      subst ho1
      intro k e he hk
      have hlt : k < 8 := by
        have := (List.getElem?_eq_some_iff.1 he).1
        simpa only [bad, badEffects, List.length_cons, List.length_nil] using this
      have hc : k = 0 ∨ k = 1 ∨ k = 2 ∨ k = 3 ∨ k = 4 ∨ k = 5 ∨ k = 6 ∨ k = 7 := by omega
      rcases hc with rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl
      all_goals simp only [bad, badEffects, List.getElem?_cons_zero, List.getElem?_cons_succ, Option.some.injEq] at he
      all_goals subst e
      all_goals first
        | exact ⟨old 1, rfl, hr⟩
        | (revert hk; decide)
    · rw [bad_caps]
      exact hcap hn
  · rw [postFirst_other st ti rt c reason round n w h]
    exact returnExact_r3 return_exact st ti rt c reason round n w hti hfirst himp hok hN hsteps hw hwrt

/-! ## The refusals -/

/-- Where no children hold the start and no agent is busy, the first effect the return adds is a withdrawal the
entry may emit or the `owe_task` it owes. -/
theorem ready_head {st : Stepping} {t : Task} {c : Handoff} {reason : String} {ended : Notice} {F : Bool}
    {E rest : List Effect} (hnc : ¬ ChildrenHold st.s t ended.phase) (hnb : ¬ Busy st.s t)
    (hE : EnteredAs st t c reason ended F E)
    (hh : ((E ++ rest).head?).any (fun e => e.kind != EffectOweTask && !decide (MootOf st t (stepAt t t.«at»).1 e)) =
      true) : False := by
  obtain ⟨ms, ot, op, tail, hA, hms, hot, -⟩ := hE.2.2 hnc hnb
  subst hA
  cases ms with
  | nil =>
    simp only [List.nil_append, List.cons_append, List.head?_cons, Option.any_some, Bool.and_eq_true,
      bne_iff_ne, ne_eq] at hh
    exact hh.1 hot
  | cons x xs =>
    simp only [List.cons_append, List.head?_cons, Option.any_some, Bool.and_eq_true, Bool.not_eq_true',
      decide_eq_false_iff_not] at hh
    exact hh.2 (hms x List.mem_cons_self)

/-- The fixture with an obligation of another task, `a`, still owed. -/
def owedOther : Stepping :=
  { fixture with s.owed := [{ effect := 9, claim := "LEG-7/coder", task := "a", place := 1, role := "coder",
                              entry := 1 }] }

/-- Control: on both steppings the copy's first added effect is the `owe_task` the ready arm asks for. -/
theorem copy_heads :
    (returnWork owedOther 0 0 default "" false default default).effects.head?.map (·.kind) = some EffectOweTask ∧
    (returnWork fixture 0 0 default "" false default default).effects.head?.map (·.kind) = some EffectOweTask := by
  decide

/-- The withdrawal of `a`'s obligation is no withdrawal the entry of `b` may emit. -/
theorem strayMoot_refused : ¬ ReturnWhole strayMoot := by
  intro h
  obtain ⟨E, rest, hadd, hE, -⟩ := (h.2 owedOther 0 0 default "" false default default (by decide) (by decide)
    (by decide) (by decide) (by decide) (by unfold ImplementsAtSteps; decide) (by unfold Working; decide)
    (fun h => absurd h (by decide))).2.2.2.2.2
  refine ready_head (rest := rest) (EnterExact.not_childrenHold_default _ _)
    (fun hb => absurd ((EnterExact.busy_iff _ _).mp hb) (by decide)) hE ?_
  rw [← hadd]
  decide

/-- The `await_children` where no children hold the start. -/
theorem childrenInstead_refused : ¬ ReturnWhole childrenInstead := by
  intro h
  obtain ⟨E, rest, hadd, hE, -⟩ := (h.2 fixture 0 0 default "" false default default (by decide) (by decide)
    (by decide) (by decide) (by decide) (by unfold ImplementsAtSteps; decide) (by unfold Working; decide)
    (fun h => absurd h (by decide))).2.2.2.2.2
  refine ready_head (rest := rest) (EnterExact.not_childrenHold_default _ _)
    (fun hb => absurd ((EnterExact.busy_iff _ _).mp hb) (by decide)) hE ?_
  rw [← hadd]
  decide

/-- The cap's post before the `owe_task`. -/
theorem postFirst_refused : ¬ ReturnWhole postFirst := by
  intro h
  obtain ⟨E, rest, hadd, hE, -⟩ := (h.2 fixture 0 0 default "" false default default (by decide) (by decide)
    (by decide) (by decide) (by decide) (by unfold ImplementsAtSteps; decide) (by unfold Working; decide)
    (fun h => absurd h (by decide))).2.2.2.2.2
  simp only [postFirst_fixture] at hadd hE
  refine ready_head (rest := rest) (EnterExact.not_childrenHold_default _ _)
    (fun hb => absurd ((EnterExact.busy_iff _ _).mp hb) (by decide)) hE ?_
  rw [← hadd]
  decide

/--
info: 'Workflow.Faults.ReviewReturnExactRefused.strayMoot_meets_r3' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms strayMoot_meets_r3
/--
info: 'Workflow.Faults.ReviewReturnExactRefused.childrenInstead_meets_r3' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms childrenInstead_meets_r3
/--
info: 'Workflow.Faults.ReviewReturnExactRefused.postFirst_meets_r3' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms postFirst_meets_r3
/--
info: 'Workflow.Faults.ReviewReturnExactRefused.strayMoot_refused' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms strayMoot_refused
/--
info: 'Workflow.Faults.ReviewReturnExactRefused.childrenInstead_refused' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms childrenInstead_refused
/--
info: 'Workflow.Faults.ReviewReturnExactRefused.postFirst_refused' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms postFirst_refused

end Workflow.Faults.ReviewReturnExactRefused
