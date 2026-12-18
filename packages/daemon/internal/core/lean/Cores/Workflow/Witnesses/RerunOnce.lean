import Cores.Workflow.StaleEvidenceOnce
import Cores.Workflow.Faults.StaleEvidenceStalls

/-!
# RerunOnce: the bound on ProgressProof's route, and the reads that make it fail

`StaleEvidenceOnce.rerun_once` says that once a rerun's attesting step passes, its own row of each input it reads is a
current pass, and no core event alone makes it stale again. On ProgressProof's route
(`Faults/StaleEvidenceStalls.lean`, open form) the rerun reviewer `c`'s approval writes the pass of `a` at `a1`; the
fact's close and a further close leave the read current (`bound_instance`). The controls show the read can fail for the
reasons the bound names: a new pass of the input, an engine's write between, makes the same row stale
(`bound_control`); and a row of a later attempt, which `putAttestation` keeps, holds against the rerun's write
(`nolater_control`), which is why `NoLaterRow` is a premise.
-/

namespace Workflow.Witnesses.RerunOnce

open Workflow.Faults.StaleEvidenceStalls

/-- `c`, the rerun reviewer, as the route's last state holds it. -/
def c4 : Task := r4.tasks.getD 1 default

/-- **The bound on the route.** After the rerun's approval `c`'s own row of `a` at its review is a current pass, and a
further close (`Settle` and `AgentAvailable`, core events alone) leaves it so. -/
theorem bound_instance :
    ownEvidenceStaleAt r4 c4 1 "a" = false ∧ ownEvidenceStaleAt (closeFact r4 360) c4 1 "a" = false := by
  decide +kernel

/-- `r4` with `a` passed again at `a2`: the engine's write of a new pass. -/
def repassed : State := { r4 with tasks := r4.tasks.set 0 { r4.tasks.getD 0 default with passedHead := "a2" } }

/-- **The read can fail: a new pass of the input.** The same row of `c`'s is stale once `a` passes at a new head. -/
theorem bound_control : ownEvidenceStaleAt repassed c4 1 "a" = true := by
  decide +kernel

/-- A row of `c`'s for `a` at its review of a later join attempt, a fail at `a0`. -/
def laterRow : Attestation := { rerunPass with attempt := 3, sourceHead := "a0", verdict := VerdictFail }

/-- **The read can fail: a later row.** `putAttestation` keeps a row of a later attempt against the rerun's write, so
the read is the later row, stale; `rerun_once` assumes no such row (`NoLaterRow`). -/
theorem nolater_control :
    evidenceOf (putAttestation [laterRow] rerunPass) "a" "c" 1 = (laterRow, true) ∧
      ownEvidenceStaleAt { r4 with evidence := putAttestation [laterRow] rerunPass } c4 1 "a" = true := by
  decide +kernel

end Workflow.Witnesses.RerunOnce

/-- info: 'Workflow.Witnesses.RerunOnce.bound_instance' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Witnesses.RerunOnce.bound_instance
