import Engine.Proofs.R9Wake.WakeTrackedPrefix
import Engine.Proofs.R9Wake.WakeReplaySender
import Engine.Proofs.R9Wake.WakeDrainSettlement
import Engine.Proofs.R9Wake.WakeReplayRound

namespace Engine.V7.Contracts.Proofs.R9.WakeFirstDrain

open Engine.V6 TimedFleet Engine.V7.Proofs.R12b
open RuleRunner (SenderState SenderAction DurableReply RequestRecorded)
open FairContinuation (Prefix)

abbrev key := ReplayTrace.key
noncomputable abbrev before (merge : OpaqueMerge.State) := (trackedAnsweredBoot merge).state 16

def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }

noncomputable def fenced (merge : OpaqueMerge.State) := fenceFrom (before merge) 0 row

private theorem fenceStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (before merge) .dispatch (.drain (.fence 0 .a1)) (fenced merge) :=
  fencesWhileOffline _ _ _ rfl rfl rfl (by intro impossible; cases impossible) rfl rfl

private def address : Nat → NativeDrain.Addr
  | 0 => (.admissionGrant 0, 3)
  | 1 => (.start, 3)
  | 2 => (.executionGrant, 3)
  | _ => (.personAsk, 2)

noncomputable def settledAt (merge : OpaqueMerge.State) : Nat → RuleRunner.State
  | 0 => fenced merge
  | n + 1 => completeAt (settledAt merge n) 0 (address n)

private theorem settlementQuiet (merge : OpaqueMerge.State) (n : Nat) :
    (settledAt merge n).native.pendingInput = none := by
  induction n with
  | zero => rfl
  | succ _ ih => exact ih

private theorem atSettlement (merge : OpaqueMerge.State) (n : Nat) (bound : n < 4) :
    RuleRunner.Step Original (settledAt merge n) .dispatch (.drain (.complete 0 (address n)))
      (settledAt merge (n + 1)) := by
  rcases n with _ | _ | _ | _ | excess
  · exact completeAtStep _ _ _ ⟨3, .admissionGrant 0, .a2, 0⟩ 0 rfl
      ⟨(by intro impossible; cases impossible), .a2, .a1, rfl⟩ ⟨rfl, rfl, rfl, by decide⟩ rfl (show 0 < 1 by decide)
  · exact completeAtStep _ _ _ ⟨3, .start, .a2, 0⟩ 0 rfl
      ⟨(by intro impossible; cases impossible), .a2, .a1, rfl⟩ ⟨rfl, rfl, rfl, by decide⟩ rfl (show 0 < 1 by decide)
  · exact completeAtStep _ _ _ ⟨3, .executionGrant, .a2, 0⟩ 0 rfl
      ⟨(by intro impossible; cases impossible), .a2, .a1, rfl⟩ ⟨rfl, rfl, rfl, by decide⟩ rfl (show 0 < 1 by decide)
  · exact completeAtStep _ _ _ ⟨2, .personAsk, .a2, 0⟩ 0 rfl
      ⟨(by intro impossible; cases impossible), .a2, .a1, rfl⟩ ⟨rfl, rfl, rfl, by decide⟩ rfl (show 0 < 1 by decide)
  · omega

private theorem grantDurable (merge : OpaqueMerge.State) :
    ∃ reply, DurableReply (before merge) (.grant 3) = some (.grant reply) := ⟨_, rfl⟩

private structure Mail (s : RuleRunner.State) where
  offered : SenderState
  arrived : SenderState
  received : SenderState
  offer : ComposedStep Original s {} .dispatch (.sender (.offer (.grant 3))) (some (.offer (.grant 3))) s offered
  arrive : ComposedStep Original s offered .daemon (.sender (.arrive (.grant 3))) (some (.arrive (.grant 3))) s arrived
  receive : ComposedStep Original s arrived .daemon (.sender (.receive (.grant 3))) (some (.receive (.grant 3))) s received
  receipt : received.reply (.grant 3) ≠ none
  emptyWire : ∀ req, received.offered req = none ∧ received.arrived req = none ∧ received.expired req = none

private noncomputable def mail (merge : OpaqueMerge.State) : Mail (before merge) := Classical.choice (by
  obtain ⟨reply, durable⟩ := grantDurable merge
  have recorded : RequestRecorded (before merge) (.grant 3) := by intro impossible; cases impossible
  obtain ⟨offered, arrived, received, offer, arrive, receive, receipt, empty⟩ :=
    receiveCommittedGrant (before merge) 3 reply recorded durable rfl
  exact ⟨⟨offered, arrived, received, offer, arrive, receive,
    (by intro absent; have impossible := absent.symm.trans receipt; cases impossible), empty⟩⟩)

