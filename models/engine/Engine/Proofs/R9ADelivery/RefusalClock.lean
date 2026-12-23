import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

private def HasReply (f : Fleet.State) : RefusalAddress → Prop
  | .work id => (f.workReplies id).isSome
  | .terminal id => (f.finalReplies id).isSome

private def BoundRefusal (f : TimedFleet.State) : Prop :=
  ∀ address d, f.refusalDuties address = some d → HasReply f.fleet address

private def KeepsRefusals (f g : TimedFleet.State) : Prop :=
  BoundRefusal f → BoundRefusal g ∧ ∀ a d, f.refusalDuties a = some d → g.refusalDuties a = some d

private theorem kept {f g : TimedFleet.State} (source : g.refusalDuties = f.refusalDuties)
    (work : g.fleet.workReplies = f.fleet.workReplies) (terminal : g.fleet.finalReplies = f.fleet.finalReplies) :
    KeepsRefusals f g := by
  intro before
  refine ⟨?_, ?_⟩
  · intro a d found
    rw [source] at found
    cases a <;> simpa only [HasReply, work, terminal] using before _ d found
  · intro a d found
    rwa [source]

private theorem keepReplyPut {α : Type} (table : Table Nat α) (id : Nat) (new : α) (address : Nat)
    (had : (table address).isSome) : ((put table id (some new)) address).isSome := by
  by_cases same : address = id <;> simp_all [put]

private theorem workKeepsReply {w t : WorkState} {p e} (edge : WorkStep w p e t) (id : Nat)
    (had : (w.replies id).isSome) : (t.replies id).isSome := by
  cases edge <;> first | exact had | exact keepReplyPut _ _ _ _ had

private theorem terminalKeepsReply {w t : TerminalState} {p e} (edge : TerminalStep w p e t) (id : Nat)
    (had : (w.replies id).isSome) : (t.replies id).isSome := by
  cases edge <;> first | exact had | exact keepReplyPut _ _ _ _ had

private theorem fleetKeepsReply {f g : Fleet.State} {p e} (edge : Fleet.Step f p e g) (a : RefusalAddress)
    (had : HasReply f a) : HasReply g a := by
  cases edge <;> try exact had
  case work =>
    cases a with
    | work id =>
      expose_names
      have before : (f.work.replies id).isSome = true := had
      have frame := workKeepsReply move id before
      exact frame
    | terminal => exact had
  case terminal =>
    cases a with
    | work => exact had
    | terminal id =>
      expose_names
      have before : (f.terminal.replies id).isSome = true := had
      have frame := terminalKeepsReply move id before
      exact frame

private theorem mappedRefusalAddress {α : Type} {x : Option α} {encode : α → EscalationKey}
    {expected actual : RefusalAddress} {key : EscalationKey}
    (found : x.map (fun d => (expected, encode d)) = some (actual, key)) : actual = expected := by
  cases x with
  | none => cases found
  | some d => exact (congrArg Prod.fst (Option.some.inj found)).symm

private theorem newRefusalIndex {e : Fleet.Action} {f : Fleet.State} {a : RefusalAddress} {key : EscalationKey}
    (new : TimedFleet.newRefusal e f = some (a, key)) :
    (∃ id, e = .terminal (.answer id) ∧ a = .terminal id) ∨
      (∃ id, e = .work (.answer id) ∧ a = .work id) ∨
      (∃ obligation id, e = .work (.rejectDecision obligation id) ∧ a = .work id) := by
  cases e <;> try cases new
  case work e =>
    cases e <;> try cases new
    case answer id =>
      simp only [TimedFleet.newRefusal] at new
      split at new <;> try cases new
      exact Or.inr (Or.inl ⟨id, rfl, mappedRefusalAddress new⟩)
    case rejectDecision obligation id =>
      simp only [TimedFleet.newRefusal] at new
      split at new <;> try cases new
      exact Or.inr (Or.inr ⟨obligation, id, rfl, mappedRefusalAddress new⟩)
  case terminal e =>
    cases e <;> try cases new
    case answer id =>
      simp only [TimedFleet.newRefusal] at new
      split at new <;> try cases new
      exact Or.inl ⟨id, rfl, mappedRefusalAddress new⟩

private theorem newRefusalFreshReply {f g : Fleet.State} {p e} (edge : Fleet.Step f p e g)
    {address key} (new : TimedFleet.newRefusal e g = some (address, key)) : ¬ HasReply f address ∧ HasReply g address := by
  rcases newRefusalIndex new with ⟨id, rfl, rfl⟩ | ⟨id, rfl, rfl⟩ | ⟨obligation, id, rfl, rfl⟩
  · cases edge
    cases ‹TerminalStep _ _ _ _› <;> simp [HasReply, Fleet.State.applyTerminal, put] <;> assumption
  · cases edge
    cases ‹WorkStep _ _ _ _› <;> simp [HasReply, Fleet.State.applyWork, WorkState.refuse, put] <;> assumption
  · cases edge
    cases ‹WorkStep _ _ _ _›
    simp [HasReply, Fleet.State.applyWork, WorkState.rejectDecision, put]
    assumption

