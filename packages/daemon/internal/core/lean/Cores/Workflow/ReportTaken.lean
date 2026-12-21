import Cores.Workflow.C5Reach
import Cores.Workflow.Faults.HeldGroupReport
set_option maxErrors 100000

/-!
# A taken report, of a task's own step or of a standing member of its group (INFRA-3570, R25)

`report_takenRead` is `ProofsBase.report_taken` with the copy's member dispatch: a report taken as `report` reads it
(`C5Frames.TakenRead`) finishes as `Finishes` says, or through `afterMemberReport` after rule 17 reads the member's
view (`FinishesRead`). The latter is a standing member or a late review admitted after the early report checks
(`memberStart`, `packages/daemon/internal/core/workflow/step.go`; `afterMemberReport`, `group.go`).

`ReachG.groupTaken_under` is the invariant under that take: no mover rule 17 runs under a take writes a task's group take
(`groupTaken`): `moveOn` and `returnWork` only mark the take (`moveOn_group`, `returnWork_group`), `settleRound` writes no
task (`settleRound_take`), and the others keep every task's take. Without a take the invariant does not hold, and need
not: `moveOn`'s entry of a group resets the take (`enterGroup`), as Go's does (`group.go`, a new round of the group).

`member_witness` is a standing member's report the input's own reading does not describe; `serial_control` an
ungrouped task's, where `FinishesRead` is `Finishes` (`finishesRead_serial`).
-/

namespace Workflow.C5Reach

open Workflow

/-! ## No mover under a take writes a task's group take -/

/-- Each task's group take. -/
def Takes (l : List Task) : List (List Int64) := l.map (·.groupTaken)

theorem takes_set {l : List Task} {i : Nat} {x : Task} (h : (l.getD i default).groupTaken = x.groupTaken) :
    Takes (l.set i x) = Takes l := by
  unfold Takes
  rw [List.map_set]
  conv => rhs; rw [← C5Frames.set_getD_self l i, List.map_set]
  rw [h]

/-- A stepping keeps the input's group takes. -/
def TakesKept (s : State) (st : Stepping) : Prop := Takes st.s.tasks = Takes s.tasks

