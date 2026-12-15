import Cores.Workflow.Proofs
import Cores.Workflow.SettleAttest

/-!
# INFRA-6532 R9 with every case read from doc.go and the settle read through `settle_moves`' relation

`ValidReportAdvancesRuleAt` (`Proofs.lean`) reads every case of a report from doc.go, but reads the settle of the
attestations (doc.go lines 651-660) through the copy's own function: `Settles pre out` says `out` is
`settleAttestations pre`. `ValidReportAdvancesRuleSettleAt` is the same statement with the settle read through
`SettlesRule`: `out` is a stepping `A` that, where the tasks' ids are distinct (the contract `settle_moves` takes), meets
`settle_moves`' conclusion (`SettleMovesTo`: the frame, each task's `AttestRule`, and the `SettleChain` of steps the
settle takes). `valid_report_advances_rule_settle` proves it for the copy's `step`, from `valid_report_advances_rule`
and `settle_moves`.

This statement is not stronger than `ValidReportAdvancesRuleAt` unless `SettlesRule` fixes its output: where more than
one `out` meets `SettleMovesTo` for the same stepping, a step function whose settle picks another of them satisfies this
statement and not the copy's. Whether the relation fixes the output is a separate question (`SettleDetermined.lean`);
this module neither assumes nor proves it. Where the tasks' ids repeat, `SettlesRule` states nothing of `out`.
-/

namespace Workflow

open SettleAttest

/-- `settle_moves`' conclusion, with the stepping `A` in place of the copy's `settleAttestations st`. -/
def SettleMovesTo (st A : Stepping) : Prop :=
  ((st.s.attests = false ∨ st.s.lingers = true) → A = st) ∧
  A.s.applied = st.s.applied ∧ A.s.movedAt = st.s.movedAt ∧ A.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
  ∃ m, A.effects = st.effects ++ m ∧
    (∀ j, A.s.tasks.getD j default = st.s.tasks.getD j default ∨
         A.s.tasks.getD j default = { st.s.tasks.getD j default with state := TaskDone, wait := "" } ∨
         (((st.s.tasks.getD j default).wait = WaitAttestation ∨ implements (st.s.tasks.getD j default) = false) ∧
          ((A.s.tasks.getD j default).wait = WaitAttestation ∨
           ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (st.s.tasks.getD j default).id) ∨
                    (f.kind = EffectJoin ∧ f.join.task = (st.s.tasks.getD j default).id)))) ∧
    (st.s.attests = true → st.s.lingers = false →
      (∀ j, j < st.s.tasks.length → AttestRule st j (A.s.tasks.getD j default) m) ∧
      SettleChain st A)

/-- The settle of the attestations as doc.go lines 651-660 state it: `out` is the state and effects of a stepping `A`
that, where the tasks' ids are distinct, meets `SettleMovesTo`. -/
def SettlesRule (st : Stepping) (out : State × List Effect) : Prop :=
  ∃ A : Stepping, out = (A.s, A.effects) ∧ ((st.s.tasks.map (·.id)).Nodup → SettleMovesTo st A)

/-- The copy's settle meets the relation (`settle_moves`). -/
theorem settlesRule_of {st : Stepping} {out : State × List Effect} (h : Settles st out) : SettlesRule st out :=
  ⟨settleAttestations st, h, fun hN => settle_moves st hN⟩

/-! ## Each outcome only grows when its settle does -/

section Mono

