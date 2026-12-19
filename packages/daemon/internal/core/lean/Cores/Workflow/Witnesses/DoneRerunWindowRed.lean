import Cores.Workflow.Witnesses.DoneRerunWindow

namespace Workflow.Witnesses.DoneRerunWindowRed

open Workflow Workflow.Witnesses.DoneRerunWindow

/-- The merge must remain at its gate while the stale done tester has not rerun. -/
theorem window_gate_holds :
    (firstPass.s.tasks.getD 4 default).«at» = 1 ∧
      (firstPass.s.tasks.getD 4 default).wait = WaitAttestation := by
  decide +kernel

end Workflow.Witnesses.DoneRerunWindowRed
