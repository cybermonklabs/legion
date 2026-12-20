import Cores.Workflow.Rows.ReturnWhole
import Cores.Workflow.Faults.ReviewReturnSol

/-! Whole-return re-check: adjacency and episode do not specify an obligation's payload. `poisonedReturn` is the copy's
`returnWork` where the task's work is on main, which `ReturnRule` names whole, and rewrites every open elsewhere. -/
namespace Workflow.Faults.ReviewReturnWholeSol

open Workflow Workflow.Rows Workflow.Rows.ReturnRule Workflow.Faults.ReviewReturnSol

/-- Keep the episode, but erase the obligation's actual identity, owner, bound and deadline. -/
def poisonOpen (e : Effect) : Effect :=
  { e with «open» := if e.kind == EffectOpen then { e.«open» with kind := "wrong-kind", subject := "wrong-subject", owner := "wrong-owner", workLimit := Core.StartBound, «until» := 1 } else e.«open» }

theorem poison_episode (e : Effect) : (poisonOpen e).«open».episode = e.«open».episode := by
  unfold poisonOpen
  split <;> rfl

theorem poison_count (id : String) (l : List Effect) :
    (l.map poisonOpen).countP (isStart id) = l.countP (isStart id) := by
  simp only [List.countP_map]; rfl

theorem poison_wrong_count (sp : StartSpec) (l : List Effect) :
    (l.map poisonOpen).countP (wrongStart sp) = l.countP (wrongStart sp) := by
  rw [List.countP_map]
  rfl

theorem poison_opens {l : List Effect} (h : OpensAfter l) : OpensAfter (l.map poisonOpen) := by
  intro k e he hk
  rw [List.getElem?_map] at he
  cases hsrc : l[k]? with
  | none => simp [hsrc] at he
  | some a =>
    simp only [hsrc, Option.map_some, Option.some.injEq] at he
    subst e
    obtain ⟨o, ho, hok, hep⟩ := h k a hsrc hk
    refine ⟨poisonOpen o, by simp only [List.getElem?_map, ho, Option.map_some], hok, ?_⟩
    rw [poison_episode]
    exact hep

theorem poison_ends {l : List Effect} {d : Int64} (h : EndsFailed l d) : EndsFailed (l.map poisonOpen) d := by
  obtain ⟨e, he, hk, hr, hd⟩ := h
  exact ⟨poisonOpen e, by simp only [List.getLast?_map, he, Option.map_some], hk, hr, hd⟩

def poisonedReturn : ReturnFn := fun st ti rt c reason ended worked =>
  let out := returnWork st ti rt c reason ended worked
  if onMain (st.s.tasks.getD ti default) then out else { out with effects := out.effects.map poisonOpen }

theorem poisoned_return_rule : ReturnRule poisonedReturn := by
  intro st ti rt c reason ended worked hti hfirst himp hok hN hsteps hw hwrt
  simp only []
  rcases return_rule st ti rt c reason ended worked hti hfirst himp hok hN hsteps hw hwrt with
    ⟨hm, hout⟩ | ⟨hm, hd, hp, hs, hc0, he, hn⟩
  · exact Or.inl ⟨hm, (ite_eq_left hm).trans hout⟩
  have hP : poisonedReturn st ti rt c reason ended worked =
      { returnWork st ti rt c reason ended worked with
        effects := (returnWork st ti rt c reason ended worked).effects.map poisonOpen } :=
    ite_eq_right (Bool.eq_false_iff.mp hm)
  rw [hP]
  refine Or.inr ⟨hm, hd, hp, ?_, hc0, poison_ends he, ?_⟩
  · change starts _ st < ((returnWork st ti rt c reason ended worked).effects.map poisonOpen).countP (isStart _)
    rw [poison_count]
    exact hs
  · intro hkind
    obtain ⟨e, he, hk, hn⟩ := hn hkind
    exact ⟨poisonOpen e, List.mem_map.mpr ⟨e, he, rfl⟩, hk, hn⟩

theorem poisoned_return_exact : ReturnExactR2 poisonedReturn := by
  intro st ti rt c reason ended worked hti hfirst himp hok hN hsteps hw hwrt
  simp only []
  rcases returnExact_r2 return_exact st ti rt c reason ended worked hti hfirst himp hok hN hsteps hw hwrt with
    ⟨hm, hout⟩ | ⟨hm, hs, hw, ho⟩
  · exact Or.inl ⟨hm, (ite_eq_left hm).trans hout⟩
  have hP : poisonedReturn st ti rt c reason ended worked =
      { returnWork st ti rt c reason ended worked with
        effects := (returnWork st ti rt c reason ended worked).effects.map poisonOpen } :=
    ite_eq_right (Bool.eq_false_iff.mp hm)
  rw [hP]
  refine Or.inr ⟨hm, fun id => ?_, ?_, fun h => poison_opens (ho h)⟩
  · change ((returnWork st ti rt c reason ended worked).effects.map poisonOpen).countP (isStart id) = _
    rw [poison_count]
    exact hs id
  · change ((returnWork st ti rt c reason ended worked).effects.map poisonOpen).countP _ = _
    rw [poison_wrong_count]
    exact hw

theorem poisoned_satisfies_whole : ReturnWholeR2 poisonedReturn := ⟨poisoned_return_rule, poisoned_return_exact⟩

theorem corrupt_open_payload_present :
    let out := poisonedReturn fixing 0 0 default "" default default
    out.effects.any (fun e => e.kind == EffectOpen && e.«open».kind == "wrong-kind" &&
      e.«open».subject == "wrong-subject" && e.«open».owner == "wrong-owner" &&
      e.«open».workLimit == Core.StartBound && e.«open».«until» == 1) = true := by
  decide

/--
info: 'Workflow.Faults.ReviewReturnWholeSol.poisoned_satisfies_whole' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms poisoned_satisfies_whole
/--
info: 'Workflow.Faults.ReviewReturnWholeSol.corrupt_open_payload_present' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms corrupt_open_payload_present

end Workflow.Faults.ReviewReturnWholeSol
