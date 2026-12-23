import Engine.Proofs.R9A.ReceiptProgress
import Engine.Proofs.R9A.ReleaseService

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private abbrev enqueue (id : Nat) (duty : DispatchDuty) : TimedFleet.Event := .base (.work (.enqueue id duty))

private def workAddress : Option TimedFleet.Event → Option Nat
  | some (.base (.work (.enqueue id _))) | some (.base (.work (.answer id))) |
    some (.base (.work (.rejectDecision _ id))) => some id
  | _ => none

private structure WorkFrame (s t : Fleet.State) (label : Option TimedFleet.Event) : Prop where
  enqueued : ∀ id duty, label = some (enqueue id duty) → t.workRequests id = some duty
  unaddressed : ∀ id, workAddress label ≠ some id →
    t.workRequests id = s.workRequests id ∧ t.workReplies id = s.workReplies id

private theorem unchanged {s t : Fleet.State} {label}
    (requests : t.workRequests = s.workRequests) (replies : t.workReplies = s.workReplies)
    (notEnqueue : ∀ id duty, label ≠ some (enqueue id duty)) : WorkFrame s t label :=
  ⟨fun id duty actual => (notEnqueue id duty actual).elim,
    fun i _ => ⟨congrFun requests i, congrFun replies i⟩⟩

private theorem noWorkMove {s t : Fleet.State} {p event} (move : Fleet.Step s p event t) :
    WorkFrame s t (some (.base event)) := by
  cases move <;> try exact unchanged rfl rfl (fun _ _ impossible => by cases impossible)
  case work =>
    cases ‹WorkStep _ _ _ _› <;> try exact unchanged rfl rfl (fun _ _ impossible => by cases impossible)
    case enqueue =>
      expose_names
      constructor
      · intro k next written
        cases written
        change put _ _ (some _) _ = _
        simp [put]
      · intro j other
        change some id ≠ some j at other
        have distinct : j ≠ id := fun eq => other (congrArg some eq.symm)
        refine ⟨?_, rfl⟩
        change put _ id (some duty) j = _
        rw [put, ite_eq_right distinct] <;> rfl
    case execute =>
      expose_names
      refine ⟨?_, ?_⟩
      · intro _ _ impossible
        cases impossible
      · intro j other
        change some id ≠ some j at other
        have distinct : j ≠ id := fun eq => other (congrArg some eq.symm)
        refine ⟨rfl, ?_⟩
        change put _ id (some WorkReply.committed) j = _
        rw [put, ite_eq_right distinct] <;> rfl
    case replay =>
      expose_names
      refine ⟨?_, ?_⟩
      · intro _ _ impossible
        cases impossible
      · intro j other
        change some id ≠ some j at other
        have distinct : j ≠ id := fun eq => other (congrArg some eq.symm)
        refine ⟨rfl, ?_⟩
        change put _ id (some WorkReply.committed) j = _
        rw [put, ite_eq_right distinct] <;> rfl
    case refuse =>
      expose_names
      refine ⟨?_, ?_⟩
      · intro _ _ impossible
        cases impossible
      · intro j other
        change some id ≠ some j at other
        have distinct : j ≠ id := fun eq => other (congrArg some eq.symm)
        refine ⟨rfl, ?_⟩
        change put _ id (some WorkReply.preconditionFailed) j = _
        rw [put, ite_eq_right distinct] <;> rfl
    case rejectDecision =>
      expose_names
      refine ⟨?_, ?_⟩
      · intro _ _ impossible
        cases impossible
      · intro j other
        change some transport ≠ some j at other
        have distinct : j ≠ transport := fun eq => other (congrArg some eq.symm)
        refine ⟨rfl, ?_⟩
        change put _ transport (some WorkReply.preconditionFailed) j = _
        rw [put, ite_eq_right distinct] <;> rfl

