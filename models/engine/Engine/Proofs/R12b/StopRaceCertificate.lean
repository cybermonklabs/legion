import Engine.Proofs.R12b.AdmissionCertificate
import Engine.Proofs.R12b.StopRacePrefix

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts
open RuleRunner.StopRaceControl (rules reservation)

private theorem onlyStopRaceFault : SingleFault (rules true) := by
  unfold SingleFault
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inl ⟨by decide, ?_⟩
  intro q other
  simp [rules] at other
  exact other

theorem certifiedStopRace : r12_16_stopRace (rules true) := by
  obtain ⟨good, bad, gBoot, bBoot, gFit, bFit, selected, script, causal, states, labels, gFair, bFair,
    gTrigger, bTrigger, gReply, bReply, refutes⟩ := StopRace.stopRaceMatchedRuns
  refine ⟨onlyStopRaceFault, certifiedAdmission, good, bad, StopRace.input, StopRace.input, 6, reservation,
    gBoot, bBoot, gFit, bFit, selected, script, causal, states, labels, gFair, bFair, gTrigger, bTrigger,
    ⟨gReply.1, .staleRevisionOrStatus, gReply.2⟩, ⟨bReply.1, ⟨1, 4⟩, bReply.2⟩,
    certifiedAdmission good _ gBoot gFit gFair, fun ok => refutes ok.2.1⟩

#print axioms certifiedStopRace

end Engine.V7.Proofs.R12b
