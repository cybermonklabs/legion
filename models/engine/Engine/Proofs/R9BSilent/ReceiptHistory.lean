import Engine.Proofs.R9.WakeLedgerFrame

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet
open NativeDuties (Duty)

private def WorkReceipt (s : RuleRunner.NativeState) (id : Nat) (attempt : SessionId) (key : EscalationKey) : Prop :=
  s.duties.reads (.work id, attempt) = some key ∧ ∃ stamp, s.firstDeliveryAt (.work id, attempt) = some stamp

private theorem receiptFieldsAtInput {s : RuleRunner.NativeState} {next : NativeDuties.State}
    {z : NativeFinalization.State} {selected : Duty} {reader : SessionId} {now id : Nat} {attempt key}
    (received : next.reads (.work id, attempt) = some key)
    (old : s.duties.reads (.work id, attempt) = none)
    (address : (selected, reader) = (.work id, attempt)) :
    WorkReceipt (s.captureDutyInput next z selected reader now) id attempt key := by
  obtain ⟨kind, run⟩ := Prod.mk.inj address
  subst selected reader
  refine ⟨received, ?_⟩
  cases clock : s.firstDeliveryAt (.work id, attempt) with
  | none => exact ⟨now, by simp [RuleRunner.NativeState.captureDutyInput, old, received, clock, put]⟩
  | some stamp => exact ⟨stamp, by simp [RuleRunner.NativeState.captureDutyInput, old, received, clock]⟩

private theorem preservedClockAtInput {s : RuleRunner.NativeState} {next : NativeDuties.State}
    {z : NativeFinalization.State} {selected : Duty} {reader : SessionId} {now id : Nat} {attempt stamp}
    (known : s.firstDeliveryAt (.work id, attempt) = some stamp) :
    (s.captureDutyInput next z selected reader now).firstDeliveryAt (.work id, attempt) = some stamp := by
  by_cases address : (selected, reader) = (.work id, attempt)
  · obtain ⟨kind, run⟩ := Prod.mk.inj address
    subst selected reader
    simp [RuleRunner.NativeState.captureDutyInput, known]
  · unfold RuleRunner.NativeState.captureDutyInput
    dsimp only
    split <;> simp [put, Ne.symm address, known]

private def ReadFrame (s t : RuleRunner.NativeState) (f : TimedFleet.State) : Prop :=
  (∀ id attempt key, t.duties.reads (.work id, attempt) = some key →
    (s.duties.reads (.work id, attempt) = some key ∧
      ∀ stamp, s.firstDeliveryAt (.work id, attempt) = some stamp → t.firstDeliveryAt (.work id, attempt) = some stamp) ∨
    (WorkReceipt t id attempt key ∧ NativeDuties.Open f key (.work id))) ∧
  ∀ id attempt key stamp, s.duties.reads (.work id, attempt) = some key →
    s.firstDeliveryAt (.work id, attempt) = some stamp →
    t.duties.reads (.work id, attempt) = some key ∧ t.firstDeliveryAt (.work id, attempt) = some stamp

private theorem flatReadFrame {s t : RuleRunner.NativeState} {f : TimedFleet.State}
    (reads : t.duties.reads = s.duties.reads) (clock : t.firstDeliveryAt = s.firstDeliveryAt) :
    ReadFrame s t f := by
  constructor
  · intro id attempt key known
    rw [reads] at known
    exact Or.inl ⟨known, fun stamp prior => by rwa [clock]⟩
  · intro id attempt key stamp known sampled
    exact ⟨reads.symm ▸ known, clock.symm ▸ sampled⟩

private theorem intakeReadFrame {s : RuleRunner.NativeState} {f g : TimedFleet.State}
    {d : NativeDuties.State} {z : NativeFinalization.State} {p duty attempt}
    (move : NativeDuties.DutyIntake false s.duties f s.finalization p duty attempt d g z) :
    ReadFrame s (s.captureDutyInput d z duty attempt f.now) f := by
  cases move with
  | ignore =>
    exact ⟨fun _ _ _ known => Or.inl ⟨known, fun _ => preservedClockAtInput⟩,
      fun _ _ _ _ known sampled => ⟨known, preservedClockAtInput sampled⟩⟩
  | drop => contradiction
  | deliver step =>
    obtain ⟨_, _, actual, opened, _, _, fresh, writes, _, _⟩ := step.deliveryExactly
    constructor
    · intro id reader key receipt
      change d.reads (.work id, reader) = some key at receipt
      by_cases same : (duty, attempt) = (.work id, reader)
      · have written : d.reads (.work id, reader) = some actual := by
          rw [writes, ← same]
          simp [put]
        have equal := Option.some.inj (written.symm.trans receipt)
        subst key
        have old : s.duties.reads (.work id, reader) = none := by rw [← same]; exact fresh.1
        have exactDuty : duty = .work id := (Prod.mk.inj same).1
        exact Or.inr ⟨receiptFieldsAtInput receipt old same, exactDuty ▸ opened⟩
      · have before : s.duties.reads (.work id, reader) = some key := by
          simpa only [writes, put, ite_eq_right (Ne.symm same)] using receipt
        exact Or.inl ⟨before, fun _ => preservedClockAtInput⟩
    · intro id reader key stamp known sampled
      have different : (duty, attempt) ≠ (.work id, reader) := fun same => by
        have absent := fresh.1
        rw [same, known] at absent
        cases absent
      change d.reads (.work id, reader) = some key ∧ _
      exact ⟨by simpa only [writes, put, ite_eq_right (Ne.symm different)] using known,
        preservedClockAtInput sampled⟩

