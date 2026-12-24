import Engine.Proofs.R9.R9B
import Engine.Proofs.R12a2.DirectWorking
import Engine.Proofs.R12a2.Originals
import Engine.Proofs.R12b.AdmissionFirstTurn

namespace Engine.V7.Contracts.Proofs.R12a2

theorem certifiedDirectWorking : CertifiedOriginal Temporal DirectWorking :=
  originalDirectWorkingOfR9 R9.certifiedR9B (fun r input boot causal _ =>
    Engine.V7.Proofs.R12b.originalFirstTurnSafe r boot input causal.1)

theorem certifiedDirectWorkingControl : r12_10_directWorking :=
  directWorkingOfOriginal certifiedDirectWorking

#print axioms certifiedDirectWorking
#print axioms certifiedDirectWorkingControl

end Engine.V7.Contracts.Proofs.R12a2
