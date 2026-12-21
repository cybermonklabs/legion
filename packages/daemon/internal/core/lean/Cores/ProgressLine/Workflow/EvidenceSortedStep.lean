import Cores.ProgressLine.Workflow.DoneOnlyStep
import Cores.ProgressLine.Workflow.EvidenceSorted

namespace ProgressLine
open _root_.Workflow

/-!
# Every step keeps the evidence sorted (INFRA-6532, #10082, (ii))

`putAttestation` finds a row's place by a binary search on the order of input, attester and place (`keyCmp`), and
`evidenceOf` reads the first row of a key. Both read the evidence as sorted: on an unsorted list the search can miss
the row of the key, an old row can shadow the new pass, and a rerun's pass need not be the row the rejoin reads.
`EvidenceSorted.putAttestation_sorted` shows one write keeps the order. This module shows every step of the copy does
(`step_sorted`): the copy's three writers of evidence (a report's `keepAttestations`, a round's `approveAttestation` and
`rejectedAttestation`) write through `putAttestation` alone, and every other function keeps the evidence as it was
(`DoneOnly.KeepsDone`, the walk of `DoneOnlyStep.lean`, whose stages this proof follows).
-/

namespace Workflow

set_option linter.unusedSimpArgs false

open DoneOnly EvidenceSorted

namespace EvidenceSortedStep

/-- `x`'s evidence is sorted where the step's input `s`'s is. -/
def EvS (s : State) (x : Stepping) : Prop := Sorted s.evidence → Sorted x.s.evidence

theorem EvS.refl (s : State) (E : List Effect) (t : Core.Time) : EvS s { s, effects := E, «at» := t } := by sorry

theorem EvS.same {s : State} {x y : Stepping} (h : EvS s x) (he : y.s.evidence = x.s.evidence) : EvS s y := by sorry

theorem EvS.keeps {s : State} {x y : Stepping} (h : EvS s x) (hk : KeepsDone x y) : EvS s y := by sorry

/-! ## The three writers -/

theorem keepEvidence_sorted (st : Stepping) (kept : List Attestation) (hs : Sorted st.s.evidence) :
    Sorted (keepEvidence st kept).s.evidence := by sorry

theorem EvS.keepAttestations {s : State} {x : Stepping} {ti : Nat} {r : Report} {kept : List Attestation}
    (h : EvS s x) : EvS s (keepAttestations x ti r kept) := by sorry

theorem approveAttestation_sorted (st : Stepping) (t : Task) (row : Row) (hs : Sorted st.s.evidence) :
    Sorted (approveAttestation st t row).2.s.evidence := by sorry

theorem rejectedAttestation_sorted (st : Stepping) (t : Task) (row : Row) (hs : Sorted st.s.evidence) :
    Sorted (rejectedAttestation st t row).2.s.evidence := by sorry

/-! ## What a step writes before it makes a task done -/

theorem pre_evS {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : C5Reach.Pre s t r st) : EvS s st := by sorry

/-- A reviewer's round: its approval or rejection writes evidence through `putAttestation`, then the move or the
return keeps it from there; a stuck round writes none. -/
theorem settleRound_evS {s : State} {x : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} (h : NoNew s x) (hE : EvS s x) (hti : ti < x.s.tasks.length) :
    EvS s (settleRound x ti row before at' c n w) := by sorry

/-- A taken report's stepping before the settle: what rule 17 writes, then at most one move of its own task. -/
theorem reachAt_evS {s : State} {t : Core.Time} {r : Report} {st : Stepping}
    (hN : (s.tasks.map (·.id)).Nodup) (hti : Case.index s r < s.tasks.length) (h : C5Reach.ReachAt s t r st) :
    EvS s st := by sorry

/-! ## The events -/

/-- What the statement reads of a step's output: a stepping whose state it is, its evidence sorted where the
input's is. -/
def EvOut (s : State) (out : State × List Effect) : Prop := ∃ x : Stepping, out.1 = x.s ∧ EvS s x

theorem evOut_same (s : State) (E : List Effect) : EvOut s (s, E) := by sorry

theorem evOut_of {s : State} {X : Stepping} (h : EvS s X) : EvOut s (X.s, X.effects) := by sorry

theorem evOut_keeps {s : State} {a X : Stepping} (ha : EvS s a) (h : KeepsDone a X) : EvOut s (X.s, X.effects) := by sorry

theorem evOut_refuse {s : State} {a X : Stepping} {status : Int64} {code w : String} (ha : EvS s a)
    (h : KeepsDone a X) : EvOut s (refuse X status code w) := by sorry

theorem evOut_refuseSpent {s : State} {a X : Stepping} {r : Report} {code w : String} (ha : EvS s a)
    (h : KeepsDone a X) : EvOut s (refuseSpent X r code w) := by sorry

theorem evOut_report (s : State) (t : Core.Time) (r : Report) (hN : (s.tasks.map (·.id)).Nodup) :
    EvOut s (report s t r) := by sorry

set_option maxHeartbeats 1000000 in
theorem evOut_pullRequestEvent (s : State) (t : Core.Time) (p : PullRequestEvent)
    (hN : (s.tasks.map (·.id)).Nodup) : EvOut s (pullRequestEvent s t p) := by sorry

theorem evOut_agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint)
    (hN : (s.tasks.map (·.id)).Nodup) : EvOut s (agentAvailable s at_ g point) := by sorry

theorem evOut_awaitAgent (s : State) (t : Core.Time) (start : Owe) (hN : (s.tasks.map (·.id)).Nodup) :
    EvOut s (awaitAgent s t start) := by sorry

theorem step_evOut (s : State) (e : Event) (hN : (s.tasks.map (·.id)).Nodup) : EvOut s (step s e) := by sorry

/-- **The sorted-evidence contract is kept.** Every step of the copy, from a state with distinct task ids and its
evidence sorted by `putAttestation`'s key, leaves the evidence sorted. -/
theorem step_sorted (s : State) (e : Event) (hN : (s.tasks.map (·.id)).Nodup) (hs : Sorted s.evidence) :
    Sorted (step s e).1.evidence := by sorry

/-- An old row of input `b` by `c` at place 1, at `h0`, ahead of a row of input `a`: not sorted. -/
def unsortedEvidence : List Attestation :=
  [{ (default : Attestation) with
     task := "b", attester := "c", position := 1, attempt := 1, sourceHead := "h0", verdict := VerdictFail },
   { (default : Attestation) with
     task := "a", attester := "c", position := 1, attempt := 1, sourceHead := "h1", verdict := VerdictPass }]

/-- `c`'s new pass of `b` at `h1`, of a later attempt. -/
def newPass : Attestation :=
  { (default : Attestation) with
    task := "b", attester := "c", position := 1, attempt := 2, sourceHead := "h1", verdict := VerdictPass }

/-- **The contract matters.** On evidence that is not sorted, the binary search places the new pass after the old row,
and `evidenceOf` reads the old fail: the rerun's pass would not be the row its coverage reads. On sorted evidence it is
(`EvidenceSorted.evidenceOf_putAttestation_self`). -/
theorem unsorted_shadows :
    ¬ Sorted unsortedEvidence ∧ (evidenceOf (putAttestation unsortedEvidence newPass) "b" "c" 1).1.sourceHead = "h0" ∧
      (evidenceOf (putAttestation unsortedEvidence newPass) "b" "c" 1).1.verdict = VerdictFail ∧
      newPass ∈ putAttestation unsortedEvidence newPass := by sorry

end EvidenceSortedStep


end Workflow

end ProgressLine
