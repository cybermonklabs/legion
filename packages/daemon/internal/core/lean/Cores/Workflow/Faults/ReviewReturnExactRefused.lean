import Cores.Workflow.Rows.ReturnWhole
import Cores.Workflow.Faults.ReviewReturnSol

/-!
# Two returns that meet the statement before the exact list, refused by `ReturnWhole`

Each is the copy's `returnWork` with one wrong change that `ReturnExactR3`, the statement before `ReturnExact`'s
exact list, does not see, and each meets it (`*_meets_r3`):

- `strayMoot`: the return also withdraws, before its entry, each obligation Owed holds for another task;
- `childrenInstead`: each `owe_task` the return adds is an `await_children` instead, its open kept.

The exact list refuses each on a concrete stepping (`*_refused`): there no children hold the start and no agent is
busy, so the entry owes an `owe_task` after the withdrawals it may emit (`MootOf`), and the first effect each return
adds is neither.
-/

namespace Workflow.Faults.ReviewReturnExactRefused

open Workflow Workflow.Rows Workflow.Rows.ReturnRule Workflow.Faults.ReviewReturnSol

set_option linter.unusedSimpArgs false

/-! ## A return that adds `f m` where the copy adds `m` -/

/-- The copy's return, adding `f st T m` where the copy adds `m`. -/
def withAdded (f : Stepping → Task → List Effect → List Effect) : ReturnFn :=
  fun st ti rt c reason ended worked =>
    match deferCITransition st ti (returnPlace (st.s.tasks.getD ti default) rt) c worked with
    | some next => next
    | none =>
      let out := returnWork st ti rt c reason ended worked
      { out with effects := st.effects ++ f st (st.s.tasks.getD ti default) (out.effects.drop st.effects.length) }

/-- `withAdded f` meets `ReturnExactR3` where `f` keeps the count of each task's starts, adds no start that does not
carry the spec, and keeps the opens. -/
theorem meets_r3_of (f : Stepping → Task → List Effect → List Effect)
    (hstart : ∀ st T m i, (f st T m).countP (isStart i) = m.countP (isStart i))
    (hwrong : ∀ st T m sp, m.countP (wrongStart sp) = 0 → (f st T m).countP (wrongStart sp) = 0)
    (hopen : ∀ st T m, OpensRight st.s.issue st.s.owner m → OpensRight st.s.issue st.s.owner (f st T m)) :
    ReturnExactR3 (withAdded f) := by
  intro st ti rt c reason ended worked hti hfirst himp hok hN hsteps hw hwrt
  have h' := returnExact_r3 return_exact st ti rt c reason ended worked hti hfirst himp hok hN hsteps hw hwrt
  cases hd : deferCITransition st ti (returnPlace (st.s.tasks.getD ti default) rt) c worked <;>
    simp only [withAdded, hd] at h' ⊢
  case some => rfl
  generalize returnWork st ti rt c reason ended worked = out at h' ⊢
  generalize st.s.tasks.getD ti default = T at h' hN ⊢
  obtain ⟨hs, hwr, ⟨m, hm⟩, ho⟩ := h'
  have hdrop : out.effects.drop st.effects.length = m := by rw [← hm, List.drop_left]
  rw [hdrop] at ho
  rw [hdrop]
  refine ⟨fun i => ?_, ?_, ⟨_, rfl⟩, by rw [List.drop_left]; exact hopen st T m ho⟩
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
  refine meets_r3_of _ (fun st T m i => ?_) (fun st T m sp h => ?_) (fun st T m h => ?_)
  · rw [List.countP_append, List.countP_eq_zero.mpr fun x hx => by
      simp [isStart, strayMoots_kind st T.id x hx, EffectMoot, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]]
    simp
  · rw [List.countP_append, h, List.countP_eq_zero.mpr fun x hx => by
      simp [wrongStart, isStart, strayMoots_kind st T.id x hx, EffectMoot, EffectOweTask, EffectAwaitAgent,
        EffectAwaitChildren]]
  · exact opensRight_prepend _ _ (fun x hx => by rw [strayMoots_kind st T.id x hx]; decide) h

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
  refine meets_r3_of _ (fun st T m i => ?_) (fun st T m sp h => ?_) (fun st T m h => ?_)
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

