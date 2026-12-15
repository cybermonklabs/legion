import Cores.Workflow.Rows.ReturnRule
import Cores.Workflow.Faults.ReviewModelSol
import Cores.Workflow.Faults.ReviewHeadFailedSol

/-! Re-check of the strengthened row-5 contract, without changing reviewed sources. -/
namespace Workflow.Faults.ReviewReturnSol

open Workflow Workflow.Rows Workflow.Rows.FailedFix Workflow.Rows.HeadFailed Workflow.Rows.ReturnRule

/-- Keep the fields the rule reads; corrupt the start and cap-message payloads it does not read. -/
def wrongPayload (e : Effect) : Effect :=
  { ReviewHeadFailedSol.wrongStart e with
    tell := { e.tell with role := "wrong-role", why := "unrelated-cap-text" }
    message := { e.message with body := "unrelated-post-text" } }

def wrongReturnStarts : ReturnFn := fun st ti rt c reason round ended worked =>
  let out := returnWork st ti rt c reason round ended worked
  { out with effects := out.effects.map wrongPayload }

theorem wrong_counts (l : List Effect) :
    countDefects (l.map wrongPayload) = countDefects l ∧
    (∀ id, countStarts id (l.map wrongPayload) = countStarts id l) := by
  constructor
  · simp only [countDefects, List.countP_map]; rfl
  · intro id
    simp only [countStarts, List.countP_map]; rfl

theorem wrong_ends {l : List Effect} {d : Int64} (h : EndsFailed l d) : EndsFailed (l.map wrongPayload) d := by
  obtain ⟨e, he, hk, hr, hd⟩ := h
  exact ⟨wrongPayload e, by simp only [List.getLast?_map, he, Option.map_some], hk, hr, hd⟩

theorem wrong_cap {owner : String} {t : Task} {b : Bool} {agents : List CapAgent} {l : List Effect}
    (h : CapSeen owner t b agents l) : CapSeen owner t b agents (l.map wrongPayload) := by
  obtain ⟨⟨e, he, hk, hn, ho, ht⟩, hmore⟩ := h
  refine ⟨⟨wrongPayload e, List.mem_map.mpr ⟨e, he, rfl⟩, hk, hn, ho, ht⟩, fun hb => ?_⟩
  obtain ⟨⟨p, hp, hpk⟩, hall⟩ := hmore hb
  refine ⟨⟨wrongPayload p, List.mem_map.mpr ⟨p, hp, rfl⟩, hpk⟩, fun a ha => ?_⟩
  obtain ⟨q, hq, hqk, hqc, hqt⟩ := hall a ha
  exact ⟨wrongPayload q, List.mem_map.mpr ⟨q, hq, rfl⟩, hqk, hqc, hqt⟩

theorem wrong_starts_satisfy_return_rule : ReturnRule wrongReturnStarts := by
  intro st ti rt c reason round ended worked hti hfirst himp hok hN hsteps hw hwrt
  obtain ⟨hd, hp, hc1, hc0, hs, hdef, hf, he, hn, hcap⟩ :=
    return_rule st ti rt c reason round ended worked hti hfirst himp hok hN hsteps hw hwrt
  refine ⟨hd, hp, hc1, hc0, ?_, ?_, hf, wrong_ends he, ?_, ?_⟩
  · change starts _ st < countStarts _ ((returnWork st ti rt c reason round ended worked).effects.map wrongPayload)
    rw [(wrong_counts _).2]
    exact hs
  · change countDefects ((returnWork st ti rt c reason round ended worked).effects.map wrongPayload) = defects st
    rw [(wrong_counts _).1]
    exact hdef
  · intro hkind
    obtain ⟨e, he, hk, hn⟩ := hn hkind
    exact ⟨wrongPayload e, List.mem_map.mpr ⟨e, he, rfl⟩, hk, hn⟩
  · intro hcounts hmerge hlimit
    exact wrong_cap (hcap hcounts hmerge hlimit)

theorem wrong_start_and_cap_payloads :
    let out := wrongReturnStarts ReviewModelSol.capped 0 0 default "" false default default
    out.effects.any (fun e => isStart "b" e && e.owe.place == 99 && e.owe.role == "wrong-role" &&
      e.owe.entry == 99 && e.owe.claim == "wrong-claim") = true ∧
    out.effects.any (fun e => isStart "b" e && e.owe.place == 1) = false ∧
    out.effects.any (fun e => e.kind == EffectTell && e.tell.role != "wrong-role") = false ∧
    out.effects.any (fun e => e.kind == EffectTell && e.tell.why == "unrelated-cap-text") = true ∧
    out.effects.any (fun e => e.kind == EffectPost && e.message.body == "unrelated-post-text") = true := by
  decide

