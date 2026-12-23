import Engine.Proofs.R12a2.SettledTail

namespace Engine.V7.Contracts.Proofs.R12a2.QuietTail

open Engine.V6 TimedFleet
open Engine.V7.Proofs.R12b (atClock QuietAt temporalFromQuietTail)

/-- Records that may remain on the suffix of a trace with no executable
work. Ranking observations and old release receipts do not themselves owe work. -/
structure Frame where
  merge : OpaqueMerge.State
  limits : Limits
  now : Nat
  release : Nat
  releaseEnds : Table Nat Unit := fun _ => none
  issues : Table IssueId Issue := fun _ => none
  unmanaged : ∀ i x, issues i = some x → x.row.managed = false := by
    intro _ _ missing
    cases missing
  parents : Table IssueId IssueId := fun _ => none
  noParent : ∀ i, parents i = none
  rank : Table IssueId Nat := fun _ => none
  proposedRank : Table IssueId Nat := fun _ => none
  creationOrdinals : Table IssueId Nat := fun _ => none
  nextCreationOrdinal : Nat := 0
  releaseDebt : RuleRunner.ReleaseDebt := {}

def Frame.state (f : Frame) : RuleRunner.State :=
  { fleet := {
      fleet := { engine := { world := {
        dispatch := { issues := f.issues, parents := f.parents, rank := f.rank
                      creationOrdinals := f.creationOrdinals, nextCreationOrdinal := f.nextCreationOrdinal }
        controller := { proposedRank := f.proposedRank } } }, release := .ready f.release }
      now := f.now }
    merge := f.merge
    mode := OpaqueModeDrain.initial .a2
    native := { limits := some f.limits, releaseEnds := f.releaseEnds, releaseDebt := f.releaseDebt } }

inductive Variant where
  | original | staleRelease

def Variant.fleet : Variant → Audit.Variant
  | .original => .original
  | .staleRelease => .staleReleaseCompletion

def Variant.rules (variant : Variant) : Rules := { fleet := variant.fleet }

private theorem Frame.settled (f : Frame) : SettledTail.Settled f.state {} where
  unattached := rfl
  ungapped := rfl
  untracked := rfl
  unbuffered := rfl
  unqueued := rfl
  noReleaseActor := rfl
  noSavedReady _ := rfl
  ready := ⟨f.release, rfl⟩
  attemptsEnded _ _ found := by cases found
  noCandidates i row _ := by
    rintro ⟨⟨found, managed, _⟩, _⟩
    have forbidden := f.unmanaged i row found
    rw [forbidden] at managed
    cases managed
  noSlots := rfl
  noEligibleAge _ := rfl
  noRetry _ := .inl rfl
  noPersonWait _ := rfl
  noAskIntent _ := rfl
  noReport _ := rfl
  noWorkChoice _ := rfl
  noWorkRequests _ := rfl
  noParentPending _ := rfl
  noParentOwed _ := rfl
  noParentChoice _ := rfl
  noParentDecision _ := rfl
  noWorkerFailure _ := rfl
  noWorkerDue _ _ := rfl
  finalizationRecorded _ _ found := by cases found
  finalizationPublished _ _ found := by cases found
  drainControlEmpty _ := rfl
  grantAnswered _ _ found := by cases found
  terminalAnswered _ _ found := by cases found
  mailReceived req live := by cases req <;> exact (live rfl).elim
  mailNotOffered _ := rfl
  mailNotExpired _ := rfl

private theorem Frame.quiet (f : Frame) (variant : Variant) : QuietAt variant.rules f.state {} := by
  cases variant
  · exact SettledTail.quietAt f.settled .original f.now
  · exact SettledTail.quietAt f.settled .staleRelease f.now

/-- No selector is ignored on the suffix: a run is fair because none of them
is executable there. Clock progress and release-operator inputs are separate. -/
theorem temporal {variant : Variant} {r : Runner variant.rules} {cut : Nat}
    (frames : ∀ n ≥ cut, ∃ f : Frame, r.state n = f.state ∧ r.sender n = {})
    (clock : ClockRuns r) (operator : ReleaseOperatorService r) : Temporal r := by
  have attachment (n : Nat) : (r.state n).modeIssue = (r.state 0).modeIssue := by
    induction n with
    | zero => rfl
    | succ n prior =>
      have moved := r.valid n
      have exactFrame : (r.state (n + 1)).modeIssue = (r.state n).modeIssue := by
        cases wire : r.senderEvent n with
        | none => rw [wire] at moved; exact moved.1.preservesModeAttachment.1
        | some action =>
          rw [wire] at moved
          exact congrArg RuleRunner.State.modeIssue moved.2.1.1
      exact exactFrame.trans prior
  have untouched : (r.state 0).modeIssue = none := by
    obtain ⟨f, state, _⟩ := frames cut (Nat.le_refl _)
    rw [← attachment cut, state]
    rfl
  refine temporalFromQuietTail (finish := cut) ?_ clock operator untouched
  intro n late
  obtain ⟨f, state, sender⟩ := frames n late
  rw [state, sender]
  unfold Runner.policy
  split
  · exact f.quiet .original
  · exact f.quiet variant

#print axioms temporal

end Engine.V7.Contracts.Proofs.R12a2.QuietTail
