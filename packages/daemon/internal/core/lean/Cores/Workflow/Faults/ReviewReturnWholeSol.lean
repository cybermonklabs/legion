import Cores.Workflow.Rows.ReturnWhole

/-! Whole-return re-check: adjacency and episode do not specify an obligation's payload. -/
namespace Workflow.Faults.ReviewReturnWholeSol

open Workflow Workflow.Rows Workflow.Rows.FailedFix Workflow.Rows.HeadFailed Workflow.Rows.ReturnRule

/-- Keep the episode, but erase the obligation's actual identity, owner, bound and deadline. -/
def poisonOpen (e : Effect) : Effect :=
  { e with «open» := if e.kind == EffectOpen then { e.«open» with kind := "wrong-kind", subject := "wrong-subject", owner := "wrong-owner", workLimit := Core.StartBound, «until» := 1 } else e.«open» }

theorem poison_episode (e : Effect) : (poisonOpen e).«open».episode = e.«open».episode := by
  unfold poisonOpen
  split <;> rfl

theorem poison_non_open (e : Effect) (h : e.kind ≠ EffectOpen) : poisonOpen e = e := by
  have hb : (e.kind == EffectOpen) = false := by simpa using h
  simp only [poisonOpen, hb, Bool.false_eq_true, ↓reduceIte]

theorem poison_cap_identity {e : Effect} (h : isCap e = true) : poisonOpen e = e := by
  apply poison_non_open
  intro hk
  simp [isCap, hk, EffectOpen, EffectPost, EffectTell, EffectNotice] at h

theorem poison_counts (l : List Effect) :
    countDefects (l.map poisonOpen) = countDefects l ∧
    (∀ id, countStarts id (l.map poisonOpen) = countStarts id l) := by
  constructor
  · simp only [countDefects, List.countP_map]; rfl
  · intro id
    simp only [countStarts, List.countP_map]; rfl

theorem poison_wrong_count (sp : StartSpec) (l : List Effect) :
    (l.map poisonOpen).countP (wrongStart sp) = l.countP (wrongStart sp) := by
  rw [List.countP_map]
  rfl

theorem poison_cap_count (l : List Effect) : (l.map poisonOpen).countP isCap = l.countP isCap := by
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

theorem poison_cap_seen {owner : String} {t : Task} {b : Bool} {agents : List CapAgent} {l : List Effect}
    (h : CapSeen owner t b agents l) : CapSeen owner t b agents (l.map poisonOpen) := by
  obtain ⟨⟨e, he, hk, hn, ho, ht⟩, hmore⟩ := h
  refine ⟨⟨poisonOpen e, List.mem_map.mpr ⟨e, he, rfl⟩, hk, hn, ho, ht⟩, fun hb => ?_⟩
  obtain ⟨⟨p, hp, hpk⟩, hall⟩ := hmore hb
  refine ⟨⟨poisonOpen p, List.mem_map.mpr ⟨p, hp, rfl⟩, hpk⟩, fun a ha => ?_⟩
  obtain ⟨q, hq, hqk, hqc, hqt⟩ := hall a ha
  exact ⟨poisonOpen q, List.mem_map.mpr ⟨q, hq, rfl⟩, hqk, hqc, hqt⟩

def poisonedReturn : ReturnFn := fun st ti rt c reason round ended worked =>
  let out := returnWork st ti rt c reason round ended worked
  { out with effects := out.effects.map poisonOpen }

theorem poisoned_return_rule : ReturnRule poisonedReturn := by
  intro st ti rt c reason round ended worked hti hfirst himp hok hN hsteps hw hwrt
  obtain ⟨hd, hp, hc1, hc0, hs, hdef, hf, he, hn, hcap⟩ :=
    return_rule st ti rt c reason round ended worked hti hfirst himp hok hN hsteps hw hwrt
  refine ⟨hd, hp, hc1, hc0, ?_, ?_, hf, poison_ends he, ?_, ?_⟩
  · change starts _ st < countStarts _ ((returnWork st ti rt c reason round ended worked).effects.map poisonOpen)
    rw [(poison_counts _).2]
    exact hs
  · change countDefects ((returnWork st ti rt c reason round ended worked).effects.map poisonOpen) = defects st
    rw [(poison_counts _).1]
    exact hdef
  · intro hkind
    obtain ⟨e, he, hk, hn⟩ := hn hkind
    exact ⟨poisonOpen e, List.mem_map.mpr ⟨e, he, rfl⟩, hk, hn⟩
  · intro hcounts hmerge hlimit
    exact poison_cap_seen (hcap hcounts hmerge hlimit)

theorem poisoned_return_exact : ReturnExactR2 poisonedReturn := by
  intro st ti rt c reason round ended worked hti hfirst himp hok hN hsteps hw hwrt
  obtain ⟨hs, hw, ho, hcap⟩ :=
    returnExact_r2 return_exact st ti rt c reason round ended worked hti hfirst himp hok hN hsteps hw hwrt
  refine ⟨fun id => ?_, ?_, fun h => poison_opens (ho h), fun hn => ?_⟩
  · change countStarts id ((returnWork st ti rt c reason round ended worked).effects.map poisonOpen) = _
    rw [(poison_counts _).2]
    exact hs id
  · change ((returnWork st ti rt c reason round ended worked).effects.map poisonOpen).countP _ = _
    rw [poison_wrong_count]
    exact hw
  · obtain ⟨hy, hncap⟩ := hcap hn
    constructor
    · intro hdc
      obtain ⟨hcount, hmem⟩ := hy hdc
      constructor
      · change ((returnWork st ti rt c reason round ended worked).effects.map poisonOpen).countP isCap = _
        rw [poison_cap_count]
        exact hcount
      · intro e he
        obtain ⟨i, hi⟩ := hmem e he
        have hid : poisonOpen { e with id := i } = { e with id := i } :=
          poison_cap_identity (capTells_cap _ _ _ e he)
        refine ⟨i, ?_⟩
        rw [← hid]
        exact List.mem_map.mpr ⟨_, hi, rfl⟩
    · intro hdc
      change ((returnWork st ti rt c reason round ended worked).effects.map poisonOpen).countP isCap = _
      rw [poison_cap_count]
      exact hncap hdc

theorem poisoned_satisfies_whole : ReturnWholeR2 poisonedReturn := ⟨poisoned_return_rule, poisoned_return_exact⟩

def capped : Stepping := { s := { refixing with roundCap := 1 }, effects := [], «at» := 200 }

theorem corrupt_open_payload_present :
    let out := poisonedReturn capped 0 0 default "" false default default
    out.effects.any (fun e => e.kind == EffectOpen && e.«open».kind == "wrong-kind" &&
      e.«open».subject == "wrong-subject" && e.«open».owner == "wrong-owner" &&
      e.«open».workLimit == Core.StartBound && e.«open».«until» == 1) = true := by
  decide

#print axioms poisoned_satisfies_whole
#print axioms corrupt_open_payload_present

end Workflow.Faults.ReviewReturnWholeSol
