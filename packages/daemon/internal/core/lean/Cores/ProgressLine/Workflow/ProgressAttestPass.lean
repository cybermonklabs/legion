import Cores.ProgressLine.Workflow.ProofsSettle
import Cores.ProgressLine.Workflow.ProgressEntryMoves
import Cores.ProgressLine.Workflow.ProgressEntryAttest

namespace ProgressLine
open _root_.Workflow

/-!
# The settle of the attestations keeps the invariant within a fact

`settleAttestations` (`Step.lean`) repeats its pass (`settlePassDone`: the rerun of the done attesters, `rerunDone`,
then `settlePass`) until a pass changes nothing, at most one pass more than the tasks (`settleRounds`). The rerun
rejoins each done attester `rerunsDone` takes (`rejoinAttester`), its own work on main or not (LEGION 2026-12-18
20:55Z: a rejoin keeps the invariant whatever task it takes). `settlePass` runs `finishAttested`, then passes over
the tasks it left: it rejoins an attester (`rejoinAttester`: a stale join, own evidence for an input it reads that is
stale, `ownEvidenceStale`, or, waiting for its attestation, work that does not stand, a rejection, a join no longer
current or stale own evidence), or enters a review again whose approval is not of the pull request's head
(`reenterReview`, R13's stale-pass rerun), or moves on a task that waits for its attestation (`moveOn`), or leaves the
task. Each move is of the task at the pass's index, which a pass finds by its id (`SettleFrame.settled_pass`), and a
task the pass moves on or enters again runs, waits for its attestation and stands at a step, as the pass's guard read
it on the list `finishAttested` left: no earlier move of the pass changed it but to make it done, which a running task
is not made.

`pass_keeps_of` proves this of `settlePass` for any property of a stepping that `finishAttested`, `rejoinAttester` at
an index of the list (each of the pass's rejoins), `reenterReview` of a running task at a review step and `moveOn` of a
running task at a step keep; `rerun_keeps_of` of the rerun (a rejoin past the tasks moves nothing, `rejoin_past`);
`passDone_keeps_of` of the whole pass; `settle_keeps_of` lifts it over the passes (`rounds_keeps_of`: a pass keeps the
ids, so distinct ids stay distinct); `settleAttestations_keeps` instantiates it with the invariant within a fact
(`ProgressEntry.Keeps`).
-/

namespace Workflow.ProgressReport

open Workflow SettleFrame

/-- The guard of a move on, as the pass reads it. -/
theorem move_guard {st w : String} {c ok : Bool}
    (h : ¬ (st != TaskRunning || w != WaitAttestation || c || !ok) = true) :
    st = TaskRunning ∧ w = WaitAttestation ∧ ok = true := by sorry

/-- One pass of the settle (`settlePass`) keeps every property of a stepping that its moves keep. -/
theorem pass_keeps_of (K : Stepping → Prop)
    (hFin : ∀ st, K st → K (finishAttested st))
    (hRej : ∀ st ti, K st → ti < st.s.tasks.length → K (rejoinAttester st ti))
    (hRe : ∀ st ti, K st → ti < st.s.tasks.length → (st.s.tasks.map (·.id)).Nodup →
      (st.s.tasks.getD ti default).state = TaskRunning →
      (st.s.tasks.getD ti default).wait = WaitAttestation →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.phase = Reviewing →
      K (reenterReview st ti))
    (hMove : ∀ st ti c n w, K st → ti < st.s.tasks.length → (st.s.tasks.map (·.id)).Nodup →
      (st.s.tasks.getD ti default).state = TaskRunning →
      (st.s.tasks.getD ti default).wait = WaitAttestation →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      K (moveOn st ti c n w))
    (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (h : K st) : K (settlePass st) := by sorry

/-- One pass of the settle (`settlePass`) keeps every property of a stepping that `finishAttested`, `rejoinAttester`,
`reenterReview` and `moveOn` keep at any index: the grown effects, or a wrapped counter (`ProgressEntry.Bad`). -/
theorem pass_preserves (K : Stepping → Prop) (hFin : ∀ st, K st → K (finishAttested st))
    (hRej : ∀ st ti, K st → K (rejoinAttester st ti)) (hRe : ∀ st ti, K st → K (reenterReview st ti))
    (hMove : ∀ st ti c n w, K st → K (moveOn st ti c n w))
    (st : Stepping) (h : K st) : K (settlePass st) := by sorry

/-- A rejoin at an index past the tasks moves nothing: the default task stands at no attesting step. -/
theorem rejoin_past (st : Stepping) (ti : Nat) (h : st.s.tasks.length ≤ ti) : rejoinAttester st ti = st := by sorry

/-- The rerun of the done attesters keeps every property of a stepping that a rejoin at an index of the list keeps. -/
theorem rerun_keeps_of (K : Stepping → Prop)
    (hRej : ∀ st ti, K st → ti < st.s.tasks.length → K (rejoinAttester st ti)) (st : Stepping) (h : K st) :
    K (rerunDone st) := by sorry

/-- One whole pass of the settle (`settlePassDone`: the rerun, then `settlePass`) keeps every property of a stepping
that its moves keep: the rerun keeps the ids (`RerunDone.rerunDone_ids`). -/
theorem passDone_keeps_of (K : Stepping → Prop)
    (hFin : ∀ st, K st → K (finishAttested st))
    (hRej : ∀ st ti, K st → ti < st.s.tasks.length → K (rejoinAttester st ti))
    (hRe : ∀ st ti, K st → ti < st.s.tasks.length → (st.s.tasks.map (·.id)).Nodup →
      (st.s.tasks.getD ti default).state = TaskRunning →
      (st.s.tasks.getD ti default).wait = WaitAttestation →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.phase = Reviewing →
      K (reenterReview st ti))
    (hMove : ∀ st ti c n w, K st → ti < st.s.tasks.length → (st.s.tasks.map (·.id)).Nodup →
      (st.s.tasks.getD ti default).state = TaskRunning →
      (st.s.tasks.getD ti default).wait = WaitAttestation →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      K (moveOn st ti c n w))
    (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (h : K st) : K (settlePassDone st) := by sorry

/-- One whole pass of the settle (`settlePassDone`) keeps every property of a stepping that `finishAttested`,
`rejoinAttester`, `reenterReview` and `moveOn` keep at any index. -/
theorem passDone_preserves (K : Stepping → Prop) (hFin : ∀ st, K st → K (finishAttested st))
    (hRej : ∀ st ti, K st → K (rejoinAttester st ti)) (hRe : ∀ st ti, K st → K (reenterReview st ti))
    (hMove : ∀ st ti c n w, K st → K (moveOn st ti c n w))
    (st : Stepping) (h : K st) : K (settlePassDone st) := by sorry

/-- The passes of the settle keep every property one whole pass keeps of a stepping whose task ids are distinct: a
pass keeps the ids (`SettleFrame.settled_passDone`). -/
theorem rounds_keeps_of (K : Stepping → Prop)
    (hPass : ∀ st, (st.s.tasks.map (·.id)).Nodup → K st → K (settlePassDone st)) :
    ∀ (fuel : Nat) (st : Stepping), (st.s.tasks.map (·.id)).Nodup → K st → K (settleRounds fuel st)
  := by sorry

/-- **The settle of the attestations keeps every property of a stepping that its moves keep.** -/
theorem settle_keeps_of (K : Stepping → Prop)
    (hFin : ∀ st, K st → K (finishAttested st))
    (hRej : ∀ st ti, K st → ti < st.s.tasks.length → K (rejoinAttester st ti))
    (hRe : ∀ st ti, K st → ti < st.s.tasks.length → (st.s.tasks.map (·.id)).Nodup →
      (st.s.tasks.getD ti default).state = TaskRunning →
      (st.s.tasks.getD ti default).wait = WaitAttestation →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.phase = Reviewing →
      K (reenterReview st ti))
    (hMove : ∀ st ti c n w, K st → ti < st.s.tasks.length → (st.s.tasks.map (·.id)).Nodup →
      (st.s.tasks.getD ti default).state = TaskRunning →
      (st.s.tasks.getD ti default).wait = WaitAttestation →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      K (moveOn st ti c n w))
    (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (h : K st) : K (settleAttestations st) := by sorry

/-- The passes of the settle keep every property one whole pass keeps. -/
theorem rounds_preserves (K : Stepping → Prop) (hPass : ∀ st, K st → K (settlePassDone st)) :
    ∀ (fuel : Nat) (st : Stepping), K st → K (settleRounds fuel st)
  := by sorry

/-- The settle of the attestations keeps every property of a stepping that `finishAttested`, `rejoinAttester`,
`reenterReview` and `moveOn` keep at any index. -/
theorem settle_preserves (K : Stepping → Prop) (hFin : ∀ st, K st → K (finishAttested st))
    (hRej : ∀ st ti, K st → K (rejoinAttester st ti)) (hRe : ∀ st ti, K st → K (reenterReview st ti))
    (hMove : ∀ st ti c n w, K st → K (moveOn st ti c n w))
    (st : Stepping) (h : K st) : K (settleAttestations st) := by sorry

/-- The distinct task ids of a state that keeps the invariant (`Rows.Contract`). -/
theorem invAt_nodup {P : List (String × Int64)} {s : State} (h : Progress.InvAt P s) :
    (s.tasks.map (·.id)).Nodup := by sorry

/-- **The settle of the attestations keeps the invariant within a fact**, from what `finishAttested`,
`rejoinAttester`, `reenterReview` and `moveOn` keep of it and of the effects (`ProgressEntry.Keeps`,
`ProgressEntry.Grows`). -/
theorem settleAttestations_keeps_of {P : List (String × Int64)}
    (hFin : ∀ st, ProgressEntry.Keeps P st → ProgressEntry.Keeps P (finishAttested st))
    (hFinG : ∀ st, ProgressEntry.Grows st (finishAttested st))
    (hRej : ∀ st ti, ProgressEntry.Keeps P st → ti < st.s.tasks.length →
      ProgressEntry.Keeps P (rejoinAttester st ti))
    (hRejG : ∀ st ti, ProgressEntry.Grows st (rejoinAttester st ti))
    (hRe : ∀ st ti, ProgressEntry.Keeps P st → ti < st.s.tasks.length →
      (st.s.tasks.map (·.id)).Nodup → (st.s.tasks.getD ti default).state = TaskRunning →
      (st.s.tasks.getD ti default).wait = WaitAttestation →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.phase = Reviewing →
      ProgressEntry.Keeps P (reenterReview st ti))
    (hReG : ∀ st ti, ProgressEntry.Grows st (reenterReview st ti))
    (hMove : ∀ st ti c n w, ProgressEntry.Keeps P st → ti < st.s.tasks.length →
      (st.s.tasks.map (·.id)).Nodup → (st.s.tasks.getD ti default).state = TaskRunning →
      (st.s.tasks.getD ti default).wait = WaitAttestation →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      ProgressEntry.Keeps P (moveOn st ti c n w))
    (hMoveG : ∀ st ti c n w, ProgressEntry.Grows st (moveOn st ti c n w))
    (st : Stepping) (h : ProgressEntry.Keeps P st) : ProgressEntry.Keeps P (settleAttestations st) := by sorry

/-- The settle of the attestations only adds effects, keeping their ids, from what its moves do. -/
theorem settleAttestations_grows_of (hFinG : ∀ st, ProgressEntry.Grows st (finishAttested st))
    (hRejG : ∀ st ti, ProgressEntry.Grows st (rejoinAttester st ti))
    (hReG : ∀ st ti, ProgressEntry.Grows st (reenterReview st ti))
    (hMoveG : ∀ st ti c n w, ProgressEntry.Grows st (moveOn st ti c n w)) (st : Stepping) :
    ProgressEntry.Grows st (settleAttestations st) := by sorry

/-- **One whole pass of the settle keeps the invariant within a fact.** -/
theorem settlePassDone_keeps {P : List (String × Int64)} (st : Stepping) (h : ProgressEntry.Keeps P st) :
    ProgressEntry.Keeps P (settlePassDone st) := by sorry

/-- One whole pass of the settle only adds effects, keeping their ids. -/
theorem settlePassDone_grows (st : Stepping) : ProgressEntry.Grows st (settlePassDone st) := by sorry

/-- **The settle of the attestations keeps the invariant within a fact.** -/
theorem settleAttestations_keeps {P : List (String × Int64)} (st : Stepping) (h : ProgressEntry.Keeps P st) :
    ProgressEntry.Keeps P (settleAttestations st) := by sorry

/-- The settle of the attestations only adds effects, keeping their ids. -/
theorem settleAttestations_grows (st : Stepping) : ProgressEntry.Grows st (settleAttestations st) := by sorry

end Workflow.ProgressReport

end ProgressLine
