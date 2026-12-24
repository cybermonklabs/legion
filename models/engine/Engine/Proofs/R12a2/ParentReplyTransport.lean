import Engine.Contracts
import Engine.Proofs.R9.ParentOutbox

namespace Engine.V7.Contracts.Proofs.R12a2.ReplyTransport

open Engine.V6 TimedFleet RuleRunner

private def KeepsSome {α : Type} (a b : Option α) : Prop := ∀ x, a = some x → b = some x

private theorem addFresh {α : Type} {table : Table ParentDutyKey α} {id : ParentDutyKey} {value : α}
    (fresh : table id = none) (key : ParentDutyKey) :
    KeepsSome (table key) (put table id (some value) key) := by
  intro reply known
  by_cases same : key = id
  · subst key; rw [fresh] at known; cases known
  · simpa [put, same] using known

private def KeepsEnvelope (s t : V7.State) (key : ParentDutyKey) : Prop :=
  KeepsSome (s.pending key) (t.pending key) ∧
  KeepsSome (s.owed key) (t.owed key) ∧ KeepsSome (s.refused key) (t.refused key)

private theorem sameEnvelope {s t : V7.State} {key : ParentDutyKey}
    (pending : t.pending key = s.pending key) (owed : t.owed key = s.owed key)
    (refused : t.refused key = s.refused key) : KeepsEnvelope s t key :=
  ⟨fun _ known => pending.trans known, fun _ known => owed.trans known, fun _ known => refused.trans known⟩

private theorem engineKeepsEnvelope {s t : V7.State} {p e} (step : V7.Step s p e t)
    (key : ParentDutyKey) : KeepsEnvelope s t key := by
  cases step <;> try exact sameEnvelope rfl rfl rfl
  case overdueChild => exact ⟨addFresh (by assumption) key, fun _ h => h, fun _ h => h⟩
  case reportRepeatedFailure => exact ⟨addFresh (by assumption) key, fun _ h => h, fun _ h => h⟩
  case commitDuty => exact ⟨fun _ h => h, addFresh (by assumption) key, fun _ h => h⟩
  case rearmDuty => exact ⟨fun _ h => h, addFresh (by assumption) key, fun _ h => h⟩
  case refuseStaleDuty => exact ⟨fun _ h => h, fun _ h => h, addFresh (by assumption) key⟩

private def Frames (s t : Fleet.State) (key : ParentDutyKey) : Prop := KeepsEnvelope s.engine t.engine key

private theorem fleetFrame {s t : Fleet.State} {p e} (step : Fleet.Step s p e t)
    (key : ParentDutyKey) : Frames s t key := by
  cases step <;> try exact sameEnvelope rfl rfl rfl
  case engine => exact engineKeepsEnvelope (by assumption) key
  case work => cases ‹WorkStep _ _ _ _› <;> first | exact sameEnvelope rfl rfl rfl | contradiction
  case terminal => cases ‹TerminalStep _ _ _ _› <;> first | exact sameEnvelope rfl rfl rfl | contradiction

private theorem timedFrame {s t : TimedFleet.State} {p e} (move : TimedFleet.Step s p e t)
    (key : ParentDutyKey) : Frames s.fleet t.fleet key :=
  fleetFrame (TimedFleet.projectsFleet move) key

private theorem observedFrame {s t : TimedFleet.State} {e} (move : AdmissionControls.DispatchObservation s e t)
    (key : ParentDutyKey) : Frames s.fleet t.fleet key := by
  cases move <;> exact sameEnvelope rfl rfl rfl

private theorem finalizationFrame {allow} {s t : NativeFinalization.State} {a b p e}
    (move : NativeFinalization.StepWith allow s a p e t b) (key : ParentDutyKey) :
    Frames a.fleet b.fleet key := by
  cases move <;> try exact sameEnvelope rfl rfl rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact sameEnvelope rfl rfl rfl
  case record => unfold NativeFinalization.recordFleet; split <;> exact sameEnvelope rfl rfl rfl

private theorem dutyFrame {s t : NativeDuties.State} {a b z w p e}
    (move : NativeDuties.Step s a z p e t b w) (key : ParentDutyKey) : Frames a.fleet b.fleet key := by
  cases move <;> try exact sameEnvelope rfl rfl rfl
  case delivery => cases ‹NativeDuties.Duty› <;> exact sameEnvelope rfl rfl rfl
  case finalized =>
    expose_names
    have frame := finalizationFrame recorded key
    exact frame

