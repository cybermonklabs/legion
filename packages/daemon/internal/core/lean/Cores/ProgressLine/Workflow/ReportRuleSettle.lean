import Cores.ProgressLine.Workflow.Proofs
import Cores.ProgressLine.Workflow.SettleFixpoint

namespace ProgressLine
open _root_.Workflow

/-!
# INFRA-6532 R9 with every case read from doc.go and the settle read through `settle_moves`' relation

`ValidReportAdvancesRuleOn` (`Proofs.lean`) reads every case of a report from doc.go, but reads the settle of the
attestations (doc.go lines 651-660) through the copy's own function: `Settles pre out` says `out` is
`settleAttestations pre`. `ValidReportAdvancesRuleSettleOn` is the same statement with the settle read through
`SettlesRule`: `out` is a stepping `A` that, where the tasks' ids are distinct (the contract `settle_moves` takes), the
settle reaches as LEGION's rule of 2026-12-18 01:41Z states it (`SettleRepeatsTo`): a chain of passes, each meeting
`settle_moves`' conclusion (`SettleMovesTo`: the frame, each task's `AttestRule`, and the `SettleChain` of steps the
pass takes) and each changing something, at most one more than the tasks, ending where one more pass changes nothing.
`ValidReportAdvancesRuleSettle` states it of a step function's answer to every event of kind `Report`, and
`valid_report_advances_rule_settle` proves it for the copy's `step`, from `valid_report_advances_rule`, `settle_moves`
and `SettleFixpoint.settle_repeats`.

Each pass's relation fixes its output (`SettleAttest.chain_determines`; `SettleDetermined.settle_moves_determines`), so
where the tasks' ids are distinct `SettleMovesTo st A` holds exactly where `A` is the copy's `settlePass st`
(`settleMovesTo_iff`), `SettleRepeatsTo st A` exactly where `A` is the copy's `settleAttestations st`
(`settleRepeatsTo_iff`), and `SettlesRule st out` exactly where `Settles st out` (`settlesRule_iff`). Read through the
relation, the settle is the copy's settle wherever its input's tasks' ids are distinct, and there
`valid_report_advances_rule_settle` is equal in strength to the copy's statement `valid_report_advances_rule`. The two
differ only at a settle whose input repeats a task's id, where `SettlesRule` states nothing of `out`, as `settle_moves`
takes distinct ids as its contract.

Restated for INFRA-6532 on 2026-12-18: `SettlesRule` read one pass (`SettleMovesTo st A`), which was the copy's settle;
the settle is now that pass repeated, so `SettlesRule` reads the repeat (`SettleRepeatsTo`), and the statement stays equal
to the copy's (`settlesRule_iff`). Restated again for LEGION's decision of 15:08Z: each pass is the rerun of the done
attesters (`RerunDone.DoneRerun`), then `SettleMovesTo` from the stepping it leaves (`SettlePassTo`); still equal to the
copy's.
-/

namespace Workflow

open SettleAttest

/-- `settle_moves`' conclusion, one pass of the settle, with the stepping `A` in place of the copy's `settlePass st`. -/
def SettleMovesTo (st A : Stepping) : Prop :=
  ((st.s.attests = false ∨ st.s.lingers = true) → A = st) ∧
  A.s.applied = st.s.applied ∧ A.s.movedAt = st.s.movedAt ∧ A.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
  ∃ m, A.effects = st.effects ++ m ∧
    (∀ j, A.s.tasks.getD j default = st.s.tasks.getD j default ∨
         A.s.tasks.getD j default = { st.s.tasks.getD j default with state := TaskDone, wait := "" } ∨
         (((st.s.tasks.getD j default).wait = WaitAttestation ∨ implements (st.s.tasks.getD j default) = false) ∧
          ((A.s.tasks.getD j default).wait = WaitAttestation ∨
           ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (st.s.tasks.getD j default).id) ∨
                    (f.kind = EffectJoin ∧ f.join.task = (st.s.tasks.getD j default).id) ∨
                    ((f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent ∨ f.kind = EffectAwaitChildren) ∧
                      f.owe.task = (st.s.tasks.getD j default).id)))) ∧
    (st.s.attests = true → st.s.lingers = false →
      (∀ j, j < st.s.tasks.length → AttestRule st j (A.s.tasks.getD j default) m) ∧
      SettleChain st A)

