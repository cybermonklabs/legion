import Cores.Workflow.Faults.ReviewReturnWholeSol

/-! The exact cap clauses preserve a bag of payloads, not their order. -/
namespace Workflow.Faults.ReviewReturnOrderSol

open Workflow Workflow.Rows Workflow.Rows.FailedFix Workflow.Rows.HeadFailed Workflow.Rows.ReturnRule

abbrev fixture := ReviewReturnWholeSol.capped

def ended : Notice := { (default : Notice) with to := "LEG-7/architect", kind := "phase-finished", task := "b", place := 2 }
def original : Stepping := returnWork fixture 0 0 default "" false ended default
abbrev old (k : Nat) : Effect := original.effects.getD k default

set_option maxRecDepth 8192 in
theorem original_nine : original.effects = [old 0, old 1, old 2, old 3, old 4, old 5, old 6, old 7, old 8] := by
  decide

theorem original_order : original.effects.map (·.kind) =
    [EffectOweTask, EffectOpen, EffectNotice, EffectPost, EffectNotice, EffectTell, EffectTell, EffectTell, EffectEndStep] := by
  decide

/-- Swap the cap notice and post payloads, but keep ids in their original increasing positions. -/
def badEffects : List Effect :=
  [old 0, old 1, old 2, { old 4 with id := (old 3).id }, { old 3 with id := (old 4).id }, old 5, old 6, old 7, old 8]

def bad : Stepping := { original with effects := badEffects }

theorem bad_order : bad.effects.map (·.kind) =
    [EffectOweTask, EffectOpen, EffectNotice, EffectNotice, EffectPost, EffectTell, EffectTell, EffectTell, EffectEndStep] := by
  decide

theorem ids_stay_in_order : bad.effects.map (·.id) = original.effects.map (·.id) := by
  decide

theorem bad_counts (p : Effect → Bool) (hid : ∀ e i, p { e with id := i } = p e) :
    bad.effects.countP p = original.effects.countP p := by
  change badEffects.countP p = original.effects.countP p
  rw [original_nine]
  simp only [badEffects, List.countP_cons, List.countP_nil, hid]
  omega

theorem lifted_members (e : Effect) (he : e ∈ original.effects) : ∃ i, { e with id := i } ∈ bad.effects := by
  rw [original_nine] at he
  simp only [List.mem_cons, List.not_mem_nil, or_false] at he
  rcases he with rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl
  · exact ⟨(old 0).id, by simp [bad, badEffects]⟩
  · exact ⟨(old 1).id, by simp [bad, badEffects]⟩
  · exact ⟨(old 2).id, by simp [bad, badEffects]⟩
  · exact ⟨(old 4).id, by simp [bad, badEffects]⟩
  · exact ⟨(old 3).id, by simp [bad, badEffects]⟩
  · exact ⟨(old 5).id, by simp [bad, badEffects]⟩
  · exact ⟨(old 6).id, by simp [bad, badEffects]⟩
  · exact ⟨(old 7).id, by simp [bad, badEffects]⟩
  · exact ⟨(old 8).id, by simp [bad, badEffects]⟩

theorem bad_opens : OpensAfter bad.effects := by
  intro k e he hk
  have hlt : k < 9 := by
    have := (List.getElem?_eq_some_iff.1 he).1
    simpa only [bad, badEffects, List.length_cons, List.length_nil] using this
  have hc : k = 0 ∨ k = 1 ∨ k = 2 ∨ k = 3 ∨ k = 4 ∨ k = 5 ∨ k = 6 ∨ k = 7 ∨ k = 8 := by omega
  rcases hc with rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl
  all_goals simp only [bad, badEffects, List.getElem?_cons_zero, List.getElem?_cons_succ, Option.some.injEq] at he
  all_goals subst e
  all_goals first
    | exact ⟨old 1, rfl, by decide, by decide⟩
    | (revert hk; decide)

theorem bad_ends : EndsFailed bad.effects (original.s.tasks.getD 0 default).«at» := by
  exact ⟨old 8, rfl, by decide, by decide, by decide⟩

def Needle (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String) (round : Bool)
    (n : Notice) (w : StepRecord) : Prop :=
  st = fixture ∧ ti = 0 ∧ rt = 0 ∧ c = default ∧ reason = "" ∧ round = false ∧ n = ended ∧ w = default

