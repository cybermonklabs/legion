import Cores.Daemon.TableWitnesses

namespace Daemon.Faults

open Daemon.Witness

def noticeID : ID := ⟨"notice", "issue", 1⟩
def noticeOpen : TableEvent := openEvent 1000 ⟨"notice", "issue", 1, architect, Core.NoticeBound, 0⟩
def noticeClose : TableEvent := closeEvent 2000 ⟨"notice", "issue", 1, "carried"⟩
def publishResult : TableEvent := { kind := "publish_result", at_ := 2000, ref := noticeID }

def closeFault (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  if e.kind = "close" then prune t (closeID e.close) else stepTable l t e

def publishFault (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  if e.kind = "publish_result" then prune t e.ref else stepTable l t e

theorem close_breaks_notice_discharge : ¬ NoticeDischarge closeFault := by
  intro h
  have result := h defaultLimits (stateAt closeFault defaultLimits [noticeOpen] 1) noticeClose noticeID
    (newEntry defaultLimits 1000 901000 noticeOpen.open_) (by decide) (by decide) (by decide)
  revert result
  decide

theorem publish_breaks_notice_discharge : ¬ NoticeDischarge publishFault := by
  intro h
  have result := h defaultLimits (stateAt publishFault defaultLimits [noticeOpen] 1) publishResult noticeID
    (newEntry defaultLimits 1000 901000 noticeOpen.open_) (by decide) (by decide) (by decide)
  revert result
  decide

/-- v-live-rule's planted fault "a close on a send with no turn that carries it refutes
obligation_kept": a Close of a notice, which has no work outcome, ends it. -/
theorem close_breaks_obligation_kept : ¬ Kept closeFault := by
  rintro ⟨-, -, -, hrefused, -⟩
  have := (hrefused defaultLimits (stateAt closeFault defaultLimits [noticeOpen] 1) noticeClose rfl
    (by decide) (by decide)).1
  revert this
  decide

/-- The publish result of a notice, which no turn carried, ends it: no permitted end of R7. -/
theorem publish_breaks_obligation_kept : ¬ Kept publishFault := by
  rintro ⟨hkept, -⟩
  have hx : find? noticeID (stateAt publishFault defaultLimits [noticeOpen] 1).entries =
      some (newEntry defaultLimits 1000 901000 noticeOpen.open_) := by decide
  rcases (hkept defaultLimits _ publishResult noticeID _ hx).1 with ⟨x', hx', -⟩ | ⟨-, hend⟩
  · have hgone : find? noticeID (publishFault defaultLimits
        (stateAt publishFault defaultLimits [noticeOpen] 1) publishResult).1.entries = none := by
      decide
    rw [hgone] at hx'
    cases hx'
  · revert hend
    decide

/-- The control: on the same notice the copy refuses the Close and ignores the publish result,
keeping the notice, where each fault removes it. -/
theorem notice_faults_valid :
    (stepTable defaultLimits (stateAt stepTable defaultLimits [noticeOpen] 1) noticeClose).1.entries =
      (stateAt stepTable defaultLimits [noticeOpen] 1).entries ∧
    (stepTable defaultLimits (stateAt stepTable defaultLimits [noticeOpen] 1) publishResult).1.entries =
      (stateAt stepTable defaultLimits [noticeOpen] 1).entries ∧
    find? noticeID (closeFault defaultLimits (stateAt closeFault defaultLimits [noticeOpen] 1)
      noticeClose).1.entries = none ∧
    find? noticeID (publishFault defaultLimits (stateAt publishFault defaultLimits [noticeOpen] 1)
      publishResult).1.entries = none ∧
    find? noticeID (stateAt stepTable defaultLimits [noticeOpen] 1).entries ≠ none := by
  decide

/-- info: 'Daemon.Faults.close_breaks_notice_discharge' depends on axioms: [propext] -/
#guard_msgs in #print axioms close_breaks_notice_discharge
/-- info: 'Daemon.Faults.publish_breaks_notice_discharge' depends on axioms: [propext] -/
#guard_msgs in #print axioms publish_breaks_notice_discharge
/-- info: 'Daemon.Faults.close_breaks_obligation_kept' depends on axioms: [propext] -/
#guard_msgs in #print axioms close_breaks_obligation_kept
/-- info: 'Daemon.Faults.publish_breaks_obligation_kept' depends on axioms: [propext] -/
#guard_msgs in #print axioms publish_breaks_obligation_kept
/-- info: 'Daemon.Faults.notice_faults_valid' depends on axioms: [propext] -/
#guard_msgs in #print axioms notice_faults_valid

end Daemon.Faults