/-- One pass of the settle: the rerun of the done attesters (`RerunDone.DoneRerun`), then `settle_moves`' conclusion
from the stepping it leaves (LEGION 2026-12-18 15:08Z, (b)). -/
def SettlePassTo (st A : Stepping) : Prop := ∃ R, RerunDone.DoneRerun st R ∧ SettleMovesTo R A

/-- The settle of the attestations as LEGION's rules of 2026-12-18 01:41Z and 15:08Z state it: from `st`, a chain of
passes, each the one before it's pass (`SettlePassTo`) and each changing something, at most one more than the tasks,
ending at `A`, where one more pass changes nothing. -/
def SettleRepeatsTo (st A : Stepping) : Prop :=
  ∃ (k : Nat) (X : Nat → Stepping), k ≤ st.s.tasks.length + 1 ∧ X 0 = st ∧ X k = A ∧
    (∀ i, i < k → SettlePassTo (X i) (X (i + 1)) ∧ X (i + 1) ≠ X i) ∧ SettlePassTo A A

/-- The settle of the attestations as doc.go lines 651-660 and LEGION's rule state it: `out` is the state and effects
of a stepping `A` that, where the tasks' ids are distinct, the settle reaches (`SettleRepeatsTo`). -/
def SettlesRule (st : Stepping) (out : State × List Effect) : Prop :=
  ∃ A : Stepping, out = (A.s, A.effects) ∧ ((st.s.tasks.map (·.id)).Nodup → SettleRepeatsTo st A)

theorem settlePassTo_copy (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) : SettlePassTo st (settlePassDone st) :=
  ⟨rerunDone st, RerunDone.copy_rerun st, settle_moves _ (by rw [RerunDone.rerunDone_ids]; exact hN)⟩