private theorem failureCaptureKeepsReads (s : NativeDuties.State) (f g : TimedFleet.State)
    (edge : NativeDuties.FailureEdge) (id : SessionId) :
    (s.captureFailedWorker f g edge id).reads = s.reads := by
  unfold NativeDuties.State.captureFailedWorker
  cases NativeDuties.failedWorker f g edge id with
  | none => rfl
  | some key =>
    change (s.recordWorkerFailure id key).reads = s.reads
    unfold NativeDuties.State.recordWorkerFailure
    split <;> rfl

private theorem fleetCaptureKeepsReads (s : RuleRunner.NativeState) (f g : TimedFleet.State) (e : TimedFleet.Event) :
    ReadFrame s (s.captureFleet f e g) f := by
  refine flatReadFrame (s := s) (t := s.captureFleet f e g) ?_ rfl
  change (if s.limits.isSome then s.duties.captureFleet f g e else s.duties).reads = s.duties.reads
  split
  · cases e <;> first | rfl | exact failureCaptureKeepsReads _ _ _ _ _
  · rfl

private theorem gapCaptureKeepsReads (s : RuleRunner.NativeState) (f g : TimedFleet.State)
    (e : GapControls.Event) : ReadFrame s (s.captureGap f e g) f := by
  unfold RuleRunner.NativeState.captureGap
  split
  · exact flatReadFrame rfl rfl
  · cases e <;> first | exact fleetCaptureKeepsReads _ _ _ _ | exact flatReadFrame rfl rfl

private theorem stepReadFrame {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p e t) :
    ReadFrame s.native t.native s.fleet := by
  cases step <;> try exact flatReadFrame rfl rfl
  case fleet | admission | parent | acceptReady | recoverReady => exact fleetCaptureKeepsReads _ _ _ _
  case eligibility => exact fleetCaptureKeepsReads _ _ _ _
  case gap => exact gapCaptureKeepsReads _ _ _ _
  case ingress => cases ‹RuleRunner.Ingress› <;> exact flatReadFrame rfl rfl
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact flatReadFrame rfl rfl
  case expireQueue =>
    refine flatReadFrame ?_ ?_
    · exact failureCaptureKeepsReads _ _ _ _ _
    · rfl
  case dutyInput => exact intakeReadFrame (by assumption)
  case duties =>
    expose_names
    cases move <;> first | exact flatReadFrame rfl rfl | contradiction
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault

/-- Every work receipt observed from empty boot records its first clock and
names the exact immutable obligation, even if someone has since acted on it. -/
theorem workReceiptKeepsClockAndSource (r : Runner Original) (boot : Boots r)
    (n id : Nat) (attempt : SessionId) (key : EscalationKey)
    (received : (r.state n).native.duties.reads (.work id, attempt) = some key) :
    (∃ owed, (world (r.state n)).dispatch.obligations id = some owed ∧ owed.key = key) ∧
    ∃ stamp, (r.state n).native.firstDeliveryAt (.work id, attempt) = some stamp := by
  induction n with
  | zero =>
    have blank : (r.state 0).native = { limits := (r.state 0).native.limits } := boot.2.2.2.2.2
    rw [blank] at received
    cases received
  | succ n prior =>
    cases sender : r.senderEvent n with
    | some action =>
      have unchanged := ((r.senderMoveAt n action).mp sender).2.1
      rw [unchanged] at received ⊢
      exact prior received
    | none =>
      have valid := r.valid n
      rw [sender] at valid
      have move : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) :=
        by simpa only [Runner.policy, ite_self] using valid.1
      have sticks := (R9.recordedWakeRowsPersist r n (n + 1) (Nat.le_succ n)).2.2
      rcases (stepReadFrame move).1 id attempt key received with ⟨before, clock⟩ | ⟨read, d, earlier, belongs, _⟩
      · obtain ⟨⟨d, saved, actualKey⟩, stamp, sampled⟩ := prior before
        exact ⟨⟨d, sticks id d saved, actualKey⟩, stamp, clock stamp sampled⟩
      · exact ⟨⟨d, sticks id d earlier, belongs⟩, read.2⟩

/-- A recorded reader receipt and its first clock are never rewritten. -/
theorem workReceiptPersists (r : Runner Original) (n id : Nat) (attempt : SessionId)
    (key : EscalationKey) (stamp : Nat)
    (receipt : (r.state n).native.duties.reads (.work id, attempt) = some key)
    (sampled : (r.state n).native.firstDeliveryAt (.work id, attempt) = some stamp) :
    ∀ m ≥ n, (r.state m).native.duties.reads (.work id, attempt) = some key ∧
      (r.state m).native.firstDeliveryAt (.work id, attempt) = some stamp := by
  intro m later
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => exact ⟨receipt, sampled⟩
  | succ k prior =>
    cases sender : r.senderEvent (n + k) with
    | some action =>
      change (r.state (n + k + 1)).native.duties.reads (.work id, attempt) = some key ∧
        (r.state (n + k + 1)).native.firstDeliveryAt (.work id, attempt) = some stamp
      rw [((r.senderMoveAt (n + k) action).mp sender).2.1]
      exact prior
    | none =>
      have valid := r.valid (n + k)
      rw [sender] at valid
      have move : RuleRunner.Step Original (r.state (n+k)) (r.owner (n+k))
          (r.event (n+k)) (r.state (n+k+1)) := by simpa only [Runner.policy, ite_self] using valid.1
      exact (stepReadFrame move).2 id attempt key stamp prior.1 prior.2

#print axioms workReceiptPersists
#print axioms workReceiptKeepsClockAndSource

end Engine.V7.Contracts.Proofs.R9BSilent
