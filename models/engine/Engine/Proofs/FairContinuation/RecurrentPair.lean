import Engine.Proofs.FairContinuation.ModelSchedule

namespace Engine.V7.Contracts.FairContinuation

open Engine.V6 TimedFleet

variable {Node Label : Type}

def Recurs (holds : Nat → Prop) (first : Nat) : Prop :=
  ∀ k ≥ first, ∃ n ≥ k, holds n

abbrev Schedule.TraceLegal (sched : Schedule Node Label) (states : Nat → Node) (actions : Nat → Label) : Prop :=
  ∀ n, sched.legal (states n) (actions n) (states (n + 1))

abbrev Schedule.TraceFair (sched : Schedule Node Label) (states : Nat → Node) (actions : Nat → Label) : Prop :=
  ∀ first id, Recurs (fun n => sched.Enabled (states n) id) first →
    ∃ n ≥ first, sched.serves id (states n) (actions n) (states (n + 1))

/-- A recurrence transfer need not map each offered sample to an enabled
choice at that sample. It must map a recurring exact offer to a recurring
scheduler index, and each service of that index to the exact selected service. -/
def Schedule.CoversRecurrence (sched : Schedule Node Label) (states : Nat → Node) (actions : Nat → Label)
    (offered selected : Nat → Prop) : Prop :=
  ∀ first, Recurs offered first → ∃ id, Recurs (fun n => sched.Enabled (states n) id) first ∧
    ∀ n ≥ first, sched.serves id (states n) (actions n) (states (n + 1)) → selected n

theorem Schedule.CoversRecurrence.service {sched : Schedule Node Label} {states actions offered selected}
    (covers : sched.CoversRecurrence states actions offered selected) (fair : sched.TraceFair states actions) :
    ∀ first, Recurs offered first → ∃ m ≥ first, selected m := by
  intro first recurring
  obtain ⟨id, enabled, selects⟩ := covers first recurring
  obtain ⟨m, after, served⟩ := fair first id enabled
  exact ⟨m, after, selects m after served⟩

/-- A projection certifies the actual composed moves of one arm, leaving
both arms on the common node and action streams. -/
structure Schedule.Projection (sched : Schedule Node Label) (rules : Rules) where
  view : Node → Cut
  choice : Label → Choice
  sound : ∀ s a t, sched.legal s a t →
    ComposedStep rules (view s).state (view s).sender (choice a).owner (choice a).event
      (choice a).senderEvent (view t).state (view t).sender

namespace Schedule.Projection

variable {sched : Schedule Node Label} {rules : Rules}

def runner (projection : sched.Projection rules) {states actions}
    (legal : sched.TraceLegal states actions) : Runner rules where
  state n := (projection.view (states n)).state
  sender n := (projection.view (states n)).sender
  owner n := (projection.choice (actions n)).owner
  event n := (projection.choice (actions n)).event
  senderEvent n := (projection.choice (actions n)).senderEvent
  valid n := by simpa only [Nat.not_lt_zero, ite_false] using projection.sound _ _ _ (legal n)

def Follows (projection : sched.Projection rules) (r : Runner rules)
    (states : Nat → Node) (actions : Nat → Label) : Prop :=
  r.originalUntil = 0 ∧ ∀ n, r.state n = (projection.view (states n)).state ∧
    r.sender n = (projection.view (states n)).sender ∧ r.owner n = (projection.choice (actions n)).owner ∧
    r.event n = (projection.choice (actions n)).event ∧ r.senderEvent n = (projection.choice (actions n)).senderEvent

theorem runnerFollows (projection : sched.Projection rules) {states actions}
    (legal : sched.TraceLegal states actions) : projection.Follows (projection.runner legal) states actions :=
  ⟨rfl, fun _ => ⟨rfl, rfl, rfl, rfl, rfl⟩⟩

end Schedule.Projection

