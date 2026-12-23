import Engine.Proofs.R9A.ReceiptProgress
import Engine.Proofs.R9A.ReleaseService
import Engine.Proofs.R9.Work

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private abbrev Requests := Table Nat DispatchDuty
private abbrev enqueue (id : Nat) (duty : DispatchDuty) : TimedFleet.Event := .base (.work (.enqueue id duty))

private def changeRequests (requests : Requests) : Option TimedFleet.Event → Requests
  | some (.base (.work (.enqueue id duty))) => put requests id (some duty)
  | _ => requests

private theorem fleetWorkFrame {s t : Fleet.State} {p event} (step : Fleet.Step s p event t) :
    t.workRequests = changeRequests s.workRequests (some (.base event)) := by
  cases step <;> try rfl
  case work => cases ‹WorkStep _ _ _ _› <;> rfl

private theorem timedWorkFrame {s t : TimedFleet.State} {p event} (step : TimedFleet.Step s p event t) :
    t.fleet.workRequests = changeRequests s.fleet.workRequests (some event) := by
  cases step <;> try rfl
  case base => rw [afterBaseFleet]; exact fleetWorkFrame (by assumption)
  all_goals cases ‹Fleet.Step _ _ _ _› <;> rfl

private theorem finalizationKeepsRequests {flag s t f next p event}
    (step : NativeFinalization.StepWith flag s f p event t next) : next.fleet.workRequests = f.fleet.workRequests := by
  cases step <;> try rfl
  · unfold NativeFinalization.observeOpenFleet
    split <;> rfl
  · unfold NativeFinalization.recordFleet
    split <;> rfl

private theorem observedKeepsRequests {s t : TimedFleet.State} {e}
    (step : AdmissionControls.DispatchObservation s e t) : t.fleet.workRequests = changeRequests s.fleet.workRequests (some e) := by
  cases step <;> rfl

