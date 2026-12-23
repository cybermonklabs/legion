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
  ∀ id attempt key, t.duties.reads (.work id, attempt) = some key →
    (s.duties.reads (.work id, attempt) = some key ∧
      ∀ stamp, s.firstDeliveryAt (.work id, attempt) = some stamp → t.firstDeliveryAt (.work id, attempt) = some stamp) ∨
    (WorkReceipt t id attempt key ∧ NativeDuties.Open f key (.work id))

private theorem flatReadFrame {s t : RuleRunner.NativeState} {f : TimedFleet.State}
    (reads : t.duties.reads = s.duties.reads) (clock : t.firstDeliveryAt = s.firstDeliveryAt) :
    ReadFrame s t f := by
  intro id attempt key known
  rw [reads] at known
  exact Or.inl ⟨known, fun stamp prior => by rwa [clock]⟩

private theorem intakeReadFrame {s : RuleRunner.NativeState} {f g : TimedFleet.State}
    {d : NativeDuties.State} {z : NativeFinalization.State} {p duty attempt}
    (move : NativeDuties.DutyIntake false s.duties f s.finalization p duty attempt d g z) :
    ReadFrame s (s.captureDutyInput d z duty attempt f.now) f := by
  cases move with
  | ignore => exact fun _ _ _ known => Or.inl ⟨known, fun _ => preservedClockAtInput⟩
  | drop => contradiction
  | deliver step =>
    intro id reader key receipt
    obtain ⟨_, _, actual, opened, _, _, fresh, writes, _, _⟩ := step.deliveryExactly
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

private theorem fleetCaptureKeepsReads (s : RuleRunner.NativeState) (f g : TimedFleet.State) (e : TimedFleet.Event) :
    ReadFrame s (s.captureFleet f e g) f := by
  unfold RuleRunner.NativeState.captureFleet
  split
  · apply flatReadFrame _ rfl
    split <;> rfl
  · exact flatReadFrame rfl rfl

private theorem stepReadFrame {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p e t) :
    ReadFrame s.native t.native s.fleet := by
  cases step <;> try exact flatReadFrame rfl rfl
  case fleet | admission | parent | acceptReady | recoverReady => exact fleetCaptureKeepsReads _ _ _ _
  case eligibility => exact fleetCaptureKeepsReads _ _ _ _
  case mode => unfold RuleRunner.NativeState.afterAttachedMode; split <;> exact flatReadFrame rfl rfl
  case gap =>
    expose_names
    unfold RuleRunner.NativeState.captureGap
    cases move <;> try exact fleetCaptureKeepsReads _ _ _ _
    all_goals
      unfold RuleRunner.NativeState.afterFleet
      split <;> exact flatReadFrame rfl rfl
  case ingress => cases ‹RuleRunner.Ingress› <;> exact flatReadFrame rfl rfl
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact flatReadFrame rfl rfl
  case workerClock => expose_names; cases move <;> exact flatReadFrame rfl rfl
  case workerDueSource => expose_names; cases move <;> exact flatReadFrame rfl rfl
  case dutyInput => exact intakeReadFrame (by assumption)
  case duties =>
    expose_names
    cases move <;> first | exact flatReadFrame rfl rfl | contradiction
  case creditWrongDelivery => expose_names; cases fault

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
      rcases stepReadFrame move id attempt key received with ⟨before, clock⟩ | ⟨read, d, earlier, belongs, _⟩
      · obtain ⟨⟨d, saved, actualKey⟩, stamp, sampled⟩ := prior before
        exact ⟨⟨d, sticks id d saved, actualKey⟩, stamp, clock stamp sampled⟩
      · exact ⟨⟨d, sticks id d earlier, belongs⟩, read.2⟩

#print axioms workReceiptKeepsClockAndSource

end Engine.V7.Contracts.Proofs.R9BSilent
