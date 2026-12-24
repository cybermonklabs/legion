import Engine.Proofs.Ownership.Mode

namespace Engine.V7.Contracts.Ownership

open Engine.V6 TimedFleet

private theorem captureQueueWritten (r : Runner Original) (n issue : Nat) (addr : NativeDrain.Addr)
    (event : TimedFleet.Event) (effect : OpaqueModeDrain.Effect)
    (configured : (r.state n).native.limits.isSome = true)
    (label : (r.event n).capturedFleet = some event)
    (authored : NativeDrain.captureQueue (r.state n).native.drain (timed (r.state n)) (timed (r.state (n+1)))
      event issue addr = some effect) :
    ((r.state (n+1)).native.drain.rows issue).effects addr = some effect := by
  have edge := r.nativeStepAt n _ rfl (by intro a sender; rw [sender] at label; cases label)
  rw [(edge.captureEdge configured label).2.1]
  simp [NativeDrain.State.afterFleet, authored]

theorem reportAuthorQueues (r : Runner Original) (n issue id : Nat) (row : Issue) (report : AuthoredReport)
    (configured : (r.state n).native.limits.isSome = true)
    (label : (r.event n).capturedFleet = some (.base (.engine (.engine (.reportAuthored id)))))
    (issueAt : (world (r.state n)).dispatch.issues issue = some row)
    (fresh : (world (r.state n)).agents.reports id = none)
    (recorded : (world (r.state (n+1))).agents.reports id = some report) (scope : report.key.issue = issue) :
    ((r.state (n+1)).native.drain.rows issue).effects (.reportAcceptance, id) =
      some ⟨id, .reportAcceptance, NativeDrain.issueMode row, report.modeEpoch⟩ := by
  apply captureQueueWritten r n issue _ _ _ configured label
  change (if decide (id = id ∧ (world (r.state n)).agents.reports id = none) &&
    ((world (r.state (n+1))).agents.reports id).any (fun a => decide (a.key.issue = issue)) then
      ((world (r.state n)).dispatch.issues issue).map (fun x =>
        (⟨id, .reportAcceptance, NativeDrain.issueMode x,
          ((world (r.state (n+1))).agents.reports id |>.map AuthoredReport.modeEpoch).getD x.modeEpoch⟩ : OpaqueModeDrain.Effect))
    else none) = _
  simp [issueAt, fresh, recorded, scope]

theorem workAuthorQueues (r : Runner Original) (n issue id : Nat) (row : Issue) (decision : AuthoredDecision)
    (configured : (r.state n).native.limits.isSome = true)
    (label : (r.event n).capturedFleet = some (.base (.engine (.engine (.workDecided id)))))
    (issueAt : (world (r.state n)).dispatch.issues issue = some row)
    (fresh : (world (r.state n)).agents.decisions id = none)
    (recorded : (world (r.state (n+1))).agents.decisions id = some decision) (scope : decision.key.issue = issue) :
    ((r.state (n+1)).native.drain.rows issue).effects (.workDecision, id) =
      some ⟨id, .workDecision, NativeDrain.issueMode row, decision.modeEpoch⟩ := by
  apply captureQueueWritten r n issue _ _ _ configured label
  change (if decide (id = id ∧ (world (r.state n)).agents.decisions id = none) &&
    ((world (r.state (n+1))).agents.decisions id).any (fun a => decide (a.key.issue = issue)) then
      ((world (r.state n)).dispatch.issues issue).map (fun x =>
        (⟨id, .workDecision, NativeDrain.issueMode x,
          ((world (r.state (n+1))).agents.decisions id |>.map AuthoredDecision.modeEpoch).getD x.modeEpoch⟩ : OpaqueModeDrain.Effect))
    else none) = _
  simp [issueAt, fresh, recorded, scope]