variable {S S' : Stepping → State × List Effect → Prop} {s : State} {t : Core.Time} {r : Report}
  {out : State × List Effect}

theorem PlanCases.mono {A B B' : Prop} (h : PlanCases s A B) (f : B → B') : PlanCases s A B' :=
  ⟨h.1, fun ha => f (h.2 ha)⟩

theorem LateReviewOutcomeWith.mono (hS : ∀ st o, S st o → S' st o) (h : LateReviewOutcomeWith S s t r out) :
    LateReviewOutcomeWith S' s t r out := by
  obtain ⟨st, h1, h2⟩ := h
  exact ⟨st, hS _ _ h1, h2⟩

theorem GateHoldOutcomeWith.mono (hS : ∀ st o, S st o → S' st o) (h : GateHoldOutcomeWith S s t r out) :
    GateHoldOutcomeWith S' s t r out := by
  obtain ⟨st, h1, h2⟩ := h
  exact ⟨st, hS _ _ h1, h2⟩

theorem AttestAdvancesWith.mono (hS : ∀ st o, S st o → S' st o) (h : AttestAdvancesWith S s t r out) :
    AttestAdvancesWith S' s t r out := by
  obtain ⟨B, pre, h1, h2, h3⟩ := h
  exact ⟨B, pre, h1, h2, hS _ _ h3⟩

theorem StaysAttestWith.mono (hS : ∀ st o, S st o → S' st o) {notices : List Effect}
    (h : StaysAttestWith S s t r out notices) : StaysAttestWith S' s t r out notices := by
  obtain ⟨pre, h1, h2⟩ := h
  exact ⟨pre, hS _ _ h1, h2⟩

theorem StuckAttestWith.mono (hS : ∀ st o, S st o → S' st o) (h : StuckAttestWith S s t r out) :
    StuckAttestWith S' s t r out := by
  obtain ⟨pre, h1, h2⟩ := h
  exact ⟨pre, hS _ _ h1, h2⟩

theorem ReturnsInputsWith.mono (hS : ∀ st o, S st o → S' st o) (h : ReturnsInputsWith S s t r out) :
    ReturnsInputsWith S' s t r out := by
  obtain ⟨pre, h1, h2⟩ := h
  exact ⟨pre, hS _ _ h1, h2⟩

theorem NormalReturnOutcomeWith.mono (hS : ∀ st o, S st o → S' st o) (h : NormalReturnOutcomeWith S s t r out) :
    NormalReturnOutcomeWith S' s t r out := by
  obtain ⟨pre, h1, h2⟩ := h
  exact ⟨pre, hS _ _ h1, h2⟩

theorem HeldAnyOutcomeWith.mono (hS : ∀ st o, S st o → S' st o) (h : HeldAnyOutcomeWith S s t r out) :
    HeldAnyOutcomeWith S' s t r out := by
  obtain ⟨pre, h1, h2⟩ := h
  exact ⟨pre, hS _ _ h1, h2⟩

/-- The statement only grows when its settle does: the settle stands in it only as what an outcome's stepping settles
to. -/
theorem ValidReportAdvancesRuleWithAt.mono (hS : ∀ st o, S st o → S' st o)
    {stepFn : State → Event → State × List Effect} (h : ValidReportAdvancesRuleWithAt S stepFn s t r) :
    ValidReportAdvancesRuleWithAt S' stepFn s t r := by
  unfold ValidReportAdvancesRuleWithAt at h ⊢
  dsimp only at h ⊢
  obtain ⟨c1, c2, c3, c4, c5, c6, c7, c8, c9, c10, c11, c12, c13, c14, c15, c16, c17, c18, c19, c20, c21, c22, c23,
    c24, c25, c26, c27, c28, c29, c30, c31, c32, c33, c34, c35, c36⟩ := h
  have ex : ∀ {P : Stepping → Prop}, (∃ pre, S pre (stepFn s (NewReport t r)) ∧ P pre) →
      ∃ pre, S' pre (stepFn s (NewReport t r)) ∧ P pre :=
    fun ⟨pre, h1, h2⟩ => ⟨pre, hS _ _ h1, h2⟩
  refine ⟨c1, c2, c3, c4, c5, c6, c7, c8, c9, c10, c11, c12, fun h1 h2 => ?_, fun h1 h2 => ?_, fun h1 h2 => ?_,
    fun h1 h2 => ?_, fun h1 h2 h3 => (c17 h1 h2 h3).mono ex, fun h1 h2 h3 => (c18 h1 h2 h3).mono ex,
    fun h1 h2 => ?_, fun h1 h2 => (c20 h1 h2).mono hS, fun h1 h2 => ?_,
    fun h1 h2 h3 h4 h5 h6 => (c22 h1 h2 h3 h4 h5 h6).mono hS, c23,
    fun h1 h2 h3 h4 h5 => (c24 h1 h2 h3 h4 h5).mono hS, fun h1 h2 h3 => ex (c25 h1 h2 h3),
    fun h1 h2 h3 => ex (c26 h1 h2 h3), fun h1 h2 h3 h4 => (c27 h1 h2 h3 h4).mono hS,
    fun h1 h2 h3 h4 => (c28 h1 h2 h3 h4).mono hS, fun h1 h2 h3 h4 h5 => (c29 h1 h2 h3 h4 h5).mono hS,
    fun h1 h2 h3 h4 => (c30 h1 h2 h3 h4).mono hS, fun h1 h2 h3 h4 h5 => (c31 h1 h2 h3 h4 h5).mono hS,
    fun h1 h2 h3 h4 h5 h6 h7 h8 => (c32 h1 h2 h3 h4 h5 h6 h7 h8).mono hS,
    fun h1 h2 h3 h4 h5 => (c33 h1 h2 h3 h4 h5).mono hS, fun h1 h2 h3 h4 h5 => (c34 h1 h2 h3 h4 h5).mono hS,
    fun h1 h2 h3 h4 => (c35 h1 h2 h3 h4).mono hS, fun h1 h2 h3 h4 => (c36 h1 h2 h3 h4).mono hS⟩
  · exact (c13 h1 h2).mono fun h => h.imp (LateReviewOutcomeWith.mono hS)
      (Or.imp (AttestAdvancesWith.mono hS) (Or.imp (HeldAnyOutcomeWith.mono hS) (StaysAttestWith.mono hS)))
  · exact (c14 h1 h2).mono fun h => h.imp (LateReviewOutcomeWith.mono hS)
      (Or.imp (NormalReturnOutcomeWith.mono hS)
        (Or.imp (ReturnsInputsWith.mono hS) (Or.imp (StaysAttestWith.mono hS) (StaysAttestWith.mono hS))))
  · exact (c15 h1 h2).mono fun h => h.imp (LateReviewOutcomeWith.mono hS) (StaysAttestWith.mono hS)
  · exact (c16 h1 h2).mono fun h => h.imp (LateReviewOutcomeWith.mono hS) (StaysAttestWith.mono hS)
  · exact (c19 h1 h2).mono fun h => h.imp (LateReviewOutcomeWith.mono hS) (StuckAttestWith.mono hS)
  · exact (c21 h1 h2).mono fun h => h.imp (LateReviewOutcomeWith.mono hS) (StaysAttestWith.mono hS)

end Mono

/-! ## The statement with the settle read through the relation -/

/-- INFRA-6532 R9 over a step function, every case read from doc.go and the attestations' settle read through
`settle_moves`' relation (`SettlesRule`). -/
abbrev ValidReportAdvancesRuleSettleAt := ValidReportAdvancesRuleWithAt SettlesRule

/-- `ValidReportAdvancesRuleSettleAt` at every state, time and report. -/
def ValidReportAdvancesRuleSettle (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (r : Report), ValidReportAdvancesRuleSettleAt stepFn s t r

/-- Every step function the doc.go reading with the copy's settle accepts, this reading accepts. -/
theorem validReportAdvancesRuleSettle_of {stepFn : State → Event → State × List Effect}
    (h : ValidReportAdvancesRule stepFn) : ValidReportAdvancesRuleSettle stepFn :=
  fun s t r => (h s t r).mono fun _ _ => settlesRule_of

/-- INFRA-6532 R9 for the copy's `step`, every case read from doc.go and the settle read through `settle_moves`'
relation. -/
theorem valid_report_advances_rule_settle (s : State) (t : Core.Time) (r : Report) :
    ValidReportAdvancesRuleSettleAt step s t r :=
  (valid_report_advances_rule s t r).mono fun _ _ => settlesRule_of

end Workflow

/-- info: 'Workflow.settlesRule_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.settlesRule_of
/-- info: 'Workflow.PlanCases.mono' does not depend on any axioms -/
#guard_msgs in #print axioms Workflow.PlanCases.mono
/-- info: 'Workflow.LateReviewOutcomeWith.mono' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.LateReviewOutcomeWith.mono
/-- info: 'Workflow.GateHoldOutcomeWith.mono' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.GateHoldOutcomeWith.mono
/-- info: 'Workflow.AttestAdvancesWith.mono' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.AttestAdvancesWith.mono
/-- info: 'Workflow.StaysAttestWith.mono' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.StaysAttestWith.mono
/-- info: 'Workflow.StuckAttestWith.mono' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.StuckAttestWith.mono
/-- info: 'Workflow.ReturnsInputsWith.mono' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ReturnsInputsWith.mono
/-- info: 'Workflow.NormalReturnOutcomeWith.mono' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.NormalReturnOutcomeWith.mono
/-- info: 'Workflow.HeldAnyOutcomeWith.mono' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.HeldAnyOutcomeWith.mono
/-- info: 'Workflow.ValidReportAdvancesRuleWithAt.mono' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ValidReportAdvancesRuleWithAt.mono
/-- info: 'Workflow.validReportAdvancesRuleSettle_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.validReportAdvancesRuleSettle_of
/-- info: 'Workflow.valid_report_advances_rule_settle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.valid_report_advances_rule_settle