private theorem afterBaseKeepsRefusal {f : TimedFleet.State} {g : Fleet.State} {p e}
    (edge : Fleet.Step f.fleet p e g) : KeepsRefusals f (f.afterBase e g) := by
  intro before
  cases new : TimedFleet.newRefusal e g with
  | none =>
    simp only [TimedFleet.State.afterBase, new]
    exact ⟨fun a d found => fleetKeepsReply edge a (before a d found), fun _ _ found => found⟩
  | some item =>
    obtain ⟨written, key⟩ := item
    obtain ⟨unused, answered⟩ := newRefusalFreshReply edge new
    simp only [TimedFleet.State.afterBase, new]
    constructor
    · intro a d found
      by_cases same : a = written
      · rw [same]
        exact answered
      · exact fleetKeepsReply edge a (before a d (by simpa [put, same] using found))
    · intro a d found
      have apart : a ≠ written := fun same => unused (same ▸ before a d found)
      simpa [put, apart] using found

private theorem timedKeepsRefusals {f g : TimedFleet.State} {p e} (edge : TimedFleet.Step f p e g) : KeepsRefusals f g := by
  cases edge <;> first | exact kept rfl rfl rfl | exact afterBaseKeepsRefusal (by assumption)

private theorem finalKeepsRefusals {s t : NativeFinalization.State} {f g p e flag}
    (edge : NativeFinalization.StepWith flag s f p e t g) : KeepsRefusals f g := by
  cases edge <;> try exact kept rfl rfl rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact kept rfl rfl rfl
  case record => unfold NativeFinalization.recordFleet; split <;> exact kept rfl rfl rfl

private theorem nativeKeepsRefusals {s t : NativeDuties.State} {f g z z' p e}
    (edge : NativeDuties.Step s f z p e t g z') : KeepsRefusals f g := by
  cases edge <;> try exact kept rfl rfl rfl
  case delivery => cases ‹NativeDuties.Duty› <;> exact kept rfl rfl rfl
  case finalized =>
    expose_names
    have frame := finalKeepsRefusals recorded
    exact frame

private theorem observedKeepsRefusals {f g : TimedFleet.State} {e}
    (edge : AdmissionControls.DispatchObservation f e g) : KeepsRefusals f g := by
  cases edge <;> exact kept rfl rfl rfl

private theorem composedKeepsRefusals {s t : RuleRunner.State} {p e}
    (edge : RuleRunner.Step Original s p e t) : KeepsRefusals s.fleet t.fleet := by
  cases edge <;> try exact kept rfl rfl rfl
  case fleet => exact timedKeepsRefusals (Audit.originalStep (by assumption))
  case admission => cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedKeepsRefusals (by assumption)
    | exact observedKeepsRefusals (by assumption)
    | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact timedKeepsRefusals actual
    · exact observedKeepsRefusals observed
  case gap => cases ‹GapControls.Step _ _ _ _ _› <;>
    first | exact kept rfl rfl rfl | exact timedKeepsRefusals (by assumption) | contradiction
  case workerClock => cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact kept rfl rfl rfl
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact kept rfl rfl rfl
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;>
      try first | exact kept rfl rfl rfl | exact timedKeepsRefusals (by assumption)
    case cancelWorkerReservation => cases ‹Option Nat› <;> exact kept rfl rfl rfl
  case dutyInput => cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;>
    first | exact kept rfl rfl rfl | exact nativeKeepsRefusals (by assumption)
  case duties => exact nativeKeepsRefusals (by assumption)
  case finalization => exact finalKeepsRefusals (by assumption)
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, same⟩
    · exact finalKeepsRefusals actual
    · rw [same]; exact kept rfl rfl rfl
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedKeepsRefusals (Audit.originalStep (by assumption))
    · exact kept rfl rfl rfl
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *

private theorem keepsRefusalsAt (r : Runner Original) (n : Nat) : KeepsRefusals (timed (r.state n)) (timed (r.state (n + 1))) := by
  have valid := r.valid n
  cases sender : r.senderEvent n with
  | none => rw [sender] at valid; exact composedKeepsRefusals (by simpa only [Runner.policy, ite_self] using valid.1)
  | some action => rw [((r.senderMoveAt n action).mp sender).2.1]; exact kept rfl rfl rfl

private theorem boundRefusalAt (r : Runner Original) (boot : Boots r) (n : Nat) : BoundRefusal (timed (r.state n)) := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, stored⟩ := boot.1
    intro address d found
    change (r.state 0).fleet.refusalDuties address = some d at found
    rw [stored] at found
    cases found
  | succ n prior => exact (keepsRefusalsAt r n prior).1

theorem refusalDutySourcePersists (r : Runner Original) (boot : Boots r) (n m : Nat)
    (id : RefusalAddress) (d : RefusalDuty)
    (stored : (timed (r.state n)).refusalDuties id = some d) (later : n ≤ m) :
    (timed (r.state m)).refusalDuties id = some d := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => exact stored
  | succ k prior => exact (keepsRefusalsAt r (n + k) (boundRefusalAt r boot (n + k))).2 id d prior

#print axioms refusalDutySourcePersists

/-- A refusal source is anchored to the reply that created it. The same
transport cannot write another refusal clock after its canonical answer. -/
theorem refusalDutyClockPersists (r : Runner Original) (boot : Boots r) (n m : Nat)
    (key : EscalationKey) (id : RefusalAddress) (opened : DutyOpen (r.state n) key (.refusal id))
    (later : n ≤ m) : DutyClock (r.state m) (.refusal id) = DutyClock (r.state n) (.refusal id) := by
  obtain ⟨d, stored, _, _⟩ := opened
  change ((timed (r.state m)).refusalDuties id).map _ = ((timed (r.state n)).refusalDuties id).map _
  rw [refusalDutySourcePersists r boot n m id d stored later, stored]

#print axioms refusalDutyClockPersists

end Engine.V7.Contracts.Proofs.R9ADelivery