private theorem nativeFrame {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t)
    (key : ParentDutyKey) : Frames (fleet s) (fleet t) key := by
  cases move <;> try exact sameEnvelope rfl rfl rfl
  case fleet => exact timedFrame (Audit.originalStep (by assumption)) key
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact timedFrame (by assumption) key
      | exact observedFrame (by assumption) key
      | (expose_names; cases mutant)
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, obs⟩
    · exact timedFrame actual key
    · exact observedFrame obs key
  case gap =>
    cases ‹GapControls.Step .original _ _ _ _› <;> first
      | exact timedFrame (by assumption) key | exact sameEnvelope rfl rfl rfl | contradiction
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedFrame (Audit.originalStep publish) key
    · exact sameEnvelope rfl rfl rfl
  case workerClock => expose_names; cases move <;> exact sameEnvelope rfl rfl rfl
  case workerDueSource => expose_names; cases move <;> exact sameEnvelope rfl rfl rfl
  case drain =>
    expose_names
    cases move <;> first | exact sameEnvelope rfl rfl rfl | contradiction | skip
    case cancelWorkerReservation =>
      unfold NativeDrain.writeWorkerRedecision; split <;> exact sameEnvelope rfl rfl rfl
  case dutyInput =>
    expose_names
    cases move <;> first | exact sameEnvelope rfl rfl rfl | exact dutyFrame (by assumption) key
  case trainInput =>
    expose_names
    cases move <;> first | exact sameEnvelope rfl rfl rfl | exact finalizationFrame (by assumption) key
  case duties => exact dutyFrame (by assumption) key
  case finalization => exact finalizationFrame (by assumption) key
  case creditWrongDelivery =>
    expose_names
    simp [RuleRunner.Rules.creditsWrongDelivery] at fault

private theorem frameAt (r : Runner Original) (n : Nat) (key : ParentDutyKey) :
    KeepsEnvelope (fleet (r.state n)).engine (fleet (r.state (n + 1))).engine key := by
  cases tag : r.senderEvent n with
  | none =>
    have valid := r.valid n
    rw [tag] at valid
    exact nativeFrame (by simpa only [ite_self] using valid.1) key
  | some action =>
    rw [((r.senderMoveAt n action).mp tag).2.1]
    exact sameEnvelope rfl rfl rfl

private theorem keepsEnvelope (r : Runner Original) (n m : Nat) (later : n ≤ m) (key : ParentDutyKey) :
    KeepsEnvelope (fleet (r.state n)).engine (fleet (r.state m)).engine key := by
  obtain ⟨j, rfl⟩ := Nat.exists_eq_add_of_le later
  induction j with
  | zero => exact sameEnvelope rfl rfl rfl
  | succ j prior =>
    obtain ⟨p, o, f⟩ := prior (Nat.le_add_right ..)
    obtain ⟨p', o', f'⟩ := frameAt r (n + j) key
    exact ⟨fun x h => p' x (p x h), fun x h => o' x (o x h), fun x h => f' x (f x h)⟩

theorem parentRecordedPersists (r : Runner Original) (n m : Nat) (later : n ≤ m) (key : ParentDutyKey)
    (recorded : RequestRecorded (r.state n) (.parent key)) : RequestRecorded (r.state m) (.parent key) := by
  change (fleet (r.state n)).engine.pending key ≠ none at recorded
  cases found : (fleet (r.state n)).engine.pending key with
  | none => exact (recorded found).elim
  | some duty =>
    have kept := (keepsEnvelope r n m later key).1 duty found
    change (fleet (r.state m)).engine.pending key ≠ none
    rw [kept]
    intro impossible; cases impossible

theorem parentAnswerPersists (r : Runner Original) (n m : Nat) (later : n ≤ m) (key : ParentDutyKey)
    (answered : DurableReply (r.state n) (.parent key) ≠ none) : DurableReply (r.state m) (.parent key) ≠ none := by
  have kept := keepsEnvelope r n m later key
  unfold DurableReply at answered ⊢
  cases old : (fleet (r.state n)).engine.refused key with
  | some marker =>
    have visible := kept.2.2 marker old
    change (match (fleet (r.state m)).engine.refused key with
      | some () => some ReplyPayload.parentRefused
      | none => (fleet (r.state m)).engine.owed key |>.map ReplyPayload.parentCommitted) ≠ none
    cases marker
    rw [visible]
    intro impossible; cases impossible
  | none =>
    change (match (fleet (r.state n)).engine.refused key with
      | some () => some ReplyPayload.parentRefused
      | none => (fleet (r.state n)).engine.owed key |>.map ReplyPayload.parentCommitted) ≠ none at answered
    rw [old] at answered
    cases owed : (fleet (r.state n)).engine.owed key with
    | none => exact (answered (by rw [owed]; rfl)).elim
    | some duty =>
      have visible := kept.2.1 duty owed
      change (match (fleet (r.state m)).engine.refused key with
        | some () => some ReplyPayload.parentRefused
        | none => (fleet (r.state m)).engine.owed key |>.map ReplyPayload.parentCommitted) ≠ none
      cases refused : (fleet (r.state m)).engine.refused key with
      | none => rw [visible]; intro impossible; cases impossible
      | some marker => cases marker; intro impossible; cases impossible

#print axioms parentRecordedPersists
#print axioms parentAnswerPersists

end Engine.V7.Contracts.Proofs.R12a2.ReplyTransport