noncomputable def reordered : ReturnFn := by
  classical
  exact fun st ti rt c reason round n w =>
    if Needle st ti rt c reason round n w then bad else returnWork st ti rt c reason round n w

theorem reordered_fixture : reordered fixture 0 0 default "" false ended default = bad := by
  classical
  simp [reordered, Needle]

theorem reordered_other (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String) (round : Bool)
    (n : Notice) (w : StepRecord) (h : ¬ Needle st ti rt c reason round n w) :
    reordered st ti rt c reason round n w = returnWork st ti rt c reason round n w := by
  classical
  unfold reordered
  rw [ite_eq_right h]

theorem reordered_rule : ReturnRule reordered := by
  intro st ti rt c reason round n w hti hfirst himp hok hN hsteps hw hwrt
  classical
  by_cases h : Needle st ti rt c reason round n w
  · rcases h with ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
    rw [reordered_fixture]
    obtain ⟨hd, hp, hc1, hc0, hs, hdef, hf, _, hn, hcap⟩ :=
      return_rule fixture 0 0 default "" false ended default hti hfirst himp hok hN hsteps hw hwrt
    refine ⟨hd, hp, hc1, hc0, ?_, ?_, hf, bad_ends, ?_, ?_⟩
    · change starts _ fixture < bad.effects.countP _
      rw [bad_counts _ (isStart_id _)]
      exact hs
    · change bad.effects.countP isDefect = _
      rw [bad_counts _ (fun _ _ => rfl)]
      exact hdef
    · intro hkind
      obtain ⟨e, he, hk, hn⟩ := hn hkind
      obtain ⟨i, hi⟩ := lifted_members e he
      exact ⟨{ e with id := i }, hi, hk, hn⟩
    · intro hcounts hmerge hlimit
      exact capSeen_lift (hcap hcounts hmerge hlimit) lifted_members
  · rw [reordered_other st ti rt c reason round n w h]
    exact return_rule st ti rt c reason round n w hti hfirst himp hok hN hsteps hw hwrt

theorem reordered_exact : ReturnExactR2 reordered := by
  intro st ti rt c reason round n w hti hfirst himp hok hN hsteps hw hwrt
  classical
  by_cases h : Needle st ti rt c reason round n w
  · rcases h with ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
    rw [reordered_fixture]
    obtain ⟨hs, hwrong, _, hcap⟩ :=
      returnExact_r2 return_exact fixture 0 0 default "" false ended default hti hfirst himp hok hN hsteps hw hwrt
    refine ⟨fun i => ?_, ?_, fun _ => bad_opens, fun hn => ?_⟩
    · change bad.effects.countP _ = _
      rw [bad_counts _ (isStart_id i)]
      exact hs i
    · change bad.effects.countP _ = _
      rw [bad_counts _ (wrongStart_id _)]
      exact hwrong
    · obtain ⟨hy, hno⟩ := hcap hn
      constructor
      · intro hdc
        obtain ⟨hcount, hmem⟩ := hy hdc
        constructor
        · change bad.effects.countP isCap = _
          rw [bad_counts _ isCap_id]
          exact hcount
        · intro e he
          obtain ⟨i, hi⟩ := hmem e he
          obtain ⟨j, hj⟩ := lifted_members { e with id := i } hi
          exact ⟨j, hj⟩
      · intro hdc
        change bad.effects.countP isCap = _
        rw [bad_counts _ isCap_id]
        exact hno hdc
  · rw [reordered_other st ti rt c reason round n w h]
    exact returnExact_r2 return_exact st ti rt c reason round n w hti hfirst himp hok hN hsteps hw hwrt

theorem reordered_satisfies_whole : ReturnWholeR2 reordered := ⟨reordered_rule, reordered_exact⟩

theorem reordered_output_differs : reordered fixture 0 0 default "" false ended default ≠ original := by
  rw [reordered_fixture]
  intro h
  have hk := congrArg (fun st : Stepping => st.effects.map (·.kind)) h
  rw [bad_order, original_order] at hk
  exact absurd hk (by decide)

#print axioms reordered_satisfies_whole
#print axioms reordered_output_differs

end Workflow.Faults.ReviewReturnOrderSol
