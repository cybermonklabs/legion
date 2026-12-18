import Cores.Close.Wait

/-!
# `Close.Guarantee`: an issue closes by itself only when every agreed check passed

Guarantee 7b over the copy of `record.CloseWaitOf`, in the three statements LEGION agreed:

1. `closeWaitOf_sound`: a done wait (`CloseWait.done`) says (`DoneMeans`) that the newest check read
   answered and began after the issue's newest entry into verifying; that every check the answer
   lists counts for the newest merge, read at a block of its own id that Dispatch answers yes for;
   that each check block of the approved version is in the current version as it was approved;
   that, where the project runs a production check, a check of the newest merge is among the
   generation's and each of them closed as recorded; that every open defect row is a check's or a
   production check's fail reason, which the terms before answer, so no other defect and no request
   is open; and that nothing is beneath, no child is open, no pull request holds the close and no
   next change is open.
2. Statement 1 quantifies over every check the answer lists, with no filter. It rests on one reader
   contract, Dispatch's (`ListsEveryCheck`): the answer lists a check of each check block of the
   current version of the Verification document. Under it, `every_agreed_check_passed`: each check
   block of the approved version has a check in the answer that counts and passes.
3. `manual_close_not_counted`: the judge reads the facts alone (`ReadsFactsOnly judge`). An
   `IssueAtClose` is the issue as the engine holds it beside them, its status in Dispatch, its
   phase and who closed it among them, and two issues of the same facts are judged alike.
   `CloseFacts` copies every field of Go's `record.CloseFacts`, none of them the issue's own
   status, and Go's `TestCloseFactsFields` holds that list of fields.

The answer the copy reads is Go's decode of the stored read (`Close.Types`), which nothing here
proves. `check_reason_answered_by_read` shows the reading of "no open defect" statement 1 takes, as
`CloseWaitOf` does: an open row of a check's fail reason does not hold a close the newest read
answers.
-/

namespace Close

/-! ## The statements -/

/-- Statement 1's conclusion: what a done wait says of the facts it was judged on. -/
def DoneMeans (f : CloseFacts) : Prop :=
  (∃ r answer, f.read = some r ∧ r.failure = "" ∧ r.answer = some answer ∧ r.readAt.after f.entered = true ∧
    (∀ c ∈ answer.results, ∃ x, f.readAtNewestMerge c answer = (some x, true) ∧ x.blockID = c.blockID ∧
      x.passStands.answer = PassStandsYes) ∧
    (∀ a ∈ answer.approval, a.version ≠ 0 → ∀ b ∈ a.approved, b.type = CheckBlockType →
      ∃ n, currentCheck a.current b.id = some n ∧ sameCheckBlock b n = true)) ∧
  (f.productionOn = true →
    (∃ c ∈ f.production, c.generation ≠ 0 ∧ c.generation = f.generation ∧ c.countsFor f.generation f.merge = true) ∧
    ∀ c ∈ f.production, c.generation ≠ 0 → c.generation = f.generation →
      c.closedAt.isSome = true ∧ c.outcome = CheckRecorded) ∧
  (∀ d ∈ f.defects, d.isOpen = true → d.kind = DefectKindCheck ∨ d.kind = DefectKindProduction) ∧
  f.beneath = [] ∧ f.openChildren = [] ∧ f.pullRequests = [] ∧ f.openChange = false

/-- Statement 1 of a judge: each done wait it answers means `DoneMeans`. -/
def Sound (judge : CloseFacts → CloseWait) : Prop :=
  ∀ f, (judge f).done = true → DoneMeans f

/-- Dispatch's reader contract: the answer lists a check of each check block of the current version
of the Verification document. -/
def ListsEveryCheck (answer : CheckReadAnswer) : Prop :=
  ∀ a ∈ answer.approval, ∀ b ∈ a.current, b.type = CheckBlockType → ∃ c ∈ answer.results, c.blockID = b.id

/-- The issue as the engine holds it at its close: the facts the close reads, and beside them its
status in Dispatch, its phase and who closed it, where a person did. -/
structure IssueAtClose where
  facts : CloseFacts
  status : String
  phase : String
  closedBy : String

/-- The engine's judge of an issue's close: `CloseWaitOf` of the facts. -/
def judge (i : IssueAtClose) : CloseWait := closeWaitOf i.facts

/-- Statement 3 of a judge over the issue: two issues of the same facts are judged alike, whatever
their status, phase or closer. -/
def ReadsFactsOnly (judge : IssueAtClose → CloseWait) : Prop :=
  ∀ i j : IssueAtClose, i.facts = j.facts → judge i = judge j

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

theorem freshAnswer_some {f : CloseFacts} {answer : CheckReadAnswer} (h : f.freshAnswer = some answer) :
    ∃ r, f.read = some r ∧ r.failure = "" ∧ r.answer = some answer ∧ r.readAt.after f.entered = true := by
  unfold CloseFacts.freshAnswer at h
  cases hr : f.read with
  | none => simp [hr] at h
  | some r =>
    rw [hr] at h
    by_cases hf : r.failure = ""
    · by_cases ha : r.readAt.after f.entered = true
      · simp only [hf, ha, bne_self_eq_false, Bool.not_true, Bool.or_false, Bool.false_eq_true, ite_false] at h
        exact ⟨r, rfl, hf, h, ha⟩
      · simp [ha] at h
    · simp [hf] at h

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

