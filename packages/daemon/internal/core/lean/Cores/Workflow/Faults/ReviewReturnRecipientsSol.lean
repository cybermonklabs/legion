import Cores.Workflow.Rows.ReturnRule
import Cores.Workflow.Faults.ReviewModelSol

/-! Required cap claims are bound, but the contract does not exclude an extra recipient. -/
namespace Workflow.Faults.ReviewReturnRecipientsSol

open Workflow Workflow.Rows Workflow.Rows.FailedFix Workflow.Rows.HeadFailed Workflow.Rows.ReturnRule

def unrelatedTell (task : String) : Effect :=
  { (default : Effect) with kind := EffectTell, tell := { claim := "foreign-claim", role := "unrelated-role", task, why := "Extra cap notification." } }

def extraRecipient : ReturnFn := fun st ti rt c reason round ended worked =>
  let out := returnWork st ti rt c reason round ended worked
  { out with effects := unrelatedTell (st.s.tasks.getD ti default).id :: out.effects }

theorem prefix_counts (task : String) (l : List Effect) :
    countDefects (unrelatedTell task :: l) = countDefects l ∧
    (∀ id, countStarts id (unrelatedTell task :: l) = countStarts id l) := by
  constructor
  · simp [countDefects, unrelatedTell, isDefect, EffectTell, EffectRecordDefect]
  · intro id
    simp [countStarts, unrelatedTell, isStart, EffectTell, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]

theorem prefix_ends (task : String) {l : List Effect} {d : Int64} (h : EndsFailed l d) :
    EndsFailed (unrelatedTell task :: l) d := by
  obtain ⟨e, he, hk, hr, hd⟩ := h
  exact ⟨e, by simp only [List.getLast?_cons, he, Option.getD_some], hk, hr, hd⟩

theorem extra_recipient_satisfies_return_rule : ReturnRule extraRecipient := by
  intro st ti rt c reason round ended worked hti hfirst himp hok hN hsteps hw hwrt
  obtain ⟨hd, hp, hc1, hc0, hs, hdef, hf, he, hn, hcap⟩ :=
    return_rule st ti rt c reason round ended worked hti hfirst himp hok hN hsteps hw hwrt
  refine ⟨hd, hp, hc1, hc0, ?_, ?_, hf, prefix_ends _ he, ?_, ?_⟩
  · change starts _ st < countStarts _ (unrelatedTell _ :: _)
    rw [(prefix_counts _ _).2]
    exact hs
  · change countDefects (unrelatedTell _ :: _) = defects st
    rw [(prefix_counts _ _).1]
    exact hdef
  · intro hkind
    obtain ⟨e, he, hk, hn⟩ := hn hkind
    exact ⟨e, List.mem_cons_of_mem _ he, hk, hn⟩
  · intro hcounts hmerge hlimit
    apply capSeen_lift (hcap hcounts hmerge hlimit)
    intro e he
    refine ⟨e.id, ?_⟩
    have hid : { e with id := e.id } = e := by cases e; rfl
    rw [hid]
    exact List.mem_cons_of_mem (unrelatedTell (st.s.tasks.getD ti default).id) he

theorem extra_claim_receives_a_tell :
    (returnWork ReviewModelSol.capped 0 0 default "" false default default).effects.any
      (fun e => e.kind == EffectTell && e.tell.claim == "foreign-claim") = false ∧
    (extraRecipient ReviewModelSol.capped 0 0 default "" false default default).effects.any
      (fun e => e.kind == EffectTell && e.tell.claim == "foreign-claim") = true := by
  decide

#print axioms extra_recipient_satisfies_return_rule
#print axioms extra_claim_receives_a_tell

end Workflow.Faults.ReviewReturnRecipientsSol
