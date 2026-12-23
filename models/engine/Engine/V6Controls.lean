import Engine.StartRecovery
import Engine.CloseSafety

namespace Engine.V6

private def todoIssue : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def activeIssue : Issue := { todoIssue with row := todoIssue.row.edit .in_progress false }
private def queue : World := { dispatch := { issues := put (fun _ => none) 0 (some todoIssue) } }
private def reserved : World := { queue with daemon := { slots := [0] } }
private def granted : World := { reserved with dispatch := { reserved.dispatch with
  issues := put reserved.dispatch.issues 0 (some activeIssue) } }
private def wanted : World := { granted with daemon := { granted.daemon with
  attempts := put granted.daemon.attempts 0 (some ⟨⟨0, 0⟩, .architect, .pending⟩) } }

-- Omitting derivation from current Dispatch status leaves the rebooted engine
-- looking only for an attempt it could not have recorded before the crash.
theorem crashAfterGrantControl :
    Move queue .daemon (.reserve 0) reserved ∧
    Move reserved .dispatch (.admit 0) granted ∧ Move granted .daemon .reboot granted ∧
    granted.daemon.attempts 0 = none ∧ Move granted .daemon (.intent 0 0) wanted :=
  ⟨.reserve queue 0 todoIssue 1 rfl rfl (by decide) (by decide),
    .admit reserved 0 todoIssue todoIssue.row.basis rfl (by decide) activeIssue.row ⟨0, 2⟩ rfl,
    .reboot granted, rfl,
    .intent granted 0 activeIssue 0 .architect rfl (Or.inl rfl) (by decide) rfl⟩

private def worker : Attempt := ⟨⟨0, 0⟩, .worker, .running⟩
private def workerOnly : World := { granted with
  daemon := { granted.daemon with attempts := put granted.daemon.attempts 1 (some worker) }
  dispatch := { granted.dispatch with
    work := fun i k => if i = 0 ∧ k = ⟨0, 7⟩ then some ⟨7, 1⟩ else none } }
private def report : AuthoredReport := ⟨⟨0, 0⟩, 1, 10, .workReady, 0, ⟨0, 7⟩, 9⟩
private def authored : World := { workerOnly with agents := { reports := put (fun _ => none) 8 (some report) } }
private def recorded : World := { authored with dispatch := { authored.dispatch with
  recordedReports := put authored.dispatch.recordedReports 8 (some report)
  obligations := put authored.dispatch.obligations 10 (some ⟨⟨0, 0⟩, 0, 2⟩) } }

/-- An architect being absent does not excuse losing an outcome or splitting
    the Dispatch report and its owed decision into two commits. -/
theorem reportWhileArchitectAbsentControl :
    Move workerOnly .agent (.reportAuthored 8) authored ∧ authored.daemon.attempts 0 = none ∧
    Move authored .dispatch (.reportRecorded 8) recorded ∧
    recorded.dispatch.recordedReports 8 = some report ∧
    recorded.dispatch.obligations 10 = some ⟨⟨0, 0⟩, 0, 2⟩ :=
  ⟨.authorReport workerOnly 8 report ⟨worker, rfl, rfl, rfl⟩ activeIssue rfl rfl rfl rfl rfl, rfl,
    .recordReport authored 8 0 2 report activeIssue rfl rfl rfl rfl rfl ⟨rfl, rfl, rfl, rfl, Or.inl rfl⟩,
    rfl, rfl⟩

private def parentWait : WaitDeclaration := ⟨22, 1, ⟨0, 0⟩, 2, 9⟩
private def requestedWait : World := { workerOnly with agents := {
  waitRequests := put workerOnly.agents.waitRequests 0 (some parentWait) } }
private def waiting : World := { requestedWait with daemon := { requestedWait.daemon with
  acceptedWaits := put requestedWait.daemon.acceptedWaits 0 (some parentWait)
  clocks := put requestedWait.daemon.clocks 1 (some 3) } }

theorem acceptingWaitDoesNotReleaseIssueSlot :
    Move workerOnly .agent (.waitDeclared 0) requestedWait ∧
    requestedWait.daemon.clocks 1 = none ∧
    Move requestedWait .daemon (.waitAccepted 0) waiting ∧
    waiting.daemon.clocks 1 = some 3 ∧ waiting.daemon.slots = [0] :=
  ⟨.declareWait workerOnly parentWait ⟨worker, rfl, rfl, rfl⟩, rfl,
    .acceptWait requestedWait parentWait activeIssue 3 rfl rfl rfl (by decide : none ≠ some parentWait), rfl, rfl⟩

end Engine.V6