/-! ## The refusals -/

/-- Where no children hold the start and no agent is busy, the first effect the return adds is a withdrawal the
entry may emit or the `owe_task` it owes. -/
theorem ready_head {st : Stepping} {t : Task} {c : Handoff} {reason : String} {ended : Notice}
    {E rest : List Effect} (hnc : ¬ ChildrenHold st.s t ended.phase) (hnb : ¬ Busy (forgetRunningAgent st t.id).s t)
    (hE : EnteredAs st t c reason ended E)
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
  { fixing with s.owed := [{ effect := 9, claim := "LEG-7/coder", task := "a", place := 1, role := "coder",
                             entry := 1 }] }

/-- Control: on both steppings the copy's first added effect is the `owe_task` the ready arm asks for. -/
theorem copy_heads :
    (returnWork owedOther 0 0 default "" default default).effects.head?.map (·.kind) = some EffectOweTask ∧
    (returnWork fixing 0 0 default "" default default).effects.head?.map (·.kind) = some EffectOweTask := by
  decide

/-- Where `Owed` holds no start of the returned task at its place, its return leaves nothing to withdraw. -/
theorem no_left {st : Stepping} {T : Task} {d : Int64} {M : List Effect} (hM : LeftAs st T d M)
    (h : ¬ ∃ o ∈ st.s.owed, o.task = T.id ∧ o.place = T.«at») : M = [] := by
  cases M with
  | nil => rfl
  | cons x xs =>
    obtain ⟨o, ho, h1, h2, -⟩ := hM.2 x List.mem_cons_self
    exact absurd ⟨o, ho, h1, h2⟩ h

/-- The withdrawal of `a`'s obligation is no withdrawal the entry of `b` may emit. -/
theorem strayMoot_refused : ¬ ReturnWhole strayMoot := by
  intro h
  have hCase := h.2 owedOther 0 0 default "" default default (by decide) (by decide)
    (by decide) (by decide) (by decide) (by unfold ImplementsAtSteps; decide) (by unfold Working; decide)
    (fun h => absurd h (by decide))
  have hd : deferCITransition owedOther 0 (returnPlace (owedOther.s.tasks.getD 0 default) 0) default default = none := by decide
  simp only [hd] at hCase
  obtain ⟨M, E, rest, hadd, hM, hE, -⟩ := hCase.2.2.2.2
  rw [no_left hM (by decide), List.nil_append] at hadd
  refine ready_head (rest := rest) (EnterExact.not_childrenHold_default _ _)
    (fun hb => absurd ((EnterExact.busy_iff _ _).mp hb) (by decide)) hE ?_
  rw [← hadd]
  decide

/-- The `await_children` where no children hold the start. -/
theorem childrenInstead_refused : ¬ ReturnWhole childrenInstead := by
  intro h
  have hCase := h.2 fixing 0 0 default "" default default (by decide) (by decide)
    (by decide) (by decide) (by decide) (by unfold ImplementsAtSteps; decide) (by unfold Working; decide)
    (fun h => absurd h (by decide))
  have hd : deferCITransition fixing 0 (returnPlace (fixing.s.tasks.getD 0 default) 0) default default = none := by decide
  simp only [hd] at hCase
  obtain ⟨M, E, rest, hadd, hM, hE, -⟩ := hCase.2.2.2.2
  rw [no_left hM (by decide), List.nil_append] at hadd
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
info: 'Workflow.Faults.ReviewReturnExactRefused.strayMoot_refused' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms strayMoot_refused
/--
info: 'Workflow.Faults.ReviewReturnExactRefused.childrenInstead_refused' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms childrenInstead_refused

end Workflow.Faults.ReviewReturnExactRefused
