import Cores.Workflow.RejoinVerifyingFrame

namespace Workflow.Witnesses.WindowFullGuard

open Workflow

/-- A stale done attester blocks the current merge gate, even if its join is not ready yet. -/
theorem stale_done_blocks_gate (s : State) (t : Task)
    (hd : t.state = TaskDone) (hi : implements t = false) (hs : ownEvidenceStale s t = true) :
    gateInputBlocked s t = true := by
  simp [gateInputBlocked, hd, hi, hs]

/-- No call to the production rejoin rejoins a task while any task verifies: it is `waitVerifying`, which writes at
most the wait of a passed task (LEGION's (B'), 2026-12-20 00:57:40Z). -/
theorem verifying_blocks_rejoin (st : Stepping) (i : Nat)
    (h : st.s.tasks.any (fun t => t.state == TaskVerifying) = true) :
    rejoinAttester st i = waitVerifying st i :=
  RejoinVerifyingFrame.rejoin_verifying_eq st i h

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
  by_cases hW : RejoinVerifyingFrame.Writes st i
  · rw [RejoinVerifyingFrame.waitVerifying_getD_self st i hW]
    show WaitVerifying ≠ WaitJoin
    decide
  · rw [RejoinVerifyingFrame.waitVerifying_noop st i hW]
    exact attestation_wait_is_not_join _ hw
end Workflow.Witnesses.WindowFullGuard