theorem askAuthorQueues (r : Runner Original) (n issue id actor : Nat) (row : Issue) (ask : PersonAsk)
    (configured : (r.state n).native.limits.isSome = true)
    (label : (r.event n).capturedFleet = some (.base (.engine (.engine (.authorAsk id actor)))))
    (issueAt : (world (r.state n)).dispatch.issues issue = some row)
    (fresh : (world (r.state n)).agents.personAskIntents id = none)
    (recorded : (world (r.state (n+1))).agents.personAskIntents id = some ask) (scope : ask.key.issue = issue) :
    ((r.state (n+1)).native.drain.rows issue).effects (.personAsk, id) =
      some ⟨id, .personAsk, NativeDrain.issueMode row, row.modeEpoch⟩ := by
  apply captureQueueWritten r n issue _ _ _ configured label
  change (if decide (id = id ∧ (world (r.state n)).agents.personAskIntents id = none) &&
    ((world (r.state (n+1))).agents.personAskIntents id).any (fun a => decide (a.key.issue = issue)) then
    ((world (r.state n)).dispatch.issues issue).map (fun x =>
      (⟨id, .personAsk, NativeDrain.issueMode x, x.modeEpoch⟩ : OpaqueModeDrain.Effect)) else none) = _
  simp [issueAt, fresh, recorded, scope]

theorem waitAuthorQueues (r : Runner Original) (n issue : Nat) (row : Issue) (wait : WaitDeclaration)
    (configured : (r.state n).native.limits.isSome = true)
    (label : (r.event n).capturedFleet = some (.base (.engine (.engine (.waitDeclared issue)))))
    (issueAt : (world (r.state n)).dispatch.issues issue = some row)
    (fresh : (world (r.state n)).agents.waitRequests issue ≠ (world (r.state (n+1))).agents.waitRequests issue)
    (recorded : (world (r.state (n+1))).agents.waitRequests issue = some wait) (scope : wait.key.issue = issue) :
    ((r.state (n+1)).native.drain.rows issue).effects (.wait wait.deadline, wait.id) =
      some ⟨wait.id, .wait wait.deadline, NativeDrain.issueMode row, row.modeEpoch⟩ := by
  apply captureQueueWritten r n issue _ _ _ configured label
  change (if decide (issue = issue ∧ ((world (r.state n)).agents.waitRequests issue ≠
    (world (r.state (n+1))).agents.waitRequests issue)) &&
    ((world (r.state (n+1))).agents.waitRequests issue).any
      (fun w => decide (w.id = wait.id ∧ w.key.issue = issue ∧ w.deadline = wait.deadline)) then
    ((world (r.state n)).dispatch.issues issue).map (fun x =>
      (⟨wait.id, .wait wait.deadline, NativeDrain.issueMode x, x.modeEpoch⟩ : OpaqueModeDrain.Effect)) else none) = _
  have distinct : (world (r.state n)).agents.waitRequests issue ≠ some wait := by rwa [← recorded]
  simp [issueAt, distinct, recorded, scope]

theorem reserveAuthorQueues (r : Runner Original) (n issue id : Nat) (row : Issue) (res : Admission.Reservation)
    (configured : (r.state n).native.limits.isSome = true)
    (label : (r.event n).capturedFleet = some (.base (.admission (.reserve id))))
    (issueAt : (world (r.state n)).dispatch.issues issue = some row)
    (fresh : (fleet (r.state n)).grants id = none)
    (allocated : (fleet (r.state (n+1))).grants id = some res) (scope : res.key.issue = issue) :
    ((r.state (n+1)).native.drain.rows issue).effects (.admissionGrant row.modeEpoch, id) =
      some ⟨id, .admissionGrant row.modeEpoch, NativeDrain.issueMode row, row.modeEpoch⟩ := by
  apply captureQueueWritten r n issue _ _ _ configured label
  change (if decide (id = id ∧ (fleet (r.state n)).grants id = none) &&
    ((fleet (r.state (n+1))).grants id).any (fun a => decide (a.key.issue = issue)) &&
    ((world (r.state n)).dispatch.issues issue).any (fun x => decide (x.modeEpoch = row.modeEpoch)) then
    ((world (r.state n)).dispatch.issues issue).map (fun x =>
      (⟨id, .admissionGrant row.modeEpoch, NativeDrain.issueMode x, x.modeEpoch⟩ : OpaqueModeDrain.Effect)) else none) = _
  simp [issueAt, fresh, allocated, scope]

#print axioms reportAuthorQueues
#print axioms workAuthorQueues
#print axioms askAuthorQueues
#print axioms waitAuthorQueues
#print axioms reserveAuthorQueues

end Engine.V7.Contracts.Ownership