/-- Coverage of all the exact service selectors on a particular projected
path. Clock and operator progress refer to that same projection. -/
structure Schedule.RecurrentCoverage (sched : Schedule Node Label) (states : Nat → Node) (actions : Nat → Label)
    {rules : Rules} (r : Runner rules) : Prop where
  native : ∀ {p selects}, NativeNeed p selects → sched.CoversRecurrence states actions
    (fun n => NativeOffer (r.policy n) ⟨r.state n, r.sender n⟩ p selects)
    (fun n => r.owner n = p ∧ selects (r.event n))
  stateService : ∀ {selects}, ScopedNeed selects → sched.CoversRecurrence states actions
    (fun n => NativeOffer (r.policy n) ⟨r.state n, r.sender n⟩ .dispatch (selects (r.state n)))
    (fun n => r.owner n = .dispatch ∧ selects (r.state n) (r.event n))
  sender : ∀ {p action}, SenderNeed p action → sched.CoversRecurrence states actions
    (fun n => SenderOffer (r.policy n) ⟨r.state n, r.sender n⟩ p action)
    (fun n => r.owner n = p ∧ r.senderEvent n = some action)
  duty : ∀ duty attempt, sched.CoversRecurrence states actions
    (fun n => DutyDeliveryEnabled r n duty attempt)
    (fun n => r.owner n = .daemon ∧ r.event n = .dutyInput duty attempt ∧ DutyDeliveryEnabled r n duty attempt)
  clock : ClockRuns r
  operator : ReleaseOperatorService r

private theorem runnerAttachment {rules : Rules} (r : Runner rules) (n : Nat) :
    (r.state n).modeIssue = (r.state 0).modeIssue := by
  induction n with
  | zero => rfl
  | succ n prior =>
    have moved := r.valid n
    have same : (r.state (n + 1)).modeIssue = (r.state n).modeIssue := by
      cases tag : r.senderEvent n with
      | none => rw [tag] at moved; exact moved.1.preservesModeAttachment.1
      | some _ => rw [tag] at moved; exact congrArg RuleRunner.State.modeIssue moved.2.1.1
    exact same.trans prior

theorem Schedule.RecurrentCoverage.temporal {sched : Schedule Node Label} {states actions} {rules : Rules}
    {r : Runner rules} (covers : sched.RecurrentCoverage states actions r) (fair : sched.TraceFair states actions) :
    Temporal r :=
  temporalOfServices (fun h => (covers.native h).service fair) (fun h => (covers.stateService h).service fair)
    (fun h => (covers.sender h).service fair) (fun duty attempt => (covers.duty duty attempt).service fair)
    (runnerAttachment r) covers.clock covers.operator

/-- Select one fair schedule and project it into two legal engine runs. The
coverage proofs use recurrence, not pointwise enablement, on the selected path. -/
theorem Schedule.pairedRecurrentFairRun (sched : Schedule Node Label) {left right : Rules}
    (good : sched.Projection left) (bad : sched.Projection right) (initial : Node)
    (coverGood : ∀ states actions (legal : sched.TraceLegal states actions), states 0 = initial →
      sched.TraceFair states actions → sched.RecurrentCoverage states actions (good.runner legal))
    (coverBad : ∀ states actions (legal : sched.TraceLegal states actions), states 0 = initial →
      sched.TraceFair states actions → sched.RecurrentCoverage states actions (bad.runner legal)) :
    ∃ (a : Runner left) (b : Runner right) (states : Nat → Node) (actions : Nat → Label),
      states 0 = initial ∧ sched.TraceLegal states actions ∧ sched.TraceFair states actions ∧
      good.Follows a states actions ∧ bad.Follows b states actions ∧ Temporal a ∧ Temporal b := by
  obtain ⟨states, actions, first, legal, fair⟩ := sched.recurrentFairRun initial
  exact ⟨good.runner legal, bad.runner legal, states, actions, first, legal, fair,
    good.runnerFollows legal, bad.runnerFollows legal,
    (coverGood states actions legal first fair).temporal fair, (coverBad states actions legal first fair).temporal fair⟩

#print axioms Schedule.CoversRecurrence.service
#print axioms Schedule.Projection.runnerFollows
#print axioms Schedule.RecurrentCoverage.temporal
#print axioms Schedule.pairedRecurrentFairRun

end Engine.V7.Contracts.FairContinuation
