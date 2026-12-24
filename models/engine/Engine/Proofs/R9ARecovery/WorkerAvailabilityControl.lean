import Engine.Proofs.R9A.AlternatingRecovery

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private theorem runnableInAlternatingTail (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState)
    (b : Boundary) (k : Nat) :
    LaunchRunnable (R9A.workerAlternatingTail merge sender) b k (.worker ⟨0, 0⟩ 4) := by
  let s := (R9A.workerAlternatingTail merge sender).state k
  let key : EscalationKey := ⟨0, 0⟩
  let row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
  let grant : Admission.Reservation := ⟨3, key, ⟨1, 0⟩, .needsGrant⟩
  obtain ⟨fleetEq, rows, phase, epoch, _, _⟩ := (R9A.workerAlternatingFacts merge sender).1 k
  have worldEq : NativeDrain.world s.fleet = NativeDrain.world (R12a.workerTapeState merge 13).fleet := by
    have projected := congrArg (fun (f : Fleet.State) => f.engine.world) fleetEq
    exact projected
  have authority : RuleRunner.currentWorkerAuthorization s.native.drain s.fleet key 4 := by
    unfold RuleRunner.currentWorkerAuthorization
    rw [worldEq, rows]
    exact R12a.workerTapeNativeAuthorization merge
  have found : (world s).dispatch.issues 0 = some row := by
    change (NativeDrain.world s.fleet).dispatch.issues 0 = some row
    rw [worldEq]
    rfl
  have admitted : (fleet s).hasAdmittedSlot key := by
    change (fleet s).hasAdmittedSlot key
    rw [fleetEq]
    exact ⟨grant, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩
  have noAttempt : (world s).daemon.attempts 4 = none := by
    change (NativeDrain.world s.fleet).daemon.attempts 4 = none
    rw [worldEq]
    rfl
  have opens : (fleet s).startsOpen := by rw [fleetEq]; exact ⟨1, rfl⟩
  exact ⟨⟨⟨row, found, rfl, Or.inl rfl⟩, admitted, noAttempt,
    ⟨row, found, rfl, rfl, phase, epoch⟩, authority⟩, opens⟩

/-- A committed, otherwise runnable worker stays owed throughout the legal
alternation. Envoy reconnect and drain boot never overlap at a sample. -/
theorem throughWorkerAlternationNoJointAvailability (merge : OpaqueMerge.State) (input : InputTrace) :
    let r := R9A.workerJoinedAlternation merge
    ¬ JointLaunchAvailability r (project r input) (.worker ⟨0, 0⟩ 4) := by
  let tape := R9A.workerAlternatingPrefix merge
  let tail := R9A.workerAlternatingTail merge (tape.sender 21)
  let r := R9A.workerJoinedAlternation merge
  have same (k : Nat) : r.state (21+k) = tail.state k :=
    tape.joinStateAtTail tail rfl rfl rfl k
  change ¬ JointLaunchAvailability r (project r input) (.worker ⟨0, 0⟩ 4)
  intro available
  have enabled (k : Nat) (_ : 21 ≤ k) : ∃ m ≥ k, LaunchRunnable r (project r input) m (.worker ⟨0, 0⟩ 4) := by
    refine ⟨21+k, by omega, ?_⟩
    have onTail := runnableInAlternatingTail merge (tape.sender 21) (project r input) k
    change WorkerOwed (r.state (21+k)) ⟨0, 0⟩ 4 ∧ (fleet (r.state (21+k))).startsOpen
    rw [same]
    exact onTail
  obtain ⟨m, later, _, online, up⟩ := available 21 enabled 21 (Nat.le_refl _)
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  rw [same] at online up
  exact ((R9A.workerAlternatingFacts merge (tape.sender 21)).1 k).2.2.2.2.1 ⟨online, up⟩

#print axioms throughWorkerAlternationNoJointAvailability

end Engine.V7.Contracts.Proofs.R9ARecovery
