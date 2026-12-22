import Cores.ProgressLine.Workflow.ProgressSelfCoveredStep11
import Cores.ProgressLine.Workflow.ProgressClose

namespace ProgressLine
open _root_.Workflow

/-!
# The inductive form of `SelfCovered`: the close's exclusions it removes (INFRA-6532)

Where `SelfCoveredInd` holds of a state with distinct task ids, no open attesting task that implements holds stale or
failed own evidence at a place its attestation reads: `OwnAttestationStale` and `FailedAtHead` (`ProgressClose.lean`),
whose every case is a task that implements, do not hold (`not_ownAttestationStale`, `not_failedAtHead`). An attesting
task passed, or waits for its attestation at the merge's gate, so every place of its line is behind it or after its
place (`behind_of_attesting`), and the clause gives its own current pass there. So no state a run of facts reaches from
a `SelfFrame` state holds them (`runFacts_excludes`).
-/

namespace Workflow

namespace SelfCovStep

open Progress DoneOnly Progress.Close

/-- Every place is behind an attesting task: it passed, or it waits for its attestation and the place is before its
place or not. -/
theorem behind_of_attesting {t : Task} {p : Int64} (h : Attesting t) : Behind t p := by sorry

theorem taskOf_mem {l : List Task} (hN : (l.map (·.id)).Nodup) {t : Task} (ht : t ∈ l) : (taskOf l t.id).1 = t := by sorry

/-- The input an attesting task that implements reads at a place of its line is its own id, and its own evidence there
is a current pass. -/
theorem own_of_ind {s : State} (hI : SelfCoveredInd s) {t : Task} (ht : t ∈ s.tasks) (himp : implements t = true)
    (hatt : Attesting t) {k : Nat} (hk : k < t.line.length) {id : String}
    (hid : id ∈ attestedInputs s t (Int64.ofNat (k + 1))) : id = t.id ∧ OwnAt s.evidence t (Int64.ofNat (k + 1)) := by sorry

/-- **`OwnAttestationStale` does not hold where `SelfCoveredInd` does** (with distinct task ids). -/
theorem not_ownAttestationStale {s : State} (hN : (s.tasks.map (·.id)).Nodup) (hI : SelfCoveredInd s) :
    ¬ OwnAttestationStale s := by sorry

/-- **`FailedAtHead` does not hold where `SelfCoveredInd` does** (with distinct task ids). -/
theorem not_failedAtHead {s : State} (hI : SelfCoveredInd s) : ¬ FailedAtHead s := by sorry

/-- Where `SelfFrame` holds, neither exclusion does. -/
theorem excludes_of_frame {s : State} (hF : SelfFrame s) : ¬ OwnAttestationStale s ∧ ¬ FailedAtHead s := by sorry

/-- **No state a fact leaves from a `SelfFrame` state holds `OwnAttestationStale` or `FailedAtHead`.** -/
theorem factOf_excludes {s : State} {acts : List Act} {«at» : Core.Time} {mid post : List Act} (h : SelfFrame s)
    (hF : FactActsN step «at» mid post s [] acts) :
    ¬ OwnAttestationStale (factOf step s acts «at» mid post) ∧ ¬ FailedAtHead (factOf step s acts «at» mid post) := by sorry

/-- **No state a run of facts reaches from a `SelfFrame` state holds `OwnAttestationStale` or `FailedAtHead`.** -/
theorem runFacts_excludes (facts : List (List Act × Core.Time × List Act × List Act)) (s : State) (h : SelfFrame s)
    (hok : FactsOKN step s facts) :
    ¬ OwnAttestationStale (runFacts step s facts) ∧ ¬ FailedAtHead (runFacts step s facts) := by sorry

end SelfCovStep

end Workflow


end ProgressLine
