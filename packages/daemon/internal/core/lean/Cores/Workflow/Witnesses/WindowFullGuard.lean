import Cores.Workflow.Step

namespace Workflow.Witnesses.WindowFullGuard

open Workflow

/-- A stale done attester blocks the current merge gate, even if its join is not ready yet. -/
theorem stale_done_blocks_gate (s : State) (t : Task)
    (hd : t.state = TaskDone) (hi : implements t = false) (hs : ownEvidenceStale s t = true) :
    gateInputBlocked s t = true := by
  simp [gateInputBlocked, hd, hi, hs]

/-- No call to the production rejoin changes a state while any task verifies. -/
theorem verifying_blocks_rejoin (st : Stepping) (i : Nat)
    (h : st.s.tasks.any (fun t => t.state == TaskVerifying) = true) :
    rejoinAttester st i = st := by
  simp [rejoinAttester, h]

/-- A task waiting on an attestation does not meet the join-answer write's wait guard. -/
theorem attestation_wait_is_not_join (t : Task) (h : t.wait = WaitAttestation) :
    t.wait ≠ WaitJoin := by
  rw [h]
  decide


/-- A blocked rejoin cannot create the wait required by a subsequent join-answer write. -/
theorem blocked_rejoin_cannot_answer (st : Stepping) (i : Nat)
    (hv : st.s.tasks.any (fun t => t.state == TaskVerifying) = true)
    (hw : (st.s.tasks.getD i default).wait = WaitAttestation) :
    ((rejoinAttester st i).s.tasks.getD i default).wait ≠ WaitJoin := by
  rw [verifying_blocks_rejoin st i hv]
  exact attestation_wait_is_not_join _ hw
end Workflow.Witnesses.WindowFullGuard
