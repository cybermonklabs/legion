import Cores.ProgressLine.Workflow.ProgressSelfCoveredStep

namespace ProgressLine
open _root_.Workflow

/-!
# The inductive form of `SelfCovered`: the moves of the step (INFRA-6532)

The functions of the step that move a task, walked with the frame `KS` of `ProgressSelfCoveredStep.lean`:

* a move on (`moveOn`) keeps the frame where the task it moves holds its own current pass at its place where its
  attestation reads it there (`MoveOK`): the pass it leaves behind; its record of a pass changes a passed head only at
  the task's last implementation, where no attesting place is behind it (`KS.passAttested`);
* a wait for attestation (`waitAttestation`) asks the same (`KS.waitAttestation`);
* a return (`returnWork`) goes back to a place not after the task's own (`returnPlace_le`), a failed input's return
  (`returnInput`) to its last implementation, where no attesting place is behind it, and a rejoin moves a task that
  implements nothing;
* the settle of the attestations (`settleAttestations`) moves on only a task that waits for its attestation, whose own
  place is behind it (`KS.settleStep`, read on the stepping `settleAt` reaches it with, `MainGate.settleAt_from`).
-/

namespace Workflow

namespace SelfCovStep

open Progress DoneOnly

set_option linter.unusedSimpArgs false

/-! ## The places of a line -/