private theorem timedWorkFrame {s t : TimedFleet.State} {p event} (step : TimedFleet.Step s p event t) :
    WorkFrame s.fleet t.fleet (some event) := by
  cases step <;> try exact unchanged rfl rfl (fun _ _ impossible => by cases impossible)
  case base => rw [afterBaseFleet]; exact noWorkMove (by assumption)
  all_goals cases ‹Fleet.Step _ _ _ _›; exact unchanged rfl rfl (fun _ _ impossible => by cases impossible)

private theorem finalizationWorkFrame {flag s t f next p event label}
    (step : NativeFinalization.StepWith flag s f p event t next)
    (notEnqueue : ∀ id duty, label ≠ some (enqueue id duty)) : WorkFrame f.fleet next.fleet label := by
  cases step <;> try exact unchanged rfl rfl notEnqueue
  · unfold NativeFinalization.observeOpenFleet
    split <;> exact unchanged rfl rfl notEnqueue
  · unfold NativeFinalization.recordFleet
    split <;> exact unchanged rfl rfl notEnqueue

private theorem observedWorkFrame {s t : TimedFleet.State} {e} (step : AdmissionControls.DispatchObservation s e t) :
    WorkFrame s.fleet t.fleet (some e) := by
  cases step <;> exact unchanged rfl rfl (fun _ _ impossible => by cases impossible)