theorem keepAttestations_takes {s : State} {st : Stepping} (h : TakesKept s st) (ti : Nat) (r : Report)
    (kept : List Attestation) : TakesKept s (keepAttestations st ti r kept) := by
  unfold keepAttestations
  simp only [Id.run_bind]
  generalize hX : Id.run (forIn kept st fun a r' => ForInStep.yield { r' with s.evidence := putAttestation r'.s.evidence a }) = X
  have hX' : TakesKept s X := by
    rw [← hX]
    exact forIn_keep (TakesKept s) h fun _ _ b hb => hb
  split
  · exact hX'
  · show Takes (X.s.tasks.set ti _) = _
    rw [takes_set, hX']
    refine forIn_keep (fun x : Task => (X.s.tasks.getD ti default).groupTaken = x.groupTaken) rfl ?_
    intro _ _ b hb
    split
    · exact hb
    · exact hb

theorem tellLateReview_takes {s : State} {st : Stepping} (h : TakesKept s st) (ti : Nat) (entry : Int64) (c : Handoff)
    (row : Row) : TakesKept s (tellLateReview st ti entry c row) := by
  unfold tellLateReview
  simp only [Id.run_bind]
  refine forIn_keep (TakesKept s) h ?_
  intro _ _ b hb
  repeat' split
  all_goals exact hb

theorem PreG.takes {s : State} {t : Core.Time} {r : Report} {G : Option GroupTake} {st : Stepping}
    (h : PreG s t r G st) : TakesKept s st := by
  induction h with
  | base row h =>
    subst h
    simp [TakesKept, takenWith, closeOwed_eq]
  | keep ti kept _ ih => exact keepAttestations_takes ih ti r kept
  | merger entry _ ih => exact ih
  | plain f _ _ ih => exact ih
  | rows rows _ ih => exact ih
  | lateReview ti entry c row _ ih => exact tellLateReview_takes ih ti entry c row
  | pullRequest T commit pr _ ih => exact ih
  | ite _ _ iha ihb => split <;> assumption

/-- **No mover under a take writes a task's group take** (CHECK's invariant, 2026-12-20 16:12Z): from the member's view
under the group's take, every stepping rule 17 reaches keeps each task's `groupTaken`. `moveOn` and `returnWork` under a
take only mark the take (`moveOn_group`, `returnWork_group`), `settleRound` writes no task (`settleRound_take`), and the
movers before them keep every task's take (`PreG.takes`). -/
theorem ReachG.groupTaken_under {s : State} {t : Core.Time} {r : Report} {G : Option GroupTake} {st : Stepping}
    (hG : TakeOK r G) (h : ReachG s t r G st) : TakesKept s st := by
  induction h with
  | pre hp => exact hp.takes
  | moveOn c n w hp =>
    obtain ⟨g, hg, -⟩ := hG
    rw [moveOn_group _ _ _ _ _ (hp.group.trans hg)]
    exact hp.takes
  | returnWork c reason n w hp =>
    obtain ⟨g, hg, -⟩ := hG
    rw [returnWork_group _ _ _ _ _ _ _ (hp.group.trans hg)]
    exact hp.takes
  | settleRound row before at' c n w hp =>
    obtain ⟨g, hg, hrt⟩ := hG
    unfold TakesKept
    rw [(settleRound_take (ti := Case.index s r) (row := row) (before := before) (at' := at') (c := c) (n := n)
      (w := w) (hp.group.trans hg) hrt).2]
    exact hp.takes
  | plain f _ _ ih => exact ih
  | ite _ _ iha ihb => split <;> assumption

/-! ## A taken report, read as `report` reads it -/

/-- What a taken report finishes with: `Finishes` on the input, or rule 17 read at the member's place under its
group take (`memberStart`), before `afterMemberReport` restores the task. A late review takes this route only past
the early checks; all other late reports are refused or read from the input. -/
def FinishesRead (s : State) (t : Core.Time) (r : Report) (out : State × List Effect) : Prop :=
  Finishes s t r out ∨
    ∃ ti m st, reportMember s r = (ti, m) ∧ m ≠ 0 ∧
      (memberStanding (s.tasks.getD ti default) m = true ∨
        memberStanding (s.tasks.getD ti default) m = false ∧ ¬ C5Frames.LateRead s r ∧
          lateMemberReview s (s.tasks.getD ti default) m r = true) ∧
      ReachG (memberStart s t ti m).s t r (some { place := m }) st ∧
      reportOn (memberStart s t ti m) r = reportOn.settleOwed st ∧
      out = (afterMemberReport (reportOn.settleOwed st) ti (s.tasks.getD ti default).«at» s.agentWaiters).out

/-- For a report of no member, `FinishesRead` is `Finishes`. -/
theorem finishesRead_serial {s : State} {t : Core.Time} {r : Report} (h : (reportMember s r).2 = 0)
    (out : State × List Effect) : FinishesRead s t r out ↔ Finishes s t r out := by
  constructor
  · rintro (hf | ⟨ti, m, st, hm, h0, -⟩)
    · exact hf
    · rw [hm] at h
      exact absurd h h0
  · exact Or.inl

/-- A taken report follows the read that the copy chooses: the input for no member or for early checks, and the
member's view for a standing member or an admitted late review. -/
theorem report_takenRead {s : State} {t : Core.Time} {r : Report} (h : C5Frames.TakenRead s r) :
    FinishesRead s t r (report s t r) := by
  obtain ⟨hT, hL⟩ := h
  apply report_by_member (P := FinishesRead s t r)
  · intro h0
    rw [C5Frames.readState_zero h0] at hT
    exact Or.inl (reportOn_taken hT)
  · intro ti m hm h0 hs
    have hLate : C5Frames.LateMember s r := ⟨by rw [hm]; exact h0, by rw [hm]; exact hs⟩
    by_cases hl : C5Frames.LateRead s r
    · rw [C5Frames.readState_late hm hs hl] at hT
      rw [lateMember_reportOn (st := { s, effects := [], «at» := t }) (ti := ti) hl]
      exact Or.inl (reportOn_taken hT)
    · have hr : lateMemberReview s (s.tasks.getD ti default) m r = true := by
        rcases hL hLate with he | hr
        · exact (hl he).elim
        · simpa only [hm] using hr
      have hgen :
          (decide (r.returnTo < 0) || r.serving == 0 || r.serving != s.generation ||
            r.generation != s.generation) = false := by
        refine Bool.eq_false_iff.mpr fun he => hl ?_
        simpa only [C5Frames.LateRead, Bool.or_eq_true, decide_eq_true_eq, beq_iff_eq, bne_iff_ne] using he
      rw [C5Frames.readState_lateReview (t := t) hm h0 hl hr] at hT
      obtain ⟨st, hR, hX⟩ := reportOn_takenG (s := (memberStart s t ti m).s) (t := t) { place := m } hT
      have hX' : reportOn (memberStart s t ti m) r = reportOn.settleOwed st := hX
      exact Or.inr ⟨ti, m, st, hm, h0, Or.inr ⟨hs, hl, hr⟩, hR, hX', by
        rw [lateMember_review hm h0 hgen hr, hX']⟩
  · intro ti m hm h0 hs
    rw [C5Frames.readState_member (t := t) hm h0 hs] at hT
    obtain ⟨st, hR, hX⟩ := reportOn_takenG (s := (memberStart s t ti m).s) (t := t) { place := m } hT
    have hX' : reportOn (memberStart s t ti m) r = reportOn.settleOwed st := hX
    exact Or.inr ⟨ti, m, st, hm, h0, Or.inl hs, hR, hX', by rw [hX']⟩

/-! ## The witness and its control -/

namespace ReportTaken

/-- `Faults.HeldGroupReport.standing`: `a` stands at its group's first member, lint at 2, the tester at 3 joined,
waiting for nothing; `resent` is the tester's report of its open run. `report` reads it at the tester's place under the
group's take, and that reading is not the input's own: the input reads it against lint's step. So `report_taken`'s old
route, `report_serial`, does not describe it, and the member branch of `FinishesRead` does (`member_finishesRead`). -/
theorem member_witness :
    reportMember Faults.HeldGroupReport.standing Faults.HeldGroupReport.resent = (0, 3) ∧
      memberStanding (Faults.HeldGroupReport.standing.tasks.getD 0 default) 3 = true ∧
      Taken (memberStart Faults.HeldGroupReport.standing 210 0 3).s Faults.HeldGroupReport.resent ∧
      report Faults.HeldGroupReport.standing 210 Faults.HeldGroupReport.resent ≠
        (reportOn { s := Faults.HeldGroupReport.standing, effects := [], «at» := 210 }
          Faults.HeldGroupReport.resent).out := by
  decide +kernel

theorem member_finishesRead :
    FinishesRead Faults.HeldGroupReport.standing 210 Faults.HeldGroupReport.resent
      (report Faults.HeldGroupReport.standing 210 Faults.HeldGroupReport.resent) :=
  report_takenRead (C5Frames.takenRead_of_member (t := 210) member_witness.1 (by decide) member_witness.2.1
    member_witness.2.2.1)

/-- The control: the same report of a task in no group, the tester's step not joined and `a` at it, waiting for nothing.
`reportMember` names no member, so `FinishesRead` is `Finishes` (`finishesRead_serial`), and the report finishes so. -/
def serialStanding : State :=
  { Faults.HeldGroupReport.standing with
    tasks := [{ Faults.HeldGroupReport.heldTask with
      line := [Faults.HeldGroupReport.implStep, Faults.HeldGroupReport.lintStep,
        { Faults.HeldGroupReport.testStep with attests := false, together := false }], «at» := 3, wait := "" }] }

theorem serial_control :
    (reportMember serialStanding Faults.HeldGroupReport.resent).2 = 0 ∧
      Taken serialStanding Faults.HeldGroupReport.resent := by
  decide +kernel

theorem serial_finishes :
    Finishes serialStanding 210 Faults.HeldGroupReport.resent
      (report serialStanding 210 Faults.HeldGroupReport.resent) := by
  rw [report_noMember serial_control.1]
  exact reportOn_taken serial_control.2

end ReportTaken

/-- info: 'Workflow.C5Reach.ReachG.groupTaken_under' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ReachG.groupTaken_under
/-- info: 'Workflow.C5Reach.report_takenRead' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_takenRead
/-- info: 'Workflow.C5Reach.finishesRead_serial' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms finishesRead_serial
/-- info: 'Workflow.C5Reach.ReportTaken.member_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ReportTaken.member_witness
/-- info: 'Workflow.C5Reach.ReportTaken.member_finishesRead' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ReportTaken.member_finishesRead
/-- info: 'Workflow.C5Reach.ReportTaken.serial_finishes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ReportTaken.serial_finishes

end Workflow.C5Reach
