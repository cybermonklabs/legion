import Engine.Proofs.R9.TerminalLifetime

namespace Engine.V7.Contracts.Proofs.R9

/-- Dispatch answers each exact submitted terminal request. If it is ready
when handled, its authorized close or stop takes effect; otherwise Dispatch
records the same-ID refusal and the next architect duty. -/
theorem certifiedR9C : R9C := by
  intro r input boot causal service
  have configured : (r.state 0).native.limits = some input.limits := by
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, initial⟩ := causal.1
    exact initial
  have immutable (n : Nat) : (r.state n).native.limits = some input.limits :=
    (r.configurationIsImmutable n).trans configured
  refine ⟨terminalSafety r, ?_⟩
  intro n id req sent pending
  obtain ⟨author, earlier, submitted, _⟩ := terminalRequestHasActualOrigin r boot n id req sent
  have originMode := terminalEdgeKeepsMode r author (.submit id) submitted
  have modeFrame := modeFramePersists r (author + 1) originMode
  apply fairSameTerminalRequest r service.1 n id req sent pending
  intro k after known
  exact terminalRecursFromDurableStamp r boot service.1 input.limits immutable k id req
    (fun m later => modeFrame m (Nat.le_trans (Nat.succ_le_of_lt earlier) (Nat.le_trans after later)))
    known (fun m later ready =>
      pendingReadyTerminalKeepsStamp r boot input.limits configured m id req
        (known m later).1 (known m later).2 ready)

#print axioms certifiedR9C

end Engine.V7.Contracts.Proofs.R9