/-- The copy's settle reaches its output so (`settle_moves`, `SettleFixpoint.settle_repeats`). -/
theorem settle_repeats_to (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    SettleRepeatsTo st (settleAttestations st) := by
  obtain ⟨k, hk, he, hne, hfix⟩ := SettleFixpoint.settle_repeats st hN
  refine ⟨k, fun i => SettleRepeat.passes i st, hk, rfl, he.symm, fun i hi => ⟨?_, hne i hi⟩, ?_⟩
  · show SettlePassTo (SettleRepeat.passes i st) (SettleRepeat.passes (i + 1) st)
    rw [SettleRepeat.passes_succ']
    exact settlePassTo_copy _ (SettleFixpoint.passes_ids i st hN).1
  · have h := settlePassTo_copy (SettleRepeat.passes k st) (SettleFixpoint.passes_ids k st hN).1
    rw [hfix] at h
    rw [he]
    exact h

/-- The copy's settle meets the relation. -/
theorem settlesRule_of {st : Stepping} {out : State × List Effect} (h : Settles st out) : SettlesRule st out :=
  ⟨settleAttestations st, h, fun hN => settle_repeats_to st hN⟩

/-- Where the tasks' ids are distinct, `SettleMovesTo` holds of the copy's pass and of nothing else: its chain fixes
the pass (`SettleAttest.chain_determines`). -/
theorem settleMovesTo_iff {st A : Stepping} (hN : (st.s.tasks.map (·.id)).Nodup) :
    SettleMovesTo st A ↔ A = settlePass st := by
  refine ⟨fun h => ?_, fun h => by subst h; exact settle_moves st hN⟩
  by_cases hi : st.s.attests = false ∨ st.s.lingers = true
  · exact (h.1 hi).trans ((settle_moves st hN).1 hi).symm
  · have ha : st.s.attests = true := by
      cases hx : st.s.attests
      · exact absurd (Or.inl hx) hi
      · rfl
    have hl : st.s.lingers = false := by
      cases hx : st.s.lingers
      · rfl
      · exact absurd (Or.inr hx) hi
    obtain ⟨-, -, -, -, _m, -, -, hr⟩ := h
    exact chain_is_the_copy hN ha hl (hr ha hl).2

/-- Where the tasks' ids are distinct, `SettlePassTo` holds of the copy's pass and of nothing else. -/
theorem settlePassTo_iff {st A : Stepping} (hN : (st.s.tasks.map (·.id)).Nodup) :
    SettlePassTo st A ↔ A = settlePassDone st := by
  refine ⟨fun h => ?_, fun h => by subst h; exact settlePassTo_copy st hN⟩
  obtain ⟨R, ⟨hR, -⟩, hs⟩ := h
  subst hR
  exact (settleMovesTo_iff (by rw [RerunDone.rerunDone_ids]; exact hN)).mp hs

/-- Where the tasks' ids are distinct, `SettleRepeatsTo` holds of the copy's settle and of nothing else: each pass is
the copy's (`settlePassTo_iff`), and the first pass that changes nothing is one. -/
theorem settleRepeatsTo_iff {st A : Stepping} (hN : (st.s.tasks.map (·.id)).Nodup) :
    SettleRepeatsTo st A ↔ A = settleAttestations st := by
  refine ⟨fun ⟨k, X, hk, h0, hA, hstep, hfix⟩ => ?_, fun h => by subst h; exact settle_repeats_to st hN⟩
  have hX : ∀ i, i ≤ k → X i = SettleRepeat.passes i st := by
    intro i hi
    induction i with
    | zero => exact h0
    | succ i ih =>
      have h := (hstep i (by omega)).1
      rw [ih (by omega)] at h
      rw [(settlePassTo_iff (SettleFixpoint.passes_ids i st hN).1).mp h, SettleRepeat.passes_succ']
  have hAk : A = SettleRepeat.passes k st := by rw [← hA, hX k (Nat.le_refl k)]
  have hNA : (A.s.tasks.map (·.id)).Nodup := by rw [hAk]; exact (SettleFixpoint.passes_ids k st hN).1
  have hfk : settlePassDone (SettleRepeat.passes k st) = SettleRepeat.passes k st := by
    rw [← hAk]; exact ((settlePassTo_iff hNA).mp hfix).symm
  obtain ⟨k', -, he', hne', hfix'⟩ := SettleFixpoint.settle_repeats st hN
  rw [hAk, he']
  rcases Nat.lt_trichotomy k k' with hlt | heq | hgt
  · exfalso
    apply hne' k hlt
    rw [SettleRepeat.passes_succ', hfk]
  · rw [heq]
  · exfalso
    have h := (hstep k' hgt).2
    rw [hX (k' + 1) hgt, hX k' (Nat.le_of_lt hgt), SettleRepeat.passes_succ', hfix'] at h
    exact h rfl

/-- Where the tasks' ids are distinct, the settle read through the relation is the copy's settle. -/
theorem settlesRule_iff {st : Stepping} {out : State × List Effect} (hN : (st.s.tasks.map (·.id)).Nodup) :
    SettlesRule st out ↔ Settles st out := by
  refine ⟨fun ⟨A, ho, h⟩ => ?_, settlesRule_of⟩
  unfold Settles
  rw [ho, (settleRepeatsTo_iff hN).mp (h hN)]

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

theorem StaysToldAttestWith.mono (hS : ∀ st o, S st o → S' st o) (h : StaysToldAttestWith S s t r out) :
    StaysToldAttestWith S' s t r out := by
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
theorem ValidReportAdvancesRuleWithOn.mono (hS : ∀ st o, S st o → S' st o)
    (h : ValidReportAdvancesRuleWithOn S out s t r) : ValidReportAdvancesRuleWithOn S' out s t r := by
  unfold ValidReportAdvancesRuleWithOn at h ⊢
  dsimp only at h ⊢
  obtain ⟨c1, c2, c3, c4, c5, c6, c7, c8, c9, c10, c11, c12, c13, c14, c15, c16, c17, c18, c19, c20, c21, c22, c23,
    c24, c25, c26, c27, c28, c29, c30, c31, c32, c33, c34, c35, c36, c37⟩ := h
  have ex : ∀ {P : Stepping → Prop}, (∃ pre, S pre out ∧ P pre) → ∃ pre, S' pre out ∧ P pre :=
    fun ⟨pre, h1, h2⟩ => ⟨pre, hS _ _ h1, h2⟩
  refine ⟨c1, c2, c3, c4, c5, c6, c7, c8, c9, c10, c11, c12, fun h1 h2 => ?_, fun h1 h2 => ?_, fun h1 h2 => ?_,
    fun h1 h2 => ?_, fun h1 h2 h3 => (c17 h1 h2 h3).mono ex, fun h1 h2 h3 => (c18 h1 h2 h3).mono ex,
    fun h1 h2 => ?_, fun h1 h2 => (c20 h1 h2).mono hS, fun h1 h2 => ?_,
    fun h1 h2 h3 h4 h5 h6 => (c22 h1 h2 h3 h4 h5 h6).mono hS, c23,
    fun h1 h2 h3 h4 h5 => (c24 h1 h2 h3 h4 h5).mono hS, fun h1 h2 h3 => ex (c25 h1 h2 h3),
    fun h1 h2 h3 => ex (c26 h1 h2 h3), fun h1 h2 h3 h4 => (c27 h1 h2 h3 h4).mono hS,
    fun h1 h2 h3 h4 => (c28 h1 h2 h3 h4).mono hS, fun h1 h2 h3 h4 h5 => (c29 h1 h2 h3 h4 h5).mono hS,
    fun h1 h2 h3 h4 => (c30 h1 h2 h3 h4).mono hS, fun h1 h2 h3 h4 h5 => (c31 h1 h2 h3 h4 h5).mono hS,
    fun h1 h2 h3 h4 h5 h6 h7 => (c32 h1 h2 h3 h4 h5 h6 h7).mono hS,
    fun h1 h2 h3 h4 h5 => (c33 h1 h2 h3 h4 h5).mono hS, fun h1 h2 h3 h4 h5 => (c34 h1 h2 h3 h4 h5).mono hS,
    fun h1 h2 h3 h4 => (c35 h1 h2 h3 h4).mono hS, fun h1 h2 h3 h4 => (c36 h1 h2 h3 h4).mono hS, fun h1 h2 => ?_⟩
  · exact (c13 h1 h2).mono fun h => h.imp (LateReviewOutcomeWith.mono hS)
      (Or.imp (AttestAdvancesWith.mono hS) (Or.imp (HeldAnyOutcomeWith.mono hS) (StaysAttestWith.mono hS)))
  · exact (c14 h1 h2).mono fun h => h.imp (LateReviewOutcomeWith.mono hS)
      (Or.imp (NormalReturnOutcomeWith.mono hS) (Or.imp (ReturnsInputsWith.mono hS) (StaysToldAttestWith.mono hS)))
  · exact (c15 h1 h2).mono fun h => h.imp (LateReviewOutcomeWith.mono hS) (StaysAttestWith.mono hS)
  · exact (c16 h1 h2).mono fun h => h.imp (LateReviewOutcomeWith.mono hS) (StaysAttestWith.mono hS)
  · exact (c19 h1 h2).mono fun h => h.imp (LateReviewOutcomeWith.mono hS) (StuckAttestWith.mono hS)
  · exact (c21 h1 h2).mono fun h => h.imp (LateReviewOutcomeWith.mono hS) (StaysAttestWith.mono hS)
  · exact (c37 h1 h2).mono fun h => h.imp (LateReviewOutcomeWith.mono hS) (StaysToldAttestWith.mono hS)

end Mono

/-! ## The statement with the settle read through the relation -/

/-- INFRA-6532 R9 of one answer to a report, every case read from doc.go and the attestations' settle read through
`settle_moves`' relation (`SettlesRule`). -/
abbrev ValidReportAdvancesRuleSettleOn := ValidReportAdvancesRuleWithOn SettlesRule

/-- `ValidReportAdvancesRuleSettleOn` over a step function, at `NewReport t r`. -/
abbrev ValidReportAdvancesRuleSettleAt := ValidReportAdvancesRuleWithAt SettlesRule

/-- `ValidReportAdvancesRuleSettleOn` over a step function: its answer to every event of kind `Report`, whatever its
other fields, at every state, at the event's time and report. -/
def ValidReportAdvancesRuleSettle (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventReport → ValidReportAdvancesRuleSettleOn (stepFn s e) s e.«at» e.report

/-- `ValidReportAdvancesRuleSettle` read at `NewReport t r`. -/
theorem ValidReportAdvancesRuleSettle.at {stepFn : State → Event → State × List Effect}
    (h : ValidReportAdvancesRuleSettle stepFn) (s : State) (t : Core.Time) (r : Report) :
    ValidReportAdvancesRuleSettleAt stepFn s t r :=
  h s (NewReport t r) rfl

/-- Every step function the doc.go reading with the copy's settle accepts, this reading accepts. -/
theorem validReportAdvancesRuleSettle_of {stepFn : State → Event → State × List Effect}
    (h : ValidReportAdvancesRule stepFn) : ValidReportAdvancesRuleSettle stepFn :=
  fun s e he => ValidReportAdvancesRuleWithOn.mono (fun _ _ => settlesRule_of) (h s e he)

/-- INFRA-6532 R9 for the copy's `step`, every case read from doc.go and the settle read through `settle_moves`'
relation, at every event of kind `Report`. -/
theorem valid_report_advances_rule_settle : ValidReportAdvancesRuleSettle step :=
  validReportAdvancesRuleSettle_of valid_report_advances_rule

end Workflow

/-- info: 'ProgressLine.Workflow.settle_repeats_to' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.settle_repeats_to
/-- info: 'ProgressLine.Workflow.settleRepeatsTo_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.settleRepeatsTo_iff
/-- info: 'ProgressLine.Workflow.settlesRule_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.settlesRule_of
/-- info: 'ProgressLine.Workflow.settleMovesTo_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.settleMovesTo_iff
/-- info: 'ProgressLine.Workflow.settlesRule_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.settlesRule_iff
/-- info: 'ProgressLine.Workflow.PlanCases.mono' does not depend on any axioms -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.PlanCases.mono
/-- info: 'ProgressLine.Workflow.LateReviewOutcomeWith.mono' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.LateReviewOutcomeWith.mono
/-- info: 'ProgressLine.Workflow.GateHoldOutcomeWith.mono' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.GateHoldOutcomeWith.mono
/-- info: 'ProgressLine.Workflow.AttestAdvancesWith.mono' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.AttestAdvancesWith.mono
/-- info: 'ProgressLine.Workflow.StaysAttestWith.mono' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.StaysAttestWith.mono
/-- info: 'ProgressLine.Workflow.StuckAttestWith.mono' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.StuckAttestWith.mono
/-- info: 'ProgressLine.Workflow.ReturnsInputsWith.mono' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.ReturnsInputsWith.mono
/-- info: 'ProgressLine.Workflow.NormalReturnOutcomeWith.mono' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.NormalReturnOutcomeWith.mono
/-- info: 'ProgressLine.Workflow.HeldAnyOutcomeWith.mono' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.HeldAnyOutcomeWith.mono
/-- info: 'ProgressLine.Workflow.ValidReportAdvancesRuleWithOn.mono' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.ValidReportAdvancesRuleWithOn.mono
/-- info: 'ProgressLine.Workflow.ValidReportAdvancesRuleSettle.at' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.ValidReportAdvancesRuleSettle.at
/-- info: 'ProgressLine.Workflow.validReportAdvancesRuleSettle_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.validReportAdvancesRuleSettle_of
/-- info: 'ProgressLine.Workflow.valid_report_advances_rule_settle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.valid_report_advances_rule_settle

end ProgressLine
