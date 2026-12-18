import Cores.Close.Faults.RuleFaults

/-!
# `Close.RuleCases`: the table the Go port of the five rules is held to

Each case is a named fact with the answer of the judge before the rules, `closeWaitOf` of
`copyFacts` (the facts as the engine gave them to it), and the ruled answer, each checked by
`decide`. Where a rule changes the answer, the case shows both answers. Where it moves a rule
without changing the answer (CL-24), the case shows that the two agree. Go's comparison
(`internal/record/leancopy`, `closeCases`) judges the same facts with `record.CloseWaitOf` and the
ruled judge, and `record`'s `TestTheCloseJudgeMeetsTheRuleCases` holds the Go to each ruled answer.
-/

namespace Close.RuleCases

open Close Close.Rules Close.Faults.RuleFaults

/-- Nothing holds: the judge before the rules and the ruled judge both close. -/
theorem case_clean : (Close.closeWaitOf clean.copyFacts).done = true ∧ (Rules.closeWaitOf clean).done = true := by
  decide

/-- CL-1: an approved check block the answer does not list. The judge before the rules closes; the ruled judge holds
on `c1` and tells of it. -/
theorem case_unlisted :
    (Close.closeWaitOf Unlisted.witness.copyFacts).done = true ∧
      (Rules.closeWaitOf Unlisted.witness).unlisted = ["c1"] ∧ (Rules.closeWaitOf Unlisted.witness).tell = ["c1"] := by
  decide

/-- CL-1: told before and still missing: held, not told again. -/
theorem case_unlisted_told :
    (Rules.closeWaitOf { Unlisted.witness with told := ["c1"] }).unlisted = ["c1"] ∧
      (Rules.closeWaitOf { Unlisted.witness with told := ["c1"] }).tell = [] := by
  decide

/-- CL-5: a `null` answer. The judge before the rules closes; the ruled judge is unread. -/
theorem case_null :
    (Close.closeWaitOf Null.witness.copyFacts).done = true ∧ (Rules.closeWaitOf Null.witness).unread = true := by
  decide

/-- CL-18/20: no entry, and a read of another generation. The judge before the rules closes; the ruled judge is unread. -/
theorem case_time_only :
    (Close.closeWaitOf TimeOnly.witness.copyFacts).done = true ∧ (Rules.closeWaitOf TimeOnly.witness).unread = true := by
  decide

/-- CL-18/20's migration: an issue stored with no entry, whose read of its own generation began
after the deploy. Unread as an earlier release stored it, done as the migration writes it. -/
theorem case_migrated :
    let f : Facts := { clean with entered := Time.zero, enteredGeneration := 0 }
    let g : Facts := { f with entered := ⟨3, 0⟩, enteredGeneration := f.generation }
    (Rules.closeWaitOf f).unread = true ∧ Migrated ⟨3, 0⟩ f g ∧ (Rules.closeWaitOf g).done = true := by
  decide

/-- CL-24: an open result-triggered assessment that no corrective merge replaced holds in both. -/
theorem case_assessment_open :
    (Close.closeWaitOf Prefiltered.witness.copyFacts).production = ProductionOpen ∧
      (Rules.closeWaitOf Prefiltered.witness).production = ProductionOpen := by
  decide

/-- CL-24: a replaced assessment (the next change followed pull request 1, and the generation then
merged pull request 2) is left out in both: before the rules ahead of the judge, ruled inside it. -/
theorem case_assessment_replaced :
    let f : Facts :=
      { clean with merge := ⟨2, "h2", "m2", "main", "o/r", Time.zero⟩, productionOn := true, followsNumber := 1,
                   followsRepo := "o/r",
                   production := [⟨"o/r", 2, "m2", some ⟨6, 0⟩, CheckRecorded, 2, 0⟩, ⟨"o/r", 1, "m1", none, "", 2, 1⟩] }
    (Close.closeWaitOf f.copyFacts).production = "" ∧ (Rules.closeWaitOf f).production = "" := by
  decide

/-- CL-27: an open check row whose check the answer does not list. The judge before the rules closes; the ruled judge
holds on the row. -/
theorem case_check_reason :
    (Close.closeWaitOf CheckReason.witness.copyFacts).done = true ∧
      (Rules.closeWaitOf CheckReason.witness).defects = ["3"] := by
  decide

/-- CL-27: an open production row while production checking is off. The judge before the rules closes; the ruled judge
holds on the row. -/
theorem case_production_row_off :
    let f : Facts := { clean with defects := [⟨4, DefectKindProduction, "", none, none⟩] }
    (Close.closeWaitOf f.copyFacts).done = true ∧ (Rules.closeWaitOf f).defects = ["4"] := by
  decide

/-- An answer that lists `c1`, an after_merge check of m1 that Dispatch answers yes for. -/
def passingC1 : CheckReadAnswer :=
  ⟨[⟨"c1", CheckAfterMerge, [], "", [⟨BasisBranch, "", "", "main", "m1", false⟩], ⟨PassStandsYes, "", [], ["r1"], "m1"⟩⟩],
    none, none, []⟩

/-- CL-27: an open check row whose check the answer lists, counted and passing, holds nothing. -/
theorem case_check_reason_answered :
    (Rules.closeWaitOf { clean with read := some ⟨2, ⟨5, 0⟩, "", .decoded passingC1⟩,
                                    defects := [⟨3, DefectKindCheck, "c1", none, none⟩] }).done = true := by
  decide

/-! ## The axioms check -/

/-- info: 'Close.RuleCases.case_clean' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_clean
/-- info: 'Close.RuleCases.case_unlisted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_unlisted
/-- info: 'Close.RuleCases.case_unlisted_told' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_unlisted_told
/-- info: 'Close.RuleCases.case_null' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_null
/-- info: 'Close.RuleCases.case_time_only' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_time_only
/-- info: 'Close.RuleCases.case_migrated' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_migrated
/-- info: 'Close.RuleCases.case_assessment_open' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_assessment_open
/-- info: 'Close.RuleCases.case_assessment_replaced' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_assessment_replaced
/-- info: 'Close.RuleCases.case_check_reason' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_check_reason
/-- info: 'Close.RuleCases.case_production_row_off' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_production_row_off
/-- info: 'Close.RuleCases.case_check_reason_answered' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_check_reason_answered

end Close.RuleCases