/-- A place where a step stands is the place `k + 1` of the line for some `k` below its length. -/
theorem place_of_ok {t : Task} {p : Int64} (hN : t.line.length < 2 ^ 62) (h : (stepAt t p).2 = true) :
    ∃ k, k < t.line.length ∧ p = Int64.ofNat (k + 1) := by
  obtain ⟨h1, h2⟩ := stepAt_ok h
  rw [Int64.lt_iff_toInt_lt, Int64.toInt_one] at h1
  rw [gt_iff_lt, Int64.lt_iff_toInt_lt, toInt_ofNat' (by omega)] at h2
  refine ⟨(p.toInt - 1).toNat, by omega, ?_⟩
  rw [← Int64.toInt_inj, toInt_ofNat' (by omega)]
  omega

/-- The own current pass at a place behind a task, read off its clause. -/
theorem own_of_behind {ev : List Attestation} {att : Bool} {u : Task} {p : Int64} (hc : SelfClause ev att u)
    (hN : u.line.length < 2 ^ 62) (himp : implements u = true) (ha : AttAt att u p) (hb : Behind u p) :
    OwnAt ev u p := by
  obtain ⟨k, hk, rfl⟩ := place_of_ok hN ha.2.1
  exact (hc himp).1 k hk ha hb

/-- The lines of the tasks of a stepping from `a`. -/
theorem KS.line {a x : Stepping} (hF : SelfFrame a.s) (h : KS a x) (i : Nat) :
    (x.s.tasks.getD i default).line.length < 2 ^ 62 ∧
      ∀ step ∈ (x.s.tasks.getD i default).line, step.attests = true → step.implements = false ∧
        (step.phase = Testing ∧ step.role = Tester ∨ step.phase = Reviewing ∧ step.role = Reviewer ∨
          step.phase = StepPhase ∧ isLegionRole step.role = false) := by
  rcases getD_cases x.s.tasks i with hm | hm
  · exact (KS.frame hF h).lines _ hm
  · rw [hm]
    exact ⟨by decide, fun step hs => absurd hs List.not_mem_nil⟩

theorem TaskOK.lineOf {a : State} {i : Nat} {T : Task} (hF : SelfFrame a) (hT : TaskOK a i T) :
    T.line.length < 2 ^ 62 ∧ ∀ step ∈ T.line, step.attests = true → step.implements = false ∧
      (step.phase = Testing ∧ step.role = Tester ∨ step.phase = Reviewing ∧ step.role = Reviewer ∨
        step.phase = StepPhase ∧ isLegionRole step.role = false) := by
  rw [(shape_eq hT.1).2.2]
  rcases getD_cases a.tasks i with hm | hm
  · exact hF.lines _ hm
  · rw [hm]
    exact ⟨by decide, fun step hs => absurd hs List.not_mem_nil⟩

/-! ## A move on -/

/-- What the move on of the task at `ti` of `x` (a stepping from `a`) reads: where the task implements and its
attestation reads its place, its own current pass there in `a`'s evidence. -/
def MoveOK (a x : Stepping) (ti : Nat) : Prop :=
  implements (x.s.tasks.getD ti default) = true →
    AttAt a.s.attests (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at» →
    OwnAt a.s.evidence (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»

/-- A task its clause holds at its own place (passed, or waiting for its attestation) may move on. -/
theorem MoveOK.of_behind {a x : Stepping} {ti : Nat} (hF : SelfFrame a.s) (h : KS a x)
    (hb : Behind (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at») : MoveOK a x ti :=
  fun himp ha => own_of_behind (h.task ti).2.2 (KS.line hF h ti).1 himp ha hb

/-- A task that implements nothing may move on. -/
theorem MoveOK.nonImpl {a x : Stepping} {ti : Nat} (h : implements (x.s.tasks.getD ti default) = false) :
    MoveOK a x ti := fun himp => by rw [h] at himp; exact absurd himp (by decide)

/-- `MoveOK` reads the id, line, place and passed head of the task: a passed head the same where it implements and
its place is attested. -/
theorem MoveOK.transfer {a x y : Stepping} {ti : Nat} (hm : MoveOK a x ti)
    (hid : (y.s.tasks.getD ti default).id = (x.s.tasks.getD ti default).id)
    (hl : (y.s.tasks.getD ti default).line = (x.s.tasks.getD ti default).line)
    (hat : (y.s.tasks.getD ti default).«at» = (x.s.tasks.getD ti default).«at»)
    (hp : implements (x.s.tasks.getD ti default) = true →
      AttAt a.s.attests (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at» →
      (y.s.tasks.getD ti default).passedHead = (x.s.tasks.getD ti default).passedHead) : MoveOK a y ti := by
  intro himp ha
  rw [implements_line hl] at himp
  rw [hat, att_line hl] at ha
  rw [own_eq hid (hp himp ha), hat]
  exact hm himp ha

/-- `MoveOK` of a stepping whose task at `ti` is written with its id, line and place, and its passed head where its
place is attested. -/
theorem MoveOK.transfer_set {a x : Stepping} {ti : Nat} {T : Task} (hm : MoveOK a x ti)
    (hid : T.id = (x.s.tasks.getD ti default).id) (hl : T.line = (x.s.tasks.getD ti default).line)
    (hat : T.«at» = (x.s.tasks.getD ti default).«at»)
    (hp : implements (x.s.tasks.getD ti default) = true →
      AttAt a.s.attests (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at» →
      T.passedHead = (x.s.tasks.getD ti default).passedHead) :
    MoveOK a { x with s.tasks := putTask x.s.tasks ti T } ti := by
  by_cases hti : ti < x.s.tasks.length
  · have hg : ({ x with s.tasks := putTask x.s.tasks ti T } : Stepping).s.tasks.getD ti default = T := by
      show (x.s.tasks.set ti T).getD ti default = T
      rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hti, Option.getD_some]
    exact MoveOK.transfer hm (by rw [hg]; exact hid) (by rw [hg]; exact hl) (by rw [hg]; exact hat)
      (by rw [hg]; exact hp)
  · have hg : ({ x with s.tasks := putTask x.s.tasks ti T } : Stepping).s.tasks.getD ti default =
        x.s.tasks.getD ti default := by
      show (x.s.tasks.set ti T).getD ti default = _
      rw [List.set_eq_of_length_le (by omega)]
    exact MoveOK.transfer hm (by rw [hg]) (by rw [hg]) (by rw [hg]) (fun _ _ => by rw [hg])

/-- A task at its last implementation, waiting for no attestation, has no attesting place behind it: its place
attests nothing, places before it are before its last implementation, and where it passed it stands at its line's end,
which is its last implementation. -/
theorem not_behind_last {att : Bool} {T : Task} (hN : T.line.length < 2 ^ 62)
    (hA : ∀ step ∈ T.line, step.attests = true → step.implements = false)
    (hat : T.«at» = lastImplementation T) (hw : T.wait ≠ WaitAttestation)
    (hpass : T.state = TaskPassed → Int64.ofNat T.line.length < T.«at» + 1)
    {k : Nat} (hk : k < T.line.length) (ha : AttAt att T (Int64.ofNat (k + 1))) : ¬ Behind T (Int64.ofNat (k + 1)) := by
  rintro (hp | hlt | ⟨hw', -⟩)
  · have hl := hpass hp
    rw [hat] at hl
    rcases lt_of_end hN hk hl with h1 | h1
    · exact ha.2.2.2 h1
    · rw [h1] at ha
      exact not_att_lastImpl hN hA ha
  · rw [hat] at hlt
    exact ha.2.2.2 hlt
  · exact hw hw'

/-- What `passAttested`'s record of the pass (`SettleFrame.passRecorded`) writes: the task's passed head, only where it
waits for no attestation and stands at its last implementation or implements nothing, and its joined head; nothing it
reads else, and nothing where its wait is unchanged. -/
theorem passRecorded_spec (st : Stepping) (ti : Nat) :
    (SettleFrame.passRecorded st ti).1.id = (st.s.tasks.getD ti default).id ∧
    (SettleFrame.passRecorded st ti).1.line = (st.s.tasks.getD ti default).line ∧
    (SettleFrame.passRecorded st ti).1.needs = (st.s.tasks.getD ti default).needs ∧
    (SettleFrame.passRecorded st ti).1.state = (st.s.tasks.getD ti default).state ∧
    (SettleFrame.passRecorded st ti).1.«at» = (st.s.tasks.getD ti default).«at» ∧
    (SettleFrame.passRecorded st ti).1.wait = (st.s.tasks.getD ti default).wait ∧
    (SettleFrame.passRecorded st ti).1.joinedInputs = (st.s.tasks.getD ti default).joinedInputs ∧
    ((SettleFrame.passRecorded st ti).1.passedHead = (st.s.tasks.getD ti default).passedHead ∨
      ((st.s.tasks.getD ti default).wait ≠ WaitAttestation ∧
        ((st.s.tasks.getD ti default).«at» = lastImplementation (st.s.tasks.getD ti default) ∨
          implements (st.s.tasks.getD ti default) = false))) ∧
    ((SettleFrame.passRecorded st ti).2 = false →
      (SettleFrame.passRecorded st ti).1 = st.s.tasks.getD ti default ∧ (st.s.tasks.getD ti default).wait = "") := by
  generalize hu : st.s.tasks.getD ti default = u
  unfold SettleFrame.passRecorded
  dsimp only
  rw [hu]
  split
  · rename_i hc
    have hw : u.wait ≠ WaitAttestation := by
      intro h
      simp [h] at hc
    split
    all_goals first
      | exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, Or.inl rfl, fun h => by simp at h⟩
      | (rename_i hI
         refine ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, Or.inr ⟨hw, ?_⟩, fun h => by simp at h⟩
         simpa using hI)
  · exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, Or.inl rfl, fun h => ⟨rfl, by simpa using h⟩⟩

/-- The task the record of the pass leaves may stand at its index. -/
theorem passRecorded_ok {a x : Stepping} {ti : Nat} (hF : SelfFrame a.s) (h : KS a x) :
    TaskOK a.s ti (SettleFrame.passRecorded x ti).1 := by
  obtain ⟨hid, hl, hn, hst, hat, hw, hj, hp, -⟩ := passRecorded_spec x ti
  have hT := h.task ti
  have hsh : shape (SettleFrame.passRecorded x ti).1 = shape (x.s.tasks.getD ti default) :=
    _root_.ProgressLine.Workflow.passRecorded_shape x ti
  refine ⟨hsh.trans hT.1, hj ▸ hT.2.1, ?_⟩
  rcases hp with hp | ⟨hw', hc⟩
  · exact clause_congr hT.2.2 hl hid hst hat hw hp
  · rcases hc with hc | hc
    · intro himp
      have himp' : implements (x.s.tasks.getD ti default) = true := by rw [← implements_line hl]; exact himp
      have hpass : (SettleFrame.passRecorded x ti).1.state = TaskPassed →
          Int64.ofNat (SettleFrame.passRecorded x ti).1.line.length < (SettleFrame.passRecorded x ti).1.«at» + 1 := by
        intro hs
        rw [hl, hat]
        exact (hT.2.2 himp').2 (hst ▸ hs)
      obtain ⟨hN, hA⟩ := KS.line hF h ti
      refine ⟨fun k hk ha hB => absurd hB (not_behind_last (by rw [hl]; exact hN)
        (fun step hs ha => (hA step (hl ▸ hs) ha).1) (by rw [hat, lastImpl_line hl]; exact hc) (hw ▸ hw') hpass hk ha),
        hpass⟩
    · exact clause_nonImpl (by rw [implements_line hl]; exact hc)

/-! ## No attesting place after the merge's gate -/

/-- Where the task at `ti` implements, no place its attestation reads comes after its place. -/
def NoAttAfter (a x : Stepping) (ti : Nat) : Prop :=
  implements (x.s.tasks.getD ti default) = true → ∀ p, (x.s.tasks.getD ti default).«at» < p →
    ¬ AttAt a.s.attests (x.s.tasks.getD ti default) p

theorem NoAttAfter.nonImpl {a x : Stepping} {ti : Nat} (h : implements (x.s.tasks.getD ti default) = false) :
    NoAttAfter a x ti := fun himp => by rw [h] at himp; exact absurd himp (by decide)

theorem NoAttAfter.transfer {a x y : Stepping} {ti : Nat} (hn : NoAttAfter a x ti)
    (hl : (y.s.tasks.getD ti default).line = (x.s.tasks.getD ti default).line)
    (hat : (y.s.tasks.getD ti default).«at» = (x.s.tasks.getD ti default).«at») : NoAttAfter a y ti := by
  intro himp p hp ha
  rw [implements_line hl] at himp
  rw [hat] at hp
  rw [att_line hl] at ha
  exact hn himp p hp ha

theorem le_cases {a b : Int64} (h : a ≤ b) : a < b ∨ a = b := by
  rw [Int64.le_iff_toInt_le] at h
  rcases Int.lt_or_eq_of_le h with h | h
  · left; rw [Int64.lt_iff_toInt_lt]; exact h
  · right; rw [← Int64.toInt_inj]; exact h

theorem ok_of_step {t : Task} {p : Int64} (h : isStepPlace t p = true) : (stepAt t p).2 = true := by
  unfold isStepPlace at h
  rcases hs : stepAt t p with ⟨step, ok⟩
  rw [hs] at h
  simp only [Bool.and_eq_true] at h
  exact h.1.1

/-- An attesting place is a step place: an attesting step is a testing, reviewing or plan role's step. -/
theorem att_step {att : Bool} {t : Task} {p : Int64}
    (hA : ∀ step ∈ t.line, step.attests = true → step.implements = false ∧
      (step.phase = Testing ∧ step.role = Tester ∨ step.phase = Reviewing ∧ step.role = Reviewer ∨
        step.phase = StepPhase ∧ isLegionRole step.role = false)) (h : AttAt att t p) : isStepPlace t p = true := by
  have hph := att_phase hA h
  have hok := h.2.1
  unfold isStepPlace
  rcases hs : stepAt t p with ⟨step, ok⟩
  rw [hs] at hph hok
  dsimp only at hph hok ⊢
  rw [hok]
  rcases hph with ⟨h1, -⟩ | ⟨h1, -⟩ | ⟨h1, -⟩ <;> rw [h1] <;> decide

theorem ofNat_succ {n : Nat} (h : n + 1 < 2 ^ 63) : Int64.ofNat n + 1 = Int64.ofNat (n + 1) := by
  rw [← Int64.toInt_inj, toInt_succ, toInt_ofNat' (by omega), toInt_ofNat' h]
  split <;> omega

/-- **No step place after the merge's gate**: on a line whose step places come first, a task at a step place whose next
place is none has no step place after it. -/
theorem no_step_after {u : Task} (hN : u.line.length < 2 ^ 62) (hs : StepsFirst u) (h1 : isStepPlace u u.«at» = true)
    (h2 : isStepPlace u (u.«at» + 1) = false) : ∀ p, u.«at» < p → isStepPlace u p = false := by
  intro p hp
  cases hsp : isStepPlace u p with
  | false => rfl
  | true =>
    exfalso
    obtain ⟨k, hk, rfl⟩ := place_of_ok hN (ok_of_step hsp)
    obtain ⟨j, hj, hj'⟩ := place_of_ok hN (ok_of_step h1)
    rw [hj'] at hp h2
    rw [ofNat_succ (by omega)] at h2
    have hjk : j < k := by
      rw [Int64.lt_iff_toInt_lt, toInt_ofNat' (by omega), toInt_ofNat' (by omega)] at hp
      omega
    rcases Nat.lt_or_ge (j + 1) k with h | h
    · rw [hs (j + 1) k h hk hsp] at h2
      exact absurd h2 (by decide)
    · have hk' : k = j + 1 := by omega
      subst hk'
      rw [hsp] at h2
      exact absurd h2 (by decide)

/-- **No attesting place after the merge's gate**: a task at its line's last step place before the retro and the merge
has no place its attestation reads after its place. -/
theorem noAttAfter_of_last {a x : Stepping} {ti : Nat} (hF : SelfFrame a.s) (h : KS a x)
    (hls : SettleFrame.lastStepOf (x.s.tasks.getD ti default) = true) : NoAttAfter a x ti := by
  intro himp p hp ha
  simp only [SettleFrame.lastStepOf, Bool.and_eq_true] at hls
  have h2 : isStepPlace (x.s.tasks.getD ti default) ((x.s.tasks.getD ti default).«at» + 1) = false := by
    simpa using hls.2
  by_cases hti : ti < x.s.tasks.length
  · obtain ⟨hN, hA⟩ := KS.line hF h ti
    have hsf := (KS.frame hF h).steps _ (getD_mem' hti)
    have := no_step_after hN hsf hls.1 h2 p hp
    rw [att_step hA ha] at this
    exact absurd this (by decide)
  · rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega)] at himp
    exact absurd himp (by decide)

/-- A wait for attestation keeps the frame where the waiting task holds its own current pass at its place where its
attestation reads it there (`MoveOK`): the place it waits at is behind it. -/
theorem KS.waitAttestation {a x : Stepping} {ti : Nat} (h : KS a x) (hm : MoveOK a x ti) (hn : NoAttAfter a x ti) :
    KS a (waitAttestation x ti) := by
  unfold Workflow.waitAttestation
  dsimp only
  split
  · refine KS.put (KS.forgetRunningAgent (KS.mootOwed h)) rfl rfl rfl ?_
    have hT := h.task ti
    refine ⟨hT.1, hT.2.1, fun himp => ⟨fun k hk ha hB => ?_, fun hs => (hT.2.2 himp).2 hs⟩⟩
    rcases hB with hB | hB | ⟨-, hB⟩
    · exact (hT.2.2 himp).1 k hk ha (Or.inl hB)
    · exact (hT.2.2 himp).1 k hk ha (Or.inr (Or.inl hB))
    · rcases le_cases hB with hlt | heq
      · exact absurd ha (hn himp _ hlt)
      · have := hm himp (by rw [heq]; exact ha)
        rw [← heq]
        exact this
  · exact h

theorem doneOrSame_fields {x y : Task} (h : SettleFrame.DoneOrSame x y) :
    y.id = x.id ∧ y.line = x.line ∧ y.«at» = x.«at» ∧ y.passedHead = x.passedHead := by
  rcases h with rfl | ⟨-, rfl⟩ <;> exact ⟨rfl, rfl, rfl, rfl⟩

/-- **The record of the pass and the merge's gate** (`passAttested`) keep the frame where the task holds its own
current pass at its place; where the task does not wait at the gate, it leaves it waiting for nothing, still holding
that pass. -/
theorem KS.passAttested {a x : Stepping} {ti : Nat} (hF : SelfFrame a.s) (h : KS a x) (hm : MoveOK a x ti) :
    KS a (Workflow.passAttested x ti).2 ∧ ((Workflow.passAttested x ti).1 = false →
      MoveOK a (Workflow.passAttested x ti).2 ti ∧
      (ti < x.s.tasks.length → ((Workflow.passAttested x ti).2.s.tasks.getD ti default).wait = "")) := by
  obtain ⟨hid, hl, hn, hst, hat, hw, hj, hp, hch⟩ := passRecorded_spec x ti
  have hT := passRecorded_ok (ti := ti) hF h
  have hpT : implements (x.s.tasks.getD ti default) = true →
      AttAt a.s.attests (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at» →
      (SettleFrame.passRecorded x ti).1.passedHead = (x.s.tasks.getD ti default).passedHead := by
    intro himp ha
    rcases hp with hp | ⟨-, hc⟩
    · exact hp
    · rcases hc with hc | hc
      · rw [hc] at ha
        exact absurd ha (not_att_lastImpl (KS.line hF h ti).1
          (fun step hs hsa => ((KS.line hF h ti).2 step hs hsa).1))
      · rw [hc] at himp; exact absurd himp (by decide)
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq, SettleFrame.passGate_eq]
  generalize hR : SettleFrame.passRecorded x ti = R at hid hl hn hst hat hw hj hp hch hT hpT
  obtain ⟨T, ch⟩ := R
  dsimp only at hid hl hn hst hat hw hj hp hch hT hpT ⊢
  have hP : KS a { x with s.tasks := putTask x.s.tasks ti T } := KS.put h rfl rfl rfl hT
  have hPget : ti < x.s.tasks.length → ({ x with s.tasks := putTask x.s.tasks ti T } : Stepping).s.tasks.getD ti default
      = T := fun hti => by
    show (x.s.tasks.set ti T).getD ti default = T
    rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hti, Option.getD_some]
  have hmP : MoveOK a { x with s.tasks := putTask x.s.tasks ti T } ti := by
    by_cases hti : ti < x.s.tasks.length
    · refine MoveOK.transfer hm ?_ ?_ ?_ ?_ <;> rw [hPget hti]
      · exact hid
      · exact hl
      · exact hat
      · exact hpT
    · have e : ({ x with s.tasks := putTask x.s.tasks ti T } : Stepping).s.tasks.getD ti default = default := by
        show (x.s.tasks.set ti T).getD ti default = default
        rw [List.set_eq_of_length_le (by omega), List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega)]
        rfl
      exact MoveOK.nonImpl (by rw [e]; decide)
  have hnP : SettleFrame.lastStepOf (x.s.tasks.getD ti default) = true →
      NoAttAfter a { x with s.tasks := putTask x.s.tasks ti T } ti := by
    intro hls
    by_cases hti : ti < x.s.tasks.length
    · refine NoAttAfter.transfer (noAttAfter_of_last hF h hls) ?_ ?_ <;> rw [hPget hti]
      · exact hl
      · exact hat
    · have e : ({ x with s.tasks := putTask x.s.tasks ti T } : Stepping).s.tasks.getD ti default = default := by
        show (x.s.tasks.set ti T).getD ti default = default
        rw [List.set_eq_of_length_le (by omega), List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega)]
        rfl
      exact NoAttAfter.nonImpl (by rw [e]; decide)
  have hM : KS a (Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks ti T } ti).2 := KS.mergeAttested hP
  have hD := (SettleFrame.whole_mergeAttested { x with s.tasks := putTask x.s.tasks ti T } ti).2 ti
  obtain ⟨d1, d2, d3, d4⟩ := doneOrSame_fields hD
  have hmM : MoveOK a (Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks ti T } ti).2 ti :=
    MoveOK.transfer hmP d1 d2 d3 (fun _ _ => d4)
  have hnM : SettleFrame.lastStepOf (x.s.tasks.getD ti default) = true →
      NoAttAfter a (Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks ti T } ti).2 ti :=
    fun hls => (hnP hls).transfer d2 d3
  have hlx : x.s.tasks.length = a.s.tasks.length := h.2.2.2.1
  generalize Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks ti T } ti = M at hM hmM hnM ⊢
  obtain ⟨held, Y⟩ := M
  dsimp only at hM hmM hnM ⊢
  have hlY : Y.s.tasks.length = a.s.tasks.length := hM.2.2.2.1
  split
  · rename_i hg
    have hls : SettleFrame.lastStepOf (x.s.tasks.getD ti default) = true := by
      simp only [Bool.and_eq_true] at hg
      exact hg.1.2
    split
    · exact ⟨KS.waitAttestation hM hmM (hnM hls), fun hf => by simp at hf⟩
    · split
      · rename_i hwne
        refine ⟨KS.put hM rfl rfl rfl (TaskOK.waitNe (KS.task hM ti) rfl rfl rfl rfl rfl (by dsimp only; decide)),
          fun _ => ⟨MoveOK.transfer_set hmM rfl rfl rfl (fun _ _ => rfl), fun hti => ?_⟩⟩
        show ((Y.s.tasks.set ti _).getD ti default).wait = ""
        rw [List.getD_eq_getElem?_getD, List.getElem?_set_self (by omega), Option.getD_some]
      · rename_i hweq
        exact ⟨hM, fun _ => ⟨hmM, fun _ => by simpa using hweq⟩⟩
  · split
    · refine ⟨KS.put h rfl rfl rfl (TaskOK.waitNe hT rfl rfl rfl rfl rfl (by dsimp only; decide)),
        fun _ => ⟨MoveOK.transfer_set hm hid hl hat hpT, fun hti => ?_⟩⟩
      show ((x.s.tasks.set ti _).getD ti default).wait = ""
      rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hti, Option.getD_some]
    · rename_i hch'
      have hch'' : ch = false := by simpa using hch'
      exact ⟨h, fun _ => ⟨hm, fun _ => (hch hch'').2⟩⟩

/-- The task at its index after a move on's pass is entered at that index. -/
theorem EnterOK.of_at {a y : Stepping} {ti : Nat} {T : Task} (hy : KS a y) (hti : ti < y.s.tasks.length)
    (hT : TaskOK a.s ti T) (hid : T.id = (y.s.tasks.getD ti default).id) : EnterOK a T := by
  show TaskOK a.s (taskIndex a.s.tasks T.id).1 T
  rw [hid, ← hy.index, Rows.taskIndex_nodup hy.nodup hti]
  exact hT

/-- The task a move on makes passed or done at its line's end keeps the clause: each attesting place of its line is
before its place, or its place, where it holds its own current pass. -/
theorem TaskOK.doneState {a s' : State} {ti : Nat} {u : Task} (hF : SelfFrame a) (hT : TaskOK a ti u)
    (hm : implements u = true → AttAt a.attests u u.«at» → OwnAt a.evidence u u.«at»)
    (hgt : u.«at» + 1 > Int64.ofNat u.line.length) : TaskOK a ti { u with state := doneState s' u } := by
  refine ⟨hT.1, hT.2.1, ?_⟩
  unfold Workflow.doneState
  split
  · intro himp
    have hN := (TaskOK.lineOf hF hT).1
    refine ⟨fun k hk ha _ => ?_, fun _ => hgt⟩
    rcases lt_of_end hN hk hgt with h1 | h1
    · exact (hT.2.2 himp).1 k hk ha (Or.inr (Or.inl h1))
    · rw [h1] at ha ⊢
      exact hm himp ha
  · exact clause_notPassed hT.2.2 rfl rfl rfl (by dsimp only; decide) rfl (Or.inl rfl)

/-- The task a move on moves to its next place keeps the clause: the place it leaves is behind it, and it holds its
own current pass there. -/
theorem TaskOK.atSucc {a : State} {ti : Nat} {u : Task} (hF : SelfFrame a) (hT : TaskOK a ti u)
    (hm : implements u = true → AttAt a.attests u u.«at» → OwnAt a.evidence u u.«at»)
    (hle : ¬ (u.«at» + 1 > Int64.ofNat u.line.length)) (hw : u.wait = "") :
    TaskOK a ti { u with «at» := u.«at» + 1 } := by
  refine ⟨hT.1, hT.2.1, fun himp => ⟨fun k hk ha hB => ?_, fun hs => absurd ((hT.2.2 himp).2 hs) hle⟩⟩
  have hN := (TaskOK.lineOf hF hT).1
  rcases hB with hB | hB | ⟨hB, -⟩
  · exact absurd ((hT.2.2 himp).2 hB) hle
  · rcases lt_succ_cases (show k + 1 < 2 ^ 63 by have : k < u.line.length := hk; omega) hB with h1 | h1
    · exact (hT.2.2 himp).1 k hk ha (Or.inr (Or.inl h1))
    · rw [h1] at ha ⊢
      exact hm himp ha
  · rw [hw] at hB
    exact absurd hB (by decide)

/-- **A move on keeps the frame** where the task it moves holds its own current pass at its place where its
attestation reads it there (`MoveOK`). -/
theorem KS.moveOn {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (hF : SelfFrame a.s)
    (h : KS a x) (hm : MoveOK a x ti) (hti : ti < x.s.tasks.length) : KS a (moveOn x ti c n w) := by
  obtain ⟨hP, hP2⟩ := KS.passAttested (ti := ti) hF h hm
  have hlen : ti < (Workflow.passAttested x ti).2.s.tasks.length := by rw [hP.2.2.2.1, ← h.2.2.2.1]; exact hti
  ok_unfold [Workflow.moveOn]
  generalize Workflow.passAttested x ti = P at hP hP2 hlen ⊢
  obtain ⟨held, Y⟩ := P
  dsimp only at hP hP2 hlen ⊢
  cases held with
  | true =>
    simp only [↓reduceIte]
    split
    · exact KS.emit hP
    · exact hP
  | false =>
    obtain ⟨hmY, hwY⟩ := hP2 rfl
    have hwY' := hwY hti
    simp only [Bool.false_eq_true, ↓reduceIte]
    repeat' ks_step
    all_goals first
      | exact TaskOK.doneState hF (KS.task hP ti) hmY (by assumption)
      | exact EnterOK.of_at hP hlen (TaskOK.atSucc hF (KS.task hP ti) hmY (by assumption) hwY') rfl
      | exact TaskOK.atSucc hF (KS.task hP ti) hmY (by assumption) hwY'

/-! ## The returns -/

theorem getD_id_of {l m : List Task} (h : l.map (·.id) = m.map (·.id)) (i : Nat) :
    (l.getD i default).id = (m.getD i default).id := by
  have h' := congrArg (fun l => l[i]?) h
  simp only [List.getElem?_map] at h'
  simp only [List.getD_eq_getElem?_getD]
  rcases hl : l[i]? with _ | x <;> rcases hm : m[i]? with _ | y <;> simp_all

/-- A return goes back no later than the task's place: to the place the report names (before the task's place), the
first implementation before it, or its own place. -/
theorem returnPlace_le {u : Task} {rt : Int64} (hN : u.line.length < 2 ^ 62) (hrt : 0 < rt → rt ≤ u.«at») :
    returnPlace u rt ≤ u.«at» := by
  unfold returnPlace
  split
  · exact hrt ‹_›
  · dsimp only
    split
    · rename_i hne
      obtain ⟨hs1, hs2⟩ := Rows.returnTarget_spec u hN
      by_cases hex : ∃ j, Rows.ImplBefore u j
      · obtain ⟨j, hj, hb, -⟩ := hs1 hex
        rw [hj, Int64.le_iff_toInt_le, toInt_ofNat' (by have := hb.1; omega)]
        have := hb.2.1
        omega
      · rw [hs2 hex] at hne
        exact absurd hne (by decide)
    · exact Int64.le_refl _

/-- A task sent back, not passed, waiting for nothing, at a place not after its own, keeps the clause. -/
theorem TaskOK.backTo {a : State} {ti : Nat} {u T : Task} (hT : TaskOK a ti u) (hsh : shape T = shape u)
    (hj : T.joinedInputs = u.joinedInputs) (hp : T.passedHead = u.passedHead) (hst : T.state = u.state)
    (hnp : u.state ≠ TaskPassed) (hw : T.wait = "") (hat : T.«at» ≤ u.«at») : TaskOK a ti T := by
  refine ⟨hsh.trans hT.1, hj ▸ hT.2.1, clause_shrink hT.2.2 (shape_eq hsh).2.2 (shape_eq hsh).1 hp ?_ ?_⟩
  · intro p hB
    rcases hB with hB | hB | ⟨hB, -⟩
    · exact absurd (hst ▸ hB) hnp
    · exact Or.inr (Or.inl (Int64.lt_of_lt_of_le hB hat))
    · rw [hw] at hB
      exact absurd hB (by decide)
  · intro _ hs
    exact absurd (hst ▸ hs) hnp

/-- A task at its last implementation, running and waiting for nothing, may stand anywhere its shape does. -/
theorem TaskOK.atLast {a : State} {i : Nat} {u T : Task} (hT : TaskOK a i u) (hsh : shape T = shape u)
    (hj : T.joinedInputs = u.joinedInputs) (hst : T.state = TaskRunning) (hw : T.wait = "")
    (hat : T.«at» = lastImplementation T) : TaskOK a i T :=
  ⟨hsh.trans hT.1, hj ▸ hT.2.1, clause_atLast hst hw hat⟩

/-- A task that implements nothing may stand anywhere its shape does. -/
theorem TaskOK.nonImpl {a : State} {i : Nat} {u T : Task} (hT : TaskOK a i u) (hsh : shape T = shape u)
    (hj : T.joinedInputs = u.joinedInputs) (himp : implements u = false) : TaskOK a i T :=
  ⟨hsh.trans hT.1, hj ▸ hT.2.1, clause_nonImpl (by rw [implements_line (shape_eq hsh).2.2]; exact himp)⟩

theorem getD_of_ge {l : List Task} {i : Nat} (h : l.length ≤ i) : l.getD i default = default := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none h]
  rfl

/-- A failed input the return sends back is a task of the list: past it, the zero task is not revocable. -/
theorem index_of_revocable {l : List Task} {id : String} (h : revocable (l.getD (taskIndex l id).1 default) = true) :
    (taskIndex l id).1 < l.length := by
  by_cases hc : (taskIndex l id).1 < l.length
  · exact hc
  · rw [getD_of_ge (by omega)] at h
    exact absurd h (by decide)

/-- A task with an implementing place is a task of the list. -/
theorem index_of_lastImpl {l : List Task} {id : String} (h : lastImplementation (l.getD (taskIndex l id).1 default) ≠ 0) :
    (taskIndex l id).1 < l.length := by
  by_cases hc : (taskIndex l id).1 < l.length
  · exact hc
  · rw [getD_of_ge (by omega)] at h
    exact absurd (by decide) h

theorem KS.returnInputStep {a p : Stepping} {t : Task} {row : Row} {carried : Handoff} {id : String}
    (h : KS a p) : KS a (returnInputStep p t row carried id) := by
  unfold _root_.ProgressLine.Workflow.returnInputStep
  dsimp only
  split
  · exact h
  · rename_i hc
    have hrev : revocable (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) = true := by
      cases hr : revocable (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)
      · simp only [hr, Bool.not_false, Bool.true_or, not_true_eq_false] at hc
      · rfl
    have hi := index_of_revocable hrev
    have hT : TaskOK a.s (taskIndex p.s.tasks id).1 (returnedInput p.s id) :=
      TaskOK.atLast (KS.task h _) rfl rfl rfl rfl (lastImpl_line rfl).symm
    have hput : KS a { p with s.tasks := putTask p.s.tasks (taskIndex p.s.tasks id).1 (returnedInput p.s id) } :=
      KS.put h rfl rfl rfl hT
    exact KS.markAgentWait (KS.oweFailedFrom (KS.enter hput (EnterOK.of_at h hi hT rfl)))

theorem KS.returnMoved {a p : Stepping} {id : String} {why : FailedInput} (h : KS a p)
    (h0 : lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) ≠ 0) :
    KS a (returnMoved p id why) := by
  unfold _root_.ProgressLine.Workflow.returnMoved
  dsimp only
  have hi := index_of_lastImpl h0
  have hT : TaskOK a.s (taskIndex p.s.tasks id).1 (returnedInput p.s id) :=
    TaskOK.atLast (KS.task h _) rfl rfl rfl rfl (lastImpl_line rfl).symm
  have hput : KS a { p with s.tasks := putTask p.s.tasks (taskIndex p.s.tasks id).1 (returnedInput p.s id) } :=
    KS.put h rfl rfl rfl hT
  exact KS.markAgentWait (KS.oweFailedFrom (KS.enter hput (EnterOK.of_at h hi hT rfl)))


/-- A failed input's return (`returnInput`) to its last implementation, its index a task of the list. -/
theorem KS.returnInput {a x : Stepping} {id : String} {place : Int64} {why : FailedInput} {c : Handoff}
    (h : KS a x) (hi : (taskIndex x.s.tasks id).1 < x.s.tasks.length)
    (hp : place = lastImplementation (x.s.tasks.getD (taskIndex x.s.tasks id).1 default)) :
    KS a (returnInput x id place why c) := by
  have hT : TaskOK a.s (taskIndex x.s.tasks id).1 { (x.s.tasks.getD (taskIndex x.s.tasks id).1 default) with
      «at» := place, state := TaskRunning, wait := "",
      pass := (x.s.tasks.getD (taskIndex x.s.tasks id).1 default).pass + 1 } :=
    TaskOK.atLast (KS.task h _) rfl rfl rfl rfl (hp.trans (lastImpl_line rfl).symm)
  ok_unfold [Workflow.returnInput]
  repeat' ks_step
  all_goals first
    | exact hT
    | exact EnterOK.of_at h hi hT rfl

/-- A rejoin of a task that implements leaves the stepping as it was. -/
theorem rejoin_impl {x : Stepping} {ti : Nat} (hi : implements (x.s.tasks.getD ti default) = true) :
    Workflow.rejoinAttester x ti = x := by
  unfold Workflow.rejoinAttester
  dsimp only
  rcases hs : stepAt (x.s.tasks.getD ti default) (firstAttesting (x.s.tasks.getD ti default)) with ⟨step, ok⟩
  have hi' : implements (x.s.tasks[ti]?.getD default) = true := by rwa [List.getD_eq_getElem?_getD] at hi
  simp [hi']

/-- A rejoin moves a task that implements nothing. -/
theorem KS.rejoinAttester {a x : Stepping} {ti : Nat} (h : KS a x) : KS a (Workflow.rejoinAttester x ti) := by
  by_cases hi : implements (x.s.tasks.getD ti default) = true
  · rw [rejoin_impl hi]
    exact h
  · have himp : implements (x.s.tasks.getD ti default) = false := by simpa using hi
    ok_unfold [Workflow.rejoinAttester]
    repeat' ks_step
    all_goals exact TaskOK.nonImpl (KS.task h ti) rfl rfl himp

/-- The return of attested work: its task waits for its attestation (it implements nothing), and each revocable failed
input goes back to its last implementation (`returnAttested_input_trace`, `ProofsReturn.lean`). -/
theorem KS.returnAttested {a x : Stepping} {ti : Nat} {c : Handoff} (h : KS a x) :
    KSP a (returnAttested x ti c) := by
  show KS a (Workflow.returnAttested x ti c).2
  by_cases hg : (!x.s.attests || implements (x.s.tasks.getD ti default) ||
      (attestedInputs x.s (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).length == 0) = true
  · unfold Workflow.returnAttested
    simp only [Id.run_pure, hg, ↓reduceIte]
    exact h
  by_cases hf : (failedFor x ti).length == 0
  · unfold Workflow.returnAttested
    simp only [hg, Bool.false_eq_true, ↓reduceIte]
    simp only [failedFor] at hf
    simp only [hf, ↓reduceIte]
    exact h
  have hg' := Bool.of_not_eq_true hg
  simp only [Bool.or_eq_false_iff, Bool.not_eq_false', beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff] at hg'
  obtain ⟨⟨ha, himp⟩, hins⟩ := hg'
  have hf' : failedFor x ti ≠ [] := by
    intro hn
    rw [hn] at hf
    exact hf rfl
  rw [returnAttested_input_trace x ti c ha himp hins hf', returnInputTrace_loop]
  refine forIn_inv (KS a) ?_ fun _ _ p hp => KS.returnInputStep hp
  unfold failedTells
  exact forIn_inv (KS a) (KS.waitAttestation h (MoveOK.nonImpl himp) (NoAttAfter.nonImpl himp))
    fun _ _ p hp => KS.tellInputHead hp

/-- Where `returnAttested` returns nothing, it leaves the stepping as it was. -/
theorem returnAttested_false {x : Stepping} {ti : Nat} {c : Handoff} (h : (returnAttested x ti c).1 = false) :
    (returnAttested x ti c).2 = x := by
  by_cases hg : (!x.s.attests || implements (x.s.tasks.getD ti default) ||
      (attestedInputs x.s (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).length == 0) = true
  · unfold Workflow.returnAttested
    simp only [Id.run_pure, hg, ↓reduceIte]
  by_cases hf : (failedFor x ti).length == 0
  · unfold Workflow.returnAttested
    simp only [hg, Bool.false_eq_true, ↓reduceIte]
    simp only [failedFor] at hf
    simp only [hf, ↓reduceIte]
    rfl
  · exfalso
    unfold Workflow.returnAttested at h
    simp only [hg, Bool.false_eq_true, ↓reduceIte] at h
    simp only [failedFor] at hf
    simp only [hf, Bool.false_eq_true, ↓reduceIte] at h
    simp at h

/-- **A return keeps the frame** where its task has not passed and the place a report names is not after its own. -/
theorem KS.returnWork {a x : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String} {n : Notice}
    {w : StepRecord} (hF : SelfFrame a.s) (h : KS a x) (hti : ti < x.s.tasks.length)
    (hnp : (x.s.tasks.getD ti default).state ≠ TaskPassed)
    (hrt : 0 < rt → rt ≤ (x.s.tasks.getD ti default).«at») : KS a (Workflow.returnWork x ti rt c reason n w) := by
  have hr : KS a (Workflow.returnAttested x ti c).2 := KS.returnAttested h
  have hrf : (Workflow.returnAttested x ti c).1 = false → (Workflow.returnAttested x ti c).2 = x :=
    returnAttested_false
  have hN := (KS.line hF h ti).1
  ok_unfold [Workflow.returnWork]
  generalize Workflow.returnAttested x ti c = P at hr hrf ⊢
  obtain ⟨ret, Y⟩ := P
  dsimp only at hr hrf ⊢
  cases ret with
  | true =>
    simp only [↓reduceIte]
    split
    · exact KS.emit hr
    · exact hr
  | false =>
    have hY : Y = x := hrf rfl
    subst hY
    simp only [Bool.false_eq_true, ↓reduceIte]
    repeat' ks_step
    all_goals first
      | exact TaskOK.backTo (KS.task h ti) rfl rfl rfl rfl hnp rfl (returnPlace_le hN hrt)
      | exact EnterOK.of_at h hti (TaskOK.backTo (KS.task h ti) rfl rfl rfl rfl hnp rfl (returnPlace_le hN hrt)) rfl

theorem KS.returnInputs {a x : Stepping} {ids : List String} {base : FailedInput} {c : Handoff} (h : KS a x) :
    KS a (returnInputs x ids base c) := by
  unfold Workflow.returnInputs
  refine ks_run (ks_forIn h fun id _ y hy => ?_)
  dsimp only
  split
  · exact ksStep_yield hy
  · rename_i hc
    have hrev : revocable (y.s.tasks.getD (taskIndex y.s.tasks id).1 default) = true := by
      cases hr : revocable (y.s.tasks.getD (taskIndex y.s.tasks id).1 default)
      · simp only [hr, Bool.not_false, Bool.true_or, not_true_eq_false] at hc
      · rfl
    refine ksStep_yield ?_
    exact KS.returnInput hy (index_of_revocable hrev) rfl

theorem KS.reenterReview {a x : Stepping} {ti : Nat} (h : KS a x) : KS a (reenterReview x ti) := by
  by_cases hc : taskIndex x.s.tasks (x.s.tasks.getD ti default).id = (ti, true) ∧
      (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).1.phase = Reviewing
  · rw [SettleFrame.reenterReview_of_index x ti hc.1 hc.2]
    have hti : ti < x.s.tasks.length := by
      have := SettleFrame.taskIndex_bound (l := x.s.tasks) (id := (x.s.tasks.getD ti default).id) (by rw [hc.1])
      rwa [hc.1] at this
    have hT : TaskOK a.s ti { (x.s.tasks.getD ti default) with wait := "" } :=
      TaskOK.waitNe (KS.task h ti) rfl rfl rfl rfl rfl (by dsimp only; decide)
    exact KS.enter (KS.put h rfl rfl rfl hT) (EnterOK.of_at h hti hT rfl)
  · rw [SettleFrame.reenterReview_of_not x ti hc]
    exact h

theorem KS.releaseHeldRetro {a x : Stepping} (h : KS a x) : KS a (releaseHeldRetro x) := by
  ok_unfold [Workflow.releaseHeldRetro]
  repeat' ks_step
  all_goals
    rename_i ti y hy hc _ _
    by_cases hti : ti < y.s.tasks.length
    · exact EnterOK.notPassed (KS.fresh_at hy hti) rfl rfl rfl (by dsimp only; decide) rfl (Or.inl rfl)
    · exfalso
      rw [getD_of_ge (by omega)] at hc
      exact hc (by decide)

/-- The settle's last pass returns or rejoins tasks. -/
theorem KS.returnLacking {a x : Stepping} (h : KS a x) : KS a (returnLacking x) := by
  rw [returnLacking_eq]
  split
  · exact h
  · exact ks_run (ks_forIn h fun t _ p hp => ksStep_yield (by
      unfold lackingStep
      split
      · rename_i hc
        refine KS.returnMoved hp ?_
        simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at hc
        exact hc.2
      · split
        · exact KS.rejoinAttester hp
        · exact hp))

/-! ## The settle of the attestations -/

/-- One task's settle (`SettleAttest.settleStep`): a rejoin, a review entered again, or a move on of a task that waits
for its attestation, which stands at its index as the settle read it, its own place behind it. -/
theorem KS.settleStep {a x : Stepping} {settled : State} {t : Task} (hF : SelfFrame a.s) (h : KS a x)
    (hfound : (taskIndex x.s.tasks t.id).2 = true)
    (hget : t.state = TaskRunning → t.wait = WaitAttestation →
      x.s.tasks.getD (taskIndex x.s.tasks t.id).1 default = t) :
    KS a (SettleAttest.settleStep settled t x) := by
  have hy := SettleAttest.settleBody_yield settled t x
  have hti : (taskIndex x.s.tasks t.id).1 < x.s.tasks.length := SettleFrame.taskIndex_bound hfound
  generalize SettleAttest.settleStep settled t x = y at hy
  unfold SettleAttest.settleBody at hy
  dsimp only [Id.run, pure, bind] at hy
  generalize taskIndex x.s.tasks t.id = p at hy hti hget
  obtain ⟨ti, b⟩ := p
  dsimp only at hy hti hget
  repeat' split at hy
  all_goals (injection hy with hy; subst hy)
  all_goals first
    | exact h
    | exact KS.rejoinAttester h
    | exact KS.reenterReview h
    | (refine KS.moveOn hF h (MoveOK.of_behind hF h ?_) hti
       have hrw : t.state = TaskRunning ∧ t.wait = WaitAttestation := by
         constructor <;> (apply Classical.byContradiction; intro hne; simp_all)
       rw [hget hrw.1 hrw.2]
       exact Or.inr (Or.inr ⟨hrw.2, Int64.le_refl _⟩))

/-- **One pass of the settle keeps the frame**: each task's settle reads it at its index as the finish left it, or made
done (`MainGate.settleAt_from`). -/
theorem KS.settlePass {a x : Stepping} (hF : SelfFrame a.s) (h : KS a x) : KS a (settlePass x) := by
  by_cases hal : (!x.s.attests || x.s.lingers) = true
  · rw [SettleAttest.settlePass_eq]
    simp only [hal, ↓reduceIte]
    exact h
  have ha : x.s.attests = true := by
    cases h1 : x.s.attests
    · simp [h1] at hal
    · rfl
  have hl : x.s.lingers = false := by
    cases h1 : x.s.lingers
    · rfl
    · simp [h1] at hal
  have hN := KS.nodup h
  rw [(SettleAttest.settle_loop x hN ha hl).2.2.2.2.1]
  have hfin : KS a (Workflow.finishAttested x) := KS.finishAttested h
  have hids : (Workflow.finishAttested x).s.tasks.map (·.id) = x.s.tasks.map (·.id) :=
    (SettleFrame.whole_finishAttested x).1.2.2.1
  suffices H : ∀ n, n ≤ (Workflow.finishAttested x).s.tasks.length → KS a (SettleAttest.settleAt x n) from
    H _ (Nat.le_refl _)
  intro n
  induction n with
  | zero =>
    intro _
    have h0 : SettleAttest.settleAt x 0 = Workflow.finishAttested x := by unfold SettleAttest.settleAt; simp
    rw [h0]
    exact hfin
  | succ n ih =>
    intro hn
    have hk := ih (by omega)
    rw [SettleAttest.settleAt_succ x (by omega)]
    obtain ⟨hid, hd⟩ := MainGate.settleAt_from x hN n (by omega)
    have hxN : ((SettleAttest.settleAt x n).s.tasks.map (·.id)).Nodup := by rw [hid]; exact hN
    have hxl : n < (SettleAttest.settleAt x n).s.tasks.length := by
      rw [SettleFrame.length_of_ids hid, ← SettleFrame.length_of_ids hids]
      omega
    have hti : taskIndex (SettleAttest.settleAt x n).s.tasks ((Workflow.finishAttested x).s.tasks.getD n default).id =
        (n, true) := by
      rw [← getD_id_of (hid.trans hids.symm) n]
      exact C5Frames.taskIndex_nodup hxN hxl
    refine KS.settleStep hF hk (by rw [hti]) fun hr _ => ?_
    rw [hti]
    exact (hd n (Nat.le_refl n)).of_ne (by rw [hr]; decide)

theorem KS.rerunDone {a x : Stepping} (h : KS a x) : KS a (rerunDone x) := by
  unfold Workflow.rerunDone
  split
  · exact h
  · refine ks_foldl h fun y t hy => ?_
    unfold Workflow.rerunStep
    split
    · exact KS.rejoinAttester hy
    · exact hy

theorem KS.settlePassDone {a x : Stepping} (hF : SelfFrame a.s) (h : KS a x) : KS a (settlePassDone x) :=
  KS.settlePass hF (KS.rerunDone h)

/-- **The settle of the attestations keeps the frame.** -/
theorem KS.settleAttestations {a x : Stepping} (hF : SelfFrame a.s) (h : KS a x) : KS a (settleAttestations x) :=
  SettleRepeat.settle_inv (KS a) (fun _ hy => KS.settlePassDone hF hy) x h

end SelfCovStep

end Workflow

end ProgressLine
