import Cores.Close.Wait

/-!
# `Close.Guarantee`: the lemmas of the check rules that guarantee 7b rests on

Guarantee 7b is proved over the close's judge, `Rules.closeWaitOf` (`Close.RulesGuarantee`). The
judge reads its checks, its approval and its production checks by the rules of `Close.Wait`,
unchanged; this module proves what each of those rules gives where it holds nothing: every listed
check counts and passes (`checks_pass`), every approved check block stands (`approved_kept`), the
production checks closed as recorded (`production_holds`), and a read's block is of the check's id
(`readAtNewestMerge_block`). The answer the judge reads is Go's decode of the stored read
(`Close.Types`, `Close.Rules.Answer`), which nothing here proves.
-/

namespace Close

/-! ## The parts of the proof -/

theorem closeCheckOf_pass (c : CheckBlock) :
    (closeCheckOf c).state = CheckStatePass ↔ c.passStands.answer = PassStandsYes := by
  simp only [closeCheckOf]
  split
  · simp_all
  · split
    · rename_i h1 h2
      simp only [beq_iff_eq, Bool.and_eq_true] at h2
      simp [h2.1, CheckStateFail, CheckStatePass, PassStandsNo, PassStandsYes]
    · split
      · simp_all [CheckStateNoResult, CheckStatePass, PassStandsNo, PassStandsYes, PassStandsUnknown]
      · simp_all [CheckStateUnknown, CheckStatePass]

theorem waitOf_pass {r : Option CheckBlock} (h : (waitOf r).state = CheckStatePass) :
    ∃ x, r = some x ∧ x.passStands.answer = PassStandsYes := by
  cases r with
  | none => exact absurd h (by decide)
  | some x => exact ⟨x, rfl, (closeCheckOf_pass x).mp h⟩

theorem checks_pass {f : CloseFacts} {a : CheckReadAnswer}
    (hw : f.waitingChecks a = []) (hu : f.unreadCheck a = false) :
    ∀ c ∈ a.results, ∃ x, f.readAtNewestMerge c a = (some x, true) ∧ x.passStands.answer = PassStandsYes := by
  intro c hc
  have hfresh : (f.readAtNewestMerge c a).2 = true := by
    simp only [CloseFacts.unreadCheck, List.any_eq_false] at hu
    have := hu c hc
    simpa [CloseFacts.checkAtNewestMerge] using this
  have hpass : (waitOf (f.readAtNewestMerge c a).1).state = CheckStatePass := by
    simp only [CloseFacts.waitingChecks, List.filterMap_eq_nil_iff] at hw
    have := hw c hc
    simp only [CloseFacts.checkAtNewestMerge] at this
    by_cases hne : (waitOf (f.readAtNewestMerge c a).1).state = CheckStatePass
    · exact hne
    · simp [hfresh, hne] at this
  obtain ⟨x, hx, hy⟩ := waitOf_pass hpass
  exact ⟨x, Prod.ext hx hfresh, hy⟩