private theorem nativeWorkFrame {s t : RuleRunner.State} {p event}
    (move : RuleRunner.Step Original s p event t) :
    (fleet t).workRequests = changeRequests (fleet s).workRequests (timedEvent event) := by
  cases move <;> try rfl
  case fleet => exact timedWorkFrame (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedWorkFrame (by assumption)
    | exact observedKeepsRequests (by assumption)
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | rfl
    | exact timedWorkFrame (by assumption)
    | contradiction
    | skip
    case retire => exact timedWorkFrame (‹TimedFleet.Step _ _ (.base (.engine (.engine (.attemptEnded _)))) _›)
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with m | ⟨_, o⟩
    · exact timedWorkFrame m
    · exact observedKeepsRequests o
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> simp only [RuleRunner.Rules.afterWorkerClock] <;> rfl
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; rfl
  case drain => cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first | rfl | contradiction
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try rfl
    · cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
      cases ‹NativeDuties.Duty› <;> rfl
    all_goals cases ‹NativeDuties.Duty› <;> rfl
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with accepted | ⟨_, rfl⟩
    · exact finalizationKeepsRequests accepted
    · rfl
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try rfl
    case delivery => contradiction
    case finalized =>
      have frame := finalizationKeepsRequests (‹NativeFinalization.Step _ _ _ _ _ _›)
      exact frame
  case finalization => exact finalizationKeepsRequests (by assumption)
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedWorkFrame (Audit.originalStep (by assumption))
    · rfl
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *

private theorem workFrameAt (r : Runner Original) (n : Nat) :
    (fleet (r.state (n + 1))).workRequests = changeRequests (fleet (r.state n)).workRequests (timedEvent (r.event n)) := by
  have valid := r.valid n
  cases tag : r.senderEvent n with
  | none =>
    rw [tag] at valid
    have original : r.policy n = Original := by simp [Runner.policy]
    have move : RuleRunner.Step (r.policy n) (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := valid.1
    rw [original] at move
    exact nativeWorkFrame move
  | some a =>
    obtain ⟨label, same, _⟩ := (r.senderMoveAt n a).mp tag
    rw [same, label]
    rfl

private theorem boundedRequests (requests : Requests) (bound : Nat)
    (empty : ∀ id ≥ bound, requests id = none) (event : Option TimedFleet.Event) :
    ∃ upper, ∀ id ≥ upper, changeRequests requests event id = none := by
  have unchanged (e : Option TimedFleet.Event) (same : changeRequests requests e = requests) :
      ∃ upper, ∀ id ≥ upper, changeRequests requests e id = none := by rw [same]; exact ⟨bound, empty⟩
  cases event with
  | none => exact unchanged _ rfl
  | some e =>
    cases e <;> try exact unchanged _ rfl
    case base action =>
      cases action <;> try exact unchanged _ rfl
      case work w =>
        cases w <;> try exact unchanged _ rfl
        case enqueue next duty =>
          refine ⟨max bound (next + 1), fun id after => ?_⟩
          have old := empty id (Nat.le_trans (Nat.le_max_left _ _) after)
          have different : id ≠ next := by have greater := Nat.le_trans (Nat.le_max_right bound (next + 1)) after; omega
          simp [changeRequests, put, different, old]

private theorem freshWorkId (r : Runner Original) (boot : Boots r) (n : Nat) :
    ∃ id, (fleet (r.state n)).workRequests id = none := by
  have support : ∃ cut, ∀ id ≥ cut, (fleet (r.state n)).workRequests id = none := by
    induction n with
    | zero =>
      obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
      refine ⟨0, fun id _ => ?_⟩
      change (r.state 0).fleet.fleet.workRequests id = none
      rw [empty]
    | succ n earlier =>
      obtain ⟨cut, empty⟩ := earlier
      rw [workFrameAt r n]
      exact boundedRequests _ cut empty _
  obtain ⟨cut, empty⟩ := support
  exact ⟨cut, empty cut (Nat.le_refl _)⟩

private theorem enqueueEnabled (s : RuleRunner.State) (duty : DispatchDuty) (id : Nat)
    (ready : duty.effect.ready (world s)) (fresh : (fleet s).workRequests id = none)
    (keep : s.keepsMode s.fleet) (quiet : s.native.pendingInput = none)
    (online : ∀ cursor, s.gap = some cursor → cursor.connected = true) :
    ∃ e t, timedEvent e = some (enqueue id duty) ∧ RuleRunner.Step Original s .daemon e t ∧
      RuleRunner.NativeUrgency.permits Original s e := by
  let newWork := { s.fleet.fleet.work with requests := put s.fleet.fleet.workRequests id (some duty) }
  let next := s.fleet.afterBase (.work (.enqueue id duty)) (s.fleet.fleet.applyWork newWork)
  have edge : TimedFleet.Step s.fleet .daemon (enqueue id duty) next :=
    .base _ _ _ _ (.work _ _ _ _ (.enqueue _ _ _ ready fresh) trivial) trivial trivial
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
    · refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
      · rintro i ⟨kind, addr⟩ effect impossible
        cases kind <;> cases impossible
      · rintro i ⟨kind, addr⟩ impossible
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
  | commit i req => obtain ⟨_, _, row, _, _, _, _, found, _⟩ := ready; exact existingIssueKeepsMode r boot n i row found

/-- A durable ready work duty gets its own request, or is no longer ready.
Service is keyed by the payload, so an unrelated request with a fresh ID
cannot satisfy the selection. No successful reply is assumed. -/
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
    have now := still m (Nat.le_trans atLeast later)
    obtain ⟨id, fresh⟩ := freshWorkId r boot m
    obtain ⟨e, t, label, move, urgent⟩ := enqueueEnabled (r.state m) duty id now fresh
      (modeWithReadyWork r boot m duty now) quiet online
    have policy : r.policy m = Original := by simp [Runner.policy]
    exact ⟨m, later, e, t, ⟨id, label⟩, policy.symm ▸ move, policy.symm ▸ urgent⟩)
  have exactRow := workFrameAt r m
  rw [fired] at exactRow
  have written : (fleet (r.state (m + 1))).workRequests id = some duty := by
    rw [exactRow]; simp [changeRequests, put]
  exact stranded ⟨m + 1, Nat.le_trans later (Nat.le_succ m), Or.inl ⟨id, written⟩⟩

#print axioms workSubmission

end Engine.V7.Contracts.Proofs.R9A
