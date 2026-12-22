import Cores.Daemon.TableWitnesses

namespace Daemon.Faults

open Daemon.Witness

def noticeID : ID := ⟨"notice", "issue", 1⟩
def noticeOpen : TableEvent := openEvent 1000 ⟨"notice", "issue", 1, architect, Core.DeliverBound, 0⟩
def noticeClose : TableEvent := closeEvent 2000 ⟨"notice", "issue", 1, "carried"⟩
def publishResult : TableEvent := { kind := "publish_result", at_ := 2000, ref := noticeID }

/-- `prune` of the first entry of `id`; with none, the copy's step. -/
def pruneHeld (l : Limits) (t : Table) (e : TableEvent) (id : ID) : Table × List TableEffect :=
  match find? id t.entries with
  | some x => prune t id x
  | none => stepTable l t e

def closeFault (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  if e.kind = "close" then pruneHeld l t e (closeID e.close) else stepTable l t e

def publishFault (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  if e.kind = "publish_result" then pruneHeld l t e e.ref else stepTable l t e

/-- The table holding the notice, from `noticeOpen` under `step`. -/
def holdingNotice (step : StepFn) : Table :=
  stateAt step defaultLimits (alone step defaultLimits [noticeOpen]) 1

theorem close_breaks_notice_discharge : ¬ NoticeDischarge closeFault := by
  intro h
  have result := h defaultLimits (holdingNotice closeFault) noticeClose noticeID
    (newEntry defaultLimits 1000 121000 noticeOpen.open_) (by decide) (by decide) (by decide)
  revert result
  decide

theorem publish_breaks_notice_discharge : ¬ NoticeDischarge publishFault := by
  intro h
  have result := h defaultLimits (holdingNotice publishFault) publishResult noticeID
    (newEntry defaultLimits 1000 121000 noticeOpen.open_) (by decide) (by decide) (by decide)
  revert result
  decide

/-- v-live-rule's planted fault "a close on a send with no turn that carries it refutes
obligation_kept": a Close of a notice, which has no work outcome, ends it. -/
theorem close_breaks_obligation_kept : ¬ Kept closeFault := by
  rintro ⟨-, -, -, hrefused, -⟩
  have := (hrefused defaultLimits (holdingNotice closeFault) noticeClose rfl (by decide)).1
  revert this
  decide

/-- The publish result of a notice, which no turn carried, ends it: no permitted end of R7. -/
theorem publish_breaks_obligation_kept : ¬ Kept publishFault := by
  rintro ⟨hkept, -⟩
  have hx : find? noticeID (holdingNotice publishFault).entries =
      some (newEntry defaultLimits 1000 121000 noticeOpen.open_) := by decide
  rcases (hkept defaultLimits _ publishResult noticeID _ hx).1 with ⟨x', hx', -⟩ | ⟨-, hend⟩
  · have hgone : find? noticeID (publishFault defaultLimits
        (holdingNotice publishFault) publishResult).1.entries = none := by
      decide
    rw [hgone] at hx'
    cases hx'
  · revert hend
    decide

/-- The control: on the same notice the copy refuses the Close and ignores the publish result,
keeping the notice, where each fault removes it. -/
theorem notice_faults_valid :
    (stepTable defaultLimits (holdingNotice stepTable) noticeClose).1.entries =
      (holdingNotice stepTable).entries ∧
    (stepTable defaultLimits (holdingNotice stepTable) publishResult).1.entries =
      (holdingNotice stepTable).entries ∧
    find? noticeID (closeFault defaultLimits (holdingNotice closeFault) noticeClose).1.entries =
      none ∧
    find? noticeID (publishFault defaultLimits (holdingNotice publishFault)
      publishResult).1.entries = none ∧
    find? noticeID (holdingNotice stepTable).entries ≠ none := by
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