theorem approved_kept {approval : Option CheckApproval} (h : unapprovedSince approval = false) :
    ∀ a ∈ approval, a.version ≠ 0 → ∀ b ∈ a.approved, b.type = CheckBlockType →
      ∃ n, currentCheck a.current b.id = some n ∧ sameCheckBlock b n = true := by
  intro a ha hv b hb ht
  simp only [Option.mem_def] at ha
  subst ha
  simp only [unapprovedSince, unapprovedChecks, Bool.not_eq_false', List.isEmpty_iff] at h
  have hv' : (a.version == 0) = false := by simpa using hv
  simp only [hv', Bool.false_eq_true, ite_false, List.filterMap_eq_nil_iff] at h
  have := h b hb
  cases hc : currentCheck a.current b.id with
  | none => simp [ht, hc] at this
  | some n =>
    refine ⟨n, rfl, ?_⟩
    by_cases hs : sameCheckBlock b n = true
    · exact hs
    · simp [ht, hc, hs] at this

theorem productionCheckState_empty {c : ProductionCheck} (h : productionCheckState c = "") :
    c.closedAt.isSome = true ∧ c.outcome = CheckRecorded := by
  unfold productionCheckState at h
  cases hc : c.closedAt with
  | none => simp [hc, ProductionOpen] at h
  | some t =>
    by_cases ho : c.outcome = CheckRecorded
    · simp [ho]
    · by_cases hd : c.outcome = CheckDefect
      · simp [hc, hd, ProductionDefect, CheckDefect, CheckRecorded] at h
      · simp [hc, ho, hd, ProductionNotRun] at h

theorem production_holds {f : CloseFacts} (h : productionTerm f = "") (hon : f.productionOn = true) :
    (∃ c ∈ f.production, c.generation ≠ 0 ∧ c.generation = f.generation ∧ c.countsFor f.generation f.merge = true) ∧
    ∀ c ∈ f.production, c.generation ≠ 0 → c.generation = f.generation →
      c.closedAt.isSome = true ∧ c.outcome = CheckRecorded := by
  unfold productionTerm at h
  simp only [hon, Bool.not_true, Bool.false_eq_true, ite_false] at h
  generalize hg : f.production.filter (fun c => c.generation != 0 && c.generation == f.generation) = gen at h
  have mem : ∀ c, c ∈ gen ↔ c ∈ f.production ∧ c.generation ≠ 0 ∧ c.generation = f.generation := by
    intro c; rw [← hg]; simp
  by_cases hany : gen.any (fun c => c.countsFor f.generation f.merge) = true
  · simp only [hany, Bool.not_true, Bool.false_eq_true, ite_false] at h
    constructor
    · obtain ⟨c, hc, hcount⟩ := List.any_eq_true.mp hany
      obtain ⟨hp, hz, heq⟩ := (mem c).mp hc
      exact ⟨c, hp, hz, heq, hcount⟩
    · intro c hp hz heq
      have hc : c ∈ gen := (mem c).mpr ⟨hp, hz, heq⟩
      cases hfind : (gen.map productionCheckState).find? (· != "") with
      | none =>
        have := List.find?_eq_none.mp hfind (productionCheckState c) (List.mem_map_of_mem hc)
        exact productionCheckState_empty (by simpa using this)
      | some s =>
        have hs := List.find?_some hfind
        simp only [hfind, Option.getD_some] at h
        simp [h] at hs
  · simp only [Bool.not_eq_true] at hany
    simp only [hany, Bool.not_false, ite_true] at h
    split at h <;> simp [ProductionAwaitingChange, ProductionOpening] at h

theorem readAtMergeHead_block {f : CloseFacts} {c x : CheckBlock} {m : Option (List CheckBlock)} {b : Bool}
    (h : f.readAtMergeHead c m = (some x, b)) : x.blockID = c.blockID := by
  unfold CloseFacts.readAtMergeHead at h
  cases hm : f.checkMerge c with
  | mk merge known =>
    simp only [hm] at h
    by_cases hknown : (!known || merge.head == "") = true
    · simp [hknown] at h
    by_cases hdeferred : (c.passStands.reason == ReasonNotYetDue ||
        (c.passStands.answer == PassStandsUnknown && c.passStands.reason == ReasonReadFailed)) = true
    · simp only [hknown, hdeferred, Bool.false_eq_true, ite_false, ite_true, Prod.mk.injEq, Option.some.injEq] at h
      rw [← h.1]
    by_cases hopen : ((!c.branches.isEmpty ||
        ((f.subjectAtHead c merge).isNone && !f.mergeHeadIsBasis c merge)) &&
        c.passStands.subjects.any (fun subject => !subject.basis.merged)) = true
    · simp [hknown, hdeferred, hopen] at h
    simp only [hknown, hdeferred, hopen, Bool.false_eq_true, ite_false] at h
    repeat' split at h
    all_goals
      first
      | (simp at h; done)
      | (simp only [Prod.mk.injEq, Option.some.injEq] at h; obtain ⟨rfl, -⟩ := h; rfl)
      | (simp only [Prod.mk.injEq, Option.some.injEq] at h; obtain ⟨rfl, -⟩ := h
         rename_i hfind
         have := List.find?_some hfind
         simp only [Bool.and_eq_true, beq_iff_eq] at this
         exact this.1.1)

theorem readAtNewestMerge_block {f : CloseFacts} {c x : CheckBlock} {a : CheckReadAnswer} {b : Bool}
    (h : f.readAtNewestMerge c a = (some x, b)) : x.blockID = c.blockID := by
  unfold CloseFacts.readAtNewestMerge at h
  by_cases h1 : (c.when == CheckAfterMerge) = true
  · simp only [h1, ite_true, Prod.mk.injEq, Option.some.injEq] at h
    rw [← h.1]
  · simp only [h1, Bool.false_eq_true, ite_false] at h
    by_cases h2 : (c.when == CheckDefaultBranch) = true
    · simp only [h2, ite_true] at h
      cases hb : f.mergeBranchBasis c false with
      | none => simp [hb] at h
      | some basis =>
        simp only [hb] at h
        by_cases h3 : (basis.branch == (f.checkMerge c).1.base) = true
        · simp only [h3, ite_true, Prod.mk.injEq, Option.some.injEq] at h
          rw [← h.1]
        · simp only [h3, Bool.false_eq_true, ite_false, Prod.mk.injEq, Option.some.injEq] at h
          rw [← h.1]
    · simp only [h2, Bool.false_eq_true, ite_false] at h
      by_cases h3 : (c.when == CheckBeforeMerge) = true
      · simp only [h3, ite_true] at h
        exact readAtMergeHead_block h
      · simp [h3] at h

theorem currentCheck_some {current : List DocumentBlock} {id : String} {n : DocumentBlock}
    (h : currentCheck current id = some n) : n ∈ current ∧ n.type = CheckBlockType ∧ n.id = id := by
  have hmem := List.mem_of_getLast? h
  simp only [List.mem_filter, Bool.and_eq_true, beq_iff_eq] at hmem
  exact ⟨hmem.1, hmem.2.1, hmem.2.2⟩

end Close