theorem duplicate_last {l : List Effect} {e : Effect} (hl : l.getLast? = some e) (hk : e.kind = EffectEndStep) :
    (ReviewHeadFailedSol.duplicateStarts l).getLast? = some e := by
  induction l with
  | nil => cases hl
  | cons a l ih =>
    by_cases hnil : l = []
    · subst l
      simp only [List.getLast?_singleton, Option.some.injEq] at hl
      subst e
      simp [ReviewHeadFailedSol.duplicateStarts, isStart, hk, EffectEndStep, EffectOweTask,
        EffectAwaitAgent, EffectAwaitChildren]
    · have htail : l.getLast? = some e := by simpa only [List.getLast?_cons_of_ne_nil hnil] using hl
      have hi := ih htail
      have hne : ReviewHeadFailedSol.duplicateStarts l ≠ [] := by
        intro hz
        rw [hz] at hi
        cases hi
      rw [ReviewHeadFailedSol.duplicateStarts]
      split
      · rw [List.getLast?_cons_cons, List.getLast?_cons_of_ne_nil hne]
        exact hi
      · rw [List.getLast?_cons_of_ne_nil hne]
        exact hi

def duplicateReturnStarts : ReturnFn := fun st ti rt c reason round ended worked =>
  let out := returnWork st ti rt c reason round ended worked
  { out with effects := ReviewHeadFailedSol.duplicateStarts out.effects }

theorem duplicate_starts_satisfy_return_rule : ReturnRule duplicateReturnStarts := by
  intro st ti rt c reason round ended worked hti hfirst himp hok hN hsteps hw hwrt
  obtain ⟨hd, hp, hc1, hc0, hs, hdef, hf, ⟨e, he, hek, her, hed⟩, hn, hcap⟩ :=
    return_rule st ti rt c reason round ended worked hti hfirst himp hok hN hsteps hw hwrt
  refine ⟨hd, hp, hc1, hc0, ?_, ?_, hf, ⟨e, duplicate_last he hek, hek, her, hed⟩, ?_, ?_⟩
  · change starts _ st < countStarts _ (ReviewHeadFailedSol.duplicateStarts _)
    rw [(ReviewHeadFailedSol.duplicate_counts _).2]
    change countStarts _ _ < 2 * countStarts _ _
    change countStarts _ _ < countStarts _ _ at hs
    omega
  · change countDefects (ReviewHeadFailedSol.duplicateStarts _) = defects st
    rw [(ReviewHeadFailedSol.duplicate_counts _).1]
    exact hdef
  · intro hkind
    obtain ⟨e, he, hk, hn⟩ := hn hkind
    exact ⟨e, ReviewHeadFailedSol.duplicate_keeps _ e he, hk, hn⟩
  · intro hcounts hmerge hlimit
    apply capSeen_lift (hcap hcounts hmerge hlimit)
    intro e he
    refine ⟨e.id, ?_⟩
    have hid : { e with id := e.id } = e := by cases e; rfl
    rw [hid]
    exact ReviewHeadFailedSol.duplicate_keeps _ e he

theorem two_return_starts :
    countStarts "b" (returnWork ReviewModelSol.capped 0 0 default "" false default default).effects = 1 ∧
    countStarts "b" (duplicateReturnStarts ReviewModelSol.capped 0 0 default "" false default default).effects = 2 := by
  decide

def wrongClaims : ReturnFn := fun st ti rt c reason round ended worked =>
  let out := returnWork st ti rt c reason round ended worked
  { out with effects := out.effects.map fun e => { e with tell := { e.tell with claim := "unrelated-claim" } } }

/-- Control: required claim recipients are already bound by CapSeen and cannot all be replaced. -/
theorem wrong_required_claims_are_refused : ¬ ReturnRule wrongClaims := by
  intro h
  have hc : Counts (ReviewModelSol.capped.s.tasks.getD 0 default) 0 false := by
    right
    exact ⟨by decide, Or.inl (by decide)⟩
  have hcap := (h ReviewModelSol.capped 0 0 default "" false default default (by decide) (by decide) (by decide)
    (by decide) (by decide) (by unfold ImplementsAtSteps; decide) (by unfold Working; decide)
    (fun h => absurd h (by decide))).2.2.2.2.2.2.2.2.2 hc (by decide) (by decide)
  exact absurd hcap (by unfold CapSeen; decide)

#print axioms wrong_starts_satisfy_return_rule
#print axioms duplicate_starts_satisfy_return_rule
#print axioms wrong_required_claims_are_refused

end Workflow.Faults.ReviewReturnSol