noncomputable def initialMail (merge : OpaqueMerge.State) : SenderState := (mail merge).received

private noncomputable def firstState (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n < 16 then (trackedAnsweredBoot merge).state n else
    if n < 20 then before merge else settledAt merge (n - 20)

private noncomputable def firstSender (merge : OpaqueMerge.State) (n : Nat) : SenderState :=
  if n < 17 then {} else if n = 17 then (mail merge).offered else
    if n = 18 then (mail merge).arrived else initialMail merge

private noncomputable def firstOwner (merge : OpaqueMerge.State) (n : Nat) : Part :=
  if n < 16 then (trackedAnsweredBoot merge).owner n else
    if n = 17 ∨ n = 18 then .daemon else .dispatch

private noncomputable def firstEvent (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.Event :=
  if n < 16 then (trackedAnsweredBoot merge).event n else
    if n = 16 then .sender (.offer (.grant 3)) else if n = 17 then .sender (.arrive (.grant 3)) else
    if n = 18 then .sender (.receive (.grant 3)) else if n = 19 then .drain (.fence 0 .a1) else
    .drain (.complete 0 (address (n - 20)))

private def firstTag (n : Nat) : Option SenderAction :=
  if n = 16 then some (.offer (.grant 3)) else if n = 17 then some (.arrive (.grant 3)) else
    if n = 18 then some (.receive (.grant 3)) else none

/-- The tracked bootstrap receives the original grant reply and settles all
four historical receipts in order after the actual first fence. -/
noncomputable def tape (merge : OpaqueMerge.State) : Prefix Original 24 where
  state := firstState merge
  sender := firstSender merge
  owner := firstOwner merge
  event := firstEvent merge
  senderEvent := firstTag
  valid n bound := by
    change ComposedStep Original (firstState merge n) (firstSender merge n) (firstOwner merge n)
      (firstEvent merge n) (firstTag n) (firstState merge (n + 1)) (firstSender merge (n + 1))
    by_cases early : n < 16
    · have later : n + 1 < 16 ∨ n + 1 = 16 := by omega
      have stateNext : firstState merge (n + 1) = (trackedAnsweredBoot merge).state (n + 1) := by
        rcases later with prior | exactBoundary
        · simp [firstState, prior]
        · rw [exactBoundary]; rfl
      rw [stateNext]
      have step := (trackedAnsweredBoot merge).valid n early
      change ComposedStep Original ((trackedAnsweredBoot merge).state n) {} ((trackedAnsweredBoot merge).owner n)
        ((trackedAnsweredBoot merge).event n) none ((trackedAnsweredBoot merge).state (n + 1)) {} at step
      simpa [firstState, firstSender, firstOwner, firstEvent, firstTag, early,
        show n < 17 by omega, show n + 1 < 17 by omega, show n ≠ 16 by omega,
        show n ≠ 17 by omega, show n ≠ 18 by omega] using step
    · by_cases completed : 20 ≤ n
      · have offset : n + 1 - 20 = (n - 20) + 1 := by omega
        have n19 : n ≠ 19 := by omega
        have n18 : n ≠ 18 := by omega
        have n17 : n ≠ 17 := by omega
        have n16 : n ≠ 16 := by omega
        simp only [firstState, firstSender, firstOwner, firstEvent, firstTag, early, n19, n18, n17, n16,
          show ¬ n < 20 by omega, show ¬ n + 1 < 20 by omega, show ¬ n + 1 < 16 by omega,
          show ¬ n < 17 by omega, show ¬ n + 1 < 17 by omega,
          show n + 1 ≠ 17 by omega, show n + 1 ≠ 18 by omega,
          false_or, ite_false, offset]
        exact ⟨atSettlement merge (n - 20) (by omega), rfl, Or.inr (Or.inl
          (by simp [RuleRunner.Rules.allowsNormal, settlementQuiet]))⟩
      · have range : n = 16 ∨ n = 17 ∨ n = 18 ∨ n = 19 := by omega
        rcases range with rfl | rfl | rfl | rfl
        · exact (mail merge).offer
        · exact (mail merge).arrive
        · exact (mail merge).receive
        · exact ⟨fenceStep merge, rfl, Or.inr (Or.inl trivial)⟩

/-- A single committed grant has no remaining transport work at the cut. -/
theorem receivedOnlyGrant (merge : OpaqueMerge.State) :
    (initialMail merge).reply (.grant 3) ≠ none ∧
    ∀ req, (initialMail merge).offered req = none ∧ (initialMail merge).arrived req = none ∧
      (initialMail merge).expired req = none := ⟨(mail merge).receipt, (mail merge).emptyWire⟩

theorem firstDrainReceipts (merge : OpaqueMerge.State) :
    let s := (tape merge).state 24
    (∀ n < 4, (s.native.drain.rows 0).dispositions (address n) = some .completed) ∧
    (s.native.drain.ledger s.fleet 0).phase = .draining .a2 .a1 ∧
    (s.native.drain.ledger s.fleet 0).epoch = 1 ∧
    CurrentWait s key 2 ∧ (world s).dispatch.personAnswers 2 = some () ∧ (fleet s).hasAdmittedSlot key := by
  refine ⟨?_, rfl, rfl, ?_⟩
  · intro n bound
    rcases n with _ | _ | _ | _ | excess <;> first | rfl | omega
  · obtain ⟨wait, answer, slot, _, _⟩ := trackedAnsweredBootCut merge
    obtain ⟨ask, committed, belongs, author, registered, intent, _⟩ := wait
    exact ⟨⟨ask, committed, belongs, author, registered, intent, _, rfl, rfl, Or.inl rfl⟩, answer, slot⟩

private theorem onlyFourAddresses (merge : OpaqueMerge.State) (a : NativeDrain.Addr)
    (outside : ∀ n < 4, a ≠ address n) :
    ((before merge).native.drain.rows 0).effects a = none := by
  obtain ⟨kind, id⟩ := a
  cases kind <;> try rfl
  case admissionGrant stamp =>
    have excluded := outside 0 (by decide)
    by_cases byId : id = 3
    · subst id
      have other : stamp ≠ 0 := fun same => excluded (by rw [same]; rfl)
      change ((if decide (0 = stamp) then _ else none).orElse fun _ => none) = none
      simp [Ne.symm other]
    · change ((if decide (3 = id ∧ _) && _ && _ then _ else none).orElse fun _ => none) = none
      simp [Ne.symm byId]
  case start =>
    have other : id ≠ 3 := fun same => outside 1 (by decide) (by rw [same]; rfl)
    change ((if decide (3 = id ∧ _ ∧ _) && _ then _ else none).orElse fun _ => none) = none
    simp [Ne.symm other]
  case executionGrant =>
    have other : id ≠ 3 := fun same => outside 2 (by decide) (by rw [same]; rfl)
    change ((if id = 3 then _ else none).orElse fun _ => none) = none
    simp [other]
  case personAsk =>
    have other : id ≠ 2 := fun same => outside 3 (by decide) (by rw [same]; rfl)
    change ((if decide (2 = id ∧ _) && _ then _ else none).orElse fun _ => none) = none
    simp [Ne.symm other]

private theorem settledEffects (merge : OpaqueMerge.State) (n : Nat) :
    ((settledAt merge n).native.drain.rows 0).effects = ((before merge).native.drain.rows 0).effects := by
  induction n with
  | zero => rfl
  | succ n ih =>
    change NativeDrain.Rows.effects (if (0 : Nat) = 0 then
      ((settledAt merge n).native.drain.rows 0).dispose (address n) .completed
      else (settledAt merge n).native.drain.rows 0) = _
    rw [ite_eq_left rfl]
    exact ih

private theorem tapeEndEffects (merge : OpaqueMerge.State) :
    (((tape merge).state 24).native.drain.rows 0).effects = ((before merge).native.drain.rows 0).effects :=
  settledEffects merge 4

theorem firstDrainOrdinaryCovered (merge : OpaqueMerge.State) :
    let s := (tape merge).state 24
    (s.native.drain.ledger s.fleet 0).covered := by
  dsimp only
  intro a effect present
  by_cases listed : ∃ n < 4, a = address n
  · obtain ⟨n, bound, rfl⟩ := listed
    exact ⟨.completed, (firstDrainReceipts merge).1 n bound⟩
  · change (((tape merge).state 24).native.drain.rows 0).effects a = some effect at present
    rw [tapeEndEffects merge, onlyFourAddresses merge a (fun n h same => listed ⟨n, h, same⟩)] at present
    cases present

#print axioms firstDrainOrdinaryCovered

#print axioms row
#print axioms key
#print axioms before
#print axioms fenced
#print axioms settledAt
#print axioms initialMail
#print axioms tape
#print axioms receivedOnlyGrant
#print axioms firstDrainReceipts

end Engine.V7.Contracts.Proofs.R9.WakeFirstDrain
