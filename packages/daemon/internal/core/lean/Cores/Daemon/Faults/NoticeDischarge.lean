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

/-- info: 'Daemon.Faults.close_breaks_notice_discharge' depends on axioms: [propext] -/
#guard_msgs in #print axioms close_breaks_notice_discharge
/-- info: 'Daemon.Faults.publish_breaks_notice_discharge' depends on axioms: [propext] -/
#guard_msgs in #print axioms publish_breaks_notice_discharge

end Daemon.Faults