theorem defects_closed {ds : List Defect} (hd : defectIds ds = []) (hr : requestIds ds = []) :
    ∀ d ∈ ds, d.isOpen = true → d.kind = DefectKindCheck ∨ d.kind = DefectKindProduction := by
  intro d hmem hopen
  rw [defectIds, List.filterMap_eq_nil_iff] at hd
  rw [requestIds, List.filterMap_eq_nil_iff] at hr
  have h1 := hd d hmem
  have h2 := hr d hmem
  by_cases hc : d.kind = DefectKindCheck
  · exact Or.inl hc
  · by_cases hp : d.kind = DefectKindProduction
    · exact Or.inr hp
    · by_cases hq : d.kind = DefectKindRequest
      · simp [hopen, hq, DefectKindRequest, DefectKindCheck, DefectKindProduction] at h2
      · simp [hopen, hc, hp, hq] at h1

theorem readAtMergeHead_block {f : CloseFacts} {c x : CheckBlock} {m : Option (List CheckBlock)} {b : Bool}
    (h : f.readAtMergeHead c m = (some x, b)) : x.blockID = c.blockID := by
  unfold CloseFacts.readAtMergeHead at h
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

/-! ## Statement 1 -/

theorem closeWaitOf_sound : Sound closeWaitOf := by
  intro f hdone
  cases hfa : f.freshAnswer with
  | none => simp [closeWaitOf, hfa, CloseWait.done] at hdone
  | some answer =>
    simp only [closeWaitOf, hfa, CloseWait.done, Bool.and_eq_true, Bool.not_eq_true', List.isEmpty_iff,
      beq_iff_eq, and_assoc] at hdone
    obtain ⟨hben, hch, hpr, hck, hun, hur, hprod, hdef, hreq, hoc⟩ := hdone
    obtain ⟨r, hr, hf, ha, haf⟩ := freshAnswer_some hfa
    refine ⟨⟨r, answer, hr, hf, ha, haf, ?_, approved_kept hun⟩, fun hon => production_holds hprod hon,
      defects_closed hdef hreq, hben, hch, hpr, hoc⟩
    intro c hc
    obtain ⟨x, hx, hy⟩ := checks_pass hck hur c hc
    exact ⟨x, hx, readAtNewestMerge_block hx, hy⟩

/-! ## Statement 2 -/

theorem every_agreed_check_passed (f : CloseFacts) (answer : CheckReadAnswer)
    (contract : ListsEveryCheck answer) (fresh : f.freshAnswer = some answer)
    (done : (closeWaitOf f).done = true) :
    ∀ a ∈ answer.approval, a.version ≠ 0 → ∀ b ∈ a.approved, b.type = CheckBlockType →
      ∃ c ∈ answer.results, c.blockID = b.id ∧ ∃ x, f.readAtNewestMerge c answer = (some x, true) ∧
        x.blockID = b.id ∧ x.passStands.answer = PassStandsYes := by
  intro a ha hv b hb ht
  obtain ⟨⟨r, answer', hr, -, ha', -, hchecks, hkept⟩, -⟩ := closeWaitOf_sound f done
  obtain ⟨r', hr', -, ha'', -⟩ := freshAnswer_some fresh
  have hsame : answer' = answer := by
    rw [hr] at hr'
    cases hr'
    rw [ha'] at ha''
    cases ha''
    rfl
  subst hsame
  obtain ⟨n, hn, -⟩ := hkept a ha hv b hb ht
  obtain ⟨hmem, htype, hid⟩ := currentCheck_some hn
  obtain ⟨c, hc, hcid⟩ := contract a ha n hmem htype
  obtain ⟨x, hx, hxid, hyes⟩ := hchecks c hc
  exact ⟨c, hc, hcid.trans hid, x, hx, hxid.trans (hcid.trans hid), hyes⟩

/-! ## Statement 3 -/

theorem manual_close_not_counted : ReadsFactsOnly judge := by
  intro i j h
  simp [judge, h]

/-! ## The reading of an open defect -/

/-- Facts whose newest read answers no check after the entry, and whose one open row is a check's
fail reason. -/
def answeredReason : CloseFacts :=
  ⟨"", Merge.zero, [], [], Time.zero, [], [], [], some ⟨⟨1, 0⟩, "", some ⟨[], none, none, []⟩⟩, 1, [], false,
    [⟨7, DefectKindCheck, none, none⟩], false⟩

theorem check_reason_answered_by_read :
    (closeWaitOf answeredReason).done = true ∧
      ∃ d ∈ answeredReason.defects, d.isOpen = true ∧ d.kind = DefectKindCheck := by
  refine ⟨by decide, ⟨7, DefectKindCheck, none, none⟩, by simp [answeredReason], by decide, rfl⟩

/-! ## The axioms check: `lake build` fails when a theorem rests on any other axiom -/

/-- info: 'Close.closeWaitOf_sound' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closeWaitOf_sound
/-- info: 'Close.every_agreed_check_passed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms every_agreed_check_passed
/-- info: 'Close.manual_close_not_counted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms manual_close_not_counted
/-- info: 'Close.check_reason_answered_by_read' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms check_reason_answered_by_read

end Close
