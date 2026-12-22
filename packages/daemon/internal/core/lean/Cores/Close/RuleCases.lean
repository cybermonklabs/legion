import Cores.Close.Faults.RuleFaults

/-!
# `Close.RuleCases`: the table the Go port of the five rules is held to

Each case fixes an outcome of `Rules.closeWaitOf`. `Faults/RuleFaults` checks how a judge with a
broken rule fares on the same inputs. The Go comparison and `TestTheCloseJudgeMeetsTheRuleCases`
check the corresponding cases against `record.CloseWaitOf`.
-/

namespace Close.RuleCases

open Close Close.Rules Close.Faults.RuleFaults

/-- Nothing holds, so the judge closes. -/
theorem case_clean : (Rules.closeWaitOf clean).done = true := by
  decide

/-- CL-1: the judge holds on the approved check `c1` that the answer does not list and tells of it. -/
theorem case_unlisted :
    (Rules.closeWaitOf Unlisted.witness).done = false ∧
      (Rules.closeWaitOf Unlisted.witness).unlisted = ["c1"] ∧ (Rules.closeWaitOf Unlisted.witness).tell = ["c1"] := by
  decide

/-- CL-1: told before and still missing: held, not told again. -/
theorem case_unlisted_told :
    (Rules.closeWaitOf { Unlisted.witness with told := ["c1"] }).unlisted = ["c1"] ∧
      (Rules.closeWaitOf { Unlisted.witness with told := ["c1"] }).tell = [] := by
  decide

/-- CL-5: a `null` answer is unread. -/
theorem case_null :
    (Rules.closeWaitOf Null.witness).unread = true ∧ (Rules.closeWaitOf Null.witness).done = false := by
  decide

/-- CL-18/20: no entry and a read of another generation. The answer is unread. -/
theorem case_time_only :
    (Rules.closeWaitOf TimeOnly.witness).unread = true ∧ (Rules.closeWaitOf TimeOnly.witness).done = false := by
  decide

/-- CL-18/20's migration: an issue stored with no entry, whose read of its own generation began
after the deploy. Unread as an earlier release stored it, done as the migration writes it. -/
theorem case_migrated :
    let f : Facts := { clean with entered := Time.zero, enteredGeneration := 0 }
    let g := stampEntry ⟨3, 0⟩ f
    (Rules.closeWaitOf f).unread = true ∧ Migrated ⟨3, 0⟩ f g ∧ (Rules.closeWaitOf g).done = true := by
  decide

/-- CL-24: an open result-triggered assessment that no corrective merge replaced holds. -/
theorem case_assessment_open :
    (Rules.closeWaitOf Prefiltered.witness).production = ProductionOpen := by
  decide

/-- CL-24: the production term leaves out an assessment that a corrective merge replaced. -/
theorem case_assessment_replaced :
    let f : Facts :=
      { clean with merge := ⟨2, "h2", "m2", "main", "o/r", Time.zero⟩, productionOn := true, followsNumber := 1,
                   followsRepo := "o/r",
                   production := [⟨"o/r", 2, "m2", some ⟨6, 0⟩, CheckRecorded, 2, 0⟩, ⟨"o/r", 1, "m1", none, "", 2, 1⟩] }
    (Rules.closeWaitOf f).production = "" := by
  decide

/-- CL-27: no approval and no result cannot answer the open check row. -/
theorem case_check_reason :
    (Rules.closeWaitOf CheckReason.witness).defects = ["3"] := by
  decide

/-- CL-27: an open production row holds while production checking is off. -/
theorem case_production_row_off :
    let f : Facts := { clean with defects := [⟨4, DefectKindProduction, "", none, none⟩] }
    (Rules.closeWaitOf f).defects = ["4"] := by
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

/-- The later close in `TestAnApprovedVersionThatRemovesTheCarriedChecksEndsTheChange`: a counted
read of the approved removal can close, but an unapproved removal or omitted check cannot. -/
theorem case_approved_check_removal :
    (Rules.closeWaitOf CheckReason.approvedRemoval).done = true ∧
    (Rules.closeWaitOf CheckReason.noApprovedVersion).done = false ∧
    (Rules.closeWaitOf CheckReason.omittedApprovedCheck).defects = ["3"] := by
  decide

/-- An approved removal answers the reason even with an obsolete failing result. The counted
result remains independently in the check waits, so the judge still cannot close. -/
theorem case_approved_removal_with_obsolete_result :
    let check : CheckBlock := ⟨"c9", CheckAfterMerge, [], "",
      [⟨BasisBranch, "", "", "main", "m1", false⟩], ⟨PassStandsNo, ReasonFail, [], [], ""⟩⟩
    let facts := CheckReason.withAnswer ⟨[check], none, some ⟨2, [], []⟩, []⟩
    let wait := Rules.closeWaitOf facts
    wait.defects = [] ∧ wait.checks.length = 1 ∧ wait.unread = false ∧ wait.done = false := by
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