private theorem nativeWorkFrame {s t : RuleRunner.State} {p event} (move : RuleRunner.Step Original s p event t) :
    WorkFrame (fleet s) (fleet t) (timedEvent event) := by
  cases move <;> try exact unchanged rfl rfl (fun _ _ impossible => by cases impossible)
  case fleet => exact timedWorkFrame (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedWorkFrame (by assumption)
    | exact observedWorkFrame (by assumption)
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> try exact unchanged rfl rfl (fun _ _ impossible => by cases impossible)
    case native => exact timedWorkFrame (by assumption)
    case retire =>
      expose_names
      have frame := timedWorkFrame actual
      refine ⟨?_, ?_⟩
      · intro _ _ impossible
        cases impossible
      · exact fun j _ => frame.unaddressed j (by intro no; cases no)
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with m | ⟨_, o⟩
    · exact timedWorkFrame m
    · exact observedWorkFrame o
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> simp only [RuleRunner.Rules.afterWorkerClock] <;>
      exact unchanged rfl rfl (fun _ _ impossible => by cases impossible)
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact unchanged rfl rfl (fun _ _ impossible => by cases impossible)
  case drain => cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first
    | exact unchanged rfl rfl (fun _ _ impossible => by cases impossible)
    | (cases ‹Option Nat› <;> exact unchanged rfl rfl (fun _ _ impossible => by cases impossible))
    | contradiction
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try (cases ‹NativeDuties.Duty› <;> exact unchanged rfl rfl (fun _ _ no => by cases no))
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact unchanged rfl rfl (fun _ _ impossible => by cases impossible)
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with accepted | ⟨_, rfl⟩
    · exact finalizationWorkFrame accepted (fun _ _ impossible => by cases impossible)
    · exact unchanged rfl rfl (fun _ _ impossible => by cases impossible)
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact unchanged rfl rfl (fun _ _ impossible => by cases impossible)
    case delivery => contradiction
    case finalized =>
      expose_names
      have frame := finalizationWorkFrame recorded (label := none) (fun _ _ no => by cases no)
      refine ⟨?_, ?_⟩
      · intro _ _ impossible
        cases impossible
      · exact fun id _ => frame.unaddressed id (by intro no; cases no)
  case finalization => exact finalizationWorkFrame (by assumption) (fun _ _ impossible => by cases impossible)
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedWorkFrame (Audit.originalStep (by assumption))
    · cases ‹RuleRunner.EligibilityVerdict› <;> exact unchanged rfl rfl (fun _ _ impossible => by cases impossible)
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *
  all_goals cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

private theorem workFrameAt (r : Runner Original) (n : Nat) :
    WorkFrame (fleet (r.state n)) (fleet (r.state (n+1))) (timedEvent (r.event n)) := by
  have valid := r.valid n
  cases tag : r.senderEvent n with
  | none =>
    rw [tag] at valid
    exact nativeWorkFrame (by simpa only [Runner.policy, ite_self] using valid.1)
  | some a =>
    obtain ⟨label, same, _⟩ := (r.senderMoveAt n a).mp tag
    rw [same, label]
    exact unchanged rfl rfl (fun _ _ impossible => by cases impossible)

theorem freshWorkId (r : Runner Original) (boot : Boots r) (n : Nat) :
    ∃ id, (fleet (r.state n)).workRequests id = none ∧ (fleet (r.state n)).workReplies id = none := by
  have finite : ∃ cap, ∀ id ≥ cap, (fleet (r.state n)).workRequests id = none ∧ (fleet (r.state n)).workReplies id = none := by
    induction n with
    | zero =>
      obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
      refine ⟨0, fun id _ => ?_⟩
      change (r.state 0).fleet.fleet.workRequests id = none ∧ (r.state 0).fleet.fleet.workReplies id = none
      rw [empty]
      exact ⟨rfl, rfl⟩
    | succ n earlier =>
      obtain ⟨cap, absent⟩ := earlier
      let largest := max cap ((workAddress (timedEvent (r.event n))).getD 0 + 1)
      refine ⟨largest, fun id after => ?_⟩
      have distinct : workAddress (timedEvent (r.event n)) ≠ some id := by
        intro exactId
        have later := Nat.le_trans (Nat.le_max_right _ _) after
        rw [exactId] at later
        simp at later
        omega
      obtain ⟨requested, replied⟩ := (workFrameAt r n).unaddressed id distinct
      rw [requested, replied]
      exact absent id (Nat.le_trans (Nat.le_max_left _ _) after)
  obtain ⟨cap, empty⟩ := finite
  exact ⟨cap, empty cap (Nat.le_refl _)⟩

theorem enqueueEnabled (s : RuleRunner.State) (duty : DispatchDuty) (id : Nat)
    (ready : duty.effect.ready (world s)) (fresh : (fleet s).workRequests id = none)
    (unanswered : (fleet s).workReplies id = none) (unique : (fleet s).work.uniqueDecisionTransport duty)
    (keep : s.keepsMode s.fleet) (quiet : s.native.pendingInput = none)
    (online : ∀ cursor, s.gap = some cursor → cursor.connected = true) :
    ∃ e t, timedEvent e = some (enqueue id duty) ∧ RuleRunner.Step Original s .daemon e t ∧
      RuleRunner.NativeUrgency.permits Original s e := by
  let newWork := { s.fleet.fleet.work with requests := put s.fleet.fleet.workRequests id (some duty) }
  let next := s.fleet.afterBase (.work (.enqueue id duty)) (s.fleet.fleet.applyWork newWork)
  have edge : TimedFleet.Step s.fleet .daemon (enqueue id duty) next :=
    .base _ _ _ _ (.work _ _ _ _ (.enqueue _ _ _ ready fresh unanswered unique) trivial) trivial trivial
  have keeps : s.keepsMode next := keep
  have normal : Original.allowsNormal s.native := by simp [RuleRunner.Rules.allowsNormal, quiet]
  have native : Original.permitsNativeFleet s (enqueue id duty) next := by
    unfold RuleRunner.Rules.permitsNativeFleet
    split
    · trivial
    · exact ⟨normal, trivial⟩
  have drain : Original.permitsDrainFleet s (enqueue id duty) next := by
    unfold RuleRunner.Rules.permitsDrainFleet
    split
    · trivial
    · refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
      · rintro _ ⟨kind, _⟩ _ impossible
        cases kind <;> cases impossible
      · rintro _ ⟨kind, _⟩ impossible
        cases kind <;> cases impossible
  have urgent (e : RuleRunner.Event) : RuleRunner.NativeUrgency.permits Original s e := Or.inr (Or.inl normal)
  cases attached : s.gap with
  | none => exact ⟨.fleet _, _, rfl, .fleet s (.native edge) keeps attached trivial (Or.inl rfl) native drain, urgent _⟩
  | some cursor =>
    let g := cursor.withFleet s.fleet
    have moved : GapControls.Step .original g .daemon (.fleet (enqueue id duty)) (g.afterFleet .daemon next) :=
      .native g edge (Or.inr (online cursor attached)) (Or.inl trivial)
    have ng : Original.permitsNativeGap s (.fleet (enqueue id duty)) next := by
      cases limits : s.native.limits <;> simp [RuleRunner.Rules.permitsNativeGap, limits, native]
    have dg : Original.permitsDrainGap s (.fleet (enqueue id duty)) next := by
      cases limits : s.native.limits <;> simp [RuleRunner.Rules.permitsDrainGap, limits, drain]
    exact ⟨.gap (.fleet _), _, rfl, .gap s attached moved keeps (Or.inl rfl) ng dg, urgent _⟩

private theorem modeWithReadyWork (r : Runner Original) (boot : Boots r) (n : Nat) (duty : DispatchDuty)
    (ready : duty.effect.ready (world (r.state n))) : (r.state n).keepsMode (r.state n).fleet := by
  cases duty with
  | deliver id => obtain ⟨report, row, _, found, _⟩ := ready; exact existingIssueKeepsMode r boot n _ row found
  | commit id decision => obtain ⟨_, row, _, _, _, found, _⟩ := ready; exact existingIssueKeepsMode r boot n decision.key.issue row found

/-- A durable ready work duty gets its own request, or is no longer ready.
Service is keyed by the authored envelope. A prior rejection reply also
occupies its transport address and is not overwritten by a new request. -/
theorem workSubmission (r : Runner Original) (boot : Boots r) (temporal : Temporal r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) : WorkSubmission r := by
  intro n duty _
  apply Classical.byContradiction
  intro stranded
  have still (m : Nat) (later : n ≤ m) : duty.effect.ready (world (r.state m)) := by
    apply Classical.byContradiction
    intro noReady
    exact stranded ⟨m, later, Or.inr (Or.inr noReady)⟩
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, services, _⟩ := temporal.1
  obtain ⟨m, later, _, id, fired⟩ := services duty n (by
    intro lower atLeast
    obtain ⟨m, later, quiet, online⟩ := quietConnectedSample r limits temporal.2.2.1
      (fun j => (r.configurationIsImmutable j).trans configured) lower
      (fun j after => modeWithReadyWork r boot j duty (still j (Nat.le_trans atLeast after)))
    have after := Nat.le_trans atLeast later
    have ready := still m after
    obtain ⟨id, vacant, unanswered⟩ := freshWorkId r boot m
    have unique : (fleet (r.state m)).work.uniqueDecisionTransport duty := by
      cases duty with
      | deliver id => trivial
      | commit id decision => intro prior submitted; exact stranded ⟨m, after, Or.inl ⟨prior, submitted⟩⟩
    obtain ⟨e, t, label, move, urgent⟩ := enqueueEnabled (r.state m) duty id ready vacant unanswered unique
      (modeWithReadyWork r boot m duty ready) quiet online
    have policy : r.policy m = Original := by simp [Runner.policy]
    exact ⟨m, later, e, t, ⟨id, label⟩, policy.symm ▸ move, policy.symm ▸ urgent⟩)
  have written := (workFrameAt r m).enqueued id duty fired
  exact stranded ⟨m + 1, Nat.le_trans later (Nat.le_succ m), Or.inl ⟨id, written⟩⟩

#print axioms freshWorkId
#print axioms enqueueEnabled
#print axioms workSubmission

end Engine.V7.Contracts.Proofs.R9A
