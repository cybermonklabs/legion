import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

private theorem finiteEventually {α : Type} {ready : Nat → α → Prop} (addresses : List α)
    (n : Nat) (each : ∀ a ∈ addresses, ∃ k ≥ n, ∀ m ≥ k, ready m a) :
    ∃ k ≥ n, ∀ m ≥ k, ∀ a ∈ addresses, ready m a := by
  induction addresses with
  | nil => exact ⟨n, Nat.le_refl _, fun _ _ _ absent => by cases absent⟩
  | cons head tail ih =>
    obtain ⟨first, lower, headReady⟩ := each head (List.mem_cons_self ..)
    obtain ⟨rest, _, tailReady⟩ := ih (fun a inTail => each a (List.mem_cons_of_mem _ inTail))
    refine ⟨max first rest, Nat.le_trans lower (Nat.le_max_left ..), ?_⟩
    intro m after a member
    rcases List.mem_cons.mp member with rfl | inTail
    · exact headReady _ (Nat.le_trans (Nat.le_max_left ..) after)
    · exact tailReady _ (Nat.le_trans (Nat.le_max_right ..) after) _ inTail

/-- Once the finite old addresses each have a lasting disposition or an
exact eligible handover, their conjunction becomes true at a real later
sample. No common scheduler instant for all disposition handlers is assumed. -/
theorem finiteOrdinaryDrainCoverage (r : Runner Original) (issue proposed n : Nat)
    (addresses : List NativeDrain.Addr)
    (enumerated : ∀ m ≥ n, ∀ addr effect,
      ((r.state m).native.drain.rows issue).effects addr = some effect → addr ∈ addresses)
    (grants : ∀ m ≥ n, ∀ id, NativeDrain.HeldPendingGrant (timed (r.state m)) issue id →
      (r.state m).native.drain.canHandoverGrant (timed (r.state m)) issue proposed id)
    (disposed : ∀ addr ∈ addresses, ∃ k ≥ n, ∀ m ≥ k,
      let d := (r.state m).native.drain
      let f := timed (r.state m)
      (∃ outcome, (d.rows issue).dispositions addr = some outcome) ∨
        ∃ id, addr = d.oldGrantAddr f issue id ∧ d.canHandoverGrant f issue proposed id) :
    ∃ k ≥ n, ∀ m ≥ k,
      let d := (r.state m).native.drain
      let f := timed (r.state m)
      (∀ id, NativeDrain.HeldPendingGrant f issue id → d.canHandoverGrant f issue proposed id) ∧
      ∀ addr effect, (d.rows issue).effects addr = some effect →
        (∃ outcome, (d.rows issue).dispositions addr = some outcome) ∨
          ∃ id, addr = d.oldGrantAddr f issue id ∧ d.canHandoverGrant f issue proposed id := by
  obtain ⟨k, lower, allCovered⟩ := finiteEventually addresses n disposed
  refine ⟨k, lower, fun m later => ⟨grants m (Nat.le_trans lower later), ?_⟩⟩
  intro addr effect saved
  exact allCovered m later addr (enumerated m (Nat.le_trans lower later) addr effect saved)


/-- Compare-and-set also waits for each worker reservation captured without
an authorized runtime ticket at the fence. This joins the two eventual
windows rather than treating the ordinary effect table as the whole guard. -/
theorem finiteNativeDrainCoverage (r : Runner Original) (issue proposed n : Nat)
    (addresses : List NativeDrain.Addr)
    (enumerated : ∀ m ≥ n, ∀ addr effect,
      ((r.state m).native.drain.rows issue).effects addr = some effect → addr ∈ addresses)
    (grants : ∀ m ≥ n, ∀ id, NativeDrain.HeldPendingGrant (timed (r.state m)) issue id →
      (r.state m).native.drain.canHandoverGrant (timed (r.state m)) issue proposed id)
    (disposed : ∀ addr ∈ addresses, ∃ k ≥ n, ∀ m ≥ k,
      let d := (r.state m).native.drain
      let f := timed (r.state m)
      (∃ outcome, (d.rows issue).dispositions addr = some outcome) ∨
        ∃ id, addr = d.oldGrantAddr f issue id ∧ d.canHandoverGrant f issue proposed id)
    (workers : ∃ k ≥ n, ∀ m ≥ k, (r.state m).native.drain.workerCovered (timed (r.state m)) issue) :
    ∃ k ≥ n, ∀ m ≥ k, (r.state m).native.drain.coveredAtSwitch (timed (r.state m)) issue proposed := by
  obtain ⟨k, later, ordinary⟩ := finiteOrdinaryDrainCoverage r issue proposed n addresses enumerated grants disposed
  obtain ⟨w, _, worker⟩ := workers
  refine ⟨max k w, Nat.le_trans later (Nat.le_max_left ..), fun m after => ?_⟩
  obtain ⟨granted, addressed⟩ := ordinary m (Nat.le_trans (Nat.le_max_left ..) after)
  exact ⟨granted, addressed, worker m (Nat.le_trans (Nat.le_max_right ..) after)⟩

#print axioms finiteOrdinaryDrainCoverage
#print axioms finiteNativeDrainCoverage

end Engine.V7.Contracts.Proofs.R9
